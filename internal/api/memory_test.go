package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/api/apitest"
	"github.com/blackcode-ch/tmx-go/internal/model"
)

type memoryListResult struct {
	Memories []model.Memory     `json:"memories"`
	Counts   model.MemoryCounts `json:"counts"`
}

// TestMemoryRoutesSaveDedupe: POST /api/memory is 201 for a new memory, 200 for the same
// text again with the same id, and exactly one "created" event survives.
func TestMemoryRoutesSaveDedupe(t *testing.T) {
	d := apitest.New(t)
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}
	var m model.Memory
	if s := head.do("POST", "/api/memory", map[string]any{"text": "Ship on Fridays."}, &m); s != 201 || m.Status != model.MemoryActive {
		t.Fatalf("save: %d %+v", s, m)
	}
	var m2 model.Memory
	if s := head.do("POST", "/api/memory", map[string]any{"text": "ship   on   fridays."}, &m2); s != 200 || m2.ID != m.ID {
		t.Fatalf("dedupe: %d %+v", s, m2)
	}
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	var events struct {
		Events []model.MemoryEvent `json:"events"`
	}
	owner.do("GET", "/api/memory/events", nil, &events)
	n := 0
	for _, ev := range events.Events {
		if ev.MemoryID == m.ID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("one event expected, got %d: %+v", n, events.Events)
	}
}

// TestMemoryRoutesRolePermissions: a lead cannot write global by default, can write its own
// project, cannot name another project, and a plain worker cannot write at all.
func TestMemoryRoutesRolePermissions(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	var p model.Project
	if s := owner.do("POST", "/api/projects", map[string]any{"name": "Alpha"}, &p); s != 201 {
		t.Fatalf("project: %d", s)
	}
	lead := client{t: t, base: d.URL, token: d.AgentToken(t, "alpha-lead")}
	if s := lead.do("POST", "/api/agents", map[string]any{"name": "w1"}, nil); s != 201 {
		t.Fatalf("worker launch: %d", s)
	}
	worker := client{t: t, base: d.URL, token: d.AgentToken(t, "w1")}

	if s := lead.do("POST", "/api/memory", map[string]any{"scope": "global", "text": "Lead global try."}, nil); s != 403 {
		t.Fatalf("lead global: %d", s)
	}
	var m model.Memory
	if s := lead.do("POST", "/api/memory", map[string]any{"text": "Alpha owns Postgres."}, &m); s != 201 || m.ProjectID != p.ID {
		t.Fatalf("lead own project: %d %+v", s, m)
	}
	var other model.Project
	owner.do("POST", "/api/projects", map[string]any{"name": "Beta"}, &other)
	if s := lead.do("POST", "/api/memory", map[string]any{"scope": "project", "project": other.ID, "text": "Beta uses Mongo."}, nil); s != 403 {
		t.Fatalf("lead naming another project: %d", s)
	}
	if s := worker.do("POST", "/api/memory", map[string]any{"text": "Worker tries."}, nil); s != 403 {
		t.Fatalf("worker default: %d", s)
	}
}

// TestMemoryRoutesSettingsAndApproval: PUT /api/memory/settings grants a role write access
// (a bad role is 400); switching to review turns an agent's save into a proposal the owner
// approves or rejects through PATCH.
func TestMemoryRoutesSettingsAndApproval(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	owner.do("POST", "/api/projects", map[string]any{"name": "Alpha"}, nil)
	lead := client{t: t, base: d.URL, token: d.AgentToken(t, "alpha-lead")}
	lead.do("POST", "/api/agents", map[string]any{"name": "w1"}, nil)
	worker := client{t: t, base: d.URL, token: d.AgentToken(t, "w1")}

	var settings model.MemorySettings
	if s := owner.do("GET", "/api/memory/settings", nil, &settings); s != 200 {
		t.Fatalf("get settings: %d", s)
	}
	settings.Project.Write = append(settings.Project.Write, "worker")
	if s := owner.do("PUT", "/api/memory/settings", settings, &settings); s != 200 {
		t.Fatalf("put settings: %d", s)
	}
	if s := worker.do("POST", "/api/memory", map[string]any{"text": "Worker can save now."}, nil); s != 201 {
		t.Fatalf("worker after grant: %d", s)
	}
	bad := settings
	bad.Project.Write = []string{"boss"}
	if s := owner.do("PUT", "/api/memory/settings", bad, nil); s != 400 {
		t.Fatalf("invalid role: %d", s)
	}
	if s := worker.do("PUT", "/api/memory/settings", settings, nil); s != 403 {
		t.Fatalf("agent put settings: %d", s)
	}

	settings.Approval = "review"
	owner.do("PUT", "/api/memory/settings", settings, nil)
	var proposed model.Memory
	if s := worker.do("POST", "/api/memory", map[string]any{"text": "A proposed fact."}, &proposed); s != 201 || proposed.Status != model.MemoryProposed {
		t.Fatalf("proposed: %d %+v", s, proposed)
	}
	var approved model.Memory
	if s := owner.do("PATCH", "/api/memory/"+proposed.ID, map[string]any{"status": "active"}, &approved); s != 200 || approved.Status != model.MemoryActive {
		t.Fatalf("approve: %d %+v", s, approved)
	}
	var proposed2 model.Memory
	worker.do("POST", "/api/memory", map[string]any{"text": "Another proposed fact."}, &proposed2)
	var rejected model.Memory
	if s := owner.do("PATCH", "/api/memory/"+proposed2.ID, map[string]any{"status": "rejected"}, &rejected); s != 200 || rejected.Status != model.MemoryRejected {
		t.Fatalf("reject: %d %+v", s, rejected)
	}
}

// TestMemoryRoutesOwnerOnlyAndEventsOrder: edit, pin, approve/reject, delete, restore,
// events and settings are owner-only; delete soft-deletes, restore brings it back active,
// and the events feed comes back newest first.
func TestMemoryRoutesOwnerOnlyAndEventsOrder(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}
	var m model.Memory
	head.do("POST", "/api/memory", map[string]any{"text": "Delete me via API."}, &m)

	for _, r := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", "/api/memory/" + m.ID, map[string]any{"pinned": true}},
		{"DELETE", "/api/memory/" + m.ID, nil},
		{"POST", "/api/memory/" + m.ID + "/restore", nil},
		{"GET", "/api/memory/events", nil},
		{"GET", "/api/memory/settings", nil},
		{"PUT", "/api/memory/settings", model.MemorySettings{Approval: "auto"}},
		{"GET", "/api/memory/graph/search?q=x", nil},
	} {
		if s := head.do(r.method, r.path, r.body, nil); s != 403 {
			t.Errorf("agent %s %s: %d", r.method, r.path, s)
		}
	}
	var del model.Memory
	if s := owner.do("DELETE", "/api/memory/"+m.ID, nil, &del); s != 200 || del.Status != model.MemoryDeleted {
		t.Fatalf("delete: %d %+v", s, del)
	}
	var restored model.Memory
	if s := owner.do("POST", "/api/memory/"+m.ID+"/restore", nil, &restored); s != 200 || restored.Status != model.MemoryActive {
		t.Fatalf("restore: %d %+v", s, restored)
	}
	var events struct {
		Events []model.MemoryEvent `json:"events"`
	}
	if s := owner.do("GET", "/api/memory/events", nil, &events); s != 200 || len(events.Events) < 3 {
		t.Fatalf("events: %d %+v", s, events)
	}
	if events.Events[0].Action != "restored" || events.Events[1].Action != "deleted" {
		t.Fatalf("not newest first: %+v", events.Events)
	}
}

// TestMemoryRoutesListScopes: a lead cannot GET scope=global, scope=all shows only its own
// project's memories, and the owner sees everything with correct counts.
func TestMemoryRoutesListScopes(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}
	var p model.Project
	owner.do("POST", "/api/projects", map[string]any{"name": "Alpha"}, &p)
	lead := client{t: t, base: d.URL, token: d.AgentToken(t, "alpha-lead")}

	head.do("POST", "/api/memory", map[string]any{"text": "Global fact via API."}, nil)
	lead.do("POST", "/api/memory", map[string]any{"text": "Alpha fact via API."}, nil)

	if s := lead.do("GET", "/api/memory?scope=global", nil, nil); s != 403 {
		t.Fatalf("lead global: %d", s)
	}
	var leadList memoryListResult
	if s := lead.do("GET", "/api/memory?scope=all", nil, &leadList); s != 200 {
		t.Fatalf("lead all: %d", s)
	}
	if len(leadList.Memories) != 1 {
		t.Fatalf("lead memories: %+v", leadList.Memories)
	}
	for _, m := range leadList.Memories {
		if m.Scope != model.MemoryProject || m.ProjectID != p.ID {
			t.Fatalf("lead saw outside project: %+v", m)
		}
	}
	var ownerList memoryListResult
	if s := owner.do("GET", "/api/memory?scope=all", nil, &ownerList); s != 200 || len(ownerList.Memories) != 2 ||
		ownerList.Counts.Global != 1 || ownerList.Counts.Projects[p.ID] != 1 {
		t.Fatalf("owner all: %d %+v", s, ownerList)
	}
}

// TestMemoryRoutesSearchPunctuation: FTS-breaking punctuation in ?q= never errors.
func TestMemoryRoutesSearchPunctuation(t *testing.T) {
	d := apitest.New(t)
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}
	head.do("POST", "/api/memory", map[string]any{"text": "We use C++ in the engine."}, nil)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	q := `C++ & "quotes" (x)`
	if s := owner.do("GET", "/api/memory?q="+url.QueryEscape(q), nil, nil); s != 200 {
		t.Fatalf("punctuation search: %d", s)
	}
}

// TestMemoryRoutesGraphStatsAndData: disabled never calls upstream; enabled proxies stats and
// data through, owner-only (agent -> 403), and the graph token never leaks in a response even
// on a non-2xx upstream.
func TestMemoryRoutesGraphStatsAndData(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}

	for _, path := range []string{"/api/memory/graph/stats", "/api/memory/graph/data"} {
		if s := head.do("GET", path, nil, nil); s != 403 {
			t.Errorf("agent GET %s: %d", path, s)
		}
	}

	var hits int
	off := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer off.Close()
	var stats struct {
		Enabled    bool `json:"enabled"`
		OK         bool `json:"ok"`
		TotalNodes int  `json:"total_nodes"`
		TotalEdges int  `json:"total_edges"`
	}
	if s := owner.do("GET", "/api/memory/graph/stats", nil, &stats); s != 200 || stats.Enabled || hits != 0 {
		t.Fatalf("stats disabled: %d %+v hits=%d", s, stats, hits)
	}
	var data struct {
		Enabled bool             `json:"enabled"`
		Nodes   []map[string]any `json:"nodes"`
		Edges   []map[string]any `json:"edges"`
	}
	if s := owner.do("GET", "/api/memory/graph/data", nil, &data); s != 200 || data.Enabled || len(data.Nodes) != 0 || hits != 0 {
		t.Fatalf("data disabled: %d %+v hits=%d", s, data, hits)
	}

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("route-graph-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"total_nodes":5,"total_edges":3,"nodes":[{"id":"n1","label":"L","summary":"S","created_at":"2026-01-01"}],"edges":[]}`))
	}))
	defer up.Close()
	var settings model.MemorySettings
	owner.do("GET", "/api/memory/settings", nil, &settings)
	settings.Graph.Enabled, settings.Graph.URL, settings.Graph.TokenFile = true, up.URL, tokenFile
	owner.do("PUT", "/api/memory/settings", settings, nil)

	if s := owner.do("GET", "/api/memory/graph/stats", nil, &stats); s != 200 || !stats.Enabled || !stats.OK || stats.TotalNodes != 5 || stats.TotalEdges != 3 {
		t.Fatalf("stats enabled: %d %+v", s, stats)
	}
	if s := owner.do("GET", "/api/memory/graph/data?limit=10", nil, &data); s != 200 || !data.Enabled || len(data.Nodes) != 1 {
		t.Fatalf("data enabled: %d %+v", s, data)
	}

	up500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		w.Write([]byte("leaked: route-graph-token"))
	}))
	defer up500.Close()
	settings.Graph.URL = up500.URL
	owner.do("PUT", "/api/memory/settings", settings, nil)
	var raw map[string]any
	if s := owner.do("GET", "/api/memory/graph/stats", nil, &raw); s != 200 {
		t.Fatalf("500 upstream stats: %d", s)
	}
	b, _ := json.Marshal(raw)
	if strings.Contains(string(b), "route-graph-token") {
		t.Fatalf("token leaked: %s", b)
	}
}

// TestMemoryRoutesGraphSearch: disabled never calls the upstream; enabled sends the bearer
// token and query and maps results back; the token never appears in the response even when
// the upstream echoes it in a 500 body.
func TestMemoryRoutesGraphSearch(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	var res struct {
		Enabled bool                `json:"enabled"`
		Results []map[string]string `json:"results"`
	}
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer up.Close()
	if s := owner.do("GET", "/api/memory/graph/search?q=x", nil, &res); s != 200 || res.Enabled || hits != 0 {
		t.Fatalf("disabled: %d %+v hits=%d", s, res, hits)
	}

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("api-token-abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotAuth, gotQuery string
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotQuery = r.URL.Query().Get("query")
		w.Write([]byte(`{"results":[{"fact":"owner prefers dark mode"}]}`))
	}))
	defer up2.Close()
	var settings model.MemorySettings
	owner.do("GET", "/api/memory/settings", nil, &settings)
	settings.Graph.Enabled, settings.Graph.URL, settings.Graph.TokenFile = true, up2.URL, tokenFile
	owner.do("PUT", "/api/memory/settings", settings, nil)
	if s := owner.do("GET", "/api/memory/graph/search?q=dark+mode", nil, &res); s != 200 || !res.Enabled || len(res.Results) != 1 {
		t.Fatalf("enabled: %d %+v", s, res)
	}
	if gotAuth != "Bearer api-token-abc" || gotQuery != "dark mode" {
		t.Fatalf("upstream saw auth=%q query=%q", gotAuth, gotQuery)
	}

	up3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("leaked: api-token-abc"))
	}))
	defer up3.Close()
	settings.Graph.URL = up3.URL
	owner.do("PUT", "/api/memory/settings", settings, nil)
	var raw map[string]any
	if s := owner.do("GET", "/api/memory/graph/search?q=x", nil, &raw); s != 200 {
		t.Fatalf("500 upstream: %d", s)
	}
	b, _ := json.Marshal(raw)
	if strings.Contains(string(b), "api-token-abc") {
		t.Fatalf("token leaked: %s", b)
	}
}

// TestMemoryRoutesSettingsPutMerges (BUG-4): a partial PUT /api/memory/settings body only
// changes the fields present in it; everything else (permissions, librarian, mirror, graph)
// keeps its current value instead of resetting to Go's zero value. Nested objects merge
// field by field; a present array replaces whatever was there.
func TestMemoryRoutesSettingsPutMerges(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}

	var baseline model.MemorySettings
	if s := owner.do("GET", "/api/memory/settings", nil, &baseline); s != 200 {
		t.Fatalf("get: %d", s)
	}
	// A known non-default baseline, set as one full PUT (the CLI's own GET-modify-PUT
	// pattern), so a buggy partial PUT below would have something real to wipe.
	baseline.Librarian.Enabled = true
	baseline.Librarian.Harness = "opencode"
	baseline.Librarian.Batch = 7
	baseline.Mirror = false
	baseline.Global.Write = append(baseline.Global.Write, "lead")
	if s := owner.do("PUT", "/api/memory/settings", baseline, &baseline); s != 200 {
		t.Fatalf("baseline put: %d", s)
	}

	var after model.MemorySettings
	if s := owner.do("PUT", "/api/memory/settings", map[string]any{"approval": "review"}, &after); s != 200 {
		t.Fatalf("partial put: %d", s)
	}
	if after.Approval != "review" {
		t.Fatalf("approval not applied: %+v", after)
	}
	if !after.Librarian.Enabled || after.Librarian.Harness != "opencode" || after.Librarian.Batch != 7 {
		t.Fatalf("librarian wiped by a partial put: %+v", after)
	}
	if after.Mirror {
		t.Fatalf("mirror changed by an unrelated partial put: %+v", after)
	}
	if len(after.Global.Write) != len(baseline.Global.Write) {
		t.Fatalf("global.write wiped by a partial put: %+v", after)
	}

	// A partial nested object changes only the named field; its siblings are untouched.
	var after2 model.MemorySettings
	if s := owner.do("PUT", "/api/memory/settings", map[string]any{"librarian": map[string]any{"enabled": false}}, &after2); s != 200 {
		t.Fatalf("nested partial put: %d", s)
	}
	if after2.Librarian.Enabled {
		t.Fatalf("librarian.enabled was not applied: %+v", after2)
	}
	if after2.Librarian.Harness != "opencode" || after2.Librarian.Batch != 7 {
		t.Fatalf("nested partial wiped sibling librarian fields: %+v", after2)
	}

	// A present array replaces, rather than merging into, the old one.
	var after3 model.MemorySettings
	if s := owner.do("PUT", "/api/memory/settings", map[string]any{"global": map[string]any{"write": []string{"head"}}}, &after3); s != 200 {
		t.Fatalf("array replace put: %d", s)
	}
	if len(after3.Global.Write) != 1 || after3.Global.Write[0] != "head" {
		t.Fatalf("present array should replace, got %+v", after3.Global.Write)
	}

	// The CLI's own GET-modify-PUT pattern (a full struct back) keeps working unchanged.
	after3.Approval = "auto"
	var after4 model.MemorySettings
	if s := owner.do("PUT", "/api/memory/settings", after3, &after4); s != 200 || after4.Approval != "auto" {
		t.Fatalf("full-struct put (CLI pattern): %d %+v", s, after4)
	}
}

// TestMemoryRoutesLimitValidation (BUG-2): GET /api/memory and /api/memory/events validate
// ?limit — absent uses the documented default, a non-numeric or <1 value is 400, and a value
// over 500 clamps to 500 (documented) instead of silently dropping to a low default.
func TestMemoryRoutesLimitValidation(t *testing.T) {
	d := apitest.New(t)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}

	for i := 0; i < 510; i++ {
		head.do("POST", "/api/memory", map[string]any{"text": fmt.Sprintf("Memory number %d for limit test.", i)}, nil)
	}

	for _, bad := range []string{"0", "-1", "abc"} {
		if s := owner.do("GET", "/api/memory?limit="+bad, nil, nil); s != 400 {
			t.Fatalf("memory limit=%s: %d", bad, s)
		}
		if s := owner.do("GET", "/api/memory/events?limit="+bad, nil, nil); s != 400 {
			t.Fatalf("events limit=%s: %d", bad, s)
		}
	}

	var list memoryListResult
	if s := owner.do("GET", "/api/memory?limit=501", nil, &list); s != 200 || len(list.Memories) != 500 {
		t.Fatalf("memory limit=501 should clamp to 500: %d len=%d", s, len(list.Memories))
	}
	var events struct {
		Events []model.MemoryEvent `json:"events"`
	}
	if s := owner.do("GET", "/api/memory/events?limit=501", nil, &events); s != 200 || len(events.Events) != 500 {
		t.Fatalf("events limit=501 should clamp to 500: %d len=%d", s, len(events.Events))
	}
}
