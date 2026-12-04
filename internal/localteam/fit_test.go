package localteam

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
)

func TestFiveSeatFit(t *testing.T) {
	const marker = "cobalt-kite-47"
	var first atomic.Int32
	allReady := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		role := strings.TrimSuffix(strings.Fields(req.Messages[0].Content)[2], ".")
		var tool string
		var args map[string]string
		switch len(req.Messages) {
		case 2:
			if first.Add(1) == 5 {
				close(allReady)
			}
			select {
			case <-allReady:
			case <-r.Context().Done():
				return
			}
			tool, args = "read", map[string]string{"path": "inputs/marker.txt"}
		case 4:
			if role == maker || role == integrator {
				tool, args = "write", map[string]string{"path": role + ".txt", "text": marker}
			}
		}
		reply := map[string]any{"role": "assistant", "content": marker}
		if tool != "" {
			argv, err := json.Marshal(args)
			if err != nil {
				t.Error(err)
				return
			}
			reply["content"] = ""
			reply["tool_calls"] = []map[string]any{{"type": "function", "function": map[string]string{"name": tool, "arguments": string(argv)}}}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": reply}}}); err != nil {
			t.Error(err)
		}
	}))
	defer provider.Close()
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "inputs"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"task.md": "Fit smoke", "inputs/marker.txt": marker} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Run(context.Background(), Options{Workspace: work, State: t.TempDir(),
		Endpoint: provider.URL + "/v1", Model: "fixture", Budget: 20 * time.Second, MaxTokens: 128, FitSmoke: true})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success || !result.FitSmoke || result.Stop != "fit_passed" || result.PeakModelRequests != 5 ||
		result.Mails != 5 || result.Total.Calls != 7 || result.Total.Turns != 12 {
		t.Fatalf("bad fit evidence: %+v", result)
	}
}
