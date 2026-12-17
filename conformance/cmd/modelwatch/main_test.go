package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The real models are fetched over the network; these keep the parsers under
// test offline, since a CI run that silently degrades to "could not fetch"
// would report no drift forever.
const serviceModelJSON = `{
  "metadata": {"serviceId": "Lambda Microvms", "signingName": "lambda"},
  "operations": {
    "RunMicrovm": {
      "name": "RunMicrovm",
      "http": {"method": "POST", "requestUri": "/2025-09-09/microvms", "responseCode": 200},
      "errors": [{"shape": "ValidationException"}, {"shape": "AccessDeniedException"}]
    }
  }
}`

const smithyModelJSON = `{
  "shapes": {
    "com.amazonaws.lambdamicrovms#RunMicrovm": {
      "type": "operation",
      "traits": {"smithy.api#http": {"method": "POST", "uri": "/2025-09-09/microvms", "code": 200}}
    },
    "com.amazonaws.lambdamicrovms#RunMicrovmRequest": {"type": "structure"}
  }
}`

func TestOpsFromServiceModel(t *testing.T) {
	ops, signing, err := opsFromServiceModel([]byte(serviceModelJSON))
	if err != nil {
		t.Fatal(err)
	}
	if signing != "lambda" {
		t.Errorf("signingName: %q", signing)
	}
	op, ok := ops["RunMicrovm"]
	if !ok {
		t.Fatalf("RunMicrovm missing from %v", ops)
	}
	if op.Method != "POST" || op.URI != "/2025-09-09/microvms" || op.ResponseCode != 200 {
		t.Errorf("routing: %+v", op)
	}
	if op.Service != "Lambda Microvms" {
		t.Errorf("service: %q", op.Service)
	}
	// Sorted, so an upstream reordering is not reported as drift.
	if !sameStrings(op.Errors, []string{"AccessDeniedException", "ValidationException"}) {
		t.Errorf("errors not sorted: %v", op.Errors)
	}
}

func TestOpsFromSmithySkipsNonOperations(t *testing.T) {
	ops, err := opsFromSmithy([]byte(smithyModelJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 {
		t.Fatalf("want only the operation shape, got %v", ops)
	}
	op, ok := ops["RunMicrovm"] // namespace stripped
	if !ok {
		t.Fatalf("RunMicrovm missing from %v", ops)
	}
	if op.Method != "POST" || op.URI != "/2025-09-09/microvms" {
		t.Errorf("routing: %+v", op)
	}
}

func TestSameStrings(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []string
		want bool
	}{
		{"equal", []string{"a", "b"}, []string{"a", "b"}, true},
		{"different length", []string{"a"}, []string{"a", "b"}, false},
		{"different member", []string{"a", "c"}, []string{"a", "b"}, false},
		{"both empty", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameStrings(tc.a, tc.b); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFetchReadsLocalPath(t *testing.T) {
	// Local paths keep the watcher usable against a checkout, which is how
	// the offline CI job and any bisect run exercise it.
	dir := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(dir, []byte(serviceModelJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := fetch(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := opsFromServiceModel(raw); err != nil {
		t.Fatal(err)
	}
}

// shapesOf builds the comparable shapes from a small in-test model.
func shapesOf(t *testing.T, shapesJSON string) map[string]shape {
	t.Helper()
	got, err := shapesFromServiceModel([]byte(`{"shapes": ` + shapesJSON + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

const baseShapes = `{
  "Thing": {"type": "structure", "required": ["b", "a"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}}},
  "Arch": {"type": "string", "enum": ["X86_64", "ARM_64"]},
  "String": {"type": "string"}
}`

func TestShapesFromServiceModel(t *testing.T) {
	got := shapesOf(t, baseShapes)
	if len(got) != 2 {
		t.Fatalf("plain strings must be skipped: %v", got)
	}
	if !sameStrings(got["Thing"].Required, []string{"a", "b"}) || got["Thing"].Members["b"] != "Arch" {
		t.Errorf("Thing: %+v", got["Thing"])
	}
	if !sameStrings(got["Arch"].Enum, []string{"ARM_64", "X86_64"}) {
		t.Errorf("Arch: %+v", got["Arch"])
	}
}

func TestDiffShapes(t *testing.T) {
	have := shapesOf(t, baseShapes)
	if d := diffShapes("S", have, shapesOf(t, baseShapes)); len(d) != 0 {
		t.Fatalf("identical models drifted: %v", d)
	}
	for _, tc := range []struct {
		name, model, want string
	}{
		{"member added", `{
  "Thing": {"type": "structure", "required": ["a", "b"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}, "c": {"shape": "String"}}},
  "Arch": {"type": "string", "enum": ["ARM_64", "X86_64"]}}`, "MEMBER-ADDED   S/Thing.c"},
		{"member removed", `{
  "Thing": {"type": "structure", "required": ["a", "b"], "members": {"a": {"shape": "String"}}},
  "Arch": {"type": "string", "enum": ["ARM_64", "X86_64"]}}`, "MEMBER-REMOVED S/Thing.b"},
		{"member retargeted", `{
  "Thing": {"type": "structure", "required": ["a", "b"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Other"}}},
  "Arch": {"type": "string", "enum": ["ARM_64", "X86_64"]}}`, "MEMBER-TYPE    S/Thing.b"},
		{"required changed", `{
  "Thing": {"type": "structure", "required": ["a"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}}},
  "Arch": {"type": "string", "enum": ["ARM_64", "X86_64"]}}`, "REQUIRED       S/Thing"},
		{"enum added", `{
  "Thing": {"type": "structure", "required": ["a", "b"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}}},
  "Arch": {"type": "string", "enum": ["ARM_64", "X86_64", "RISCV"]}}`, "ENUM-ADDED     S/Arch: RISCV"},
		{"enum removed", `{
  "Thing": {"type": "structure", "required": ["a", "b"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}}},
  "Arch": {"type": "string", "enum": ["ARM_64"]}}`, "ENUM-REMOVED   S/Arch: X86_64"},
		{"shape added", `{
  "Thing": {"type": "structure", "required": ["a", "b"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}}},
  "Arch": {"type": "string", "enum": ["ARM_64", "X86_64"]},
  "New": {"type": "structure", "members": {"x": {"shape": "String"}}}}`, "SHAPE-ADDED   S/New"},
		{"shape removed", `{"Thing": {"type": "structure", "required": ["a", "b"],
    "members": {"a": {"shape": "String"}, "b": {"shape": "Arch"}}}}`, "SHAPE-REMOVED S/Arch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := diffShapes("S", have, shapesOf(t, tc.model))
			if len(d) != 1 || !strings.HasPrefix(d[0], tc.want) {
				t.Errorf("want one finding starting %q, got %v", tc.want, d)
			}
		})
	}
}
