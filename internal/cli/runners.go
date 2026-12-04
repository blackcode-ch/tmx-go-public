package cli

import (
	"os"
	"path/filepath"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/claude"
	"github.com/blackcode-ch/tmx-go/internal/runner/codex"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
	"github.com/blackcode-ch/tmx-go/internal/runner/term"
)

// runners wires the real runners into the daemon's fleet. Chat mode dispatches by harness
// (Claude's stream-json, Codex's app-server); terminal mode runs any harness's TUI or a shell.
func runners(home, localBaseURL string) map[model.Mode]runner.Runner {
	return map[model.Mode]runner.Runner{
		model.ModeChat: runner.ByHarness{
			model.HarnessClaude: claude.New(), model.HarnessCodex: codex.New(),
			model.HarnessLocal: &local.Runner{
				JournalDir: filepath.Join(home, "local-harness"), BaseURL: localBaseURL,
				TerseOutput:  os.Getenv("TMXG_LOCAL_TERSE_OUTPUT") == "1",
				ReceiptReply: os.Getenv("TMXG_LOCAL_RECEIPT_REPLY") == "1",
			},
		},
		model.ModeTerminal: term.New(),
	}
}
