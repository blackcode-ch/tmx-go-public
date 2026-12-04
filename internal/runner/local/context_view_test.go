package local

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestContextPromptKeepsWholeEntriesForStablePrefix(t *testing.T) {
	view := contextView{}
	for i := 1; i <= 10; i++ {
		view.entries = append(view.entries, contextEntry{Index: i, Role: "user", Text: strings.Repeat("a", 1800)})
	}
	first := view.prompt()
	view.entries = append(view.entries, contextEntry{Index: 11, Role: "assistant", Text: "short reply"})
	second := view.prompt()
	if len(second) > 12<<10 || !strings.HasPrefix(second, strings.TrimSuffix(first, "]")+",") {
		t.Fatalf("adding a short reply should preserve the serialized prefix within the budget: %d and %d bytes", len(first), len(second))
	}
}

func TestContextWorkOrderRebuildsAndResumesSameTurn(t *testing.T) {
	reached := make(chan struct{})
	var attempts atomic.Int32
	tool := func(w http.ResponseWriter, name, key, value string) {
		raw, _ := json.Marshal(map[string]string{key: value})
		respond(w, message{Role: "assistant", Calls: []call{{Type: "function", Function: function{Name: name, Arguments: string(raw)}}}})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Messages []message }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		last := input.Messages[len(input.Messages)-1]
		switch last.Content {
		case "DROP_MARKER":
			respond(w, message{Role: "assistant", Content: "OLD_SUMMARY"})
		case "KEEP_MARKER":
			respond(w, message{Role: "assistant", Content: "keep reply"})
		case "edit earlier context":
			if !strings.Contains(input.Messages[0].Content, "OLD_SUMMARY") {
				t.Error("prior context missing")
			}
			tool(w, "ctx_list", "after", "0")
		case "Context updated. Continuing the turn with the rebuilt context.":
			raw, _ := json.Marshal(input.Messages)
			serialized := string(raw)
			if strings.Contains(serialized, "DROP_MARKER") || strings.Contains(serialized, "OLD_SUMMARY") ||
				!strings.Contains(input.Messages[0].Content, "NEW_SUMMARY") ||
				!strings.Contains(input.Messages[0].Content, "KEEP_MARKER") {
				t.Errorf("work order failed to rebuild the request: %s", serialized)
			}
			if attempts.Add(1) == 1 {
				close(reached)
				<-r.Context().Done()
				return
			}
			respond(w, message{Role: "assistant", Content: "finished rebuilt turn"})
		default:
			var entries []contextEntry
			if last.Role != "tool" || json.Unmarshal([]byte(last.Content), &entries) != nil {
				t.Errorf("unknown step: %+v", last)
				return
			}
			var edits []contextEdit
			for _, entry := range entries {
				switch entry.Text {
				case "DROP_MARKER":
					edits = append(edits, contextEdit{Index: entry.Index, Action: "drop"})
				case "OLD_SUMMARY":
					edits = append(edits, contextEdit{Index: entry.Index, Action: "summarise", Summary: "NEW_SUMMARY"})
				case "KEEP_MARKER":
					edits = append(edits, contextEdit{Index: entry.Index, Action: "keep"})
				}
			}
			if len(edits) != 3 {
				t.Errorf("expected numbered entries: %+v", entries)
				return
			}
			order, _ := json.Marshal(edits)
			tool(w, contextOrderTool, "order", string(order))
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	r := Runner{BaseURL: server.URL, JournalDir: t.TempDir()}
	spec := runner.Spec{AgentID: "context-seat", Model: "fixture", Cwd: t.TempDir()}
	proc, err := r.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Stop(ctx)
	for _, prompt := range []string{"DROP_MARKER", "KEEP_MARKER"} {
		if err := proc.Send(prompt); err != nil {
			t.Fatal(err)
		}
		waitEvent(t, proc, runner.EvResult)
	}
	if err := proc.Send("edit earlier context"); err != nil {
		t.Fatal(err)
	}
	admitted := waitEvent(t, proc, runner.EvInputAccepted).Recovery
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal("rebuilt request missing")
	}
	if err := proc.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	resumed, err := r.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Stop(ctx)
	for {
		result := waitEvent(t, resumed, runner.EvResult).Recovery
		if result.TurnID != admitted.TurnID {
			continue
		}
		if result.Detail.Status != runner.TurnCompleted || result.Detail.ReceiptID != admitted.Detail.ReceiptID {
			t.Fatalf("result %+v", result)
		}
		break
	}
	orders := 0
	for _, row := range resumed.(*process).snapshot() {
		if row.Turn == admitted.TurnID && row.Kind == "context_order" {
			orders++
		}
	}
	if orders != 1 || attempts.Load() != 2 {
		t.Fatalf("orders=%d resumed model attempts=%d", orders, attempts.Load())
	}
}
