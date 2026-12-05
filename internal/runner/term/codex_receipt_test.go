package term

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexReceiptRejectsOldAndMergedItems(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "05")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-date-session.jsonl")
	const exact = `{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"first QA marker"}]}}` + "\n"
	const merged = `{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"first QA marker and second"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(exact), 0600); err != nil {
		t.Fatal(err)
	}
	r := newCodexInputReceipt(home, "session", "first QA marker")
	if r.path != path || r.seen() {
		t.Fatal("pre-existing input confirmed a new send")
	}
	if err := os.WriteFile(path, []byte(exact+merged), 0600); err != nil {
		t.Fatal(err)
	}
	if r.seen() {
		t.Fatal("merged input confirmed a separate send")
	}
	if err := os.WriteFile(path, []byte(exact+merged+exact), 0600); err != nil {
		t.Fatal(err)
	}
	if !r.seen() {
		t.Fatal("exact new native user item was not recognized")
	}
}
