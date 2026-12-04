package model

// Memory (DESIGN.md "Memory"): durable facts, decisions, preferences, gotchas and how-tos
// the fleet saves across restarts and projects, with role-based read/write, an owner's
// approval queue, a markdown mirror into project folders, and a read-only search of an
// external long-term memory graph. See the frozen contract in the Memory task description.

type MemoryScope string

const (
	MemoryGlobal    MemoryScope = "global"
	MemoryLocalSeat MemoryScope = "local-seat"
	MemoryProject   MemoryScope = "project"
)

type MemoryKind string

const (
	MemoryFact       MemoryKind = "fact"
	MemoryDecision   MemoryKind = "decision"
	MemoryPreference MemoryKind = "preference"
	MemoryGotcha     MemoryKind = "gotcha"
	MemoryHowto      MemoryKind = "howto"
)

// MemoryKinds are the valid Memory.Kind values, in the order the mirror groups them.
var MemoryKinds = []string{"fact", "decision", "preference", "gotcha", "howto"}

type MemoryStatus string

const (
	MemoryActive   MemoryStatus = "active"
	MemoryProposed MemoryStatus = "proposed"
	MemoryRejected MemoryStatus = "rejected"
	MemoryDeleted  MemoryStatus = "deleted"
)

// Memory is one durable fact, decision, preference, gotcha or how-to.
type Memory struct {
	ID            string       `json:"id"`
	Scope         MemoryScope  `json:"scope"`
	ProjectID     string       `json:"project_id"`
	ProjectName   string       `json:"project_name,omitempty"`
	Kind          MemoryKind   `json:"kind"`
	Text          string       `json:"text"`
	Tags          []string     `json:"tags"`
	Status        MemoryStatus `json:"status"`
	Pinned        bool         `json:"pinned"`
	By            string       `json:"by"`
	ByID          string       `json:"by_id"`
	ByLevel       string       `json:"by_level"`
	Source        string       `json:"source,omitempty"`
	SourceEventID string       `json:"source_event_id,omitempty"`
	SourceAt      int64        `json:"source_at,omitempty"`
	ExpiresAt     int64        `json:"expires_at,omitempty"`
	Supersedes    string       `json:"supersedes,omitempty"`
	CreatedAt     int64        `json:"created_at"`
	UpdatedAt     int64        `json:"updated_at"`

	// Librarian (DESIGN.md "Memory", Librarian): LinkState is "pending" | "linked" | "failed" |
	// "skipped". Links is how many memory_links rows touch this memory (either end), filled in
	// by the fleet layer, not a stored column. LinkAttempts, LinkError and LinkedAt are the
	// librarian's bookkeeping; never shown in the API.
	LinkState    string `json:"link_state"`
	Links        int    `json:"links"`
	LinkAttempts int    `json:"-"`
	LinkError    string `json:"-"`
	LinkedAt     int64  `json:"-"`
}

// Memory link states (the librarian's LinkState).
const (
	LinkPending = "pending"
	LinkLinked  = "linked"
	LinkFailed  = "failed"
	LinkSkipped = "skipped"
)

// MemoryEntity is a thing (person, project, tool, place, org or concept) the librarian found
// mentioned in a memory. ID is "e_" + the first 16 hex characters of sha256(lowercase name).
type MemoryEntity struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	CreatedAt int64  `json:"created_at"`
}

// MemoryEntityKinds are the valid MemoryEntity.Kind values.
var MemoryEntityKinds = []string{"person", "project", "tool", "place", "org", "concept", "other"}

// MemoryLink connects a memory to another memory or to an entity (ToID "e_..."), made by the
// librarian (By "librarian").
type MemoryLink struct {
	ID        int64  `json:"id"`
	FromID    string `json:"from_id"`
	ToID      string `json:"to_id"`
	Relation  string `json:"relation"`
	By        string `json:"by_name"`
	CreatedAt int64  `json:"created_at"`
}

// MemoryEvent is one change in a memory's history (GET /api/memory/events).
type MemoryEvent struct {
	ID        int64  `json:"id"`
	MemoryID  string `json:"memory_id"`
	Action    string `json:"action"`
	By        string `json:"by"`
	ByID      string `json:"by_id"`
	Scope     string `json:"scope"`
	ProjectID string `json:"project_id"`
	Text      string `json:"text"`
	At        int64  `json:"at"`
}

// MemoryRoleSettings is which roles ("head", "lead", "worker") may read or write a scope.
type MemoryRoleSettings struct {
	Read  []string `json:"read"`
	Write []string `json:"write"`
}

// MemoryGraphSettings is the read-only external long-term memory graph (DESIGN.md "Memory").
type MemoryGraphSettings struct {
	Enabled   bool   `json:"enabled"`
	URL       string `json:"url"`
	TokenFile string `json:"token_file"`
}

// LibrarianSettings is the owner's background librarian configuration (DESIGN.md "Memory",
// Librarian): off by default, since it spends model calls.
type LibrarianSettings struct {
	Enabled bool `json:"enabled"`
	// Harness is "claude" | "codex" | "opencode"; Model "" = that harness's default.
	Harness string `json:"harness"`
	Model   string `json:"model"`
	// Batch: pending memories taken per pass (1..20). IntervalSeconds between passes (5..3600).
	// MaxAttempts before a memory gives up and becomes "failed" (1..10). Context: candidate
	// memories/entities shown to the model per memory (5..60).
	Batch           int `json:"batch"`
	IntervalSeconds int `json:"interval_seconds"`
	MaxAttempts     int `json:"max_attempts"`
	Context         int `json:"context"`
}

// DefaultLibrarianSettings is used when the owner never set librarian settings.
func DefaultLibrarianSettings() LibrarianSettings {
	return LibrarianSettings{Enabled: false, Harness: "claude", Model: "", Batch: 5, IntervalSeconds: 30, MaxAttempts: 3, Context: 20}
}

// MemorySettings is the owner's memory configuration (GET/PUT /api/memory/settings).
type MemorySettings struct {
	Approval  string              `json:"approval"` // "auto" | "review"
	Global    MemoryRoleSettings  `json:"global"`
	Project   MemoryRoleSettings  `json:"project"`
	Mirror    bool                `json:"mirror"`
	Inject    bool                `json:"inject"`
	Graph     MemoryGraphSettings `json:"graph"`
	Librarian LibrarianSettings   `json:"librarian"`
}

// DefaultMemorySettings is used when the owner never set memory settings.
func DefaultMemorySettings() MemorySettings {
	return MemorySettings{
		Approval:  "auto",
		Global:    MemoryRoleSettings{Read: []string{"head"}, Write: []string{"head"}},
		Project:   MemoryRoleSettings{Read: []string{"head", "lead"}, Write: []string{"head", "lead"}},
		Mirror:    true,
		Inject:    true,
		Graph:     MemoryGraphSettings{Enabled: false, URL: "", TokenFile: ""},
		Librarian: DefaultLibrarianSettings(),
	}
}

// MemoryCounts summarises what a caller may read (GET /api/memory "counts").
type MemoryCounts struct {
	Active   int            `json:"active"`
	Proposed int            `json:"proposed"`
	Rejected int            `json:"rejected"`
	Deleted  int            `json:"deleted"`
	Global   int            `json:"global"`
	Projects map[string]int `json:"projects"`
}

// EvMemoryChanged is published on every memory, memory event or memory settings change
// (bus event; Data: {"id": "<memory id or \"settings\">", "action": "<...>"}).
const EvMemoryChanged = "memory_changed"
