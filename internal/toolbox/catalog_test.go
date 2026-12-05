package toolbox

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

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
