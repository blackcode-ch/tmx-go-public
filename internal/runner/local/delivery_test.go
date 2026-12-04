package local

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

// Fae 520 D1 (eu48b9fgt9) stayed queued after a successful startup turn.
func TestFae520D1Followup(t *testing.T) {
	const delivery = "eu48b9fgt9"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respond(w, message{Role: "assistant", Content: "Finished"})
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := Runner{JournalDir: t.TempDir(), BaseURL: server.URL}
	s := runner.Spec{AgentID: "d1-seat", Model: "fake", Cwd: t.TempDir()}
	proc, err := r.Start(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Stop(ctx)
	ready := waitEvent(t, proc, runner.EvReady).Recovery
	if ready == nil || ready.TurnID != "" || ready.DeliveryID != "" || ready.Detail.Evidence != "native" {
		t.Fatalf("ready: %+v", ready)
	}
	if err := proc.Send("startup"); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, proc, runner.EvResult)
	if wait := waitEvent(t, proc, runner.EvWaiting).Recovery; wait.Detail.Reason != runner.WaitRoutineInput || wait.Detail.Evidence != "native" {
		t.Fatalf("waiting: %+v", wait)
	}
	enqueue := func(p runner.Process) {
		t.Helper()
		if err := p.(runner.MailSender).SendMail("D1 queued follow-up", []string{delivery}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(proc)
	accept := waitEvent(t, proc, runner.EvInputAccepted).Recovery
	if accept.DeliveryID != delivery || accept.Detail.ReceiptID == "" || accept.Detail.Evidence != "native" || accept.TurnID == "" {
		t.Fatalf("accept: %+v", accept)
	}
	result := waitEvent(t, proc, runner.EvResult).Recovery
	if result.TurnID != accept.TurnID || result.DeliveryID != delivery ||
		result.Detail.ReceiptID != accept.Detail.ReceiptID || result.Detail.Status != runner.TurnCompleted {
		t.Fatalf("result: %+v", result)
	}
	admissions, completions := 0, 0
	for _, row := range proc.(*process).snapshot() {
		if row.Turn == accept.TurnID {
			switch row.Kind {
			case "admit":
				admissions++
				if row.ID != accept.Detail.ReceiptID {
					t.Fatalf("admission binding: %+v", row)
				}
			case "complete":
				completions++
			}
		}
	}
	if admissions != 1 || completions != 1 {
		t.Fatalf("admissions=%d completions=%d", admissions, completions)
	}
	if err := proc.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	reopened, err := r.Start(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Stop(ctx)
	waitEvent(t, reopened, runner.EvReady)
	enqueue(reopened)
	waitEvent(t, reopened, runner.EvInputAccepted) // startup admission is also replayed to Fleet
	if replay := waitEvent(t, reopened, runner.EvInputAccepted).Recovery; *replay != *accept {
		t.Fatalf("replayed different D1 receipt: %+v", replay)
	}
	if replay := waitEvent(t, reopened, runner.EvResult).Recovery; *replay != *result {
		t.Fatalf("replayed D1 result: %+v", replay)
	}
	waitEvent(t, reopened, runner.EvWaiting)
}
