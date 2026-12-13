package localtls

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// A Route sends one hostname to one plain-HTTP backend on a loopback IP.
type Route struct {
	Host    string
	Backend *url.URL
}

// Refusals of ParseRoute and CheckRoutes.
var (
	ErrRoute              = errors.New("localtls: route refused")
	ErrBackendNotLoopback = fmt.Errorf("%w: backend must be http:// on a loopback IP literal", ErrRoute)
)

// ParseRoute reads "<host>=http://<loopback-ip>[:port]".
func ParseRoute(s string) (Route, error) {
	host, backend, ok := strings.Cut(s, "=")
	if !ok {
		return Route{}, fmt.Errorf("%w: %q is not <host>=<backend-url>", ErrRoute, s)
	}
	if err := CheckHost(host); err != nil {
		return Route{}, fmt.Errorf("%w: %v", ErrRoute, err)
	}
	u, err := url.Parse(backend)
	if err != nil {
		return Route{}, fmt.Errorf("%w: %q: %v", ErrRoute, backend, err)
	}
	if err := checkBackend(u); err != nil {
		return Route{}, fmt.Errorf("%w: %q: %v", err, backend, "scheme http, a loopback IP literal, an optional port, nothing else")
	}

	return Route{Host: host, Backend: u}, nil
}

// checkBackend is the rule every backend URL must satisfy, applied at
// parse time and again by the dialer.
func checkBackend(u *url.URL) error {
	if u == nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" {
		return ErrBackendNotLoopback
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return ErrBackendNotLoopback
		}
	}

	return loopbackHost(u.Hostname())
}

// loopbackHost refuses anything but a loopback IP literal.
func loopbackHost(h string) error {
	ip := net.ParseIP(h)
	if ip == nil || !ip.IsLoopback() {
		return ErrBackendNotLoopback
	}

	return nil
}

// CheckRoutes requires at least one route, distinct hosts and distinct
// backends: one hostname is one backend and one backend is one hostname.
func CheckRoutes(rs []Route) error {
	if len(rs) == 0 {
		return fmt.Errorf("%w: no route", ErrRoute)
	}
	hosts, backends := map[string]bool{}, map[string]bool{}
	for _, r := range rs {
		if err := CheckHost(r.Host); err != nil {
			return fmt.Errorf("%w: %v", ErrRoute, err)
		}
		if err := checkBackend(r.Backend); err != nil {
			return fmt.Errorf("%w: route %s", err, r.Host)
		}
		if hosts[r.Host] {
			return fmt.Errorf("%w: hostname %q routed twice", ErrRoute, r.Host)
		}
		b := backendKey(r.Backend)
		if backends[b] {
			return fmt.Errorf("%w: backend %s routed from two hostnames", ErrRoute, b)
		}
		hosts[r.Host], backends[b] = true, true
	}

	return nil
}

// backendKey is the backend's address with its default port made explicit.
func backendKey(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
	}

	return net.JoinHostPort(net.ParseIP(u.Hostname()).String(), port)
}
