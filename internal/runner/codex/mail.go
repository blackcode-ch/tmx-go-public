package codex

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

const chatMailReceiptTimeout = 20 * time.Second

// SendMail reports submission only after an exact native user item appears in
// the turn returned by this mail's turn/start request.
func (p *process) SendMail(text string, ids []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("codex: input closed")
	}
	if p.parser.busy || (p.parser.mail != nil && p.parser.mail.requestID == "") {
		return errors.New("codex: mail requires an idle turn boundary")
	}
	var o out
	if p.parser.mail != nil {
		// An observed Idle must let the next message proceed even when the
		// previous turn/start request never received a usable response.
		p.parser.finishMail(&o, "unconfirmed")
	}
	mail := &mailTurn{ids: append([]string(nil), ids...), seen: make(map[string]bool), finished: make(map[string]bool)}
	p.parser.mail = mail
	mail.timer = time.AfterFunc(chatMailReceiptTimeout, func() { p.expireMail(mail) })
	p.parser.send(&o, text)
	// Keep the correlation if a partial write reached the child. Fleet
	// records uncertainty from the error and native evidence can resolve it.
	return p.apply(o)
}

func (p *process) expireMail(mail *mailTurn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.parser.mail != mail || mail.unconfirmed {
		return
	}
	// A timeout records uncertainty. Keep listening for an exact positive
	// receipt for this attempt until the turn resolves or a new one begins.
	mail.unconfirmed = true
	var o out
	o.emit(runner.Event{Kind: runner.EvMailDelivery, MessageIDs: mail.ids, Delivery: "unconfirmed"})
	p.parser.releaseMailCompletion(&o, mail, p.parser.turnID)
	p.emitAll(o.events)
}

func (p *parser) mailResponse(o *out, id string, m wireMsg) {
	mail := p.mail
	if mail == nil || mail.requestID != id {
		return
	}
	var r struct {
		Turn wireTurn `json:"turn"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.Turn.ID == "" {
		p.finishMail(o, "unconfirmed")
		return
	}
	mail.turnID = r.Turn.ID
	mail.observeItems(r.Turn)
	p.resolveMail(o)
	p.releaseMailCompletion(o, mail, mail.turnID)
}

func (p *parser) releaseMailCompletion(o *out, mail *mailTurn, turnID string) {
	if completion, ok := mail.completed[turnID]; ok {
		delete(mail.completed, turnID)
		p.turnCompleted(o, completion)
	}
}

func (m *mailTurn) observeItems(turn wireTurn) {
	for _, it := range turn.Items {
		if it.matchesUserText(m.text) {
			m.seen[turn.ID] = true
			break
		}
	}
}

func (p *parser) mailItem(o *out, n wireItemNote) {
	if p.mail == nil || p.mail.requestID == "" || n.ThreadID != p.threadID || n.TurnID == "" || !n.Item.matchesUserText(p.mail.text) {
		return
	}
	p.mail.seen[n.TurnID] = true
	p.resolveMail(o)
}

func (p *parser) resolveMail(o *out) {
	id := p.mail.turnID
	if id == "" {
		return
	}
	if p.mail.seen[id] {
		p.finishMail(o, "submitted")
	} else if p.mail.finished[id] {
		p.finishMail(o, "unconfirmed")
	}
}

func (p *parser) finishMail(o *out, stage string) {
	if p.mail.timer != nil {
		p.mail.timer.Stop()
	}
	if stage != "unconfirmed" || !p.mail.unconfirmed {
		o.emit(runner.Event{Kind: runner.EvMailDelivery, MessageIDs: p.mail.ids, Delivery: stage})
	}
	p.mail = nil
}
