// Package httpx is the shared HTTP hardening of both ODYS servers: method
// allowlist, security headers, loopback-only binding by default, bounded
// query parsing and a traversal-proof static file server for the web build.
package httpx

import (
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

// CSP allows only same-origin resources: no CDN, no inline script.
const CSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"

// Harden wraps h with security headers and the method allowlist. Only GET
// and HEAD are served, except POST paths accepted by allowPost.
func Harden(h http.Handler, allowPost func(path string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		SecurityHeaders(hd)
		if strings.Contains(r.URL.Path, "..") || strings.Contains(r.URL.RawPath, "%2e") || strings.Contains(r.URL.RawPath, "%2E") ||
			strings.ContainsRune(r.URL.Path, 0) || len(r.URL.Path) > 512 {
			envelope.WriteError(w, http.StatusNotFound, "not_found")
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		case http.MethodPost:
			if allowPost == nil || !allowPost(r.URL.Path) {
				envelope.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
		default:
			envelope.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			hd.Set("Cache-Control", "no-store")
		}
		h.ServeHTTP(w, r)
	})
}

// SecurityHeaders sets the headers every response carries.
func SecurityHeaders(hd http.Header) {
	hd.Set("Content-Security-Policy", CSP)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Cross-Origin-Opener-Policy", "same-origin")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
}

// ErrNotLoopback refuses a non-loopback bind without explicit consent.
var ErrNotLoopback = errors.New("httpx: refusing to bind a non-loopback address (pass --allow-non-loopback only behind an authenticating proxy)")

// Listen binds addr, refusing anything but a loopback IP unless allowRemote.
func Listen(addr string, allowRemote bool) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if !allowRemote && (ip == nil || !ip.IsLoopback()) {
		return nil, ErrNotLoopback
	}

	return net.Listen("tcp", addr)
}

// Server returns an http.Server with conservative timeouts.
func Server(h http.Handler) *http.Server {
	// DisableGeneralOptionsHandler: an "OPTIONS *" request reaches the
	// handler chain (Host guard, Harden: 405) instead of net/http's 200
	return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, DisableGeneralOptionsHandler: true}
}

// Static serves a built single-page app live from dir through os.Root (see
// StaticFS).
func Static(dir string) (http.Handler, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("httpx: web dir: %w", err)
	}

	return StaticFS(root.FS())
}

// StaticFS serves a built single-page app from fsys: an immutable snapshot
// (safefs) serves exactly the bytes it holds. Unknown non-asset paths fall
// back to index.html; /api/* never reaches it.
func StaticFS(fsys fs.FS) (http.Handler, error) {
	if _, err := fs.Stat(fsys, "index.html"); err != nil {
		return nil, fmt.Errorf("httpx: web dir has no index.html: %w", err)
	}
	safe := regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if !safe.MatchString(p) || strings.Contains(p, "..") {
			http.NotFound(w, r)
			return
		}
		// refuse oversized assets before reading or writing anything
		if fi, err := fs.Stat(fsys, p); err == nil && fi.Size() > int64(envelope.MaxResponseBytes) {
			envelope.WriteError(w, http.StatusServiceUnavailable, "resource_limit")
			return
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			if strings.HasPrefix(p, "assets/") || path.Ext(p) != "" {
				http.NotFound(w, r)
				return
			}
			p = "index.html"
			if b, err = fs.ReadFile(fsys, p); err != nil {
				http.NotFound(w, r)
				return
			}
		}
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		_, _ = w.Write(b)
	}), nil
}

// Query helpers. Every parameter is bounded; a bad value is an error, never
// silently clamped, so the client learns its request was invalid.

// ErrBadParam reports an invalid query parameter.
var ErrBadParam = errors.New("bad_param")

// Float parses an optional float in [lo, hi]; def when absent.
func Float(r *http.Request, name string, def, lo, hi float64) (float64, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	if len(s) > 24 {
		return 0, ErrBadParam
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < lo || v > hi || v != v {
		return 0, ErrBadParam
	}

	return v, nil
}

// Int parses an optional int in [lo, hi]; def when absent.
func Int(r *http.Request, name string, def, lo, hi int) (int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	if len(s) > 10 {
		return 0, ErrBadParam
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < lo || v > hi {
		return 0, ErrBadParam
	}

	return v, nil
}

// Match returns an optional parameter that must match p.
func Match(r *http.Request, name string, p *regexp.Regexp) (string, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return "", nil
	}
	if len(s) > 128 || !p.MatchString(s) {
		return "", ErrBadParam
	}

	return s, nil
}
