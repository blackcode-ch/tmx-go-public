package codex

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

// TestStopEndsBlockedReadOnConfirmedDeadChild reproduces the wedge seen in production: the
// harness process has exited, but something else (an orphaned descendant that inherited the
// stdout handle, as happens by default on Windows, or simply the child left unreaped on Unix)
// still holds the write end of its stdout pipe open. run's read of that pipe never sees EOF on
// its own, so reaping (cmd.Wait, which is what actually confirms and -- on Unix -- collects the
// exit) must not depend on that read completing first.
func TestStopEndsBlockedReadOnConfirmedDeadChild(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "TMXG_FAKE_CODEX=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close() // EOF: the fake app-server exits at once (left unreaped on purpose)

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() // stands in for a descendant that kept the handle open

	p := &process{
		cmd:    cmd,
		events: make(chan runner.Event, EventBuffer),
		stderr: &tailBuffer{max: stderrTail},
		done:   make(chan struct{}),
		parser: &parser{pending: map[string]pendingReq{}, items: map[string]wireItem{}},
	}
	go p.run(pr)

	begin := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(begin); elapsed > 8*time.Second {
		t.Fatalf("Stop blocked for %v against an already-dead child", elapsed)
	}
	select {
	case <-p.done:
	default:
		t.Fatal("Stop returned before run's event loop ended")
	}
}
