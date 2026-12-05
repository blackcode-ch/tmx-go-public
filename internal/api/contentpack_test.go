package api_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/api"
	"github.com/blackcode-ch/tmx-go/internal/api/apitest"
	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/contentpack"
	"github.com/blackcode-ch/tmx-go/internal/fleet"
	"github.com/blackcode-ch/tmx-go/internal/peers"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
	"github.com/blackcode-ch/tmx-go/internal/toolbox/toolboxtest"
)

func TestSignedContentPackAcrossAuthenticatedFleet(t *testing.T) {
	seed := toolboxtest.Install(t)
	for i := range seed {
		if seed[i].ID == "ai-accounts" {
			seed[i].Number = 5
		}
	}
	baseline, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolbox.SetSeed(baseline); err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	type node struct {
		owner client
		pc    *peers.Client
		path  string
		daem  *apitest.Daemon
	}
	makeNode := func(name string) node {
		d := apitest.New(t, func(o *fleet.Options) { o.Machine = name })
		pc := peers.New(config.Config{Profile: config.ProfileProduction, Machine: name}, config.Paths{Home: d.Home}, nil)
		path := filepath.Join(d.Home, "content-pack.json")
		pack, err := contentpack.Open(path, public, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(api.New(api.Options{Fleet: d.Fleet, OwnerToken: d.OwnerToken, Peers: pc, ContentPack: pack}).Handler())
		t.Cleanup(srv.Close)
		return node{owner: client{t: t, base: srv.URL, token: d.OwnerToken}, pc: pc, path: path, daem: d}
	}
	a, b := makeNode("atlas"), makeNode("bridge")
	pair := peers.NewPairToken()
	for _, p := range []struct {
		local, remote node
		name          string
	}{{a, b, "bridge"}, {b, a, "atlas"}} {
		p.local.pc.ReplacePeers([]config.Peer{{Name: p.name, URL: p.remote.owner.base}})
		if _, err := p.local.pc.Tokens().Store(p.name, pair, "test"); err != nil {
			t.Fatal(err)
		}
	}
	embedded, err := b.daem.Fleet.LaunchAgent(fleet.OwnerCaller, fleet.LaunchRequest{Name: "catalog-embedded"})
	if err != nil {
		t.Fatal(err)
	}
	if prompt := b.daem.Chat.Last(embedded.ID).Spec.SystemPrompt; !strings.Contains(prompt, "5 ") || strings.Contains(prompt, "Signed resource") {
		t.Fatal("launch did not use the embedded catalog before pack activation")
	}

	signed := func(revision uint64, summary string) string {
		t.Helper()
		body, err := json.Marshal(contentpack.Payload{Schema: 1, Revision: revision, Resources: []toolbox.Resource{{
			ID: "signed-resource", Number: 75, Name: "Signed resource", Kind: toolbox.KindTool,
			Summary: summary, How: summary, Identity: toolbox.Identity{Who: "none"},
			Rule: toolbox.Rule{Text: "Read the using instructions."}, State: toolbox.StateWorks,
		}}})
		if err != nil {
			t.Fatal(err)
		}
		signature := ed25519.Sign(private, append([]byte(contentpack.SignatureDomain), body...))
		envelope, err := json.Marshal(map[string]any{"payload": json.RawMessage(body), "signature": signature})
		if err != nil {
			t.Fatal(err)
		}
		return string(envelope)
	}
	pack1 := signed(1, "First signed declaration.")
	const importPath = "/api/content-pack"
	if status := peerDo(t, a.owner.base, "PUT", importPath, "bridge", pair, nil, json.RawMessage(pack1), nil); status != http.StatusForbidden {
		t.Fatalf("peer imported pack: %d", status)
	}
	if status := a.owner.do("PUT", importPath, pack1, nil); status != http.StatusNoContent {
		t.Fatalf("owner import: %d", status)
	}
	if status := a.owner.do("PUT", importPath, strings.Repeat(" ", contentpack.MaxEnvelopeBytes+1), nil); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized import: %d", status)
	}
	if status, _ := toolboxBody(t, a.owner.base, a.owner.token, peers.ContentPackPath); status < 400 {
		t.Fatalf("owner bearer opened the peer endpoint: %d", status)
	}
	if status := peerDo(t, a.owner.base, "GET", peers.ContentPackPath, "bridge", peers.NewPairToken(), nil, nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("wrong pair token: %d", status)
	}
	if status := peerDo(t, a.owner.base, "GET", peers.ContentPackPath, "bridge", pair, map[string]string{peers.HeaderOnBehalf: "agent:head@bridge"}, nil, nil); status != http.StatusForbidden {
		t.Fatalf("relayed agent read: %d", status)
	}
	var raw json.RawMessage
	if status := peerDo(t, a.owner.base, "GET", peers.ContentPackPath, "bridge", pair, nil, nil, &raw); status != http.StatusOK || !bytes.Equal(raw, []byte(pack1)) {
		t.Fatalf("peer pack read: %d, exact envelope=%v", status, bytes.Equal(raw, []byte(pack1)))
	}
	checkToolbox := func(n node, summary string) {
		t.Helper()
		var r toolbox.Resource
		if status := n.owner.do("GET", "/api/toolbox/75", nil, &r); status != http.StatusOK ||
			r.ID != "signed-resource" || r.Number != 75 || r.Summary != summary {
			t.Fatalf("toolbox response %d: %+v", status, r)
		}
		if status := n.owner.do("GET", "/api/toolbox/5", nil, &r); status != http.StatusOK ||
			r.ID != "ai-accounts" || r.Number != 5 {
			t.Fatalf("partial signed pack removed an embedded number: %d %+v", status, r)
		}
	}
	checkLaunch := func(n node, name, want string) string {
		t.Helper()
		a, err := n.daem.Fleet.LaunchAgent(fleet.OwnerCaller, fleet.LaunchRequest{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		p := n.daem.Chat.Last(a.ID).Spec.SystemPrompt
		if !strings.Contains(p, "75 \"Signed resource\" | works") || !strings.Contains(p, want) {
			t.Fatalf("launch %s missed current resource declaration %q", name, want)
		}
		return a.ID
	}
	checkToolbox(a, "First signed declaration.")
	b.pc.PollAll(t.Context())
	checkToolbox(b, "First signed declaration.")
	first := checkLaunch(b, "catalog-first", "First signed declaration.")

	pack2 := "\n" + signed(2, "Second signed declaration.") + "\n"
	tampered := strings.Replace(pack2, "Second signed declaration.", "Tampered declaration.", 1)
	if status := a.owner.do("PUT", importPath, tampered, nil); status != http.StatusBadRequest {
		t.Fatalf("tampered update: %d", status)
	}
	checkToolbox(a, "First signed declaration.")
	if status := a.owner.do("PUT", importPath, pack2, nil); status != http.StatusNoContent {
		t.Fatalf("owner revision 2: %d", status)
	}
	if status := a.owner.do("PUT", importPath, pack1, nil); status != http.StatusBadRequest {
		t.Fatalf("old revision replaced current: %d", status)
	}
	b.pc.PollAll(t.Context())
	checkToolbox(b, "Second signed declaration.")
	checkLaunch(b, "catalog-second", "Second signed declaration.")
	if strings.Contains(b.daem.Chat.Last(first).Spec.SystemPrompt, "Second signed declaration.") {
		t.Fatal("an active launch snapshot changed")
	}
	restored, err := contentpack.Open(b.path, public, nil)
	if err != nil || restored.Revision() != 2 || !bytes.Equal(restored.Envelope(), []byte(pack2)) {
		t.Fatalf("verified replica was not persisted: %v", err)
	}
	if status := a.owner.do("PATCH", "/api/toolbox/75", map[string]string{"summary": "Local fleet edit.", "how": "Local fleet edit."}, nil); status != http.StatusOK {
		t.Fatalf("edit by signed catalog number: %d", status)
	}
	b.pc.PollAll(t.Context())
	checkToolbox(b, "Local fleet edit.")
	checkLaunch(b, "catalog-overlay", "Local fleet edit.")
}
