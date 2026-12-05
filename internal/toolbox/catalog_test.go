package toolbox

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResourceOverlayConcurrentEditsConverge(t *testing.T) {
	open := func() *Catalog {
		c, err := OpenCatalog(filepath.Join(t.TempDir(), "catalog.json"))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	set := func(c *Catalog, patch string) Resource {
		t.Helper()
		r, err := c.Patch("catalog-test", json.RawMessage(patch))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a, b := open(), open()
	set(a, `{"name":"Test catalog","kind":"tool","summary":"First edit","identity":{"who":"fleet"},"rule":{"text":"Read only."},"state":"planned"}`)
	set(b, `{"name":"Test catalog","kind":"tool","summary":"Second edit","identity":{"who":"fleet"},"rule":{"text":"Read only."},"state":"planned"}`)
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
	set(a, `{"state":"works"}`)
	set(a, `{"state":"works"}`)
	reloaded, err := OpenCatalog(a.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Page("").Rows; len(got) != 1 || got[0].Revision != 2 ||
		got[0].Resource.State != StateWorks || got[0].Resource.Summary != "Second edit" {
		t.Fatalf("wrong persisted patch: %+v", got)
	}
}
