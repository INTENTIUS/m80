package vms

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/intentius/m80/internal/connectors"
)

func (h *harness) runWith(t *testing.T, body map[string]any) (int, map[string]any) {
	t.Helper()
	if _, ok := body["imageIdentifier"]; !ok {
		body["imageIdentifier"] = imgArn
	}
	rec, doc := h.do("POST", "/2025-09-09/microvms", body)
	return rec.Code, doc
}

func wantValidation(t *testing.T, code int, doc map[string]any, want string) {
	t.Helper()
	if code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400 (%v)", code, doc)
	}
	if msg, _ := doc["message"].(string); msg != want {
		t.Errorf("message\n got %q\nwant %q", msg, want)
	}
}

// #99: a version the image does not have was answered 200 with the latest.
func TestRunRefusesAVersionTheImageDoesNotHave(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	code, doc := h.runWith(t, map[string]any{"imageVersion": "9.9"})
	if code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 (%v)", code, doc)
	}
	want := "MicroVMImage not found for MicroVMImage: " + imgArn + ", Version: 9.9"
	if doc["message"] != want {
		t.Errorf("message %q, want %q", doc["message"], want)
	}
	if len(h.svc.List(region)) != 0 {
		t.Error("a refused run left a VM behind")
	}
}

// The version KubeMicroVM's operator resolves is the latest built one, and
// that has to keep working with any resolver.
func TestRunAcceptsTheLatestVersionByName(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	code, doc := h.runWith(t, map[string]any{"imageVersion": "1.0"})
	if code != http.StatusOK || doc["imageVersion"] != "1.0" {
		t.Fatalf("status %d imageVersion %v", code, doc["imageVersion"])
	}
}

func TestRunHonoursAnOlderVersion(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true, older: map[string]bool{"0.9": true}})
	code, doc := h.runWith(t, map[string]any{"imageVersion": "0.9"})
	if code != http.StatusOK || doc["imageVersion"] != "0.9" {
		t.Fatalf("status %d imageVersion %v, want 200 and 0.9", code, doc["imageVersion"])
	}
	if code, _ := h.runWith(t, map[string]any{"imageVersion": "0.8"}); code != http.StatusNotFound {
		t.Errorf("unknown version: status %d, want 404", code)
	}
}

// A missing image still answers the recorded message, version or not.
func TestRunMissingImageWithAVersionKeepsTheRecordedMessage(t *testing.T) {
	h := newHarness(t, stubImages{runnable: false})
	code, doc := h.runWith(t, map[string]any{"imageVersion": "1.0"})
	if code != http.StatusNotFound || doc["message"] != "No active version found for MicroVM image "+imgArn {
		t.Errorf("status %d message %v", code, doc["message"])
	}
}

func TestMaximumDurationIsEchoedAndEnforced(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	code, doc := h.runWith(t, map[string]any{"maximumDurationInSeconds": 60})
	if code != http.StatusOK {
		t.Fatalf("status %d (%v)", code, doc)
	}
	if doc["maximumDurationInSeconds"] != float64(60) {
		t.Errorf("maximumDurationInSeconds %v, want 60", doc["maximumDurationInSeconds"])
	}
	id := doc["microvmId"].(string)
	h.clk.Advance(hop)
	h.clk.Advance(58 * time.Second)
	if got := h.state(t, id); got != StateRunning {
		t.Fatalf("state %v short of the cap, want RUNNING", got)
	}
	h.clk.Advance(time.Second + hop)
	if got := h.state(t, id); got != StateTerminated {
		t.Errorf("state %v past a 60-second cap, want TERMINATED", got)
	}

	// Absent is the recorded eight hours.
	_, doc = h.runWith(t, map[string]any{})
	if doc["maximumDurationInSeconds"] != float64(MaximumDurationSeconds) {
		t.Errorf("default maximumDurationInSeconds %v", doc["maximumDurationInSeconds"])
	}
}

// Every range, length and pattern below is a trait on the model's shapes.
func TestRunValidatesTheModelsConstraints(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	cases := []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"idlePolicy": map[string]any{"autoResumeEnabled": true, "maxIdleDurationSeconds": -5, "suspendedDurationSeconds": 1800}},
			"1 validation error detected: Value -5 at 'idlePolicy.maxIdleDurationSeconds' failed to satisfy constraint: Member must have value greater than or equal to 60"},
		{map[string]any{"idlePolicy": map[string]any{"autoResumeEnabled": true, "maxIdleDurationSeconds": 900, "suspendedDurationSeconds": -1}},
			"1 validation error detected: Value -1 at 'idlePolicy.suspendedDurationSeconds' failed to satisfy constraint: Member must have value greater than or equal to 0"},
		{map[string]any{"maximumDurationInSeconds": 0},
			"1 validation error detected: Value 0 at 'maximumDurationInSeconds' failed to satisfy constraint: Member must have value greater than or equal to 1"},
		{map[string]any{"maximumDurationInSeconds": 28801},
			"1 validation error detected: Value 28801 at 'maximumDurationInSeconds' failed to satisfy constraint: Member must have value less than or equal to 28800"},
		{map[string]any{"executionRoleArn": "arn:aws:iam::123:role/x"},
			"1 validation error detected: Value 'arn:aws:iam::123:role/x' at 'executionRoleArn' failed to satisfy constraint: Member must satisfy regular expression pattern: " + rolePattern},
		{map[string]any{"imageVersion": ""},
			"1 validation error detected: Value '' at 'imageVersion' failed to satisfy constraint: Member must have length greater than or equal to 1"},
		{map[string]any{"runHookPayload": strings.Repeat("x", 4097)},
			"1 validation error detected: Value at 'runHookPayload' failed to satisfy constraint: Member must have length less than or equal to 4096"},
		{map[string]any{"clientToken": strings.Repeat("t", 129)},
			"1 validation error detected: Value '" + strings.Repeat("t", 129) + "' at 'clientToken' failed to satisfy constraint: Member must have length less than or equal to 128"},
		{map[string]any{"maximumDurationInSeconds": 0, "idlePolicy": map[string]any{"autoResumeEnabled": true, "maxIdleDurationSeconds": 30}},
			"3 validation errors detected: " +
				"Value null at 'idlePolicy.suspendedDurationSeconds' failed to satisfy constraint: Member must not be null; " +
				"Value 30 at 'idlePolicy.maxIdleDurationSeconds' failed to satisfy constraint: Member must have value greater than or equal to 60; " +
				"Value 0 at 'maximumDurationInSeconds' failed to satisfy constraint: Member must have value greater than or equal to 1"},
	}
	for _, c := range cases {
		code, doc := h.runWith(t, c.body)
		wantValidation(t, code, doc, c.want)
	}
	if n := len(h.svc.List(region)); n != 0 {
		t.Errorf("%d VMs left behind by refused runs", n)
	}
}

// What KubeMicroVM's operator sends, with every member it can set.
func TestRunTakesWhatTheOperatorSends(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	role := "arn:aws:iam::123456789012:role/microvm-exec"
	ingress := "arn:aws:lambda:us-east-1:aws:network-connector:aws-network-connector:ALL_INGRESS"
	egress := "arn:aws:lambda:us-east-1:aws:network-connector:aws-network-connector:INTERNET_EGRESS"
	code, doc := h.runWith(t, map[string]any{
		"imageVersion":             "1.0",
		"executionRoleArn":         role,
		"runHookPayload":           `{"session":"abc"}`,
		"maximumDurationInSeconds": 3600,
		"ingressNetworkConnectors": []string{ingress},
		"egressNetworkConnectors":  []string{egress},
		"idlePolicy":               map[string]any{"autoResumeEnabled": true, "maxIdleDurationSeconds": 900, "suspendedDurationSeconds": 1800},
		"clientToken":              "4a1c8e1e-0000-4000-8000-000000000001",
		"logging":                  map[string]any{"disabled": map[string]any{}},
	})
	if code != http.StatusOK {
		t.Fatalf("status %d (%v)", code, doc)
	}
	if doc["executionRoleArn"] != role {
		t.Errorf("executionRoleArn %v", doc["executionRoleArn"])
	}
	if doc["maximumDurationInSeconds"] != float64(3600) {
		t.Errorf("maximumDurationInSeconds %v", doc["maximumDurationInSeconds"])
	}
	if got := doc["ingressNetworkConnectors"].([]any); len(got) != 1 || got[0] != ingress {
		t.Errorf("ingressNetworkConnectors %v", got)
	}
	if got := doc["egressNetworkConnectors"].([]any); len(got) != 1 || got[0] != egress {
		t.Errorf("egressNetworkConnectors %v", got)
	}
	if _, present := doc["kmsKeyIdentifier"]; present {
		t.Error("kmsKeyIdentifier on a VM run without one")
	}
	if _, present := doc["runHookPayload"]; present {
		t.Error("runHookPayload is not a response member")
	}
	vm := h.svc.Snapshot(h.vm(t, doc["microvmId"].(string)))
	if vm.RunHookPayload == nil || *vm.RunHookPayload != `{"session":"abc"}` {
		t.Errorf("runHookPayload not kept: %v", vm.RunHookPayload)
	}
}

func TestKmsKeyIsEchoedWhenGiven(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	key := "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab"
	_, doc := h.runWith(t, map[string]any{"kmsKeyIdentifier": key})
	if doc["kmsKeyIdentifier"] != key {
		t.Errorf("kmsKeyIdentifier %v", doc["kmsKeyIdentifier"])
	}
}

// The model's idempotency token: a retry gets the first VM, not a second.
func TestClientTokenReplaysTheFirstRun(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	_, first := h.runWith(t, map[string]any{"clientToken": "retry-me"})
	code, again := h.runWith(t, map[string]any{"clientToken": "retry-me"})
	if code != http.StatusOK || again["microvmId"] != first["microvmId"] {
		t.Errorf("retry: status %d id %v, want 200 and %v", code, again["microvmId"], first["microvmId"])
	}
	_, other := h.runWith(t, map[string]any{"clientToken": "another"})
	if other["microvmId"] == first["microvmId"] {
		t.Error("a different token got the same VM")
	}
	if n := len(h.svc.List(region)); n != 2 {
		t.Errorf("%d VMs, want 2", n)
	}
}

func newConnectorHarness(t *testing.T) (*harness, *connectors.Service) {
	t.Helper()
	h := newHarness(t, stubImages{runnable: true})
	conns := connectors.NewService(h.clk, h.st, hop)
	connectors.Register(h.srv, conns)
	h.svc.Connectors = conns
	conns.Users = h.svc
	return h, conns
}

func (h *harness) createConnector(t *testing.T, name string) (id, arn string) {
	t.Helper()
	rec, doc := h.do("POST", "/2026-04-04/network-connectors", map[string]any{
		"Name": name,
		"Configuration": map[string]any{
			"VpcEgressConfiguration": map[string]any{
				"SubnetIds":                      []any{"subnet-00000000000000001"},
				"SecurityGroupIds":               []any{"sg-00000000000000001"},
				"NetworkProtocol":                "IPv4",
				"AssociatedComputeResourceTypes": []any{"MicroVm"},
			},
		},
		"ClientToken":  "token-" + name,
		"OperatorRole": "arn:aws:iam::000000000000:role/operator",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create connector: status %d (%s)", rec.Code, rec.Body.String())
	}
	h.clk.Advance(hop)
	return doc["Id"].(string), doc["Arn"].(string)
}

// #99: an egress connector that does not exist was answered 200.
func TestRunRefusesAConnectorThatDoesNotExist(t *testing.T) {
	h, _ := newConnectorHarness(t)
	missing := "arn:aws:lambda:us-east-1:000000000000:network-connector:nc-m80-does-not-exist"
	code, doc := h.runWith(t, map[string]any{"egressNetworkConnectors": []string{missing}})
	if code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 (%v)", code, doc)
	}
	if doc["message"] != "Network connector not found for: "+missing {
		t.Errorf("message %v", doc["message"])
	}
	if len(h.svc.List(region)) != 0 {
		t.Error("a refused run left a VM behind")
	}
}

// A VM run with a connector makes InUse true until it terminates.
func TestConnectorInUseFollowsTheVM(t *testing.T) {
	h, conns := newConnectorHarness(t)
	id, arn := h.createConnector(t, "egress")
	if conns.InUse(region, id) {
		t.Fatal("InUse before any VM")
	}
	code, doc := h.runWith(t, map[string]any{"egressNetworkConnectors": []string{arn}})
	if code != http.StatusOK {
		t.Fatalf("status %d (%v)", code, doc)
	}
	if got := doc["egressNetworkConnectors"].([]any); len(got) != 1 || got[0] != arn {
		t.Errorf("egressNetworkConnectors %v, want [%s]", got, arn)
	}
	if !conns.InUse(region, id) {
		t.Error("InUse false while a VM runs with the connector")
	}
	vm := doc["microvmId"].(string)
	h.do("DELETE", "/2025-09-09/microvms/"+vm, nil)
	if !conns.InUse(region, id) {
		t.Error("InUse false while the VM is still TERMINATING")
	}
	h.clk.Advance(hop)
	if conns.InUse(region, id) {
		t.Error("InUse true after the VM terminated")
	}
}

// SHELL_INGRESS is a managed connector the developer guide documents, alone
// or beside HTTP_INGRESS (#117). Only the exact managed ARN in the VM's own
// region grants it; ALL_INGRESS, which neither the model nor the guide
// names, grants no shell.
func TestHasIngressReadsTheManagedConnectors(t *testing.T) {
	managed := func(reg, kind string) string {
		return "arn:aws:lambda:" + reg + ":aws:network-connector:aws-network-connector:" + kind
	}
	cases := []struct {
		name            string
		ingress         []string
		wantHTTP, shell bool
	}{
		{"default", nil, true, false},
		{"shell alone", []string{managed(region, "SHELL_INGRESS")}, false, true},
		{"http and shell", []string{managed(region, "HTTP_INGRESS"), managed(region, "SHELL_INGRESS")}, true, true},
		{"all ingress", []string{managed(region, "ALL_INGRESS")}, false, false},
		{"no ingress", []string{managed(region, "NO_INGRESS")}, false, false},
		{"shell in another region", []string{managed("eu-west-1", "SHELL_INGRESS")}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, stubImages{runnable: true})
			body := map[string]any{}
			if c.ingress != nil {
				body["ingressNetworkConnectors"] = c.ingress
			}
			code, doc := h.runWith(t, body)
			if code != http.StatusOK {
				t.Fatalf("status %d (%v)", code, doc)
			}
			id := doc["microvmId"].(string)
			if got := h.svc.HasIngress(region, id, "HTTP_INGRESS"); got != c.wantHTTP {
				t.Errorf("HTTP_INGRESS %v, want %v", got, c.wantHTTP)
			}
			if got := h.svc.HasIngress(region, id, "SHELL_INGRESS"); got != c.shell {
				t.Errorf("SHELL_INGRESS %v, want %v", got, c.shell)
			}
		})
	}
	h := newHarness(t, stubImages{runnable: true})
	if h.svc.HasIngress(region, "microvm-missing", "SHELL_INGRESS") {
		t.Error("a missing VM has ingress")
	}
}

// updateConnector changes a connector's subnet, which makes a new version.
func (h *harness) updateConnector(t *testing.T, id string) {
	t.Helper()
	rec, _ := h.do("PUT", "/2026-04-04/network-connectors/"+id, map[string]any{
		"Configuration": map[string]any{
			"VpcEgressConfiguration": map[string]any{
				"SubnetIds":                      []any{"subnet-00000000000000009"},
				"SecurityGroupIds":               []any{"sg-00000000000000001"},
				"NetworkProtocol":                "IPv4",
				"AssociatedComputeResourceTypes": []any{"MicroVm"},
			},
		},
		"ClientToken":  "update-" + id,
		"OperatorRole": "arn:aws:iam::000000000000:role/operator",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("update connector: status %d (%s)", rec.Code, rec.Body.String())
	}
}

// #109: a pinned version runs, and the VM records the connector.
func TestRunAcceptsAPinnedConnectorVersion(t *testing.T) {
	h, conns := newConnectorHarness(t)
	id, arn := h.createConnector(t, "egress")
	h.updateConnector(t, id)
	for _, pinned := range []string{arn + ":1", arn + ":2", arn} {
		code, doc := h.runWith(t, map[string]any{"egressNetworkConnectors": []string{pinned}})
		if code != http.StatusOK {
			t.Fatalf("%s: status %d (%v)", pinned, code, doc)
		}
		if got := doc["egressNetworkConnectors"].([]any); got[0] != pinned {
			t.Errorf("egressNetworkConnectors %v, want it as sent", got)
		}
	}
	if !conns.InUse(region, id) {
		t.Error("a VM run on a pinned version does not count as using the connector")
	}
}

// #109: a version the connector does not have is the connector not-found.
func TestRunRefusesAnUnknownConnectorVersion(t *testing.T) {
	h, _ := newConnectorHarness(t)
	_, arn := h.createConnector(t, "egress")
	code, doc := h.runWith(t, map[string]any{"egressNetworkConnectors": []string{arn + ":7"}})
	if code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 (%v)", code, doc)
	}
	if doc["message"] != "Network connector not found for: "+arn+":7" {
		t.Errorf("message %v", doc["message"])
	}
}

// #109: only an ACTIVE connector runs. The latest version is the connector's
// state; a pinned earlier version stays ACTIVE while a newer one is not.
func TestRunRefusesAConnectorThatIsNotActive(t *testing.T) {
	h, conns := newConnectorHarness(t)
	conns.FailNext("broken", "InvalidSubnet")
	_, arn := h.createConnector(t, "broken")
	code, doc := h.runWith(t, map[string]any{"egressNetworkConnectors": []string{arn}})
	if code != http.StatusConflict {
		t.Fatalf("a FAILED connector: status %d, want 409 (%v)", code, doc)
	}
	if !strings.Contains(doc["message"].(string), "FAILED") {
		t.Errorf("message %v does not name the state", doc["message"])
	}
	if len(h.svc.List(region)) != 0 {
		t.Error("a refused run left a VM behind")
	}
}
