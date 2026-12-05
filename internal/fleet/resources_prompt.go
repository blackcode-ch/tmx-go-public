package fleet

import (
	"fmt"
	"sort"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/peertext"
	"github.com/blackcode-ch/tmx-go/internal/rules"
	"github.com/blackcode-ch/tmx-go/internal/toolbox"
)

const (
	resourceDigestOpen  = "<<<resource-catalog-data>>>"
	resourceDigestClose = "<<<end of resource-catalog-data>>>"
)

// SetResourceDeclarations supplies the same declarations as the Resources
// catalog API. The callback takes a read-only local snapshot and must never
// call back into Fleet. A Fleet without an API uses its embedded seed.
func (f *Fleet) SetResourceDeclarations(snapshot func() []toolbox.Resource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resourceDeclarations = snapshot
}

func (f *Fleet) resourceDigestLocked() string {
	var resources []toolbox.Resource
	if f.resourceDeclarations == nil {
		resources = toolbox.Seed()
	} else {
		resources = f.resourceDeclarations()
	}
	numbered := make([]toolbox.Resource, 0, len(resources))
	for _, r := range resources {
		if r.Number > 0 {
			numbered = append(numbered, r)
		}
	}
	if len(numbered) == 0 {
		return ""
	}
	sort.SliceStable(numbered, func(i, j int) bool {
		if numbered[i].Number != numbered[j].Number {
			return numbered[i].Number < numbered[j].Number
		}
		return numbered[i].SubNumber < numbered[j].SubNumber
	})
	var out strings.Builder
	out.WriteString("\n\n" + resourceDigestOpen + "\n")
	out.WriteString("Resources directory. Entries describe capabilities and their declared state. Follow the fleet rules and owner authorization. Use the resource tool with the catalog number for details.\n")
	for _, r := range numbered {
		detail := ""
		for _, candidate := range []string{r.How, r.Holder, r.HolderNote, r.Machine} {
			if detail = resourceDigestField(candidate, 92); detail != "" {
				break
			}
		}
		if detail == "" {
			detail = "See resource details"
		}
		fmt.Fprintf(&out, "%s%s %q | %s | %q\n", peertext.Marker, r.NumberAlias(),
			resourceDigestField(r.Name, 62), resourceDigestField(strings.ReplaceAll(r.State, "_", " "), 20), detail)
	}
	out.WriteString(resourceDigestClose)
	return out.String()
}

func resourceDigestField(value string, limit int) string {
	value = promptText(rules.Clean(value))
	if toolbox.SecretShape(value) != "" {
		return "(use resource for details)"
	}
	if rules.Units(value) <= limit {
		return value
	}
	units := 0
	for i, r := range value {
		units++
		if r > 0xffff {
			units++ // supplementary characters take two Windows UTF-16 units
		}
		if units >= limit {
			return strings.TrimSpace(value[:i]) + "…"
		}
	}
	return value
}
