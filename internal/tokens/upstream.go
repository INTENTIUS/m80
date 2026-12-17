package tokens

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"sort"
	"strconv"
	"strings"
)

// Upstreams maps image names to a local address that stands in for the app
// inside a VM run from that image (#120). It is the value of the repeatable
// -vm-upstream flag, image=host:port. Empty, the endpoint answers with its
// stub exactly as it always has.
//
// The port a request selects picks the upstream port: 8080, the default,
// goes to the flag's port, and any other port N goes to the same host's
// port N. So image=localhost:3000 sends a plain request to localhost:3000
// and one naming X-aws-proxy-port: 9000 to localhost:9000.
type Upstreams map[string]upstream

type upstream struct {
	host string
	port int
}

// String is for the flag package.
func (u Upstreams) String() string {
	names := make([]string, 0, len(u))
	for name := range u {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + "=" + net.JoinHostPort(u[name].host, strconv.Itoa(u[name].port))
	}
	return strings.Join(parts, ",")
}

// Set parses one image=host:port. Naming an image twice is an error rather
// than a silent override.
func (u Upstreams) Set(spec string) error {
	name, addr, ok := strings.Cut(spec, "=")
	if !ok || name == "" {
		return fmt.Errorf("%q: want <image-name>=<host:port>", spec)
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return fmt.Errorf("%q: want <image-name>=<host:port>", spec)
	}
	port, ok := parsePort(portText)
	if !ok {
		return fmt.Errorf("%q: port must be 1 to 65535", spec)
	}
	if _, dup := u[name]; dup {
		return fmt.Errorf("%q: image %s named twice", spec, name)
	}
	u[name] = upstream{host: host, port: port}
	return nil
}

// address is where a request for port inside the VM goes.
func (up upstream) address(port int) string {
	if port == defaultPort {
		port = up.port
	}
	return net.JoinHostPort(up.host, strconv.Itoa(port))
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
		return upstream{}, false
	}
	name, ok := imageOf(region, id)
	if !ok {
		return upstream{}, false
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
				out.URL.Path = strings.TrimPrefix(out.URL.Path, prefix)
				out.URL.RawPath = strings.TrimPrefix(out.URL.RawPath, prefix)
				if out.URL.Path == "" {
					out.URL.Path, out.URL.RawPath = "/", ""
				}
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
