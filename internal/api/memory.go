package api

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/blackcode-ch/tmx-go/internal/fleet"
)

// parseLimitParam reads a "limit" query parameter: absent ("") means "use the endpoint's own
// default" (0, true); a value over max clamps down to max (documented, not an error); a value
// under 1 or not a number is a 400. Writes the error response itself on failure.
func parseLimitParam(w http.ResponseWriter, raw string, max int) (int, bool) {
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be a number from 1 to %d", max))
		return 0, false
	}
	if n > max {
		n = max
	}
	return n, true
}

// Memory (DESIGN.md "Memory"): durable facts, decisions, preferences, gotchas and how-tos,
// with role-based read/write (fleet.go permission checks), the owner's approval queue,
// settings and a read-only proxy to an external memory graph.
func (s *Server) memoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/memory", s.listMemory)
	mux.HandleFunc("POST /api/memory", s.saveMemory)
	mux.HandleFunc("PATCH /api/memory/{id}", s.ownerOnly(s.patchMemory))
	mux.HandleFunc("DELETE /api/memory/{id}", s.ownerOnly(s.deleteMemory))
	mux.HandleFunc("POST /api/memory/{id}/restore", s.ownerOnly(s.restoreMemory))
	mux.HandleFunc("GET /api/memory/events", s.ownerOnly(s.memoryEvents))
	mux.HandleFunc("GET /api/memory/settings", s.ownerOnly(s.getMemorySettings))
	mux.HandleFunc("PUT /api/memory/settings", s.ownerOnly(s.putMemorySettings))
	mux.HandleFunc("GET /api/memory/graph/search", s.ownerOnly(s.memoryGraphSearch))
	mux.HandleFunc("GET /api/memory/graph/stats", s.ownerOnly(s.memoryGraphStats))
	mux.HandleFunc("GET /api/memory/graph/data", s.ownerOnly(s.memoryGraphData))
	mux.HandleFunc("GET /api/memory/graph/native", s.ownerOnly(s.memoryGraphNative))
	mux.HandleFunc("GET /api/memory/librarian", s.ownerOnly(s.librarianStatus))
	mux.HandleFunc("POST /api/memory/librarian/run", s.ownerOnly(s.librarianRun))
	mux.HandleFunc("POST /api/memory/librarian/retry", s.ownerOnly(s.librarianRetry))
	mux.HandleFunc("GET /api/memory/librarian/harnesses", s.ownerOnly(s.librarianHarnesses))
	mux.HandleFunc("POST /api/memory/{id}/relink", s.ownerOnly(s.relinkMemory))
}

// GET /api/memory?scope=&project=&status=&q=&limit=
func (s *Server) listMemory(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	q := r.URL.Query()
	limit, ok := parseLimitParam(w, q.Get("limit"), 500)
	if !ok {
		return
	}
	res, err := s.f.ListMemories(c, fleet.MemoryListParams{
		Scope: q.Get("scope"), Project: q.Get("project"), Status: q.Get("status"), Q: q.Get("q"), Limit: limit,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/memory {scope?, project?, kind?, text, tags?, supersedes?, source?}
func (s *Server) saveMemory(w http.ResponseWriter, r *http.Request) {
	var req fleet.SaveMemoryRequest
	if !decode(w, r, &req) {
		return
	}
	c, _ := caller(r)
	m, added, err := s.f.SaveMemory(c, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	status := http.StatusOK
	if added {
		status = http.StatusCreated
	}
	writeJSON(w, status, m)
}

// PATCH /api/memory/{id} {text?, kind?, tags?, pinned?, status?} (owner only)
func (s *Server) patchMemory(w http.ResponseWriter, r *http.Request) {
	var req fleet.PatchMemoryRequest
	if !decode(w, r, &req) {
		return
	}
	c, _ := caller(r)
	m, err := s.f.PatchMemory(c, r.PathValue("id"), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// DELETE /api/memory/{id} (owner only): soft delete.
func (s *Server) deleteMemory(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	m, err := s.f.DeleteMemory(c, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// POST /api/memory/{id}/restore (owner only)
func (s *Server) restoreMemory(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	m, err := s.f.RestoreMemory(c, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// GET /api/memory/events?limit=&before= (owner only)
func (s *Server) memoryEvents(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	q := r.URL.Query()
	limit, ok := parseLimitParam(w, q.Get("limit"), 500)
	if !ok {
		return
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	events, err := s.f.MemoryEvents(c, limit, before)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// GET /api/memory/settings (owner only)
func (s *Server) getMemorySettings(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	set, err := s.f.MemorySettings(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

// PUT merges onto the current settings (owner only): a field absent from the body keeps its
// current value, a nested object is merged field by field, and a present array replaces
// whatever was there (DESIGN.md "Memory"). This decodes the request body directly onto a copy
// of the currently-stored settings, which is exactly encoding/json's merge behaviour for a
// struct target.
func (s *Server) putMemorySettings(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	req, err := s.f.MemorySettings(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !decode(w, r, &req) {
		return
	}
	set, err := s.f.SetMemorySettings(c, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

// GET /api/memory/graph/search?q=&limit= (owner only)
func (s *Server) memoryGraphSearch(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	res, err := s.f.GraphSearch(c, q.Get("q"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GET /api/memory/graph/stats (owner only): cheap totals for the Memory page's live graph view.
func (s *Server) memoryGraphStats(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	res, err := s.f.GraphStats(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GET /api/memory/graph/data?limit= (owner only): the full node/edge list for the Memory
// page's live graph view.
func (s *Server) memoryGraphData(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	res, err := s.f.GraphData(c, limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GET /api/memory/graph/native?scope=all|global|project&project= (owner only): tmx's own
// memory graph, built from memories/memory_entities/memory_links.
func (s *Server) memoryGraphNative(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	q := r.URL.Query()
	res, err := s.f.NativeGraph(c, q.Get("scope"), q.Get("project"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GET /api/memory/librarian (owner only): the librarian's settings, counts and recent activity.
func (s *Server) librarianStatus(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	res, err := s.f.LibrarianStatus(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/memory/librarian/run (owner only): starts a pass now.
func (s *Server) librarianRun(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	started, err := s.f.RunLibrarianNow(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !started {
		writeJSON(w, http.StatusOK, map[string]any{"started": false, "reason": "already working"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true})
}

// POST /api/memory/librarian/retry (owner only): resets failed memories to pending.
func (s *Server) librarianRetry(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	n, err := s.f.RetryFailedLibrarian(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reset": n})
}

// GET /api/memory/librarian/harnesses (owner only): claude/codex/opencode and whether each is
// installed here.
func (s *Server) librarianHarnesses(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	res, err := s.f.LibrarianHarnesses(c)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/memory/{id}/relink (owner only): sets one memory back to pending.
func (s *Server) relinkMemory(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	m, err := s.f.RelinkMemory(c, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}
