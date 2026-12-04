package local

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

func TestReceiptReplyReplaysWithTheSameEffectKey(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	mails := map[string]bool{}
	p := &process{root: root, journal: &journal{seat: "fixture"}}
	p.model.tools = definitions(true, false, false, true)
	p.effect = func(_ context.Context, seat, key, name string, raw json.RawMessage) (string, error) {
		var args map[string]string
		contents, err := root.ReadFile("audit.md")
		if err != nil || string(contents) != "audit" || json.Unmarshal(raw, &args) != nil ||
			seat != "fixture" || name != "mail_reply" || args["message_id"] != "incoming" || args["body"] != "audit.md" {
			t.Fatalf("unexpected reply to %s via %s: %s, receipt %q (%v)", seat, name, raw, contents, err)
		}
		mails[key] = true
		return "reply", nil
	}
	c := call{ID: "tool-1", Type: "function", Function: function{
		Name: receiptReplyTool, Arguments: `{"path":"audit.md","text":"audit","message_id":"incoming"}`,
	}}
	save := func(message) error { t.Fatal("unexpected file intent"); return nil }
	if _, err := runTool(context.Background(), p, record{}, c, nil, nil, save); err == nil {
		t.Fatal("reply outside this turn was accepted")
	}
	var intent message
	admit := record{Mail: []string{"incoming"}}
	if _, err := runTool(context.Background(), p, admit, c, nil, nil, func(m message) error {
		intent = m
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(context.Background(), p, admit, c, nil, &intent, save); err != nil {
		t.Fatal(err)
	}
	if len(mails) != 1 || !mails[c.ID] {
		t.Fatalf("expected one stable mail effect key, got %v", mails)
	}
}

func TestExactEditReplayAcrossResultGap(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const path = "receipt.md"
	if err := root.WriteFile(path, []byte("audit"), 0600); err != nil {
		t.Fatal(err)
	}
	args := map[string]string{"old": "audit", "text": "audit completed"}
	var durable message
	save := func(m message) error {
		durable = m
		return nil
	}
	if _, err := writeEffect(root, "tool-1", path, args, true, nil, save); err != nil {
		t.Fatal(err)
	}
	if durable.CallID != "tool-1" {
		t.Fatalf("missing durable file intent: %+v", durable)
	}
	// Simulate the file rename landing before the runner writes tool_result.
	if _, err := writeEffect(root, "tool-1", path, args, true, &durable, func(message) error {
		t.Fatal("replay generated a second file intent")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := root.ReadFile(path); err != nil || string(got) != "audit completed" {
		t.Fatalf("file %q, %v", got, err)
	}
}
