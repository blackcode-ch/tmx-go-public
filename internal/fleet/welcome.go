package fleet

import (
	_ "embed"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/model"
)

//go:embed welcome_core.md
var welcomeCore string

//go:embed welcome_tiny.md
var welcomeTiny string

func (f *Fleet) welcomeLocked(a model.Agent) string {
	profile := f.profileForLocked(a)
	template := welcomeCore
	if profile.Slug == "forge-local-worker" || a.Model == "forge-ollama/qwen2.5-7b-32k" {
		template = welcomeTiny
	}
	vars := f.promptVarsLocked(a, profile)
	brief := "(none)"
	if project := f.projects[a.ProjectID]; project != nil && project.Brief != "" {
		brief = project.Brief
	}
	threadID := f.projectThreadLocked(a.ProjectID)
	if links, err := f.st.LinksTo(model.AxisAgent, a.ID); err == nil {
		for i := len(links) - 1; i >= 0; i-- {
			if links[i].How == model.LinkAuto {
				threadID = links[i].ThreadID
				break
			}
		}
	}
	thread := "(none)"
	if threadID != "" {
		thread = f.threadTitleLocked(threadID)
	}
	return strings.TrimSpace(strings.NewReplacer(
		"{{AGENT_NAME}}", promptText(a.Name),
		"{{LEAD}}", promptText(vars["parent"]),
		"{{PROJECT}}", promptText(vars["project"]),
		"{{PROJECT_BRIEF}}", promptText(brief),
		"{{THREAD}}", promptText(thread),
		"{{MACHINE}}", promptText(f.opts.Machine),
		"{{HARNESS}}", string(a.Harness),
		"{{REFERENCE_PATH}}", `rules_read({name:"pages/welcome"})`,
	).Replace(template))
}
