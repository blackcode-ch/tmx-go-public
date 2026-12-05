package toolbox

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The declared list. It is set once at start (the private build: seed_private.go; tests:
// toolboxtest) and is the same on every node of a fleet. A build without one has an empty
// list. Lines written by agents (resource_set) will sit on top of it in the database.
var (
	seedMu sync.RWMutex
	seed   []Resource
)

// SetSeed replaces the declared list with the records in b (a JSON array), after checking
// every one.
func SetSeed(b []byte) error {
	var list []Resource
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("resources seed: %w", err)
	}
	if err := ValidateList(list); err != nil {
		return err
	}
	for i := range list {
		list[i].Source = SourceDeclared
		if list[i].Actions == nil {
			list[i].Actions = []Action{}
		}
	}
	seedMu.Lock()
	seed = list
	seedMu.Unlock()
	return nil
}

// Seed is a copy of the declared list (empty when the build has none).
func Seed() []Resource {
	seedMu.RLock()
	defer seedMu.RUnlock()
	out := make([]Resource, len(seed))
	for i, r := range seed {
		r.Actions = append([]Action{}, r.Actions...)
		r.Secrets = append([]Secret(nil), r.Secrets...)
		out[i] = r
	}
	return out
}

const MaxResourceIDLength = 40

var (
	idRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]+$`)
	wordSlugRe = regexp.MustCompile(`^[a-z]+(?:-[a-z]+)+$`)
)

// Shapes that must never be in a record (the spec: "Always a label, never the number or
// address", "No secrets shown"). Deliberately broad: a false alarm costs a rewording.
var (
	emailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+\.[A-Za-z]{2,}`)
	phoneRe = regexp.MustCompile(`\+?\d[\d \-/().]{6,}\d`)
	// Dates and times (2026-11-17, 2026-11-17T18:20:25Z) are not numbers to hide.
	dateRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}(T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})?)?`)
	// Long unbroken runs of key-like characters, and the usual key prefixes.
	longTokenRe  = regexp.MustCompile(`[A-Za-z0-9_\-]{28,}`)
	knownTokenRe = regexp.MustCompile(`\b(sk|pk|ghp|gho|ghs|xox[abp]|AKIA|AIza|ya29)[-_A-Za-z0-9]{6,}`)
	secretRe     = regexp.MustCompile(`(?i)\b(password|passwort|token|api[ _-]?key|secret|pin)\s*[:=]\s*\S+`)
)

// SecretShape names the first forbidden shape in s ("" = none): a full mail address, a phone
// number, a token or a "password: x" pair.
func SecretShape(s string) string {
	switch {
	case emailRe.MatchString(s):
		return "a mail address"
	case secretRe.MatchString(s):
		return "a password or key"
	case longTokenRe.MatchString(s) || knownTokenRe.MatchString(s):
		return "a token"
	}
	for _, m := range phoneRe.FindAllString(dateRe.ReplaceAllString(s, " "), -1) {
		if digits(m) >= 7 {
			return "a phone number"
		}
	}
	return ""
}

func catalogIDShape(id string) string {
	// Hyphenated word labels are legal in identifier fields, including
	// memories-self-managed-context. Keep the generic free-text check and
	// known credential prefixes as before.
	if wordSlugRe.MatchString(id) && !knownTokenRe.MatchString(id) {
		return ""
	}
	return SecretShape(id)
}

func digits(s string) int {
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}

func oneOf(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// texts is every human-written string of a record, for the secret check.
func (r Resource) texts() []string {
	out := []string{r.Name, r.Summary, r.Identity.Label, r.Identity.Person, r.Machine, r.Holder, r.HolderNote, r.Node,
		r.Maintainer, r.Group, r.How, r.Rule.Text, r.Rule.ID, r.StateNote, r.VerifiedAt, r.VerifiedBy, r.Page}
	for _, a := range r.Actions {
		out = append(out, a.Name, a.Note, a.Route.Tool, a.Route.To)
	}
	for _, s := range r.Secrets {
		out = append(out, s.Name)
	}
	if r.Meter != nil {
		out = append(out, r.Meter.Label, r.Meter.Text)
	}
	if r.Health != nil {
		out = append(out, r.Health.Reason)
	}
	return out
}

// Validate checks one record: required fields, known values, and no secret shape anywhere.
func Validate(r Resource) error {
	bad := func(f string, a ...any) error { return fmt.Errorf("resource %q: %s", r.ID, fmt.Sprintf(f, a...)) }
	switch {
	case len(r.ID) > MaxResourceIDLength || !idRe.MatchString(r.ID):
		return bad("the id must be 2-%d lowercase letters, digits and dashes", MaxResourceIDLength)
	case r.Number < 0 || r.SubNumber < 0:
		return bad("the catalog number must be positive when assigned")
	case r.SubNumber > 0 && (r.Number == 0 || r.Parent == ""):
		return bad("a catalog sub-number requires a numbered parent")
	case strings.TrimSpace(r.Name) == "":
		return bad("no name")
	case !oneOf(r.Kind, Kinds...):
		return bad("unknown kind %q", r.Kind)
	case strings.TrimSpace(r.Summary) == "":
		return bad("no summary")
	case !oneOf(r.Identity.Who, "owner", "fleet", "other", "none"):
		return bad("identity.who must be owner, fleet, other or none")
	case !oneOf(r.State, States...):
		return bad("unknown state %q", r.State)
	case strings.TrimSpace(r.Rule.Text) == "":
		return bad("no rule")
	case !oneOf(r.Live, "", "whatsapp", "accounts", "companion"):
		return bad("unknown live source %q", r.Live)
	case r.Page != "" && !strings.HasPrefix(r.Page, "/"):
		return bad("page must be a hash path such as /usage")
	}
	for _, id := range []string{r.ID, r.Parent} {
		if shape := catalogIDShape(id); shape != "" {
			return bad("an identifier holds %s; a record names things by label only", shape)
		}
	}
	for _, a := range r.Actions {
		switch {
		case strings.TrimSpace(a.Name) == "":
			return bad("an action has no name")
		case !oneOf(a.Type, ActionRead, ActionSendFleet, ActionSendOwner, ActionAct):
			return bad("action %q: unknown type %q", a.Name, a.Type)
		case !oneOf(a.Route.Kind, RouteTool, RouteMail, RouteNone):
			return bad("action %q: unknown route %q", a.Name, a.Route.Kind)
		case a.Route.Kind == RouteTool && a.Route.Tool == "":
			return bad("action %q: a tool route names its tool", a.Name)
		case a.Route.Kind == RouteMail && a.Route.To == "":
			return bad("action %q: a mail route names the holder", a.Name)
		}
	}
	for _, s := range r.texts() {
		if shape := SecretShape(s); shape != "" {
			return bad("holds %s; a record names things by label only", shape)
		}
	}
	return nil
}

// ValidateList checks every record, unique IDs and numbers, and that each parent exists.
func ValidateList(list []Resource) error {
	ids := map[string]Resource{}
	numbers := map[string]string{}
	for _, r := range list {
		if err := Validate(r); err != nil {
			return err
		}
		if _, ok := ids[r.ID]; ok {
			return fmt.Errorf("resource %q: listed twice", r.ID)
		}
		ids[r.ID] = r
		if alias := r.NumberAlias(); alias != "" {
			if other := numbers[alias]; other != "" {
				return fmt.Errorf("resources %q and %q share catalog number %s", other, r.ID, alias)
			}
			numbers[alias] = r.ID
		}
	}
	for alias, id := range numbers {
		if _, ok := ids[alias]; id != alias && ok {
			return fmt.Errorf("resource %q conflicts with the number of resource %q", alias, id)
		}
	}
	for _, r := range list {
		parent, ok := ids[r.Parent]
		if r.Parent != "" && !ok {
			return fmt.Errorf("resource %q: its parent %q is not in the list", r.ID, r.Parent)
		}
		if r.SubNumber > 0 && (parent.SubNumber != 0 || parent.Number != r.Number) {
			return fmt.Errorf("resource %q: catalog number %s requires a direct parent numbered %d", r.ID, r.NumberAlias(), r.Number)
		}
	}
	return nil
}

// NeedsAttention: the lines that float to the top of the page (down, or not verified).
func NeedsAttention(r Resource) bool {
	return r.State == StateNotVerified || (r.Health != nil && r.Health.Level == HealthDown)
}

func kindRank(k string) int {
	for i, x := range Kinds {
		if x == k {
			return i
		}
	}
	return len(Kinds)
}

// Sort orders a list for reading: by kind (page order), then the lines needing attention,
// then as declared.
func Sort(list []Resource) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if ka, kb := kindRank(a.Kind), kindRank(b.Kind); ka != kb {
			return ka < kb
		}
		return NeedsAttention(a) && !NeedsAttention(b)
	})
}

// Filter keeps the records of a kind and a state ("" = any). State also takes "down":
// the records whose health check fails.
func Filter(list []Resource, kind, state string) []Resource {
	out := []Resource{}
	for _, r := range list {
		if kind != "" && r.Kind != kind {
			continue
		}
		switch {
		case state == "":
		case state == HealthDown:
			if r.Health == nil || r.Health.Level != HealthDown {
				continue
			}
		case r.State != state:
			continue
		}
		out = append(out, r)
	}
	return out
}

// NumberAlias is the canonical display and lookup token for the catalog number.
// A child is a pair of integers: 31.1 and 31.10 are different aliases.
func (r Resource) NumberAlias() string {
	if r.Number <= 0 {
		return ""
	}
	alias := strconv.Itoa(r.Number)
	if r.SubNumber > 0 {
		alias += "." + strconv.Itoa(r.SubNumber)
	}
	return alias
}

// KeepsNumber reports whether a new declaration preserves the existing
// permanent number and its direct parent, if it is a numbered child.
func (r Resource) KeepsNumber(next Resource) bool {
	return r.Number == next.Number && r.SubNumber == next.SubNumber && (r.SubNumber == 0 || r.Parent == next.Parent)
}

// Find looks up a catalog ID or its canonical catalog number.
func Find(list []Resource, id string) (Resource, bool) {
	if id != "" {
		for _, r := range list {
			if r.NumberAlias() == id {
				return r, true
			}
		}
	}
	return findID(list, id)
}

func findID(list []Resource, id string) (Resource, bool) {
	for _, r := range list {
		if r.ID == id {
			return r, true
		}
	}
	return Resource{}, false
}

// CheckFilter refuses an unknown kind or state, so a typo is not answered with an empty list.
func CheckFilter(kind, state string) error {
	if kind != "" && !oneOf(kind, Kinds...) {
		return fmt.Errorf("unknown kind %q: use %s", kind, strings.Join(Kinds, ", "))
	}
	if state != "" && state != HealthDown && !oneOf(state, States...) {
		return fmt.Errorf("unknown state %q: use %s or down", state, strings.Join(States, ", "))
	}
	return nil
}
