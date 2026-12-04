package localteam

import (
	"context"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

type receiptFixture struct {
	recovery []store.RecoveryRecord
	timeline []model.TimelineEntry
}

func (f receiptFixture) Agent(id string) (model.Agent, error) {
	return model.Agent{ID: id, State: model.StateIdle}, nil
}

func (f receiptFixture) RecoveryEvents(_ string, after uint64) ([]store.RecoveryRecord, error) {
	for i, row := range f.recovery {
		if row.Envelope.Sequence > after {
			return f.recovery[i:], nil
		}
	}
	return nil, nil
}

func (f receiptFixture) Timeline(_ string, after int64, _ int) ([]model.TimelineEntry, error) {
	for i, row := range f.timeline {
		if row.Seq > after {
			return f.timeline[i:], nil
		}
	}
	return nil, nil
}

func TestAwaitDeliveryUsesNativeReceipt(t *testing.T) {
	for _, name := range []string{"interleaved", "startup"} {
		t.Run(name, func(t *testing.T) {
			var source receiptFixture
			add := func(kind runner.EventKind, seat, mail, turn, receipt, rejection string) {
				e := store.RecoveryEnvelope{Kind: kind, SeatID: seat, DeliveryID: mail, TurnID: turn, Sequence: uint64(len(source.recovery) + 1),
					Detail: runner.RecoveryDetail{Evidence: "native", ReceiptID: receipt, Status: runner.TurnCompleted}}
				source.recovery = append(source.recovery, store.RecoveryRecord{Envelope: e, Rejection: rejection})
			}
			text := func(seat, turn, receipt, body string) {
				source.timeline = append(source.timeline, model.TimelineEntry{
					Seq: int64(len(source.timeline) + 1), AgentID: seat, Kind: model.EntryAssistant, Text: body,
					Meta: map[string]any{"turn_id": turn, "receipt_id": receipt},
				}, model.TimelineEntry{
					Seq: int64(len(source.timeline) + 2), AgentID: seat, Kind: model.EntryResult,
					Meta: map[string]any{"turn_id": turn},
				})
			}
			if name == "startup" {
				add(runner.EvResult, "seat", "", "startup", "startup-receipt", "")
				text("seat", "startup", "startup-receipt", "startup answer")
			}
			add(runner.EvInputAccepted, "seat", "wanted-mail", "wanted-turn", "wanted-receipt", "")
			if name == "interleaved" {
				add(runner.EvResult, "other", "wanted-mail", "wanted-turn", "wanted-receipt", "")
				text("other", "wanted-turn", "wanted-receipt", "other seat answer")
				add(runner.EvResult, "seat", "older-mail", "older-turn", "older-receipt", "")
				text("seat", "older-turn", "older-receipt", "older answer")
				add(runner.EvResult, "seat", "wanted-mail", "wanted-turn", "wrong-receipt", "")
				text("seat", "wanted-turn", "wrong-receipt", "wrong receipt answer")
				add(runner.EvResult, "seat", "wanted-mail", "wanted-turn", "wanted-receipt", "stale_generation")
			}
			add(runner.EvResult, "seat", "wanted-mail", "wanted-turn", "wanted-receipt", "")
			text("seat", "wanted-turn", "wanted-receipt", "correct answer")

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			match, reply, err := awaitDelivery(ctx, source, delivery{seat: model.Agent{ID: "seat"}, mailID: "wanted-mail"})
			if err != nil || match.TurnID != "wanted-turn" || match.Sequence != uint64(len(source.recovery)) || reply != "correct answer" {
				t.Fatalf("matched %#v, %q, %v", match, reply, err)
			}
		})
	}
}

func TestTelemetryIncludesOnlyMatchedNativeTurns(t *testing.T) {
	m := newTelemetry()
	now := time.Now()
	for _, turn := range []string{"startup", "older", "wanted"} {
		tokens := 3
		m.model("seat", turn, local.ModelSample{Started: now, Wall: time.Second, CompletionTokens: &tokens, FinalReply: true})
		m.tool("seat", turn, time.Millisecond)
	}
	m.finish("seat", "wanted")
	m.finish("seat", "wanted")
	seat := m.seat("seat")
	if seat.Turns != 1 || seat.Calls != 1 || seat.tokens != 3 || m.peak() != 1 || *seat.lastReplyTokens != 3 {
		t.Fatalf("wrong turn telemetry: %+v", seat)
	}
}
