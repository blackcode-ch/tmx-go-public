package local

import "github.com/blackcode-ch/tmx-go/internal/runner"

func (p *process) recovery(kind runner.EventKind, admission *record, detail runner.RecoveryDetail) {
	signal := &runner.RecoverySignal{Detail: detail}
	if admission != nil {
		signal.TurnID = admission.Turn
		if len(admission.Mail) == 1 {
			signal.DeliveryID = admission.Mail[0]
		}
	}
	p.emit(runner.Event{Kind: kind, Recovery: signal})
}
