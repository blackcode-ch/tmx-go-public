package fleet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
)

func localAuditModel(t *testing.T, pause func(*http.Request) bool) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", 400)
			return
		}
		last := req.Messages[len(req.Messages)-1]
		name := ""
		answer := "Finished"
		var args map[string]string
		switch len(req.Messages) {
		case 2:
			if strings.Contains(last.Content, "startup readiness fixture") {
				answer = "Startup complete"
				break
			}
			if !strings.Contains(last.Content, "audit request") {
				t.Errorf("unexpected prompt %q", last.Content)
			}
			name, args = "write_receipt", map[string]string{"path": "receipt.md", "text": "Audit done"}
		case 4:
			if last.Content != "receipt.md" {
				t.Errorf("receipt tool returned %q", last.Content)
			}
			name, args = "thread_add", map[string]string{"text": "Audit filed in receipt.md"}
		case 6:
			firstLine, _, _ := strings.Cut(req.Messages[1].Content, "\n")
			name, args = "mail_reply", map[string]string{"message_id": strings.TrimPrefix(firstLine, "Incoming tmx message IDs: "), "body": "Receipt: receipt.md"}
		case 8:
			if last.Role != "tool" || strings.HasPrefix(last.Content, "Tool error:") {
				t.Errorf("mail tool returned %q", last.Content)
			}
			if pause != nil && pause(r) {
				return
			}
		default:
			t.Errorf("unexpected transcript length %d", len(req.Messages))
		}
		m := map[string]any{"role": "assistant", "content": answer}
		if name != "" {
			m["content"] = ""
			body, _ := json.Marshal(args)
			m["tool_calls"] = []map[string]any{{"id": "test-call", "type": "function", "function": map[string]string{"name": name, "arguments": string(body)}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": m}}})
	}
}

func TestLocalHarnessMailReceipt(t *testing.T) {
	server := httptest.NewServer(localAuditModel(t, nil))
	defer server.Close()
	e := newEnv(t)
	e.chatRunner = runner.ByHarness{
		model.HarnessClaude: e.chat,
		model.HarnessLocal:  &local.Runner{JournalDir: filepath.Join(e.home, "local-harness"), BaseURL: server.URL + "/v1"},
	}
	f := e.started()
	project := workerProject(t, f)
	seat, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: project, Name: "native", Harness: model.HarnessLocal, Model: "fake", Prompt: "startup readiness fixture"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "startup completed and seat waiting", func() bool {
		a, _ := f.Agent(seat.ID)
		if a.State != model.StateIdle {
			return false
		}
		rows, _ := f.Timeline(seat.ID, 0, 100)
		for _, row := range rows {
			if row.Kind == model.EntryAssistant && row.Text == "Startup complete" {
				return true
			}
		}
		return false
	})
	sent, err := f.SendMessage(OwnerCaller, SendRequest{To: seat.ID, Body: "audit request"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "native turn completion", func() bool {
		rows, _ := f.Timeline(seat.ID, 0, 100)
		for _, row := range rows {
			if row.Kind == model.EntryAssistant && row.Text == "Finished" {
				return true
			}
		}
		return false
	})
	receipt, err := os.ReadFile(filepath.Join(seat.Cwd, "receipt.md"))
	if err != nil || string(receipt) != "Audit done" {
		t.Fatalf("receipt %q, %v", receipt, err)
	}
	msgs, err := f.Messages(OwnerCaller, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs {
		if m.ReplyTo == sent.ID && m.Body == "Receipt: receipt.md" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing receipt reply")
	}
	incoming, err := e.st.GetMessage(sent.ID)
	if err != nil || incoming.Receipt != "accepted" {
		t.Fatalf("missing durable acceptance: %q, %v", incoming.Receipt, err)
	}
	_, rows, err := f.Log(AgentCaller(seat.ID), "")
	if err != nil || len(rows) == 0 || rows[len(rows)-1].Text != "Audit filed in receipt.md" {
		t.Fatalf("missing Matrix result: %v, %v", rows, err)
	}
}
