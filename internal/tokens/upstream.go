package tokens

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"path"
	"sort"
	"strconv"
	"strings"
)

// Upstreams maps image names to the local addresses that stand in for the
// app inside a VM run from that image (#120). It is the value of the
// repeatable -vm-upstream flag. Empty, the endpoint answers with its stub
// exactly as it always has.
//
// Only ports the operator mapped are forwarded. image=host:port maps port
// 8080, the default, and image:N=host:port maps port N. A request selecting
// a port of a mapped image that has no mapping answers as an unreachable
// upstream does and dials nothing, so a token granting every port cannot
// reach whatever else listens on the upstream host.
type Upstreams map[string]upstream

// upstream is one image's mappings, from the port inside the VM to the
// host:port that answers for it.
type upstream map[int]string

// String is for the flag package.
func (u Upstreams) String() string {
	var parts []string
	for name, ports := range u {
		for port, addr := range ports {
			key := name
			if port != defaultPort {
				key += ":" + strconv.Itoa(port)
			}
			parts = append(parts, key+"="+addr)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

const upstreamUsage = "want <image-name>[:<port>]=<host:port>"

// Set parses one image=host:port or image:N=host:port. Mapping the same
// port of an image twice is an error rather than a silent override.
func (u Upstreams) Set(spec string) error {
	key, addr, ok := strings.Cut(spec, "=")
	if !ok || key == "" {
		return fmt.Errorf("%q: %s", spec, upstreamUsage)
	}
	name, vmPort := key, defaultPort
	if i := strings.LastIndexByte(key, ':'); i >= 0 {
		n, ok := parsePort(key[i+1:])
		if !ok || i == 0 {
			return fmt.Errorf("%q: %s, with a port of 1 to 65535", spec, upstreamUsage)
		}
		name, vmPort = key[:i], n
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return fmt.Errorf("%q: %s", spec, upstreamUsage)
	}
	port, ok := parsePort(portText)
	if !ok {
		return fmt.Errorf("%q: port must be 1 to 65535", spec)
	}
	if _, dup := u[name][vmPort]; dup {
		return fmt.Errorf("%q: port %d of image %s mapped twice", spec, vmPort, name)
	}
	if u[name] == nil {
		u[name] = upstream{}
	}
	u[name][vmPort] = net.JoinHostPort(host, strconv.Itoa(port))
	return nil
}

// address is where a request for port inside the VM goes, if anywhere.
func (up upstream) address(port int) (string, bool) {
	addr, ok := up[port]
	return addr, ok
}

// ImageOf names the image a VM was run from, by name rather than ARN.
type ImageOf func(region, id string) (name string, ok bool)

// SetUpstreams turns the proxy on for the images ups names. imageOf tells
// the endpoint which image a VM runs.
func (e *Endpoint) SetUpstreams(ups Upstreams, imageOf ImageOf) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(ups) == 0 {
		e.upstreams, e.imageOf = nil, nil
		return
	}
	e.upstreams, e.imageOf = ups, imageOf
}

// upstreamFor reports where a VM's traffic goes, if anywhere.
func (e *Endpoint) upstreamFor(region, id string) (upstream, bool) {
	e.mu.RLock()
	ups, imageOf := e.upstreams, e.imageOf
	e.mu.RUnlock()
	if len(ups) == 0 || imageOf == nil {
		return nil, false
	}
	name, ok := imageOf(region, id)
	if !ok {
		return nil, false
	}
	up, ok := ups[name]
	return up, ok
}

// proxyTransport ignores HTTP_PROXY and friends: the upstream is local by
// definition, and a corporate proxy in the environment must not see a
// request meant for it.
var proxyTransport = func() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}()

// proxy forwards a request that has passed every check to addr. serve calls
// it only after the token, the port and the VM's admission, so nothing here
// judges the request again.
func proxy(w http.ResponseWriter, r *http.Request, id, addr string) {
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme = "http"
			out.URL.Host = addr
			// The path-prefix form is m80's, not the app's: the app sees the
			// path it would see behind the real hostname.
			prefix := PathPrefix + id
			if strings.HasPrefix(out.URL.Path, prefix) {
				out.URL.Path = appPath(strings.TrimPrefix(out.URL.Path, prefix))
				out.URL.RawPath = ""
			}
			// The credentials and the routing are the endpoint's, and stop
			// here, so a token never reaches the guest.
			out.Header.Del(HeaderName)
			out.Header.Del(PortHeader)
			stripSubprotocols(out.Header)
		},
		FlushInterval: -1,
		Transport:     proxyTransport,
		// UNRECORDED: endpoint-upstream-unreachable — extrapolate
		// An upstream that refuses or drops the connection answers as an
		// unavailable VM does: 502 with an empty body.
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			unavailable(w)
		},
	}
	rp.ServeHTTP(w, r)
}

// appPath turns what follows /_m80/vm/<id> into the path the app sees: always
// rooted, with dot segments resolved so nothing climbs above the root, and
// a trailing slash kept. RawPath is cleared by the caller, so an escaped
// slash in the original goes out as a plain one and the request line is
// always well formed.
func appPath(rest string) string {
	p := path.Clean("/" + rest)
	if strings.HasSuffix(rest, "/") && p != "/" {
		p += "/"
	}
	return p
}

// stripSubprotocols drops the token and port subprotocols and keeps the
// rest, base protocol included, in the order the client offered them.
func stripSubprotocols(h http.Header) {
	values := h.Values(subprotocolHeader)
	if len(values) == 0 {
		return
	}
	var keep []string
	for _, v := range values {
		for _, p := range strings.Split(v, ",") {
			p = strings.TrimSpace(p)
			if p == "" || strings.HasPrefix(p, subprotocolAuth) || strings.HasPrefix(p, subprotocolPort) {
				continue
			}
			keep = append(keep, p)
		}
	}
	if len(keep) == 0 {
		h.Del(subprotocolHeader)
		return
	}
	h.Set(subprotocolHeader, strings.Join(keep, ", "))
}
