package local

import "github.com/blackcode-ch/tmx-go/internal/runner"

func contextUsage(turn string, window int, sample ModelSample) runner.ContextUsage {
	usage := runner.ContextUsage{TurnID: turn, ContextWindow: window}
	switch {
	case sample.PromptTokens != nil:
		usage.ContextUsed = *sample.PromptTokens
	case sample.EvaluatedPromptTokens != nil && sample.CacheTokens != nil:
		usage.ContextUsed = *sample.EvaluatedPromptTokens + *sample.CacheTokens
	default:
		// Ollama can report only evaluated tokens on a cache hit. Never
		// present that suffix as the entire context.
		usage.ContextUsed = (sample.InputBytes + 3) / 4
		usage.Estimated = true
	}
	return usage
}
