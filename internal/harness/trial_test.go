package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/hiddenexec"
	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestMCPServerNameDistinct(t *testing.T) {
	args := strings.Join(CodexMCPArgs(&runner.MCPServer{Command: "tmxg", Args: []string{"mcp"}}), " ")
	if !strings.Contains(args, "mcp_servers.tmxg.command=") || strings.Contains(args, "mcp_servers.tmx.") {
		t.Fatalf("Python MCP not isolated: %s", args)
	}
}

func TestLiveCodexLegacyMCPConfig(t *testing.T) {
	executable := os.Getenv("TMXG_CODEX_PROBE_EXE")
	if executable == "" {
		t.Skip("explicit no-model Codex configuration probe")
	}
	for _, tc := range []struct {
		name, transport, config string
		project, trusted        bool
	}{
		{name: "empty reviewer"},
		{name: "legacy stdio", transport: "stdio", config: "[mcp_servers.'tmx']\ncommand = 'unused'\n"},
		{name: "legacy URL", transport: "streamable_http", config: "[mcp_servers.tmx]\nurl = 'https://example.invalid/mcp'\n"},
		{name: "trusted project", transport: "stdio", config: "[mcp_servers.tmx]\ncommand = 'unused'\n", project: true, trusted: true},
		{name: "untrusted project", config: "[mcp_servers.tmx]\ncommand = 'unused'\n", project: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cwd, config := root, tc.config
			if tc.project {
				cwd = filepath.Join(root, "work")
				dir := filepath.Join(cwd, ".codex")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0600); err != nil {
					t.Fatal(err)
				}
				if err := hiddenexec.Command("git", "-C", cwd, "init", "-q").Run(); err != nil {
					t.Fatal(err)
				}
				trust := "untrusted"
				if tc.trusted {
					trust = "trusted"
				}
				config = "[projects." + tomlString(cwd) + "]\ntrust_level = " + tomlString(trust) + "\n"
			}
			if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			spec := runner.Spec{
				Command: executable, Cwd: cwd, Env: []string{"CODEX_HOME=" + root},
				PermissionMode: "plan", CodexWindowsSandbox: true,
				MCP: &runner.MCPServer{Command: "tmxg", Args: []string{"mcp"}},
			}
			args := CodexAppServerArgs(spec)
			if !slices.Contains(args, `sandbox_mode="read-only"`) {
				t.Fatalf("reviewer sandbox changed: %v", args)
			}
			if got := slices.Contains(args, "mcp_servers.tmx.enabled=false"); got != (tc.transport != "") {
				t.Fatalf("legacy override presence %v for %q", got, tc.transport)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := hiddenexec.CommandContext(ctx, executable, append(args[1:], "mcp", "list", "--json")...)
			cmd.Dir = spec.Cwd
			cmd.Env = append(os.Environ(), spec.Env...)
			output, err := cmd.Output()
			if err != nil {
				t.Fatalf("Codex rejected the launch configuration: %v", err)
			}
			var servers []struct {
				Name      string
				Enabled   bool
				Transport struct{ Type string }
			}
			if err := json.Unmarshal(output, &servers); err != nil {
				t.Fatal(err)
			}
			var goEnabled, legacyFound bool
			for _, server := range servers {
				switch server.Name {
				case "tmxg":
					goEnabled = server.Enabled
				case "tmx":
					legacyFound = true
					if server.Enabled || server.Transport.Type != tc.transport {
						t.Fatalf("legacy server enabled or transport changed: %+v", server)
					}
				}
			}
			if !goEnabled || legacyFound != (tc.transport != "") {
				t.Fatalf("unexpected Go/legacy inventory: %v / %v", goEnabled, legacyFound)
			}
		})
	}
}
