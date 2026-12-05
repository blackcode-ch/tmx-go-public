package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/store"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/fake"
)

func TestBootResumesLeadConversationsBeforeWorkers(t *testing.T) {
	for _, shutdown := range []string{"orderly", "abrupt"} {
		t.Run(shutdown, func(t *testing.T) {
			e := newEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSeatBootHelper$")
			cmd.Env = append(os.Environ(), "TMX_TEST_BOOT_SHUTDOWN="+shutdown)
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			var log bytes.Buffer
			cmd.Stdout = &log
			cmd.Stderr = &log
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(e.home, "running.json")
			if shutdown == "abrupt" {
				for {
					if _, err := os.Stat(ready); err == nil {
						break
					}
					select {
					case <-ctx.Done():
						_ = cmd.Wait()
						t.Fatalf("boot preparation: %s", log.String())
					case <-time.After(20 * time.Millisecond):
					}
				}
				if err = cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			}
			err = cmd.Wait()
			if shutdown == "orderly" && err != nil {
				t.Fatalf("orderly shutdown: %v %s", err, log.String())
			}
			raw, err := os.ReadFile(ready)
			if err != nil {
				t.Fatal(err)
			}
			var fixture bootFixture
			if err = json.Unmarshal(raw, &fixture); err != nil {
				t.Fatal(err)
			}
			sessions := fixture.Sessions
			workerID := fixture.Worker
			if len(sessions) != 3 || workerID == "" {
				t.Fatal(fixture)
			}
			for id, s := range sessions {
				a, err := e.st.GetAgent(id)
				if err != nil || a.Desired != "running" || a.SessionID != s {
					t.Fatalf("persisted running intent lost: %s %+v %v", id, a, err)
				}
			}
			resumed := e.fleet()
			var bootLog bytes.Buffer
			resumed.log = slog.New(slog.NewJSONHandler(&bootLog, nil))
			cap := &fakeRes{max: 4}
			resumed.opts.Resources = cap
			var starts []time.Time
			e.chat.OnStart = func(*fake.Process) { starts = append(starts, time.Now()) }
			if err := resumed.Start(); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"forge-ops-lead", "release-b-lead", "voice-chat-lead", "early-worker", "intentionally-stopped"} {
				wantDecision, wantOutcome := "selected", "started"
				if name == "early-worker" {
					wantOutcome = "queued"
				}
				if name == "intentionally-stopped" {
					wantDecision, wantOutcome = "skipped", ""
				}
				decisions, outcomes := 0, 0
				for _, line := range strings.Split(strings.TrimSpace(bootLog.String()), "\n") {
					var row map[string]any
					if err := json.Unmarshal([]byte(line), &row); err != nil {
						t.Fatal(err)
					}
					if row["agent"] != name {
						continue
					}
					switch row["msg"] {
					case "boot seat selection":
						if row["decision"] != wantDecision || row["desired"] == nil || row["state"] == nil || row["reason"] == "" {
							t.Fatal(row)
						}
						decisions++
						t.Log(line)
					case "boot seat outcome":
						if row["outcome"] != wantOutcome || row["reason"] == "" {
							t.Fatal(row)
						}
						outcomes++
						t.Log(line)
					}
				}
				if decisions != 1 || (wantOutcome != "" && outcomes != 1) || (wantOutcome == "" && outcomes != 0) {
					t.Fatalf("%s logged decisions=%d outcomes=%d", name, decisions, outcomes)
				}
			}
			for id, s := range sessions {
				if got := e.chat.Last(id).Spec.SessionID; got != s {
					t.Fatalf("%s resumed %q want %q", id, got, s)
				}
			}
			if len(starts) != 4 {
				t.Fatalf("expected head and three leads; starts=%d", len(starts))
			}
			for i := 1; i < len(starts); i++ {
				if starts[i].Sub(starts[i-1]) < 200*time.Millisecond {
					t.Fatalf("unstaggered boots: %v", starts)
				}
			}
			w := mustAgent(t, resumed, workerID)
			if w.State != model.StateQueued || w.Desired != "running" {
				t.Fatalf("worker lost its place: %+v", w)
			}
			cap.setMax(5)
			resumed.PumpQueue()
			if w = mustAgent(t, resumed, w.ID); w.PID <= 0 {
				t.Fatal("worker did not start after capacity returned")
			}
		})
	}
}

type bootFixture struct {
	Sessions map[string]string
	Worker   string
}

func TestSeatBootHelper(t *testing.T) {
	shutdown := os.Getenv("TMX_TEST_BOOT_SHUTDOWN")
	if shutdown == "" {
		return
	}
	home := os.Getenv(config.EnvHome)
	paths := config.Paths{Home: home}
	st, err := store.Open(paths.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := &env{t: t, home: home, workspace: filepath.Join(home, "workspace"), st: st, chat: fake.New(), term: fake.New()}
	first := e.started()
	sessions := map[string]string{}
	var worker model.Agent
	for _, name := range []string{"forge-ops", "release-b", "voice-chat"} {
		proj, err := first.CreateProject(OwnerCaller, ProjectRequest{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		a := mustAgent(t, first, name+"-lead")
		s := newUUID()
		sessions[a.ID] = s
		p := e.chat.Last(a.ID)
		p.Emit(runner.Event{Kind: runner.EvSession, SessionID: s})
		p.Turn("recorded answer", 0, 1)
		waitState(t, first, a.ID, model.StateIdle)
		if worker.ID == "" {
			worker, err = first.LaunchAgent(OwnerCaller, LaunchRequest{Name: "early-worker", ProjectID: proj.ID})
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	stopped, err := first.LaunchAgent(OwnerCaller, LaunchRequest{Name: "intentionally-stopped", ProjectID: worker.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.StopAgent(OwnerCaller, stopped.ID); err != nil {
		t.Fatal(err)
	}
	if shutdown == "orderly" {
		if err := first.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(bootFixture{sessions, worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(home, "running.json.tmp")
	if err = os.WriteFile(tmp, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(tmp, filepath.Join(home, "running.json")); err != nil {
		t.Fatal(err)
	}
	if shutdown == "abrupt" {
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}
