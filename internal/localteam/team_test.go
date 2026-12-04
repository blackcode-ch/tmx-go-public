package localteam

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
	_ "github.com/blackcode-ch/tmx-go/internal/testenv"
)

func TestNativeTeam(t *testing.T) {
	for _, mode := range []string{"done", "memory_done", "ollama_done", "round_cap", "wall_budget"} {
		t.Run(mode, func(t *testing.T) {
			working := make(chan struct{})
			ollama := mode == "ollama_done"
			memory := mode == "memory_done"
			success := mode == "done" || memory || ollama
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedRoute := "/v1/chat/completions"
				if ollama {
					expectedRoute = "/api/chat"
				}
				if r.URL.Path != expectedRoute {
					t.Errorf("request route %q, want %q", r.URL.Path, expectedRoute)
				}
				var req struct {
					Messages []struct {
						Content, Role string
						ToolName      string `json:"tool_name"`
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					http.Error(w, "bad request", 400)
					return
				}
				system := req.Messages[0].Content
				last := req.Messages[len(req.Messages)-1]
				reply := ""
				var calls []map[string]any
				switch {
				case last.Role == "tool":
					reply = "Draft is in draft.txt."
					switch {
					case memory && len(req.Messages) == 4:
						if last.Content != "draft.txt" {
							t.Errorf("unexpected native write result %q", last.Content)
						}
						expiry := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
						args, _ := json.Marshal(map[string]string{"text": "cobalt kite", "expires_at": expiry})
						calls = []map[string]any{{"type": "function", "function": map[string]string{"name": "memory_teach", "arguments": string(args)}}}
					case memory && len(req.Messages) == 6:
						if strings.HasPrefix(last.Content, "Tool error:") {
							t.Errorf("memory teach failed: %q", last.Content)
						}
						calls = []map[string]any{{"type": "function", "function": map[string]string{"name": "memory_recall", "arguments": `{"query":"cobalt kite"}`}}}
					case memory:
						if !strings.Contains(last.Content, "cobalt kite") || strings.HasPrefix(last.Content, "Tool error:") {
							t.Errorf("memory recall failed: %q", last.Content)
						}
					default:
						if last.Content != "draft.txt" {
							t.Errorf("unexpected native tool result %q", last.Content)
						}
					}
				case strings.HasPrefix(system, "You are team-lead."):
					switch {
					case strings.Contains(last.Content, "Plan from"):
						if mode == "wall_budget" {
							close(working)
							<-r.Context().Done()
							return
						}
						reply = "Write the requested output in draft.txt."
					case strings.Contains(last.Content, "reply READY"):
						reply = "READY"
						if mode == "round_cap" {
							reply = "TASK: Revise draft.txt."
						}
					default:
						reply = "DONE"
					}
				case strings.HasPrefix(system, "You are team-maker."):
					calls = []map[string]any{{"id": "write", "type": "function", "function": map[string]string{"name": "write", "arguments": `{"path":"draft.txt","text":"cobalt kite"}`}}}
				case strings.HasPrefix(system, "You are team-critic."):
					reply = "Draft matches the spec."
				case strings.HasPrefix(system, "You are team-tester."):
					reply = "Content check passed."
				case strings.HasPrefix(system, "You are team-integrator."):
					reply = "cobalt kite"
				default:
					t.Errorf("unexpected role %q", system)
					http.Error(w, "unexpected role", 400)
					return
				}
				if ollama {
					var nativeCalls []map[string]any
					if len(calls) > 0 {
						nativeCalls = []map[string]any{{"function": map[string]any{"name": "write", "arguments": map[string]string{"path": "draft.txt", "text": "cobalt kite"}}}}
					}
					if last.Role == "tool" {
						// The second native Ollama request must carry the originating tool name.
						if last.ToolName != "write" {
							t.Errorf("Ollama tool_name = %q", last.ToolName)
						}
					}
					if err := json.NewEncoder(w).Encode(map[string]any{
						"message":    map[string]any{"role": "assistant", "content": reply, "tool_calls": nativeCalls},
						"eval_count": 5, "prompt_eval_duration": 1000000, "eval_duration": 2000000,
					}); err != nil {
						t.Error(err)
					}
					return
				}
				err := json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply, "tool_calls": calls}}},
					"usage":   map[string]int{"completion_tokens": 5},
					"timings": map[string]float64{"prompt_ms": 1, "predicted_ms": 2},
				})
				if err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			work := t.TempDir()
			if err := os.WriteFile(filepath.Join(work, "task.md"), []byte("Return cobalt kite."), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			budget := 10 * time.Second
			if mode == "wall_budget" {
				budget = 5 * time.Second
			}
			endpoint := server.URL + "/v1"
			if memory {
				t.Setenv(config.EnvLocalBaseURL, endpoint)
				endpoint = ""
			}
			result, err := Run(ctx, Options{Workspace: work, State: t.TempDir(), Endpoint: endpoint, Model: "synthetic", Budget: budget, MaxTokens: 128, OllamaTimings: ollama})
			if mode == "wall_budget" {
				select {
				case <-working:
				default:
					t.Fatal("budget expired before the model request")
				}
				if err == nil {
					t.Fatal("wall budget should return a deadline error")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			expectedStop := mode
			if success {
				expectedStop = "done"
			}
			if result.Stop != expectedStop || result.Success != success || len(result.Seats) != 5 || result.Thread == "" {
				t.Fatalf("unexpected result %+v", result)
			}
			data, err := os.ReadFile(filepath.Join(work, "team-result.json"))
			if err != nil {
				t.Fatal(err)
			}
			var saved Result
			if err := json.Unmarshal(data, &saved); err != nil || saved.Stop != expectedStop {
				t.Fatalf("saved result: %s, %v", data, err)
			}
			if mode == "round_cap" && (saved.Rounds != 10 || saved.Mails != 41) {
				t.Fatalf("bad cap result: %+v", saved)
			}
			if success {
				turns, calls := 8, 1
				if memory {
					turns, calls = 10, 3
				}
				if saved.Rounds != 1 || saved.Mails != 7 || saved.Total.Turns != turns || saved.Total.Calls != calls || *saved.UsefulTokens != 5 {
					t.Fatalf("bad metrics: %+v", saved)
				}
				if saved.Total.PromptSeconds == nil || saved.Total.GenerateSeconds == nil || *saved.Total.PromptSeconds < 0.0079 || *saved.Total.GenerateSeconds < 0.0159 {
					t.Fatalf("missing backend timings: %+v", saved.Total)
				}
				final, err := os.ReadFile(filepath.Join(work, "team-final.md"))
				if err != nil || string(final) != "cobalt kite\n" {
					t.Fatalf("bad final %q, %v", final, err)
				}
			}
		})
	}
}
