package tokens

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestCertificateName(t *testing.T) {
	for in, want := range map[string]string{
		vmHost:                                "*.lambda-microvm.us-east-1.on.aws",
		"x.lambda-microvm.eu-west-2.on.aws":   "*.lambda-microvm.eu-west-2.on.aws",
		"X.Lambda-MicroVM.EU-WEST-2.on.aws.":  "*.lambda-microvm.eu-west-2.on.aws",
		"":                                    "localhost",
		"localhost":                           "localhost",
		"m80.kube-microvm.svc.cluster.local":  "localhost",
		"a.b.lambda-microvm.us-east-1.on.aws": "localhost",
		".lambda-microvm.us-east-1.on.aws":    "localhost",
	} {
		if got := CertificateName(in); got != want {
			t.Errorf("CertificateName(%q) = %q, want %q", in, got, want)
		}
	}
}

// serveTLS starts the harness's server on a loopback TLS listener, as main
// does under -vm-tls-addr, and returns its address.
func serveTLS(t *testing.T, h *harness) string {
	t.Helper()
	cfg, err := TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h.srv, TLSConfig: cfg}
	go func() { _ = srv.ServeTLS(l, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return l.Addr().String()
}

// A client that resolves every name to addr, as the harness's DNS does, and
// skips verification, as curl -k does.
func clientVia(addr string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
}

func TestEndpointOverTLSServesTheVM(t *testing.T) {
	h := newHarness(t, "RUNNING")
	h.ep.SetBody([]byte(`{"status":"ok"}`))
	tok := h.issue(t, 60, allPorts())
	addr := serveTLS(t, h)

	req, _ := http.NewRequest("GET", "https://"+vmHost+"/", nil)
	req.Header.Set(HeaderName, tok)
	resp, err := clientVia(addr).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"status":"ok"`) {
		t.Errorf("body %q", body)
	}
	if got := resp.Header.Get("X-M80-State-Marker"); got != "1" {
		t.Errorf("marker header %q, want 1", got)
	}
}

// The TLS listener answers what the HTTP one does, rejections included.
func TestEndpointOverTLSRejectsAMissingToken(t *testing.T) {
	h := newHarness(t, "RUNNING")
	addr := serveTLS(t, h)

	resp, err := clientVia(addr).Get("https://" + vmHost + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || string(body) != "Request missing authentication" {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}

func TestEndpointOverTLSStillReachesTheControlPlane(t *testing.T) {
	h := newHarness(t, "RUNNING")
	addr := serveTLS(t, h)

	resp, err := clientVia(addr).Get("https://localhost/_m80/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health: %d, %v", resp.StatusCode, err)
	}
}

// The certificate names the region's wildcard, so a client that trusts it
// verifies any VM's hostname in that region, and only that region.
func TestTLSCertificateCoversTheRegionWildcard(t *testing.T) {
	h := newHarness(t, "RUNNING")
	addr := serveTLS(t, h)

	conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: vmHost, InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	leaf := conn.ConnectionState().PeerCertificates[0]
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: vmHost, Roots: pool}); err != nil {
		t.Errorf("does not verify for %s: %v", vmHost, err)
	}
	other := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee.lambda-microvm.eu-west-1.on.aws"
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: other, Roots: pool}); err == nil {
		t.Errorf("a us-east-1 certificate verifies for %s", other)
	}
}

// One certificate per name, minted once: a second handshake for the same
// region gets the same certificate back.
func TestTLSCertificatesAreCachedPerRegion(t *testing.T) {
	cfg, err := TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, _ := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: vmHost})
	b, _ := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.lambda-microvm.us-east-1.on.aws"})
	c, _ := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.lambda-microvm.eu-west-1.on.aws"})
	if a != b {
		t.Error("two hosts in one region got different certificates")
	}
	if a == c {
		t.Error("two regions got the same certificate")
	}
}
