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
