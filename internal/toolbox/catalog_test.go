package toolbox

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLongResourceIDKeepsGroupAndRejectsTokenShapes(t *testing.T) {
	row := Resource{ID: "memories-self-managed-context", Number: 31, SubNumber: 9, Parent: "memories",
		Group: "Memory management", Name: "Self-managed context", Kind: KindStorage,
		Summary: "Memory context", Identity: Identity{Who: "fleet"}, Rule: Rule{Text: "Read only."}, State: StateWorks}
	if err := Validate(row); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Resource
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Group != row.Group || decoded.ID != row.ID {
		t.Fatalf("declaration lost metadata: %+v %v", decoded, err)
	}
	for _, id := range []string{"abcdefghijklmnopqrstuvwxyzabcdef", "sk-looks-like-a-credential-token"} {
		row.ID = id
		if err := Validate(row); err == nil {
			t.Fatal("accepted a token-shaped resource ID")
		}
	}
}

func TestResourceChildNumbersArePermanentAliases(t *testing.T) {
	parent := Resource{ID: "memories", Number: 31, Name: "Memories", Kind: KindStorage,
		Summary: "Fleet memories", Identity: Identity{Who: "fleet"}, Rule: Rule{Text: "Read only."}, State: StateWorks}
	one := parent
	one.ID, one.Parent, one.SubNumber = "memory-one", parent.ID, 1
	ten := one
	ten.ID, ten.SubNumber = "memory-ten", 10
	base := []Resource{parent, one, ten}
	if err := ValidateList(base); err != nil {
		t.Fatal(err)
	}
	for _, r := range base {
		got, ok := Find(base, r.NumberAlias())
		if !ok || got.ID != r.ID {
			t.Fatalf("alias %q resolved to %+v", r.NumberAlias(), got)
		}
	}
	for _, change := range []func(*Resource){
		func(r *Resource) { r.Number = 30 },
		func(r *Resource) { r.Parent = one.ID },
		func(r *Resource) { r.Parent = "" },
		func(r *Resource) { r.SubNumber = 1 },
	} {
		broken := ten
		change(&broken)
		if err := ValidateList([]Resource{parent, one, broken}); err == nil {
			t.Fatalf("accepted invalid child: %+v", broken)
		}
	}
	path := filepath.Join(t.TempDir(), "catalog.json")
	catalog, err := OpenCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, patch := range []string{`{"sub_number":2}`, `{"parent":"memory-ten"}`} {
		if _, err := catalog.PatchWithBase("31.1", json.RawMessage(patch), base); !errors.Is(err, ErrInvalidPatch) {
			t.Fatalf("accepted number hierarchy change %s: %v", patch, err)
		}
	}
	if _, err := catalog.PatchWithBase("31.1", json.RawMessage(`{"summary":"Changed by alias."}`), base); err != nil {
		t.Fatal(err)
	}
	reloaded, err := OpenCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := Find(reloaded.EffectiveWithBase(base), "31.1")
	if !ok || got.Parent != parent.ID || got.SubNumber != 1 || got.Summary != "Changed by alias." {
		t.Fatalf("wrong resolved child after restart: %+v", got)
	}
	overlay := reloaded.Page("").Rows[0]
	overlay.Revision++
	overlay.Resource.Parent = ten.ID
	if err := reloaded.Merge([]Overlay{overlay}); err != nil {
		t.Fatal(err)
	}
	if got, _ := Find(reloaded.EffectiveWithBase(base), "31.1"); got.Parent != parent.ID {
		t.Fatal("peer overlay changed the visible numbered child's parent")
	}
}

func TestResourceOverlayConcurrentEditsConverge(t *testing.T) {
	before, err := json.Marshal(Seed())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := SetSeed(before); err != nil {
			t.Error(err)
		}
	})
	declared := Resource{ID: "catalog-test", Number: 5, Name: "Test catalog", Kind: KindTool,
		Summary: "Seed declaration", Identity: Identity{Who: "fleet"}, Rule: Rule{Text: "Read only."}, State: StatePlanned}
	data, err := json.Marshal([]Resource{declared})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetSeed(data); err != nil {
		t.Fatal(err)
	}
	open := func() *Catalog {
		c, err := OpenCatalog(filepath.Join(t.TempDir(), "catalog.json"))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	set := func(c *Catalog, patch string) Resource {
		t.Helper()
		r, err := c.Patch("5", json.RawMessage(patch))
		if err != nil {
			t.Fatal(err)
		}
		if r.ID != "catalog-test" || r.Number != 5 {
			t.Fatalf("edit changed resource identity: %+v", r)
		}
		return r
	}
	a, b := open(), open()
	set(a, `{"summary":"First edit"}`)
	set(b, `{"summary":"Second edit"}`)
	if _, err := a.Patch("5", json.RawMessage(`{"number":6}`)); !errors.Is(err, ErrInvalidPatch) {
		t.Fatalf("renumbering error = %v", err)
	}
	if _, err := a.Patch("new-resource", json.RawMessage(`{"summary":"New record"}`)); !errors.Is(err, ErrInvalidPatch) {
		t.Fatalf("uncoordinated allocation error = %v", err)
	}
	bBefore := b.Page("").Rows
	if err := b.Merge(a.Page("").Rows); err != nil {
		t.Fatal(err)
	}
	if err := a.Merge(bBefore); err != nil {
		t.Fatal(err)
	}
	aRows, bRows := a.Page("").Rows, b.Page("").Rows
	if !reflect.DeepEqual(aRows, bRows) || aRows[0].Resource.Summary != "Second edit" {
		t.Fatalf("concurrent edits did not converge: %+v %+v", aRows, bRows)
	}
	secret := aRows[0]
	secret.Revision++
	secret.Resource.Summary = "admin@example.com"
	if err := a.Merge([]Overlay{secret}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(aRows, a.Page("").Rows) {
		t.Fatal("secret-bearing peer row was imported")
	}
	renumbered := aRows[0]
	renumbered.Revision++
	renumbered.Resource.Number = 6
	if err := a.Merge([]Overlay{renumbered}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(aRows, a.Page("").Rows) {
		t.Fatal("peer changed the catalog number")
	}
	set(a, `{"state":"works"}`)
	set(a, `{"state":"works"}`)
	reloaded, err := OpenCatalog(a.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Page("").Rows; len(got) != 1 || got[0].Revision != 2 ||
		got[0].Resource.State != StateWorks || got[0].Resource.Summary != "Second edit" || got[0].Resource.Number != 0 {
		t.Fatalf("wrong persisted patch: %+v", got)
	}
	if got, ok := Find(reloaded.Effective(), "5"); !ok || got.ID != "catalog-test" || got.Number != 5 || got.State != StateWorks {
		t.Fatalf("catalog number did not survive reload: %+v", got)
	}
	duplicate := declared
	duplicate.ID = "duplicate"
	if err := ValidateList([]Resource{declared, duplicate}); err == nil {
		t.Fatal("duplicate seed number was accepted")
	}
	duplicate.Number = 0
	if err := ValidateList([]Resource{declared, duplicate}); err != nil {
		t.Fatalf("unnumbered legacy seed was refused: %v", err)
	}
}
