package local

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestGemmaTextToolCall(t *testing.T) {
	for _, test := range []struct {
		name, response string
		malformed      bool
	}{
		{"prose", `I'll read it. {"tool":"read","arguments":{"path":"a{b}.txt"}} Then I'll review it.`, false},
		{"openai name", `{"name":"read","arguments":{"path":"a.txt"}}`, false},
		{"args alias", `{"tool":"read","args":{"path":"a.txt"}}`, false},
		{"missing arguments", `{"tool":"read"}`, true},
		{"flat arguments", `{"tool":"read","path":"a.txt"}`, true},
		{"single quotes", `{'tool':'read','args':{'path':'a.txt'}}`, true},
		{"raw Gemma", `<start_function_call>call:read{path:"a.txt"}<end_function_call>`, true},
		{"unfinished tail", `I'll read it. {`, true},
		{"multiple calls", `{"tool":"read","args":{}} {"name":"read","arguments":{}}`, true},
		{"fenced", "Here is the call.\n```json\n{\"tool\":\"read\",\"arguments\":{\"path\":\"a.txt\"}}\n```", false},
		{"string arguments", `{"tool":"read","arguments":"{\"path\":\"a.txt\"}"}`, true},
		{"trailing comma", `{"tool":"read","arguments":{"path":"a.txt",}}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, ok, err := textCall(test.response)
			if test.malformed {
				if err == nil || ok {
					t.Fatalf("malformed call accepted: %+v", c)
				}
				return
			}
			if !ok || err != nil || c.Function.Name != "read" {
				t.Fatalf("call=%+v ok=%v err=%v", c, ok, err)
			}
		})
	}
}

func TestIncompleteModelReplyFailsAfterOneCorrection(t *testing.T) {
	for _, tc := range []struct{ name, content, finish string }{
		{"empty", "", "stop"}, {"truncated", "Partial answer", "length"}, {"reasoning only", "", "length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": message{Role: "assistant", Content: tc.content}, "finish_reason": tc.finish}}})
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r := Runner{JournalDir: t.TempDir(), BaseURL: server.URL}
			p, err := r.Start(ctx, runner.Spec{AgentID: "seat", Model: "fake", Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Stop(ctx)
			if err := p.Send("answer"); err != nil {
				t.Fatal(err)
			}
			outcome := waitEvent(t, p, runner.EvResult).Recovery.Detail.Status
			if outcome != runner.TurnFailed || requests.Load() != 2 {
				t.Fatalf("outcome=%s requests=%d", outcome, requests.Load())
			}
		})
	}
}

func TestTruncatedToolCallsAreNotReturnedForExecution(t *testing.T) {
	for _, reply := range []message{
		{Role: "assistant", Calls: []call{{Type: "function", Function: function{Name: "read", Arguments: `{"path":"a.txt"}`}}}},
		{Role: "assistant", Content: `{"tool":"read","arguments":{"path":"a.txt"}}`},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": reply, "finish_reason": "length"}},
			})
		}))
		client := adapter{url: server.URL, model: "fake", client: server.Client()}
		got, err := client.complete(context.Background(), nil)
		server.Close()
		if len(got.Calls) != 0 || err != incompleteReply("the answer was truncated") {
			t.Fatalf("truncated response returned %+v, %v", got, err)
		}
	}
}

func TestMalformedToolCallFailsAfterOneCorrection(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 2 {
			buf, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(buf), "your tool call was malformed") {
				t.Error("missing corrective prompt")
			}
		}
		respond(w, message{Role: "assistant", Content: `{"tool":"read","arguments":"bad"}`})
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := Runner{JournalDir: t.TempDir(), BaseURL: server.URL}
	p, err := r.Start(ctx, runner.Spec{AgentID: "seat", Model: "fake", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(ctx)
	if err := p.Send("read"); err != nil {
		t.Fatal(err)
	}
	outcome := waitEvent(t, p, runner.EvResult)
	visible := waitEvent(t, p, runner.EvTimeline)
	if requests.Load() != 2 || outcome.Recovery.Detail.Status != runner.TurnFailed || !strings.Contains(visible.Entry.Text, "malformed") {
		t.Fatalf("requests=%d outcome=%+v recovery=%+v", requests.Load(), outcome, outcome.Recovery)
	}
}
