package cli

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/blackcode-ch/tmx-go/internal/contentpack"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

func openContentPack(home, pinnedKey string) (*contentpack.Store, error) {
	if pinnedKey == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(pinnedKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("content_pack_public_key must be a base64 Ed25519 public key")
	}
	return contentpack.Open(filepath.Join(home, "content-pack.json"), ed25519.PublicKey(key), validateNumberedSeed)
}

func validateNumberedSeed(pack contentpack.Payload) error {
	ids := map[string]toolbox.Resource{}
	numbers := map[string]string{}
	for _, r := range toolbox.Seed() {
		if r.Number > 0 {
			ids[r.ID] = r
			numbers[r.NumberAlias()] = r.ID
		}
	}
	for _, r := range pack.Resources {
		if prior, ok := ids[r.ID]; ok && !prior.KeepsNumber(r) {
			return fmt.Errorf("resource %q must keep catalog number %s", r.ID, prior.NumberAlias())
		}
		if number := r.NumberAlias(); numbers[number] != "" && numbers[number] != r.ID {
			return fmt.Errorf("catalog number %s is reserved for %q", number, numbers[number])
		}
		if prior := numbers[r.ID]; prior != "" && prior != r.ID {
			return fmt.Errorf("resource ID %q would shadow the catalog number for %q", r.ID, prior)
		}
	}
	return nil
}
