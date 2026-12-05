package term

import (
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/harness"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner/term/screen"
)

func TestManagedCodexStartupOnlyOpensRestricted(t *testing.T) {
	p, _ := settleTestProcess(t)
	p.w.info, _ = harness.Get(model.HarnessCodex)
	p.w.spec.AgentMachine = true
	p.w.spec.CodexGuardHome = "managed"
	p.w.ready = false
	p.w.scr.Write([]byte("\x1b[2J\x1b[HFolder access\r\n› 1. Open restricted\r\n  2. Back to Agent Command Center"))
	d := p.w.classify()
	if d.State != screen.Trust {
		t.Fatalf("expected a trust menu, got %+v", d)
	}
	if choice, ok := p.w.gateFor(d); !ok || choice != "Open restricted" {
		t.Fatalf("expected restricted choice, got %q (%v)", choice, ok)
	}
	p.w.ready = true
	if _, ok := p.w.gateFor(d); ok {
		t.Fatal("answered a trust prompt after startup")
	}
	frame := "  Folder access\n  C:\\Users\\agents\\workspace\n\n  Config, hooks, and exec policies from untrusted folders stay disabled.\n\n› 1. Open restricted\n  2. Back to Agent Command Center\n\n  enter continue · esc back" + strings.Repeat("\n", 40)
	d = screen.Classify(strings.Split(frame, "\n"), p.w.info.Patterns, 0)
	p.w.ready = false
	if choice, ok := p.w.gateFor(d); !ok || choice != "Open restricted" {
		t.Fatalf("padded native folder frame did not open restricted: %+v", d)
	}
	p.w.scr.Write([]byte("\x1b[2J\x1b[H" + strings.ReplaceAll(strings.TrimRight(frame, "\n"), "\n", "\r\n")))
	p.w.ready = true
	d = p.w.classify()
	if choice, ok := p.w.gateFor(d); !ok || choice != "Open restricted" {
		t.Fatalf("startup overlay after early Idle did not open restricted: %+v", d)
	}
	p.w.humanInputAt = time.Now()
	if _, ok := p.w.gateFor(d); ok {
		t.Fatal("answered a delayed trust prompt after operator input")
	}
}

func TestCodexStartupMailWaitsForComposerWithoutDismissal(t *testing.T) {
	p, pty := settleTestProcess(t)
	p.w.info, _ = harness.Get(model.HarnessCodex)
	p.w.info.SubmitDelay = time.Millisecond
	p.state, p.w.ready = model.StateStarting, false
	close(pty.release)
	drainOwnerWritesStarted(p, pty)
	p.w.scr.Write([]byte("\x1b[2J\x1b[HStarting Codex"))
	if err := p.SendMail("hello", []string{"first"}); err != nil {
		t.Fatal(err)
	}
	p.w.scr.Write([]byte("\x1b[2J\x1b[HTrust this folder?\r\n› 1. Trust and continue\r\n  2. Open restricted"))
	p.w.evaluate()
	noOwnerWrite(t, pty)
	p.w.scr.Write([]byte("\x1b[2J\x1b[H› \x1b[2mAsk Codex to do anything\x1b[0m\r\n\r\n  GPT-6.2-Sol default · ~\\work"))
	p.w.idleSince = time.Now().Add(-time.Second)
	p.w.evaluate()
	expectOwnerWrite(t, pty, "hello")
	expectOwnerWrite(t, pty, "\r")
	finishOwnerSubmission(t, p)
	noOwnerWrite(t, pty)
}

func TestCodexFoldedPasteRetriesOnce(t *testing.T) {
	p, pty := settleTestProcess(t)
	p.w.info, _ = harness.Get(model.HarnessCodex)
	close(pty.release)
	drainOwnerWritesStarted(p, pty)
	p.w.scr.Write([]byte("\x1b[2J\x1b[H› [Pasted Content 9988 chars]\r\n\r\n  GPT-6.2-Sol default · ~\\work"))
	chip := p.w.pendingCodexPaste()
	if chip == "" {
		t.Fatal("folded paste was not detected")
	}
	out := make(chan string, 1)
	go func() { out <- p.w.confirmCodexPaste(chip, true) }()
	expectOwnerWrite(t, pty, "\r")
	if stage := <-out; stage != "unconfirmed" || !p.w.mailPasteHeld {
		t.Fatalf("persistent chip: stage=%s held=%v", stage, p.w.mailPasteHeld)
	}
	noOwnerWrite(t, pty)
}

func TestClaudeLaunchPromptWaitsForComposerThenSubmitsOnce(t *testing.T) {
	p, pty := settleTestProcess(t)
	p.state = model.StateStarting
	p.w.ready = false
	close(pty.release)
	drainOwnerWritesStarted(p, pty)
	p.w.scr.Write([]byte("\x1b[2J\x1b[HStarting Claude"))
	if err := p.SendLaunchPrompt("first line\nsecond line"); err != nil {
		t.Fatal(err)
	}
	p.w.evaluate()
	noOwnerWrite(t, pty)
	if p.state != model.StateStarting {
		t.Fatalf("launch without a composer reported %s", p.state)
	}

	p.w.scr.Write([]byte("\x1b[2J\x1b[H\x1b[?2004h" + claudeBox("")))
	p.w.idleSince = time.Now().Add(-time.Second)
	p.w.evaluate()
	expectOwnerWrite(t, pty, "\x1b[200~first line\rsecond line\x1b[201~")
	expectOwnerWrite(t, pty, "\r")
	finishOwnerSubmission(t, p)
	p.w.pumpMail()
	noOwnerWrite(t, pty)
}
