package fleet

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

// Memory graph live view (DESIGN.md "Memory"): the Memory page shows the personal memory
// graph live (read-only) via GET /api/memory/graph/stats and GET /api/memory/graph/data,
// both owner-only proxies to the same external graph connector GraphSearch uses. Both are a
// FROZEN CONTRACT: do not change their shapes without updating every caller.

// GraphNode is one node of the external memory graph (GET /api/memory/graph/data).
type GraphNode struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Summary   string `json:"summary"`
	CreatedAt string `json:"created_at"`
}

// GraphEdge is one edge of the external memory graph (GET /api/memory/graph/data).
type GraphEdge struct {
	Source    string `json:"source"`
	Target    string `json:"target"`
	Label     string `json:"label"`
	CreatedAt string `json:"created_at"`
	Outdated  bool   `json:"outdated"`
}

// GraphStatsResult is GET /api/memory/graph/stats's body.
type GraphStatsResult struct {
	Enabled    bool   `json:"enabled"`
	OK         bool   `json:"ok"`
	TotalNodes int    `json:"total_nodes"`
	TotalEdges int    `json:"total_edges"`
	Error      string `json:"error,omitempty"`
}

// GraphDataResult is GET /api/memory/graph/data's body.
type GraphDataResult struct {
	Enabled    bool        `json:"enabled"`
	Nodes      []GraphNode `json:"nodes"`
	Edges      []GraphEdge `json:"edges"`
	TotalNodes int         `json:"total_nodes"`
	TotalEdges int         `json:"total_edges"`
	Error      string      `json:"error,omitempty"`
}

const (
	graphDataDefaultLimit = 20000
	graphDataMaxLimit     = 20000
	graphSummaryMaxRunes  = 2000
	graphLabelMaxRunes    = 300

	graphStatsCacheTTL = 3 * time.Second
	graphDataCacheTTL  = 5 * time.Second
)

// memoryGraphStatsClient and memoryGraphDataClient let tests swap in fake http.Clients.
var (
	memoryGraphStatsClient = &http.Client{Timeout: 10 * time.Second}
	memoryGraphDataClient  = &http.Client{Timeout: 120 * time.Second}
)

// graphRawNode/graphRawEdge/graphRawResponse mirror <graph.url>/graph?limit=N; extra upstream
// fields (beyond what we keep) are ignored by encoding/json.
type graphRawNode struct {
	ID        string  `json:"id"`
	Label     string  `json:"label"`
	Summary   string  `json:"summary"`
	CreatedAt *string `json:"created_at"`
}

type graphRawEdge struct {
	Source    string  `json:"source"`
	Target    string  `json:"target"`
	Label     string  `json:"label"`
	CreatedAt *string `json:"created_at"`
	Outdated  bool    `json:"outdated"`
}

type graphRawResponse struct {
	Nodes      []graphRawNode `json:"nodes"`
	Edges      []graphRawEdge `json:"edges"`
	TotalNodes int            `json:"total_nodes"`
	TotalEdges int            `json:"total_edges"`
}

// --- cache + request coalescing (stdlib only, no x/sync/singleflight dependency) ---
//
// Both caches key on the graph URL (stats) or URL+limit (data): in practice a process talks
// to one graph for its whole lifetime, and in tests each httptest server has a distinct URL,
// so there is no cross-test bleed despite the state being package-level rather than per-Fleet.

type graphStatsEntry struct {
	result  GraphStatsResult
	expires time.Time
}

type graphStatsCall struct {
	done   chan struct{}
	result GraphStatsResult
}

var (
	graphStatsMu       sync.Mutex
	graphStatsCache    = map[string]graphStatsEntry{}
	graphStatsInFlight = map[string]*graphStatsCall{}
)

type graphDataEntry struct {
	result  GraphDataResult
	expires time.Time
}

type graphDataCall struct {
	done   chan struct{}
	result GraphDataResult
}

var (
	graphDataMu       sync.Mutex
	graphDataCache    = map[string]graphDataEntry{}
	graphDataInFlight = map[string]*graphDataCall{}
)

// GraphStats is a read-only, owner-only proxy to the external memory graph's totals: GET
// <graph.url>/graph?limit=1. Cached for graphStatsCacheTTL and coalesced across concurrent
// callers so many browser polls make at most one upstream call.
func (f *Fleet) GraphStats(c Caller) (GraphStatsResult, error) {
	if !c.Owner {
		return GraphStatsResult{}, errf(KindForbidden, "only the owner reads the memory graph")
	}
	settings, err := f.st.GetMemorySettings()
	if err != nil {
		return GraphStatsResult{}, err
	}
	if !settings.Graph.Enabled {
		return GraphStatsResult{Enabled: false, OK: false}, nil
	}
	key := settings.Graph.URL
	now := time.Now()

	graphStatsMu.Lock()
	if e, ok := graphStatsCache[key]; ok && now.Before(e.expires) {
		graphStatsMu.Unlock()
		return e.result, nil
	}
	if call, ok := graphStatsInFlight[key]; ok {
		graphStatsMu.Unlock()
		<-call.done
		return call.result, nil
	}
	call := &graphStatsCall{done: make(chan struct{})}
	graphStatsInFlight[key] = call
	graphStatsMu.Unlock()

	res := fetchGraphStats(settings)

	graphStatsMu.Lock()
	call.result = res
	close(call.done)
	delete(graphStatsInFlight, key)
	graphStatsCache[key] = graphStatsEntry{result: res, expires: time.Now().Add(graphStatsCacheTTL)}
	graphStatsMu.Unlock()
	return res, nil
}

// GraphData is a read-only, owner-only proxy to the external memory graph's full node/edge
// list: GET <graph.url>/graph?limit=N. Cached per limit for graphDataCacheTTL and coalesced
// across concurrent callers.
func (f *Fleet) GraphData(c Caller, limit int) (GraphDataResult, error) {
	if !c.Owner {
		return GraphDataResult{}, errf(KindForbidden, "only the owner reads the memory graph")
	}
	if limit <= 0 || limit > graphDataMaxLimit {
		limit = graphDataDefaultLimit
	}
	settings, err := f.st.GetMemorySettings()
	if err != nil {
		return GraphDataResult{}, err
	}
	if !settings.Graph.Enabled {
		return GraphDataResult{Enabled: false, Nodes: []GraphNode{}, Edges: []GraphEdge{}}, nil
	}
	key := settings.Graph.URL + "|" + strconv.Itoa(limit)
	now := time.Now()

	graphDataMu.Lock()
	if e, ok := graphDataCache[key]; ok && now.Before(e.expires) {
		graphDataMu.Unlock()
		return e.result, nil
	}
	if call, ok := graphDataInFlight[key]; ok {
		graphDataMu.Unlock()
		<-call.done
		return call.result, nil
	}
	call := &graphDataCall{done: make(chan struct{})}
	graphDataInFlight[key] = call
	graphDataMu.Unlock()

	res := fetchGraphData(settings, limit)

	graphDataMu.Lock()
	call.result = res
	close(call.done)
	delete(graphDataInFlight, key)
	graphDataCache[key] = graphDataEntry{result: res, expires: time.Now().Add(graphDataCacheTTL)}
	graphDataMu.Unlock()
	return res, nil
}

func fetchGraphStats(settings model.MemorySettings) GraphStatsResult {
	out, errMsg := fetchGraphRaw(memoryGraphStatsClient, settings, 1)
	if errMsg != "" {
		return GraphStatsResult{Enabled: true, OK: false, Error: errMsg}
	}
	return GraphStatsResult{Enabled: true, OK: true, TotalNodes: out.TotalNodes, TotalEdges: out.TotalEdges}
}

func fetchGraphData(settings model.MemorySettings, limit int) GraphDataResult {
	out, errMsg := fetchGraphRaw(memoryGraphDataClient, settings, limit)
	if errMsg != "" {
		return GraphDataResult{Enabled: true, Nodes: []GraphNode{}, Edges: []GraphEdge{}, Error: errMsg}
	}
	nodes := make([]GraphNode, 0, len(out.Nodes))
	for _, n := range out.Nodes {
		created := ""
		if n.CreatedAt != nil {
			created = *n.CreatedAt
		}
		nodes = append(nodes, GraphNode{
			ID:        n.ID,
			Label:     truncateRunes(n.Label, graphLabelMaxRunes),
			Summary:   truncateRunes(n.Summary, graphSummaryMaxRunes),
			CreatedAt: created,
		})
	}
	edges := make([]GraphEdge, 0, len(out.Edges))
	for _, e := range out.Edges {
		created := ""
		if e.CreatedAt != nil {
			created = *e.CreatedAt
		}
		edges = append(edges, GraphEdge{
			Source:    e.Source,
			Target:    e.Target,
			Label:     truncateRunes(e.Label, graphLabelMaxRunes),
			CreatedAt: created,
			Outdated:  e.Outdated,
		})
	}
	return GraphDataResult{Enabled: true, Nodes: nodes, Edges: edges, TotalNodes: out.TotalNodes, TotalEdges: out.TotalEdges}
}

// fetchGraphRaw calls <settings.Graph.URL>/graph?limit=N with the owner's bearer token (read
// fresh from TokenFile on every call) and decodes the response directly off the body reader
// (no intermediate full-body buffer). The token never appears in the returned error string;
// non-2xx upstream bodies are discarded unread into the error.
func fetchGraphRaw(client *http.Client, settings model.MemorySettings, limit int) (graphRawResponse, string) {
	u, err := url.Parse(settings.Graph.URL)
	if err != nil {
		return graphRawResponse{}, "the memory graph URL is invalid"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/graph"
	qv := url.Values{}
	qv.Set("limit", strconv.Itoa(limit))
	u.RawQuery = qv.Encode()
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return graphRawResponse{}, "could not build the memory graph request"
	}
	if settings.Graph.TokenFile != "" {
		if tok := readGraphToken(settings.Graph.TokenFile); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return graphRawResponse{}, "could not reach the memory graph"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return graphRawResponse{}, fmt.Sprintf("graph answered %d", resp.StatusCode)
	}
	var out graphRawResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return graphRawResponse{}, "the memory graph sent an invalid response"
	}
	return out, ""
}

func readGraphToken(tokenFile string) string {
	b, err := os.ReadFile(tokenFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// --- Native graph (DESIGN.md "Memory", Librarian) ---
//
// Unlike GraphData (a read-only proxy to the external memory graph), NativeGraph is tmx's own:
// nodes are ACTIVE memories in scope plus the entities the librarian linked to them; edges are
// memory_links among those nodes. An unlinked memory is an orphan on purpose: there is no hub
// or tag node to hide that.

// NativeGraphNode is one node of GET /api/memory/graph/native.
type NativeGraphNode struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Summary   string `json:"summary"`
	CreatedAt int64  `json:"created_at"`
	Kind      string `json:"kind"`  // "memory" | "entity"
	State     string `json:"state"` // the memory's link_state; "" for an entity
}

// NativeGraphEdge is one edge of GET /api/memory/graph/native.
type NativeGraphEdge struct {
	Source    string `json:"source"`
	Target    string `json:"target"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"created_at"`
	Outdated  bool   `json:"outdated"`
}

// NativeGraphResult is GET /api/memory/graph/native's body.
type NativeGraphResult struct {
	Enabled    bool              `json:"enabled"`
	Nodes      []NativeGraphNode `json:"nodes"`
	Edges      []NativeGraphEdge `json:"edges"`
	TotalNodes int               `json:"total_nodes"`
	TotalEdges int               `json:"total_edges"`
}

// NativeGraph is tmx's own memory graph, built from memories/memory_entities/memory_links
// (owner only). scope is "all" (default), "global" or "project" (with project = a project id).
func (f *Fleet) NativeGraph(c Caller, scope, project string) (NativeGraphResult, error) {
	if !c.Owner {
		return NativeGraphResult{}, errf(KindForbidden, "only the owner reads the memory graph")
	}
	var allowed []store.MemoryScopeFilter
	switch scope {
	case "", "all":
		allowed = nil
	case "global":
		allowed = []store.MemoryScopeFilter{{Scope: "global"}}
	case "project":
		if project == "" {
			return NativeGraphResult{}, errf(KindInvalid, "say which project")
		}
		p, err := f.Project(project)
		if err != nil {
			return NativeGraphResult{}, errf(KindInvalid, "no project %q", project)
		}
		allowed = []store.MemoryScopeFilter{{Scope: "project", ProjectID: p.ID}}
	default:
		return NativeGraphResult{}, errf(KindInvalid, "scope must be global, project or all")
	}
	memories, err := f.st.ListMemories(store.MemoryQuery{Allowed: allowed, Status: "active", NoLimit: true})
	if err != nil {
		return NativeGraphResult{}, err
	}
	memIDs := make([]string, len(memories))
	for i, m := range memories {
		memIDs[i] = m.ID
	}
	links, err := f.st.ListMemoryLinksFrom(memIDs)
	if err != nil {
		return NativeGraphResult{}, err
	}
	memSet := make(map[string]bool, len(memIDs))
	for _, id := range memIDs {
		memSet[id] = true
	}
	var entityIDs []string
	seenEntity := map[string]bool{}
	for _, l := range links {
		if !memSet[l.ToID] && !seenEntity[l.ToID] {
			seenEntity[l.ToID] = true
			entityIDs = append(entityIDs, l.ToID)
		}
	}
	entities, err := f.st.ListMemoryEntitiesByIDs(entityIDs)
	if err != nil {
		return NativeGraphResult{}, err
	}
	entitySet := make(map[string]bool, len(entities))
	for _, e := range entities {
		entitySet[e.ID] = true
	}

	nodes := make([]NativeGraphNode, 0, len(memories)+len(entities))
	for _, m := range memories {
		nodes = append(nodes, NativeGraphNode{
			ID: m.ID, Label: truncateRunes(strings.ReplaceAll(m.Text, "\n", " "), 60),
			Summary: m.Text, CreatedAt: m.CreatedAt, Kind: "memory", State: m.LinkState,
		})
	}
	for _, e := range entities {
		nodes = append(nodes, NativeGraphNode{ID: e.ID, Label: e.Name, Summary: e.Name, CreatedAt: e.CreatedAt, Kind: "entity"})
	}
	edges := make([]NativeGraphEdge, 0, len(links))
	for _, l := range links {
		if !memSet[l.FromID] || (!memSet[l.ToID] && !entitySet[l.ToID]) {
			continue // keep only edges between nodes actually in this scope
		}
		edges = append(edges, NativeGraphEdge{Source: l.FromID, Target: l.ToID, Label: l.Relation, CreatedAt: l.CreatedAt})
	}
	return NativeGraphResult{Enabled: true, Nodes: nodes, Edges: edges, TotalNodes: len(nodes), TotalEdges: len(edges)}, nil
}
