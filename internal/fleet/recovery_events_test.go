package fleet

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/fake"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

func TestFleetRecoveryReceiptRejectsStaleProcessAfterRestart(t *testing.T) {
	e := newEnv(t)
	f := e.started()
	seat, err := f.LaunchAgent(OwnerCaller, LaunchRequest{
		ProjectID: workerProject(t, f), Name: "recovery-seat", Harness: model.HarnessLocal, Model: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	old := f.agents[seat.ID]
	oldProc := old.proc
	f.mu.Unlock()

	accepted := runner.Event{Kind: runner.EvInputAccepted, Recovery: &runner.RecoverySignal{
		TurnID: "turn-fixture", DeliveryID: "mail-fixture", Detail: runner.RecoveryDetail{Evidence: "native", ReceiptID: "journal-fixture"},
	}}
	f.handleEvent(old, oldProc, accepted)
	first, err := e.st.RecoveryRecords(seat.ID, 0, 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("initial persisted acceptance: %+v, %v", first, err)
	}
	env := first[0].Envelope
	if first[0].Rejection != "" || env.SchemaVersion != 1 || env.Kind != runner.EvInputAccepted || env.Sequence != 1 ||
		env.NodeID != "testbox" || env.SeatID != seat.ID || env.SessionID != seat.ID || env.ProcessGeneration == "" || env.AtUTC.IsZero() ||
		env.TurnID != "turn-fixture" || env.DeliveryID != "mail-fixture" || env.Detail.ReceiptID != "journal-fixture" || env.Detail.Evidence != "native" {
		t.Fatalf("acceptance: %+v", first[0])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open((config.Paths{Home: e.home}).DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e.st = db
	e.chat = fake.New()
	reopened := e.started()
	reopened.mu.Lock()
	current := reopened.agents[seat.ID]
	newProc := current.proc
	reopened.mu.Unlock()
	if newProc == nil || newProc == oldProc {
		t.Fatal("expected a replacement process")
	}
	reopened.handleEvent(current, newProc, runner.Event{Kind: runner.EvReady, Recovery: &runner.RecoverySignal{}})
	reopened.handleEvent(current, newProc, accepted) // replay of durable input is deduplicated
	reopened.handleEvent(old, oldProc, accepted)
	records, err := db.RecoveryRecords(seat.ID, 0, 10)
	if err != nil || len(records) != 3 {
		t.Fatalf("expected accepted, ready, stale: %+v, %v", records, err)
	}
	if records[0].Envelope != env {
		t.Fatalf("changed admission: %+v", records[0])
	}
	ready, stale := records[1], records[2]
	if ready.Envelope.Sequence != 2 || ready.Envelope.ProcessGeneration == env.ProcessGeneration ||
		ready.Envelope.SessionID != env.SessionID || ready.Rejection != "" || ready.Envelope.Kind != runner.EvReady {
		t.Fatalf("replacement ready: %+v", ready)
	}
	if stale.Rejection != "stale_generation" || stale.Envelope.Sequence != 3 ||
		stale.Envelope.ProcessGeneration != env.ProcessGeneration || stale.Envelope.Detail.ReceiptID != env.Detail.ReceiptID {
		t.Fatalf("stale event: %+v", stale)
	}
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("persisted stale generation receipt: %s", raw)
	for _, detail := range []runner.RecoveryDetail{
		{Reason: runner.WaitRoutineInput}, {Evidence: "native"}, {Reason: "unknown", Evidence: "native"}, {Reason: runner.WaitRoutineInput, Evidence: "unknown"},
		{Reason: runner.WaitRoutineInput, Evidence: "native"},
	} {
		reopened.handleEvent(current, newProc, runner.Event{Kind: runner.EvWaiting, Recovery: &runner.RecoverySignal{Detail: detail}})
	}
	terminal := *accepted.Recovery
	terminal.Detail.Status = runner.TurnCompleted
	for range 2 {
		reopened.handleEvent(current, newProc, runner.Event{Kind: runner.EvResult, Recovery: &terminal})
	}
	replay, err := db.RecoveryRecords(seat.ID, 3, 10)
	if err != nil || len(replay) != 2 || replay[0].Envelope.Kind != runner.EvWaiting || replay[1].Envelope.Kind != runner.EvResult {
		t.Fatalf("expected one valid waiting and one deduplicated result: %+v %v", replay, err)
	}
}
