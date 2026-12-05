package contentpack

import (
	"fmt"
	"regexp"
	"strings"
)

type Driver struct {
	Harness string   `json:"harness"`
	Menus   []Menu   `json:"menus,omitempty"`
	TurnEnd []string `json:"turn_end,omitempty"`
}

// Menu describes recognition and the desired answer. The runner must apply the
// local action policy and require the exact choice on a complete live frame.
type Menu struct {
	Pattern string `json:"pattern"`
	Action  string `json:"action"`
	Choice  string `json:"choice"`
}

const (
	OpenRestricted         = "open_restricted"
	ApproveManagedTool     = "approve_managed_tool"
	AcceptManagedDirectory = "accept_managed_directory"
)

func ValidateDrivers(drivers []Driver) error {
	seen := map[string]bool{}
	for _, d := range drivers {
		switch d.Harness {
		case "codex", "claude", "agy", "opencode":
		default:
			return fmt.Errorf("unknown content pack harness %q", d.Harness)
		}
		if seen[d.Harness] || len(d.Menus) > 64 || len(d.TurnEnd) > 64 {
			return fmt.Errorf("duplicate or oversized content driver %q", d.Harness)
		}
		seen[d.Harness] = true
		for _, menu := range d.Menus {
			switch menu.Action {
			case OpenRestricted, ApproveManagedTool, AcceptManagedDirectory:
			default:
				return fmt.Errorf("unknown driver menu action %q", menu.Action)
			}
			if len(menu.Choice) > 120 || strings.TrimSpace(menu.Choice) != menu.Choice || menu.Choice == "" ||
				strings.ContainsAny(menu.Choice, "\r\n\t\x1b") {
				return fmt.Errorf("invalid driver menu choice for %q", d.Harness)
			}
			if err := checkPattern(menu.Pattern); err != nil {
				return err
			}
		}
		for _, pattern := range d.TurnEnd {
			if err := checkPattern(pattern); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkPattern(pattern string) error {
	if pattern == "" || len(pattern) > 512 {
		return fmt.Errorf("empty or oversized driver pattern")
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("invalid driver pattern: %w", err)
	}
	return nil
}
