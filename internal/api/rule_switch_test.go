package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/api/apitest"
	tc "github.com/blackcode-ch/tmx-go/internal/client"
	"github.com/blackcode-ch/tmx-go/internal/guard"
)

func TestToolboxLimitationsOwnerProofBindsDuration(t *testing.T) {
	s := newPeerSetup(t)
	owner := tc.New(s.url, s.d.OwnerToken)
	agent := tc.New(s.url, s.d.AgentToken(t, "head"))
	const inventory = "/api/toolbox/limitations/inventory"
	type row struct {
		ID        string `json:"id"`
		State     string `json:"state"`
		Scope     string `json:"scope"`
		OwnerOnly bool   `json:"owner_only"`
		Switch    *struct {
			ID        string `json:"id"`
			ExpiresAt int64  `json:"expires_at"`
		} `json:"switch"`
	}
	var list struct {
		OwnerCanChange bool  `json:"owner_can_change"`
		Limitations    []row `json:"limitations"`
	}
	if st, _ := call(t, agent, "GET", inventory, nil, &list); st != 0 || list.OwnerCanChange {
		t.Fatalf("agent read: %d, owner capability %t", st, list.OwnerCanChange)
	}
	rows := map[string]row{}
	for _, r := range list.Limitations {
		rows[r.ID] = r
	}
	for _, id := range []string{"arc-desktop-profile", "arc-browser-profile", "whatsapp-agent-access", "owner-mail-attribution", "p2p-attachment-access", "codex-managed-policy", "agent-keys"} {
		if r := rows[id]; r.Scope == "" || r.State != "enforced" || r.Switch != nil {
			t.Fatalf("unwired limitation %s: %+v", id, r)
		}
	}
	const rule = guard.RuleP2PJoin
	path := "/api/safety/guard/rules/" + rule
	body := map[string]any{"state": guard.Block, "duration_seconds": 900}
	if st, _ := call(t, agent, "PUT", path, body, nil); st != http.StatusForbidden {
		t.Fatalf("agent timed switch: %d", st)
	}
	if st := peerDo(t, s.url, "PUT", path, "hosta", s.pair, nil, body, nil); st != http.StatusForbidden {
		t.Fatalf("peer timed switch: %d", st)
	}
	if st, _ := call(t, owner, "PUT", "/api/safety/guard/rules/"+guard.RuleElevation, body, nil); st != http.StatusBadRequest {
		t.Fatalf("unsupported timed switch: %d", st)
	}
	st, conf := call(t, owner, "PUT", path, body, nil)
	if st != http.StatusPreconditionRequired || !strings.Contains(conf.Reason, "15m") {
		t.Fatalf("consent does not name duration: %d %q", st, conf.Reason)
	}
	proven := confirmed(t, owner, conf)
	if st, _ := call(t, proven, "PUT", path, map[string]any{"state": guard.Block, "duration_seconds": 3600}, nil); st != http.StatusPreconditionRequired {
		t.Fatalf("proof passed for a different duration: %d", st)
	}
	if st, _ := call(t, proven, "PUT", path, body, nil); st != 0 {
		t.Fatalf("owner timed switch: %d", st)
	}
	if st, _ := call(t, owner, "GET", inventory, nil, &list); st != 0 || !list.OwnerCanChange {
		t.Fatalf("owner read: %d, owner capability %t", st, list.OwnerCanChange)
	}
	for _, r := range list.Limitations {
		if r.ID == rule && r.OwnerOnly && r.State == "block" && r.Switch != nil && r.Switch.ID == rule && r.Switch.ExpiresAt > 0 {
			return
		}
	}
	t.Fatal("owner inventory did not report the effective state and expiry")
}

type ruleRow struct {
	ID         string        `json:"id"`
	State      guard.Outcome `json:"state"`
	Switchable bool          `json:"switchable"`
	AlwaysOn   string        `json:"always_on"`
}

// A fresh install over the API (defaults version 2): four rules Blocked, every other switchable
// rule Allowed, none Held; no master switch in the answer; the hook's policy says the same.
func TestSafetyDefaultsAPI(t *testing.T) {
	d := apitest.New(t, apitest.DefaultGuard)
	owner := tc.New(d.URL, d.OwnerToken)
	var info struct {
		Guard map[string]any `json:"guard"`
		Rules []ruleRow      `json:"rules"`
	}
	if st, _ := call(t, owner, "GET", "/api/safety", nil, &info); st != 0 {
		t.Fatalf("safety: %d", st)
	}
	if info.Guard["enabled"] != nil || info.Guard["off_for"] != nil || info.Guard["defaults_version"] != float64(guard.DefaultsVersion) {
		t.Fatalf("guard settings: %v", info.Guard)
	}
	blocked := map[string]bool{guard.RuleDisk: true, guard.RuleDeleteRoot: true, guard.RulePermsRoot: true, guard.RuleBoot: true}
	n := 0
	for _, r := range info.Rules {
		if !r.Switchable {
			continue
		}
		n++
		want := guard.Allow
		if blocked[r.ID] {
			want = guard.Block
		}
		if r.ID == guard.RuleElevation {
			want = guard.Hold // administrator rights: the one rule Held by default (17 Nov)
		}
		if r.State != want {
			t.Errorf("%s is %s by default, want %s", r.ID, r.State, want)
		}
	}
	if n != 22 {
		t.Errorf("%d switchable rules, want 22", n)
	}
	var policy struct {
		States map[string]guard.Outcome `json:"states"`
	}
	agent := tc.New(d.URL, d.AgentToken(t, "head"))
	if st, _ := call(t, agent, "GET", "/api/guard/policy", nil, &policy); st != 0 || len(policy.States) != n {
		t.Fatalf("policy: %d %v", st, policy.States)
	}
	for id, o := range policy.States {
		if (o == guard.Hold) != (id == guard.RuleElevation) || (o == guard.Block) != blocked[id] {
			t.Errorf("the hook would apply %s to %s", o, id)
		}
	}
	// Nothing to hold: the hook's hold for a rule that is Allowed is refused, no card appears.
	hold := map[string]any{"tool": "Bash", "command": "ufw disable", "rule": guard.RuleNetwork}
	if st, _ := call(t, agent, "POST", "/api/guard/holds", hold, nil); st != http.StatusBadRequest {
		t.Fatalf("hold for a rule that is Allowed by default: %d", st)
	}
}

// The owner's rule switches (3 Nov 22:14), acceptance 1, 2, 9 at the API: the defaults are listed;
// a flip needs the owner and a fresh proof, even with the gate off; agents and peers can't;
// fixed carve-outs have no switch; the hook sees the flip.
func TestRuleSwitchAPI(t *testing.T) {
	s := newPeerSetup(t)
	d := s.d
	owner := tc.New(d.URL, d.OwnerToken)
	agent := tc.New(d.URL, d.AgentToken(t, "head"))

	var info struct {
		Rules []ruleRow `json:"rules"`
	}
	if st, _ := call(t, owner, "GET", "/api/safety", nil, &info); st != 0 {
		t.Fatalf("safety: %d", st)
	}
	rows := map[string]ruleRow{}
	for _, r := range info.Rules {
		rows[r.ID] = r
	}
	if r := rows[guard.RuleElevation]; r.State != guard.Hold || !r.Switchable {
		t.Fatalf("elevation row: %+v", r)
	}
	if r := rows[guard.RuleKillByName]; r.State != guard.Block || r.Switchable {
		t.Fatalf("kill-by-name row (a fixed block): %+v", r)
	}
	for _, id := range []string{guard.RuleBrowserScript, guard.RuleP2PInvite, guard.RuleP2PJoin, guard.RuleP2PInviteWA} {
		if r := rows[id]; !r.Switchable {
			t.Fatalf("%s has no switch: %+v", id, r)
		}
	}
	for id, r := range rows {
		if !r.Switchable && r.State != guard.Block {
			t.Fatalf("the fixed rule %s is %s: only blocks are fixed", id, r.State)
		}
	}
	if r := rows[guard.RuleKillTmx]; r.State != guard.Block || r.Switchable {
		t.Fatalf("fixed carve-out row: %+v", r)
	}

	path := "/api/safety/guard/rules/" + guard.RuleElevation
	allow := map[string]string{"state": "allow"}
	if st, _ := call(t, agent, "PUT", path, allow, nil); st != http.StatusForbidden {
		t.Fatalf("an agent flipped a rule: %d", st)
	}
	if got := peerDo(t, s.url, "PUT", path, "hosta", s.pair, nil, allow, nil); got < 400 {
		t.Fatalf("a peer flipped a rule: %d", got)
	}
	if st, _ := call(t, owner, "PUT", "/api/safety/guard/rules/"+guard.RuleKillTmx, allow, nil); st != http.StatusBadRequest {
		t.Fatalf("a fixed rule took a state: %d", st)
	}
	if st, _ := call(t, owner, "PUT", path, map[string]string{"state": "maybe"}, nil); st != http.StatusBadRequest {
		t.Fatalf("an invalid state: %d", st)
	}

	// The gate is off in this fixture, yet a flip still asks for a proof.
	st, conf := call(t, owner, "PUT", path, allow, nil)
	if st != http.StatusPreconditionRequired {
		t.Fatalf("flip without proof: %d", st)
	}
	var out struct {
		Guard guard.Settings `json:"guard"`
		Rules []ruleRow      `json:"rules"`
	}
	if st, _ := call(t, confirmed(t, owner, conf), "PUT", path, allow, &out); st != 0 {
		t.Fatalf("flip with proof: %d", st)
	}
	last := out.Guard.RuleLog[len(out.Guard.RuleLog)-1]
	if last.Rule != guard.RuleElevation || last.Old != guard.Hold || last.New != guard.Allow || last.By != "owner" {
		t.Fatalf("log: %+v", last)
	}

	// The hook's policy carries the flip.
	var policy struct {
		States map[string]guard.Outcome `json:"states"`
	}
	if st, _ := call(t, agent, "GET", "/api/guard/policy", nil, &policy); st != 0 || policy.States[guard.RuleElevation] != guard.Allow {
		t.Fatalf("policy after the flip: %d %v", st, policy.States)
	}
	// A hold for the now-allowed rule is refused.
	hold := map[string]any{"tool": "Bash", "command": "sudo true", "rule": guard.RuleElevation}
	if st, _ := call(t, agent, "POST", "/api/guard/holds", hold, nil); st != http.StatusBadRequest {
		t.Fatalf("hold for an allowed rule: %d", st)
	}
}
