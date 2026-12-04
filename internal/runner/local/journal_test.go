package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestJournalRejectsStructurallyCorruptRows(t *testing.T) {
	now := time.Now()
	admission := record{Kind: "admit", Seat: "seat", Turn: "turn", At: now, Item: &message{Role: "user"}}
	for _, row := range []record{
		{Kind: "assistant"},
		{Kind: "tool_result", Item: &message{Role: "tool", CallID: "missing"}},
		{Kind: "file_intent"},
		{Kind: "correction"},
		{Kind: "unknown"},
	} {
		t.Run(row.Kind, func(t *testing.T) {
			row.Seat, row.Turn, row.At = "seat", "turn", now
			path := filepath.Join(t.TempDir(), "fixture.jsonl")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			enc := json.NewEncoder(f)
			for _, r := range []record{admission, row} {
				if err := enc.Encode(r); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if j, err := openJournal(path, "seat"); err == nil {
				j.file.Close()
				t.Fatal("invalid row accepted")
			}
		})
	}
}
