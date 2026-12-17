package main

import (
	"fmt"
	"sort"
	"strings"
)

// finding is one difference, named by a single line such as
//
//	CHANGED shape Lambda Core/NetworkConnectorSecurityGroupIds max: 5 -> 16
//	ADDED shape Lambda Microvms/Chipset enum INTEL
//	ADDED op ListNetworkConnectorVersions
//	UNROUTED op ListNetworkConnectorVersions
//
// The line is what the accepted list quotes, so it carries the old and new
// values: if AWS moves a limit again, the finding changes and fails rather
// than hiding behind the entry that accepted the first move.
type finding struct {
	Line   string
	entity string
	attr   string // empty for a whole entity
	// update says whether -update can copy the model's side into the
	// inventory. UNROUTED findings are about m80, not the model.
	update bool
}

// diff compares the inventory's facts with the model's.
func diff(have, up facts) []finding {
	var out []finding
	for _, e := range sortedEntities(up) {
		h, ok := have[e]
		if !ok {
			out = append(out, finding{Line: "ADDED " + e, entity: e, update: true})
			continue
		}
		u := up[e]
		for _, a := range sortedAttrs(u) {
			hv, ok := h[a]
			switch {
			case !ok:
				out = append(out, finding{Line: "ADDED " + e + " " + a + valueSuffix(u[a]), entity: e, attr: a, update: true})
			case hv != u[a]:
				out = append(out, finding{Line: fmt.Sprintf("CHANGED %s %s: %s -> %s", e, a, hv, u[a]), entity: e, attr: a, update: true})
			}
		}
		for _, a := range sortedAttrs(h) {
			if _, ok := u[a]; !ok {
				out = append(out, finding{Line: "REMOVED " + e + " " + a + valueSuffix(h[a]), entity: e, attr: a, update: true})
			}
		}
	}
	for _, e := range sortedEntities(have) {
		if _, ok := up[e]; !ok {
			out = append(out, finding{Line: "REMOVED " + e, entity: e, update: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

func valueSuffix(v string) string {
	if v == "" {
		return ""
	}
	return ": " + v
}

// unrouted reports inventory operations m80 has no route for. The inventory
// holds every operation the models define; m80's route table holds what it
// serves.
func unrouted(inv facts, routed map[string]bool) []finding {
	var out []finding
	for _, e := range sortedEntities(inv) {
		name, ok := strings.CutPrefix(e, "op ")
		if ok && !routed[name] {
			out = append(out, finding{Line: "UNROUTED " + e, entity: e})
		}
	}
	return out
}

// apply copies the model's side of one finding into dst.
func (f finding) apply(dst, up facts) {
	if !f.update {
		return
	}
	if f.attr == "" {
		if attrs, ok := up[f.entity]; ok {
			dst[f.entity] = copyAttrs(attrs)
		} else {
			delete(dst, f.entity)
		}
		return
	}
	if v, ok := up[f.entity][f.attr]; ok {
		dst[f.entity][f.attr] = v
	} else {
		delete(dst[f.entity], f.attr)
	}
}

func copyAttrs(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copyFacts(in facts) facts {
	out := make(facts, len(in))
	for e, a := range in {
		out[e] = copyAttrs(a)
	}
	return out
}

func sortedEntities(f facts) []string {
	out := make([]string, 0, len(f))
	for e := range f {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

func sortedAttrs(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
