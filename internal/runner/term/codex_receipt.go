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

type codexInputReceipt struct {
	path     string
	offset   int64
	expected string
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

func newCodexInputReceipt(home, session, text string) *codexInputReceipt {
	r := &codexInputReceipt{expected: normText(text)}
	path := harness.CodexRolloutPath(home, session)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		r.path, r.offset = path, info.Size()
	}
	return r
}

func (r *codexInputReceipt) wait(done <-chan struct{}) bool {
	if r.path == "" || r.expected == "" {
		return false
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(4 * time.Second)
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
func (r *codexInputReceipt) seen() bool {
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
		var record struct {
			Type    string
			Payload struct {
				Role    string
				Content []struct{ Type, Text string }
			}
		}
		if json.Unmarshal(lines.Bytes(), &record) != nil || record.Type != "response_item" || record.Payload.Role != "user" {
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
