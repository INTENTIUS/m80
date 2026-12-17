package managedimages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/store"
)

func newServer() *api.Server {
	srv := api.NewServer(clock.NewTest(time.Unix(0, 0).UTC()), store.New(), "test")
	Register(srv)
	return srv
}

func signedFor(region, method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20260730/"+region+"/lambda/aws4_request, SignedHeaders=host, Signature=abc")
	return r
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
	}
	return doc
}

// The catalog is identical in every account but not every region, and a
// client signing for eu-west-1 must not be handed us-east-2 ARNs.
func TestListIsRegionScoped(t *testing.T) {
	srv := newServer()
	for _, region := range []string{"us-east-2", "eu-west-1"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, signedFor(region, "GET", "/2025-09-09/managed-microvm-images"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", region, rec.Code)
		}
		items := decode(t, rec)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("%s: %d items", region, len(items))
		}
		want := "arn:aws:lambda:" + region + ":aws:microvm-image:al2023-1"
		if got := items[0].(map[string]any)["imageArn"]; got != want {
			t.Errorf("%s: arn %v, want %v", region, got, want)
		}
	}
}

// The account segment is the literal "aws", which is what marks these as
// service-owned; a numeric account there would be a different resource.
func TestManagedARNsUseTheAwsAccount(t *testing.T) {
	if got := arn("us-east-2", "al2023-1"); got != "arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1" {
		t.Errorf("arn %q", got)
	}
}

func TestNextTokenIsPresentAndNull(t *testing.T) {
	srv := newServer()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, signedFor("us-east-2", "GET", "/2025-09-09/managed-microvm-images"))
	doc := decode(t, rec)
	tok, ok := doc["nextToken"]
	if !ok {
		t.Fatal("nextToken member missing; a client checking for it finds nothing")
	}
	if tok != nil {
		t.Errorf("nextToken %v, want null", tok)
	}
}

// Recorded order is newest first. A client taking items[0] as current would
// silently get the wrong base image if this flipped.
func TestVersionsAreNewestFirst(t *testing.T) {
	srv := newServer()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, signedFor("us-east-2",
		"GET", "/2025-09-09/managed-microvm-images/arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1/versions"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	items := decode(t, rec)["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("%d versions", len(items))
	}
	for i, want := range []string{"3", "1", "0"} {
		if v := items[i].(map[string]any)["imageVersion"]; v != want {
			t.Errorf("version %d is %v, want %s", i, v, want)
		}
	}
	for _, it := range items {
		if s := it.(map[string]any)["status"]; s != "AVAILABLE" {
			t.Errorf("status %v", s)
		}
	}
}

func TestVersionsAcceptBareName(t *testing.T) {
	srv := newServer()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, signedFor("us-east-2", "GET", "/2025-09-09/managed-microvm-images/al2023-1/versions"))
	if rec.Code != http.StatusOK {
		t.Errorf("status %d", rec.Code)
	}
}

// An ARN for the right image but the wrong region is a miss, which is the
// same isolation property the list test covers from the other side.
func TestVersionsRejectWrongRegionARN(t *testing.T) {
	srv := newServer()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, signedFor("eu-west-1",
		"GET", "/2025-09-09/managed-microvm-images/arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1/versions"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.Code)
	}
	if got := rec.Header().Get("X-Amzn-Errortype"); got != "ResourceNotFoundException" {
		t.Errorf("error type %q", got)
	}
}

func TestVersionsUnknownImageIs404(t *testing.T) {
	srv := newServer()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, signedFor("us-east-2", "GET", "/2025-09-09/managed-microvm-images/nope/versions"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.Code)
	}
}

// Has is what CreateMicrovmImage validates baseImageArn against (#8).
func TestHas(t *testing.T) {
	for _, tc := range []struct {
		region, arn string
		want        bool
	}{
		{"us-east-2", "arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1", true},
		{"eu-west-1", "arn:aws:lambda:eu-west-1:aws:microvm-image:al2023-1", true},
		{"us-east-2", "arn:aws:lambda:eu-west-1:aws:microvm-image:al2023-1", false},
		{"us-east-2", "arn:aws:lambda:us-east-2:aws:microvm-image:nope", false},
		{"us-east-2", "al2023-1", false},
		{"us-east-2", "", false},
	} {
		if got := Has(tc.region, tc.arn); got != tc.want {
			t.Errorf("Has(%q, %q) = %v, want %v", tc.region, tc.arn, got, tc.want)
		}
	}
}

func TestNames(t *testing.T) {
	if names := Names(); len(names) != 1 || names[0] != "al2023-1" {
		t.Errorf("names %v", names)
	}
}

func TestTrimARN(t *testing.T) {
	if got := TrimARN("arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1"); got != "al2023-1" {
		t.Errorf("got %q", got)
	}
	if got := TrimARN("al2023-1"); got != "al2023-1" {
		t.Errorf("passthrough got %q", got)
	}
}

func TestManagedListsPage(t *testing.T) {
	srv := newServer()
	get := func(path string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, signedFor("us-east-2", "GET", path))
		return rec.Code, decode(t, rec)
	}
	_, all := get("/2025-09-09/managed-microvm-images")
	n := len(all["items"].([]any))
	if n < 2 {
		t.Skip("catalog too small to page")
	}
	_, p1 := get("/2025-09-09/managed-microvm-images?maxResults=1")
	tok, _ := p1["nextToken"].(string)
	if tok == "" || len(p1["items"].([]any)) != 1 {
		t.Fatalf("page 1: %v", p1)
	}
	_, p2 := get("/2025-09-09/managed-microvm-images?maxResults=1&nextToken=" + url.QueryEscape(tok))
	if len(p2["items"].([]any)) != 1 {
		t.Fatalf("page 2: %v", p2)
	}
	for _, bad := range []string{"maxResults=0", "maxResults=51", "nextToken=garbage"} {
		if code, _ := get("/2025-09-09/managed-microvm-images?" + bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

// Version 3 is the first with x86_64; the recorded versions build ARM_64
// only, and every version says so in supportedCpuConfigurations.
func TestSupportedCPUConfigurations(t *testing.T) {
	srv := newServer()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, signedFor("us-east-2", "GET", "/2025-09-09/managed-microvm-images/al2023-1/versions"))
	want := map[string]int{"3": 2, "1": 1, "0": 1}
	for _, it := range decode(t, rec)["items"].([]any) {
		m := it.(map[string]any)
		cpus, _ := m["supportedCpuConfigurations"].([]any)
		if len(cpus) != want[m["imageVersion"].(string)] {
			t.Errorf("version %v: %v", m["imageVersion"], cpus)
		}
	}
	a := "arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1"
	for _, tc := range []struct {
		version, arch string
		want          bool
	}{{"3", "X86_64", true}, {"3", "ARM_64", true}, {"1", "X86_64", false}, {"0", "ARM_64", true}, {"9", "ARM_64", false}} {
		if got := Supports("us-east-2", a, tc.version, tc.arch); got != tc.want {
			t.Errorf("Supports(%s, %s) = %v", tc.version, tc.arch, got)
		}
	}
	if v, ok := ResolveVersion("us-east-2", a, ""); !ok || v != "3" {
		t.Errorf("default version %q %v, want 3", v, ok)
	}
	if v, ok := ResolveVersion("us-east-2", a, "1.0"); !ok || v != "1" {
		t.Errorf("1.0 resolves to %q %v", v, ok)
	}
}
