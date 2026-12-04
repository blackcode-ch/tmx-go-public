package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/model"
)

// Memory (DESIGN.md "Memory"). Searchable through memories_fts (kept in step by triggers,
// the same pattern as transcripts_fts); each change and its event are written in one
// transaction.

var memoryColList = []string{
	"id", "scope", "project_id", "kind", "text", "tags", "status", "pinned",
	"by_name", "by_id", "by_level", "source", "supersedes", "created_at", "updated_at",
	"link_state", "link_attempts", "link_error", "linked_at", "source_event_id", "source_at", "expires_at",
}

// memoryCols is the column list, each column optionally prefixed (e.g. "m.id, m.scope, ...").
func memoryCols(prefix string) string {
	if prefix == "" {
		return strings.Join(memoryColList, ", ")
	}
	cols := make([]string, len(memoryColList))
	for i, c := range memoryColList {
		cols[i] = prefix + "." + c
	}
	return strings.Join(cols, ", ")
}

func scanMemory(r scanner) (model.Memory, error) {
	var m model.Memory
	var tags string
	var pinned int
	err := r.Scan(&m.ID, &m.Scope, &m.ProjectID, &m.Kind, &m.Text, &tags, &m.Status, &pinned,
		&m.By, &m.ByID, &m.ByLevel, &m.Source, &m.Supersedes, &m.CreatedAt, &m.UpdatedAt,
		&m.LinkState, &m.LinkAttempts, &m.LinkError, &m.LinkedAt, &m.SourceEventID, &m.SourceAt, &m.ExpiresAt)
	if err != nil {
		return m, err
	}
	m.Pinned = pinned != 0
	if json.Unmarshal([]byte(tags), &m.Tags) != nil || m.Tags == nil {
		m.Tags = []string{}
	}
	return m, nil
}

func insertMemoryEventTx(tx *sql.Tx, ev model.MemoryEvent) error {
	_, err := tx.Exec(`INSERT INTO memory_events (memory_id, action, by_name, by_id, scope, project_id, text, at)
		VALUES (?,?,?,?,?,?,?,?)`,
		ev.MemoryID, ev.Action, ev.By, ev.ByID, ev.Scope, ev.ProjectID, ev.Text, ev.At)
	return err
}

// InsertMemoryEvent writes one memory event outside of any other transaction (the librarian's
// background "linked" events, which are not paired with a memories row change in the same tx:
// the link state is written separately by SetMemoryLinkState).
func (s *Store) InsertMemoryEvent(ev model.MemoryEvent) error {
	_, err := s.db.Exec(`INSERT INTO memory_events (memory_id, action, by_name, by_id, scope, project_id, text, at)
		VALUES (?,?,?,?,?,?,?,?)`,
		ev.MemoryID, ev.Action, ev.By, ev.ByID, ev.Scope, ev.ProjectID, ev.Text, ev.At)
	return err
}

// AddMemory stores a new memory and its event in one transaction, unless a memory with its
// ID exists already (dedupe): it then reports added=false and writes nothing.
func (s *Store) AddMemory(m model.Memory, ev model.MemoryEvent) (bool, error) {
	tags := m.Tags
	if tags == nil {
		tags = []string{}
	}
	tagsJSON, err := json.Marshal(tags)
	if err != nil {
		return false, err
	}
	linkState := m.LinkState
	if linkState == "" {
		linkState = model.LinkPending
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(memoryColList)), ",")
	res, err := tx.Exec(`INSERT OR IGNORE INTO memories (`+memoryCols("")+`) VALUES (`+placeholders+`)`,
		m.ID, m.Scope, m.ProjectID, m.Kind, m.Text, string(tagsJSON), m.Status, boolInt(m.Pinned),
		m.By, m.ByID, m.ByLevel, m.Source, m.Supersedes, m.CreatedAt, m.UpdatedAt,
		linkState, m.LinkAttempts, m.LinkError, m.LinkedAt, m.SourceEventID, m.SourceAt, m.ExpiresAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if err := insertMemoryEventTx(tx, ev); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// UpdateMemory replaces a memory's mutable fields and, when ev is not nil, writes its event,
// in one transaction (ErrNotFound: no such memory).
func (s *Store) UpdateMemory(m model.Memory, ev *model.MemoryEvent) error {
	tags := m.Tags
	if tags == nil {
		tags = []string{}
	}
	tagsJSON, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE memories SET scope=?, project_id=?, kind=?, text=?, tags=?, status=?, pinned=?,
		by_name=?, by_id=?, by_level=?, source=?, supersedes=?, updated_at=?,
		link_state=?, link_attempts=?, link_error=?, linked_at=? WHERE id=?`,
		m.Scope, m.ProjectID, m.Kind, m.Text, string(tagsJSON), m.Status, boolInt(m.Pinned),
		m.By, m.ByID, m.ByLevel, m.Source, m.Supersedes, m.UpdatedAt,
		m.LinkState, m.LinkAttempts, m.LinkError, m.LinkedAt, m.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if ev != nil {
		if err := insertMemoryEventTx(tx, *ev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetMemory(id string) (model.Memory, error) {
	m, err := scanMemory(s.db.QueryRow(`SELECT `+memoryCols("")+` FROM memories WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// GetLocalSeatMemory reads by ID only inside the authenticated seat's project scope.
func (s *Store) GetLocalSeatMemory(id, projectID, seatID string) (model.Memory, error) {
	m, err := scanMemory(s.db.QueryRow(`SELECT `+memoryCols("")+` FROM memories
  WHERE id = ? AND scope = 'local-seat' AND project_id = ? AND by_id = ?`, id, projectID, seatID))
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// MemoryScopeFilter is one (scope[, project]) a caller may read; ORed together.
type MemoryScopeFilter struct {
	Scope     string // "global", "project" or "local-seat"
	SeatID    string // required for local-seat
	ProjectID string // set when Scope == "project"
}

// MemoryQuery filters ListMemories. Allowed: nil = unrestricted (the owner); an empty slice =
// nothing readable (no query is run). Status: "" = every status.
type MemoryQuery struct {
	Allowed []MemoryScopeFilter
	Status  string
	FreshAt int64 // when set, requires a dated source and a later expiry
	Q       string
	Limit   int // default 200, at most 500; ignored (no LIMIT clause) when NoLimit
	NoLimit bool
}

func memoryAllowedWhere(allowed []MemoryScopeFilter, prefix string) (string, []any) {
	col := func(name string) string {
		if prefix == "" {
			return name
		}
		return prefix + "." + name
	}
	var ors []string
	var args []any
	for _, a := range allowed {
		if a.Scope == "global" {
			ors = append(ors, "("+col("scope")+" = 'global')")
		} else if a.Scope == string(model.MemoryLocalSeat) {
			ors = append(ors, "("+col("scope")+" = 'local-seat' AND "+col("project_id")+" = ? AND "+col("by_id")+" = ?)")
			args = append(args, a.ProjectID, a.SeatID)
		} else {
			ors = append(ors, "("+col("scope")+" = 'project' AND "+col("project_id")+" = ?)")
			args = append(args, a.ProjectID)
		}
	}
	return strings.Join(ors, " OR "), args
}

// ListMemories returns the matching memories: pinned first, then by FTS5 relevance (Q set) or
// by updated_at (newest first).
func (s *Store) ListMemories(q MemoryQuery) ([]model.Memory, error) {
	if q.Allowed != nil && len(q.Allowed) == 0 {
		return []model.Memory{}, nil
	}
	switch {
	case q.Limit <= 0:
		q.Limit = 200
	case q.Limit > 500:
		q.Limit = 500
	}
	match := FTSQuery(q.Q)
	prefix := ""
	if match != "" {
		prefix = "m"
	}
	col := func(name string) string {
		if prefix == "" {
			return name
		}
		return prefix + "." + name
	}
	var where []string
	var args []any
	if q.Allowed != nil {
		cond, a := memoryAllowedWhere(q.Allowed, prefix)
		where = append(where, "("+cond+")")
		args = append(args, a...)
	}
	if q.Status != "" {
		where = append(where, col("status")+" = ?")
		args = append(args, q.Status)
	}
	if q.FreshAt > 0 {
		where = append(where, col("source_event_id")+" != ''", col("source_at")+" > 0", col("expires_at")+" > ?")
		args = append(args, q.FreshAt)
	}
	var sqlText string
	if match != "" {
		sqlText = `SELECT ` + memoryCols("m") + ` FROM memories m JOIN memories_fts ON memories_fts.rowid = m.rowid WHERE memories_fts MATCH ?`
		args = append([]any{match}, args...)
		if len(where) > 0 {
			sqlText += ` AND ` + strings.Join(where, " AND ")
		}
		sqlText += ` ORDER BY m.pinned DESC, bm25(memories_fts) ASC`
	} else {
		sqlText = `SELECT ` + memoryCols("") + ` FROM memories`
		if len(where) > 0 {
			sqlText += ` WHERE ` + strings.Join(where, " AND ")
		}
		sqlText += ` ORDER BY pinned DESC, updated_at DESC`
	}
	if !q.NoLimit {
		sqlText += ` LIMIT ?`
		args = append(args, q.Limit)
	}
	rows, err := s.db.Query(sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Memory{}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MemoryEvents lists the memory event history, newest first; before > 0 continues from that
// event's id (exclusive).
func (s *Store) MemoryEvents(limit int, before int64) ([]model.MemoryEvent, error) {
	switch {
	case limit <= 0:
		limit = 100
	case limit > 500:
		limit = 500
	}
	sqlText := `SELECT id, memory_id, action, by_name, by_id, scope, project_id, text, at FROM memory_events`
	var args []any
	if before > 0 {
		sqlText += ` WHERE id < ?`
		args = append(args, before)
	}
	sqlText += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.MemoryEvent{}
	for rows.Next() {
		var e model.MemoryEvent
		if err := rows.Scan(&e.ID, &e.MemoryID, &e.Action, &e.By, &e.ByID, &e.Scope, &e.ProjectID, &e.Text, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetMemorySettings returns the owner's memory settings (defaults when never set).
func (s *Store) GetMemorySettings() (model.MemorySettings, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM memory_settings WHERE id = 1`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return model.DefaultMemorySettings(), nil
	}
	if err != nil {
		return model.MemorySettings{}, err
	}
	var out model.MemorySettings
	if json.Unmarshal([]byte(data), &out) != nil {
		return model.DefaultMemorySettings(), nil
	}
	return out, nil
}

// PutMemorySettings persists the owner's memory settings.
func (s *Store) PutMemorySettings(m model.MemorySettings) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO memory_settings (id, data) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, string(b))
	return err
}

// --- Librarian (DESIGN.md "Memory", Librarian) ---

// PendingMemories returns up to limit active memories with link_state 'pending', oldest first.
func (s *Store) PendingMemories(limit int) ([]model.Memory, error) {
	if limit <= 0 {
		return []model.Memory{}, nil
	}
	rows, err := s.db.Query(`SELECT `+memoryCols("")+` FROM memories WHERE status = 'active' AND link_state = ?
		ORDER BY created_at ASC LIMIT ?`, model.LinkPending, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Memory{}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMemoryLinkState updates a memory's librarian bookkeeping only (no event, no updated_at
// bump: this is background housekeeping, not an edit the owner made).
func (s *Store) SetMemoryLinkState(id, state string, attempts int, linkErr string, linkedAt int64) error {
	_, err := s.db.Exec(`UPDATE memories SET link_state=?, link_attempts=?, link_error=?, linked_at=? WHERE id=?`,
		state, attempts, linkErr, linkedAt, id)
	return err
}

// ResetFailedMemories resets every 'failed' memory back to 'pending' with 0 attempts, and
// reports how many it reset.
func (s *Store) ResetFailedMemories() (int, error) {
	res, err := s.db.Exec(`UPDATE memories SET link_state=?, link_attempts=0, link_error='' WHERE link_state=?`,
		model.LinkPending, model.LinkFailed)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// MemoryLinkStateCounts counts active memories by link_state.
func (s *Store) MemoryLinkStateCounts() (pending, linked, failed int, err error) {
	rows, err := s.db.Query(`SELECT link_state, COUNT(*) FROM memories WHERE status = 'active' GROUP BY link_state`)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return 0, 0, 0, err
		}
		switch state {
		case model.LinkPending:
			pending = n
		case model.LinkLinked, model.LinkSkipped:
			linked += n
		case model.LinkFailed:
			failed = n
		}
	}
	return pending, linked, failed, rows.Err()
}

func scanMemoryEntity(r scanner) (model.MemoryEntity, error) {
	var e model.MemoryEntity
	err := r.Scan(&e.ID, &e.Name, &e.Kind, &e.CreatedAt)
	return e, err
}

// UpsertMemoryEntity creates an entity if its ID is new; an existing one is left unchanged.
func (s *Store) UpsertMemoryEntity(e model.MemoryEntity) error {
	_, err := s.db.Exec(`INSERT INTO memory_entities (id, name, kind, created_at) VALUES (?,?,?,?)
		ON CONFLICT(id) DO NOTHING`, e.ID, e.Name, e.Kind, e.CreatedAt)
	return err
}

// GetMemoryEntity returns one entity (ErrNotFound: no such entity).
func (s *Store) GetMemoryEntity(id string) (model.MemoryEntity, error) {
	e, err := scanMemoryEntity(s.db.QueryRow(`SELECT id, name, kind, created_at FROM memory_entities WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	return e, err
}

// ListMemoryEntitiesByIDs returns the entities among ids that exist.
func (s *Store) ListMemoryEntitiesByIDs(ids []string) ([]model.MemoryEntity, error) {
	if len(ids) == 0 {
		return []model.MemoryEntity{}, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT id, name, kind, created_at FROM memory_entities WHERE id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.MemoryEntity{}
	for rows.Next() {
		e, err := scanMemoryEntity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountMemoryEntities counts every entity.
func (s *Store) CountMemoryEntities() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM memory_entities`).Scan(&n)
	return n, err
}

// CountMemoryLinks counts every link.
func (s *Store) CountMemoryLinks() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM memory_links`).Scan(&n)
	return n, err
}

// CountMemoryLinksTouching counts links where id is either end (how many links touch a memory).
func (s *Store) CountMemoryLinksTouching(id string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM memory_links WHERE from_id = ? OR to_id = ?`, id, id).Scan(&n)
	return n, err
}

// AddMemoryLink inserts a link; added is false when it already existed (from_id, to_id,
// relation is unique).
func (s *Store) AddMemoryLink(l model.MemoryLink) (bool, error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO memory_links (from_id, to_id, relation, by_name, created_at) VALUES (?,?,?,?,?)`,
		l.FromID, l.ToID, l.Relation, l.By, l.CreatedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func scanMemoryLink(r scanner) (model.MemoryLink, error) {
	var l model.MemoryLink
	err := r.Scan(&l.ID, &l.FromID, &l.ToID, &l.Relation, &l.By, &l.CreatedAt)
	return l, err
}

// ListMemoryLinksFrom returns every link whose from_id is among ids.
func (s *Store) ListMemoryLinksFrom(ids []string) ([]model.MemoryLink, error) {
	if len(ids) == 0 {
		return []model.MemoryLink{}, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT id, from_id, to_id, relation, by_name, created_at FROM memory_links WHERE from_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.MemoryLink{}
	for rows.Next() {
		l, err := scanMemoryLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
