package evidencebridge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Schema names the adapter's own output record.
const Schema = "odys.brainsafe.evidence-adapter.v1"

// State is the adapter's vocabulary for what it read.
type State string

const (
	// ScientificReplay: every plane came from a sealed archive (REPLAY) whose
	// sealed source digest equals the pinned one.
	ScientificReplay State = "SCIENTIFIC_REPLAY"
	// Simulation: every plane came from a labelled synthetic fixture
	// (SYNTHETIC) and the caller allowed simulation explicitly.
	Simulation State = "SIMULATION"
	// Unavailable is what the adapter reports for itself when it refuses; it
	// never relabels a server's UNAVAILABLE as anything else.
	Unavailable State = "UNAVAILABLE"
	// A live sandbox state is deliberately not defined here (see doc.go).
)

// Limits of one read.
const (
	MaxBodyBytes   = 16 << 20
	DefaultTimeout = 15 * time.Second
	PageLimit      = 200
)

// ErrRefused is the class of every refusal.
var ErrRefused = errors.New("evidencebridge: refused")

var (
	episodePattern = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	shaPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// testHost is a lowercase FQDN under .test (RFC 6761), the only names the
	// local HTTPS replay topology serves.
	testHost = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)
)

// Adapter reads one episode from one Brain origin.
//
// EpisodeSHA256 is the sealed digest of the episode's odys.brain.episode.v2
// record, taken from an independently verified, operator-approved release;
// it is never computed from a response or inferred from a name. RootCAs is
// the disposable local authority an https origin must chain to (system roots
// are never consulted: hosted deployment is not approved). Synthetic data is
// refused unless AllowSimulation is set.
type Adapter struct {
	Origin          string
	EpisodeSHA256   string
	RootCAs         *x509.CertPool
	AllowSimulation bool
	Timeout         time.Duration // 0 means DefaultTimeout

	dial func(ctx context.Context, network, addr string) (net.Conn, error) // test seam: nil means a plain dialer
}

// Source is the envelope's provenance block.
type Source struct {
	Kind       string `json:"kind"`
	Schema     string `json:"schema"`
	SHA256     string `json:"sha256"`
	Derivation string `json:"derivation,omitempty"`
}

// Origin is the summary's BrainView provenance.
type Origin struct {
	Kind            string `json:"kind"`
	BrainViewSchema string `json:"brainview_schema"`
	BrainViewSHA256 string `json:"brainview_sha256"`
}

// Summary is the part of the summary route the adapter checks.
type Summary struct {
	EpisodeID string `json:"episode_id"`
	Origin    Origin `json:"origin"`
}

// Snapshot is what a successful read returns: the five planes as the server
// sent them, under one state and one sealed source.
type Snapshot struct {
	Schema          string          `json:"schema"`
	State           State           `json:"state"`
	EpisodeID       string          `json:"episode_id"`
	Source          Source          `json:"source"`
	BrainViewSHA256 string          `json:"brainview_sha256"`
	Summary         json.RawMessage `json:"summary"`
	Topology        json.RawMessage `json:"topology"`
	Metrics         json.RawMessage `json:"metrics"`
	Logs            json.RawMessage `json:"logs"`
	Spans           json.RawMessage `json:"spans"`
}

// reply is the ODYS envelope (api/openapi.yaml), decoded strictly enough to
// refuse anything that is not one.
type reply struct {
	APIVersion  string          `json:"api_version"`
	State       string          `json:"state"`
	ReasonCode  string          `json:"reason_code"`
	ContractRef string          `json:"contract_ref"`
	Source      Source          `json:"source"`
	Data        json.RawMessage `json:"data"`
}

// validOrigin accepts exactly https://<name>.test:<port> (the local HTTPS
// replay topology; the port is part of the pinned origin), https://<loopback
// ip>:<port>, or http://<loopback ip>:<port> (a plain loopback listener). No
// path, query, fragment or userinfo; nothing remote; nothing by a name that
// is not under .test.
func validOrigin(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u == nil || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("%w: origin %q is not scheme://host:port", ErrRefused, s)
	}
	host, port := u.Hostname(), u.Port()
	if n, err := strconv.Atoi(port); host == "" || err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return nil, fmt.Errorf("%w: origin %q needs an explicit port", ErrRefused, s)
	}
	ip := net.ParseIP(host)
	loopback := ip != nil && ip.IsLoopback()
	switch {
	case u.Scheme == "https" && (loopback || testHost.MatchString(host)):
		return u, nil
	case u.Scheme == "http" && loopback:
		return u, nil
	}

	return nil, fmt.Errorf("%w: origin %q: only https://<name>.test:<port> or a loopback listener", ErrRefused, s)
}

// transport is the adapter's own: never the environment's proxy, no
// transparent compression (what the server sent is what is checked), HTTP/1.1
// only, TLS 1.3 to the pinned roots only, bounded headers, no idle reuse.
func (a Adapter) transport() *http.Transport {
	dial := a.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}

	return &http.Transport{
		Proxy:                  nil,
		DialContext:            dial,
		DisableCompression:     true,
		DisableKeepAlives:      true,
		ForceAttemptHTTP2:      false,
		TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig:        &tls.Config{RootCAs: a.RootCAs, MinVersion: tls.VersionTLS13},
		ResponseHeaderTimeout:  a.timeout(),
		MaxResponseHeaderBytes: 64 << 10,
	}
}

func (a Adapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}

	return DefaultTimeout
}

// Read fetches the summary, topology, metrics and the first page (PageLimit)
// of logs and spans of episode, and accepts them only together: same sealed
// source digest, same state, known kinds, the summary naming the episode
// and a Brain-safe BrainView origin. It never claims to have copied an
// episode; the API remains the pagination source.
func (a Adapter) Read(ctx context.Context, episode string) (Snapshot, error) {
	if !episodePattern.MatchString(episode) {
		return Snapshot{}, fmt.Errorf("%w: episode id %q", ErrRefused, episode)
	}
	if !shaPattern.MatchString(a.EpisodeSHA256) {
		return Snapshot{}, fmt.Errorf("%w: the approved sealed source digest is missing or malformed; nothing is read", ErrRefused)
	}
	origin, err := validOrigin(a.Origin)
	if err != nil {
		return Snapshot{}, err
	}
	if origin.Scheme == "https" && a.RootCAs == nil {
		return Snapshot{}, fmt.Errorf("%w: an https origin needs the disposable local authority (RootCAs); system roots are never consulted", ErrRefused)
	}
	tr := a.transport()
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: a.timeout(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("%w: redirect", ErrRefused) }}
	base := "/api/v1/brain/episodes/" + episode
	limit := strconv.Itoa(PageLimit)
	planes := []struct{ name, path, query string }{
		{"summary", base + "/summary", ""}, {"topology", base + "/topology", ""}, {"metrics", base + "/metrics", ""},
		{"logs", base + "/logs", "limit=" + limit}, {"spans", base + "/spans", "limit=" + limit},
	}
	out := Snapshot{Schema: Schema, EpisodeID: episode}
	for i, pl := range planes {
		u := *origin
		u.Path, u.RawQuery = pl.path, pl.query
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return Snapshot{}, err
		}
		req.Header.Set("Accept", "application/json")
		res, err := client.Do(req)
		if err != nil {
			if errors.Is(err, ErrRefused) {
				return Snapshot{}, fmt.Errorf("%w: %s: redirect refused", ErrRefused, pl.name)
			}

			return Snapshot{}, fmt.Errorf("%s: %w", pl.name, err)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, MaxBodyBytes+1))
		_ = res.Body.Close()
		if err != nil {
			return Snapshot{}, fmt.Errorf("%s: %w", pl.name, err)
		}
		if len(body) > MaxBodyBytes {
			return Snapshot{}, fmt.Errorf("%w: %s larger than %d bytes", ErrRefused, pl.name, MaxBodyBytes)
		}
		if res.StatusCode != http.StatusOK {
			return Snapshot{}, fmt.Errorf("%w: %s answered %d", ErrRefused, pl.name, res.StatusCode)
		}
		if mt, _, err := mime.ParseMediaType(res.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			return Snapshot{}, fmt.Errorf("%w: %s is not application/json", ErrRefused, pl.name)
		}
		var r reply
		dec := json.NewDecoder(strings.NewReader(string(body)))
		if err := dec.Decode(&r); err != nil || dec.More() {
			return Snapshot{}, fmt.Errorf("%w: %s is not one ODYS envelope", ErrRefused, pl.name)
		}
		if r.APIVersion != "odys.api.v1" {
			return Snapshot{}, fmt.Errorf("%w: %s api_version %q", ErrRefused, pl.name, r.APIVersion)
		}
		// the server's own refusals and reservations are refusals here too, named, never relabelled
		var state State
		switch r.State {
		case "REPLAY":
			state = ScientificReplay
		case "SYNTHETIC":
			if !a.AllowSimulation {
				return Snapshot{}, fmt.Errorf("%w: %s is SYNTHETIC and simulation is not allowed", ErrRefused, pl.name)
			}
			state = Simulation
		default:
			return Snapshot{}, fmt.Errorf("%w: %s is %s (%s%s)", ErrRefused, pl.name, orUnknown(r.State), orUnknown(r.ReasonCode), suffix(" contract ", r.ContractRef))
		}
		if r.Source.Schema != "odys.brain.episode.v2" || r.Source.SHA256 != a.EpisodeSHA256 {
			return Snapshot{}, fmt.Errorf("%w: %s source is not the approved sealed record (schema %q)", ErrRefused, pl.name, r.Source.Schema)
		}
		if len(r.Data) == 0 || string(r.Data) == "null" {
			return Snapshot{}, fmt.Errorf("%w: %s has no data", ErrRefused, pl.name)
		}
		wantKind := "SEALED_ARCHIVE"
		if state == Simulation {
			wantKind = "SYNTHETIC_FIXTURE"
		}
		switch {
		case pl.name == "topology" && (r.Source.Kind != "DERIVED" || r.Source.Derivation == ""):
			return Snapshot{}, fmt.Errorf("%w: topology must declare DERIVED provenance with its derivation", ErrRefused)
		case pl.name != "topology" && r.Source.Kind != wantKind:
			return Snapshot{}, fmt.Errorf("%w: %s source kind %q does not fit state %s", ErrRefused, pl.name, r.Source.Kind, state)
		}
		if i == 0 {
			var sum Summary
			if err := json.Unmarshal(r.Data, &sum); err != nil || sum.EpisodeID != episode ||
				!shaPattern.MatchString(sum.Origin.BrainViewSHA256) || sum.Origin.BrainViewSchema != "arena.brainview.v1" || sum.Origin.Kind != wantKind {
				return Snapshot{}, fmt.Errorf("%w: summary does not name this episode with a %s BrainView origin", ErrRefused, wantKind)
			}
			out.State, out.Source, out.BrainViewSHA256 = state, r.Source, sum.Origin.BrainViewSHA256
		} else if state != out.State {
			return Snapshot{}, fmt.Errorf("%w: %s is %s while the summary is %s (mixed states)", ErrRefused, pl.name, state, out.State)
		}
		switch pl.name {
		case "summary":
			out.Summary = r.Data
		case "topology":
			out.Topology = r.Data
		case "metrics":
			out.Metrics = r.Data
		case "logs":
			out.Logs = r.Data
		case "spans":
			out.Spans = r.Data
		}
	}

	return out, nil
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}

	return s
}

func suffix(prefix, s string) string {
	if s == "" {
		return ""
	}

	return prefix + s
}
