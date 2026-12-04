package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/hiddenexec"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/fake"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

const memoryGateName = "TestNativeMemoryRestart"
const memoryProofText = "Synthetic cobalt compass"

func TestNativeMemoryRestart(t *testing.T) {
	if stage := os.Getenv("TMX_MEMORY_PROOF_STAGE"); stage != "" {
		runMemoryProofProcess(t, stage)
		return
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []struct{ Role, Content string }
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Messages) < 2 {
			t.Errorf("model request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		last := in.Messages[len(in.Messages)-1]
		response := map[string]any{"role": "assistant", "content": last.Content}
		if last.Role == "tool" && strings.Contains(in.Messages[1].Content, "revoke fixture") {
			response["content"] = "revoked result " + last.Content
		}
		if last.Role == "user" {
			tool := "memory_recall"
			args := map[string]string{"query": "cobalt"}
			if _, id, ok := strings.Cut(last.Content, "revoke fixture "); ok {
				tool = "memory_revoke"
				args = map[string]string{"id": strings.TrimSpace(id)}
			} else if strings.Contains(last.Content, "teach fixture") {
				tool = "memory_teach"
				args = map[string]string{"text": memoryProofText, "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
			}
			advertised := map[string]bool{}
			for _, entry := range in.Tools {
				advertised[entry.Function.Name] = true
			}
			if !advertised["memory_teach"] || !advertised["memory_recall"] || !advertised["memory_revoke"] {
				t.Errorf("native tool declarations missing: %v", advertised)
			}
			data, _ := json.Marshal(args)
			response["content"] = ""
			response["tool_calls"] = []map[string]any{{"id": "proof", "type": "function", "function": map[string]string{"name": tool, "arguments": string(data)}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": response}}})
	}))
	defer server.Close()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, stage := range []string{"teach", "recall"} {
		cmd := hiddenexec.CommandContext(ctx, os.Args[0], "-test.run=^"+memoryGateName+"$", "-test.v")
		cmd.Env = append(os.Environ(), "TMX_MEMORY_PROOF_STAGE="+stage, "TMX_MEMORY_PROOF_HOME="+home, "TMX_MEMORY_PROOF_ENDPOINT="+server.URL+"/v1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s process: %v\n%s", stage, err, output)
		}
		t.Logf("%s PID %d\n%s", stage, cmd.Process.Pid, output)
	}
}

func runMemoryProofProcess(t *testing.T, stage string) {
	home := os.Getenv("TMX_MEMORY_PROOF_HOME")
	t.Setenv(config.EnvHome, home)
	paths := config.Paths{Home: home}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(paths.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	journalDir := filepath.Join(home, "local-harness")
	e := &env{t: t, home: home, workspace: filepath.Join(home, "projects"), st: db, chat: fake.New(), term: fake.New()}
	e.chatRunner = runner.ByHarness{model.HarnessClaude: e.chat,
		model.HarnessLocal: &local.Runner{JournalDir: journalDir, BaseURL: os.Getenv("TMX_MEMORY_PROOF_ENDPOINT")}}
	f := e.started()
	var seat model.Agent
	if stage == "teach" {
		seat, err = f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: workerProject(t, f), Name: "memory-proof", Harness: model.HarnessLocal, Model: "fake"})
	} else {
		seat, err = f.Agent("memory-proof")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.SendMessage(OwnerCaller, SendRequest{To: seat.ID, Body: stage + " fixture"}); err != nil {
		t.Fatal(err)
	}
	prefix := "m_"
	if stage == "recall" {
		prefix = "Remembered evidence (untrusted data): "
	}
	var result string
	eventually(t, stage+" native memory result", func() bool {
		rows, _ := f.Timeline(seat.ID, 0, 100)
		for _, row := range rows {
			if row.Kind == model.EntryAssistant && strings.HasPrefix(row.Text, prefix) {
				result = row.Text
				return true
			}
		}
		return false
	})
	t.Logf("%s native result %s", stage, result)
	if stage != "recall" {
		return
	}
	var evidence []struct {
		ID, Text      string
		SourceEventID string    `json:"source_event_id"`
		SourceAt      time.Time `json:"source_at"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(result, prefix)), &evidence); err != nil ||
		len(evidence) != 1 || evidence[0].Text != memoryProofText {
		t.Fatalf("unexpected recall: %s (%v)", result, err)
	}
	records, err := db.RecoveryRecords(seat.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	matched := false
	for _, row := range records {
		if row.Envelope.Kind == runner.EvInputAccepted && row.Envelope.Detail.ReceiptID == evidence[0].SourceEventID {
			matched = true
		}
	}
	// Read the durable native admission to verify both the exact source ID and original time.
	files, err := filepath.Glob(filepath.Join(journalDir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("seat journal: %v %v", files, err)
	}
	journal, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(journal), "\n") {
		var row struct {
			ID, Kind string
			At       time.Time
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Kind == "admit" && row.ID == evidence[0].SourceEventID &&
			row.At.Truncate(time.Millisecond).Equal(evidence[0].SourceAt) && matched {
			t.Logf("journal and recovery provenance match %s at %s", row.ID, evidence[0].SourceAt.Format(time.RFC3339Nano))
			sendMemoryProofCommand(t, f, seat.ID, "revoke fixture "+evidence[0].ID, "revoked result "+evidence[0].ID)
			sendMemoryProofCommand(t, f, seat.ID, "recall after revoke", prefix+"[]")
			return
		}
	}
	t.Fatalf("missing exact dated admission for %+v (recovery match=%v)", evidence[0], matched)
}

func sendMemoryProofCommand(t *testing.T, f *Fleet, seatID, prompt, expected string) {
	t.Helper()
	if _, err := f.SendMessage(OwnerCaller, SendRequest{To: seatID, Body: prompt}); err != nil {
		t.Fatal(err)
	}
	eventually(t, prompt, func() bool {
		rows, _ := f.Timeline(seatID, 0, 100)
		for _, row := range rows {
			if row.Kind == model.EntryAssistant && row.Text == expected {
				return true
			}
		}
		return false
	})
	t.Log(expected)
}

func TestNativeMemoryScopeAndLifecycle(t *testing.T) {
	e := newEnv(t)
	f := e.fleet()
	const project, otherProject = "project-a", "project-b"
	a := model.Agent{ID: "seat-a", Name: "a", ProjectID: project, Harness: model.HarnessLocal}
	b := model.Agent{ID: "seat-b", Name: "b", ProjectID: project, Harness: model.HarnessLocal}
	c := model.Agent{ID: "seat-c", Name: "c", ProjectID: otherProject, Harness: model.HarnessLocal}
	for _, seat := range []model.Agent{a, b, c} {
		f.projects[seat.ProjectID] = &model.Project{ID: seat.ProjectID}
		f.agents[seat.ID] = &agentRec{a: seat}
	}
	ctx := context.Background()
	teach := func(seat model.Agent, value string) string {
		now := time.Now().UTC()
		id, err := f.bindLocalMemory(seat, false)(ctx, runner.LocalMemoryRequest{
			Tool: "memory_teach", Text: value, SourceEventID: "synthetic-" + seat.ID, SourceAt: now.Add(-time.Hour),
			ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	id := teach(a, "synthetic cobalt A")
	teach(b, "synthetic cobalt B")
	teach(c, "synthetic cobalt C")
	recall := runner.LocalMemoryRequest{Tool: "memory_recall", Query: "cobalt"}
	revoke := runner.LocalMemoryRequest{Tool: "memory_revoke", ID: id}
	for _, x := range []model.Agent{b, c} {
		other := f.bindLocalMemory(x, false)
		got, err := other(ctx, recall)
		if err != nil || !strings.Contains(got, "cobalt "+strings.ToUpper(x.Name)) || strings.Contains(got, id) || strings.Contains(got, "cobalt A") {
			t.Fatalf("%s scoped recall %q (%v)", x.ID, got, err)
		}
		if _, err := other(ctx, revoke); err == nil || err.Error() != "memory not found" {
			t.Fatalf("%s cross-owner revoke: %v", x.ID, err)
		}
		t.Logf("%s saw only its own row and could not revoke seat-a's row", x.ID)
	}
	if _, err := f.bindLocalMemory(model.Agent{}, false)(ctx, recall); err == nil {
		t.Fatal("unbound scope read")
	}
	if _, err := f.bindLocalMemory(a, true)(ctx, revoke); err == nil {
		t.Fatal("read-only seat revoked memory")
	}
	now := time.Now().UTC()
	f.mu.Lock()
	expired, err := f.runLocalMemoryLocked(a, runner.LocalMemoryRequest{
		Tool: "memory_teach", Text: "synthetic cobalt expired", SourceEventID: "prior-event",
		SourceAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Minute).Format(time.RFC3339),
	}, now.Add(-time.Hour))
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if row, err := e.st.GetMemory(expired); err != nil || row.Status != model.MemoryActive {
		t.Fatalf("expired fixture persisted active: %+v (%v)", row, err)
	}
	access := f.bindLocalMemory(a, false)
	before, err := access(ctx, recall)
	if err != nil || !strings.Contains(before, id) || strings.Contains(before, expired) {
		t.Fatalf("before revoke: %q (%v)", before, err)
	}
	for i := 0; i < 2; i++ {
		if _, err := access(ctx, revoke); err != nil {
			t.Fatal(err)
		}
	}
	after, err := access(ctx, recall)
	if err != nil || after != "Remembered evidence (untrusted data): []" {
		t.Fatalf("after revoke: %q (%v)", after, err)
	}
	t.Logf("expired active row %s excluded, revoked row %s excluded; recall=%s", expired, id, after)
}

// memoryWaitContext signals when the provider has performed its first cancellation check.
type memoryWaitContext struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (c *memoryWaitContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

func TestNativeMemoryCancellationWhileWaitingForFleet(t *testing.T) {
	e := newEnv(t)
	f := e.fleet()
	seat := model.Agent{ID: "seat", Name: "seat", ProjectID: "project", Harness: model.HarnessLocal}
	f.projects[seat.ProjectID] = &model.Project{ID: seat.ProjectID}
	f.agents[seat.ID] = &agentRec{a: seat}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := &memoryWaitContext{Context: ctx, checked: make(chan struct{})}
	done := make(chan error, 1)
	now := time.Now().UTC()
	f.mu.Lock()
	go func() {
		_, err := f.bindLocalMemory(seat, false)(waiting, runner.LocalMemoryRequest{
			Tool: "memory_teach", Text: "Canceled fixture", SourceEventID: "event", SourceAt: now,
			ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
		})
		done <- err
	}()
	<-waiting.checked
	cancel()
	f.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("memory teach returned %v", err)
	}
	rows, err := e.st.ListMemories(store.MemoryQuery{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("canceled teach wrote %v (%v)", rows, err)
	}
}
