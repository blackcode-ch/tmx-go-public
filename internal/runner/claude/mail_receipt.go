package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxReceiptRead = 4 << 20

type inputReceipt struct {
	dir, session, prompt string
	offset               int64
	notBefore            time.Time
	file                 os.FileInfo
}

func newInputReceipt(dir, session, prompt string) inputReceipt {
	r := inputReceipt{dir: dir, session: session, prompt: prompt, notBefore: time.Now().Truncate(time.Millisecond)}
	if path := r.path(); path != "" {
		info, err := os.Stat(path)
		switch {
		case err == nil && info.Mode().IsRegular():
			r.file, r.offset = info, info.Size()
		case os.IsNotExist(err):
			// The first user record can create the transcript.
		default:
			r.dir = ""
		}
	}
	return r
}

func (r inputReceipt) path() string {
	if r.dir == "" || r.session == "" || strings.ContainsAny(r.session, `/\`) {
		return ""
	}
	return filepath.Join(r.dir, r.session+".jsonl")
}

func (r inputReceipt) wait(p *process) bool {
	if r.dir == "" || r.prompt == "" {
		return false
	}
	budget := 4 * time.Second
	if r.file == nil {
		budget = 20 * time.Second
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		if r.session == "" {
			p.mu.Lock()
			r.session = p.parser.sessionID
			p.mu.Unlock()
		}
		if r.seen() {
			return true
		}
		select {
		case <-p.done:
			return false
		case <-p.receiptStop:
			return r.seen()
		case <-timer.C:
			return r.seen()
		case <-ticker.C:
		}
	}
}

func (r inputReceipt) seen() bool {
	path := r.path()
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || (r.file != nil && !os.SameFile(r.file, info)) {
		return false
	}
	if _, err := f.Seek(r.offset, io.SeekStart); err != nil {
		return false
	}
	lines := bufio.NewScanner(io.LimitReader(f, maxReceiptRead))
	lines.Buffer(make([]byte, 4096), maxReceiptRead)
	lines.Split(func(data []byte, _ bool) (int, []byte, error) {
		if end := bytes.IndexByte(data, '\n'); end >= 0 {
			return end + 1, data[:end], nil
		}
		return 0, nil, nil
	})
	for lines.Scan() {
		var rec struct {
			transcriptRecord
			SessionID string `json:"sessionId"`
			Timestamp time.Time
		}
		if json.Unmarshal(lines.Bytes(), &rec) != nil || rec.Type != "user" || rec.IsMeta || rec.IsSidechain ||
			rec.Message == nil || rec.Message.Role != "user" || hasToolResult(rec.Message) ||
			rec.SessionID != r.session || rec.Timestamp.Before(r.notBefore) {
			continue
		}
		if inputText(rec.Message) == r.prompt {
			return true
		}
	}
	return false
}
