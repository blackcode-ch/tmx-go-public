package fleet

import (
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
)

func TestTerminalLaunchPromptPrecedesQueuedOwnerInput(t *testing.T) {
	for _, h := range []model.Harness{model.HarnessClaude, model.HarnessCodex, model.HarnessOpenCode, model.HarnessGemini, model.HarnessPi, model.HarnessShell} {
		t.Run(string(h), func(t *testing.T) {
			e := newUnguardedEnv(t)
			e.ext = fakeClaudeExt(t)
			f := e.started()
			initial := "first launch line\nsecond launch line"
			if h == model.HarnessShell {
				initial = "echo launch-first"
			}
			a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{
				ProjectID: workerProject(t, f), Name: "terminal-start", Harness: h,
				Mode: model.ModeTerminal, Prompt: initial,
			})
			if err != nil {
				t.Fatal(err)
			}
			p := e.term.Last(a.ID)
			if p == nil {
				t.Fatal("terminal process did not start")
			}
			initialWrites := 1
			if h == model.HarnessGemini {
				initialWrites = 0
				if !strings.HasSuffix(p.Spec.InitialPrompt, initial) {
					t.Fatal("initial launch input missing from Gemini argv prompt")
				}
			}
			if got := p.Sent(); len(got) != initialWrites || initialWrites == 1 && !strings.Contains(got[0], initial) {
				t.Fatal("initial launch input was not sent exactly once before idle")
			}
			f.mu.Lock()
			ready := ownerTurnReady(f.agents[a.ID])
			f.mu.Unlock()
			if ready {
				t.Fatal("starting terminal was ready for the queued owner turn")
			}
			if _, err := f.SendMessage(OwnerCaller, SendRequest{To: a.ID, Body: "owner follow-up"}); err != nil {
				t.Fatal(err)
			}
			if len(p.Sent()) != initialWrites {
				t.Fatal("terminal submitted queued input before idle")
			}
			p.State(model.StateIdle)
			eventually(t, "owner follow-up", func() bool { return len(p.Sent()) > initialWrites })
			got := p.Sent()
			if len(got) != initialWrites+1 || !strings.Contains(got[initialWrites], "owner follow-up") {
				t.Fatal("owner follow-up did not follow the initial launch input exactly once")
			}
		})
	}
}

// The inbox is available mid-turn; inspecting it as owner must not consume mail.
// A reply waits for the next Idle boundary just like a new send.
func TestMailInboxAndReplyAcrossIdleBoundary(t *testing.T) {
	for _, hold := range []string{"busy", "typing", "unknown"} {
		t.Run(hold, func(t *testing.T) {
			e := newUnguardedEnv(t)
			f := e.started()
			a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "recipient", Mode: model.ModeTerminal})
			if err != nil {
				t.Fatal(err)
			}
			b, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "sender"})
			if err != nil {
				t.Fatal(err)
			}
			p := e.term.Last(a.ID)
			orig, err := f.SendMessage(AgentCaller(a.ID), SendRequest{To: b.ID, Body: "question"})
			if err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			r := f.agents[a.ID]
			switch hold {
			case "busy":
				r.a.State = model.StateWorking
			case "unknown":
				r.a.State = model.StateStarting
			case "typing":
				r.a.State = model.StateIdle
				r.humanInputAt = time.Now()
			}
			f.mu.Unlock()
			first, err := f.SendMessage(AgentCaller(b.ID), SendRequest{To: a.ID, Body: "new mail"})
			if err != nil {
				t.Fatal(err)
			}
			reply, err := f.SendMessage(AgentCaller(b.ID), SendRequest{ReplyTo: orig.ID, Body: "answer"})
			if err != nil {
				t.Fatal(err)
			}
			sentAtIdle := 0
			if hold == "typing" {
				// Recent typing restricts raw controls, not mail at Idle.
				sentAtIdle = 1
			}
			if (first.State == model.MsgQueued) != (sentAtIdle == 0) || reply.State != model.MsgQueued || len(p.Sent()) != sentAtIdle {
				t.Fatalf("unexpected initial admission: first=%s reply=%s writes=%d", first.State, reply.State, len(p.Sent()))
			}
			msgs, err := f.Messages(OwnerCaller, a.ID, 0)
			if err != nil || len(msgs) != 3 {
				t.Fatalf("owner inbox: %v %v", msgs, err)
			}
			for _, m := range msgs {
				if m.To == a.ID && m.State == model.MsgRead {
					t.Fatalf("owner inspection read recipient mail: %+v", m)
				}
			}
			msgs, err = f.Messages(AgentCaller(a.ID), "", 0)
			if err != nil || len(msgs) != 3 {
				t.Fatalf("recipient inbox: %v %v", msgs, err)
			}
			for n := sentAtIdle; n < 2; n++ {
				f.mu.Lock()
				r.a.State = model.StateIdle
				f.mu.Unlock()
				f.tryDeliver(a.ID)
				if len(p.Sent()) != n+1 {
					t.Fatal("Idle did not admit exactly one message")
				}
			}
			if sent := p.Sent(); !strings.Contains(sent[0], "new mail") || !strings.Contains(sent[1], "answer") {
				t.Fatal(sent)
			}
			for _, id := range []string{first.ID, reply.ID} {
				eventually(t, "native receipt", func() bool {
					m, err := f.message(id)
					return err == nil && m.DeliveredAt > 0
				})
			}
			msgs, err = f.Messages(AgentCaller(a.ID), "", 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range msgs {
				if m.To == a.ID && m.State != model.MsgRead {
					t.Fatalf("unread: %+v", m)
				}
			}
			f.tryDeliver(a.ID)
			if len(p.Sent()) != 2 {
				t.Fatal("mail delivered twice")
			}
		})
	}
}
