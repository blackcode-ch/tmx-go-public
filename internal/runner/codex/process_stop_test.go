package codex

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
)

// quickExitProcess starts a real process (the test binary in fake-codex mode) and waits,
// without reaping it, for the OS to confirm it has exited, so its PID is a real one the OS
// now reports as dead. The real cmd.Wait() call stays inside p.run(), as in production;
// calling it from the test as well would double-Wait the same *exec.Cmd.
func quickExitProcess(t *testing.T) *exec.Cmd {
	t.Helper()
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
	_ = stdin.Close() // EOF: the fake app-server exits at once
	deadline := time.Now().Add(5 * time.Second)
	for sysinfo.Alive(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatal("quick-exit process did not exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cmd
}

// TestStopEndsBlockedReadOnConfirmedDeadChild reproduces the wedge seen in production: the
// harness process has already exited, but something else (an orphaned descendant that
// inherited the stdout handle, as happens by default on Windows) still holds the write end of
// its stdout pipe open. run's read of that pipe never sees EOF on its own, so without the
// sysinfo.Alive fallback in waitExit, Stop would block forever on <-p.done.
func TestStopEndsBlockedReadOnConfirmedDeadChild(t *testing.T) {
	cmd := quickExitProcess(t)

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() // stands in for the descendant that kept the handle open

	p := &process{
		cmd:    cmd,
		stdout: pr,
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
