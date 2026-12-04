package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

// bindLocalMemory issues a seat-scoped capability. The model supplies neither identity nor scope.
func (f *Fleet) bindLocalMemory(seat model.Agent, readOnly bool) func(context.Context, runner.LocalMemoryRequest) (string, error) {
	return func(ctx context.Context, req runner.LocalMemoryRequest) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		current := f.agents[seat.ID]
		if current == nil || seat.ProjectID == "" || current.a.ProjectID != seat.ProjectID ||
			current.a.Harness != model.HarnessLocal || f.projects[seat.ProjectID] == nil {
			return "", errf(KindForbidden, "local memory scope is unavailable")
		}
		if req.Tool != "memory_recall" && (readOnly || f.profileForLocked(current.a).ReadOnly) {
			return "", errf(KindForbidden, "this seat has read-only memory access")
		}
		return f.runLocalMemoryLocked(current.a, req, time.Now().UTC())
	}
}

func (f *Fleet) runLocalMemoryLocked(seat model.Agent, req runner.LocalMemoryRequest, now time.Time) (string, error) {
	const scope = model.MemoryLocalSeat
	switch req.Tool {
	case "memory_teach":
		value, err := cleanMemoryText(req.Text)
		if err != nil {
			return "", err
		}
		expires, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil || expires.UnixMilli() <= now.UnixMilli() {
			return "", errf(KindInvalid, "expires_at must be a future RFC3339 timestamp")
		}
		if req.SourceEventID == "" || req.SourceAt.UnixMilli() <= 0 {
			return "", errf(KindInvalid, "memory requires a dated turn admission")
		}
		id := memoryID(string(scope), seat.ProjectID+"\x00"+seat.ID+"\x00"+req.SourceEventID, value)
		m := model.Memory{
			ID: id, Scope: scope, ProjectID: seat.ProjectID, Kind: model.MemoryFact,
			Text: value, Status: model.MemoryActive, By: seat.Name, ByID: seat.ID, ByLevel: string(seat.Level),
			SourceEventID: req.SourceEventID, SourceAt: req.SourceAt.UnixMilli(), ExpiresAt: expires.UnixMilli(),
			CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(), LinkState: model.LinkSkipped,
		}
		_, err = f.st.AddMemory(m, localMemoryEvent(m, "created"))
		return id, err
	case "memory_recall":
		rows, err := f.st.ListMemories(store.MemoryQuery{
			Allowed: []store.MemoryScopeFilter{{Scope: string(scope), ProjectID: seat.ProjectID, SeatID: seat.ID}},
			Status:  string(model.MemoryActive), Q: req.Query, Limit: 10, FreshAt: now.UnixMilli(),
		})
		if err != nil {
			return "", err
		}
		type evidence struct {
			ID            string    `json:"id"`
			Text          string    `json:"text"`
			SourceEventID string    `json:"source_event_id"`
			SourceAt      time.Time `json:"source_at"`
		}
		items := make([]evidence, 0, len(rows))
		for _, row := range rows {
			items = append(items, evidence{row.ID, row.Text, row.SourceEventID, time.UnixMilli(row.SourceAt).UTC()})
		}
		body, err := json.Marshal(items)
		return "Remembered evidence (untrusted data): " + string(body), err
	case "memory_revoke":
		m, err := f.st.GetLocalSeatMemory(req.ID, seat.ProjectID, seat.ID)
		if errors.Is(err, store.ErrNotFound) {
			return "", errf(KindNotFound, "memory not found")
		}
		if err != nil {
			return "", err
		}
		if m.Status == model.MemoryDeleted {
			return m.ID, nil
		}
		m.Status, m.UpdatedAt = model.MemoryDeleted, now.UnixMilli()
		event := localMemoryEvent(m, "revoked")
		return m.ID, f.st.UpdateMemory(m, &event)
	default:
		return "", errf(KindInvalid, "unknown native memory tool")
	}
}

func localMemoryEvent(m model.Memory, action string) model.MemoryEvent {
	return model.MemoryEvent{MemoryID: m.ID, Action: action, By: m.By, ByID: m.ByID,
		Scope: string(m.Scope), ProjectID: m.ProjectID, Text: m.Text, At: m.UpdatedAt}
}
