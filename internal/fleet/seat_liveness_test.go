package fleet

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/fake"
	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
)

func TestSeatFrozenHelper(t *testing.T) {
	if os.Getenv("TMX_SEAT_TEST_CHILD") == "1" {
		fmt.Fprintln(os.Stdout, "harness-ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

type blockedHarness struct {
	runner.Process
	child   *exec.Cmd
	hung    chan struct{}
	entered chan struct{}
}

func (p *blockedHarness) PID() int { return p.child.Process.Pid }
func (p *blockedHarness) Stop(ctx context.Context) error {
	if p.hung != nil {
		close(p.entered)
		<-p.hung
		return nil
	}
	_ = p.child.Process.Kill()
	return p.Process.Stop(ctx)
}

type blockedRunner struct {
	*fake.Runner
	t *testing.T
}

func (r blockedRunner) Start(ctx context.Context, s runner.Spec) (runner.Process, error) {
	p, err := r.Runner.Start(ctx, s)
	if err != nil || !strings.HasPrefix(s.Name, "wedged-") {
		return p, err
	}
	child := exec.Command(os.Args[0], "-test.run=^TestSeatFrozenHelper$")
	child.Env = append(os.Environ(), "TMX_SEAT_TEST_CHILD=1")
	input, err := child.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := child.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = child.Start(); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
		return nil, err
	}
	if s.SessionID != "" {
		native := p.(*fake.Process)
		native.Emit(runner.Event{Kind: runner.EvOutput, Output: []byte(line)})
		native.State(model.StateIdle)
	}
	sysinfo.RegisterChild(child.Process.Pid, false)
	reaped := make(chan struct{})
	go func() { _ = child.Wait(); close(reaped) }()
	r.t.Cleanup(func() { input.Close(); _ = child.Process.Kill(); <-reaped; p.Stop(context.Background()) })
	b := &blockedHarness{Process: p, child: child}
	if (s.Name == "wedged-restart" || s.Name == "wedged-frozen") && s.SessionID == "" {
		b.entered = make(chan struct{})
		b.hung = make(chan struct{})
		r.t.Cleanup(func() { close(b.hung) })
	}
	return b, nil
}

func TestSeatWatchdogRealProcesses(t *testing.T) {
	raw, err := os.ReadFile("testdata/seat-liveness/seat-state.json")
	if err != nil {
		t.Fatal(err)
	}
	var wedge model.Agent
	if err = json.Unmarshal(raw, &wedge); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeFile(t, filepath.Join(home, ".codex", "sessions", "2026", "11", "23", "rollout-2026-11-23T14-21-14-"+wedge.SessionID+".jsonl"), `{"type":"session_meta"}`+"\n")
	e := newUnguardedEnv(t)
	e.chatRunner = blockedRunner{e.chat, t}
	f := e.started()
	f.mu.Lock()
	f.opts.Watch = &config.WatchConfig{StallSeconds: map[string]int{"codex": 2}}
	f.mu.Unlock()
	head := mustAgent(t, f, "head")
	e.chat.Last(head.ID).State(model.StateIdle)
	seats := map[string]model.Agent{}
	for _, kind := range []string{"dead", "frozen", "stopped", "restart"} {
		a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "wedged-" + kind, Harness: wedge.Harness})
		if err != nil {
			t.Fatal(err)
		}
		p := e.chat.Last(a.ID)
		p.Emit(runner.Event{Kind: runner.EvSession, SessionID: wedge.SessionID})
		p.State(wedge.State)
		waitState(t, f, a.Name, model.StateWorking)
		f.mu.Lock()
		r := f.agents[a.ID]
		b, ok := r.proc.(*blockedHarness)
		if !ok {
			f.mu.Unlock()
			t.Fatalf("unexpected harness %T", r.proc)
		}
		child := b.child.Process
		if kind == "stopped" {
			r.a.Desired = wedge.Desired
		}

		f.mu.Unlock()
		if kind == "dead" {
			m, err := f.SendMessage(AgentCaller(head.ID), SendRequest{To: a.ID, Body: "queued-wedge-regression"})
			if err != nil || m.ID == "" {
				t.Fatalf("queue mail: %v", err)
			}
		}
		if kind == "restart" {
			go func() { _, _ = f.RestartAgent(OwnerCaller, a.ID) }()
			select {
			case <-b.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("restart did not enter Stop")
			}
		}
		if kind != "frozen" {
			if err := child.Kill(); err != nil {
				t.Fatal(err)
			}
			eventually(t, "dead seat no longer working", func() bool { return mustAgent(t, f, a.Name).State != model.StateWorking })
		}
		seats[kind] = a
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		dead, frozen := seats["dead"], seats["frozen"]
		mail := ""
		for _, m := range watchMail(t, f, head.ID) {
			mail += m.Body
		}
		if strings.Contains(strings.Join(e.chat.Last(dead.ID).Sent(), " "), "queued-wedge-regression") && e.chat.Last(seats["restart"].ID).Spec.SessionID == wedge.SessionID && strings.Contains(mail, "wedged-restart") && e.chat.Last(dead.ID).Spec.SessionID == wedge.SessionID && e.chat.Last(frozen.ID).Spec.SessionID == wedge.SessionID && strings.Contains(mail, dead.Name) && strings.Contains(mail, frozen.Name) {
			for _, kind := range []string{"restart", "frozen", "dead"} {
				a := mustAgent(t, f, seats[kind].ID)
				if a.PID == seats[kind].PID || a.PID <= 0 || !sysinfo.Alive(a.PID) {
					t.Fatalf("%s replacement is not a new live PID: %d", kind, a.PID)
				}
			}
			delivered := 0
			for _, p := range e.chat.Procs() {
				for _, msg := range p.Sent() {
					if strings.Contains(msg, "queued-wedge-regression") {
						delivered++
					}
				}
			}
			if delivered != 1 {
				t.Fatalf("queued message deliveries = %d, want one", delivered)
			}
			stopped := mustAgent(t, f, seats["stopped"].ID)
			if stopped.State != model.StateStopped || stopped.PID != 0 || stopped.Desired != "stopped" {
				t.Fatal(stopped)
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	for kind, a := range seats {
		t.Logf("%s session=%q state=%+v", kind, e.chat.Last(a.ID).Spec.SessionID, mustAgent(t, f, a.ID))
	}
	t.Logf("head mail: %+v", watchMail(t, f, head.ID))
	t.Fatal("same-session recovery and head mail did not arrive within two minutes")
}
