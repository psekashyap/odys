package httpx

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

// HostPolicy is the set of origins a server answers for (H-2). The Host
// header of every request, read with each origin's scheme and its default
// port, must name one of them exactly; anything else is refused before a
// single static or API byte is served. This keeps a server reachable only
// under its own identity: an alternate name (localhost, another server's
// host, a DNS-rebinding domain) cannot reach it, so a browser credential
// scoped to another host is never answered here. X-Forwarded-Host is never
// read. There is no allow-all policy.
type HostPolicy struct{ origins []string }

// NewHostPolicy builds a policy from absolute origins (scheme://host[:port]).
func NewHostPolicy(origins ...string) (HostPolicy, error) {
	if len(origins) == 0 {
		return HostPolicy{}, errors.New("httpx: a host policy needs at least one origin")
	}
	var p HostPolicy
	for _, o := range origins {
		c, ok := parseOrigin(o)
		if !ok {
			return HostPolicy{}, fmt.Errorf("httpx: invalid origin %q", o)
		}
		p.origins = append(p.origins, c)
	}

	return p, nil
}

// MustHostPolicy is NewHostPolicy for fixed origins; it panics on error.
func MustHostPolicy(origins ...string) HostPolicy {
	p, err := NewHostPolicy(origins...)
	if err != nil {
		panic(err)
	}

	return p
}

// ListenerOrigin is the origin a plain-HTTP listener is reached at: its
// actual address, so an ephemeral port (":0") is resolved.
func ListenerOrigin(ln net.Listener) string { return "http://" + ln.Addr().String() }

// Allows reports whether r's Host header names one of the policy's origins.
func (p HostPolicy) Allows(r *http.Request) bool {
	if r.Host == "" {
		return false
	}
	for _, o := range p.origins {
		scheme, _, _ := strings.Cut(o, "://")
		if c, ok := canonicalOrigin(scheme, r.Host); ok && c == o {
			return true
		}
	}

	return false
}

// Origins lists the policy's canonical origins.
func (p HostPolicy) Origins() []string { return append([]string(nil), p.origins...) }

// HostGuard refuses, with a constant 421 misdirected_host, every request
// whose Host the policy does not allow. It runs before any static file,
// API route, error page or redirect; only a release gate (brainserve) is
// outside it.
func HostGuard(h http.Handler, p HostPolicy) http.Handler {
	if len(p.origins) == 0 {
		panic("httpx: HostGuard needs a host policy")
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.Allows(r) {
			SecurityHeaders(w.Header())
			w.Header().Set("Cache-Control", "no-store")
			envelope.WriteError(w, http.StatusMisdirectedRequest, "misdirected_host")

			return
		}
		h.ServeHTTP(w, r)
	})
}

// RefuseCookies answers 400 credential_not_accepted, before h, to any
// request whose raw Cookie header(s) mention one of names, compared
// case-insensitively as a substring (so a case variant, a malformed pair
// or a cookie Go's parser would drop is refused too). The Brain-safe server
// uses it for the evaluator session cookies: it never needs a cookie at
// all, and a request that brings one is a misconfiguration to stop, not to
// serve. No cookie value is read or logged.
func RefuseCookies(h http.Handler, names ...string) http.Handler {
	lower := make([]string, len(names))
	for i, n := range names {
		lower[i] = strings.ToLower(n)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, raw := range r.Header.Values("Cookie") {
			raw = strings.ToLower(raw)
			for _, n := range lower {
				if strings.Contains(raw, n) {
					refuseCredential(w)

					return
				}
			}
		}
		h.ServeHTTP(w, r)
	})
}

// RefuseHeaders answers 400 credential_not_accepted, before h, to any
// request carrying one of the named headers (header names are matched
// case-insensitively by net/http). The Brain-safe server refuses
// Authorization and Proxy-Authorization: no credential belongs on it, and
// a proxy that forwards one is a misconfiguration to stop.
func RefuseHeaders(h http.Handler, names ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, n := range names {
			if len(r.Header.Values(n)) > 0 {
				refuseCredential(w)

				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func refuseCredential(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	envelope.WriteError(w, http.StatusBadRequest, "credential_not_accepted")
}

// CredentialHost is the host a browser scopes cookies to for a canonical
// origin (scheme://host[:port]): the host alone, ports ignored.
func CredentialHost(origin string) (string, error) {
	c, ok := parseOrigin(origin)
	if !ok {
		return "", fmt.Errorf("httpx: invalid origin %q", origin)
	}
	_, hostport, _ := strings.Cut(c, "://")
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", fmt.Errorf("httpx: invalid origin %q", origin)
	}

	return host, nil
}

// DistinctCredentialHosts refuses two origins a browser would give the same
// cookies to (H-2): the Brain-safe and the evaluator server must never
// share a credential host, whatever their ports.
func DistinctCredentialHosts(own, peer string) error {
	a, err := CredentialHost(own)
	if err != nil {
		return err
	}
	b, err := CredentialHost(peer)
	if err != nil {
		return fmt.Errorf("--peer-origin: %w", err)
	}
	if a == b {
		return fmt.Errorf("httpx: this server (%s) and its peer (%s) share the credential host %q: the Brain-safe and evaluator servers must not share a host (cookies ignore ports)", own, peer, a)
	}

	return nil
}
