package local

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/harness"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
)

type Runner struct {
	JournalDir         string
	BaseURL            string
	Client             *http.Client
	Effect             Effect
	MaxSteps, MaxCalls int
	MaxTokens          int
	OllamaTimings      bool
	TerseOutput        bool
	ReceiptReply       bool
	OnModel            func(seat, turn string, sample ModelSample)
	OnTool             func(seat, turn string, wall time.Duration)
	WritablePath       func(string) bool
	WallTime           time.Duration
	mu                 sync.Mutex
	active             map[string]bool
}

type process struct {
	root          *os.Root
	journal       *journal
	model         adapter
	effect        Effect
	memory        MemoryProvider
	prompt        string
	steps, calls  int
	wall          time.Duration
	ctx           context.Context
	cancel        context.CancelFunc
	events        chan runner.Event
	done          chan struct{}
	wake          chan struct{}
	mu            sync.Mutex
	stopTurn      context.CancelFunc
	fatal         error
	observeTool   func(string, time.Duration)
	observeModel  func(string, ModelSample)
	contextWindow int
	writablePath  func(string) bool
	idle          bool // guarded by mu; admission invalidates buffered idle notifications
}

func (r *Runner) Start(_ context.Context, s runner.Spec) (runner.Process, error) {
	if s.AgentID == "" || s.Model == "" {
		return nil, fmt.Errorf("local harness requires agent ID and model")
	}
	endpoint := s.LocalBaseURL
	if endpoint == "" {
		endpoint = r.BaseURL
	}
	if endpoint == "" {
		return nil, fmt.Errorf("local harness requires model endpoint")
	}
	maxTokens := r.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	contextWindow := s.LocalContextWindow
	if endpoint == model.FaeBaseURL {
		capacity, err := harness.FaeContext(endpoint, s.Model, s.FaeRuntimeContextCap)
		if err != nil {
			return nil, err
		}
		maxTokens = min(maxTokens, max(1, capacity/4))
		contextWindow = capacity
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[s.AgentID] {
		return nil, fmt.Errorf("local seat is already running")
	}
	root, err := os.OpenRoot(s.Cwd)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(r.JournalDir, 0700); err != nil {
		root.Close()
		return nil, err
	}
	path := filepath.Join(r.JournalDir, fmt.Sprintf("%x.jsonl", sha256.Sum256([]byte(s.AgentID))))
	j, err := openJournal(path, s.AgentID)
	if err != nil {
		root.Close()
		return nil, err
	}
	client := r.Client
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	steps, calls, wall := r.MaxSteps, r.MaxCalls, r.WallTime
	if steps <= 0 {
		steps = 12
	}
	if calls <= 0 {
		calls = 24
	}
	if wall <= 0 {
		wall = 5 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &process{root: root, journal: j, model: adapter{url: endpoint, model: s.Model, client: client, maxTokens: maxTokens, ollamaTimings: r.OllamaTimings || s.LocalOllamaTimings}, effect: r.Effect, prompt: s.SystemPrompt, steps: steps, calls: calls, wall: wall, ctx: ctx, cancel: cancel, events: make(chan runner.Event, 64), done: make(chan struct{}), wake: make(chan struct{}, 1), contextWindow: contextWindow}
	if r.OnModel != nil {
		p.observeModel = func(turn string, sample ModelSample) { r.OnModel(s.AgentID, turn, sample) }
	}
	if r.OnTool != nil {
		p.observeTool = func(turn string, wall time.Duration) { r.OnTool(s.AgentID, turn, wall) }
	}
	p.writablePath = r.WritablePath
	if s.LocalEffect != nil {
		p.effect = s.LocalEffect
	}
	if s.LocalMemory != nil {
		p.memory = memoryFunc(s.LocalMemory)
	}
	p.model.tools = definitions(p.effect != nil, s.PermissionMode == "plan", p.memory != nil, r.ReceiptReply)
	if s.SystemPromptFile != "" {
		prompt, err := os.ReadFile(s.SystemPromptFile)
		if err != nil {
			cancel()
			root.Close()
			j.file.Close()
			return nil, err
		}
		p.prompt = string(prompt)
	}
	if r.TerseOutput {
		p.prompt += "\nUse only the required tool arguments. Keep messages concise while including every requested fact and artifact. After the tools finish, give one short final answer."
	}
	if r.active == nil {
		r.active = make(map[string]bool)
	}
	r.active[s.AgentID] = true
	go func() {
		defer close(p.done)
		defer close(p.events)
		defer func() {
			p.mu.Lock()
			root.Close()
			j.file.Close()
			p.mu.Unlock()
			r.mu.Lock()
			delete(r.active, s.AgentID)
			r.mu.Unlock()
		}()
		defer func() {
			if recover() != nil {
				p.events <- runner.Event{Kind: runner.EvExit, ExitCode: 1, Err: fmt.Errorf("local runner panic")}
			}
			p.cancel()
		}()
		err := p.loop()
		p.cancel()
		p.mu.Lock()
		if p.fatal != nil {
			err = p.fatal
		}
		p.mu.Unlock()
		if err != nil {
			p.events <- runner.Event{Kind: runner.EvExit, ExitCode: 1, Err: err}
		}
	}()
	return p, nil
}

func (p *process) Events() <-chan runner.Event { return p.events }
func (p *process) CanAcceptTurn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.idle && p.ctx.Err() == nil
}
func (p *process) Send(text string) error { return p.SendMail(text, nil) }
func (p *process) SendMail(text string, ids []string) error {
	if len(ids) > 1 {
		return fmt.Errorf("native admission requires one delivery per turn")
	}
	id := rand.Text()
	if len(ids) > 0 {
		ids = append([]string(nil), ids...)
		id = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", ids))))
		text = "Incoming tmx message IDs: " + strings.Join(ids, ", ") + "\n\n" + text
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if len(ids) > 0 {
		for _, row := range p.journal.rows {
			if row.Kind == "admit" && row.Turn == id {
				select {
				case p.wake <- struct{}{}:
				default:
				}
				return nil
			}
		}
	}
	if err := p.journal.append(record{Kind: "admit", ID: rand.Text(), Turn: id, Mail: ids, Item: &message{Role: "user", Content: text}}); err != nil {
		p.fatal = err
		p.cancel()
		return err
	}
	p.idle = false
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return nil
}

func (p *process) emit(e runner.Event) {
	select {
	case p.events <- e:
	case <-p.ctx.Done():
	}
}

func (p *process) Write([]byte, bool) error { return runner.ErrOwnerOnly }
func (p *process) Resize(int, int) error    { return nil }
func (p *process) Answer(string, runner.Decision) error {
	return fmt.Errorf("local harness has no pending approval")
}
func (p *process) Replay() []byte { return nil }
func (p *process) PID() int       { return 0 }
func (p *process) Interrupt() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopTurn != nil {
		p.stopTurn()
	}
	return nil
}
func (p *process) Stop(ctx context.Context) error {
	p.cancel()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *process) snapshot() []record {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]record(nil), p.journal.rows...)
}
func (p *process) persist(r record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.journal.append(r)
}

func (p *process) loop() error {
	p.recovery(runner.EvReady, nil, runner.RecoveryDetail{Evidence: "native"})
	acknowledged := make(map[string]bool)
	results := make(map[string]bool)
	for p.ctx.Err() == nil {
		rows := p.snapshot()
		complete := make(map[string]record)
		for _, row := range rows {
			if row.Kind == "complete" {
				complete[row.Turn] = row
			}
		}
		var next *record
		for i := range rows {
			row := &rows[i]
			if row.Kind != "admit" {
				continue
			}
			if row.ID == "" {
				row.ID = row.Turn // journal entries from before explicit receipt IDs
			}
			if !acknowledged[row.Turn] {
				p.recovery(runner.EvInputAccepted, row, runner.RecoveryDetail{Evidence: "native", ReceiptID: row.ID})
				acknowledged[row.Turn] = true
			}
			if terminal, done := complete[row.Turn]; done {
				if !results[row.Turn] {
					p.emitResult(*row, terminal)
					results[row.Turn] = true
				}
			} else if next == nil {
				next = row
			}
		}
		if next != nil {
			if err := p.run(*next, rows); err != nil {
				return err
			}
			results[next.Turn] = true
			continue
		}
		p.mu.Lock()
		if len(rows) != len(p.journal.rows) {
			p.mu.Unlock()
			continue
		}
		p.idle = true
		p.mu.Unlock()
		p.recovery(runner.EvWaiting, nil, runner.RecoveryDetail{Reason: runner.WaitRoutineInput, Evidence: "native"})
		p.emit(runner.Event{Kind: runner.EvState, State: model.StateIdle})
		select {
		case <-p.wake:
		case <-p.ctx.Done():
		}
	}
	return nil
}

func (p *process) run(admit record, rows []record) error {
	ctx, cancel := context.WithTimeout(p.ctx, p.wall)
	p.mu.Lock()
	p.stopTurn = cancel
	p.mu.Unlock()
	defer cancel()
	defer func() { p.mu.Lock(); p.stopTurn = nil; p.mu.Unlock() }()
	p.recovery(runner.EvWorking, &admit, runner.RecoveryDetail{Evidence: "native"})
	p.emit(runner.Event{Kind: runner.EvState, State: model.StateWorking})
	result, failure, err := p.turn(ctx, admit, rows)
	if err != nil {
		return err
	}
	if p.ctx.Err() != nil {
		return nil
	}
	if failure != "" && ctx.Err() != nil {
		failure = ctx.Err().Error()
	}
	outcome := runner.TurnCompleted
	if failure != "" {
		outcome = runner.TurnFailed
		if ctx.Err() == context.Canceled {
			outcome = runner.TurnCancelled
		}
	}
	terminal := record{Kind: "complete", Turn: admit.Turn, Result: result, Failure: failure, Outcome: outcome}
	if err := p.persist(terminal); err != nil {
		return err
	}
	if failure != "" {
		result = failure
	}
	p.emitResult(admit, terminal)
	p.emit(runner.Event{Kind: runner.EvTimeline, Entry: &model.TimelineEntry{
		Kind: model.EntryAssistant, Text: result, Meta: map[string]any{"turn_id": admit.Turn, "receipt_id": admit.ID},
	}})
	p.emit(runner.Event{Kind: runner.EvTimeline, Entry: &model.TimelineEntry{
		Kind: model.EntryResult, IsError: failure != "", Meta: map[string]any{"turn_id": admit.Turn},
	}})
	return nil
}

func (p *process) emitResult(admit, terminal record) {
	outcome := terminal.Outcome
	if outcome == "" {
		outcome = runner.TurnCompleted
		if terminal.Failure != "" {
			outcome = runner.TurnFailed
		}
	}
	p.recovery(runner.EvResult, &admit, runner.RecoveryDetail{Evidence: "native", ReceiptID: admit.ID, Status: outcome})
}

func (p *process) turn(ctx context.Context, admit record, rows []record) (string, string, error) {
	basePrompt := p.prompt + "\nUse native tool calls or emit {\"tool\":\"name\",\"arguments\":{}}. Use ctx_list to inspect prior context and ctx_work_order to rebuild it before continuing this turn."
	view := buildContextView(rows, admit.Turn)
	history := []message{{Role: "system", Content: basePrompt}, *admit.Item}
	adapter := p.model
	var sample ModelSample
	adapter.observe = func(observed ModelSample) {
		sample = observed
		if p.observeModel != nil {
			p.observeModel(admit.Turn, observed)
		}
	}
	var pending []call
	intents := make(map[string]*message)
	steps, calls := 0, 0
	corrected := false
	hasContextOrder := false
	for _, row := range rows {
		if row.Turn != admit.Turn {
			continue
		}
		switch row.Kind {
		case "assistant":
			steps++
			history = append(history, *row.Item)
			pending = row.Item.Calls
		case "tool_result":
			calls++
			history = append(history, *row.Item)
			pending = pending[1:]
		case "file_intent", "context_order":
			intents[row.Item.CallID] = row.Item
			hasContextOrder = hasContextOrder || row.Kind == "context_order"
		case "correction":
			steps++
			corrected = true
			history = append(history, *row.Item, message{Role: "user", Content: row.Failure})
		}
	}
	if hasContextOrder {
		discardContextPreviews(history)
	}
	for {
		last := history[len(history)-1]
		if len(pending) == 0 && last.Role == "assistant" {
			return last.Content, "", nil
		}
		if ctx.Err() != nil {
			break
		}
		if len(pending) > 0 {
			if calls >= p.calls {
				return "", "tool call budget exhausted", nil
			}
			c := pending[0]
			var persistErr error
			toolStart := time.Now()
			output, err := runTool(ctx, p, admit, c, &view, intents[c.ID], func(item message) error {
				kind := "file_intent"
				if c.Function.Name == contextOrderTool {
					kind = "context_order"
				}
				persistErr = p.persist(record{Kind: kind, Turn: admit.Turn, Item: &item})
				return persistErr
			})
			toolWall := time.Since(toolStart)
			if p.observeTool != nil {
				p.observeTool(admit.Turn, toolWall)
			}
			if persistErr != nil {
				return "", "", persistErr
			}
			if ctx.Err() != nil {
				break
			}
			if err != nil {
				output = "Tool error: " + err.Error()
			}
			item := message{Role: "tool", Content: output, CallID: c.ID}
			if err := p.persist(record{Kind: "tool_result", Turn: admit.Turn, Item: &item, ToolWall: toolWall}); err != nil {
				return "", "", err
			}
			history = append(history, item)
			if c.Function.Name == contextOrderTool && err == nil {
				discardContextPreviews(history)
			}
			pending = pending[1:]
			calls++
			continue
		}
		if steps >= p.steps {
			return "", "model step budget exhausted", nil
		}
		history[0].Content = basePrompt + view.prompt()
		item, err := adapter.complete(ctx, history)
		usage := contextUsage(admit.Turn, p.contextWindow, sample)
		attempt := sample
		if persistErr := p.persist(record{Kind: "model_call", Turn: admit.Turn, Sample: &attempt, Context: &usage}); persistErr != nil {
			return "", "", persistErr
		}
		p.emit(runner.Event{Kind: runner.EvContext, Context: &usage})
		if err != nil {
			var malformed malformedCall
			var incomplete incompleteReply
			if (errors.As(err, &malformed) || errors.As(err, &incomplete)) && !corrected && steps+1 < p.steps {
				prompt := err.Error() + "; resend only the JSON."
				if incomplete != "" {
					prompt = err.Error() + "; provide a complete answer or one tool call."
					if incomplete == "the answer was truncated" {
						prompt = "The previous response was cut off. Continue from the confirmed tool results above. Reply briefly or issue one complete tool call."
					}
				}
				if err := p.persist(record{Kind: "correction", Turn: admit.Turn, Item: &item, Failure: prompt}); err != nil {
					return "", "", err
				}
				steps++
				corrected = true
				history = append(history, item, message{Role: "user", Content: prompt})
				continue
			}
			return "", err.Error(), nil
		}
		if corrected && len(item.Calls) == 0 && strings.HasSuffix(history[len(history)-1].Content, "; resend only the JSON.") {
			return "", "corrected response contained no tool call", nil
		}
		steps++
		for i := range item.Calls {
			item.Calls[i].ID = fmt.Sprintf("%s-%d-%d", admit.Turn, steps, i)
		}
		if err := p.persist(record{Kind: "assistant", Turn: admit.Turn, Item: &item}); err != nil {
			return "", "", err
		}
		history = append(history, item)
		pending = item.Calls
	}
	return "", ctx.Err().Error(), nil
}
