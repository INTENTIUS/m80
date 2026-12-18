package tokens

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HeaderName is the header a client presents on the VM endpoint. The model
// calls the response member a map of auth token keys to values precisely so a
// scheme can return several; the recorded scheme returns this one.
const HeaderName = "X-aws-proxy-auth"

// PathPrefix is the second way to reach a VM's endpoint. The first is the
// hostname the control plane hands out, which is the real thing a client
// uses; this exists because reaching it against a local m80 means overriding
// DNS or forging a Host header, and a test harness should not have to.
const PathPrefix = "/_m80/vm/"

// PortHeader names the port inside the VM a request is for. The developer
// guide's order is this header, then the WebSocket subprotocol, then 8080.
const PortHeader = "X-aws-proxy-port"

// defaultPort is where a request naming no port goes. The Host header's port
// plays no part: it is the port the client reached the endpoint on, not the
// one inside the VM.
const defaultPort = 8080

// The WebSocket subprotocols a client that cannot set headers uses instead:
// the base protocol, then one carrying the token and one carrying the port.
// The names come from the developer guide's WebSocket example.
const (
	subprotocolHeader = "Sec-WebSocket-Protocol"
	subprotocolBase   = "lambda-microvms"
	subprotocolAuth   = "lambda-microvms.authentication."
	subprotocolPort   = "lambda-microvms.port."
)

// Endpoint serves the per-VM stub.
//
// Every answer here was a guess until the vm-endpoint scenario recorded them
// against real AWS (#42), which needed the runner to be able to address a
// host that is not the control plane. Four of the nine guesses were wrong,
// and the table now reads:
//
//	Situation                              answers      recorded as
//	-----------------------------------------------------------------------
//	no token header                         403          "Request missing
//	                                                     authentication"
//	token unparseable or unknown            403          the same body: an
//	                                                     undecryptable token
//	                                                     reads as no token
//	token for another VM                    403          "Token authentication
//	                                                     failed"
//	unknown endpoint host                   403          the same as another
//	                                                     VM's token — the host
//	                                                     names no VM, so no
//	                                                     token can match it
//	no port named, token grants only 8080   200          the request went to
//	                                                     8080, which the token
//	                                                     grants
//	VM SUSPENDED, autoResumeEnabled         200          the VM is RUNNING
//	                                                     afterwards; calling
//	                                                     the endpoint does wake
//	                                                     it
//	VM SUSPENDED, no autoResumeEnabled      502, empty
//	VM TERMINATED                           502, empty
//	VM RUNNING, token good                  200          the image's own app
//
// Bodies are plain text, not the modeled error shape, which fits: this is a
// proxy in front of the VM rather than the control plane.
//
// The 8080-only row once read as "allowedPorts is not enforced". The
// recording sent no port header, so AWS routed it to 8080, the default, and
// the token granted that. The developer guide says a port outside the grant
// gets 403 and a malformed port header or subprotocol gets 400, and m80 now
// does both (#114). Neither is recorded yet.
//
// UNRECORDED: endpoint-pending-vm — extrapolate
// UNRECORDED: endpoint-shell-token — extrapolate
//
// Two situations stay guesses because nothing recorded reaches them. A
// PENDING VM answers as an unavailable one, 502 with an empty body, on the
// grounds that every unavailable case AWS was observed on answers that way.
// A shell token presented to the HTTP endpoint is refused as a token that
// does not match. A recording needs a VM run with SHELL_INGRESS.
type Endpoint struct {
	svc *Service
	vms VMSource

	mu   sync.RWMutex
	body []byte
	// upstreams and imageOf are set by -vm-upstream; nil leaves every VM on
	// the stub.
	upstreams Upstreams
	imageOf   ImageOf
}

// NewEndpoint returns the stub. body is the payload a successful request
// gets, and may be nil for the built-in default.
func NewEndpoint(svc *Service, source VMSource, body []byte) *Endpoint {
	return &Endpoint{svc: svc, vms: source, body: body}
}

// SetBody replaces the stub payload. The endpoint is a stand-in for whatever
// the user's own image would serve, so what it returns has to be theirs.
func (e *Endpoint) SetBody(body []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.body = body
}

// Intercept is the hook api.Server consults before its route table. It
// reports whether it served the request.
func (e *Endpoint) Intercept(w http.ResponseWriter, r *http.Request) bool {
	region, id, ok := e.route(r)
	if !ok {
		return false
	}
	e.serve(w, r, region, id)
	return true
}

// route decides whether a request is for a VM endpoint at all, by hostname or
// by path prefix, and returns the VM it names.
func (e *Endpoint) route(r *http.Request) (region, id string, ok bool) {
	if strings.HasPrefix(r.URL.Path, PathPrefix) {
		rest := strings.TrimPrefix(r.URL.Path, PathPrefix)
		vmID := rest
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			vmID = rest[:i]
		}
		if vmID == "" {
			return "", "", false
		}
		reg, found := e.vms.LookupID(vmID)
		if !found {
			// Claim the request anyway: the caller clearly meant an endpoint,
			// and falling through to the control-plane mux would answer 404
			// for the wrong reason.
			return "", vmID, true
		}
		return reg, vmID, true
	}
	reg, vmID, found := e.vms.LookupEndpoint(r.Host)
	if !found {
		if e.vms.IsEndpointHost(r.Host) {
			// Shaped like an endpoint but naming no VM. Claim it: serve
			// answers as it does for a token that matches nothing, which is
			// what was recorded.
			return "", "", true
		}
		return "", "", false
	}
	return reg, vmID, true
}

// target is what a request asks of the endpoint: the token it presents and
// the port inside the VM it wants.
type target struct {
	token string
	port  int
}

// UNRECORDED: endpoint-malformed-port — follow-the-guide
// The guide answers 400 for "an invalid port header or WebSocket
// subprotocol" and says no more, so what counts as invalid is m80's, and it
// leans to refusing: a port that is not plain decimal 1 to 65535 (no sign, no
// leading zero, no list), the header sent twice, a port or token subprotocol
// given twice or without the base "lambda-microvms", any other subprotocol in
// Lambda's namespace, and a header token that differs from the subprotocol
// one. Subprotocols are read whenever the header is present, upgrade or not.
// The body is the status text; AWS's was never recorded.
//
// parseTarget reports false for a request that is malformed in any of those
// ways. It does not judge the token: that is serve's job.
func parseTarget(r *http.Request) (target, bool) {
	var (
		base, hasSubToken, hasSubPort bool
		subToken                      string
		subPort                       int
	)
	for _, v := range r.Header.Values(subprotocolHeader) {
		for _, p := range strings.Split(v, ",") {
			p = strings.TrimSpace(p)
			switch {
			case p == "":
			case p == subprotocolBase:
				base = true
			case strings.HasPrefix(p, subprotocolAuth):
				subToken = strings.TrimPrefix(p, subprotocolAuth)
				if hasSubToken || subToken == "" {
					return target{}, false
				}
				hasSubToken = true
			case strings.HasPrefix(p, subprotocolPort):
				n, ok := parsePort(strings.TrimPrefix(p, subprotocolPort))
				if hasSubPort || !ok {
					return target{}, false
				}
				subPort, hasSubPort = n, true
			case strings.HasPrefix(strings.ToLower(p), subprotocolBase):
				// Lambda's namespace, in a form the guide does not name, or in
				// another case. Guessing what it meant could route around the
				// grant, so it is refused.
				return target{}, false
			}
		}
	}
	if (hasSubToken || hasSubPort) && !base {
		return target{}, false
	}

	t := target{port: defaultPort}
	if hasSubPort {
		t.port = subPort
	}
	switch ports := r.Header.Values(PortHeader); len(ports) {
	case 0:
	case 1:
		n, ok := parsePort(ports[0])
		if !ok {
			return target{}, false
		}
		// The header outranks the subprotocol, so a request naming both is
		// judged on the header's port.
		t.port = n
	default:
		return target{}, false
	}

	switch auth := r.Header.Values(HeaderName); len(auth) {
	case 0:
	case 1:
		t.token = auth[0]
	default:
		return target{}, false
	}
	if hasSubToken {
		if strings.TrimSpace(t.token) != "" && t.token != subToken {
			return target{}, false
		}
		t.token = subToken
	}
	return t, true
}

// parsePort accepts plain decimal from 1 to 65535 and nothing else.
func parsePort(s string) (int, bool) {
	if s == "" || len(s) > 5 || s[0] == '0' {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || !validPort(n) {
		return 0, false
	}
	return n, true
}

func (e *Endpoint) serve(w http.ResponseWriter, r *http.Request, region, id string) {
	req, ok := parseTarget(r)
	if !ok {
		endpointError(w, http.StatusBadRequest, "Bad Request")
		return
	}
	presented := req.token
	if strings.TrimSpace(presented) == "" {
		endpointError(w, http.StatusForbidden, "Request missing authentication")
		return
	}

	// An unknown host reaches here with no VM, and answers exactly as a token
	// for the wrong VM does: the host names nothing, so nothing can match it.
	_, _, found := e.vms.Status(region, id)

	t, valid := e.svc.Validate(presented)
	switch {
	case t == nil:
		// Never issued, so AWS could not have decrypted it either, and an
		// undecryptable token is indistinguishable from an absent one.
		endpointError(w, http.StatusForbidden, "Request missing authentication")
		return
	case !valid, !found, t.VMID != id, t.Region != region, t.Shell:
		endpointError(w, http.StatusForbidden, "Token authentication failed")
		return
	}

	// UNRECORDED: endpoint-no-http-ingress — reuse-recorded
	// A VM whose ingress connectors name neither HTTP_INGRESS nor
	// ALL_INGRESS, one run with SHELL_INGRESS alone say, has no HTTP way in,
	// so its endpoint refuses with the recorded words for a token that does
	// not authorize the request. No ingress list at all is the HTTP_INGRESS
	// default. ALL_INGRESS is taken to include HTTP, as KubeMicroVM's UAT
	// expects of the VMs it runs with it.
	if !e.vms.HasIngress(region, id, HTTPIngress) && !e.vms.HasIngress(region, id, AllIngress) {
		endpointError(w, http.StatusForbidden, "Token authentication failed")
		return
	}

	// UNRECORDED: endpoint-port-denied — reuse-recorded
	// The guide gives 403 for a port outside the token's allowedPorts. The
	// body was never recorded, so it reuses the recorded words for a token
	// that does not authorize the request.
	if !t.Allows(req.port) {
		endpointError(w, http.StatusForbidden, "Token authentication failed")
		return
	}

	// RUNNING takes the traffic, SUSPENDED with auto-resume is woken first,
	// so the marker the client reads is the one it just caused. Everything
	// else — TERMINATED, PENDING, the transient states, SUSPENDED without
	// auto-resume — is unavailable. Recorded for TERMINATED and for SUSPENDED
	// without auto-resume; the rest share it because every unavailable VM AWS
	// was observed on answered the same way. The decision and the record are
	// one step in vms, so a suspend or terminate cannot land between them.
	marker, left, admitted := e.vms.Admit(region, id)
	if !admitted {
		unavailable(w)
		return
	}

	// Only now, with the token, the port and the VM all passed, may a
	// request reach an upstream the user named for this VM's image, and
	// only on a port the user mapped. An unmapped port answers as an
	// unreachable app does and nothing is dialled.
	if up, ok := e.upstreamFor(region, id); ok {
		addr, mapped := up.address(req.port)
		if !mapped {
			unavailable(w)
			return
		}
		// UNRECORDED: endpoint-connection-bound — extrapolate
		// The connection, a WebSocket tunnel included, lasts only as long as
		// the VM stays RUNNING and the token stays good. No recording holds a
		// connection open past either.
		ctx, stop := e.bound(r.Context(), left, t.ExpiresAt)
		defer stop()
		proxy(w, r.WithContext(ctx), id, addr)
		return
	}

	e.mu.RLock()
	body := e.body
	e.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	// The marker rides a header as well as the body so a caller that replaced
	// the stub body with its own payload can still read it.
	w.Header().Set("X-M80-State-Marker", strconv.FormatUint(marker, 10))
	w.WriteHeader(http.StatusOK)
	if body != nil {
		_, _ = w.Write(body)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"microvmId": id,
		"region":    region,
		"state":     "RUNNING",
		// stateMarker is the point of the default body: a counter that
		// survives suspend and resume, so a client can prove the VM it is
		// talking to kept its state rather than being rebuilt underneath it.
		"stateMarker": marker,
		"emulator":    "m80",
	})
}

// bound derives a context that ends when the VM leaves RUNNING (left closes)
// or the token expires, whichever is first. The clock callback holds only a
// channel, so a request that ends first leaves nothing of note behind.
func (e *Endpoint) bound(parent context.Context, left <-chan struct{}, expires time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	expired := make(chan struct{})
	if d := expires.Sub(e.svc.clock.Now()); d > 0 {
		e.svc.clock.After(d, func() { close(expired) })
	} else {
		close(expired)
	}
	go func() {
		select {
		case <-left:
		case <-expired:
		case <-ctx.Done():
		}
		cancel()
	}()
	return ctx, cancel
}

// unavailable is what a VM that cannot serve answers: 502 with an empty body,
// recorded for both a terminated VM and a suspended one whose idle policy
// does not enable auto-resume.
func unavailable(w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadGateway)
}

// endpointError answers in plain text, because that is what was recorded.
// No modeled error type applies: this is a proxy in front of the VM, not the
// control plane, and it does not speak the service's error shape.
func endpointError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(message))
}
