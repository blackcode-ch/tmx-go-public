package peers

import (
	"context"
	"net/http"
	"net/url"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

// SetResourceCatalog attaches the daemon's durable catalog to fleet polling.
// Peers that don't advertise overlay sync retain their usual roster-only poll.
func (c *Client) SetResourceCatalog(catalog *toolbox.Catalog) {
	c.catalog.Store(catalog)
}

func (c *Client) pollToolbox(ctx context.Context, peer config.Peer, generation string) {
	catalog := c.catalog.Load()
	if catalog == nil || !c.ProofCurrent(peer.Name, generation) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()
	token := c.tokens.For(peer.Name)
	for cursor := ""; ctx.Err() == nil; {
		path := "/api/peer/toolbox/overlay"
		if cursor != "" {
			path += "?after=" + url.QueryEscape(cursor)
		}
		var page toolbox.OverlayPage
		if _, err := c.doWithToken(ctx, peer, http.MethodGet, path, nil, &page, sessionTimeout, token); err != nil {
			return // catalog errors must never make the peer's roster disappear
		}
		unlock := c.PeerDeliveryLock()
		current, known := c.lookup(peer.Name)
		if !known || current.URL != peer.URL || !c.ProofCurrent(peer.Name, generation) {
			unlock()
			return
		}
		err := catalog.Merge(page.Rows)
		unlock()
		if err != nil {
			c.log.Warn("apply peer resources overlay", "peer", peer.Name, "err", err)
			return
		}
		if page.Next == "" || page.Next <= cursor || len(page.Next) > toolbox.MaxResourceIDLength {
			return
		}
		cursor = page.Next
	}
}
