package fleet

import (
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
		r.pidStart = sysinfo.ProcessStart(r.a.PID)
	}
	r.lastProgress = time.Now()
	r.lastUsage = nil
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
	if a.State == model.StateWorking && (r.proc == nil || r.deadPID()) {
		a.State, a.PID = model.StateExited, 0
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	var processes []sysinfo.Proc
	for _, r := range f.agents {
		if r.proc == nil || r.detaching || r.starting {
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
		if r.pidStart > 0 {
			if processes == nil {
				processes, _ = sysinfo.Procs()
			}
			if r.toolProgress(processes) {
				r.lastProgress = now
			}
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
		r.stallHandled, r.stallRestarted = true, true
		evidence := fmt.Sprintf("%s stalled: harness %s PID %d (start %d), last progress %s; %s", r.a.Name, r.a.Harness, r.a.PID, r.pidStart, r.lastProgress.Format(time.RFC3339), action)
		r.a.State, r.a.Error = model.StateError, evidence
		f.livenessAlertLocked(evidence)
		f.appendLocked(r, model.TimelineEntry{Kind: model.EntryError, Text: evidence, IsError: true})
		f.saveAgentLocked(r)
		done, pid, start := r.done, r.a.PID, r.pidStart
		f.goTracked(func() { f.stopAndObserve(f.ctx, r, proc, done, pid, start) })
	}
}

func (f *Fleet) retireDeadLocked(r *agentRec) {
	err := fmt.Errorf("%s harness PID %d (start %d) is gone", r.a.Name, r.a.PID, r.pidStart)
	if r.stopping && r.a.Desired == "running" {
		r.recoveryEvidence = err.Error()
		f.livenessAlertLocked(err.Error() + " during restart; releasing blocked stop")
	}
	if old, ok := r.proc.(interface{ Retire() }); ok {
		old.Retire()
	}
	f.handleExitLocked(r, r.proc, 1, err)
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
func (r *agentRec) toolProgress(rows []sysinfo.Proc) bool {
	tree := sysinfo.Tree(rows, r.a.PID)
	if len(tree) == 0 || tree[0].Start != r.pidStart {
		return false
	}
	next := make(map[sysinfo.Proc]sysinfo.Usage, len(tree))
	active := false
	for _, p := range tree {
		u, ok := sysinfo.ProcUsage(p.PID)
		if !ok {
			continue
		}
		next[p] = u
		if old, ok := r.lastUsage[p]; ok && (u.CPU-old.CPU >= time.Second || u.Written > old.Written+65536 || u.Read > old.Read+65536) {
			active = true
		}
	}
	r.lastUsage = next
	return active
}
