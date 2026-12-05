package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/harness"
)

// SeedProjectTrust runs while the caller holds the Claude config start ticket.
// Only the resolved project under the daemon's workspace is eligible. Uploads
// are already granted through managed additionalDirectories.
func SeedProjectTrust(env []string, workspace, cwd string) error {
	if workspace == "" || !harness.TrustableFolder(cwd) {
		return nil
	}
	base, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil
	}
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil
	}
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}
	if err := CheckConfigDir(env); err != nil {
		return err
	}
	name := filepath.Join(ConfigDir(env), ".claude.json")
	raw, err := os.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	doc, err := jsonObject(raw)
	if err != nil {
		return err
	}
	projects, err := jsonObject(doc["projects"])
	if err != nil {
		return err
	}
	key := filepath.ToSlash(dir)
	entry, err := jsonObject(projects[key])
	if err != nil {
		return err
	}
	if string(entry["hasTrustDialogAccepted"]) == "true" {
		return nil
	}
	entry["hasTrustDialogAccepted"] = json.RawMessage("true")
	projects[key], err = json.Marshal(entry)
	if err != nil {
		return err
	}
	doc["projects"], err = json.Marshal(projects)
	if err != nil {
		return err
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(name, out, 0o600)
}

func jsonObject(raw []byte) (map[string]json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return nil, fmt.Errorf("invalid Claude config object")
		}
	}
	return m, nil
}
