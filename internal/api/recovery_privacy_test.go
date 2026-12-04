package api

import (
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/fleet"
	"github.com/blackcode-ch/tmx-go/internal/model"
)

func TestRecoveryEnvelopeStreamScope(t *testing.T) {
	ev := model.BusEvent{Type: model.EvRecoveryEvent, AgentID: "seat-a"}
	for _, test := range []struct {
		caller fleet.Caller
		want   bool
	}{
		{fleet.OwnerCaller, true},
		{fleet.AgentCaller("seat-a"), true},
		{fleet.AgentCaller("seat-b"), false},
		{fleet.Caller{}, false},
	} {
		if _, got := agentEvent(test.caller, ev); got != test.want {
			t.Errorf("%+v gets envelope: %v, want %v", test.caller, got, test.want)
		}
	}
}
