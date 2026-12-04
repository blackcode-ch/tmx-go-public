package fleet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
)

func TestLocalHarnessTwoQueuedMailsAndCredentialLifecycle(t *testing.T) {
	firstWorking := make(chan struct{})
	unblock := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(firstWorking)
			select {
			case <-unblock:
			case <-r.Context().Done():
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": "Finished"}}}})
	}))
	defer server.Close()
	e := newEnv(t)
	e.chatRunner = runner.ByHarness{model.HarnessClaude: e.chat, model.HarnessLocal: &local.Runner{
		JournalDir: filepath.Join(e.home, "local-harness"), BaseURL: server.URL,
	}}
	f := e.started()
	seat, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "two-mails", Harness: model.HarnessLocal, Model: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	path := f.localAgentCredential(seat.ID)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(data))
	if caller, ok := f.CallerForToken(token); !ok || caller.AgentID != seat.ID {
		t.Fatal("credential does not authenticate the local seat")
	}
	if _, err := f.StopAgent(OwnerCaller, seat.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("credential survived stop: %v", err)
	}
	if _, ok := f.CallerForToken(token); ok {
		t.Fatal("stopped credential still authenticates")
	}
	var ids []string
	for _, body := range []string{strings.Repeat("x", MaxBodyBytes), "second mail"} {
		msg, err := f.SendMessage(OwnerCaller, SendRequest{To: seat.ID, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, msg.ID)
	}
	if _, err := f.StartAgent(OwnerCaller, seat.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstWorking:
	case <-time.After(5 * time.Second):
		t.Fatal("large first mail did not reach the model")
	}
	f.mu.Lock()
	rec := f.agents[seat.ID]
	proc := rec.proc
	f.mu.Unlock()
	if f.handleEvent(rec, proc, runner.Event{Kind: runner.EvState, State: model.StateIdle}) {
		t.Fatal("buffered idle reopened mail while first turn runs")
	}
	f.tryDeliver(seat.ID)
	second, err := e.st.GetMessage(ids[1])
	if err != nil || second.State != model.MsgQueued {
		t.Fatalf("second mail should still be queued: %s %v", second.State, err)
	}
	close(unblock)
	eventually(t, "both queued mails completed", func() bool {
		rows, _ := e.st.RecoveryRecords(seat.ID, 0, 100)
		seen := map[string]bool{}
		for _, row := range rows {
			if row.Envelope.Kind == runner.EvResult && row.Envelope.Detail.Status == runner.TurnCompleted {
				seen[row.Envelope.DeliveryID] = true
			}
		}
		return seen[ids[0]] && seen[ids[1]]
	})
}
