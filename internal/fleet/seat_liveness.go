package fleet

import (
	"context"
	"fmt"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
)

func (r *agentRec) bindProcess(proc runner.Process) {
	r.a.PID = proc.PID()
	if _, virtual := proc.(interface{ VirtualPID() }); virtual {
		r.pidStart = -1
	} else {
		r.pidStart = 0
		if born, ok := proc.(interface{ PIDStart() int64 }); ok {
			r.pidStart = born.PIDStart()
		}
		if r.pidStart == 0 {
			if tracked, ok := sysinfo.RegisteredRoot(r.a.PID); ok {
				r.pidStart = tracked.Start
			} else {
				r.pidStart = sysinfo.ProcessStart(r.a.PID)
			}
		}
	}
	r.lastProgress = time.Now()
	r.lastUsage = nil
	r.reapAttempts = 0
	r.stallHandled = false
}

func (r *agentRec) deadPID() bool {
	if r.proc == nil || r.pidStart < 0 || r.a.PID <= 0 {
		return false
	}
	return sysinfo.ProcessGone(r.a.PID, r.pidStart)
}

func (r *agentRec) liveView() model.Agent {
	a := r.a
	switch a.State {
	case model.StateWorking, model.StateIdle, model.StateWaiting, model.StatePaused, model.StateStarting:
		if (r.proc == nil && a.State == model.StateWorking) || r.deadPID() {
			a.State, a.PID = model.StateExited, 0
			if a.Desired == "stopped" {
				a.State = model.StateStopped
			}
		}
	}
	return a
}

func (f *Fleet) startLivenessLoop() {
	f.goTracked(func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-f.ctx.Done():
				return
			case now := <-tick.C:
				f.checkSeatLiveness(now)
			}
		}
	})
}

func (f *Fleet) checkSeatLiveness(now time.Time) {
	// Process enumeration can be slow on a busy node. Sample outside Fleet.mu,
	// then apply only to the runner generation we actually measured.
	f.mu.Lock()
	samples := make(map[runner.Process]int)
	for _, r := range f.agents {
		if r.proc != nil && r.pidStart > 0 && r.a.State == model.StateWorking && r.a.Desired == "running" {
			samples[r.proc] = r.a.PID
		}
	}
	f.mu.Unlock()
	usage := make(map[runner.Process]map[sysinfo.Proc]sysinfo.Usage, len(samples))
	if len(samples) > 0 {
		rows, _ := sysinfo.Procs()
		for proc, pid := range samples {
			usage[proc] = seatUsage(rows, pid)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	for _, r := range f.agents {
		if r.detaching || r.starting || r.hostStopping || r.hostUnknown || r.hostRetrying {
			continue
		}
		if r.proc == nil {
			if r.a.Desired == "running" && !r.stopping && !r.switching && !r.goHome && !r.recovery.pending && r.a.State != model.StateQueued && r.a.ShelvedAt == 0 {
				r.a.State, r.a.PID, r.a.Error = model.StateExited, 0, "no live harness"
				f.scheduleRecoveryLocked(r)
				f.saveAgentLocked(r)
			}
			continue
		}
		proc := r.proc
		if r.deadPID() {
			f.retireDeadLocked(r)
			continue
		}
		if r.a.Desired != "running" || r.stopping || r.stallHandled || r.a.State != model.StateWorking {
			continue
		}
		if r.recordUsage(usage[proc]) {
			r.lastProgress = now
		}
		limit := 10 * time.Minute
		if cfg := f.opts.Watch; cfg != nil && cfg.StallSeconds[string(r.a.Harness)] > 0 {
			limit = time.Duration(cfg.StallSeconds[string(r.a.Harness)]) * time.Second
		}
		if now.Sub(r.lastProgress) < limit {
			continue
		}
		action := "restarting on its conversation"
		if r.stallRestarted {
			action = "restart budget exhausted, stopping"
			r.a.Desired = "stopped"
		}
		r.pinRecoverySession()
		r.stallHandled, r.stallRestarted = true, true
		evidence := fmt.Sprintf("%s stalled: harness %s PID %d (start %d), last progress %s; %s", r.a.Name, r.a.Harness, r.a.PID, r.pidStart, r.lastProgress.Format(time.RFC3339), action)
		r.recoveryEvidence = evidence
		r.a.State, r.a.Error = model.StateError, evidence
		f.livenessAlertLocked(evidence)
		f.appendLocked(r, model.TimelineEntry{Kind: model.EntryError, Text: evidence, IsError: true})
		f.saveAgentLocked(r)
		done, pid, start := r.done, r.a.PID, r.pidStart
		f.goTracked(func() { f.stopAndObserve(f.ctx, r, proc, done, pid, start) })
	}
}

type seatRetirement struct {
	failed bool // guarded by Fleet.mu
	done   chan struct{}
}

func (r *seatRetirement) wait(ctx context.Context) {
	select {
	case <-r.done:
	case <-ctx.Done():
	case <-time.After(reapDeadline + retireTransportGrace + time.Second):
	}
}

const (
	reapDeadline         = 5 * time.Second
	retireTransportGrace = time.Second
)

// Keep the old runner installed until its OS ownership is resolved. A runner's
// pipe cleanup may never return, so it cannot own Fleet.mu or the respawn decision.
func (f *Fleet) retireDeadLocked(r *agentRec) *seatRetirement {
	if r.retiring != nil && (!r.retiring.failed || r.reapAttempts >= 3) {
		return r.retiring
	}
	retire := &seatRetirement{done: make(chan struct{})}
	r.retiring = retire
	r.reapAttempts++
	if r.a.Desired == "running" {
		r.pinRecoverySession()
	}
	old := r.proc
	evidence := fmt.Errorf("%s harness PID %d (start %d) is gone", r.a.Name, r.a.PID, r.pidStart)
	if r.a.Desired == "running" && r.recoveryEvidence == "" {
		r.recoveryEvidence = evidence.Error()
	}
	if r.stopping && r.a.Desired == "running" {
		f.livenessAlertLocked(evidence.Error() + " during restart; releasing blocked stop")
	}
	f.saveAgentLocked(r)
	f.goTracked(func() {
		defer close(retire.done)
		transportTimeout, err := retireGeneration(old)
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.retiring != retire || r.proc != old {
			return
		}
		if err != nil {
			// A replacement on the same conversation must never race a surviving wrapper.
			r.a.State, r.a.Error = model.StateError, fmt.Sprintf("%s; %v", evidence, err)
			retire.failed = true
			if r.a.Desired == "running" {
				r.stopping = false
			}
			f.livenessAlertLocked(r.a.Error)
			f.saveAgentLocked(r)
			return
		}
		if transportTimeout {
			f.livenessAlertLocked(evidence.Error() + "; OS ownership cleared, old transport retirement timed out")
		}
		r.retiring = nil
		f.handleExitLocked(r, old, 1, evidence)
		f.goTracked(func() { f.afterExit(r); f.afterSwitchExit(r) })
	})
	return retire
}

// ReapDead closes the generation's native job or host before Retire releases its
// pipes. An unresponsive transport is dispensable after the OS cleanup succeeded.
func retireGeneration(old runner.Process) (bool, error) {
	if owner, ok := old.(interface{ ReapDead() error }); ok {
		result := make(chan error, 1)
		go func() { result <- owner.ReapDead() }()
		select {
		case err := <-result:
			if err != nil {
				return false, fmt.Errorf("OS cleanup failed: %w", err)
			}
		case <-time.After(reapDeadline):
			return false, fmt.Errorf("OS ownership unresolved after %s", reapDeadline)
		}
	}
	if transport, ok := old.(interface{ Retire() }); ok {
		done := make(chan struct{})
		go func() { defer close(done); transport.Retire() }()
		select {
		case <-done:
		case <-time.After(retireTransportGrace):
			return true, nil
		}
	}
	return false, nil
}

// With digests disabled, a recovery still sends its evidence to the head.
func (f *Fleet) livenessAlertLocked(evidence string) {
	if f.watch.board.on() {
		f.watch.board.report(model.WatchItem{Note: true, Urgent: true, Text: evidence})
		return
	}
	f.goTracked(func() { f.deliverWatch(evidence, true) })
}

// A tool can make measurable progress for minutes without writing a timeline entry.
func seatUsage(rows []sysinfo.Proc, pid int) map[sysinfo.Proc]sysinfo.Usage {
	tree := sysinfo.Tree(rows, pid)
	result := make(map[sysinfo.Proc]sysinfo.Usage, len(tree))
	for _, p := range tree {
		if u, ok := sysinfo.ProcUsage(p.PID); ok {
			result[p] = u
		}
	}
	return result
}

func (r *agentRec) recordUsage(next map[sysinfo.Proc]sysinfo.Usage) bool {
	active := false
	for p, u := range next {
		if p.PID == r.a.PID && p.Start != r.pidStart {
			return false
		}
		if old, ok := r.lastUsage[p]; ok && (u.CPU-old.CPU >= time.Second || u.Written > old.Written+65536 || u.Read > old.Read+65536) {
			active = true
		}
	}
	r.lastUsage = next
	return active
}
