package term

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/harness"
)

type nativeInputReceipt struct {
	path      string
	offset    int64
	expected  string
	notBefore time.Time
	discover  func() string
	match     func([]byte) bool
}

func (w *watcher) codexHome() string {
	home, _ := os.UserHomeDir()
	root := harness.CodexHome(home)
	for _, entry := range w.spec.Env {
		key, value, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "CODEX_HOME") && value != "" {
			root = value
		}
	}
	return root
}

func newCodexInputReceipt(home, session, text string) *nativeInputReceipt {
	r := &nativeInputReceipt{expected: normText(text)}
	path := harness.CodexRolloutPath(home, session)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		r.path, r.offset = path, info.Size()
	}
	return r
}

func (r *nativeInputReceipt) wait(done <-chan struct{}) bool {
	if (r.path == "" && r.discover == nil) || r.expected == "" {
		return false
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	budget := 4 * time.Second
	if r.path == "" {
		// A fresh conversation is only persisted after its first input.
		budget = 20 * time.Second
	}
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	for {
		if r.seen() {
			return true
		}
		select {
		case <-done:
			return false
		case <-deadline.C:
			return r.seen()
		case <-tick.C:
		}
	}
}

// Match a complete user item added after this paste. A different or merged
// input and a pre-existing identical item cannot confirm delivery.
func (r *nativeInputReceipt) seen() bool {
	if r.path == "" {
		if r.discover == nil {
			return false
		}
		r.path = r.discover()
		if r.path == "" {
			return false
		}
	}
	file, err := os.Open(r.path)
	if err != nil {
		return false
	}
	defer file.Close()
	if _, err := file.Seek(r.offset, io.SeekStart); err != nil {
		return false
	}
	lines := bufio.NewScanner(io.LimitReader(file, maxTranscriptRead))
	lines.Buffer(make([]byte, 4096), maxTranscriptRead)
	for lines.Scan() {
		if r.match != nil {
			if r.match(lines.Bytes()) {
				return true
			}
			continue
		}
		var record struct {
			Type      string
			Timestamp time.Time
			Payload   struct {
				Role    string
				Content []struct{ Type, Text string }
			}
		}
		if json.Unmarshal(lines.Bytes(), &record) != nil || record.Type != "response_item" || record.Payload.Role != "user" {
			continue
		}
		if !r.notBefore.IsZero() && record.Timestamp.Before(r.notBefore) {
			continue
		}
		var text []string
		for _, part := range record.Payload.Content {
			if part.Type == "input_text" || part.Type == "text" {
				text = append(text, part.Text)
			}
		}
		if normText(strings.Join(text, "\n")) == r.expected {
			return true
		}
	}
	return false
}
