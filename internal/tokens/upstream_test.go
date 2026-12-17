package tokens

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// app is a stand-in for the user's server: it records what reached it.
type app struct {
	*httptest.Server
	mu   sync.Mutex
	seen []*http.Request
	body []string
}

func newApp(t *testing.T, h http.HandlerFunc) *app {
	t.Helper()
	a := &app{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.seen = append(a.seen, r.Clone(r.Context()))
		a.body = append(a.body, string(raw))
		a.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("X-App", "yes")
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, "from the app "+r.URL.RequestURI())
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *app) requests() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*http.Request(nil), a.seen...)
}

func (a *app) port(t *testing.T) int {
	t.Helper()
	u, _ := url.Parse(a.URL)
	n, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

const appImage = "my-app"

// proxied is a harness whose VM runs appImage, mapped to addr, and served
// on a real listener so upgrades can be hijacked.
func proxied(t *testing.T, state, addr string) (*harness, *httptest.Server) {
	t.Helper()
	h := newHarness(t, state)
	ups := Upstreams{}
	if err := ups.Set(appImage + "=" + addr); err != nil {
		t.Fatal(err)
	}
	h.ep.SetUpstreams(ups, func(reg, id string) (string, bool) {
		return appImage, reg == region && id == vmID
	})
	front := httptest.NewServer(h.srv)
	t.Cleanup(front.Close)
	return h, front
}

func send(t *testing.T, front *httptest.Server, method, path, body string, headers map[string]string) *http.Response {
	t.Helper()
	r, err := http.NewRequest(method, front.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	resp, err := front.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestUpstreamsFlagParsing(t *testing.T) {
	for _, bad := range []string{"", "img", "=localhost:1", "img=localhost", "img=:3000",
		"img=localhost:0", "img=localhost:65536", "img=localhost:03000", "img=localhost:http"} {
		if err := (Upstreams{}).Set(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	ups := Upstreams{}
	for _, good := range []string{"a=localhost:3000", "b=[::1]:9000", "c=app.internal:80"} {
		if err := ups.Set(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	if err := ups.Set("a=localhost:4000"); err == nil {
		t.Error("an image named twice was accepted")
	}
	if got := ups.String(); got != "a=localhost:3000,b=[::1]:9000,c=app.internal:80" {
		t.Errorf("String() = %q", got)
	}
}

func TestUpstreamPortMapping(t *testing.T) {
	up := upstream{host: "localhost", port: 3000}
	for port, want := range map[int]string{8080: "localhost:3000", 9000: "localhost:9000", 3000: "localhost:3000"} {
		if got := up.address(port); got != want {
			t.Errorf("port %d goes to %s, want %s", port, got, want)
		}
	}
}

// HTTP traffic reaches the app by either form of address, with the
// endpoint's own headers gone and everything else as the client sent it.
func TestProxyForwardsHTTP(t *testing.T) {
	a := newApp(t, nil)
	h, front := proxied(t, "RUNNING", a.Listener.Addr().String())
	tok := h.issue(t, 60, allPorts())

	for _, c := range []struct {
		name, path string
		headers    map[string]string
		wantURI    string
	}{
		{"path prefix", PathPrefix + vmID + "/api/items?x=1", nil, "/api/items?x=1"},
		{"path prefix root", PathPrefix + vmID, nil, "/"},
		{"hostname", "/api/items?x=1", map[string]string{"Host": vmHost}, "/api/items?x=1"},
	} {
		headers := map[string]string{HeaderName: tok, PortHeader: "8080", "X-Mine": "kept"}
		for k, v := range c.headers {
			headers[k] = v
		}
		resp := send(t, front, "POST", c.path, "payload", headers)
		body := readAll(t, resp)
		if resp.StatusCode != http.StatusTeapot || resp.Header.Get("X-App") != "yes" {
			t.Fatalf("%s: status %d, X-App %q; the app's answer did not come back", c.name, resp.StatusCode, resp.Header.Get("X-App"))
		}
		if body != "from the app "+c.wantURI {
			t.Errorf("%s: body %q", c.name, body)
		}
	}

	seen := a.requests()
	if len(seen) != 3 {
		t.Fatalf("app saw %d requests, want 3", len(seen))
	}
	for i, r := range seen {
		if r.Method != "POST" || a.body[i] != "payload" {
			t.Errorf("request %d: %s with body %q", i, r.Method, a.body[i])
		}
		if r.Header.Get(HeaderName) != "" || r.Header.Get(PortHeader) != "" {
			t.Errorf("request %d: the endpoint's headers reached the app: %v", i, r.Header)
		}
		if r.Header.Get("X-Mine") != "kept" {
			t.Errorf("request %d: the client's own header was dropped", i)
		}
	}
	if seen[2].Host != vmHost {
		t.Errorf("app saw Host %q, want the endpoint hostname", seen[2].Host)
	}
}

// The selected port picks the upstream's: 8080 goes to the flag's port, any
// other to that port on the same host.
func TestProxyPortSelectsUpstreamPort(t *testing.T) {
	main := newApp(t, nil)
	other := newApp(t, nil)
	h, front := proxied(t, "RUNNING", main.Listener.Addr().String())
	tok := h.issue(t, 60, allPorts())

	send(t, front, "GET", PathPrefix+vmID+"/", "", map[string]string{HeaderName: tok})
	send(t, front, "GET", PathPrefix+vmID+"/", "", map[string]string{
		HeaderName: tok, PortHeader: strconv.Itoa(other.port(t)),
	})
	if n := len(main.requests()); n != 1 {
		t.Errorf("flag's port got %d requests, want the default-port one", n)
	}
	if n := len(other.requests()); n != 1 {
		t.Errorf("port %d got %d requests, want the one that named it", other.port(t), n)
	}
}

// Every refusal answers as it does without the proxy, and the app never
// hears of the request.
func TestProxyNeverReachedWhenAChecksFails(t *testing.T) {
	a := newApp(t, nil)
	h, front := proxied(t, "RUNNING", a.Listener.Addr().String())
	tok := h.issue(t, 60, []any{map[string]any{"port": 8080}})
	otherVM := "microvm-99999999-2222-4333-8444-555555555555"
	other := h.svc.Issue(region, otherVM, time.Hour, true, nil, false)
	shell := h.svc.Issue(region, vmID, time.Hour, true, nil, true)

	path := PathPrefix + vmID + "/"
	for _, c := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"no token", nil, http.StatusForbidden},
		{"unknown token", map[string]string{HeaderName: "not-a-token"}, http.StatusForbidden},
		{"another VM's token", map[string]string{HeaderName: other.Value}, http.StatusForbidden},
		{"shell token", map[string]string{HeaderName: shell.Value}, http.StatusForbidden},
		{"port outside the grant", map[string]string{HeaderName: tok, PortHeader: "9000"}, http.StatusForbidden},
		{"malformed port", map[string]string{HeaderName: tok, PortHeader: "0"}, http.StatusBadRequest},
	} {
		resp := send(t, front, "GET", path, "", c.headers)
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
	for _, state := range []string{"TERMINATED", "PENDING", "SUSPENDED"} {
		h.vms.state, h.vms.autoResume = state, false
		resp := send(t, front, "GET", path, "", map[string]string{HeaderName: tok})
		if resp.StatusCode != http.StatusBadGateway || readAll(t, resp) != "" {
			t.Errorf("%s: status %d, want the empty 502", state, resp.StatusCode)
		}
	}
	if n := len(a.requests()); n != 0 {
		t.Fatalf("the app saw %d requests that failed a check", n)
	}
}

// A suspended VM with auto-resume wakes first, then the request goes on.
func TestProxyWakesSuspendedVMFirst(t *testing.T) {
	a := newApp(t, nil)
	h, front := proxied(t, "RUNNING", a.Listener.Addr().String())
	tok := h.issue(t, 60, allPorts())
	h.vms.state, h.vms.autoResume = "SUSPENDED", true

	resp := send(t, front, "GET", PathPrefix+vmID+"/", "", map[string]string{HeaderName: tok})
	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("status %d, want the app's", resp.StatusCode)
	}
	if h.vms.woken != 1 || h.vms.state != "RUNNING" {
		t.Errorf("woken %d, state %s", h.vms.woken, h.vms.state)
	}
}

func TestProxyUnreachableUpstreamIsBadGateway(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	h, front := proxied(t, "RUNNING", addr)
	tok := h.issue(t, 60, allPorts())

	resp := send(t, front, "GET", PathPrefix+vmID+"/", "", map[string]string{HeaderName: tok})
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d, want 502", resp.StatusCode)
	}
	if body := readAll(t, resp); body != "" {
		t.Errorf("body %q, want empty", body)
	}
}

// With no mapping for the VM's image, or none at all, the endpoint answers
// exactly as it does without the flag.
func TestProxyOffLeavesTheStubUntouched(t *testing.T) {
	a := newApp(t, nil)
	answer := func(setup func(*harness)) (int, http.Header, string) {
		h := newHarness(t, "RUNNING")
		setup(h)
		tok := h.issue(t, 60, allPorts())
		rec := h.request(tok, vmHost, map[string]string{
			PortHeader: "8080", subprotocolHeader: "lambda-microvms, chat",
		})
		return rec.Code, rec.Header(), rec.Body.String()
	}
	wantCode, wantHeader, wantBody := answer(func(*harness) {})
	for name, setup := range map[string]func(*harness){
		"empty flag": func(h *harness) {
			h.ep.SetUpstreams(Upstreams{}, func(string, string) (string, bool) { return appImage, true })
		},
		"another image mapped": func(h *harness) {
			ups := Upstreams{}
			_ = ups.Set("someone-else=" + a.Listener.Addr().String())
			h.ep.SetUpstreams(ups, func(string, string) (string, bool) { return appImage, true })
		},
	} {
		code, header, body := answer(setup)
		if code != wantCode || body != wantBody || len(header) != len(wantHeader) {
			t.Errorf("%s: %d %v %q, want %d %v %q", name, code, header, body, wantCode, wantHeader, wantBody)
		}
		for k := range wantHeader {
			if header.Get(k) != wantHeader.Get(k) {
				t.Errorf("%s: header %s %q, want %q", name, k, header.Get(k), wantHeader.Get(k))
			}
		}
	}
	if n := len(a.requests()); n != 0 {
		t.Errorf("the app saw %d requests with the proxy off for its image", n)
	}
}

// A real WebSocket upgrade, token and port carried as subprotocols, goes
// through to the app with those two subprotocols gone and the rest of the
// handshake intact, and the tunnel carries bytes both ways.
func TestProxyForwardsWebSocket(t *testing.T) {
	var (
		mu   sync.Mutex
		seen http.Header
	)
	a := newApp(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "not an upgrade", http.StatusBadRequest)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + acceptKey(r.Header.Get("Sec-WebSocket-Key")) + "\r\n" +
			"Sec-WebSocket-Protocol: chat\r\n\r\n")
		_ = rw.Flush()
		// Echo until the client hangs up.
		_, _ = io.Copy(conn, rw)
	})
	h, front := proxied(t, "RUNNING", a.Listener.Addr().String())
	tok := h.issue(t, 60, allPorts())

	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	_, err = io.WriteString(conn, "GET "+PathPrefix+vmID+"/ws HTTP/1.1\r\nHost: "+front.Listener.Addr().String()+"\r\n"+
		"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: "+key+"\r\n"+
		"Sec-WebSocket-Protocol: lambda-microvms, "+subprotocolAuth+tok+", "+subprotocolPort+"8080, chat\r\n"+
		"Sec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d, want 101", resp.StatusCode)
	}
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != acceptKey(key) {
		t.Errorf("Sec-WebSocket-Accept %q", got)
	}
	if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "chat" {
		t.Errorf("Sec-WebSocket-Protocol %q, want the app's choice", got)
	}

	if _, err := io.WriteString(conn, "ping through the tunnel"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("ping through the tunnel"))
	if _, err := io.ReadFull(br, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != "ping through the tunnel" {
		t.Errorf("echo %q", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if p := seen.Get("Sec-WebSocket-Protocol"); p != "lambda-microvms, chat" {
		t.Errorf("app saw subprotocols %q, want the token and port ones gone", p)
	}
	if strings.Contains(strings.Join(seen.Values("Sec-WebSocket-Protocol"), ","), tok) {
		t.Error("the token reached the app")
	}
	if seen.Get("Sec-WebSocket-Key") != key || seen.Get("Sec-WebSocket-Version") != "13" ||
		seen.Get("Sec-WebSocket-Extensions") != "permessage-deflate" {
		t.Errorf("handshake not intact: %v", seen)
	}
}

func TestStripSubprotocols(t *testing.T) {
	h := http.Header{}
	h.Add(subprotocolHeader, subprotocolAuth+"tok, lambda-microvms")
	h.Add(subprotocolHeader, subprotocolPort+"9000")
	stripSubprotocols(h)
	if got := h.Values(subprotocolHeader); len(got) != 1 || got[0] != "lambda-microvms" {
		t.Errorf("got %q", got)
	}
	h = http.Header{}
	h.Set(subprotocolHeader, subprotocolAuth+"tok")
	stripSubprotocols(h)
	if _, ok := h[subprotocolHeader]; ok {
		t.Error("an emptied header was left behind")
	}
}

func acceptKey(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}
