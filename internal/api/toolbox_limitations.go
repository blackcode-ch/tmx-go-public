package api

import (
	"net/http"
	"runtime"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/guard"
)

type toolboxLimitation struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	State     string             `json:"state"`
	Scope     string             `json:"scope"`
	OwnerOnly bool               `json:"owner_only"`
	Switch    *toolboxRuleSwitch `json:"switch,omitempty"`
}

type toolboxRuleSwitch struct {
	ID        string        `json:"id"`
	State     guard.Outcome `json:"state"`
	ExpiresAt int64         `json:"expires_at,omitempty"`
}

func (s *Server) listToolboxLimitations(w http.ResponseWriter, r *http.Request) {
	c, _ := caller(r)
	writeJSON(w, http.StatusOK, struct {
		OwnerCanChange bool                `json:"owner_can_change"`
		Limitations    []toolboxLimitation `json:"limitations"`
	}{c.Owner, toolboxLimitationViews(s.f.GuardSettings(), runtime.GOOS, time.Now())})
}

func toolboxLimitationViews(settings guard.Settings, platform string, now time.Time) []toolboxLimitation {
	states := settings.EffectiveAt(now)
	fixed := func(id, name, scope string, owner bool) toolboxLimitation {
		return toolboxLimitation{ID: id, Name: name, State: "enforced", Scope: scope, OwnerOnly: owner}
	}
	switched := func(id, name, scope string) toolboxLimitation {
		v := toolboxLimitation{ID: id, Name: name, State: string(states[id]), Scope: scope, OwnerOnly: true}
		if platform != "windows" && (id == guard.RuleBrowser || id == guard.RuleBrowserScript) {
			v.State = "not_applicable"
			return v
		}
		v.Switch = &toolboxRuleSwitch{ID: id, State: states[id]}
		if active, ok := settings.ActiveTimedRule(id, now); ok {
			v.Switch.ExpiresAt = active.ExpiresAt
		}
		if id == guard.RuleBrowserScript && states[guard.RuleBrowser] != guard.Allow {
			v.State = string(states[guard.RuleBrowser])
		}
		return v
	}
	rows := []toolboxLimitation{
		// ARC MCP admission comes from the seat profile (fleet/profile_mcp.go);
		// browser/open rules below enforce guarded commands, not ARC tools.
		fixed("arc-desktop-profile", "ARC Desktop tool access", "This seat's launch profile selects an installed ARC Desktop MCP server. Shell seats have no MCP client.", false),
		fixed("arc-browser-profile", "ARC Browser tool access", "This seat's launch profile selects an installed ARC MCP server with browser tools. The ARC server controls which browser session its tools can reach.", false),
		switched(guard.RuleDesktop, "Open a desktop window from a command", "This machine's guarded agent commands that open apps, folders or documents."),
		switched(guard.RuleBrowser, "Browser automation from guarded commands", "Windows guarded browser commands on this machine. Direct browser launches still have a separate launch check."),
		switched(guard.RuleBrowserScript, "Scripted browser automation", "Windows guarded browser scripts on this machine. Takes effect when the browser automation rule is Allowed."),
		fixed(guard.RuleBrowserUnsafe, "Unapproved direct browser launches", "Windows command guard on this machine. Applies to browser launches outside its supported browser and launch configuration.", false),
		// WhatsApp sends use AgentsSend and AllowedChats, not pairing guard switches.
		fixed("whatsapp-agent-access", "WhatsApp chat access and sending", "This machine's linked WhatsApp account. Agents see enabled chats and send text only; sending outside the owner's allowances requires approval.", true),
		fixed("owner-mail-attribution", "Send as the owner", "Fleet mail keeps the authenticated sender. Agent messages retain agent attribution.", true),
		switched(guard.RuleP2PInvite, "Create a P2P pairing invite", "Head and lead agent invite tools on this machine."),
		switched(guard.RuleP2PJoin, "Join another tmx over P2P", "Head and lead agent join tools on this machine."),
		switched(guard.RuleP2PInviteWA, "Send a P2P invite by WhatsApp", "Head and lead agent invite tools on this machine, using a verified WhatsApp contact."),
		fixed("p2p-attachment-access", "P2P attachment membership and limits", "Paired peers fetching attachments in an active chat. File type, size, bandwidth and receiver checksum checks apply.", false),
		fixed("codex-managed-policy", "Codex managed launch policy", "Codex seats on this machine. Mode, platform and seat profile determine the sandbox and approval policy at launch.", false),
		fixed("agent-keys", "Send keys to an agent terminal", "Local head and lead callers can interrupt with Esc or Ctrl+C away from menus. Only the owner can answer a waiting terminal prompt with keys.", true),
	}
	if platform != "windows" {
		for i := range rows {
			if rows[i].ID == guard.RuleBrowserUnsafe {
				rows[i].State = "not_applicable"
				break
			}
		}
	}
	return rows
}
