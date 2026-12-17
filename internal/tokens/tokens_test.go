package tokens

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/store"
)

const (
	region = "us-east-1"
	vmID   = "microvm-11111111-2222-4333-8444-555555555555"
	vmHost = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee.lambda-microvm.us-east-1.on.aws"
)

// stubVMs stands in for the vms package: tokens only ever sees primitives.
type stubVMs struct {
	state      string
	autoResume bool
	missing    bool
	marker     uint64
	woken      int
	// ingress is the managed connector kinds the VM runs with; nil is the
	// HTTP_INGRESS default.
	ingress []string

	// mu guards state and left once a proxied connection is open, when the
	// test goroutine and the server's both reach them.
	mu sync.Mutex
	// left is the channel Admit hands out for the current RUNNING period.
	left chan struct{}
}

// leave moves the VM out of RUNNING as vms does: the state changes and
// every connection admitted in the RUNNING period is told.
func (s *stubVMs) leave(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
	if s.left != nil {
		close(s.left)
		s.left = nil
	}
}

func (s *stubVMs) HasIngress(reg, id, kind string) bool {
	if s.missing || reg != region || id != vmID {
		return false
	}
	if len(s.ingress) == 0 {
		return kind == "HTTP_INGRESS"
	}
	for _, k := range s.ingress {
		if k == kind {
			return true
		}
	}
	return false
}

func (s *stubVMs) LookupEndpoint(host string) (string, string, bool) {
	if s.missing || !strings.HasPrefix(host, vmHost) {
		return "", "", false
	}
	return region, vmID, true
}

func (s *stubVMs) IsEndpointHost(host string) bool {
	return strings.HasPrefix(host, vmHost)
}

func (s *stubVMs) LookupID(id string) (string, bool) {
	if s.missing || id != vmID {
		return "", false
	}
	return region, true
}

func (s *stubVMs) Status(reg, id string) (string, bool, bool) {
	if s.missing || reg != region || id != vmID {
		return "", false, false
	}
	return s.state, s.autoResume, true
}

func (s *stubVMs) Admit(reg, id string) (uint64, <-chan struct{}, bool) {
	if s.missing || reg != region || id != vmID {
		return 0, nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.state {
	case "RUNNING":
	case "SUSPENDED":
		if !s.autoResume {
			return 0, nil, false
		}
		s.woken++
		s.state = "RUNNING"
	default:
		return 0, nil, false
	}
	s.marker++
	if s.left == nil {
		s.left = make(chan struct{})
	}
	return s.marker, s.left, true
}

type harness struct {
	srv  *api.Server
	svc  *Service
	ep   *Endpoint
	vms  *stubVMs
	clk  *clock.Test
	body []byte
}

func newHarness(t *testing.T, state string) *harness {
	t.Helper()
	clk := clock.NewTest(time.Date(2026, 7, 30, 6, 0, 0, 0, time.UTC))
	srv := api.NewServer(clk, store.New(), "test")
	svc := NewService(clk)
	source := &stubVMs{state: state}
	Register(srv, svc, source)
	ep := NewEndpoint(svc, source, nil)
	srv.Intercept = ep.Intercept
	return &harness{srv: srv, svc: svc, ep: ep, vms: source, clk: clk}
}

func (h *harness) post(path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	var r *http.Request
	if body != nil {
		raw, _ := json.Marshal(body)
		r = httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
	} else {
		r = httptest.NewRequest("POST", path, nil)
	}
	r.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=AKID/20260730/"+region+"/lambda/aws4_request, SignedHeaders=host, Signature=x")
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	return rec, doc
}

// issue mints a token the normal way, through the API.
func (h *harness) issue(t *testing.T, minutes int, allowed []any) string {
	t.Helper()
	rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/auth-token", map[string]any{
		"expirationInMinutes": minutes,
		"allowedPorts":        allowed,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("auth-token: status %d (%s)", rec.Code, rec.Body.String())
	}
	tok, _ := doc["authToken"].(map[string]any)
	v, _ := tok[HeaderName].(string)
	if v == "" {
		t.Fatalf("no %s in %v", HeaderName, doc)
	}
	return v
}

func allPorts() []any { return []any{map[string]any{"allPorts": map[string]any{}}} }

// hit calls the VM endpoint by hostname.
func (h *harness) hit(token, host string) (*httptest.ResponseRecorder, map[string]any) {
	r := httptest.NewRequest("GET", "http://"+host+"/", nil)
	r.Host = host
	if token != "" {
		r.Header.Set(HeaderName, token)
	}
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	return rec, doc
}

// The recorded token is a JWE in compact serialization: five parts, with an
// empty encrypted-key segment because alg is "dir", and a real header
// carrying a kid. A client that parses the header must find it where the
// service puts it.
func TestTokenHasRecordedJWEShape(t *testing.T) {
	h := newHarness(t, "RUNNING")
	v := h.issue(t, 60, allPorts())

	parts := strings.Split(v, ".")
	if len(parts) != 5 {
		t.Fatalf("token has %d parts, want 5: %q", len(parts), v)
	}
	if parts[1] != "" {
		t.Errorf("encrypted-key segment %q, want empty for alg dir", parts[1])
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("header is not base64url: %v", err)
	}
	var hdr struct{ Kid, Alg, Enc string }
	if err := json.Unmarshal(raw, &hdr); err != nil {
		t.Fatalf("header is not JSON: %v (%s)", err, raw)
	}
	if hdr.Alg != "dir" || hdr.Enc != "A256GCM" {
		t.Errorf("header alg/enc %q/%q, want dir/A256GCM", hdr.Alg, hdr.Enc)
	}
	if len(hdr.Kid) != 36 {
		t.Errorf("kid %q is not a uuid", hdr.Kid)
	}
	for _, p := range parts[2:] {
		if _, err := base64.RawURLEncoding.DecodeString(p); err != nil {
			t.Errorf("segment %q is not base64url", p)
		}
	}
}

func TestTokensAreDistinct(t *testing.T) {
	h := newHarness(t, "RUNNING")
	if a, b := h.issue(t, 60, allPorts()), h.issue(t, 60, allPorts()); a == b {
		t.Error("two issued tokens are identical")
	}
}

// Recorded: a suspended VM returns a full token rather than a conflict, which
// is the order a client that means to wake a VM by calling it has to work in.
func TestSuspendedVMStillIssuesTokens(t *testing.T) {
	h := newHarness(t, "SUSPENDED")
	rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/auth-token", map[string]any{
		"expirationInMinutes": 60,
		"allowedPorts":        allPorts(),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 against a SUSPENDED VM", rec.Code)
	}
	if tok, _ := doc["authToken"].(map[string]any); tok[HeaderName] == "" {
		t.Error("no token issued")
	}
}

func TestTerminatedVMIssuesNoToken(t *testing.T) {
	h := newHarness(t, "TERMINATED")
	rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/auth-token", map[string]any{
		"expirationInMinutes": 60,
		"allowedPorts":        allPorts(),
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	if msg, _ := doc["message"].(string); !strings.Contains(msg, "has been terminated") {
		t.Errorf("message %q", msg)
	}
}

func TestMissingVMIs404(t *testing.T) {
	h := newHarness(t, "RUNNING")
	h.vms.missing = true
	rec, _ := h.post("/2025-09-09/microvms/"+vmID+"/auth-token", map[string]any{
		"expirationInMinutes": 60,
		"allowedPorts":        allPorts(),
	})
	if rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.Code)
	}
}

// expirationInMinutes and allowedPorts are both required by the model, and
// expiry is documented at a maximum of 60.
func TestAuthTokenRequestValidation(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"no expiry", map[string]any{"allowedPorts": allPorts()}, "expirationInMinutes"},
		{"no ports", map[string]any{"expirationInMinutes": 60}, "allowedPorts"},
		{"empty ports", map[string]any{"expirationInMinutes": 60, "allowedPorts": []any{}}, "allowedPorts"},
		{"expiry zero", map[string]any{"expirationInMinutes": 0, "allowedPorts": allPorts()}, "greater than or equal to 1"},
		{"expiry over max", map[string]any{"expirationInMinutes": 61, "allowedPorts": allPorts()}, "less than or equal to 60"},
		{"port out of range", map[string]any{"expirationInMinutes": 60,
			"allowedPorts": []any{map[string]any{"port": 70000}}}, "between 1 and 65535"},
		{"range inverted", map[string]any{"expirationInMinutes": 60,
			"allowedPorts": []any{map[string]any{"range": map[string]any{"startPort": 900, "endPort": 100}}}},
			"less than or equal to endPort"},
		// PortSpecification is a union: exactly one member may be set.
		{"union with two members", map[string]any{"expirationInMinutes": 60,
			"allowedPorts": []any{map[string]any{"port": 80, "allPorts": map[string]any{}}}}, "Exactly one of"},
		{"union with none", map[string]any{"expirationInMinutes": 60,
			"allowedPorts": []any{map[string]any{}}}, "Exactly one of"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "RUNNING")
			rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/auth-token", c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", rec.Code)
			}
			if got := rec.Header().Get("X-Amzn-Errortype"); got != "ValidationException" {
				t.Errorf("error type %q", got)
			}
			if msg, _ := doc["message"].(string); !strings.Contains(msg, c.want) {
				t.Errorf("message %q, want it to mention %q", msg, c.want)
			}
		})
	}
}

// Without SHELL_INGRESS the recorded rejection stands, ALL_INGRESS
// included: neither the model nor the developer guide names it.
func TestShellAuthTokenWithoutShellIngressIsTheRecordedRejection(t *testing.T) {
	for _, ingress := range [][]string{nil, {"HTTP_INGRESS"}, {"ALL_INGRESS"}, {"NO_INGRESS"}} {
		h := newHarness(t, "RUNNING")
		h.vms.ingress = ingress
		rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token",
			map[string]any{"expirationInMinutes": 60})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: status %d, want 400", ingress, rec.Code)
		}
		if got := rec.Header().Get("X-Amzn-Errortype"); got != "ValidationException" {
			t.Errorf("%v: error type %q, want ValidationException", ingress, got)
		}
		want := "Shell access requires SHELL_INGRESS network connector to be configured on the MicroVM."
		if doc["message"] != want {
			t.Errorf("%v: message %q, want the recorded %q", ingress, doc["message"], want)
		}
	}
}

// #117: SHELL_INGRESS, alone or beside HTTP_INGRESS, lets the shell token
// succeed. The token it issues is a shell token, scoped to this VM.
func TestShellAuthTokenSucceedsWithShellIngress(t *testing.T) {
	for _, ingress := range [][]string{{"SHELL_INGRESS"}, {"HTTP_INGRESS", "SHELL_INGRESS"}} {
		h := newHarness(t, "RUNNING")
		h.vms.ingress = ingress
		rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token",
			map[string]any{"expirationInMinutes": 30})
		if rec.Code != http.StatusOK {
			t.Fatalf("%v: status %d (%s)", ingress, rec.Code, rec.Body.String())
		}
		tok, _ := doc["authToken"].(map[string]any)
		v, _ := tok[HeaderName].(string)
		if len(strings.Split(v, ".")) != 5 {
			t.Fatalf("%v: token %q is not a compact JWE", ingress, v)
		}
		got, valid := h.svc.Validate(v)
		if !valid || !got.Shell || got.VMID != vmID || got.Region != region {
			t.Errorf("%v: issued %+v valid=%v, want a live shell token for this VM", ingress, got, valid)
		}
		if got.Allows(8080) {
			t.Errorf("%v: a shell token grants HTTP ports", ingress)
		}
		h.clk.Advance(31 * time.Minute)
		if _, valid := h.svc.Validate(v); valid {
			t.Errorf("%v: shell token outlived its expiry", ingress)
		}
	}
}

// A shell token issued through the API is refused at the HTTP endpoint,
// whichever way it is presented.
func TestIssuedShellTokenIsRefusedAtTheHTTPEndpoint(t *testing.T) {
	h := newHarness(t, "RUNNING")
	h.vms.ingress = []string{"HTTP_INGRESS", "SHELL_INGRESS"}
	_, doc := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token",
		map[string]any{"expirationInMinutes": 30})
	v := doc["authToken"].(map[string]any)[HeaderName].(string)

	if rec := h.request(v, vmHost, nil); rec.Code != http.StatusForbidden ||
		rec.Body.String() != "Token authentication failed" {
		t.Errorf("header: %d %q, want 403", rec.Code, rec.Body.String())
	}
	if rec := h.request("", vmHost, map[string]string{
		subprotocolHeader: "lambda-microvms, lambda-microvms.authentication." + v,
	}); rec.Code != http.StatusForbidden {
		t.Errorf("subprotocol: %d, want 403", rec.Code)
	}
}

func TestShellAuthTokenOnTerminatedOrMissingVM(t *testing.T) {
	h := newHarness(t, "TERMINATED")
	h.vms.ingress = []string{"SHELL_INGRESS"}
	if rec, _ := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token",
		map[string]any{"expirationInMinutes": 30}); rec.Code != http.StatusBadRequest {
		t.Errorf("terminated: status %d, want 400", rec.Code)
	}
	h = newHarness(t, "RUNNING")
	h.vms.ingress = []string{"SHELL_INGRESS"}
	h.vms.missing = true
	if rec, _ := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token",
		map[string]any{"expirationInMinutes": 30}); rec.Code != http.StatusNotFound {
		t.Errorf("missing: status %d, want 404", rec.Code)
	}
}

// The shell token takes the HTTP token's bounds on expirationInMinutes, 1 to
// 60, so no value can overflow its expiry (#117).
func TestShellAuthTokenExpiryIsBounded(t *testing.T) {
	h := newHarness(t, "RUNNING")
	h.vms.ingress = []string{"SHELL_INGRESS"}
	for _, m := range []int{0, -1, 61, 1 << 40, 153722867281} {
		rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token", map[string]any{"expirationInMinutes": m})
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
			t.Errorf("%d: status %d %s, want 400 ValidationException", m, rec.Code, rec.Body.String())
			continue
		}
		want := "at 'expirationInMinutes' failed to satisfy constraint"
		if msg, _ := doc["message"].(string); !strings.Contains(msg, want) {
			t.Errorf("%d: message %q", m, msg)
		}
	}
	rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token", map[string]any{"expirationInMinutes": 60})
	if rec.Code != http.StatusOK {
		t.Fatalf("60: status %d", rec.Code)
	}
	v := doc["authToken"].(map[string]any)[HeaderName].(string)
	if got, valid := h.svc.Validate(v); !valid || got.ExpiresAt.Sub(got.IssuedAt) != time.Hour {
		t.Errorf("60 minutes issued %+v valid=%v", got, valid)
	}
}

// The HTTP endpoint serves a VM only if it has HTTP ingress: the default,
// HTTP_INGRESS, or ALL_INGRESS. One run with other ingress alone is refused
// as a token that does not authorize the request (#117).
func TestEndpointNeedsHTTPIngress(t *testing.T) {
	for _, c := range []struct {
		ingress []string
		want    int
	}{
		{nil, http.StatusOK},
		{[]string{}, http.StatusOK},
		{[]string{"HTTP_INGRESS"}, http.StatusOK},
		{[]string{"ALL_INGRESS"}, http.StatusOK},
		{[]string{"SHELL_INGRESS", "HTTP_INGRESS"}, http.StatusOK},
		{[]string{"SHELL_INGRESS"}, http.StatusForbidden},
		{[]string{"NO_INGRESS"}, http.StatusForbidden},
	} {
		h := newHarness(t, "RUNNING")
		tok := h.issue(t, 60, allPorts())
		h.vms.ingress = c.ingress
		rec, _ := h.hit(tok, vmHost)
		if rec.Code != c.want {
			t.Errorf("%v: status %d, want %d", c.ingress, rec.Code, c.want)
		}
		if c.want == http.StatusForbidden && rec.Body.String() != "Token authentication failed" {
			t.Errorf("%v: body %q, want the recorded refusal", c.ingress, rec.Body.String())
		}
		if c.want == http.StatusForbidden && h.vms.marker != 0 {
			t.Errorf("%v: the refused request was recorded as traffic", c.ingress)
		}
	}
}

func TestShellAuthTokenStillValidatesExpiry(t *testing.T) {
	h := newHarness(t, "RUNNING")
	rec, doc := h.post("/2025-09-09/microvms/"+vmID+"/shell-auth-token", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	if msg, _ := doc["message"].(string); !strings.Contains(msg, "expirationInMinutes") {
		t.Errorf("message %q, want the required-member error before the shell rejection", msg)
	}
}

func TestEndpointServesRunningVMWithValidToken(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())

	rec, doc := h.hit(tok, vmHost)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
	}
	if doc["microvmId"] != vmID {
		t.Errorf("microvmId %v", doc["microvmId"])
	}
	if doc["stateMarker"] != float64(1) {
		t.Errorf("stateMarker %v, want 1 on the first request", doc["stateMarker"])
	}
	if got := rec.Header().Get("X-M80-State-Marker"); got != "1" {
		t.Errorf("marker header %q, want 1", got)
	}
}

// The marker counts endpoint traffic, which is what makes it evidence the VM
// kept its state rather than being rebuilt.
func TestEndpointAdvancesTheMarker(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	for i := 1; i <= 3; i++ {
		_, doc := h.hit(tok, vmHost)
		if doc["stateMarker"] != float64(i) {
			t.Fatalf("request %d: stateMarker %v", i, doc["stateMarker"])
		}
	}
}

// Recorded: a missing token and an unparseable one are the same failure, and
// both are 403. The 401 m80 used to answer for a missing header was a guess,
// and a reasonable one — a client retrying with a fresh token would want them
// apart — but AWS does not distinguish them.
func TestEndpointRejectsMissingAndBadTokensIdentically(t *testing.T) {
	h := newHarness(t, "RUNNING")
	h.issue(t, 60, allPorts()) // a valid token exists, just not the one presented

	for _, presented := range []string{"", "not-a-token"} {
		rec, _ := h.hit(presented, vmHost)
		if rec.Code != http.StatusForbidden {
			t.Errorf("token %q: status %d, want 403", presented, rec.Code)
		}
		if got := rec.Body.String(); got != "Request missing authentication" {
			t.Errorf("token %q: body %q", presented, got)
		}
	}
}

// A hostname shaped like an endpoint but naming no VM is refused the same way
// a token for the wrong VM is, rather than falling through to the control
// plane's 404. Recorded against a made-up uuid under the real domain.
func TestEndpointUnknownHostRejectsLikeAMismatchedToken(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	h.vms.missing = true

	rec, _ := h.hit(tok, vmHost)
	if rec.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403", rec.Code)
	}
	if got := rec.Body.String(); got != "Token authentication failed" {
		t.Errorf("body %q", got)
	}
}

func TestEndpointRejectsExpiredToken(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	if rec, _ := h.hit(tok, vmHost); rec.Code != http.StatusOK {
		t.Fatalf("token rejected while still valid: %d", rec.Code)
	}

	h.clk.Advance(61 * time.Minute)
	if rec, _ := h.hit(tok, vmHost); rec.Code != http.StatusForbidden {
		t.Errorf("expired token: status %d, want 403", rec.Code)
	}
}

// The recording that once read as "allowedPorts is not enforced" sent no
// port header. AWS routed it to 8080, the default, which the token granted.
// The Host port does not choose the port inside the VM.
func TestEndpointDefaultsTo8080WhateverTheHostPort(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, []any{map[string]any{"port": 8080}})

	for _, host := range []string{vmHost, vmHost + ":443", vmHost + ":8443", vmHost + ":9000"} {
		if rec, _ := h.hit(tok, host); rec.Code != http.StatusOK {
			t.Errorf("host %s: status %d, want 200", host, rec.Code)
		}
	}
	nine := h.issue(t, 60, []any{map[string]any{"port": 9000}})
	if rec, _ := h.hit(nine, vmHost+":9000"); rec.Code != http.StatusForbidden {
		t.Errorf("a 9000-only token with no port named: status %d, want 403, since the request goes to 8080", rec.Code)
	}
}

// request calls the endpoint by hostname with extra headers.
func (h *harness) request(token, host string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://"+host+"/", nil)
	r.Host = host
	if token != "" {
		r.Header.Set(HeaderName, token)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	return rec
}

// #114: the port comes from X-aws-proxy-port, then the WebSocket
// subprotocol, then 8080, and must be in the token's grant.
func TestEndpointPortSelectionAndGrant(t *testing.T) {
	h := newHarness(t, "RUNNING")
	only8080 := h.issue(t, 60, []any{map[string]any{"port": 8080}})
	rng := h.issue(t, 60, []any{map[string]any{"range": map[string]any{"startPort": 9000, "endPort": 9010}}})
	all := h.issue(t, 60, allPorts())
	const sp = subprotocolHeader

	cases := []struct {
		name    string
		token   string
		headers map[string]string
		want    int
	}{
		{"default port granted", only8080, nil, 200},
		{"header names granted port", only8080, map[string]string{PortHeader: "8080"}, 200},
		{"header names port outside grant", only8080, map[string]string{PortHeader: "9000"}, 403},
		{"hook port excluded from grant", only8080, map[string]string{PortHeader: "9001"}, 403},
		{"range start", rng, map[string]string{PortHeader: "9000"}, 200},
		{"range end", rng, map[string]string{PortHeader: "9010"}, 200},
		{"past range end", rng, map[string]string{PortHeader: "9011"}, 403},
		{"range token on default port", rng, nil, 403},
		{"all ports, any port", all, map[string]string{PortHeader: "65535"}, 200},
		{"subprotocol port outside grant", only8080, map[string]string{sp: "lambda-microvms, lambda-microvms.port.9000"}, 403},
		{"subprotocol port granted", rng, map[string]string{sp: "lambda-microvms, lambda-microvms.port.9005"}, 200},
		// The header outranks the subprotocol, both ways round.
		{"header granted, subprotocol not", only8080, map[string]string{PortHeader: "8080", sp: "lambda-microvms, lambda-microvms.port.9000"}, 200},
		{"header not granted, subprotocol granted", only8080, map[string]string{PortHeader: "9000", sp: "lambda-microvms, lambda-microvms.port.8080"}, 403},
		// The app's own subprotocols pass untouched.
		{"app subprotocol alongside", only8080, map[string]string{sp: "graphql-ws"}, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := h.request(c.token, vmHost, c.headers)
			if rec.Code != c.want {
				t.Fatalf("status %d (%q), want %d", rec.Code, rec.Body.String(), c.want)
			}
			if c.want == 403 && rec.Body.String() != "Token authentication failed" {
				t.Errorf("body %q", rec.Body.String())
			}
		})
	}
}

// A malformed port header or subprotocol is 400, before the token is
// judged, so a request carrying no token at all still gets 400.
func TestEndpointMalformedPortIs400(t *testing.T) {
	const sp = subprotocolHeader
	malformed := []map[string]string{
		{PortHeader: ""},
		{PortHeader: "abc"},
		{PortHeader: "0"},
		{PortHeader: "65536"},
		{PortHeader: "-1"},
		{PortHeader: "+8080"},
		{PortHeader: "08080"},
		{PortHeader: "8080 "},
		{PortHeader: "80.5"},
		{PortHeader: "8080,9000"},
		{PortHeader: "99999999999999999999"},
		{sp: "lambda-microvms, lambda-microvms.port.abc"},
		{sp: "lambda-microvms, lambda-microvms.port."},
		{sp: "lambda-microvms, lambda-microvms.port.0"},
		{sp: "lambda-microvms, lambda-microvms.port.8080, lambda-microvms.port.9000"},
		{sp: "lambda-microvms, lambda-microvms.port.8080, lambda-microvms.port.8080"},
		{sp: "lambda-microvms.port.8080"},
		{sp: "lambda-microvms, lambda-microvms.authentication."},
		{sp: "lambda-microvms, lambda-microvms.ports.8080"},
		{sp: "LAMBDA-MICROVMS.PORT.9000"},
		{sp: "lambda-microvms, Lambda-Microvms.Port.9000"},
	}
	for _, withToken := range []bool{true, false} {
		for _, headers := range malformed {
			h := newHarness(t, "RUNNING")
			tok := ""
			if withToken {
				tok = h.issue(t, 60, allPorts())
			}
			rec := h.request(tok, vmHost, headers)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("token=%v %v: status %d (%q), want 400", withToken, headers, rec.Code, rec.Body.String())
			}
		}
	}

	// The header given twice is malformed too, even when both agree.
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	r := httptest.NewRequest("GET", "http://"+vmHost+"/", nil)
	r.Host = vmHost
	r.Header.Set(HeaderName, tok)
	r.Header.Add(PortHeader, "8080")
	r.Header.Add(PortHeader, "8080")
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("port header twice: status %d, want 400", rec.Code)
	}
}

// A WebSocket client that cannot set headers passes the token as a
// subprotocol, beside the base protocol.
func TestEndpointAcceptsTokenAsSubprotocol(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, []any{map[string]any{"port": 9000}})
	const sp = subprotocolHeader

	rec := h.request("", vmHost, map[string]string{
		"Upgrade": "websocket", "Connection": "Upgrade",
		sp: "lambda-microvms, lambda-microvms.authentication." + tok + ", lambda-microvms.port.9000",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%q), want 200", rec.Code, rec.Body.String())
	}

	// Several Sec-WebSocket-Protocol lines read as one list.
	r := httptest.NewRequest("GET", "http://"+vmHost+"/", nil)
	r.Host = vmHost
	r.Header.Add(sp, "lambda-microvms")
	r.Header.Add(sp, "lambda-microvms.authentication."+tok)
	r.Header.Add(sp, "lambda-microvms.port.9000")
	rec = httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("split header: status %d, want 200", rec.Code)
	}

	// The same token on the default port is outside its grant.
	rec = h.request("", vmHost, map[string]string{sp: "lambda-microvms, lambda-microvms.authentication." + tok})
	if rec.Code != http.StatusForbidden {
		t.Errorf("default port: status %d, want 403", rec.Code)
	}

	// The token subprotocol without the base protocol is malformed.
	rec = h.request("", vmHost, map[string]string{sp: "lambda-microvms.authentication." + tok + ", lambda-microvms.port.9000"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("no base protocol: status %d, want 400", rec.Code)
	}
}

// A request carrying two tokens is ambiguous, and refused rather than judged
// on whichever one a reader happens to pick.
func TestEndpointRefusesDisagreeingTokens(t *testing.T) {
	h := newHarness(t, "RUNNING")
	mine := h.issue(t, 60, allPorts())
	other := h.svc.Issue(region, "microvm-99999999-9999-4999-8999-999999999999", time.Hour, true, nil, false)
	const sp = subprotocolHeader

	for name, c := range map[string]struct{ header, sub string }{
		"header mine, subprotocol other's": {mine, other.Value},
		"header other's, subprotocol mine": {other.Value, mine},
		"header junk, subprotocol mine":    {"not-a-token", mine},
	} {
		rec := h.request(c.header, vmHost, map[string]string{sp: "lambda-microvms, lambda-microvms.authentication." + c.sub})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	// Two token subprotocols, even the same one twice.
	rec := h.request("", vmHost, map[string]string{sp: "lambda-microvms, lambda-microvms.authentication." + mine +
		", lambda-microvms.authentication." + mine})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("token subprotocol twice: status %d, want 400", rec.Code)
	}
	// The same token both ways is one token.
	rec = h.request(mine, vmHost, map[string]string{sp: "lambda-microvms, lambda-microvms.authentication." + mine})
	if rec.Code != http.StatusOK {
		t.Errorf("same token both ways: status %d, want 200", rec.Code)
	}
	// The auth header twice.
	r := httptest.NewRequest("GET", "http://"+vmHost+"/", nil)
	r.Host = vmHost
	r.Header.Add(HeaderName, mine)
	r.Header.Add(HeaderName, other.Value)
	rr := httptest.NewRecorder()
	h.srv.ServeHTTP(rr, r)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("auth header twice: status %d, want 400", rr.Code)
	}
}

// Another VM's token stays refused whichever port it names or grants.
func TestEndpointOtherVMsTokenRefusedOnEveryPortPath(t *testing.T) {
	h := newHarness(t, "RUNNING")
	other := h.svc.Issue(region, "microvm-99999999-9999-4999-8999-999999999999", time.Hour, true, nil, false)
	for _, headers := range []map[string]string{
		nil,
		{PortHeader: "8080"},
		{subprotocolHeader: "lambda-microvms, lambda-microvms.port.8080"},
	} {
		rec := h.request(other.Value, vmHost, headers)
		if rec.Code != http.StatusForbidden || rec.Body.String() != "Token authentication failed" {
			t.Errorf("%v: %d %q, want 403", headers, rec.Code, rec.Body.String())
		}
	}
	rec := h.request("", vmHost, map[string]string{subprotocolHeader: "lambda-microvms, lambda-microvms.authentication." + other.Value})
	if rec.Code != http.StatusForbidden {
		t.Errorf("subprotocol: status %d, want 403", rec.Code)
	}
}

// The path-prefix form applies the same port rules.
func TestEndpointPathPrefixEnforcesPorts(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, []any{map[string]any{"port": 8080}})
	for port, want := range map[string]int{"8080": 200, "9000": 403, "x": 400} {
		r := httptest.NewRequest("GET", PathPrefix+vmID+"/", nil)
		r.Header.Set(HeaderName, tok)
		r.Header.Set(PortHeader, port)
		rec := httptest.NewRecorder()
		h.srv.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Errorf("port %s: status %d, want %d", port, rec.Code, want)
		}
	}
}

// A token is scoped to the VM it was issued for.
func TestEndpointRejectsAnotherVMsToken(t *testing.T) {
	h := newHarness(t, "RUNNING")
	other := h.svc.Issue(region, "microvm-99999999-9999-4999-8999-999999999999",
		time.Hour, true, nil, false)
	if rec, _ := h.hit(other.Value, vmHost); rec.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403 for another VM's token", rec.Code)
	}
}

func TestEndpointRejectsShellToken(t *testing.T) {
	h := newHarness(t, "RUNNING")
	shell := h.svc.Issue(region, vmID, time.Hour, true, nil, true)
	if rec, _ := h.hit(shell.Value, vmHost); rec.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403 for a shell token on the HTTP endpoint", rec.Code)
	}
}

// The auto-resume path, and the one guess that turned out right: calling a
// suspended VM's endpoint wakes it when its idle policy allows, and the VM
// reads RUNNING afterwards.
func TestEndpointAutoResumesSuspendedVM(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	h.vms.state, h.vms.autoResume = "SUSPENDED", true

	rec, doc := h.hit(tok, vmHost)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 with auto-resume enabled", rec.Code)
	}
	if h.vms.woken != 1 {
		t.Errorf("woken %d times, want 1", h.vms.woken)
	}
	if doc["state"] != "RUNNING" {
		t.Errorf("state %v, want RUNNING after the wake", doc["state"])
	}
}

func TestEndpointRefusesSuspendedVMWithoutAutoResume(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	h.vms.state, h.vms.autoResume = "SUSPENDED", false

	rec, _ := h.hit(tok, vmHost)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body %q, want empty", rec.Body.String())
	}
	if h.vms.woken != 0 {
		t.Error("woke a VM whose idle policy does not allow it")
	}
}

// A terminated VM answers 502 with an empty body, not the 410 m80 guessed.
// PENDING is not recorded and shares the answer, since every unavailable VM
// that was observed gave this one.
func TestEndpointOnUnavailableVMIsBadGateway(t *testing.T) {
	for _, state := range []string{"TERMINATED", "PENDING"} {
		h := newHarness(t, "RUNNING")
		tok := h.issue(t, 60, allPorts())
		h.vms.state = state

		rec, _ := h.hit(tok, vmHost)
		if rec.Code != http.StatusBadGateway {
			t.Errorf("%s: status %d, want 502", state, rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Errorf("%s: body %q, want empty", state, rec.Body.String())
		}
	}
}

// The path-prefix form exists so a caller can reach the endpoint without
// forging a Host header or overriding DNS.
func TestEndpointReachableByPathPrefix(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())

	r := httptest.NewRequest("GET", PathPrefix+vmID+"/anything", nil)
	r.Header.Set(HeaderName, tok)
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
	}
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	if doc["microvmId"] != vmID {
		t.Errorf("microvmId %v", doc["microvmId"])
	}
}

// A host that is not a VM endpoint has to fall through to the control plane,
// or the intercept would swallow the whole API.
func TestControlPlaneStillReachable(t *testing.T) {
	h := newHarness(t, "RUNNING")
	r := httptest.NewRequest("GET", "/_m80/health", nil)
	r.Host = "localhost:4290"
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("health: status %d, the endpoint intercept swallowed it", rec.Code)
	}
}

func TestUnknownEndpointHostFallsThrough(t *testing.T) {
	h := newHarness(t, "RUNNING")
	r := httptest.NewRequest("GET", "/", nil)
	r.Host = "somewhere-else.lambda-microvm.us-east-1.on.aws"
	h.vms.missing = true
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, r)
	// No VM endpoint and no control-plane route: the mux answers, not the stub.
	if rec.Code == http.StatusOK {
		t.Errorf("status %d, want the control-plane mux to reject it", rec.Code)
	}
}

// The stub stands in for the user's own image, so its body has to be theirs.
func TestStubBodyIsConfigurable(t *testing.T) {
	h := newHarness(t, "RUNNING")
	tok := h.issue(t, 60, allPorts())
	h.ep.SetBody([]byte(`{"mine":true}`))

	rec, doc := h.hit(tok, vmHost)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if doc["mine"] != true {
		t.Errorf("body %v, want the configured payload", doc)
	}
	// The marker still has to reach a caller who replaced the body.
	if got := rec.Header().Get("X-M80-State-Marker"); got != "1" {
		t.Errorf("marker header %q, want it present alongside a custom body", got)
	}
}
