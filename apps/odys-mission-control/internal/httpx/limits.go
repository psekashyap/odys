package httpx

import (
	"flag"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

// Limits bound the /api surface of a server: every client is rate limited,
// concurrent requests are capped, and each request has a deadline.
type Limits struct {
	MaxInFlight int
	RatePerSec  float64
	Burst       int
	Timeout     time.Duration
}

// DefaultLimits are generous for one analyst's browser and tight for a
// runaway client.
var DefaultLimits = Limits{MaxInFlight: 64, RatePerSec: 100, Burst: 400, Timeout: 15 * time.Second}

// LimitFlags registers the API bounds as flags with DefaultLimits.
func LimitFlags(fs *flag.FlagSet, l *Limits) {
	fs.IntVar(&l.MaxInFlight, "max-in-flight", DefaultLimits.MaxInFlight, "concurrent /api requests (beyond: 503 resource_limit)")
	fs.Float64Var(&l.RatePerSec, "rate-limit", DefaultLimits.RatePerSec, "per-client /api requests per second (beyond: 429)")
	fs.IntVar(&l.Burst, "rate-burst", DefaultLimits.Burst, "per-client /api burst")
	fs.DurationVar(&l.Timeout, "request-timeout", DefaultLimits.Timeout, "per-request /api deadline (beyond: 503 timeout)")
}

// MaxBodyBytes bounds every accepted request body.
const MaxBodyBytes = 4 << 10

// maxClients bounds the limiter's table. Idle (refilled) buckets are
// evicted; when the table is still full, unknown clients are refused, so
// the limiter's memory never grows with the number of callers.
const maxClients = 4096

type bucket struct {
	tokens float64
	last   time.Time
}

// Limiter is a token-bucket rate limiter keyed by client.
type Limiter struct {
	mu    sync.Mutex
	rate  float64
	burst float64
	m     map[string]*bucket
	now   func() time.Time
}

// NewLimiter allows rate requests per second per key with the given burst.
func NewLimiter(rate float64, burst int) *Limiter {
	return &Limiter{rate: rate, burst: float64(burst), m: map[string]*bucket{}, now: time.Now}
}

func (l *Limiter) refill(key string) *bucket {
	now := l.now()
	b, ok := l.m[key]
	if !ok {
		if len(l.m) >= maxClients {
			for k, v := range l.m {
				if v.tokens+now.Sub(v.last).Seconds()*l.rate >= l.burst {
					delete(l.m, k)
				}
			}
		}
		if len(l.m) >= maxClients {
			return nil
		}
		b = &bucket{tokens: l.burst, last: now}
		l.m[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now

	return b
}

// Allow takes one token for key, reporting whether one was available.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.refill(key)
	if b == nil || b.tokens < 1 {
		return false
	}
	b.tokens--

	return true
}

// Exhausted reports, without taking a token, whether key has none left.
func (l *Limiter) Exhausted(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.refill(key)

	return b == nil || b.tokens < 1
}

// Size is the number of tracked clients.
func (l *Limiter) Size() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.m)
}

// ClientKey identifies the caller for rate limiting by the connection's
// remote address only: a cookie value is client-chosen (unverified), and
// X-Forwarded-For is never trusted.
func ClientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}

	return host
}

// Bound enforces l on /api/* and refuses request bodies on GET and HEAD
// everywhere: 400 bad_request, 429 rate_limited, 503 resource_limit, and
// 503 timeout when a handler exceeds its deadline. Bodies are constant.
func Bound(h http.Handler, l Limits) http.Handler {
	sem := make(chan struct{}, l.MaxInFlight)
	lim := NewLimiter(l.RatePerSec, l.Burst)
	api := http.TimeoutHandler(h, l.Timeout, `{"api_version":"`+envelope.APIVersion+`","error":"timeout"}`+"\n")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.ContentLength > 0 || len(r.TransferEncoding) > 0) {
			envelope.WriteError(w, http.StatusBadRequest, "bad_request")
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			h.ServeHTTP(w, r)
			return
		}
		if !lim.Allow(ClientKey(r)) {
			w.Header().Set("Retry-After", "1")
			envelope.WriteError(w, http.StatusTooManyRequests, "rate_limited")
			return
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		default:
			w.Header().Set("Retry-After", "1")
			envelope.WriteError(w, http.StatusServiceUnavailable, "resource_limit")
			return
		}
		api.ServeHTTP(w, r)
	})
}

// OriginPolicy decides which origin may send state-changing requests. By
// default it is the request's own Host (loopback deployments). Behind a
// reverse proxy the trusted public origin must be configured explicitly
// (External, e.g. "https://odys.example"). X-Forwarded-* headers are never
// consulted.
type OriginPolicy struct {
	External string
}

// canonicalOrigin returns scheme://host:port with the effective port (80
// for http, 443 for https), a lower-case host and IPv6 in brackets; it
// refuses anything that is not a bare origin.
func canonicalOrigin(scheme, hostport string) (string, bool) {
	if scheme != "http" && scheme != "https" || hostport == "" {
		return "", false
	}
	host, port := hostport, ""
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		host, port = h, p
	} else if strings.Contains(hostport, ":") && !strings.HasPrefix(hostport, "[") {
		return "", false // bare IPv6 without brackets, or a malformed port
	}
	// brackets belong to an IPv6 literal only, on both sides (SplitHostPort
	// strips them itself; a bare bracketed host is stripped here); a name,
	// an IPv4 literal or a half bracket inside them is malformed
	bracketed := strings.HasPrefix(hostport, "[")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if bracketed && (net.ParseIP(host) == nil || !strings.Contains(host, ":")) {
		return "", false
	}
	if host == "" || strings.HasSuffix(host, ".") || strings.ContainsAny(host, "/@?#%[] ") {
		return "", false
	}
	// an IP literal in its canonical form: ::1 and 0:0:0:0:0:0:0:1 are one
	// host (and one cookie scope), and an IPv4-mapped IPv6 literal is its
	// IPv4 address
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	} else if strings.Trim(host, "0123456789.") == "" {
		return "", false // digits and dots that are not a canonical IPv4 address (browsers would read them as one)
	}
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", false
	}

	return scheme + "://" + net.JoinHostPort(strings.ToLower(host), port), true
}

func parseOrigin(o string) (string, bool) {
	u, err := url.Parse(o)
	if err != nil || u.Opaque != "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}

	return canonicalOrigin(u.Scheme, u.Host)
}

// ParseExternalOrigin validates --external-origin.
func ParseExternalOrigin(s string) (OriginPolicy, error) {
	c, ok := parseOrigin(s)
	if !ok {
		return OriginPolicy{}, fmt.Errorf("httpx: --external-origin %q must be scheme://host[:port]", s)
	}

	return OriginPolicy{External: c}, nil
}

// Secure reports whether the configured external origin is HTTPS.
func (o OriginPolicy) Secure() bool { return strings.HasPrefix(o.External, "https://") }

// Allows reports whether r comes from the trusted origin: Origin must be
// present and equal it exactly in scheme, host and effective port, and
// Sec-Fetch-Site, when sent, must be same-origin. Without an external
// origin the expected origin is this connection's own: https when it is
// TLS, http otherwise, and the request's Host.
func (o OriginPolicy) Allows(r *http.Request) bool {
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return false
	}
	h := r.Header.Get("Origin")
	if h == "" || h == "null" {
		return false
	}
	got, ok := parseOrigin(h)
	if !ok {
		return false
	}
	want := o.External
	if want == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if want, ok = canonicalOrigin(scheme, r.Host); !ok {
			return false
		}
	}

	return got == want
}

// SameOrigin is the default (Host-based) OriginPolicy.
func SameOrigin(r *http.Request) bool { return OriginPolicy{}.Allows(r) }

// JSONBody reports whether r declares a JSON body.
func JSONBody(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))

	return err == nil && mt == "application/json"
}
