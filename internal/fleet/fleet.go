// Package fleet is the daemon's orchestrator: the in-memory registry of agents, projects
// and approvals (backed by the store), process lifecycle through injected runners,
// hierarchy and policy, mail, approvals, and the event bus. See DESIGN.md.
//
// Concurrency: one mutex (Fleet.mu) guards all in-memory state and is held while writing
// the store and publishing on the bus (both quick, neither blocks). It is never held while
// calling into a runner.Process or runner.Runner, which may block on a child process.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/claudeext"
	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/discover"
	"github.com/blackcode-ch/tmx-go/internal/guard"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/p2p"
	"github.com/blackcode-ch/tmx-go/internal/people"
	"github.com/blackcode-ch/tmx-go/internal/processes"
	"github.com/blackcode-ch/tmx-go/internal/rules"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/store"
	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

// Paths returns the state directory paths of this fleet.
func (f *Fleet) Paths() config.Paths { return f.opts.Paths }

// Options configures a Fleet. Store, Paths and Runners are required.
type Options struct {
	Tasks      *config.TaskConfig
	Supervisor *string // trusted config: nil = architect, empty = unique-head fallback
	AutoShelve *bool   // nil = enabled; trusted config, never agent input
	Store      *store.Store
	Paths      config.Paths
	Runners    map[model.Mode]runner.Runner

	FaeRuntimeContextCap int

	// Elevated is a trusted host capability, never a request/config field. Nil
	// uses the real process token; fake-runner tests supply their simulated host.
	Elevated func() bool

	Machine          string
	Version          string
	Workspace        string // project folders live here; also the head's cwd
	URL              string // daemon base URL given to agents as TMXG_URL
	ClaudeCommand    string // "" = claude on PATH
	HeadHarness      string // "" = claude; chat-capable harness for the head agent
	HeadClaudeEffort string // applied only to the head's Claude process
	Executable       string // tmx binary for agents' mcp.json; "" = os.Executable()
	// HostExecutable is the tmx that terminal agents' session hosts run (`tmx host`): they
	// outlive the daemon (hosting.go). "" = no hosts: agents end with the daemon.
	HostExecutable string
	// Policy seeds the built-in profiles when the store has none yet (config.json "policy";
	// zero = model.DefaultPolicy()). Afterwards the profiles in the store are authoritative.
	Policy    model.Policy
	Guard     *guard.Settings // nil = guard.DefaultSettings() (every rule at its default)
	SaveGuard func(guard.Settings) error
	P2P       p2p.Node // the peer-to-peer node (DESIGN.md "Peer-to-peer network"); nil = off
	Logger    *slog.Logger
	// Resources is resource control: the launch queue's limits and the brakes (nil = none).
	Resources Resources
	// Suspend pauses (stop) or continues an agent's process tree; nil = sysinfo.SuspendTree.
	Suspend func(pid int, stop bool) ([]sysinfo.Proc, error)
	// Discover finds agents started outside tmx (discover/adopt); nil = the real machine.
	Discover *discover.Scanner
	// ClaudeExt reads the owner's Claude Code MCP servers for profiles that add some
	// (Profile.MCPServers); nil = none are added (the agent's timeline says so).
	ClaudeExt *claudeext.Service
	// AgentBypass: Claude agents with the guard hook run in bypass mode (guard.go); nil = on.
	AgentBypass  *bool
	AgentMachine bool
	// FleetAuthorities are "name@host" senders whose peer mail counts as the owner's standing
	// order (authority.go); nil = DefaultFleetAuthorities.
	FleetAuthorities []string
	FleetLead        string // explicit attested remote agent@node
	// Teammates are the people the owner marked as teammates of a project (authority.go);
	// nil or empty = none.
	Teammates []model.Teammate
	// Accounts are the harnesses' named accounts (internal/accounts); nil = one account each.
	Accounts AccountHomes
	// ResetInFlight protects a quota reset until verification or its deadline.
	ResetInFlight func(time.Time) bool
	// UIProfile is config.json "ui.profile": "" or config.UIProfileClassic. Classic makes Claude
	// agents start in Claude Code's own screen when a launch names no mode (harness.go), and the
	// snapshot tells the dashboard to be the Python one. Trusted config, never agent input.
	UIProfile string
	// Watch is config.json "watch": what the head is told about the machine and the fleet
	// (watch.go); nil = the defaults (on).
	Watch *config.WatchConfig
	// Rules is the fleet's rules source (rules.go, internal/rules): its text opens every agent's
	// instructions. nil = none, the instructions are the profile's as before.
	Rules *rules.Service
}

// Fleet is the orchestrator. Create with New, then Start; Close on shutdown.
type Fleet struct {
	approvalNotify  approvalNotifications
	hostRetry       time.Duration                  // hosting.go
	stopHost        func(dir string) (bool, error) // hosting.go
	fleetLead       string                         // guarded by mu; requires per-message attestation
	authorities     map[string]bool                // authority.go
	teammates       []model.Teammate               // authority.go
	processes       *processes.Registry
	processRequests map[string]ownedProcessRequest
	opts            Options
	st              *store.Store
	log             *slog.Logger
	bus             *Bus

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	cardRouteWarnings map[string]bool // once per orphaned card per daemon run; guarded by mu

	mu                  sync.Mutex
	closed              bool
	reminders           *people.Scheduler // people.go: durable reminders
	reminderLoopStarted bool
	shelveLoopStarted   bool
	mailLoopOnce        sync.Once // mail_backstop.go
	// disk_floor.go: the last reading of the data volume.
	diskReadAt time.Time
	diskLow    bool
	diskFree   uint64
	profiles   map[string]*model.Profile // by slug
	agents     map[string]*agentRec      // by ID
	projects   map[string]*model.Project
	tokens     map[string]string      // agent token -> agent ID
	perms      map[string]permRequest // pending permission approval ID -> harness request
	res        resState               // launch queue and brakes (resources.go)
	safety     *safetyState           // guard settings and holds (guard.go)

	companion    CompanionDecider   // decides approvals of kind companion (companion.go); nil = none
	companionMsg CompanionMessenger // sends the head's messages to Companion (companion.go); nil = none
	whatsapp     CompanionDecider   // decides approvals of kind whatsapp (whatsapp.go); nil = none

	rateLimited          func(model.Harness, string, runner.RateLimit) // ratelimit.go; nil = none
	claudeAlternate      func(account, model string) string
	resourceDeclarations func() []toolbox.Resource // reads the catalog without calling back into Fleet

	peer peerState // mail to and from the fleet's other machines (peermail.go)

	watch   watchState    // the watch board and its sources (watch.go, watch_fleet.go)
	procreg *procRegistry // processes seen under the agents (registry.go)
}

// agentRec is the live state of one agent. Guarded by Fleet.mu.
type agentRec struct {
	mailHandoff        bool           // claim-to-runner handoff in progress; guarded by Fleet.mu
	ownerMailInterrupt runner.Process // head process awaiting idle after an owner message
	ownerMailTurn      runner.Process // head process running an owner message that must finish
	recovery           crashRecovery
	a                  model.Agent
	proc               runner.Process
	done               chan struct{}        // closed when the current process's event loop ends
	starting           bool                 // a runner.Start is in flight
	accountSwitch      bool                 // one account restart at a time
	accountOrigin      *claudeAccountOrigin // original resume path until the alternate is ready
	stopping           bool                 // a stop was requested; the exit becomes "stopped"
	// detaching: the daemon is stopping and left the process running in its session host
	// (runner.Detacher): its end is not an exit.
	detaching bool
	// hostUnknown: whether its session host still runs could not be told (hosting.go); it is
	// not started again (two copies on one conversation) until that is settled.
	hostUnknown      bool
	handoverState    model.AgentState // persisted state before this daemon touched the agent
	repaintAttention bool             // one visible warning per handover
	repaintRestarted bool             // one automatic legacy repaint recovery per daemon handover
	hostRetrying     bool             // a retryHost loop is waiting
	hostStopping     bool             // stopUnknownHost runs: no start until it is done
	token            string
	seq              int64
	// sessionConfirmed: the harness reported SessionID, so the conversation exists and is
	// resumed; otherwise a pre-assigned SessionID is passed as a new conversation's id.
	sessionConfirmed bool
	// freshFallback: this agent was already restarted once with a new conversation because
	// the harness did not have the old one (resume_fallback.go); not a second time.
	freshFallback bool
	// codexLost: the stored Codex conversation was found nowhere at the last start
	// (codex_carry.go): a new conversation's id is not stored over it.
	codexLost bool
	// procStarted: when this daemon started the process that runs now (ms; 0 = none, or one
	// that was reattached). Mail claimed since then was written to that process and no other.
	pidStart          int64
	lastProgress      time.Time
	lastUsage         map[sysinfo.Proc]sysinfo.Usage
	stallHandled      bool
	stallRestarted    bool
	recoveryEvidence  string
	recoverySession   string // native conversation pinned across recovery attempts
	recoveryConfirmed bool
	retiring          *seatRetirement
	reapAttempts      int
	procStarted       int64
	waiting           int // pending permission approvals
	terms             map[*TerminalSub]struct{}
	humanInputAt      time.Time // the owner last typed into its terminal
	retryMail         bool      // a delivery retry (after human typing) is scheduled
	// instructionsDue: after a start on an earlier conversation, a harness that takes its
	// instructions at launch (Claude, Codex) gets them again, with the project's CLAUDE.md
	// pointer, in front of its next prompt or mail (harness.go resumedNoteLocked). And:
	// a harness that takes no system prompt (opencode, pi) gets tmx's
	// instructions again with its next prompt or mail: after a resume (its conversation
	// carries them only from its first message), and every instructionsEvery of use (these
	// harnesses don't tell tmx when they compact). instructionsAt: when it last got them.
	instructionsDue bool
	instructionsAt  time.Time
	// The head's board (board.go): the thread of the current turn, the seq it started at,
	// and whether its thread was chosen (else an unfiled General turn may move when it ends).
	thread string
	// nextThread: the Board topic of an owner's message that reached the head in the middle
	// of a turn on another topic; it begins when the running turn ends (events.go).
	nextThread   string
	nextExplicit bool
	turnFrom     int64
	turnExplicit bool
	// Live mode switch (mode.go): when it last became idle, whether a switch is scheduled or
	// running, and whether its process ended by itself while switched (it then goes home).
	idleAt             time.Time
	updateIdleAt       time.Time        // positive runner idle evidence, even while a brake masks State
	updateActivity     time.Time        // turn activity, excluding terminal redraws and system notes
	updateTurnActivity time.Time        // state transitions or transcript/turn events, never screen progress
	updateState        model.AgentState // last fleet state observed by the hard update deadline
	switchScheduled    bool
	switching          bool
	goHome             bool
}

type permRequest struct {
	agentID   string
	requestID string
	proc      runner.Process
}

// New loads the fleet from the store. It starts nothing; call Start.
func New(opts Options) (*Fleet, error) {
	if opts.Elevated == nil {
		opts.Elevated = runner.Elevated
	}
	if opts.Store == nil || opts.Paths.Home == "" {
		return nil, errors.New("fleet: Store and Paths are required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Policy.Levels == nil {
		opts.Policy = model.DefaultPolicy()
	}
	if opts.Executable == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("fleet: locate tmx binary: %w", err)
		}
		opts.Executable = exe
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &Fleet{
		hostRetry: hostRetry, stopHost: stopHost, // hosting.go
		authorities: normalizeAuthorities(opts.FleetAuthorities), fleetLead: strings.ToLower(opts.FleetLead),
		teammates: normalizeTeammates(opts.Teammates),
		processes: processes.New(),
		opts:      opts, st: opts.Store, log: opts.Logger, bus: newBus(),
		ctx: ctx, cancel: cancel,
		profiles: map[string]*model.Profile{},
		agents:   map[string]*agentRec{},
		projects: map[string]*model.Project{},
		tokens:   map[string]string{},
		perms:    map[string]permRequest{},
	}
	if opts.HostExecutable != "" { // agents' tools outlive the daemon too (processes/hosted.go)
		f.processes.EnableHosts(opts.HostExecutable, filepath.Join(opts.Paths.Home, "processes"))
	}
	agents, err := f.st.ListAgents()
	if err != nil {
		return nil, err
	}
	if err := f.st.RecoverMailReceipts(); err != nil {
		return nil, err
	}
	if err := f.st.RecoverTasks(); err != nil {
		return nil, err
	}
	for _, a := range agents {
		seq, err := f.st.LastSeq(a.ID)
		if err != nil {
			return nil, err
		}
		n, err := f.st.CountQueued(a.ID)
		if err != nil {
			return nil, err
		}
		a.Queued = n
		talked, err := f.st.HasConversation(a.ID)
		if err != nil {
			return nil, err
		}
		// Fae workers only record a session after OpenCode creates it. Their TUI can
		// have a resumable session before tmx has recorded a turn in its timeline.
		confirmed := a.SessionID != "" && (talked || (a.Harness == model.HarnessOpenCode && a.Profile == model.FreeWorkerProfile))
		rec := &agentRec{a: a, seq: seq, handoverState: a.State, sessionConfirmed: confirmed}
		if a.Desired == "running" && a.State == model.StateWorking && a.SessionID != "" {
			rec.sessionConfirmed = true
			rec.pinRecoverySession()
		}
		f.agents[a.ID] = rec
	}
	projects, err := f.st.ListProjects()
	if err != nil {
		return nil, err
	}
	for i := range projects {
		f.projects[projects[i].ID] = &projects[i]
	}
	if h := f.headLocked(); h != nil {
		f.loadBoardLocked(h)
	}
	if err := f.loadProfiles(opts.Policy); err != nil {
		return nil, err
	}
	f.startApprovalNotifications()
	f.initWatch()
	f.initRegistry()
	return f, nil
}

// Machine, Version and Workspace describe this daemon.
func (f *Fleet) Machine() string   { return f.opts.Machine }
func (f *Fleet) Version() string   { return f.opts.Version }
func (f *Fleet) Workspace() string { return f.opts.Workspace }

// P2P is the peer-to-peer node, or nil when it is off.
func (f *Fleet) P2P() p2p.Node { return f.opts.P2P }

// Subscribe returns a bus subscription; pair with Unsubscribe.
func (f *Fleet) Subscribe() *Sub    { return f.bus.Subscribe() }
func (f *Fleet) Unsubscribe(s *Sub) { f.bus.Unsubscribe(s) }

// Close stops every process (keeping desired=running, so the next daemon resumes them) and
// waits for their event loops. A process in a session host (runner.Detacher) is left
// running instead: the next daemon reattaches to it (DESIGN.md "Restarts").
func (f *Fleet) Close(ctx context.Context) error {
	// A runner or hosted tool can be stuck waiting on inherited pipes.
	// The process stops waiting at the deadline even if that cleanup has
	// not returned.
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.closeRunners(ctx)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		f.cancel()
		return ctx.Err()
	}
}

func (f *Fleet) closeRunners(ctx context.Context) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	var ids []string
	var detach []runner.Detacher
	for id, r := range f.agents {
		if r.proc == nil {
			continue
		}
		if d, ok := r.proc.(runner.Detacher); ok && r.accountOrigin == nil && f.hostedLocked(r.a) {
			r.detaching = true
			detach = append(detach, d)
			continue
		}
		ids = append(ids, id)
	}
	f.mu.Unlock()
	for _, d := range detach {
		d.Detach()
	}
	var wg sync.WaitGroup
	f.processes.Detach() // agents' tools in session hosts run on (processes/hosted.go)
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.stopProcess(ctx, id, true)
		}()
	}
	wg.Wait()
	f.cancel()
	f.wg.Wait()
}

// Snapshot is the whole fleet as the UI and agents see it.
func (f *Fleet) Snapshot() (model.Snapshot, error) {
	pending, err := f.st.ListApprovals(model.ApprovalPending)
	if err != nil {
		return model.Snapshot{}, err
	}
	if pending == nil {
		pending = []model.Approval{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := model.Snapshot{
		RollbackWarning: f.st.RollbackWarning(),
		Machine:         f.opts.Machine, Version: f.opts.Version, Workspace: f.opts.Workspace, UIProfile: f.opts.UIProfile,
		Policy: f.policyLocked(), Profiles: f.profileListLocked(), Approvals: pending,
		Agents: f.agentsLocked(), Projects: f.projectsLocked(),
	}
	for i := range s.Agents {
		if s.Agents[i].Level == model.LevelHead {
			h := s.Agents[i]
			s.Head = &h
			break
		}
	}
	return s, nil
}

func (f *Fleet) agentsLocked() []model.Agent {
	out := make([]model.Agent, 0, len(f.agents))
	for _, r := range f.agents {
		out = append(out, r.liveView())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (f *Fleet) projectsLocked() []model.Project {
	out := make([]model.Project, 0, len(f.projects))
	for _, p := range f.projects {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Agent returns an agent by ID or name.
func (f *Fleet) Agent(idOrName string) (model.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.resolveLocked(idOrName)
	if err != nil {
		return model.Agent{}, err
	}
	return r.liveView(), nil
}

// Project returns a project by ID or slug.
func (f *Fleet) Project(idOrSlug string) (model.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.projectLocked(idOrSlug)
	if err != nil {
		return model.Project{}, err
	}
	return *p, nil
}

// Timeline returns an agent's entries (see store.Timeline for after/limit).
func (f *Fleet) Timeline(idOrName string, after int64, limit int) ([]model.TimelineEntry, error) {
	a, err := f.Agent(idOrName)
	if err != nil {
		return nil, err
	}
	if limit > 1000 {
		limit = 1000
	}
	return f.st.Timeline(a.ID, after, limit)
}

func (f *Fleet) resolveLocked(idOrName string) (*agentRec, error) {
	name, host, qualified, err := DecodeAgentAddress(idOrName)
	if err != nil {
		return nil, err
	}
	if qualified && host != f.selfLocked() {
		return nil, errf(KindNotFound, "agent %q belongs to another machine", idOrName)
	}
	idOrName = name
	if r, ok := f.agents[idOrName]; ok {
		return r, nil
	}
	for _, r := range f.agents {
		if r.a.Name == idOrName {
			return r, nil
		}
	}
	return nil, errf(KindNotFound, "no agent named %q", idOrName)
}

func (f *Fleet) projectLocked(idOrSlug string) (*model.Project, error) {
	if p, ok := f.projects[idOrSlug]; ok {
		return p, nil
	}
	for _, p := range f.projects {
		if p.Slug == idOrSlug || p.Name == idOrSlug {
			return p, nil
		}
	}
	return nil, errf(KindNotFound, "no project %q", idOrSlug)
}

func (f *Fleet) headLocked() *agentRec {
	for _, r := range f.agents {
		if r.a.Level == model.LevelHead {
			return r
		}
	}
	return nil
}

// saveAgentLocked persists an agent's current mode and publishes agent.updated.
func (f *Fleet) saveAgentLocked(r *agentRec) {
	if r.updateState != r.a.State {
		r.updateTurnActivity = time.Now()
		if r.a.State == model.StateWorking {
			r.lastProgress = time.Now()
		}
		r.updateState = r.a.State
	}
	r.a.UpdatedAt = model.Now()
	view := r.liveView()
	stored := view
	if origin := r.accountOrigin; origin != nil {
		stored.Account, stored.SessionID = origin.account, origin.session
	}
	if err := f.st.PutAgent(stored); err != nil {
		f.log.Error("store agent", "agent", r.a.Name, "err", err)
	}
	f.bus.Publish(model.BusEvent{Type: model.EvAgentUpdated, AgentID: r.a.ID, ProjectID: r.a.ProjectID, Data: view})
}

func (f *Fleet) saveProjectLocked(p *model.Project) error {
	p.UpdatedAt = model.Now()
	if err := f.st.PutProject(*p); err != nil {
		return err
	}
	f.bus.Publish(model.BusEvent{Type: model.EvProjectUpdated, ProjectID: p.ID, Data: *p})
	return nil
}

func (f *Fleet) nameOfLocked(id string) string {
	if id == model.Owner {
		return model.Owner
	}
	if IsExternal(id) {
		return "chat"
	}
	if id == model.CompanionParty {
		return "Companion"
	}
	if id == model.WhatsAppParty {
		return "WhatsApp"
	}
	if id == model.WatchParty {
		return "tmx watch"
	}
	if name, host, ok := SplitPeer(id); ok {
		return name + "@" + host
	}
	if r, ok := f.agents[id]; ok {
		return r.a.Name
	}
	return id
}

// go runs fn on a goroutine tracked by Close.
func (f *Fleet) goTracked(fn func()) {
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		fn()
	}()
}
