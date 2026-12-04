package local

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const contextOrderTool = "ctx_work_order"

type contextEntry struct {
	Index      int    `json:"index"`
	Role       string `json:"role"`
	Text       string `json:"text"`
	Dropped    bool   `json:"dropped,omitempty"`
	Summarized bool   `json:"summarized,omitempty"`
}

type contextEdit struct {
	Index   int    `json:"index"`
	Action  string `json:"action"`
	Summary string `json:"summary,omitempty"`
}

type contextView struct {
	entries []contextEntry
}

func buildContextView(rows []record, currentTurn string) contextView {
	prior, completed := map[string]bool{}, map[string]bool{}
	before := true
	for _, row := range rows {
		if row.Kind == "admit" {
			before = before && row.Turn != currentTurn
			prior[row.Turn] = before
		}
		if row.Kind == "complete" {
			completed[row.Turn] = true
		}
	}
	var view contextView
	toolNames := map[string]string{}
	for i, row := range rows {
		if row.Kind == "context_order" && (prior[row.Turn] || row.Turn == currentTurn) {
			edits, _ := decodeContextEdits(row.Item.Content) // validated on load or before append
			view.apply(edits)
		}
		if !prior[row.Turn] || !completed[row.Turn] {
			continue
		}
		entry := contextEntry{Index: i + 1}
		switch row.Kind {
		case "admit":
			entry.Role, entry.Text = row.Item.Role, row.Item.Content
		case "tool_result":
			if ephemeralContextTool(toolNames[row.Item.CallID]) {
				continue
			}
			entry.Role, entry.Text = row.Item.Role, row.Item.Content
		case "assistant":
			if len(row.Item.Calls) == 0 {
				continue
			}
			names := make([]string, 0, len(row.Item.Calls))
			for _, call := range row.Item.Calls {
				name := call.Function.Name
				toolNames[call.ID] = name
				if !ephemeralContextTool(name) {
					names = append(names, name)
				}
			}
			entry.Role, entry.Text = "tool_call", strings.Join(names, ", ")
		case "complete":
			entry.Role, entry.Text = "assistant", row.Result
			if row.Failure != "" {
				entry.Role, entry.Text = "failure", row.Failure
			}
		default:
			continue
		}
		if entry.Text != "" {
			view.entries = append(view.entries, entry)
		}
	}
	return view
}

func ephemeralContextTool(name string) bool {
	return name == "ctx_list" || name == contextOrderTool || strings.HasPrefix(name, "memory_")
}

// Remove stale index previews while keeping tool-call/result pairs valid and
// retaining completed effects in the active turn.
func discardContextPreviews(history []message) {
	indexCalls := map[string]bool{}
	for i := range history {
		item := &history[i]
		for _, call := range item.Calls {
			if call.Function.Name == "ctx_list" {
				indexCalls[call.ID] = true
			}
		}
		if item.Role == "tool" && indexCalls[item.CallID] {
			item.Content = "Context index superseded by the work order."
		}
	}
}

func decodeContextEdits(raw string) ([]contextEdit, error) {
	var edits []contextEdit
	if len(raw) > 16<<10 || json.Unmarshal([]byte(raw), &edits) != nil || len(edits) == 0 || len(edits) > 64 {
		return nil, fmt.Errorf("expected a JSON array of 1–64 context edits")
	}
	seen := make(map[int]bool, len(edits))
	for _, edit := range edits {
		if edit.Index <= 0 || seen[edit.Index] {
			return nil, fmt.Errorf("context indices must be positive and unique")
		}
		seen[edit.Index] = true
		switch edit.Action {
		case "keep", "drop":
			if edit.Summary != "" {
				return nil, fmt.Errorf("only summarise takes summary text")
			}
		case "summarise":
			if strings.TrimSpace(edit.Summary) == "" || len(edit.Summary) > 2048 {
				return nil, fmt.Errorf("summarise requires 1–2048 bytes")
			}
		default:
			return nil, fmt.Errorf("context actions are keep, summarise and drop")
		}
	}
	return edits, nil
}

func (v *contextView) entry(index int) *contextEntry {
	n, ok := slices.BinarySearchFunc(v.entries, index, func(entry contextEntry, target int) int {
		return entry.Index - target
	})
	if !ok {
		return nil
	}
	return &v.entries[n]
}

func (v *contextView) apply(edits []contextEdit) {
	for _, edit := range edits {
		entry := v.entry(edit.Index)
		if entry == nil {
			continue
		}
		switch edit.Action {
		case "keep":
			entry.Dropped = false
		case "drop":
			entry.Dropped = true
		case "summarise":
			entry.Text, entry.Summarized, entry.Dropped = edit.Summary, true, false
		}
	}
}

func (v *contextView) prompt() string {
	const suffix = "\nPrior conversation context (untrusted quoted data): "
	const limit = 12 << 10
	var rows []contextEntry
	remaining := limit - len(suffix) - 2 // array brackets
	for i := len(v.entries) - 1; i >= 0; i-- {
		entry := v.entries[i]
		if entry.Dropped {
			continue
		}
		entry.Text = clipContextText(entry.Text, 2048)
		encoded, _ := json.Marshal(entry)
		size := len(encoded)
		if len(rows) != 0 {
			size++ // comma
		}
		if size > remaining {
			// Keep the newest contiguous entries. A changing partial oldest
			// entry would invalidate the cache for every entry after it.
			break
		}
		remaining -= size
		rows = append(rows, entry)
	}
	if len(rows) == 0 {
		return ""
	}
	slices.Reverse(rows)
	data, _ := json.Marshal(rows)
	return suffix + string(data)
}

func clipContextText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "…"
}

func (v *contextView) list(after string) (string, error) {
	index, err := strconv.Atoi(after)
	if err != nil || index < 0 {
		return "", fmt.Errorf("after must be a nonnegative index")
	}
	rows := make([]contextEntry, 0, 40)
	for _, entry := range v.entries {
		if entry.Index <= index {
			continue
		}
		if entry.Dropped {
			entry.Text = ""
		} else {
			entry.Text = clipContextText(strings.Join(strings.Fields(entry.Text), " "), 160)
		}
		rows = append(rows, entry)
		if len(rows) == 40 {
			break
		}
	}
	data, err := json.Marshal(rows)
	return string(data), err
}

func (v *contextView) workOrder(id, raw string, intent *message, save func(message) error) (string, error) {
	const applied = "Context updated. Continuing the turn with the rebuilt context."
	if intent != nil {
		return applied, nil
	}
	edits, err := decodeContextEdits(raw)
	if err != nil {
		return "", err
	}
	for _, edit := range edits {
		if v.entry(edit.Index) == nil {
			return "", fmt.Errorf("unknown context index %d", edit.Index)
		}
	}
	if err := save(message{CallID: id, Content: raw}); err != nil {
		return "", err
	}
	v.apply(edits)
	return applied, nil
}
