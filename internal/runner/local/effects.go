package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
)

func readBounded(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	if len(b) > maxFile {
		return "", fmt.Errorf("file exceeds %d bytes", maxFile)
	}
	return string(b), err
}

func systemInfo(ctx context.Context, command string) (string, error) {
	if command != "system_info" {
		return "", fmt.Errorf("unsupported diagnostic %q", command)
	}
	stats, err := sysinfo.MachineStats()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("OS: %s\nArchitecture: %s\nLogical CPUs: %d\nTotal RAM bytes: %d\nAvailable RAM bytes: %d\ntmx daemon: running",
		runtime.GOOS, runtime.GOARCH, stats.Cores, stats.MemTotal, stats.MemFree), ctx.Err()
}

type filePlan struct {
	Before string
	Text   string
}

func writeEffect(root *os.Root, id, path string, args map[string]string, edit bool, intent *message, save func(message) error) (string, error) {
	contents, err := readFile(root, path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	before := "missing"
	if err == nil {
		before = fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	}
	var plan filePlan
	if intent != nil {
		if err := json.Unmarshal([]byte(intent.Content), &plan); err != nil {
			return "", err
		}
	} else {
		plan = filePlan{Before: before, Text: args["text"]}
		if edit {
			old := args["old"]
			if err != nil || old == "" || strings.Count(contents, old) != 1 {
				return "", fmt.Errorf("edit requires one exact match")
			}
			at := strings.Index(contents, old)
			if strings.Contains(contents[at+1:], old) {
				return "", fmt.Errorf("edit requires one exact match")
			}
			plan.Text = strings.Replace(contents, old, plan.Text, 1)
		}
		if len(plan.Text) > maxFile {
			return "", fmt.Errorf("write exceeds %d bytes", maxFile)
		}
		data, err := json.Marshal(plan)
		if err != nil {
			return "", err
		}
		if err := save(message{CallID: id, Content: string(data)}); err != nil {
			return "", err
		}
	}
	if before == fmt.Sprintf("%x", sha256.Sum256([]byte(plan.Text))) {
		return path, nil
	}
	if before != plan.Before {
		return "", fmt.Errorf("file changed since write was planned")
	}

	// Stage and rename within the opened project root. A restart uses the same
	// plan and recognizes a destination that already contains the expected data.
	digest := sha256.Sum256([]byte(id))
	parent := filepath.Dir(path)
	if err := root.MkdirAll(parent, 0755); err != nil {
		return "", err
	}
	tmp := filepath.Join(parent, ".tmx-write-"+hex.EncodeToString(digest[:16]))
	if intent != nil {
		if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(tmp)
	_, err = f.WriteString(plan.Text)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := root.Rename(tmp, path); err != nil {
		return "", err
	}
	return path, nil
}
