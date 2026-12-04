package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/blackcode-ch/tmx-go/internal/client"
)

// memorySession builds a bare Tools (no fleet lookup needed) talking to a fake daemon that
// serves only /api/memory*, and connects an in-memory MCP client to it.
func memorySession(t *testing.T, handler http.HandlerFunc) (*sdk.ClientSession, *[]*http.Request) {
	t.Helper()
	var reqs []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := r
		reqs = append(reqs, b)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	tl := &Tools{c: client.New(srv.URL, "agent-token"), agentID: "a1"}
	s := sdk.NewServer(&sdk.Implementation{Name: "tmx-test", Version: "1"}, nil)
	tl.registerMemory(s)
	ct, st := sdk.NewInMemoryTransports()
	ctx := t.Context()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, &reqs
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := json.Marshal(v)
	w.Write(b)
}

func TestMemorySaveNew(t *testing.T) {
	cs, reqs := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/memory" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["text"] != "owner prefers short replies" || body["kind"] != "preference" {
			t.Fatalf("body: %+v", body)
		}
		writeJSON(w, http.StatusCreated, Memory{ID: "m_abc", Scope: "global", Status: "active"})
	})
	out := mustOK(t, cs, "memory_save", map[string]any{"text": "owner prefers short replies", "kind": "preference"})
	if out != "Saved [m_abc] (global, active)" {
		t.Fatalf("out: %q", out)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests: %d", len(*reqs))
	}
}

func TestMemorySaveProposed(t *testing.T) {
	cs, _ := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusCreated, Memory{ID: "m_p1", Scope: "project", Status: "proposed"})
	})
	out := mustOK(t, cs, "memory_save", map[string]any{"text": "x"})
	if out != "Saved [m_p1] (project, proposed) — waiting for the owner's approval" {
		t.Fatalf("out: %q", out)
	}
}

func TestMemorySaveDuplicate(t *testing.T) {
	cs, _ := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, Memory{ID: "m_dup", Scope: "global", Status: "active"})
	})
	out := mustOK(t, cs, "memory_save", map[string]any{"text": "x"})
	if out != "Already in memory [m_dup]" {
		t.Fatalf("out: %q", out)
	}
}

func TestMemorySaveForbidden(t *testing.T) {
	cs, _ := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "workers may not write global memory"})
	})
	out, isErr := call(t, cs, "memory_save", map[string]any{"text": "x"})
	if !isErr || !strings.Contains(out, "workers may not write global memory") {
		t.Fatalf("isErr=%v out=%q", isErr, out)
	}
}

func TestMemorySearch(t *testing.T) {
	cs, reqs := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/memory" {
			t.Fatalf("path: %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("q") != "deploy" || q.Get("scope") != "project" || q.Get("limit") != "5" || q.Get("status") != "active" {
			t.Fatalf("query: %s", r.URL.RawQuery)
		}
		writeJSON(w, http.StatusOK, map[string]any{"memories": []Memory{
			{ID: "m_1", Kind: "gotcha", Text: "deploy needs --force on Fridays", By: "lead", CreatedAt: 1700000000000, Pinned: true, Scope: "project", ProjectName: "Shop"},
		}})
	})
	out := mustOK(t, cs, "memory_search", map[string]any{"query": "deploy", "scope": "project", "limit": 5})
	if !strings.HasPrefix(out, Untrusted) {
		t.Fatalf("missing untrusted prefix: %q", out)
	}
	if !strings.Contains(out, "[m_1] gotcha · deploy needs --force on Fridays (lead,") ||
		!strings.Contains(out, "· pinned") || !strings.Contains(out, "· project Shop") {
		t.Fatalf("out: %q", out)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests: %d", len(*reqs))
	}
}

func TestMemorySearchEmpty(t *testing.T) {
	cs, _ := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"memories": []Memory{}})
	})
	out := mustOK(t, cs, "memory_search", nil)
	if out != Untrusted+"\nNo memories match." {
		t.Fatalf("out: %q", out)
	}
}

func TestMemorySearchDefaultLimit(t *testing.T) {
	cs, _ := memorySession(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "10" {
			t.Fatalf("limit: %s", r.URL.RawQuery)
		}
		writeJSON(w, http.StatusOK, map[string]any{"memories": []Memory{}})
	})
	mustOK(t, cs, "memory_search", nil)
}
