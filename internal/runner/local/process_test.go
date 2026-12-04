package local

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func respond(w http.ResponseWriter, m message) {
	json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": m}}})
}

func waitEvent(t *testing.T, p runner.Process, kind runner.EventKind) runner.Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-p.Events():
			if !ok {
				t.Fatalf("process closed before %s", kind)
			}
			if e.Kind == kind {
				return e
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", kind)
		}
	}
}

func TestLocalModelToolsAndReplay(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Error(r.URL.Path)
		}
		var input struct{ Messages []message }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		switch requests.Add(1) {
		case 1:
			respond(w, message{Role: "assistant", Content: `{"tool":"write_receipt","arguments":{"path":"audit/receipt.md","text":"audit"}}`})
		case 2:
			if last := input.Messages[len(input.Messages)-1]; last.Role != "tool" || last.Content != "audit/receipt.md" {
				t.Errorf("unexpected tool result %+v", last)
			}
			respond(w, message{Role: "assistant", Calls: []call{{Type: "function", Function: function{Name: "read", Arguments: `{"path":"audit/receipt.md"}`}}}})
		default:
			if last := input.Messages[len(input.Messages)-1]; last.Content != "audit" {
				t.Errorf("unexpected read %+v", last)
			}
			respond(w, message{Role: "assistant", Content: "Finished"})
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	r := Runner{JournalDir: t.TempDir(), BaseURL: server.URL + "/v1"}
	spec := runner.Spec{AgentID: "seat", Model: "fake", Cwd: root}
	p, err := r.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(ctx)
	if err := p.(runner.MailSender).SendMail("audit", []string{"mail-1"}); err != nil {
		t.Fatal(err)
	}
	accepted := waitEvent(t, p, runner.EvInputAccepted).Recovery
	if result := waitEvent(t, p, runner.EvResult).Recovery; result.TurnID != accepted.TurnID || result.Detail.Status != runner.TurnCompleted {
		t.Fatalf("unexpected result %+v", result)
	}
	if b, err := os.ReadFile(filepath.Join(root, "audit", "receipt.md")); err != nil || string(b) != "audit" {
		t.Fatalf("receipt %q, %v", b, err)
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	resumed, err := r.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Stop(ctx)
	if err := resumed.(runner.MailSender).SendMail("audit", []string{"mail-1"}); err != nil {
		t.Fatal(err)
	}
	replay := waitEvent(t, resumed, runner.EvInputAccepted).Recovery
	if *replay != *accepted {
		t.Fatalf("replayed different admission: %+v", replay)
	}
	if terminal := waitEvent(t, resumed, runner.EvResult).Recovery; terminal.TurnID != accepted.TurnID || terminal.Detail.ReceiptID != accepted.Detail.ReceiptID {
		t.Fatalf("replayed result: %+v", terminal)
	}
	waitEvent(t, resumed, runner.EvWaiting)
	if requests.Load() != 3 {
		t.Fatalf("duplicated completed turn")
	}
}

func TestRestartRetriesEffectWithSameKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Messages []message }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input.Messages[len(input.Messages)-1].Role == "tool" {
			respond(w, message{Role: "assistant", Content: "Done"})
			return
		}
		respond(w, message{Role: "assistant", Calls: []call{{Type: "function", Function: function{Name: "mail_send", Arguments: `{"to":"lead","body":"receipt"}`}}}})
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	keys := make(chan string, 2)
	r := Runner{JournalDir: t.TempDir(), BaseURL: server.URL, Effect: func(ctx context.Context, _, key, _ string, _ json.RawMessage) (string, error) {
		keys <- key
		<-ctx.Done()
		return "", ctx.Err()
	}}
	spec := runner.Spec{AgentID: "seat", Model: "fake", Cwd: t.TempDir()}
	p, err := r.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(ctx)
	if err := p.Send("send"); err != nil {
		t.Fatal(err)
	}
	accepted := waitEvent(t, p, runner.EvInputAccepted).Recovery
	var first string
	select {
	case first = <-keys:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.Effect = func(_ context.Context, _, key, _ string, _ json.RawMessage) (string, error) {
		keys <- key
		return "existing receipt", nil
	}
	resumed, err := r.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Stop(ctx)
	result := waitEvent(t, resumed, runner.EvResult).Recovery
	if result.TurnID != accepted.TurnID || result.Detail.Status != runner.TurnCompleted {
		t.Fatalf("unexpected resumed result %+v", result)
	}
	if second := <-keys; first != second || !strings.HasPrefix(first, accepted.TurnID) {
		t.Fatalf("effect key changed %q to %q", first, second)
	}
}
