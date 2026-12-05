package term

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeReceiptRequiresNewNativeUserItem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	user := `{"type":"user","message":{"role":"user","content":"exact message"}}` + "\n"
	queue := `{"type":"queue-operation","operation":"enqueue","content":"exact message"}` + "\n"
	if err := os.WriteFile(path, []byte(user), 0600); err != nil {
		t.Fatal(err)
	}
	receipt := newClaudeInputReceipt(&transcript{path: path}, "exact message")
	if err := os.WriteFile(path, []byte(user+queue), 0600); err != nil {
		t.Fatal(err)
	}
	if receipt.seen() {
		t.Fatal("old input or queue record confirmed delivery")
	}
	if err := os.WriteFile(path, []byte(user+queue+user), 0600); err != nil {
		t.Fatal(err)
	}
	if !receipt.seen() {
		t.Fatal("new exact user item did not confirm delivery")
	}
}

func TestFreshCodexReceiptWaitsForDiscoveredNativeItem(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "05")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-date-new-session.jsonl")
	const text = "first input on this launch"
	cutoff := time.Now().UTC().Truncate(time.Millisecond)
	receipt := newCodexInputReceipt(home, "", text)
	receipt.notBefore = cutoff
	discovered := ""
	receipt.discover = func() string { return discovered }
	if receipt.seen() {
		t.Fatal("missing session claimed submitted")
	}
	item := func(stamp time.Time) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", stamp.Format(time.RFC3339Nano), text)
	}
	stale := item(cutoff.Add(-time.Second))
	if err := os.WriteFile(path, []byte(stale), 0600); err != nil {
		t.Fatal(err)
	}
	discovered = path
	if receipt.seen() {
		t.Fatal("an old identical item confirmed the fresh send")
	}
	if err := os.WriteFile(path, []byte(stale+item(cutoff)), 0600); err != nil {
		t.Fatal(err)
	}
	if !receipt.seen() {
		t.Fatal("the matching native item after discovery did not confirm the send")
	}
}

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
