package localtls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"
)

// Config is one front: its routes, one certificate per routed hostname, and
// the port browsers connect to (a Host header may carry it).
type Config struct {
	Routes       []Route
	Certificates map[string]tls.Certificate // exactly the routed hostnames
	ListenPort   string                     // the listener's port, as in the browser's URL
	Now          func() time.Time           // nil means time.Now
	Logf         func(string, ...any)       // startup and backend failures only; never a header value
}

// Refusals of Listen and of Config.
var (
	ErrNotLoopback = errors.New("localtls: the front listens on a loopback IP only")
	ErrConfig      = errors.New("localtls: configuration refused")
)

// Via marks every refusal the front itself writes, so it is never mistaken
// for a backend's answer.
const Via = "odys-local-tls-proxy"

// Listen binds addr, which must name a loopback IP literal and a port. No
// flag or environment can widen this.
func Listen(addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %v", ErrNotLoopback, addr, err)
	}
	if err := loopbackHost(host); err != nil {
		return nil, fmt.Errorf("%w: %q", ErrNotLoopback, addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return nil, fmt.Errorf("%w: %q: bad port", ErrNotLoopback, addr)
	}

	return net.Listen("tcp", addr)
}

// Port is the port of a listener's address.
func Port(ln net.Listener) string {
	_, p, _ := net.SplitHostPort(ln.Addr().String())

	return p
}

func (c *Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now()
}

func (c *Config) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// check validates the configuration: routes, a port, and one certificate
// for each routed hostname and for nothing else.
func (c *Config) check() (map[string]Route, error) {
	if err := CheckRoutes(c.Routes); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConfig, err)
	}
	if n, err := strconv.Atoi(c.ListenPort); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != c.ListenPort {
		return nil, fmt.Errorf("%w: listen port %q", ErrConfig, c.ListenPort)
	}
	routes := map[string]Route{}
	for _, r := range c.Routes {
		cert, ok := c.Certificates[r.Host]
		if !ok {
			return nil, fmt.Errorf("%w: no certificate for %s", ErrConfig, r.Host)
		}
		if cert.Leaf == nil {
			leaf, err := x509.ParseCertificate(cert.Certificate[0])
			if err != nil {
				return nil, fmt.Errorf("%w: certificate for %s: %v", ErrConfig, r.Host, err)
			}
			cert.Leaf = leaf
			c.Certificates[r.Host] = cert
		}
		if err := checkLeaf(cert.Leaf, r.Host, c.now()); err != nil {
			return nil, fmt.Errorf("%w: certificate for %s: %v", ErrConfig, r.Host, err)
		}
		routes[r.Host] = r
	}
	for h := range c.Certificates {
		if _, ok := routes[h]; !ok {
			return nil, fmt.Errorf("%w: a certificate for %s, which no route uses", ErrConfig, h)
		}
	}

	return routes, nil
}

// TLSConfig serves TLS 1.3 only, HTTP/1.1 only (no connection coalescing
// across hostnames), and selects the certificate by the name the client
// asked for; a missing or unrouted name, or an expired leaf, ends the
// handshake (unrecognized_name).
func TLSConfig(c Config) (*tls.Config, error) {
	routes, err := c.check()
	if err != nil {
		return nil, err
	}
	certs := c.Certificates

	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := strings.ToLower(h.ServerName)
			if _, ok := routes[name]; !ok {
				return nil, nil // no certificate: the handshake fails
			}
			cert := certs[name]
			if now := c.now(); now.Before(cert.Leaf.NotBefore) || !now.Before(cert.Leaf.NotAfter) {
				return nil, nil
			}

			return &cert, nil
		},
	}, nil
}

// Handler is the front's request handler: it refuses a request whose Host
// is not the name the TLS connection was opened for, refuses protocol
// upgrades, strips every forwarding header and adds none, and relays the
// request to the hostname's backend with the browser's Host intact. The
// backend's response, headers and body, passes back unchanged.
func Handler(c Config) (http.Handler, error) {
	routes, err := c.check()
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		Proxy:                 nil, // never the environment's proxy
		DialContext:           dialLoopback,
		DisableCompression:    true, // never asks the backend for an encoding the browser did not, never decodes a body (F-6)
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
	}
	proxies := map[string]*httputil.ReverseProxy{}
	for host, r := range routes {
		backend := r.Backend
		proxies[host] = &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(backend)
				pr.Out.Host = pr.In.Host // the browser's Host reaches the backend: its Host policy decides
				stripForwarding(pr.Out.Header)
			},
			Transport: transport,
			ErrorLog:  log.New(io.Discard, "", 0),
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				c.logf("odys-local-tls-proxy: %s: backend unavailable (%T)", host, err)
				refuse(w, http.StatusBadGateway, "backend_unavailable")
			},
		}
	}
	port := c.ListenPort

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			refuse(w, http.StatusMisdirectedRequest, "misdirected_host")

			return
		}
		sni := strings.ToLower(r.TLS.ServerName)
		proxy, ok := proxies[sni]
		if !ok || !hostAgrees(r.Host, sni, port) {
			refuse(w, http.StatusMisdirectedRequest, "misdirected_host")

			return
		}
		if r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" || hasToken(r.Header.Values("Connection"), "upgrade") {
			refuse(w, http.StatusBadRequest, "upgrade_not_supported")

			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}

// hostAgrees reports whether the request's Host is the TLS server name at
// the listener's port: the name with the explicit port, or, when the
// listener's port is 443, also the port-free canonical form. A Host without
// the pinned non-default port is another origin (the servers pin the port
// too) and is refused; so is any foreign port. Nothing is normalized beyond
// case.
func hostAgrees(host, sni, port string) bool {
	if host == "" || strings.ContainsAny(host, "[]/@?#% ") {
		return false
	}
	h, p := host, ""
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		h, p = host[:i], host[i+1:]
		if p == "" {
			return false
		}
	}

	return strings.ToLower(h) == sni && (p == port || (p == "" && port == "443"))
}

// hasToken reports whether a comma-separated header carries token.
func hasToken(values []string, token string) bool {
	for _, v := range values {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}

	return false
}

// stripForwarding removes every header a client or an intermediary could
// use to describe the connection to the backend: the servers never read
// them, and the front never vouches for one.
func stripForwarding(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-forwarded-") {
			delete(h, k)
		}
	}
	for _, k := range []string{"Forwarded", "X-Real-Ip", "Via", "True-Client-Ip", "X-Client-Ip", "Proxy-Authorization"} {
		h.Del(k)
	}
}

// dialLoopback connects to a backend address, which must be a loopback IP:
// a second check, after the route's, on the address actually dialled.
func dialLoopback(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if err := loopbackHost(host); err != nil {
		return nil, fmt.Errorf("%w: %q", ErrBackendNotLoopback, addr)
	}

	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
}

// refuse writes the front's own constant answer.
func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":"`+code+`","via":"`+Via+`"}`+"\n")
}

// NewServer wraps the handler with the front's timeouts and limits, HTTP/2
// disabled, and a log that prints no header value.
func NewServer(h http.Handler, tc *tls.Config, logf func(string, ...any)) *http.Server {
	errLog := log.New(io.Discard, "", 0)
	if logf != nil {
		errLog = log.New(logWriter(logf), "odys-local-tls-proxy: ", 0)
	}

	return &http.Server{
		Handler:                      h,
		TLSConfig:                    tc,
		ReadHeaderTimeout:            5 * time.Second,
		ReadTimeout:                  30 * time.Second,
		WriteTimeout:                 60 * time.Second,
		IdleTimeout:                  60 * time.Second,
		MaxHeaderBytes:               16 << 10,
		DisableGeneralOptionsHandler: true,
		TLSNextProto:                 map[string]func(*http.Server, *tls.Conn, http.Handler){}, // no h2
		ErrorLog:                     errLog,
	}
}

type logWriter func(string, ...any)

func (f logWriter) Write(b []byte) (int, error) {
	f("%s", strings.TrimRight(string(b), "\n"))

	return len(b), nil
}

// Serve runs srv over TLS on ln until ctx ends, then shuts it down.
func Serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.ServeTLS(ln, "", "") }()
	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		<-errc

		return nil
	}
}
