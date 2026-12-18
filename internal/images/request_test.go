package images

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fullBody sets every member of CreateMicrovmImageRequest.
func fullBody(name string) map[string]any {
	b := createBody(name)
	b["baseImageVersion"] = "1"
	b["description"] = "every member"
	b["logging"] = map[string]any{"cloudWatch": map[string]any{"logGroup": "/m80/build", "logStream": "s1"}}
	b["egressNetworkConnectors"] = []any{"arn:aws:lambda:us-east-1:123456789012:network-connector:nc-1"}
	b["cpuConfigurations"] = []any{map[string]any{"architecture": "ARM_64"}}
	b["resources"] = []any{map[string]any{"minimumMemoryInMiB": 4096}}
	b["additionalOsCapabilities"] = []any{"ALL"}
	b["hooks"] = map[string]any{
		"port": 9000,
		"microvmHooks": map[string]any{
			"run": "ENABLED", "runTimeoutInSeconds": 60,
			"resume": "DISABLED", "resumeTimeoutInSeconds": 1,
			"suspend": "ENABLED", "suspendTimeoutInSeconds": 5,
			"terminate": "ENABLED", "terminateTimeoutInSeconds": 10,
		},
		"microvmImageHooks": map[string]any{
			"ready": "ENABLED", "readyTimeoutInSeconds": 3600,
			"validate": "ENABLED", "validateTimeoutInSeconds": 30,
		},
	}
	b["environmentVariables"] = map[string]any{"MODE": "test", "SECRET": "hunter2"}
	b["kmsKeyIdentifier"] = "alias/m80"
	b["tags"] = map[string]any{"team": "m80"}
	b["clientToken"] = "token-" + name
	return b
}

// echoed are the members a create, update and version response carry back
// as sent.
var echoed = []string{
	"baseImageVersion", "description", "logging", "egressNetworkConnectors", "cpuConfigurations",
	"resources", "additionalOsCapabilities", "hooks", "environmentVariables", "kmsKeyIdentifier",
}

func assertEchoes(t *testing.T, where string, sent, got map[string]any) {
	t.Helper()
	for _, k := range echoed {
		want, _ := json.Marshal(sent[k])
		have, _ := json.Marshal(got[k])
		var w, h any
		_ = json.Unmarshal(want, &w)
		_ = json.Unmarshal(have, &h)
		if !reflect.DeepEqual(w, h) {
			t.Errorf("%s: %s = %s, want %s", where, k, have, want)
		}
	}
}

func TestEveryMemberRoundTrips(t *testing.T) {
	h := newHarness(t, nil)
	sent := fullBody("img")
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", sent)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	assertEchoes(t, "create", sent, doc)
	if !reflect.DeepEqual(doc["tags"], map[string]any{"team": "m80"}) {
		t.Errorf("create tags %v", doc["tags"])
	}
	arn := doc["imageArn"].(string)
	h.settle()

	_, v := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/1.0", nil)
	assertEchoes(t, "version", sent, v)
	_, list := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions", nil)
	assertEchoes(t, "version list", sent, list["items"].([]any)[0].(map[string]any))
	_, img := h.do("GET", "/2025-09-09/microvm-images/"+arn, nil)
	if !reflect.DeepEqual(img["tags"], map[string]any{"team": "m80"}) {
		t.Errorf("get tags %v", img["tags"])
	}

	// An update replaces every member, and the new version carries the new
	// values while the old one keeps its own.
	upd := fullBody("img")
	delete(upd, "name")
	delete(upd, "tags")
	upd["environmentVariables"] = map[string]any{"MODE": "prod"}
	upd["kmsKeyIdentifier"] = "arn:aws:kms:us-east-1:123456789012:key/abc-123"
	upd["logging"] = map[string]any{"disabled": map[string]any{}}
	upd["clientToken"] = "update-1"
	rec, doc = h.do("PUT", "/2025-09-09/microvm-images/"+arn, upd)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	assertEchoes(t, "update", upd, doc)
	h.settle()
	_, v2 := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/2.0", nil)
	assertEchoes(t, "version 2.0", upd, v2)
	_, v1 := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/1.0", nil)
	assertEchoes(t, "version 1.0 after update", sent, v1)
}

// Without the members, the recorded answers: null, the managed egress
// connector and "1.0", and no kmsKeyIdentifier at all.
func TestOmittedMembersAnswerAsRecorded(t *testing.T) {
	h := newHarness(t, nil)
	_, doc := h.do("POST", "/2025-09-09/microvm-images", createBody("img"))
	for _, k := range []string{"logging", "additionalOsCapabilities", "hooks", "environmentVariables", "tags"} {
		if v, has := doc[k]; !has || v != nil {
			t.Errorf("%s = %v (present %v), want null", k, v, has)
		}
	}
	if doc["baseImageVersion"] != "3.0" {
		t.Errorf("baseImageVersion %v", doc["baseImageVersion"])
	}
	want := []any{"arn:aws:lambda:us-east-1:aws:network-connector:aws-network-connector:INTERNET_EGRESS"}
	if !reflect.DeepEqual(doc["egressNetworkConnectors"], want) {
		t.Errorf("egress %v", doc["egressNetworkConnectors"])
	}
	if _, has := doc["kmsKeyIdentifier"]; has {
		t.Error("kmsKeyIdentifier present on a create that sent none")
	}
}

func envVars(n int) map[string]any {
	m := map[string]any{}
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("V%03d", i)] = "x"
	}
	return m
}

func TestEnvironmentVariablesUpToTheModelsLimit(t *testing.T) {
	h := newHarness(t, nil)
	b := createBody("ok")
	b["environmentVariables"] = envVars(MaxEnvironmentVariables)
	if rec, _ := h.do("POST", "/2025-09-09/microvm-images", b); rec.Code != http.StatusCreated {
		t.Fatalf("100 variables: %d %s", rec.Code, rec.Body.String())
	}
	b = createBody("over")
	b["environmentVariables"] = envVars(MaxEnvironmentVariables + 1)
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", b)
	if rec.Code != http.StatusBadRequest || !strings.Contains(doc["message"].(string),
		"at 'environmentVariables' failed to satisfy constraint: Member must have length less than or equal to 100") {
		t.Errorf("101 variables: %d %v", rec.Code, doc["message"])
	}
}

// A value is sensitive in the model, so a failure names where it is and
// never what it is.
func TestEnvironmentValueIsNeverQuoted(t *testing.T) {
	h := newHarness(t, nil)
	b := createBody("img")
	secret := strings.Repeat("s", 4097)
	b["environmentVariables"] = map[string]any{"KEY": secret, "bad key": "v"}
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", b)
	msg, _ := doc["message"].(string)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(msg, secret) {
		t.Error("the sensitive value is in the message")
	}
	for _, want := range []string{
		"Value at 'environmentVariables.KEY' failed to satisfy constraint: Member must have length less than or equal to 4096",
		"Value 'bad key' at 'environmentVariables' failed to satisfy constraint: Map keys must satisfy constraint: [Member must satisfy regular expression pattern: [^\\s]+]",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q\nlacks %q", msg, want)
		}
	}
}

func TestHookTimeoutsAreBounded(t *testing.T) {
	for _, tc := range []struct {
		hooks map[string]any
		want  string // empty for accepted
	}{
		{map[string]any{"microvmHooks": map[string]any{"runTimeoutInSeconds": 60}}, ""},
		{map[string]any{"microvmHooks": map[string]any{"runTimeoutInSeconds": 61}},
			"Value 61 at 'hooks.microvmHooks.runTimeoutInSeconds' failed to satisfy constraint: Member must have value less than or equal to 60"},
		{map[string]any{"microvmHooks": map[string]any{"terminateTimeoutInSeconds": 0}},
			"Value 0 at 'hooks.microvmHooks.terminateTimeoutInSeconds' failed to satisfy constraint: Member must have value greater than or equal to 1"},
		{map[string]any{"microvmImageHooks": map[string]any{"validateTimeoutInSeconds": 3600}}, ""},
		{map[string]any{"microvmImageHooks": map[string]any{"readyTimeoutInSeconds": 3601}},
			"Value 3601 at 'hooks.microvmImageHooks.readyTimeoutInSeconds' failed to satisfy constraint: Member must have value less than or equal to 3600"},
		{map[string]any{"port": 0}, "Value 0 at 'hooks.port'"},
		{map[string]any{"microvmHooks": map[string]any{"run": "ON"}},
			"Value 'ON' at 'hooks.microvmHooks.run' failed to satisfy constraint: Member must satisfy enum value set: [DISABLED, ENABLED]"},
	} {
		h := newHarness(t, nil)
		b := createBody("img")
		b["hooks"] = tc.hooks
		rec, doc := h.do("POST", "/2025-09-09/microvm-images", b)
		if tc.want == "" {
			if rec.Code != http.StatusCreated {
				t.Errorf("%v: %d %v", tc.hooks, rec.Code, doc["message"])
			}
			continue
		}
		if rec.Code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(doc["message"]), tc.want) {
			t.Errorf("%v: %d %v\nwant %q", tc.hooks, rec.Code, doc["message"], tc.want)
		}
	}
}

func TestOtherConstraints(t *testing.T) {
	for _, tc := range []struct {
		member string
		value  any
		want   string
	}{
		{"kmsKeyIdentifier", "not a key!", "Value 'not a key!' at 'kmsKeyIdentifier' failed to satisfy constraint: Member must satisfy regular expression pattern"},
		{"buildRoleArn", "arn:aws:iam::1:role/x", "at 'buildRoleArn' failed to satisfy constraint"},
		{"additionalOsCapabilities", []any{"SOME"}, "Value 'SOME' at 'additionalOsCapabilities.1.member' failed to satisfy constraint: Member must satisfy enum value set: [ALL]"},
		{"egressNetworkConnectors", []any{"arn:a:network-connector:1", "arn:b:network-connector:2"}, "at 'egressNetworkConnectors' failed to satisfy constraint: Member must have length less than or equal to 1"},
		{"egressNetworkConnectors", []any{"nc-1"}, "Invalid network connector ARN: nc-1"},
		{"clientToken", strings.Repeat("t", 129), "at 'clientToken' failed to satisfy constraint: Member must have length less than or equal to 128"},
		{"name", strings.Repeat("n", 65), "at 'name' failed to satisfy constraint: Member must have length less than or equal to 64"},
		{"tags", map[string]any{"": "v"}, "at 'tags' failed to satisfy constraint: Map keys must satisfy constraint: [Member must have length greater than or equal to 1]"},
		{"logging", map[string]any{"cloudWatch": map[string]any{"logGroup": "bad group"}}, "Value 'bad group' at 'logging.cloudWatch.logGroup'"},
		{"resources", []any{map[string]any{}}, "Value null at 'resources.1.member.minimumMemoryInMiB'"},
		{"baseImageVersion", "9", "Invalid base image version: 9"},
	} {
		h := newHarness(t, nil)
		b := createBody("img")
		b[tc.member] = tc.value
		rec, doc := h.do("POST", "/2025-09-09/microvm-images", b)
		if rec.Code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(doc["message"]), tc.want) {
			t.Errorf("%s=%v: %d %v\nwant %q", tc.member, tc.value, rec.Code, doc["message"], tc.want)
		}
		if _, exists := h.svc.Get(region, "img"); exists {
			t.Errorf("%s: a refused create left an image", tc.member)
		}
	}
}

// "1" and "1.0" both name catalog version 1, and the response echoes what
// was sent.
func TestBaseImageVersionForms(t *testing.T) {
	h := newHarness(t, nil)
	for i, v := range []string{"1", "1.0", "0"} {
		b := createBody(fmt.Sprintf("img%d", i))
		b["baseImageVersion"] = v
		rec, doc := h.do("POST", "/2025-09-09/microvm-images", b)
		if rec.Code != http.StatusCreated || doc["baseImageVersion"] != v {
			t.Errorf("%q: %d %v", v, rec.Code, doc["baseImageVersion"])
		}
	}
}

func TestCreateClientTokenIsIdempotent(t *testing.T) {
	h := newHarness(t, nil)
	b := createBody("img")
	b["clientToken"] = "abc"
	_, first := h.do("POST", "/2025-09-09/microvm-images", b)
	b2 := createBody("other-name")
	b2["clientToken"] = "abc"
	rec, again := h.do("POST", "/2025-09-09/microvm-images", b2)
	if rec.Code != http.StatusCreated || again["imageArn"] != first["imageArn"] || again["id"] != first["id"] {
		t.Errorf("retry: %d %v, want the first image %v", rec.Code, again["imageArn"], first["imageArn"])
	}
	if _, made := h.svc.Get(region, "other-name"); made {
		t.Error("a retried create made a second image")
	}
	// A retry of the same name without the token is the recorded conflict.
	if rec, _ := h.do("POST", "/2025-09-09/microvm-images", createBody("img")); rec.Code != http.StatusBadRequest {
		t.Errorf("same name, no token: %d", rec.Code)
	}
}

func TestUpdateClientTokenMintsOnce(t *testing.T) {
	h := newHarness(t, nil)
	arn := h.createImage(t, "img")
	h.settle()
	b := createBody("img")
	b["clientToken"] = "u1"
	for i := 0; i < 2; i++ {
		if rec, doc := h.do("PUT", "/2025-09-09/microvm-images/"+arn, b); rec.Code != http.StatusOK || doc["imageVersion"] != "2.0" {
			t.Fatalf("update %d: %d %v", i, rec.Code, doc["imageVersion"])
		}
	}
	if n := len(h.svc.Snapshot(mustGet(t, h, "img")).Versions); n != 2 {
		t.Errorf("%d versions after a retried update, want 2", n)
	}
}

func mustGet(t *testing.T, h *harness, name string) *Image {
	t.Helper()
	img, ok := h.svc.Get(region, name)
	if !ok {
		t.Fatalf("no image %s", name)
	}
	return img
}

// ignoredMembers are request members the image request does not decode,
// with the reason. Everything else in the model's request shapes must be a
// member of imageRequest.
var ignoredMembers = map[string]string{
	"imageIdentifier": "the update's path, not its body",
}

// The inventory holds the model's request shapes. A member added there and
// neither decoded nor listed above is the bug #112 was: a member dropped
// without a word.
func TestEveryModelMemberIsRead(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv struct {
		Shapes map[string]map[string]struct {
			Members map[string]string `json:"members"`
		} `json:"shapes"`
	}
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{}
	typ := reflect.TypeOf(imageRequest{})
	for i := 0; i < typ.NumField(); i++ {
		read[strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	for _, shape := range []string{"CreateMicrovmImageRequest", "UpdateMicrovmImageRequest"} {
		s, ok := inv.Shapes["Lambda Microvms"][shape]
		if !ok || len(s.Members) == 0 {
			t.Fatalf("inventory has no %s", shape)
		}
		for m := range s.Members {
			if !read[m] && ignoredMembers[m] == "" {
				t.Errorf("%s.%s is neither read nor listed as ignored", shape, m)
			}
		}
	}
}
