package fleet

import (
	"context"
	"encoding/json"
	"fmt"
)

func (f *Fleet) localEffect(ctx context.Context, seat, key, name string, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var args struct {
		To        string
		Body      string
		Text      string
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	caller := AgentCaller(seat)
	switch name {
	case "mail_send":
		if args.To == "" {
			return "", fmt.Errorf("recipient is required")
		}
		m, err := f.SendMessage(caller, SendRequest{To: args.To, Body: args.Body, RetryID: key})
		return m.ID, err
	case "mail_reply":
		if args.MessageID == "" {
			return "", fmt.Errorf("message ID is required")
		}
		m, err := f.SendMessage(caller, SendRequest{ReplyTo: args.MessageID, Body: args.Body, RetryID: key})
		return m.ID, err
	case "thread_add":
		e, _, err := f.AddEntry(caller, AddEntryRequest{Kind: "result", Text: args.Text, retryKey: key})
		return e.ID, err
	default:
		return "", fmt.Errorf("unknown local effect %q", name)
	}
}
