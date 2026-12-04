package local

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

type record struct {
	ID       string               `json:"id,omitempty"`
	Kind     string               `json:"kind"`
	Seat     string               `json:"seat"`
	Turn     string               `json:"turn"`
	At       time.Time            `json:"at"`
	Item     *message             `json:"item,omitempty"`
	Mail     []string             `json:"mail,omitempty"`
	Result   string               `json:"result,omitempty"`
	Failure  string               `json:"failure,omitempty"`
	Outcome  runner.TurnOutcome   `json:"outcome,omitempty"`
	Sample   *ModelSample         `json:"sample,omitempty"`
	Context  *runner.ContextUsage `json:"context,omitempty"`
	ToolWall time.Duration        `json:"tool_wall_ns,omitempty"`
}

type journal struct {
	file *os.File
	seat string
	rows []record
}

func openJournal(path, seat string) (*journal, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	j := &journal{file: f, seat: seat}
	if err := j.load(); err != nil {
		f.Close()
		return nil, err
	}
	return j, nil
}

func (j *journal) load() error {
	data, err := io.ReadAll(j.file)
	if err != nil {
		return err
	}
	// A record is committed only when its terminating newline reaches disk.
	end := bytes.LastIndexByte(data, '\n') + 1
	if end != len(data) {
		if err := j.file.Truncate(int64(end)); err != nil {
			return err
		}
	}
	turns := make(map[string]*journalTurn)
	for line := range bytes.Lines(data[:end]) {
		var r record
		if err := json.Unmarshal(line, &r); err != nil {
			return err
		}
		if r.Seat != j.seat {
			return fmt.Errorf("journal belongs to seat %q", r.Seat)
		}
		if err := validateRecord(turns, r); err != nil {
			return fmt.Errorf("journal row %d: %w", len(j.rows)+1, err)
		}
		j.rows = append(j.rows, r)
	}
	_, err = j.file.Seek(0, io.SeekEnd)
	return err
}

type journalTurn struct {
	pending []call
	done    bool
}

func validateRecord(turns map[string]*journalTurn, r record) error {
	invalid := fmt.Errorf("invalid %s record", r.Kind)
	if r.Turn == "" || r.At.IsZero() {
		return invalid
	}
	turn := turns[r.Turn]
	if r.Kind == "admit" {
		if turn != nil || r.Item == nil || r.Item.Role != "user" || len(r.Mail) > 1 {
			return invalid
		}
		turns[r.Turn] = &journalTurn{}
		return nil
	}
	if turn == nil || turn.done {
		return invalid
	}
	switch r.Kind {
	case "model_call":
		if r.Sample == nil || r.Context == nil || r.Context.TurnID != r.Turn || len(turn.pending) != 0 {
			return invalid
		}
	case "assistant", "correction":
		if r.Item == nil || r.Item.Role != "assistant" || len(turn.pending) != 0 {
			return invalid
		}
		if r.Kind == "assistant" {
			turn.pending = r.Item.Calls
		}
	case "tool_result", "file_intent", "context_order":
		if r.Item == nil || len(turn.pending) == 0 || r.Item.CallID == "" || r.Item.CallID != turn.pending[0].ID {
			return invalid
		}
		if r.Kind == "context_order" {
			if turn.pending[0].Function.Name != contextOrderTool {
				return invalid
			}
			if _, err := decodeContextEdits(r.Item.Content); err != nil {
				return invalid
			}
		}
		if r.Kind == "tool_result" {
			if r.Item.Role != "tool" {
				return invalid
			}
			turn.pending = turn.pending[1:]
		}
	case "complete":
		turn.done = true
	default:
		return invalid
	}
	return nil
}

func (j *journal) append(r record) error {
	r.Seat = j.seat
	r.At = time.Now().UTC()
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err := j.file.Write(append(line, '\n')); err != nil {
		return err
	}
	if err := j.file.Sync(); err != nil {
		return err
	}
	j.rows = append(j.rows, r)
	return nil
}
