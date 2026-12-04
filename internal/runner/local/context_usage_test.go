package local

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestContextAndRealTimingsAreJournaled(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		ollama           bool
		eval             int
	}{
		{"llama", "/v1/chat/completions", `{"choices":[{"message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":1200,"completion_tokens":32},"timings":{"prompt_n":200,"cache_n":1000,"prompt_ms":12.5,"predicted_ms":32}}`, false, 200},
		{"ollama", "/api/chat", `{"message":{"role":"assistant","content":"done"},"prompt_eval_count":200,"eval_count":32,"prompt_eval_duration":12500000,"eval_duration":32000000}`, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Errorf("path=%s want %s", r.URL.Path, tc.path)
				}
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r := Runner{BaseURL: server.URL + "/v1", JournalDir: t.TempDir()}
			raw, err := r.Start(ctx, runner.Spec{AgentID: "fixture", Model: "fixture", Cwd: t.TempDir(), LocalOllamaTimings: tc.ollama, LocalContextWindow: 32768})
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Stop(ctx)
			if err := raw.Send("finish"); err != nil {
				t.Fatal(err)
			}
			usage := waitEvent(t, raw, runner.EvContext).Context
			result := waitEvent(t, raw, runner.EvResult).Recovery
			if usage.TurnID != result.TurnID || usage.ContextWindow != 32768 || usage.Estimated != tc.ollama ||
				(!tc.ollama && usage.ContextUsed != 1200) {
				t.Fatalf("context=%+v result=%+v", usage, result)
			}
			if err := raw.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			p := raw.(*process)
			j, err := openJournal(p.journal.file.Name(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer j.file.Close()
			var stored *ModelSample
			for _, row := range j.rows {
				if row.Kind == "model_call" {
					stored = row.Sample
				}
			}
			if stored == nil || *stored.PromptMS != 12.5 || *stored.GenerateMS != 32 || *stored.EvaluatedPromptTokens != tc.eval ||
				(!tc.ollama && *stored.CacheTokens != 1000) {
				t.Fatalf("sample %+v", stored)
			}
		})
	}
}
