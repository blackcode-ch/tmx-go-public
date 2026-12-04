package cli

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/blackcode-ch/tmx-go/internal/client"
)

func cmdRecoveryEvents(e *env, args []string) error {
	flags := newFlags("recovery-events")
	after := flags.Uint64("after", 0, "return events after this sequence")
	pos, err := parse(flags, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: tmx recovery-events NAME [--after SEQUENCE]")
	}
	return withOwner(e, func(c *client.Client, ctx context.Context) error {
		query := url.Values{}
		query.Set("after", strconv.FormatUint(*after, 10))
		var records json.RawMessage
		if err := c.Get(ctx, "/api/agents/"+url.PathEscape(pos[0])+"/recovery-events?"+query.Encode(), &records); err != nil {
			return err
		}
		return json.NewEncoder(e.out).Encode(records)
	})
}
