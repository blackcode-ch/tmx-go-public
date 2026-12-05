package codex

import (
	"encoding/json"
	"errors"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

// SendMail reports submission only after an exact native user item appears in
// the turn returned by this mail's turn/start request.
func (p *process) SendMail(text string, ids []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.parser.busy || (p.parser.mail != nil && p.parser.mail.requestID == "") {
		return errors.New("codex: mail requires an idle turn boundary")
	}
	var o out
	if p.parser.mail != nil {
		// An observed Idle must let the next message proceed even when the
		// previous turn/start request never received a usable response.
		p.parser.finishMail(&o, "unconfirmed")
	}
	p.parser.mail = &mailTurn{ids: append([]string(nil), ids...), seen: make(map[string]bool), finished: make(map[string]bool)}
	p.parser.send(&o, text)
	// Keep the correlation if a partial write reached the child. Fleet
	// records uncertainty from the error and native evidence can resolve it.
	return p.apply(o)
}

func (p *parser) mailResponse(o *out, id string, m wireMsg) {
	if p.mail == nil || p.mail.requestID != id {
		return
	}
	var r struct {
		Turn wireTurn `json:"turn"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.Turn.ID == "" {
		p.finishMail(o, "unconfirmed")
		return
	}
	p.mail.turnID = r.Turn.ID
	p.mail.observeItems(r.Turn)
	p.resolveMail(o)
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
	o.emit(runner.Event{Kind: runner.EvMailDelivery, MessageIDs: p.mail.ids, Delivery: stage})
	p.mail = nil
}
