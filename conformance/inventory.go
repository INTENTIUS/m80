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
