package localteam

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// fit submits all five mails before waiting for any reply. Each seat must prove
// its native read worked, and the two editing seats must leave distinct artifacts.
func (t *team) fit(ctx context.Context) error {
	t.result.FitSmoke = true
	const markerPath = "inputs/marker.txt"
	marker, err := t.root.ReadFile(markerPath)
	if err != nil {
		return err
	}
	expected := strings.TrimSpace(string(marker))
	if expected == "" {
		return errors.New("fit fixture marker is empty")
	}
	pending := make([]delivery, 0, len(roles))
	for _, role := range roles {
		prompt := "Fit smoke. Use read on " + markerPath + ". Reply with the exact marker on its own."
		if role == maker || role == integrator {
			prompt = "Fit smoke. Use read on " + markerPath + ", then write the exact marker to " + role + ".txt. Reply with the exact marker on its own."
		}
		d, err := t.send(ctx, "", role, prompt, "Fit "+role)
		if err != nil {
			return err
		}
		pending = append(pending, d)
	}
	var failures error
	for _, d := range pending {
		reply, err := t.await(ctx, d)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		t.telemetry.mu.Lock()
		tools := t.telemetry.seat(d.seat.ID).Calls
		t.telemetry.mu.Unlock()
		if reply != expected || tools == 0 {
			failures = errors.Join(failures, fmt.Errorf("%s failed the native marker read", d.seat.Name))
		}
	}
	for _, role := range []string{maker, integrator} {
		artifact, err := t.root.ReadFile(role + ".txt")
		if err != nil || strings.TrimSpace(string(artifact)) != expected {
			failures = errors.Join(failures, fmt.Errorf("%s did not write the expected artifact", role))
		}
	}
	t.telemetry.mu.Lock()
	peak := t.telemetry.peak()
	t.telemetry.mu.Unlock()
	if peak < len(roles) {
		failures = errors.Join(failures, fmt.Errorf("peak concurrent model requests %d, want %d", peak, len(roles)))
	}
	if failures != nil {
		return failures
	}
	t.result.Success, t.result.Stop = true, "fit_passed"
	return nil
}
