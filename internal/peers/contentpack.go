package peers

import (
	"context"
	"net/http"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/contentpack"
)

const ContentPackPath = "/api/peer/content-pack"

// SetContentPack attaches the pinned verifier and its durable accepted snapshot.
func (c *Client) SetContentPack(store *contentpack.Store) {
	c.contentPack.Store(store)
}

func (c *Client) pollContentPack(ctx context.Context, peer config.Peer, generation string, revision uint64) {
	store := c.contentPack.Load()
	if store == nil || revision <= store.Revision() || !c.ProofCurrent(peer.Name, generation) {
		return
	}
	var raw rawReply
	token := c.tokens.For(peer.Name)
	if _, err := c.doReplyLimited(ctx, peer, http.MethodGet, ContentPackPath, nil, &raw, sessionTimeout, token, "", contentpack.MaxEnvelopeBytes); err != nil {
		return // content sync must not invalidate the peer's ordinary roster
	}
	unlock := c.PeerDeliveryLock()
	defer unlock()
	current, known := c.lookup(peer.Name)
	if !known || current.URL != peer.URL || !c.ProofCurrent(peer.Name, generation) ||
		store != c.contentPack.Load() || revision <= store.Revision() {
		return
	}
	if err := store.Apply(raw); err != nil {
		c.log.Warn("reject peer content pack", "peer", peer.Name, "err", clean(err.Error(), 300))
	}
}
