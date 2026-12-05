package fleet

import (
	"strings"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestUrgentMailWaitsForClaudeToolTurn(t *testing.T) {
	e := newUnguardedEnv(t)
	f := e.started()
	a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "recipient", Harness: model.HarnessClaude, Mode: model.ModeChat})
	if err != nil {
		t.Fatal(err)
	}
	sender := mustAgent(t, f, "head")
	p := e.chat.Last(a.ID)
	p.State(model.StateWorking)
	waitState(t, f, a.ID, model.StateWorking)
	p.Emit(runner.Event{Kind: runner.EvTimeline, Entry: &model.TimelineEntry{Kind: model.EntryToolUse, Tool: "Bash", ToolUseID: "bash-fixture"}})
	for _, req := range []SendRequest{
		{To: a.ID, Body: "ordinary"},
		{To: a.ID, Body: "stop the task", Urgent: true},
		{To: a.ID, Body: "urgent follow-up", Urgent: true},
	} {
		if _, err := f.SendMessage(AgentCaller(sender.ID), req); err != nil {
			t.Fatal(err)
		}
	}
	if p.Interrupts() != 0 || len(p.Sent()) != 0 {
		t.Fatalf("interrupts=%d sent=%q", p.Interrupts(), p.Sent())
	}
	p.Emit(runner.Event{Kind: runner.EvTimeline, Entry: &model.TimelineEntry{Kind: model.EntryToolResult, ToolUseID: "bash-fixture", Text: "tool finished"}})
	eventually(t, "Bash result recorded", func() bool { return timelineHas(t, f, a.ID, "tool finished") })
	if len(p.Sent()) != 0 {
		t.Fatal("mail written before the turn boundary")
	}
	p.State(model.StateIdle)
	eventually(t, "agent backlog batched at the turn boundary", func() bool {
		text := lastSent(p)
		first := strings.Index(text, "stop the task")
		second := strings.Index(text, "urgent follow-up")
		third := strings.Index(text, "ordinary")
		return len(p.Sent()) == 1 && first >= 0 && first < second && second < third
	})
}

func TestOrdinaryCodexTerminalMailWaitsForIdle(t *testing.T) {
	e := newUnguardedEnv(t)
	f := e.started()
	a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "terminal-recipient", Harness: model.HarnessCodex, Mode: model.ModeTerminal})
	if err != nil {
		t.Fatal(err)
	}
	p := e.term.Last(a.ID)
	p.State(model.StateWorking)
	waitState(t, f, a.ID, model.StateWorking)
	sender := mustAgent(t, f, "head")
	m, err := f.SendMessage(AgentCaller(sender.ID), SendRequest{To: a.ID, Body: "ordinary terminal marker"})
	if err != nil || m.State != model.MsgQueued || len(p.Sent()) != 0 {
		t.Fatalf("mail entered during the previous turn: %+v %v", m, err)
	}
	p.State(model.StateIdle)
	eventually(t, "ordinary terminal delivery at Idle", func() bool {
		return len(p.Sent()) == 1 && strings.Contains(lastSent(p), "ordinary terminal marker")
	})
}

func TestTerminalMailWaitsForIdleInPriorityOrder(t *testing.T) {
	for _, harness := range []model.Harness{model.HarnessClaude, model.HarnessCodex, model.HarnessOpenCode} {
		t.Run(string(harness), func(t *testing.T) {
			e := newUnguardedEnv(t)
			f := e.started()
			a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "terminal-recipient", Harness: harness, Mode: model.ModeTerminal})
			if err != nil {
				t.Fatal(err)
			}
			p := e.term.Last(a.ID)
			p.State(model.StateWorking)
			waitState(t, f, a.ID, model.StateWorking)
			sender := mustAgent(t, f, "head")
			for _, req := range []SendRequest{
				{To: a.ID, Body: "ordinary marker"},
				{To: a.ID, Body: "urgent marker", Urgent: true},
			} {
				m, err := f.SendMessage(AgentCaller(sender.ID), req)
				if err != nil || m.State != model.MsgQueued || len(p.Sent()) != 0 {
					t.Fatalf("mail entered during the previous turn: %+v %v", m, err)
				}
			}
			p.State(model.StateIdle)
			eventually(t, "urgent mail released first", func() bool {
				return len(p.Sent()) == 1 && strings.Contains(lastSent(p), "urgent marker")
			})
			p.State(model.StateIdle)
			eventually(t, "ordinary mail released at the next boundary", func() bool {
				return len(p.Sent()) == 2 && strings.Contains(lastSent(p), "ordinary marker")
			})
		})
	}
}

func TestOwnerMessagesPreemptWorkingHead(t *testing.T) {
	e := newUnguardedEnv(t)
	f := e.started()
	head := mustAgent(t, f, "head")
	p := e.chat.Last(head.ID)
	p.State(model.StateWorking)
	waitState(t, f, head.ID, model.StateWorking)
	for _, body := range []string{"owner first", "owner second"} {
		if _, err := f.SendMessage(OwnerCaller, SendRequest{To: head.ID, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	if p.Interrupts() != 1 || len(p.Sent()) != 0 {
		t.Fatalf("before idle: interrupts=%d sent=%q", p.Interrupts(), p.Sent())
	}
	p.State(model.StateIdle)
	eventually(t, "first owner message submitted", func() bool {
		return len(p.Sent()) >= 1 && strings.Contains(p.Sent()[0], "owner first")
	})
	if p.Interrupts() != 1 || len(p.Sent()) != 1 {
		t.Fatalf("second message disturbed the first owner turn: interrupts=%d sent=%q", p.Interrupts(), p.Sent())
	}
	p.State(model.StateIdle)
	eventually(t, "second owner message submitted", func() bool {
		return len(p.Sent()) == 2 && strings.Contains(p.Sent()[1], "owner second")
	})
}

func TestHeadOwnerMailWaitsForStartupIdle(t *testing.T) {
	e := newUnguardedEnv(t)
	f := e.started()
	head := mustAgent(t, f, "head")
	p := e.chat.Last(head.ID)
	p.State(model.StateStarting)
	waitState(t, f, head.ID, model.StateStarting)
	if _, err := f.SendMessage(OwnerCaller, SendRequest{To: head.ID, Body: "startup owner first"}); err != nil {
		t.Fatal(err)
	}
	if len(p.Sent()) != 0 {
		t.Fatal("head claimed owner mail before consuming the startup idle event")
	}
	p.State(model.StateIdle)
	eventually(t, "first owner message sent after startup idle", func() bool {
		return len(p.Sent()) == 1 && strings.Contains(lastSent(p), "startup owner first")
	})
	p.State(model.StateWorking)
	waitState(t, f, head.ID, model.StateWorking)
	if _, err := f.SendMessage(OwnerCaller, SendRequest{To: head.ID, Body: "startup owner second"}); err != nil {
		t.Fatal(err)
	}
	if p.Interrupts() != 0 || len(p.Sent()) != 1 {
		t.Fatal("second owner message interrupted the first owner turn")
	}
	p.State(model.StateIdle)
	eventually(t, "second owner message sent after completion", func() bool {
		return len(p.Sent()) == 2 && strings.Contains(lastSent(p), "startup owner second")
	})
}

func TestAgentMachineDeclinesOwnerQuestions(t *testing.T) {
	e := newEnv(t)
	f := e.started()
	head := mustAgent(t, f, "head")
	p := e.chat.Last(head.ID)
	f.mu.Lock()
	f.opts.AgentMachine = true
	f.addPermissionLocked(f.agents[head.ID], p, runner.ApprovalRequest{ID: "question", Kind: model.ApprovalQuestion})
	f.mu.Unlock()
	if _, err := f.AskOwner(AgentCaller(head.ID), AskRequest{Question: "Which plan?"}); KindOf(err) != KindConflict {
		t.Fatalf("ask_owner: %v", err)
	}
	eventually(t, "harness question declined", func() bool {
		a := p.Answers()
		return len(a) == 1 && a[0].RequestID == "question" && !a[0].Decision.Allow
	})
	if pending, err := f.Approvals(model.ApprovalPending); err != nil || len(pending) != 0 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
}
