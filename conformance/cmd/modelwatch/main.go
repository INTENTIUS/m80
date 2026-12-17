// Command modelwatch checks conformance/inventory.json against AWS's own
// service models and reports every difference.
//
// The sources are botocore's service-2 models for Lambda Microvms and Lambda
// Core. botocore is generated from the same models AWS publishes in
// aws/api-models-aws, in the form this command reads. The comparison covers
// operations, routes, response codes, error lists, shapes, members, member
// locations and wire names (body ones included), required members,
// idempotency tokens, enum values and the constraint traits (min, max,
// pattern, sensitive, retryable, error status). It also lists inventory
// operations that m80 does not route.
//
// The inventory equals the models except for the findings on
// conformance/accepted-drift.json, where it keeps m80's value until the issue
// that owns the finding fixes it. Exit status: 0 when every finding is
// accepted, 1 when one is not or an accepted entry no longer matches
// anything, 2 when a model cannot be fetched or parsed.
//
// -update rewrites the inventory from the models, leaving accepted findings
// at m80's value, then reports as usual.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/intentius/m80/internal/api"
)

const botocore = "https://raw.githubusercontent.com/boto/botocore/develop/botocore/data/"

type inventory struct {
	Generated   string            `json:"generated"`
	Sources     map[string]string `json:"sources,omitempty"`
	SigningName string            `json:"signingName"`
	Operations  []inventoryOp     `json:"operations"`
	// Shapes is keyed by service id, then shape name.
	Shapes map[string]map[string]shape `json:"shapes,omitempty"`
}

func fetch(src string) ([]byte, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return os.ReadFile(src)
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(src)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", src, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the whole command, returning its exit status.
func run(args []string, w, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "modelwatch: "+format+"\n", a...)
		return 2
	}
	fs := flag.NewFlagSet("modelwatch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	microvmsSrc := fs.String("microvms-model", botocore+"lambda-microvms/2025-09-09/service-2.json",
		"Lambda Microvms service-2 model (URL or path)")
	coreSrc := fs.String("core-model", botocore+"lambda-core/2026-04-30/service-2.json",
		"Lambda Core service-2 model (URL or path)")
	invPath := fs.String("inventory", "conformance/inventory.json", "committed inventory to check")
	acceptedPath := fs.String("accepted", "conformance/accepted-drift.json", "accepted findings, each with the issue that fixes it")
	update := fs.Bool("update", false, "rewrite the inventory from the models, keeping m80's value for accepted findings")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	raw, err := os.ReadFile(*invPath)
	if err != nil {
		return fail("inventory: %v", err)
	}
	var inv inventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		return fail("inventory: %v", err)
	}
	accepted, byLine, err := loadAccepted(*acceptedPath)
	if err != nil {
		return fail("accepted list %s: %v", *acceptedPath, err)
	}

	// Fetch both models before comparing anything: a missing model must
	// stop the run, never read as "no drift".
	upOps := map[string]inventoryOp{}
	upShapes := map[string]map[string]shape{}
	sources := map[string]string{}
	var signing []string
	for _, src := range []string{*microvmsSrc, *coreSrc} {
		body, err := fetch(src)
		if err != nil {
			return fail("fetch: %v", err)
		}
		m, err := parseServiceModel(body)
		if err != nil {
			return fail("parse %s: %v", src, err)
		}
		for k, v := range m.Operations {
			upOps[k] = v
		}
		upShapes[m.ServiceID] = m.Shapes
		sources[m.ServiceID] = src
		signing = append(signing, m.SigningName)
		fmt.Fprintf(w, "model %-16s %2d operations, %3d shapes  %s\n", m.ServiceID, len(m.Operations), len(m.Shapes), src)
	}
	up := flatten(upOps, upShapes)

	have := map[string]inventoryOp{}
	for _, o := range inv.Operations {
		have[o.Operation] = o
	}
	haveFacts := flatten(have, inv.Shapes)

	var findings []finding
	for _, s := range signing {
		if s != inv.SigningName {
			findings = append(findings, finding{Line: fmt.Sprintf("CHANGED signingName: %s -> %s", inv.SigningName, s)})
		}
	}
	findings = append(findings, diff(haveFacts, up)...)

	if *update {
		next := copyFacts(haveFacts)
		applied := 0
		for _, f := range findings {
			if _, ok := byLine[f.Line]; ok || !f.update {
				continue
			}
			f.apply(next, up)
			applied++
		}
		ops, shapes, err := unflatten(next)
		if err != nil {
			return fail("update: %v", err)
		}
		inv.Operations, inv.Shapes, inv.Sources = ops, shapes, sources
		if len(signing) > 0 {
			inv.SigningName = signing[0]
		}
		inv.Generated = time.Now().UTC().Format("2006-01-02") +
			" from sources; findings on conformance/accepted-drift.json keep m80's value"
		out, err := json.MarshalIndent(inv, "", "  ")
		if err != nil {
			return fail("update: %v", err)
		}
		if err := os.WriteFile(*invPath, append(out, '\n'), 0o644); err != nil {
			return fail("update: %v", err)
		}
		fmt.Fprintf(w, "updated %s: %d finding(s) copied from the models\n", *invPath, applied)
		haveFacts = next
		findings = diff(haveFacts, up)
		have = map[string]inventoryOp{}
		for _, o := range ops {
			have[o.Operation] = o
		}
	}

	routed := map[string]bool{}
	for _, r := range api.Routes {
		routed[r.Operation] = true
	}
	findings = append(findings, unrouted(haveFacts, routed)...)

	return report(w, len(have), len(routed), *acceptedPath, accepted, byLine, findings)
}

// report prints the accepted findings grouped by issue, then anything that
// fails the run, and returns the exit status.
func report(w io.Writer, invOps, routedOps int, path string, l acceptedList, byLine map[string]int, findings []finding) int {
	seen := map[string]bool{}
	var open []string
	for _, f := range findings {
		if _, ok := byLine[f.Line]; ok {
			seen[f.Line] = true
		} else {
			open = append(open, f.Line)
		}
	}
	fmt.Fprintf(w, "inventory: %d operations, %d routed by m80\n", invOps, routedOps)
	fmt.Fprintf(w, "accepted list: %d entries across %d issues (%s)\n", len(byLine), len(l.Issues), path)

	issues := append([]acceptedIssue(nil), l.Issues...)
	sort.Slice(issues, func(i, j int) bool { return issues[i].Issue < issues[j].Issue })
	var stale []string
	for _, is := range issues {
		fmt.Fprintf(w, "\n#%d %s: %d accepted\n", is.Issue, is.Title, len(is.Findings))
		for _, f := range is.Findings {
			if seen[f] {
				fmt.Fprintf(w, "  %s\n", f)
			} else {
				stale = append(stale, fmt.Sprintf("#%d  %s", is.Issue, f))
			}
		}
	}

	status := 0
	if len(open) > 0 {
		status = 1
		fmt.Fprintf(w, "\nnot accepted: %d finding(s). Fix them, or add each to the accepted list under the issue that will.\n", len(open))
		for _, f := range open {
			fmt.Fprintf(w, "  %s\n", f)
		}
	}
	if len(stale) > 0 {
		status = 1
		fmt.Fprintf(w, "\nstale: %d accepted entr(ies) match no finding. Delete them from %s.\n", len(stale), path)
		for _, f := range stale {
			fmt.Fprintf(w, "  %s\n", f)
		}
	}
	if status == 0 {
		fmt.Fprintf(w, "\n%d finding(s), all accepted\n", len(findings))
	}
	return status
}
