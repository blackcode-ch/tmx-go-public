package runner

type ContextUsage struct {
	TurnID        string `json:"turn_id"`
	ContextUsed   int    `json:"context_used"`
	ContextWindow int    `json:"context_window"`
	Estimated     bool   `json:"estimated"`
}
