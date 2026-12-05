package codex

import (
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestChatMailRequiresNativeUserItem(t *testing.T) {
	p, r := start(t, runner.Spec{})
	sender := p.(runner.MailSender)
	r.state(model.StateIdle)
	for _, tc := range []struct{ text, receipt string }{
		{"first chat mail", "submitted"},
		{"without user item", "unconfirmed"},
	} {
		ids := []string{"id-1", "id-2"}
		if err := sender.SendMail(tc.text, ids); err != nil {
			t.Fatal(err)
		}
		ev := r.until("mail receipt", func(ev runner.Event) bool { return ev.Kind == runner.EvMailDelivery })
		if ev.Delivery != tc.receipt || !slices.Equal(ev.MessageIDs, ids) {
			t.Fatalf("mail %q: %+v", tc.text, ev)
		}
		r.state(model.StateIdle)
	}
}

func TestChatMailTimeoutAllowsLateNativeReceipt(t *testing.T) {
	mail := &mailTurn{ids: []string{"mail"}, requestID: "request", turnID: "turn", text: "message",
		seen: make(map[string]bool), finished: make(map[string]bool)}
	p := &process{parser: &parser{threadID: "thread", mail: mail}, events: make(chan runner.Event, 2)}
	p.mu.Lock()
	mail.timer = time.AfterFunc(time.Millisecond, func() { p.expireMail(mail) })
	p.mu.Unlock()
	select {
	case ev := <-p.events:
		if ev.Delivery != "unconfirmed" || !slices.Equal(ev.MessageIDs, mail.ids) {
			t.Fatal(ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no bounded unconfirmed receipt")
	}
	var o out
	p.mu.Lock()
	p.parser.mailItem(&o, wireItemNote{ThreadID: "thread", TurnID: "turn", Item: wireItem{
		ID: "item", Type: "userMessage", Content: []any{map[string]any{"type": "text", "text": "message"}},
	}})
	p.mu.Unlock()
	if len(o.events) != 1 || o.events[0].Delivery != "submitted" || !slices.Equal(o.events[0].MessageIDs, mail.ids) {
		t.Fatalf("late exact item did not advance receipt: %+v", o.events)
	}
}

func TestChatMailSubmissionPrecedesResultWithLateTurnResponse(t *testing.T) {
	p, r := start(t, runner.Spec{})
	r.state(model.StateIdle)
	if err := p.(runner.MailSender).SendMail("result before turn acknowledgment", []string{"mail"}); err != nil {
		t.Fatal(err)
	}
	receipt := r.until("correlated submission before result and Idle", func(ev runner.Event) bool {
		if (ev.Kind == runner.EvTimeline && ev.Entry.Kind == model.EntryResult) ||
			(ev.Kind == runner.EvState && ev.State == model.StateIdle) {
			t.Fatalf("turn completed before the mail receipt: %+v", ev)
		}
		return ev.Kind == runner.EvMailDelivery
	})
	if receipt.Delivery != "submitted" || !slices.Equal(receipt.MessageIDs, []string{"mail"}) {
		t.Fatal(receipt)
	}
	if result := r.result(); result.Text != "early result" {
		t.Fatal(result)
	}
	r.state(model.StateIdle)
}

func TestChatMailBindsEarlyUserItemToRequestTurn(t *testing.T) {
	p := parser{
		log: slog.Default(), nextID: func() string { return "request" },
		threadID: "thread", ready: true, items: make(map[string]wireItem),
		mail: &mailTurn{ids: []string{"mail"}, seen: make(map[string]bool), finished: make(map[string]bool)},
	}
	var sent out
	p.send(&sent, "exact text")
	item := func(threadID, turnID, text string) out {
		return p.line(mustLine(map[string]any{"method": "item/completed", "params": map[string]any{
			"threadId": threadID, "turnId": turnID,
			"item": map[string]any{"id": "item", "type": "userMessage", "content": textInput(text)},
		}}))
	}
	assertNoReceipt := func(o out) {
		t.Helper()
		for _, ev := range o.events {
			if ev.Kind == runner.EvMailDelivery {
				t.Fatalf("unexpected receipt %+v", ev)
			}
		}
	}
	assertNoReceipt(item("thread", "old-turn", "exact text"))
	assertNoReceipt(item("wrong-thread", "new-turn", "exact text"))
	assertNoReceipt(item("thread", "new-turn", "inexact text"))
	assertNoReceipt(item("thread", "new-turn", "exact text"))
	o := p.line(response(json.RawMessage(`"turn-request"`), map[string]any{"turn": map[string]any{"id": "new-turn"}}))
	if len(o.events) != 1 || o.events[0].Kind != runner.EvMailDelivery || o.events[0].Delivery != "submitted" {
		t.Fatalf("expected exactly one submission receipt, got %+v", o.events)
	}
	assertNoReceipt(item("thread", "new-turn", "exact text"))
}

func TestChatMailIgnoresCompletionFromPreviousTurn(t *testing.T) {
	p := parser{
		log: slog.Default(), nextID: func() string { return "request" }, threadID: "thread", ready: true,
		mail: &mailTurn{ids: []string{"mail"}, seen: make(map[string]bool), finished: make(map[string]bool)},
	}
	var sent out
	p.send(&sent, "exact text")
	complete := func(turn string) out {
		return p.line(mustLine(map[string]any{"method": "turn/completed", "params": map[string]any{
			"threadId": "thread", "turn": map[string]any{"id": turn, "status": "failed", "error": map[string]any{"message": turn + " failed"}},
		}}))
	}
	if got := complete("previous"); len(got.events) != 0 {
		t.Fatalf("previous completion escaped before response: %+v", got.events)
	}
	o := p.line(response(json.RawMessage(`"turn-request"`), map[string]any{"turn": map[string]any{
		"id": "new", "items": []any{map[string]any{"id": "item", "type": "userMessage", "content": textInput("exact text")}},
	}}))
	if len(o.events) != 1 || o.events[0].Delivery != "submitted" || !p.busy || p.turnID != "new" {
		t.Fatalf("response released unrelated completion or changed the active turn: %+v", o.events)
	}
	if got := complete("previous"); len(got.events) != 0 || !p.busy {
		t.Fatalf("stale completion escaped after response: %+v", got.events)
	}
	foreign := p.line(mustLine(map[string]any{"method": "turn/started", "params": map[string]any{
		"threadId": "another-thread", "turn": map[string]any{"id": "foreign-turn"},
	}}))
	if len(foreign.events) != 0 || p.turnID != "new" || !p.busy {
		t.Fatalf("foreign start affected active mail turn: %+v", foreign.events)
	}
	foreign = p.line(mustLine(map[string]any{"method": "item/completed", "params": map[string]any{
		"threadId": "another-thread", "turnId": "foreign-turn", "item": map[string]any{"id": "foreign-item", "type": "agentMessage", "text": "wrong result"},
	}}))
	if len(foreign.events) != 0 || p.lastText != "" {
		t.Fatalf("foreign item affected active mail turn: %+v", foreign.events)
	}
	for _, ev := range complete("new").events {
		if ev.Entry != nil && ev.Entry.Kind == model.EntryResult && ev.Entry.Text == "new failed" {
			return
		}
	}
	t.Fatal("active turn completion was not emitted")
}
