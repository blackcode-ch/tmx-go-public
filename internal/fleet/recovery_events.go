package fleet

import (
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

// The consumer captures these when Fleet installs the process. A delayed
// event retains its original generation even if the same agentRec was reused.
type processRecoveryIdentity struct {
	generation string
	session    string
}

func (f *Fleet) RecoveryEvents(seat string, after uint64) ([]store.RecoveryRecord, error) {
	a, err := f.Agent(seat)
	if err != nil {
		return nil, err
	}
	return f.st.RecoveryRecords(a.ID, after, 1000)
}

func (f *Fleet) recordRecoveryLocked(r *agentRec, ev runner.Event, origin processRecoveryIdentity, stale bool) {
	if origin.generation == "" {
		return
	}
	signal := ev.Recovery
	if ev.Kind == runner.EvWaiting && !stale {
		switch signal.Detail.Reason {
		case runner.WaitRoutineInput, runner.WaitOwnerOrReservedAction, runner.WaitPermission, runner.WaitAmbiguous, runner.WaitUnavailable:
			if signal.Detail.Evidence == "native" || signal.Detail.Evidence == "observation" {
				break
			}
			return
		default:
			return
		}
	}
	if ev.Kind == runner.EvInputAccepted && !stale &&
		(signal.Detail.Evidence != "native" || signal.Detail.ReceiptID == "" || signal.TurnID == "") {
		f.log.Warn("invalid native recovery admission", "seat", r.a.ID)
		return
	}
	record := store.RecoveryRecord{Envelope: store.RecoveryEnvelope{
		SchemaVersion: 1, Kind: ev.Kind, NodeID: f.opts.Machine, SeatID: r.a.ID,
		ProcessGeneration: origin.generation, SessionID: origin.session,
		TurnID: signal.TurnID, DeliveryID: signal.DeliveryID, AtUTC: time.Now().UTC(), Detail: signal.Detail,
	}}
	if stale {
		record.Rejection = "stale_generation"
	}
	added, err := f.st.AppendRecoveryRecord(&record)
	if err != nil {
		f.log.Error("persist recovery event", "seat", r.a.ID, "kind", ev.Kind, "err", err)
		return
	}
	if stale {
		return
	}
	if added {
		f.bus.Publish(model.BusEvent{Type: model.EvRecoveryEvent, AgentID: r.a.ID, ProjectID: r.a.ProjectID, Data: record.Envelope})
	}
	if ev.Kind == runner.EvInputAccepted && signal.DeliveryID != "" {
		// The durable runner may replay its admission if the daemon died
		// after the envelope commit and before updating the mailbox receipt.
		m, err := f.st.GetMessage(signal.DeliveryID)
		if err == nil && m.To == r.a.ID && m.Receipt != "accepted" && m.State != model.MsgRead {
			f.mailReceiptLocked(r.a.ID, []string{signal.DeliveryID}, "accepted")
		}
	}
}
