// Package contentpack verifies and atomically activates fleet content.
package contentpack

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

const (
	MaxEnvelopeBytes = 1 << 20
	SignatureDomain  = "tmx-content-pack/v1\x00"
)

type Payload struct {
	Schema    int                `json:"schema"`
	Revision  uint64             `json:"revision"`
	Resources []toolbox.Resource `json:"resources,omitempty"`
	Drivers   []Driver           `json:"drivers,omitempty"`
}

type envelope struct {
	Payload   json.RawMessage `json:"payload"`
	Signature []byte          `json:"signature"`
}

type Store struct {
	mu       sync.RWMutex
	path     string
	key      ed25519.PublicKey
	validate func(Payload) error
	current  Payload
	raw      []byte
}

// Open restores the last accepted envelope. A missing file is an empty store.
func Open(path string, key ed25519.PublicKey, validate func(Payload) error) (*Store, error) {
	if len(key) != ed25519.PublicKeySize {
		return nil, errors.New("content pack needs a pinned Ed25519 public key")
	}
	s := &Store{path: path, key: bytes.Clone(key), validate: validate}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxEnvelopeBytes+1))
	if err != nil {
		return nil, err
	}
	pack, err := s.verify(raw)
	if err != nil {
		return nil, err
	}
	s.current, s.raw = pack, raw
	return s, nil
}

func decode(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected data after content pack JSON")
	}
	return nil
}

func (s *Store) verify(raw []byte) (Payload, error) {
	var pack Payload
	if len(raw) > MaxEnvelopeBytes {
		return pack, errors.New("content pack exceeds size limit")
	}
	var env envelope
	if err := decode(raw, &env); err != nil {
		return pack, fmt.Errorf("decode content envelope: %w", err)
	}
	if !ed25519.Verify(s.key, append([]byte(SignatureDomain), env.Payload...), env.Signature) {
		return pack, errors.New("content pack signature is invalid")
	}
	if err := decode(env.Payload, &pack); err != nil {
		return pack, fmt.Errorf("decode content payload: %w", err)
	}
	if pack.Schema != 1 || pack.Revision == 0 {
		return pack, errors.New("unsupported content pack schema or revision")
	}
	if err := toolbox.ValidateList(pack.Resources); err != nil {
		return pack, err
	}
	if err := ValidateDrivers(pack.Drivers); err != nil {
		return pack, err
	}
	if s.validate != nil {
		if err := s.validate(pack); err != nil {
			return pack, err
		}
	}
	return pack, nil
}

// Apply is idempotent for the accepted envelope. Older or conflicting
// revisions cannot replace it. Persist first, then publish to readers.
func (s *Store) Apply(raw []byte) error {
	pack, err := s.verify(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes.Equal(s.raw, raw) {
		return nil
	}
	if pack.Revision <= s.current.Revision {
		return errors.New("content pack revision is not newer")
	}
	byID := make(map[string]toolbox.Resource, len(pack.Resources))
	for _, resource := range pack.Resources {
		byID[resource.ID] = resource
	}
	for _, resource := range s.current.Resources {
		if resource.Number > 0 && !resource.KeepsNumber(byID[resource.ID]) {
			return fmt.Errorf("content pack removed or changed permanent resource number %s", resource.NumberAlias())
		}
	}
	if err := config.WriteFileAtomic(s.path, raw, 0o600); err != nil {
		return err
	}
	s.current, s.raw = pack, bytes.Clone(raw)
	return nil
}

func (s *Store) Revision() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current.Revision
}

func (s *Store) Driver(harness string) (Driver, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, driver := range s.current.Drivers {
		if driver.Harness == harness {
			driver.Menus = slices.Clone(driver.Menus)
			driver.TurnEnd = slices.Clone(driver.TurnEnd)
			return driver, true
		}
	}
	return Driver{}, false
}

func (s *Store) Current() (Payload, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.raw == nil {
		return Payload{}, false
	}
	// Decode a fresh snapshot rather than lending mutable slices to callers.
	var env envelope
	var pack Payload
	_ = json.Unmarshal(s.raw, &env)
	_ = json.Unmarshal(env.Payload, &pack)
	return pack, true
}

func (s *Store) Envelope() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return bytes.Clone(s.raw)
}
