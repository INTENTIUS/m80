package images

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func withArchs(body map[string]any, archs ...any) map[string]any {
	list := make([]any, 0, len(archs))
	for _, a := range archs {
		list = append(list, map[string]any{"architecture": a})
	}
	body["cpuConfigurations"] = list
	return body
}

func buildArchs(t *testing.T, h *harness, arn, version string) []string {
	t.Helper()
	_, doc := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/"+version+"/builds", nil)
	var out []string
	for _, it := range doc["items"].([]any) {
		m := it.(map[string]any)
		want := map[string]string{"ARM_64": "GRAVITON", "X86_64": "INTEL"}[m["architecture"].(string)]
		if m["chipset"] != want {
			t.Errorf("%v build chipset %v, want %s", m["architecture"], m["chipset"], want)
		}
		out = append(out, m["architecture"].(string)+"/"+m["chipsetGeneration"].(string))
	}
	return out
}

// An X86_64 request builds X86_64 and says so wherever the service carries
// cpuConfigurations: the create response and the version.
func TestX86ImageBuildsForX86(t *testing.T) {
	h := newHarness(t, nil)
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", withArchs(createBody("img"), "X86_64"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	want := []any{map[string]any{"architecture": "X86_64"}}
	if !reflect.DeepEqual(doc["cpuConfigurations"], want) {
		t.Errorf("create cpuConfigurations %v, want %v", doc["cpuConfigurations"], want)
	}
	arn := doc["imageArn"].(string)
	h.settle()

	_, v := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/1.0", nil)
	if !reflect.DeepEqual(v["cpuConfigurations"], want) {
		t.Errorf("version cpuConfigurations %v, want %v", v["cpuConfigurations"], want)
	}
	if got := buildArchs(t, h, arn, "1.0"); !reflect.DeepEqual(got, []string{"X86_64/4", "X86_64/3"}) {
		t.Errorf("builds %v", got)
	}
}

// Without cpuConfigurations the response member is null and the builds are
// ARM_64, both recorded.
func TestOmittedCPUConfigurationsIsNullAndARM(t *testing.T) {
	h := newHarness(t, nil)
	_, doc := h.do("POST", "/2025-09-09/microvm-images", createBody("img"))
	if v, has := doc["cpuConfigurations"]; !has || v != nil {
		t.Errorf("cpuConfigurations %v (present %v), want null", v, has)
	}
	if got := buildArchs(t, h, doc["imageArn"].(string), "1.0"); !reflect.DeepEqual(got, []string{"ARM_64/4", "ARM_64/3"}) {
		t.Errorf("builds %v", got)
	}
}

// A version has one architecture, so naming two is refused, and naming one
// twice is one.
func TestOneArchitecturePerVersion(t *testing.T) {
	h := newHarness(t, nil)
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", withArchs(createBody("img"), "ARM_64", "X86_64"))
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
		t.Fatalf("two architectures: %d %v", rec.Code, doc["message"])
	}
	_, doc = h.do("POST", "/2025-09-09/microvm-images", withArchs(createBody("twice"), "X86_64", "X86_64"))
	if got := buildArchs(t, h, doc["imageArn"].(string), "1.0"); !reflect.DeepEqual(got, []string{"X86_64/4", "X86_64/3"}) {
		t.Errorf("builds %v", got)
	}
}

// x86_64 needs base image version 3 or later; the guide's ValidationException
// otherwise. Omitted, the version is the newest, which supports it.
func TestX86NeedsBaseImageVersion3(t *testing.T) {
	h := newHarness(t, nil)
	for _, tc := range []struct {
		version string
		code    int
	}{{"3", http.StatusCreated}, {"3.0", http.StatusCreated}, {"", http.StatusCreated}, {"1", http.StatusBadRequest}, {"0", http.StatusBadRequest}} {
		b := withArchs(createBody("img-"+strings.ReplaceAll(tc.version, ".", "-")), "X86_64")
		if tc.version != "" {
			b["baseImageVersion"] = tc.version
		}
		rec, doc := h.do("POST", "/2025-09-09/microvm-images", b)
		if rec.Code != tc.code {
			t.Errorf("version %q: %d %v", tc.version, rec.Code, doc["message"])
			continue
		}
		if tc.code == http.StatusBadRequest {
			want := "The requested CPU architecture X86_64 is not available for base MicroVM image " + baseArn + " version " + tc.version
			if doc["message"] != want || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
				t.Errorf("version %q: %v", tc.version, doc["message"])
			}
		}
	}
	// ARM_64 builds on every version.
	b := createBody("arm-on-0")
	b["baseImageVersion"] = "0"
	if rec, _ := h.do("POST", "/2025-09-09/microvm-images", b); rec.Code != http.StatusCreated {
		t.Errorf("ARM_64 on version 0: %d", rec.Code)
	}
}

func TestInvalidArchitectureIsAValidationError(t *testing.T) {
	h := newHarness(t, nil)
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", withArchs(createBody("img"), "ARM_64", "POTATO"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	if got := rec.Header().Get("X-Amzn-Errortype"); got != "ValidationException" {
		t.Errorf("error type %q", got)
	}
	want := "1 validation error detected: Value 'POTATO' at 'cpuConfigurations.2.member.architecture' " +
		"failed to satisfy constraint: Member must satisfy enum value set: [ARM_64, X86_64]"
	if doc["message"] != want {
		t.Errorf("message %q\nwant    %q", doc["message"], want)
	}
	if _, exists := h.svc.Get(region, "img"); exists {
		t.Error("a rejected create left an image behind")
	}
}

// architecture is required inside a CpuConfiguration, and its failure is
// counted with the other member failures in one message.
func TestMissingArchitectureCountsWithOtherFailures(t *testing.T) {
	h := newHarness(t, nil)
	body := map[string]any{"name": "img", "cpuConfigurations": []any{map[string]any{}}}
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	msg, _ := doc["message"].(string)
	if !strings.HasPrefix(msg, "4 validation errors detected") ||
		!strings.Contains(msg, "Value null at 'cpuConfigurations.1.member.architecture' failed to satisfy constraint: Member must not be null") {
		t.Errorf("message %q", msg)
	}
}

// Update is a full replace, so its cpuConfigurations decides the new
// version's builds, and leaving it out goes back to the default.
func TestUpdateCarriesArchitecture(t *testing.T) {
	h := newHarness(t, nil)
	arn := h.createImage(t, "img")
	h.settle()

	rec, doc := h.do("PUT", "/2025-09-09/microvm-images/"+arn, withArchs(createBody("img"), "X86_64"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(doc["cpuConfigurations"], []any{map[string]any{"architecture": "X86_64"}}) {
		t.Errorf("update cpuConfigurations %v", doc["cpuConfigurations"])
	}
	h.settle()
	if got := buildArchs(t, h, arn, "2.0"); !reflect.DeepEqual(got, []string{"X86_64/4", "X86_64/3"}) {
		t.Errorf("2.0 builds %v", got)
	}
	// The earlier version keeps what it was built from.
	_, v1 := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/1.0", nil)
	if v1["cpuConfigurations"] != nil {
		t.Errorf("1.0 cpuConfigurations %v, want null", v1["cpuConfigurations"])
	}

	rec, doc = h.do("PUT", "/2025-09-09/microvm-images/"+arn, withArchs(createBody("img"), "x86_64"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(doc["message"].(string), "Value 'x86_64'") {
		t.Errorf("lowercase architecture on update: %d %v", rec.Code, doc["message"])
	}
	h.settle()
	rec, doc = h.do("PUT", "/2025-09-09/microvm-images/"+arn, createBody("img"))
	if rec.Code != http.StatusOK || doc["cpuConfigurations"] != nil {
		t.Errorf("update without cpuConfigurations: %d %v", rec.Code, doc["cpuConfigurations"])
	}
	h.settle()
	if got := buildArchs(t, h, arn, "3.0"); !reflect.DeepEqual(got, []string{"ARM_64/4", "ARM_64/3"}) {
		t.Errorf("3.0 builds %v", got)
	}
}

// A create without baseImageVersion reads back the version it built on, and
// Get's answer is accepted when sent back on an update of an x86 image.
func TestOmittedBaseImageVersionReadsBack(t *testing.T) {
	h := newHarness(t, nil)
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", withArchs(createBody("img"), "X86_64"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", rec.Code, rec.Body.String())
	}
	if doc["baseImageVersion"] != "3.0" {
		t.Errorf("create baseImageVersion %v, want 3.0", doc["baseImageVersion"])
	}
	arn := doc["imageArn"].(string)
	_, v := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions/1.0", nil)
	if v["baseImageVersion"] != "3.0" {
		t.Errorf("version baseImageVersion %v, want 3.0", v["baseImageVersion"])
	}
	_, list := h.do("GET", "/2025-09-09/microvm-images/"+arn+"/versions", nil)
	if it := list["items"].([]any)[0].(map[string]any); it["baseImageVersion"] != "3.0" {
		t.Errorf("listed baseImageVersion %v, want 3.0", it["baseImageVersion"])
	}
	up := withArchs(createBody("img"), "X86_64")
	delete(up, "name")
	up["baseImageVersion"] = v["baseImageVersion"]
	if rec, doc := h.do("PUT", "/2025-09-09/microvm-images/"+arn, up); rec.Code != http.StatusOK {
		t.Errorf("update with Get's version: %d %v", rec.Code, doc["message"])
	}
}

// A version made by a create returns the create's tags as stored.
func TestVersionReturnsCreateTags(t *testing.T) {
	h := newHarness(t, nil)
	b := createBody("img")
	b["tags"] = map[string]any{"team": "a"}
	_, doc := h.do("POST", "/2025-09-09/microvm-images", b)
	_, v := h.do("GET", "/2025-09-09/microvm-images/"+doc["imageArn"].(string)+"/versions/1.0", nil)
	if tags, _ := v["tags"].(map[string]any); tags["team"] != "a" {
		t.Errorf("version tags %v, want team=a", v["tags"])
	}
}
