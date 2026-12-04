package local

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestResumedTurnGetsNewAttemptDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respond(w, message{Role: "assistant", Content: "done"})
	}))
	defer server.Close()
	dir := t.TempDir()
	admit := record{Kind: "admit", Seat: "seat", Turn: "old-turn", At: time.Now().Add(-time.Hour), Item: &message{Role: "user", Content: "audit"}}
	raw, err := json.Marshal(admit)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%x.jsonl", sha256.Sum256([]byte(admit.Seat))))
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := Runner{JournalDir: dir, BaseURL: server.URL}
	p, err := r.Start(ctx, runner.Spec{AgentID: admit.Seat, Model: "fake", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(ctx)
	result := waitEvent(t, p, runner.EvResult).Recovery
	if result.TurnID != admit.Turn || result.Detail.Status != runner.TurnCompleted {
		t.Fatalf("resumed result %+v", result)
	}
}

func TestJournaledFinalReplyFinishesAtExpiredDeadline(t *testing.T) {
	p := &process{}
	admit := record{Turn: "turn", Item: &message{Role: "user", Content: "prompt"}}
	rows := []record{{Kind: "assistant", Turn: "turn", Item: &message{Role: "assistant", Content: "persisted reply"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	answer, failure, err := p.turn(ctx, admit, rows)
	if err != nil || failure != "" || answer != "persisted reply" {
		t.Fatalf("answer=%q failure=%q error=%v", answer, failure, err)
	}
}
