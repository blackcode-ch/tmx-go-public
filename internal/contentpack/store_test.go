package contentpack

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

func signed(t *testing.T, key ed25519.PrivateKey, payload Payload) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(envelope{Payload: raw, Signature: ed25519.Sign(key, append([]byte(SignatureDomain), raw...))})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestContentPackActivationAndRestore(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pack.json")
	store, err := Open(path, pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := toolbox.Resource{
		Number: 5, ID: "voice", Name: "Voice", Kind: "tool", Summary: "Voice relay",
		Identity: toolbox.Identity{Who: "none"}, State: "partly", Rule: toolbox.Rule{Text: "Keep current permissions."},
	}
	child := row
	child.ID, child.Parent, child.SubNumber = "voice-detail", row.ID, 1
	pack := Payload{Schema: 1, Revision: 1, Resources: []toolbox.Resource{row, child}}
	first := signed(t, key, pack)
	if err := store.Apply(first); err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(first); err != nil {
		t.Fatalf("same pack should be idempotent: %v", err)
	}
	pack.Revision = 2
	pack.Drivers = []Driver{{Harness: "codex", Menus: []Menu{{Pattern: "Folder access", Action: OpenRestricted, Choice: "Open restricted"}}}}
	if err := store.Apply(signed(t, other, pack)); err == nil {
		t.Fatal("accepted pack signed by an untrusted key")
	}
	if err := store.Apply(signed(t, key, pack)); err != nil {
		t.Fatal(err)
	}
	driver, ok := store.Driver("codex")
	if !ok || driver.Menus[0].Choice != "Open restricted" {
		t.Fatal("new driver did not activate")
	}
	if err := store.Apply(first); err == nil {
		t.Fatal("accepted a rollback")
	}
	pack.Revision = 3
	pack.Resources[0].Number = 6
	if err := store.Apply(signed(t, key, pack)); err == nil {
		t.Fatal("changed a permanent number")
	}
	pack.Resources[0] = row
	pack.Resources[1].SubNumber = 10
	if err := store.Apply(signed(t, key, pack)); err == nil {
		t.Fatal("changed a permanent sub-number")
	}
	pack.Resources[1] = child
	pack.Resources[1].ID = "another-detail"
	if err := store.Apply(signed(t, key, pack)); err == nil {
		t.Fatal("reused a permanent sub-number")
	}
	reopened, err := Open(path, pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	current, ok := reopened.Current()
	if !ok || current.Revision != 2 || current.Resources[0].Number != 5 {
		t.Fatalf("restored wrong content: %+v", current)
	}
	if got, ok := toolbox.Find(current.Resources, "5.1"); !ok || got.ID != child.ID {
		t.Fatalf("restored wrong numbered child: %+v", got)
	}
}
