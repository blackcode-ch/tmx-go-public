package cli

import (
	"encoding/json"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/contentpack"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

func TestContentPackReservesNumberedSeed(t *testing.T) {
	before, err := json.Marshal(toolbox.Seed())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := toolbox.SetSeed(before); err != nil {
			t.Error(err)
		}
	})
	seed := toolbox.Resource{ID: "original", Number: 17, Name: "Original", Kind: toolbox.KindTool,
		Summary: "Original declaration.", Identity: toolbox.Identity{Who: "none"},
		Rule: toolbox.Rule{Text: "Use locally."}, State: toolbox.StateWorks}
	child := seed
	child.ID, child.Parent, child.SubNumber = "original-child", seed.ID, 1
	raw, err := json.Marshal([]toolbox.Resource{seed, child})
	if err != nil {
		t.Fatal(err)
	}
	if err := toolbox.SetSeed(raw); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		id     string
		number int
		valid  bool
	}{
		{"original", 17, true}, {"different", 20, true},
		{"original", 20, false}, {"original", 0, false},
		{"different", 17, false}, {"17", 20, false},
	} {
		r := seed
		r.ID, r.Number = tc.id, tc.number
		err := validateNumberedSeed(contentpack.Payload{Resources: []toolbox.Resource{r}})
		if (err == nil) != tc.valid {
			t.Errorf("resource %s numbered %d: %v", tc.id, tc.number, err)
		}
	}
	for _, patch := range []func(*toolbox.Resource){
		func(r *toolbox.Resource) { r.ID = "other-child" },
		func(r *toolbox.Resource) { r.SubNumber = 10 },
		func(r *toolbox.Resource) { r.Parent = "different-parent" },
	} {
		r := child
		patch(&r)
		if err := validateNumberedSeed(contentpack.Payload{Resources: []toolbox.Resource{r}}); err == nil {
			t.Fatalf("accepted change to an embedded numbered child: %+v", r)
		}
	}
}
