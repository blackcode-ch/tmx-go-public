package codexguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEffectiveProbeRetriesMissingResponseOnly(t *testing.T) {
	mismatch := errors.New("managed policy mismatch")
	for _, tc := range []struct {
		name          string
		first, second error
		want          error
		calls         int
	}{
		{"transient", errConfigResponseMissing, nil, nil, 2},
		{"still missing", errConfigResponseMissing, errConfigResponseMissing, errConfigResponseMissing, 2},
		{"mismatch", mismatch, nil, mismatch, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := retryEffectiveProbe(context.Background(), func() error {
				calls++
				if calls == 1 {
					return tc.first
				}
				return tc.second
			})
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("probe calls=%d err=%v, want %d %v", calls, err, tc.calls, tc.want)
			}
		})
	}
}

// Explicit opt-in: config inspection only, no authentication or model turn.
func TestLiveCodexConfigLayers(t *testing.T) {
	exe := os.Getenv("TMXG_CODEX_PROBE_EXE")
	if exe == "" {
		t.Skip("set TMXG_CODEX_PROBE_EXE to inspect a local native Codex without a model turn")
	}
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(work, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".codex", "config.toml"), []byte("notify=['tmx_fixture_never_run']\n[mcp_servers.foreign]\ncommand='tmx_fixture_never_run'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := NewConfig(filepath.Join(root, "home"), work, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var env []string
	for _, key := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "PATH"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	env = append(env, "CODEX_HOME="+l.Home)
	if err := ProbeEffective(context.Background(), exe, []string{"app-server", "--strict-config"}, env, work, ""); err != nil {
		t.Fatal(err)
	}
}
