package localteam

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/fleet"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

const roundCap = 10

const (
	lead       = "team-lead"
	maker      = "team-maker"
	critic     = "team-critic"
	tester     = "team-tester"
	integrator = "team-integrator"
)

var roles = []string{lead, maker, critic, tester, integrator}

var instructions = map[string]string{
	lead:       "Plan one maker assignment per round. Decide when the solution is ready.",
	maker:      "Implement the assigned task in the shared folder and summarize the changes.",
	critic:     "Review the current draft against task.md and identify concrete problems.",
	tester:     "Check the draft against task.md and report the checks you performed and their outcomes.",
	integrator: "Integrate the reviewed work, make the deliverable usable, and return the final deliverable or its path with a concise summary.",
}

type Options struct {
	Workspace     string
	State         string
	Endpoint      string
	Model         string
	Budget        time.Duration
	MaxTokens     int
	OllamaTimings bool
	FitSmoke      bool
}

type team struct {
	options   Options
	fleet     *fleet.Fleet
	seats     map[string]model.Agent
	telemetry *telemetry
	result    *Result
	ledger    *os.File
	root      *os.Root
}

type nativeSeats struct{ local *local.Runner }

func (n nativeSeats) Start(ctx context.Context, spec runner.Spec) (runner.Process, error) {
	spec.SystemPromptFile = ""
	spec.SystemPrompt = fmt.Sprintf("You are %s. Team: %s. %s Shared files: task.md and LEDGER.md. Reply in your final text; tmx routes it.", spec.Name, strings.Join(roles, ", "), instructions[spec.Name])
	// The coordinator routes this reply once, using the seat's own tmx identity.
	spec.LocalEffect = nil
	if spec.Name != maker && spec.Name != integrator {
		spec.PermissionMode = "plan"
	}
	return n.local.Start(ctx, spec)
}

func writableArtifact(path string) bool {
	name, _, _ := strings.Cut(filepath.Clean(path), ":")
	switch strings.ToLower(strings.TrimRight(name, ". ")) {
	case "task.md", "ledger.md", "team-result.json", ".team-result.tmp", "team-final.md":
		return false
	}
	return true
}

func Run(ctx context.Context, opt Options) (result Result, err error) {
	if opt.Budget <= 0 || opt.MaxTokens <= 0 || opt.Model == "" {
		return result, errors.New("model, positive budget and positive max tokens are required")
	}
	endpoint := strings.TrimSpace(opt.Endpoint)
	if endpoint == "" {
		endpoint = (config.Config{}).EffectiveLocalBaseURL()
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return result, errors.New("local model endpoint must be an HTTP(S) base URL without user information")
	}
	root, err := os.OpenRoot(opt.Workspace)
	if err != nil {
		return result, err
	}
	defer root.Close()
	task, err := root.Open("task.md")
	if err != nil {
		return result, err
	}
	info, err := task.Stat()
	task.Close()
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 128<<10 {
		return result, errors.New("task.md must be a nonempty regular file of at most 128 KiB")
	}
	ledger, err := root.OpenFile("LEDGER.md", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, err
	}
	defer ledger.Close()

	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, opt.Budget)
	defer cancel()
	result = Result{Model: opt.Model, Stop: "error", Seats: make(map[string]SeatMetrics)}
	t := team{options: opt, seats: make(map[string]model.Agent), telemetry: newTelemetry(), result: &result, ledger: ledger, root: root}
	defer func() {
		if result.WallSeconds == 0 {
			result.WallSeconds = time.Since(start).Seconds()
		}
		if ctx.Err() != nil && !result.Success {
			result.Stop = "cancelled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				result.Stop = "wall_budget"
			}
		}
		if err != nil {
			result.Error = err.Error()
		}
		t.summarize()
		err = errors.Join(err, t.note("Stop", result.Stop), writeJSON(root, "team-result.json", result))
	}()
	if err := t.note("Task", "Read task.md in the shared folder."); err != nil {
		return result, err
	}

	paths := config.Paths{Home: opt.State}
	if err := paths.Ensure(); err != nil {
		return result, err
	}
	db, err := store.Open(paths.DB())
	if err != nil {
		return result, err
	}
	defer db.Close()
	n := &local.Runner{
		JournalDir: filepath.Join(opt.State, "local-harness"), BaseURL: endpoint,
		MaxTokens: opt.MaxTokens, WallTime: opt.Budget, OllamaTimings: opt.OllamaTimings,
		OnModel: t.telemetry.model, OnTool: t.telemetry.tool, WritablePath: writableArtifact,
	}
	t.fleet, err = fleet.New(fleet.Options{
		Store: db, Paths: paths, Workspace: opt.Workspace, Machine: "local-team",
		Runners: map[model.Mode]runner.Runner{model.ModeChat: runner.ByHarness{model.HarnessLocal: nativeSeats{n}}},
	})
	if err != nil {
		return result, err
	}
	defer func() {
		result.WallSeconds = time.Since(start).Seconds()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		err = errors.Join(err, t.fleet.Close(shutdown))
	}()
	if err := t.fleet.Start(); err != nil {
		return result, err
	}
	if err := t.launch(ctx); err != nil {
		return result, err
	}
	if opt.FitSmoke {
		err = t.fit(ctx)
	} else {
		err = t.work(ctx)
	}
	kind := "done"
	if !result.Success {
		kind = "result"
	}
	_, _, entryErr := t.fleet.AddEntry(fleet.OwnerCaller, fleet.AddEntryRequest{
		Thread: result.Thread, Kind: kind, Text: fmt.Sprintf("Team stopped after %d rounds and %d mails. Lead approved: %t.", result.Rounds, result.Mails, result.Success),
	})
	return result, errors.Join(err, entryErr)
}

func (t *team) launch(ctx context.Context) error {
	none := "none"
	p, err := t.fleet.CreateProject(fleet.OwnerCaller, fleet.ProjectRequest{Name: "Local team", Folder: t.options.Workspace, Lead: &none})
	if err != nil {
		return err
	}
	for _, role := range roles {
		if err := ctx.Err(); err != nil {
			return err
		}
		req := fleet.LaunchRequest{Name: role, Role: role, ProjectID: p.ID, Harness: model.HarnessLocal, Model: t.options.Model, Level: model.LevelWorker}
		if role == lead {
			req.Level = model.LevelLead
		}
		seat, err := t.fleet.LaunchAgent(fleet.OwnerCaller, req)
		if err != nil {
			return fmt.Errorf("launch %s: %w", role, err)
		}
		if seat.State == model.StateError {
			return fmt.Errorf("launch %s: %s", role, seat.Error)
		}
		t.seats[role] = seat
		if role == lead {
			if _, err := t.fleet.UpdateProject(fleet.OwnerCaller, p.ID, fleet.ProjectPatch{Lead: &seat.Name}); err != nil {
				return err
			}
		}
	}
	view, err := t.fleet.View(fleet.OwnerCaller, p.Slug, false, false)
	if err != nil {
		return err
	}
	t.result.Thread = view.Thread.ID
	_, _, err = t.fleet.AddEntry(fleet.OwnerCaller, fleet.AddEntryRequest{
		Thread: t.result.Thread, Kind: "start", Text: "Five native local seats launched for task.md.",
	})
	return err
}

func (t *team) note(section, body string) error {
	if _, err := fmt.Fprintf(t.ledger, "\n## %s\n\n%s\n", section, body); err != nil {
		return err
	}
	return t.ledger.Sync()
}

func (t *team) work(ctx context.Context) error {
	plan, err := t.handoff(ctx, "", lead, "Plan from task.md. Return one concrete maker assignment.", "Plan")
	if err != nil {
		return err
	}
	for round := 1; round <= roundCap; round++ {
		t.result.Rounds = round
		if err := t.note("Round", fmt.Sprint(round)); err != nil {
			return err
		}
		if _, err := t.handoff(ctx, lead, maker, "Read task.md and carry out this assignment:\n"+plan, "Draft"); err != nil {
			return err
		}
		if _, err := t.handoff(ctx, maker, critic, "Review the draft using task.md and the latest Draft in LEDGER.md.", "Review"); err != nil {
			return err
		}
		if _, err := t.handoff(ctx, critic, tester, "Check the draft using task.md and the latest Draft in LEDGER.md. State what you checked and whether it passed.", "Checks"); err != nil {
			return err
		}
		decision, err := t.handoff(ctx, tester, lead, "Read the latest Review and Checks in LEDGER.md. If ready to integrate, reply READY on its own. Otherwise reply TASK: followed by one concrete maker assignment.", "Decision")
		if err != nil {
			return err
		}
		if strings.EqualFold(decision, "READY") {
			final, err := t.handoff(ctx, lead, integrator, "Read task.md and the latest Draft, Review and Checks in LEDGER.md. Integrate the work and return the final deliverable, or its path with a summary.", "Solution")
			if err != nil {
				return err
			}
			if err := t.root.WriteFile("team-final.md", []byte(final+"\n"), 0600); err != nil {
				return err
			}
			verdict, err := t.handoff(ctx, integrator, lead, "Read task.md and team-final.md. Reply DONE on its own if complete. Otherwise reply TASK: followed by one concrete maker assignment.", "Final decision")
			if err != nil {
				return err
			}
			if strings.EqualFold(verdict, "DONE") {
				t.result.Success, t.result.Stop = true, "done"
				return nil
			}
			decision = verdict
		}
		command, assignment, ok := strings.Cut(decision, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(command), "TASK") || strings.TrimSpace(assignment) == "" {
			return fmt.Errorf("lead returned an invalid decision in round %d", round)
		}
		plan = strings.TrimSpace(assignment)
	}
	t.result.Stop = "round_cap"
	return nil
}

type delivery struct {
	seat          model.Agent
	section       string
	mailID        string
	timelineAfter int64
}

func (t *team) handoff(ctx context.Context, from, to, prompt, section string) (string, error) {
	d, err := t.send(ctx, from, to, prompt, section)
	if err != nil {
		return "", err
	}
	return t.await(ctx, d)
}

func (t *team) send(ctx context.Context, from, to, prompt, section string) (delivery, error) {
	if err := ctx.Err(); err != nil {
		return delivery{}, err
	}
	seat := t.seats[to]
	rows, err := t.fleet.Timeline(seat.ID, 0, 1)
	if err != nil {
		return delivery{}, err
	}
	var after int64
	if len(rows) > 0 {
		after = rows[0].Seq
	}
	caller := fleet.OwnerCaller
	if from != "" {
		caller = fleet.AgentCaller(t.seats[from].ID)
	}
	mail, err := t.fleet.SendMessage(caller, fleet.SendRequest{To: seat.ID, Body: prompt})
	if err != nil {
		return delivery{}, fmt.Errorf("mail to %s: %w", to, err)
	}
	t.result.Mails++
	if from != "" {
		t.telemetry.sent(t.seats[from].ID)
	}
	t.telemetry.received(seat.ID)
	if err := t.note("Handoff", fmt.Sprintf("%s → %s / %s / %s", caller.ID(), to, mail.ID, section)); err != nil {
		return delivery{}, err
	}

	return delivery{seat: seat, mailID: mail.ID, section: section, timelineAfter: after}, nil
}

type deliveryReader interface {
	RecoveryEvents(seat string, after uint64) ([]store.RecoveryRecord, error)
	Timeline(seat string, after int64, limit int) ([]model.TimelineEntry, error)
	Agent(idOrName string) (model.Agent, error)
}

func (t *team) await(ctx context.Context, d delivery) (string, error) {
	match, reply, err := awaitDelivery(ctx, t.fleet, d)
	if err != nil {
		return "", err
	}
	t.telemetry.finish(d.seat.ID, match.TurnID)
	proof := fmt.Sprintf("Mail %s / receipt %s / turn %s / %s", d.mailID, match.Detail.ReceiptID, match.TurnID, match.Detail.Status)
	if err := t.note("Receipt", proof); err != nil {
		return "", err
	}
	if match.Detail.Status != runner.TurnCompleted || reply == "" {
		return "", fmt.Errorf("%s failed %s: %s", d.seat.Name, d.section, reply)
	}
	return reply, t.note(d.section, reply)
}

func awaitDelivery(ctx context.Context, source deliveryReader, d delivery) (store.RecoveryEnvelope, string, error) {
	var admitted, result store.RecoveryEnvelope
	var recoveryCursor uint64
	textCursor := d.timelineAfter
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return result, "", err
		}
		if result.TurnID == "" {
			rows, err := source.RecoveryEvents(d.seat.ID, recoveryCursor)
			if err != nil {
				return result, "", err
			}
			for _, row := range rows {
				e := row.Envelope
				recoveryCursor = max(recoveryCursor, e.Sequence)
				if row.Rejection != "" || e.SeatID != d.seat.ID || e.DeliveryID != d.mailID || e.Detail.Evidence != "native" {
					continue
				}
				switch e.Kind {
				case runner.EvInputAccepted:
					if e.Detail.ReceiptID != "" && e.TurnID != "" {
						admitted = e
					}
				case runner.EvResult:
					if admitted.TurnID != "" && e.TurnID == admitted.TurnID && e.Detail.ReceiptID == admitted.Detail.ReceiptID {
						result = e
					}
				}
			}
			if result.TurnID == "" && len(rows) == 1000 {
				continue
			}
		}
		if result.TurnID != "" {
			rows, err := source.Timeline(d.seat.ID, textCursor, 200)
			if err != nil {
				return result, "", err
			}
			for _, row := range rows {
				textCursor = max(textCursor, row.Seq)
				if row.AgentID == d.seat.ID && row.Kind == model.EntryAssistant &&
					row.Meta["turn_id"] == result.TurnID && row.Meta["receipt_id"] == result.Detail.ReceiptID {
					return result, strings.TrimSpace(row.Text), nil
				}
			}
			if len(rows) == 200 {
				continue
			}
		}
		current, err := source.Agent(d.seat.ID)
		if err != nil {
			return result, "", err
		}
		if current.State == model.StateError || current.State == model.StateStopped {
			return result, "", fmt.Errorf("%s stopped: %s", d.seat.Name, current.Error)
		}
		select {
		case <-ctx.Done():
			return result, "", ctx.Err()
		case <-ticker.C:
		}
	}
}
