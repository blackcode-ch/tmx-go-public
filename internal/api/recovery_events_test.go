package api_test

import (
	"encoding/json"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/api/apitest"
	"github.com/blackcode-ch/tmx-go/internal/fleet"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

func TestRecoveryEventsRoutesAndWebSocketScope(t *testing.T) {
	d := apitest.New(t)
	a, err := d.Fleet.LaunchAgent(fleet.OwnerCaller, fleet.LaunchRequest{
		ProjectID: workerProject(t, d), Name: "recovery-web", Harness: model.HarnessLocal, Model: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := dialEvents(t, d, d.OwnerToken)
	recipient := dialEvents(t, d, d.AgentToken(t, a.Name))
	unrelated := dialEvents(t, d, d.AgentToken(t, "head"))
	d.Proc(t, a.Name).Emit(runner.Event{Kind: runner.EvInputAccepted, Recovery: &runner.RecoverySignal{
		TurnID: "turn", DeliveryID: "delivery", Detail: runner.RecoveryDetail{Evidence: "native", ReceiptID: "receipt"},
	}})
	for _, stream := range []struct {
		role string
		conn *socket
	}{{"owner", owner}, {"recipient", recipient}} {
		event := stream.conn.until(model.EvRecoveryEvent)
		if event.AgentID != a.ID {
			t.Fatalf("wrong recipient: %+v", event)
		}
		raw, err := json.Marshal(event.Data)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s recovery event: %s", stream.role, raw)
	}
	d.Fleet.Publish(model.BusEvent{Type: "recovery-test-marker"})
	for {
		ev := unrelated.next()
		if ev.Type == model.EvRecoveryEvent {
			t.Fatal("unrelated seat received recovery event")
		}
		if ev.Type == "recovery-test-marker" {
			break
		}
	}
	t.Log("unrelated seat reached the stream marker without receiving the recovery event")
	path := "/api/agents/" + a.ID + "/recovery-events"
	var records []store.RecoveryRecord
	ownerClient := client{t: t, base: d.URL, token: d.OwnerToken}
	if s := ownerClient.do("GET", path, nil, &records); s != 200 || len(records) != 1 || records[0].Envelope.Detail.ReceiptID != "receipt" {
		t.Fatalf("owner receipt %d %+v", s, records)
	}
	for _, name := range []string{a.Name, "head"} {
		c := client{t: t, base: d.URL, token: d.AgentToken(t, name)}
		if s := c.do("GET", path, nil, nil); s != 403 {
			t.Errorf("%s receipt history: %d", name, s)
		}
	}
}
