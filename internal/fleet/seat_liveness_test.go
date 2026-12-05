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
	started := time.Now()
	daemonPID := os.Getpid()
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
		dead := seats["dead"]
		mail := ""
		for _, m := range watchMail(t, f, head.ID) {
			mail += m.Body
		}
		ready := true
		for _, kind := range []string{"restart", "frozen", "dead"} {
			old := seats[kind]
			a := mustAgent(t, f, old.ID)
			if a.PID <= 0 || a.PID == old.PID || e.chat.Last(a.ID).Spec.SessionID != wedge.SessionID || !sysinfo.Alive(a.PID) || !strings.Contains(mail, a.Name) || !strings.Contains(timelineTexts(t, f, a.ID), "on session "+wedge.SessionID+" reported output") {
				ready = false
				break
			}
		}
		if ready && strings.Contains(strings.Join(e.chat.Last(dead.ID).Sent(), " "), "queued-wedge-regression") {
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
			for _, kind := range []string{"dead", "frozen", "restart"} {
				old := seats[kind]
				current := mustAgent(t, f, old.ID)
				t.Logf("%s: daemon=%d old_pid=%d new_pid=%d session=%s first_output=true elapsed=%s", kind, daemonPID, old.PID, current.PID, current.SessionID, time.Since(started).Round(time.Millisecond))
			}
			t.Logf("queued test mail delivered %d time(s); head inbox: %s", delivered, mail)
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

func TestReusedPIDDoesNotStopItsNewOwner(t *testing.T) {
	e := newEnv(t)
	e.chatRunner = blockedRunner{e.chat, t}
	f := e.started()
	a := launch(t, f, "wedged-reused", "")
	p := e.chat.Last(a.ID)
	p.State(model.StateWorking)
	waitState(t, f, a.ID, model.StateWorking)
	f.mu.Lock()
	r := f.agents[a.ID]
	pid := r.a.PID
	r.pidStart++
	r.mailHandoff = true
	f.mu.Unlock()
	got, err := f.StopAgent(OwnerCaller, a.ID)
	if err != nil || got.State != model.StateStopped || got.Desired != "stopped" || !sysinfo.Alive(pid) {
		t.Fatalf("reused PID was signalled or seat stuck: %+v %v", got, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.mailHandoff || r.recovery.pending {
		t.Fatal("retired seat retained a mail claim or queued a restart")
	}
}

func TestWaitingSeatGetsFullProgressWindowAfterResume(t *testing.T) {
	e := newEnv(t)
	f := e.started()
	a := launch(t, f, "approval-resume", "")
	f.mu.Lock()
	r := f.agents[a.ID]
	r.a.State = model.StateWaiting
	f.saveAgentLocked(r)
	r.lastProgress = time.Now().Add(-time.Hour)
	f.mu.Unlock()
	f.checkSeatLiveness(time.Now())
	f.mu.Lock()
	r.a.State = model.StateWorking
	f.saveAgentLocked(r)
	f.mu.Unlock()
	f.checkSeatLiveness(time.Now())
	if got := mustAgent(t, f, a.ID); got.State != model.StateWorking || got.PID != a.PID {
		t.Fatal(got)
	}
}

func TestSeatMeasuresSilentToolIO(t *testing.T) {
	pid := os.Getpid()
	rows, err := sysinfo.Procs()
	if err != nil {
		t.Fatal(err)
	}
	r := agentRec{a: model.Agent{PID: pid}, pidStart: sysinfo.ProcessStart(pid)}
	r.recordUsage(seatUsage(rows, pid))
	file, err := os.CreateTemp(t.TempDir(), "tool-work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(make([]byte, 2<<20)); err != nil {
		t.Fatal(err)
	}
	if err = file.Sync(); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if !r.recordUsage(seatUsage(rows, pid)) {
		t.Fatal("silent disk activity did not count as progress")
	}
}
