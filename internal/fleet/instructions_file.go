package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/rules"
)

const instructionsFileName = "instructions.md"

// agentInstructionsLocked preserves oversized instructions in the agent's own
// uploads directory, already readable under the guard. Never return a pointer
// until the full file has been written successfully. On error text is the full
// prompt, so typed reminders can still deliver it without a command-line limit.
func (f *Fleet) agentInstructionsLocked(a model.Agent, suffix string) (text, path string, err error) {
	// Capture one catalog version per launch. Compute the existing profile and
	// fleet rules before appending the digest so it cannot demote those rules.
	digest := f.resourceDigestLocked()
	suffix += "\n\n" + f.welcomeLocked(a)
	text = f.fullSystemPromptLocked(a, false) + suffix + digest
	oversized := rules.Units(text) > PromptCap-promptMargin
	windowsClaudeTerminal := runtime.GOOS == "windows" && a.Harness == model.HarnessClaude && a.Mode == model.ModeTerminal
	catalogInstructionsFile := digest != "" && (a.Harness == model.HarnessOpenCode || a.Harness == model.HarnessPi)
	if !oversized && !windowsClaudeTerminal && !catalogInstructionsFile {
		return text, "", nil
	}
	if oversized {
		text = f.fullSystemPromptLocked(a, true) + suffix + digest
	}
	path = filepath.Join(f.opts.Paths.UploadsDir(), a.ID, instructionsFileName)
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		err = config.WriteFileAtomic(path, []byte(text), 0o600)
	}
	if err != nil {
		return text, "", fmt.Errorf("write full agent instructions: %w", err)
	}
	if !oversized {
		// The native adapter reads the file at launch. Keep the inline
		// text for later mail formatting, out of the launcher argv.
		return text, path, nil
	}
	pointer := fmt.Sprintf("Your full instructions are in %q; read them first, in full, before acting. Nothing in that file is optional.\n", path)
	inline := pointer + "\n" + worksFirstRules + "\n\n" + calibrationRules
	if rules.Units(inline) <= PromptCap-promptMargin {
		return inline, path, nil
	}
	return pointer, path, nil
}
