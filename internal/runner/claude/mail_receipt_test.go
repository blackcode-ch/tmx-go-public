package claude

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func userTranscriptLine(session, prompt string, timestamp time.Time, meta bool) []byte {
	return mustLine(map[string]any{
		"type": "user", "sessionId": session, "timestamp": timestamp, "isMeta": meta,
		"message": map[string]string{"role": "user", "content": prompt},
	})
}

func TestClaudeChatReceiptRejectsOldAndNonUserInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	old := time.Now().Add(-time.Minute)
	if err := os.WriteFile(path, userTranscriptLine("session", "mail", old, false), 0600); err != nil {
		t.Fatal(err)
	}
	r := newInputReceipt(dir, "session", "mail")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	appendLine := func(line []byte) {
		t.Helper()
		if _, err := f.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range [][]byte{
		userTranscriptLine("session", "mail", old, false),
		userTranscriptLine("other", "mail", time.Now(), false),
		userTranscriptLine("session", "mail", time.Now(), true),
		userTranscriptLine("session", "mail plus other input", time.Now(), false),
	} {
		appendLine(line)
	}
	line := userTranscriptLine("session", "mail", time.Now(), false)
	appendLine(line[:len(line)-1])
	if r.seen() {
		t.Fatal("stale, foreign, meta, merged or incomplete transcript accepted")
	}
	appendLine(line[len(line)-1:])
	if !r.seen() {
		t.Fatal("new exact user record did not confirm input")
	}
}

type receiptTestPipes struct {
	pipes
	write func([]byte) (int, error)
}

func (c receiptTestPipes) Write(b []byte) (int, error) { return c.write(b) }

func TestClaudeChatMailReceiptPrecedesFastResult(t *testing.T) {
	const prompt = "Caveat: first mail\n"
	cwd, root := t.TempDir(), t.TempDir()
	gotWrite := make(chan string, 1)
	c := receiptTestPipes{write: func(b []byte) (int, error) {
		var m struct{ Message struct{ Content string } }
		if err := json.Unmarshal(b, &m); err != nil {
			return 0, err
		}
		gotWrite <- m.Message.Content
		return len(b), nil
	}}
	p := (chatRunner{log: slog.Default()}).newProcess(c, runner.Spec{Cwd: cwd, Env: []string{EnvConfigDir + "=" + root}}, 0)
	t.Cleanup(func() { close(p.done) })
	returned := make(chan error, 1)
	go func() { returned <- p.SendMail(prompt, []string{"message-id"}) }()
	select {
	case got := <-gotWrite:
		if got != prompt {
			t.Fatal(got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no stdin write")
	}
	go p.handle([]byte(`{"type":"result","subtype":"success","session_id":"fresh","result":"done"}`))
	// A fresh session ID can first appear in the result. It must reach receipt
	// discovery while the result and Idle remain behind the native evidence.
	deadline := time.After(2 * time.Second)
	waitingForSession := true
	for waitingForSession {
		select {
		case ev := <-p.events:
			if ev.Kind == runner.EvSession && ev.SessionID == "fresh" {
				waitingForSession = false
			}
		case <-deadline:
			t.Fatal("fast result did not disclose fresh session")
		}
	}
	select {
	case ev := <-p.events:
		t.Fatalf("event published before native admission: %+v", ev)
	case err := <-returned:
		t.Fatalf("SendMail returned before native admission: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	dir := ProjectDir(root, cwd)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fresh.jsonl"), userTranscriptLine("fresh", prompt, time.Now(), false), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SendMail did not confirm native input")
	}
	submitted, result := false, false
	deadline = time.After(2 * time.Second)
	for {
		select {
		case ev := <-p.events:
			switch {
			case ev.Kind == runner.EvMailDelivery:
				if ev.Delivery != "submitted" || len(ev.MessageIDs) != 1 || ev.MessageIDs[0] != "message-id" {
					t.Fatal(ev)
				}
				submitted = true
			case ev.Kind == runner.EvTimeline && ev.Entry != nil:
				if !submitted || ev.Entry.Kind != model.EntryResult {
					t.Fatal(ev)
				}
				result = true
			case ev.Kind == runner.EvState && ev.State == model.StateIdle:
				if !submitted || !result {
					t.Fatal("Idle preceded native receipt or result")
				}
				return
			}
		case <-deadline:
			t.Fatal("native submission, result and Idle did not all arrive")
		}
	}
}
