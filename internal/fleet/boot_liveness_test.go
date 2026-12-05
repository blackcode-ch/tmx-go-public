package fleet

import (
	"context"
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
			if shutdown == "orderly" {
				if err := first.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			for id, s := range sessions {
				a, err := e.st.GetAgent(id)
				if err != nil || a.Desired != "running" || a.SessionID != s {
					t.Fatalf("persisted running intent lost: %s %+v %v", id, a, err)
				}
			}
			resumed := e.fleet()
			cap := &fakeRes{max: 4}
			resumed.opts.Resources = cap
			var starts []time.Time
			e.chat.OnStart = func(*fake.Process) { starts = append(starts, time.Now()) }
			if err := resumed.Start(); err != nil {
				t.Fatal(err)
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
			w := mustAgent(t, resumed, worker.ID)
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
