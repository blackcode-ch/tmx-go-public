package cli

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"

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
	ids := map[string]int{}
	numbers := map[string]string{}
	for _, r := range toolbox.Seed() {
		if r.Number > 0 {
			ids[r.ID] = r.Number
			numbers[strconv.Itoa(r.Number)] = r.ID
		}
	}
	for _, r := range pack.Resources {
		if number := ids[r.ID]; number > 0 && r.Number != number {
			return fmt.Errorf("resource %q must keep catalog number %d", r.ID, number)
		}
		if prior := numbers[strconv.Itoa(r.Number)]; prior != "" && prior != r.ID {
			return fmt.Errorf("catalog number %d is reserved for %q", r.Number, prior)
		}
		if prior := numbers[r.ID]; prior != "" && prior != r.ID {
			return fmt.Errorf("resource ID %q would shadow the catalog number for %q", r.ID, prior)
		}
	}
	return nil
}
