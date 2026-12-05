package toolbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/blackcode-ch/tmx-go/internal/config"
)

const (
	// A bounded page fits the peer protocol's normal response limit even when
	// every record uses the full per-record budget.
	MaxOverlayPage   = 64
	maxOverlayRecord = 16 << 10
)

// Catalog holds durable declarations over a node's embedded seed. It is
// independent of the live observations each server adds at read time.
type Catalog struct {
	mu   sync.RWMutex
	path string
	rows map[string]Overlay
}

type Overlay struct {
	Revision uint64   `json:"revision"`
	Resource Resource `json:"resource"`
}

type OverlayPage struct {
	Rows []Overlay `json:"rows"`
	Next string    `json:"next,omitempty"`
}

var ErrInvalidPatch = errors.New("invalid resource patch")

// OpenCatalog validates what is on disk before accepting it. An absent overlay
// is normal, including for nodes running a public build with an empty seed.
func OpenCatalog(path string) (*Catalog, error) {
	c := &Catalog{path: path, rows: make(map[string]Overlay)}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []Overlay
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, errors.New("invalid resources overlay JSON")
	}
	for _, row := range rows {
		row, err := cleanOverlay(row)
		if err != nil {
			return nil, errors.New("invalid record in resources overlay")
		}
		if _, duplicate := c.rows[row.Resource.ID]; duplicate {
			return nil, errors.New("duplicate record in resources overlay")
		}
		c.rows[row.Resource.ID] = row
	}
	return c, nil
}

func cloneDeclared(r Resource) Resource {
	r.Source, r.Health, r.Meter = SourceDeclared, nil, nil
	r.Actions = append([]Action{}, r.Actions...)
	r.Secrets = append([]Secret(nil), r.Secrets...)
	for i := range r.Secrets {
		r.Secrets[i].Stored = nil
	}
	return r
}

func cleanOverlay(row Overlay) (Overlay, error) {
	row.Resource = cloneDeclared(row.Resource)
	if row.Resource.Number != 0 || row.Resource.SubNumber != 0 {
		return Overlay{}, errors.New("catalog numbers are assigned only by the fleet seed")
	}
	if row.Revision == 0 || row.Revision == math.MaxUint64 {
		return Overlay{}, errors.New("invalid resources revision")
	}
	if err := Validate(row.Resource); err != nil {
		return Overlay{}, err
	}
	if row.Resource.Parent == row.Resource.ID {
		return Overlay{}, errors.New("a resource cannot depend on itself")
	}
	data, err := json.Marshal(row)
	if err != nil {
		return Overlay{}, err
	}
	if len(data) > maxOverlayRecord {
		return Overlay{}, errors.New("resource exceeds the 16 KiB overlay limit")
	}
	return row, nil
}

// Effective gives the seed in its existing order, with matching rows
// replaced and new rows appended in stable ID order.
func (c *Catalog) Effective() []Resource {
	return c.EffectiveWithBase(Seed())
}

// EffectiveWithBase applies durable edits over an explicitly selected baseline.
func (c *Catalog) EffectiveWithBase(base []Resource) []Resource {
	list := make([]Resource, len(base))
	for i, r := range base {
		list[i] = cloneDeclared(r)
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	seen := make(map[string]bool, len(list))
	for i, r := range list {
		seen[r.ID] = true
		if row, ok := c.rows[r.ID]; ok {
			list[i] = restoreCatalogNumber(row.Resource, r)
		}
	}
	for _, row := range sortedOverlay(c.rows) {
		if !seen[row.Resource.ID] {
			list = append(list, cloneDeclared(row.Resource))
		}
	}
	return list
}

func restoreCatalogNumber(row, declaration Resource) Resource {
	r := cloneDeclared(row)
	r.Number, r.SubNumber = declaration.Number, declaration.SubNumber
	if declaration.SubNumber > 0 {
		r.Parent = declaration.Parent
	}
	return r
}

func sortedOverlay(rows map[string]Overlay) []Overlay {
	order := make([]Overlay, 0, len(rows))
	for _, row := range rows {
		order = append(order, row)
	}
	sort.Slice(order, func(i, j int) bool { return order[i].Resource.ID < order[j].Resource.ID })
	return order
}

// Patch updates an existing declaration by ID or catalog number. Creating a
// declaration requires a coordinated fleet allocation. Validation errors wrap
// ErrInvalidPatch.
func (c *Catalog) Patch(id string, patch json.RawMessage) (Resource, error) {
	return c.PatchWithBase(id, patch, Seed())
}

// PatchWithBase resolves ID and number against the same baseline used for reads.
func (c *Catalog) PatchWithBase(id string, patch json.RawMessage, seed []Resource) (Resource, error) {
	var changes map[string]json.RawMessage
	if err := json.Unmarshal(patch, &changes); err != nil || len(changes) == 0 {
		return Resource{}, fmt.Errorf("%w: expected a nonempty object", ErrInvalidPatch)
	}
	for key := range changes {
		switch strings.ToLower(key) {
		case "number", "sub_number":
			return Resource{}, fmt.Errorf("%w: the catalog number is permanent and cannot be edited", ErrInvalidPatch)
		case "id", "source", "health", "meter":
			return Resource{}, fmt.Errorf("%w: the %s field cannot be edited", ErrInvalidPatch, key)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	decl, declared := Find(seed, id)
	if declared {
		id = decl.ID
	}
	current, exists := c.rows[id]
	if !declared && !exists {
		return Resource{}, fmt.Errorf("%w: new resources require coordinated catalog number allocation", ErrInvalidPatch)
	}
	base := decl
	if exists {
		base = restoreCatalogNumber(current.Resource, decl)
	}
	resource := cloneDeclared(base)
	resource.Number, resource.SubNumber = 0, 0
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resource); err != nil {
		return Resource{}, fmt.Errorf("%w: %s", ErrInvalidPatch, err)
	}
	if resource.ID != id || resource.Source != SourceDeclared || resource.Health != nil || resource.Meter != nil {
		return Resource{}, fmt.Errorf("%w: resource ID and live fields cannot be edited", ErrInvalidPatch)
	}
	if decl.SubNumber > 0 && resource.Parent != decl.Parent {
		return Resource{}, fmt.Errorf("%w: a numbered child's parent is permanent", ErrInvalidPatch)
	}
	for _, secret := range resource.Secrets {
		if secret.Stored != nil {
			return Resource{}, fmt.Errorf("%w: secret records name labels only", ErrInvalidPatch)
		}
	}
	next, err := cleanOverlay(Overlay{Revision: current.Revision + 1, Resource: resource})
	if err != nil {
		return Resource{}, fmt.Errorf("%w: %s", ErrInvalidPatch, err)
	}
	if err := c.checkParent(next.Resource, seed); err != nil {
		return Resource{}, fmt.Errorf("%w: %s", ErrInvalidPatch, err)
	}
	if exists && compareResources(next.Resource, current.Resource) == 0 {
		return restoreCatalogNumber(current.Resource, decl), nil
	}
	if err := c.saveChanges(map[string]Overlay{id: next}); err != nil {
		return Resource{}, err
	}
	return restoreCatalogNumber(next.Resource, decl), nil
}

func (c *Catalog) checkParent(r Resource, seed []Resource) error {
	seen := map[string]bool{r.ID: true}
	for id := r.Parent; id != ""; {
		if seen[id] {
			return errors.New("resource dependencies cannot contain a cycle")
		}
		seen[id] = true
		if row, ok := c.rows[id]; ok {
			id = row.Resource.Parent
			continue
		}
		if parent, ok := findID(seed, id); ok {
			id = parent.Parent
			continue
		}
		return errors.New("resource parent is not in the catalog")
	}
	return nil
}

// Page exposes only edits. A private baseline on one node is never sent just
// because another node asks for synchronization.
func (c *Catalog) Page(after string) OverlayPage {
	c.mu.RLock()
	defer c.mu.RUnlock()
	page := OverlayPage{Rows: []Overlay{}}
	for _, row := range sortedOverlay(c.rows) {
		if row.Resource.ID <= after {
			continue
		}
		if len(page.Rows) == MaxOverlayPage {
			page.Next = page.Rows[len(page.Rows)-1].Resource.ID
			break
		}
		row.Resource = cloneDeclared(row.Resource)
		page.Rows = append(page.Rows, row)
	}
	return page
}

// Merge imports declarations as data, never as owner actions. Concurrent
// writes to the same ID compare revision first, then the canonical record
// bytes, so any order of peer polls converges. Unknown parent IDs are allowed
// in a peer page because their declarations may be in another page or seed.
func (c *Catalog) Merge(rows []Overlay) error {
	if len(rows) > MaxOverlayPage {
		return errors.New("resources overlay page too large")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	changes := make(map[string]Overlay)
	for _, row := range rows {
		row, err := cleanOverlay(row)
		if err != nil {
			continue
		}
		id := row.Resource.ID
		current, ok := changes[id]
		if !ok {
			current = c.rows[id]
		}
		if wins(row, current) {
			changes[id] = row
		}
	}
	return c.saveChanges(changes)
}

func wins(incoming, current Overlay) bool {
	if incoming.Revision != current.Revision {
		return incoming.Revision > current.Revision
	}
	return compareResources(incoming.Resource, current.Resource) > 0
}

func compareResources(a, b Resource) int {
	left, _ := json.Marshal(a) // accepted declarations have no arbitrary JSON data
	right, _ := json.Marshal(b)
	return bytes.Compare(left, right)
}

func (c *Catalog) saveChanges(changes map[string]Overlay) error {
	if len(changes) == 0 {
		return nil
	}
	next := make(map[string]Overlay, len(c.rows)+len(changes))
	for id, row := range c.rows {
		next[id] = row
	}
	for id, row := range changes {
		next[id] = row
	}
	data, err := json.Marshal(sortedOverlay(next))
	if err != nil {
		return err
	}
	if err := config.WriteFileAtomic(c.path, data, 0o600); err != nil {
		return err
	}
	c.rows = next
	return nil
}
