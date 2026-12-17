package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The real models are fetched over the network; these fixtures keep the
// watch under test offline.
const microvmsModel = `{
  "metadata": {"serviceId": "Lambda Microvms", "signingName": "lambda"},
  "operations": {
    "RunMicrovm": {
      "name": "RunMicrovm",
      "http": {"method": "POST", "requestUri": "/2025-09-09/microvms", "responseCode": 200},
      "errors": [{"shape": "ValidationException"}, {"shape": "ConflictException"}]
    },
    "ListMicrovms": {
      "name": "ListMicrovms",
      "http": {"method": "GET", "requestUri": "/2025-09-09/microvms", "responseCode": 200}
    }
  },
  "shapes": {
    "RunMicrovmRequest": {"type": "structure", "required": ["imageIdentifier", "chipset"],
      "members": {"imageIdentifier": {"shape": "String"}, "chipset": {"shape": "Chipset"},
        "environment": {"shape": "EnvironmentVariableMap", "locationName": "environmentVariables"},
        "clientToken": {"shape": "String", "idempotencyToken": true}}},
    "ListMicrovmsRequest": {"type": "structure",
      "members": {"maxResults": {"shape": "Integer", "location": "querystring", "locationName": "maxResults"}}},
    "Chipset": {"type": "string", "enum": ["GRAVITON"]},
    "EnvironmentVariableMap": {"type": "map", "key": {"shape": "String"}, "value": {"shape": "Secret"}, "max": 50, "min": 0},
    "Secret": {"type": "string", "sensitive": true, "pattern": "[^\\n]*"},
    "ConflictException": {"type": "structure", "members": {"message": {"shape": "String"}},
      "error": {"httpStatusCode": 409, "senderFault": true}, "exception": true,
      "retryable": {"throttling": false}},
    "String": {"type": "string"},
    "Integer": {"type": "integer"}
  }
}`

const coreModel = `{
  "metadata": {"serviceId": "Lambda Core", "signingName": "lambda"},
  "operations": {
    "GetNetworkConnector": {
      "http": {"method": "GET", "requestUri": "/2026-04-04/network-connectors/{Identifier}", "responseCode": 200}
    },
    "FrobnicateConnector": {
      "http": {"method": "POST", "requestUri": "/2026-04-04/frob", "responseCode": 200}
    }
  },
  "shapes": {
    "NetworkConnectorSecurityGroupIds": {"type": "list", "member": {"shape": "String"}, "max": 5, "min": 1},
    "String": {"type": "string"}
  }
}`

func TestParseServiceModel(t *testing.T) {
	m, err := parseServiceModel([]byte(microvmsModel))
	if err != nil {
		t.Fatal(err)
	}
	if m.ServiceID != "Lambda Microvms" || m.SigningName != "lambda" {
		t.Errorf("metadata: %q %q", m.ServiceID, m.SigningName)
	}
	op := m.Operations["RunMicrovm"]
	if op.Method != "POST" || op.URI != "/2025-09-09/microvms" || op.ResponseCode != 200 {
		t.Errorf("routing: %+v", op)
	}
	// Sorted, so an upstream reordering is not reported as drift.
	if !reflect.DeepEqual(op.Errors, []string{"ConflictException", "ValidationException"}) {
		t.Errorf("errors: %v", op.Errors)
	}
	if _, ok := m.Shapes["String"]; ok {
		t.Error("a bare string carries nothing to compare and must be skipped")
	}
	env := m.Shapes["EnvironmentVariableMap"]
	if env.Max != "50" || env.Min != "0" || env.Key != "String" || env.Value != "Secret" {
		t.Errorf("map: %+v", env)
	}
	if s := m.Shapes["Secret"]; !s.Sensitive || s.Pattern != `[^\n]*` {
		t.Errorf("Secret: %+v", s)
	}
	if c := m.Shapes["ConflictException"]; c.Retryable != "retryable" || c.HTTPStatus != 409 || c.Fault {
		t.Errorf("ConflictException: %+v", c)
	}
	if l := m.Shapes["ListMicrovmsRequest"].Locations["maxResults"]; l != "querystring maxResults" {
		t.Errorf("location: %q", l)
	}
	if r := m.Shapes["RunMicrovmRequest"].Required; !reflect.DeepEqual(r, []string{"chipset", "imageIdentifier"}) {
		t.Errorf("required: %v", r)
	}
	if l := m.Shapes["RunMicrovmRequest"].Locations["environment"]; l != "body environmentVariables" {
		t.Errorf("body location: %q", l)
	}
	if l, ok := m.Shapes["RunMicrovmRequest"].Locations["chipset"]; ok {
		t.Errorf("a body member under its own name has a location: %q", l)
	}
	if i := m.Shapes["RunMicrovmRequest"].IdempotencyTokens; !reflect.DeepEqual(i, []string{"clientToken"}) {
		t.Errorf("idempotency tokens: %v", i)
	}
}

func TestParseRefusesSomethingElse(t *testing.T) {
	if _, err := parseServiceModel([]byte(`{"smithy": "2.0", "shapes": {}}`)); err == nil {
		t.Error("a document with no service metadata parsed as a model")
	}
}

func TestFlattenRoundTrip(t *testing.T) {
	m, err := parseServiceModel([]byte(microvmsModel))
	if err != nil {
		t.Fatal(err)
	}
	f := flatten(m.Operations, map[string]map[string]shape{m.ServiceID: m.Shapes})
	ops, shapes, err := unflatten(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != len(m.Operations) {
		t.Fatalf("%d ops back, want %d", len(ops), len(m.Operations))
	}
	for _, o := range ops {
		if !reflect.DeepEqual(o, m.Operations[o.Operation]) {
			t.Errorf("op %s: %+v, want %+v", o.Operation, o, m.Operations[o.Operation])
		}
	}
	if !reflect.DeepEqual(shapes[m.ServiceID], m.Shapes) {
		t.Errorf("shapes changed in the round trip:\n%+v\n%+v", shapes[m.ServiceID], m.Shapes)
	}
}

func TestDiffKinds(t *testing.T) {
	have := facts{
		"op A":      {"route": "GET /a", "error X": ""},
		"op Gone":   {"route": "GET /g"},
		"shape S/T": {"max": "5", "enum OLD": ""},
	}
	up := facts{
		"op A":      {"route": "PUT /a", "error Y": ""},
		"op New":    {"route": "GET /n"},
		"shape S/T": {"max": "16", "enum OLD": "", "enum NEW": ""},
	}
	var got []string
	for _, f := range diff(have, up) {
		got = append(got, f.Line)
	}
	want := []string{
		"ADDED op A error Y",
		"ADDED op New",
		"ADDED shape S/T enum NEW",
		"CHANGED op A route: GET /a -> PUT /a",
		"CHANGED shape S/T max: 5 -> 16",
		"REMOVED op A error X",
		"REMOVED op Gone",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if d := diff(have, have); len(d) != 0 {
		t.Errorf("identical facts drifted: %v", d)
	}
}

// workspace writes the fixture models, an empty accepted list and an
// inventory generated from the models, and returns the paths.
type workspace struct {
	dir, microvms, core, inventory, accepted string
}

func newWorkspace(t *testing.T) workspace {
	t.Helper()
	dir := t.TempDir()
	ws := workspace{
		dir:       dir,
		microvms:  filepath.Join(dir, "microvms.json"),
		core:      filepath.Join(dir, "core.json"),
		inventory: filepath.Join(dir, "inventory.json"),
		accepted:  filepath.Join(dir, "accepted.json"),
	}
	ws.write(t, ws.microvms, microvmsModel)
	ws.write(t, ws.core, coreModel)
	ws.write(t, ws.inventory, `{"signingName": "lambda", "operations": []}`)
	ws.accept(t, nil)
	if code, out := ws.run(t, "-update"); code != 1 {
		// FrobnicateConnector is in the model and has no route in m80,
		// so a fresh inventory still reports it.
		t.Fatalf("bootstrap exit %d:\n%s", code, out)
	}
	return ws
}

func (ws workspace) write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// accept writes the accepted list: issue number to finding lines.
func (ws workspace) accept(t *testing.T, byIssue map[int][]string) {
	t.Helper()
	l := acceptedList{}
	for n, f := range byIssue {
		l.Issues = append(l.Issues, acceptedIssue{Issue: n, Title: "issue title", Findings: f})
	}
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	ws.write(t, ws.accepted, string(raw))
}

func (ws workspace) run(t *testing.T, extra ...string) (int, string) {
	t.Helper()
	args := append([]string{
		"-microvms-model", ws.microvms, "-core-model", ws.core,
		"-inventory", ws.inventory, "-accepted", ws.accepted,
	}, extra...)
	var out, errs bytes.Buffer
	code := run(args, &out, &errs)
	return code, out.String() + errs.String()
}

const unroutedFrob = "UNROUTED op FrobnicateConnector"

// The issue's own test: a model with a changed max and a new enum value
// produces both findings.
func TestWatchReportsChangedMaxAndNewEnumValue(t *testing.T) {
	ws := newWorkspace(t)
	ws.accept(t, map[int][]string{1: {unroutedFrob}})
	if code, out := ws.run(t); code != 0 {
		t.Fatalf("unchanged model: exit %d\n%s", code, out)
	}

	changed := strings.Replace(microvmsModel, `"max": 50`, `"max": 100`, 1)
	changed = strings.Replace(changed, `"enum": ["GRAVITON"]`, `"enum": ["GRAVITON", "INTEL"]`, 1)
	ws.write(t, ws.microvms, changed)

	code, out := ws.run(t)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	for _, want := range []string{
		"CHANGED shape Lambda Microvms/EnvironmentVariableMap max: 50 -> 100",
		"ADDED shape Lambda Microvms/Chipset enum INTEL",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

// A member that stops being an idempotency token changes what a client sends
// on a retry, and a body member's wire name is the JSON key m80 must read.
// The watch reports both.
func TestWatchReportsIdempotencyAndBodyWireName(t *testing.T) {
	for name, tc := range map[string]struct{ from, to, want string }{
		"idempotency token dropped": {
			`"clientToken": {"shape": "String", "idempotencyToken": true}`,
			`"clientToken": {"shape": "String"}`,
			"REMOVED shape Lambda Microvms/RunMicrovmRequest idempotencyToken clientToken",
		},
		"idempotency token added": {
			`"chipset": {"shape": "Chipset"}`,
			`"chipset": {"shape": "Chipset", "idempotencyToken": true}`,
			"ADDED shape Lambda Microvms/RunMicrovmRequest idempotencyToken chipset",
		},
		"body wire name changed": {
			`"locationName": "environmentVariables"`,
			`"locationName": "environment"`,
			"CHANGED shape Lambda Microvms/RunMicrovmRequest location environment: body environmentVariables -> body environment",
		},
		"body wire name added": {
			`"chipset": {"shape": "Chipset"}`,
			`"chipset": {"shape": "Chipset", "locationName": "Chipset"}`,
			"ADDED shape Lambda Microvms/RunMicrovmRequest location chipset: body Chipset",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := newWorkspace(t)
			ws.accept(t, map[int][]string{1: {unroutedFrob}})
			changed := strings.Replace(microvmsModel, tc.from, tc.to, 1)
			if changed == microvmsModel {
				t.Fatalf("fixture has no %s", tc.from)
			}
			ws.write(t, ws.microvms, changed)
			code, out := ws.run(t)
			if code != 1 || !strings.Contains(out, "not accepted: 1") || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want 1 with %q:\n%s", code, tc.want, out)
			}
		})
	}
}

func TestAcceptedFindingsPassAndUpdateKeepsThem(t *testing.T) {
	ws := newWorkspace(t)
	changed := strings.Replace(microvmsModel, `"max": 50`, `"max": 100`, 1)
	changed = strings.Replace(changed, `"enum": ["GRAVITON"]`, `"enum": ["GRAVITON", "INTEL"]`, 1)
	ws.write(t, ws.microvms, changed)
	maxLine := "CHANGED shape Lambda Microvms/EnvironmentVariableMap max: 50 -> 100"
	ws.accept(t, map[int][]string{112: {maxLine}, 119: {unroutedFrob}})

	// -update takes the enum value, which nothing holds, and keeps the
	// accepted limit at m80's value.
	code, out := ws.run(t, "-update")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, want := range []string{
		"accepted list: 2 entries across 2 issues",
		"#112 issue title: 1 accepted\n  " + maxLine,
		"#119 issue title: 1 accepted\n  " + unroutedFrob,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	raw, err := os.ReadFile(ws.inventory)
	if err != nil {
		t.Fatal(err)
	}
	var inv inventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatal(err)
	}
	if got := inv.Shapes["Lambda Microvms"]["EnvironmentVariableMap"].Max; got != "50" {
		t.Errorf("accepted max rewritten to %s", got)
	}
	if got := inv.Shapes["Lambda Microvms"]["Chipset"].Enum; !reflect.DeepEqual(got, []string{"GRAVITON", "INTEL"}) {
		t.Errorf("enum not updated: %v", got)
	}

	// The issue lands: its block goes, -update copies the limit, and the
	// watch is clean.
	ws.accept(t, map[int][]string{119: {unroutedFrob}})
	if code, out := ws.run(t, "-update"); code != 0 {
		t.Fatalf("after the fix: exit %d\n%s", code, out)
	}
	if code, out := ws.run(t); code != 0 || !strings.Contains(out, "1 finding(s), all accepted") {
		t.Errorf("after the fix: exit %d\n%s", code, out)
	}
}

func TestStaleAcceptedEntryFails(t *testing.T) {
	ws := newWorkspace(t)
	ws.accept(t, map[int][]string{1: {unroutedFrob, "ADDED op Nothing"}})
	code, out := ws.run(t)
	if code != 1 || !strings.Contains(out, "stale: 1") || !strings.Contains(out, "#1  ADDED op Nothing") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestUnacceptedFindingFails(t *testing.T) {
	ws := newWorkspace(t)
	code, out := ws.run(t)
	if code != 1 || !strings.Contains(out, "not accepted: 1") || !strings.Contains(out, unroutedFrob) {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestDuplicateAcceptedLineIsAnError(t *testing.T) {
	ws := newWorkspace(t)
	ws.accept(t, map[int][]string{1: {unroutedFrob}, 2: {unroutedFrob}})
	if code, out := ws.run(t); code != 2 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// A model that cannot be fetched stops the run with 2, which the workflow
// treats as a failed job, never as "no drift".
func TestFetchFailureExits2(t *testing.T) {
	ws := newWorkspace(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer srv.Close()

	for name, args := range map[string][]string{
		"missing file": {"-core-model", filepath.Join(ws.dir, "absent.json")},
		"HTTP 404":     {"-microvms-model", srv.URL + "/service-2.json"},
	} {
		t.Run(name, func(t *testing.T) {
			full := []string{"-microvms-model", ws.microvms, "-core-model", ws.core,
				"-inventory", ws.inventory, "-accepted", ws.accepted}
			full = append(full, args...)
			var out, errs bytes.Buffer
			if code := run(full, &out, &errs); code != 2 {
				t.Errorf("exit %d\n%s%s", code, out.String(), errs.String())
			}
		})
	}
}

// The committed inventory and accepted list parse, and every accepted entry
// names a filed issue and a finding line the watch can print.
func TestCommittedFilesAgree(t *testing.T) {
	root := filepath.Join("..", "..")
	l, byLine, err := loadAccepted(filepath.Join(root, "accepted-drift.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(byLine) == 0 || len(l.Issues) == 0 {
		t.Skip("nothing accepted")
	}
	raw, err := os.ReadFile(filepath.Join(root, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv inventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatal(err)
	}
	if _, _, err := unflatten(flatten(map[string]inventoryOp{}, inv.Shapes)); err != nil {
		t.Errorf("inventory shapes: %v", err)
	}
	for line := range byLine {
		kind, _, _ := strings.Cut(line, " ")
		switch kind {
		case "ADDED", "REMOVED", "CHANGED", "UNROUTED":
		default:
			t.Errorf("accepted line %q is not a finding the watch prints", line)
		}
	}
}
