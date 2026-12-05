package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSeedProjectTrustUsesExactManagedWorkspace(t *testing.T) {
	root := t.TempDir()
	cfg, workspace, outside := filepath.Join(root, "config"), filepath.Join(root, "workspace"), filepath.Join(root, "outside")
	project := filepath.Join(workspace, "project")
	for _, dir := range []string{cfg, project, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(cfg, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"retained":true,"projects":{"/other":{"hasTrustDialogAccepted":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{EnvConfigDir + "=" + cfg}
	for _, dir := range []string{workspace, outside, project, project} {
		if err := SeedProjectTrust(env, workspace, dir); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Retained bool
		Projects map[string]struct{ HasTrustDialogAccepted bool }
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if !config.Retained || len(config.Projects) != 2 || config.Projects["/other"].HasTrustDialogAccepted ||
		!config.Projects[filepath.ToSlash(realPath(project))].HasTrustDialogAccepted {
		t.Fatalf("unexpected trust settings: %s", raw)
	}
}
