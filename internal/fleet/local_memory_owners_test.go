package fleet

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
)

func TestNativeMemorySeparateOwnerStores(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	launch := func(f *Fleet) model.Agent {
		t.Helper()
		a, err := f.LaunchAgent(OwnerCaller, LaunchRequest{
			ProjectID: workerProject(t, f), Name: "same-seat-name", Harness: model.HarnessLocal, Model: "fixture",
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := newEnv(t).started()
	firstSeat := launch(first)
	firstMemory := first.bindLocalMemory(firstSeat, false)
	firstID, err := firstMemory(ctx, runner.LocalMemoryRequest{Tool: "memory_teach", Text: "quartz first owner's value",
		SourceEventID: "same-admission-id", SourceAt: now, ExpiresAt: now.Add(time.Hour).Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}

	second := newEnv(t).started()
	secondSeat := launch(second)
	secondMemory := second.bindLocalMemory(secondSeat, false)
	if _, err := secondMemory(ctx, runner.LocalMemoryRequest{Tool: "memory_teach", Text: "quartz second owner's value",
		SourceEventID: "same-admission-id", SourceAt: now, ExpiresAt: now.Add(time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	result, err := secondMemory(ctx, runner.LocalMemoryRequest{Tool: "memory_recall", Query: "quartz"})
	if err != nil || !strings.Contains(result, "second owner's value") || strings.Contains(result, "first owner's value") {
		t.Fatalf("second owner recall=%q err=%v", result, err)
	}
	if _, err := secondMemory(ctx, runner.LocalMemoryRequest{Tool: "memory_revoke", ID: firstID}); KindOf(err) != KindNotFound {
		t.Fatalf("foreign revoke=%v", err)
	}
	if _, err := second.bindLocalMemory(firstSeat, false)(ctx, runner.LocalMemoryRequest{Tool: "memory_recall", Query: "quartz"}); KindOf(err) != KindForbidden {
		t.Fatalf("foreign seat bind=%v", err)
	}
}
