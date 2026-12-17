// Package conformance embeds the operation inventory, so the emulator's
// health endpoint counts coverage against the same list the conformance
// suite and the model watch use.
package conformance

import (
	_ "embed"
	"encoding/json"
	"sort"
)

//go:embed inventory.json
var inventoryJSON []byte

// Operations lists every operation in the inventory, sorted. The inventory
// holds every operation AWS's models define for both services, including
// the ones m80 does not serve.
func Operations() []string {
	var doc struct {
		Operations []struct {
			Operation string `json:"operation"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(inventoryJSON, &doc); err != nil {
		// The file is embedded at build time and parsed by tests, so this
		// is a build that should never have been made.
		panic("conformance: embedded inventory.json: " + err.Error())
	}
	out := make([]string, 0, len(doc.Operations))
	for _, o := range doc.Operations {
		out = append(out, o.Operation)
	}
	sort.Strings(out)
	return out
}

// Bounds is the model's min and max for a list or string shape of one service ("Lambda Core"), read from the
// inventory so a limit AWS raises reaches m80 when the inventory is
// refreshed, with no constant to edit. ok is false when the shape is absent
// or has no max; min is 0 when the shape has none.
func Bounds(service, shape string) (min, max int, ok bool) {
	var doc struct {
		Shapes map[string]map[string]struct {
			Min *int `json:"min"`
			Max *int `json:"max"`
		} `json:"shapes"`
	}
	if err := json.Unmarshal(inventoryJSON, &doc); err != nil {
		panic("conformance: embedded inventory.json: " + err.Error())
	}
	s, found := doc.Shapes[service][shape]
	if !found || s.Max == nil {
		return 0, 0, false
	}
	if s.Min != nil {
		min = *s.Min
	}
	return min, *s.Max, true
}
