// Package conformance embeds the operation inventory, so the emulator's
// health endpoint counts coverage against the same list the conformance
// suite and the model watch use.
package conformance

import (
	_ "embed"
	"encoding/json"
	"sort"
	"sync"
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

// shapeBounds is every shape's min and max, parsed from the inventory once.
var shapeBounds = sync.OnceValue(func() map[string]map[string]struct{ Min, Max *int } {
	var doc struct {
		Shapes map[string]map[string]struct {
			Min *int `json:"min"`
			Max *int `json:"max"`
		} `json:"shapes"`
	}
	if err := json.Unmarshal(inventoryJSON, &doc); err != nil {
		panic("conformance: embedded inventory.json: " + err.Error())
	}
	out := map[string]map[string]struct{ Min, Max *int }{}
	for svc, shapes := range doc.Shapes {
		out[svc] = map[string]struct{ Min, Max *int }{}
		for name, s := range shapes {
			out[svc][name] = struct{ Min, Max *int }{s.Min, s.Max}
		}
	}
	return out
})

// Bounds is the model's min and max for a list or string shape of one service ("Lambda Core"), read from the
// inventory so a limit AWS raises reaches m80 when the inventory is
// refreshed, with no constant to edit. ok is false when the shape is absent
// or has no max; min is 0 when the shape has none.
func Bounds(service, shape string) (min, max int, ok bool) {
	s, found := shapeBounds()[service][shape]
	if !found || s.Max == nil {
		return 0, 0, false
	}
	if s.Min != nil {
		min = *s.Min
	}
	return min, *s.Max, true
}

// Range is Bounds for a limit m80 enforces: the model's min and max for one
// shape, max 0 when the model sets only a min. A shape the inventory does not
// hold, or holds with neither, panics when the package that asks is
// initialised, so a rename in the model fails every test rather than turning
// a check off.
func Range(service, shape string) (min, max int) {
	s, found := shapeBounds()[service][shape]
	if !found || (s.Min == nil && s.Max == nil) {
		panic("conformance: the inventory has no min or max for " + service + "/" + shape)
	}
	if s.Min != nil {
		min = *s.Min
	}
	if s.Max != nil {
		max = *s.Max
	}
	return min, max
}
