package fleet

import (
	"context"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"time"
)

// StartContext links daemon shutdown to startup recovery as well as normal service.
func (f *Fleet) StartContext(ctx context.Context) error {
	stop := context.AfterFunc(ctx, f.cancel)
	defer stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.Start()
}

// Start brings the fleet up after a (re)start of the daemon: nothing from the previous
// daemon is alive, so live-looking states are reset and open permission requests expire;
// the head is ensured; then every agent with desired=running is started on its session.
// Pending questions (ask_owner) stay pending: their answer is delivered as mail.
func (f *Fleet) Start() error {
	// Downtime is not idle time. Resume saved running intent before the live
	// shelving loop evaluates a newly observed idle boundary.
	// Working folders are admitted and created per agent in the spawn path.
	// An unsafe workspace or elevated daemon must not disable owner controls.
	pending, err := f.st.ListApprovals(model.ApprovalPending)
	if err != nil {
		return err
	}

	f.mu.Lock()
	prior := make(map[string]model.Agent, len(f.agents))
	for id, r := range f.agents {
		prior[id] = r.a
	}
	f.applyRuleDefaultsLocked() // move to the current rule defaults, logged once per version
	for i := range pending {
		if pending[i].Kind == model.ApprovalPermission || pending[i].Kind == model.ApprovalGuard {
			f.finishApprovalLocked(&pending[i], model.ApprovalExpired, "")
		}
	}
	for _, r := range f.agents {
		switch r.a.State {
		case model.StateStarting, model.StateWorking, model.StateIdle, model.StateWaiting, model.StatePaused:
			r.a.State = model.StateStopped
		}
		if r.a.PID != 0 || r.a.State == model.StateStopped {
			r.a.PID = 0
			f.saveAgentLocked(r)
		}
	}
	if _, _, err := f.ensureHeadLocked(); err != nil {
		f.mu.Unlock()
		return err
	}
	var toStart []string
	for _, a := range f.agentsLocked() { // creation order: head, then leads, then workers
		saved, ok := prior[a.ID]
		if !ok {
			saved = a
		}
		decision, reason := "skipped", "saved desired state is "+saved.Desired
		if a.Desired == "running" {
			decision, reason = "selected", "saved running intent"
		} else if saved.ShelvedAt != 0 {
			reason = "seat was shelved"
		}
		f.log.Info("boot seat selection", "agent", a.Name, "id", a.ID, "state", saved.State, "desired", saved.Desired, "pid", saved.PID, "session", saved.SessionID, "decision", decision, "reason", reason)
		if a.Desired == "running" {
			toStart = append(toStart, a.ID)
		}
	}
	toStart = f.bootOrderLocked(toStart)
	f.mu.Unlock()

	for i, id := range toStart {
		if i > 0 {
			select {
			case <-f.ctx.Done():
				return f.ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
		if err := f.ctx.Err(); err != nil {
			return err
		}
		err := f.startAgentOpts(id, "", startOpts{reattach: true})
		if err != nil {
			f.log.Warn("restart agent", "agent", id, "err", err)
			f.mu.Lock()
			if r := f.agents[id]; r != nil && r.proc == nil && !r.starting {
				r.a.State, r.a.Error = model.StateError, err.Error()
				if !r.hostUnknown && !r.hostRetrying {
					f.scheduleRecoveryLocked(r)
				}
				f.saveAgentLocked(r)
			}
			f.mu.Unlock()
		}
		f.mu.Lock()
		if r := f.agents[id]; r != nil {
			outcome, reason := "started", "launch admitted"
			switch {
			case err != nil:
				outcome, reason = "failed", err.Error()
			case r.a.State == model.StateQueued:
				outcome, reason = "queued", r.a.QueueReason
			case r.proc != nil && r.procStarted == 0:
				outcome, reason = "reattached", "existing session host"
			case r.proc == nil:
				outcome, reason = "skipped", "no process installed; desired="+r.a.Desired
			}
			f.log.Info("boot seat outcome", "agent", r.a.Name, "id", id, "desired", r.a.Desired, "state", r.a.State, "pid", r.a.PID, "session", r.a.SessionID, "outcome", outcome, "reason", reason)
		} else {
			f.log.Info("boot seat outcome", "id", id, "outcome", "skipped", "reason", "seat removed during startup")
		}
		f.mu.Unlock()
	}
	if err := f.ctx.Err(); err != nil {
		return err
	}
	f.adoptTools()
	f.startShelveLoop()
	f.startMailLoop()
	f.startReminderLoop() // fires what came due while the daemon was down, then keeps time
	f.startLivenessLoop()
	f.startWatchLoop() // watch_fleet.go: the head's digest of what tmx watches
	return nil
}

// adoptTools takes over the agents' tools an earlier daemon left running in their session
// hosts; a tool whose agent is gone is stopped.
func (f *Fleet) adoptTools() {
	for _, p := range f.processes.Adopt() {
		f.mu.Lock()
		_, ok := f.agents[p.OwnerID]
		f.mu.Unlock()
		if !ok {
			f.processes.Stop(p.ID)
			continue
		}
		f.log.Info("tool still running after the daemon restarted", "process", p.ID, "agent", p.OwnerID, "purpose", p.Purpose)
	}
}
