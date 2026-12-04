package local

import (
	"context"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

// MemoryProvider is bound to one seat by the daemon before the turn starts.
type MemoryProvider interface {
	RunMemory(context.Context, runner.LocalMemoryRequest) (string, error)
}

type memoryFunc func(context.Context, runner.LocalMemoryRequest) (string, error)

func (f memoryFunc) RunMemory(ctx context.Context, req runner.LocalMemoryRequest) (string, error) {
	return f(ctx, req)
}

func (p *process) runMemory(ctx context.Context, admit record, name string, args map[string]string) (string, error) {
	return p.memory.RunMemory(ctx, runner.LocalMemoryRequest{
		Tool: name, Text: args["text"], Query: args["query"], ID: args["id"],
		ExpiresAt: args["expires_at"], SourceEventID: admit.ID, SourceAt: admit.At,
	})
}
