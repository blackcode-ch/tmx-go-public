package store

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "tmx.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMemoryInsertDedupeAndFTS(t *testing.T) {
	s := openTestStore(t)
	now := model.Now()
	m := model.Memory{
		ID: "m_aaaaaaaaaaaaaaaa", Scope: "global", Kind: "fact",
		Text: `Uses C++ & "quotes" everywhere`, Tags: []string{"lang"}, Status: "active",
		By: "owner", ByLevel: "owner", CreatedAt: now, UpdatedAt: now,
	}
	ev := model.MemoryEvent{MemoryID: m.ID, Action: "created", By: "owner", Scope: "global", Text: m.Text, At: now}
	added, err := s.AddMemory(m, ev)
	if err != nil || !added {
		t.Fatalf("insert: added=%v err=%v", added, err)
	}
	added2, err := s.AddMemory(m, ev)
	if err != nil || added2 {
		t.Fatalf("dedupe: added=%v err=%v", added2, err)
	}

	got, err := s.ListMemories(MemoryQuery{Q: `C++ "quotes"!`})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != m.ID {
		t.Fatalf("fts search with punctuation: %+v", got)
	}

	events, err := s.MemoryEvents(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Action != "created" {
		t.Fatalf("events: %+v", events)
	}

	// A different memory outside the allowed scopes is invisible.
	other := m
	other.ID, other.Scope, other.ProjectID = "m_bbbbbbbbbbbbbbbb", "project", "proj-1"
	if _, err := s.AddMemory(other, model.MemoryEvent{MemoryID: other.ID, Action: "created", At: now}); err != nil {
		t.Fatal(err)
	}
	allowed := []MemoryScopeFilter{{Scope: "global"}}
	list, err := s.ListMemories(MemoryQuery{Allowed: allowed})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != m.ID {
		t.Fatalf("allowed filter leaked: %+v", list)
	}
	if list2, err := s.ListMemories(MemoryQuery{Allowed: []MemoryScopeFilter{}}); err != nil || len(list2) != 0 {
		t.Fatalf("empty allowed should read nothing: %+v %v", list2, err)
	}
}

func TestMemorySoftDeleteRestoreAndEventsOrder(t *testing.T) {
	s := openTestStore(t)
	now := model.Now()
	m := model.Memory{ID: "m_cccccccccccccccc", Scope: "global", Kind: "fact", Text: "hello world", Status: "active", CreatedAt: now, UpdatedAt: now}
	if _, err := s.AddMemory(m, model.MemoryEvent{MemoryID: m.ID, Action: "created", At: now}); err != nil {
		t.Fatal(err)
	}
	m.Status, m.UpdatedAt = "deleted", model.Now()
	if err := s.UpdateMemory(m, &model.MemoryEvent{MemoryID: m.ID, Action: "deleted", At: m.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMemory(m.ID)
	if err != nil || got.Status != "deleted" {
		t.Fatalf("delete: %+v %v", got, err)
	}
	m.Status, m.UpdatedAt = "active", model.Now()
	if err := s.UpdateMemory(m, &model.MemoryEvent{MemoryID: m.ID, Action: "restored", At: m.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetMemory(m.ID)
	if err != nil || got.Status != "active" {
		t.Fatalf("restore: %+v %v", got, err)
	}
	events, err := s.MemoryEvents(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[0].Action != "restored" || events[1].Action != "deleted" || events[2].Action != "created" {
		t.Fatalf("events newest-first: %+v", events)
	}
	if _, err := s.GetMemory("m_missing"); err != ErrNotFound {
		t.Fatalf("missing memory: %v", err)
	}
}

// TestMemoryListAndEventsLimitClamp (BUG-2): an out-of-range limit (> 500) clamps to the
// documented max (500), not down to the low default; limit <= 0 falls back to the endpoint's
// own default (200 for memories, 100 for events).
func TestMemoryListAndEventsLimitClamp(t *testing.T) {
	s := openTestStore(t)
	now := model.Now()
	for i := 0; i < 510; i++ {
		id := fmt.Sprintf("m_%016x", i+1)
		if _, err := s.db.Exec(`INSERT INTO memories (id, scope, text, status, created_at, updated_at)
   VALUES (?, 'global', ?, 'active', ?, ?)`, id, fmt.Sprintf("memory number %d", i), now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO memory_events (memory_id, action, by_name, by_id, scope, project_id, text, at)
			VALUES (?,?,?,?,?,?,?,?)`, id, "created", "owner", "", "global", "", "memory", now); err != nil {
			t.Fatal(err)
		}
	}

	if list, err := s.ListMemories(MemoryQuery{Limit: 501}); err != nil || len(list) != 500 {
		t.Fatalf("limit=501 should clamp to 500, got %d (err %v)", len(list), err)
	}
	if list, err := s.ListMemories(MemoryQuery{Limit: 0}); err != nil || len(list) != 200 {
		t.Fatalf("limit=0 should default to 200, got %d (err %v)", len(list), err)
	}
	if events, err := s.MemoryEvents(501, 0); err != nil || len(events) != 500 {
		t.Fatalf("events limit=501 should clamp to 500, got %d (err %v)", len(events), err)
	}
	if events, err := s.MemoryEvents(0, 0); err != nil || len(events) != 100 {
		t.Fatalf("events limit=0 should default to 100, got %d (err %v)", len(events), err)
	}
}

func TestMemorySettingsDefaultsAndPersist(t *testing.T) {
	s := openTestStore(t)
	def, err := s.GetMemorySettings()
	if err != nil {
		t.Fatal(err)
	}
	if def.Approval != "auto" || !def.Mirror || !def.Inject {
		t.Fatalf("defaults: %+v", def)
	}
	def.Approval = "review"
	def.Project.Write = append(def.Project.Write, "worker")
	if err := s.PutMemorySettings(def); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMemorySettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.Approval != "review" || len(got.Project.Write) != 3 {
		t.Fatalf("persisted settings: %+v", got)
	}
}
