package brainplane

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// Bounds of every list response.
const (
	MaxLogPage    = 1000
	MaxSpanPage   = 2000
	MaxSeriesPage = 400
)

func (s *Store) state() envelope.State {
	if s.Synthetic {
		return envelope.StateSynthetic
	}

	return envelope.StateReplay
}

func (s *Store) sourceKind() envelope.SourceKind {
	if s.Synthetic {
		return envelope.SourceSyntheticFixture
	}

	return envelope.SourceSealedArchive
}

// Capability is a future Brain capability with no producer in v1.
type Capability struct {
	Route    string
	Contract string
}

// Capabilities lists every Brain-plane capability route that answers
// NOT_IMPLEMENTED until a real producer is attached.
var Capabilities = []Capability{
	{"detections", "odys.inference.record.v1"},
	{"incidents", "odys.incident.v1"},
	{"incident-clusters", "odys.incident.cluster.v1"},
	{"anomaly-scores", "odys.anomaly.score.dist.v1"},
	{"rca-hypotheses", "odys.rca.hypothesis.v1"},
	{"explanations", "odys.explanation.v1"},
	{"decisions", "odys.decision.v1"},
	{"policy-evaluations", "odys.policy.evaluation.v1"},
	{"safety-budgets", "odys.safety.budget.v1"},
	{"approvals", "odys.approval.v1"},
	{"recovery-evaluations", "odys.recovery.evaluation.v1"},
	{"models", "odys.model.descriptor.v1"},
	{"model-health", "odys.model.health.v1"},
	{"inference-telemetry", "odys.model.inference.telemetry.v1"},
	{"inference-logs", "odys.inference.record.v1"},
	{"drift", "odys.model.health.v1"},
	{"decision-audit", "odys.decision.v1"},
}

// answer asks the provider behind one capability route. It reports why
// there is no data, or how many items a provider offered.
type answer func(r providers.Registry, ctx context.Context) (*providers.Availability, int)

func ask[T any](res providers.Result[T]) (*providers.Availability, int) {
	return res.Absent, len(res.Items)
}

// capabilityAnswers routes every capability to its provider.
var capabilityAnswers = map[string]answer{
	"detections": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Detections.Detections(c, providers.Query{}))
	},
	"incidents": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Incidents.Incidents(c, providers.Query{}))
	},
	"incident-clusters": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Incidents.Clusters(c, providers.Query{}))
	},
	"anomaly-scores": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Detections.ScoreDistributions(c, providers.Query{}))
	},
	"rca-hypotheses": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.RCA.Hypotheses(c, providers.Query{}))
	},
	"explanations": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Explanation.Explanations(c, providers.Query{}))
	},
	"decisions": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Decisions.Decisions(c, providers.Query{}))
	},
	"policy-evaluations": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Decisions.PolicyEvaluations(c, providers.Query{}))
	},
	"safety-budgets": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Safety.Budgets(c, providers.Query{}))
	},
	"approvals": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Safety.Approvals(c, providers.Query{}))
	},
	"recovery-evaluations": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Safety.Recoveries(c, providers.Query{}))
	},
	"models": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Models.Models(c))
	},
	"model-health": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Health.Health(c, providers.Query{}))
	},
	"inference-telemetry": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Health.Telemetry(c, providers.Query{}))
	},
	"inference-logs": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Detections.Detections(c, providers.Query{}))
	},
	"drift": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Health.Health(c, providers.Query{}))
	},
	"decision-audit": func(r providers.Registry, c context.Context) (*providers.Availability, int) {
		return ask(r.Decisions.Decisions(c, providers.Query{}))
	},
}

// ReasonProducerNotVerified answers a capability whose provider offers
// data: no producer has a verified, contracted source in v1, so no value is
// ever served from one.
const ReasonProducerNotVerified = "PRODUCER_NOT_VERIFIED"

func (s *Store) capability(c Capability) http.HandlerFunc {
	a, ok := capabilityAnswers[c.Route]
	if !ok {
		panic("brainplane: capability " + c.Route + " has no provider")
	}

	return func(w http.ResponseWriter, r *http.Request) {
		abs, _ := a(s.providers, r.Context())
		switch {
		case abs == nil:
			envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonProducerNotVerified))
		case abs.State == providers.StateUnavailable:
			envelope.Write(w, http.StatusOK, envelope.Unavailable(abs.Reason))
		default:
			envelope.Write(w, http.StatusOK, envelope.NotImplemented(c.Contract))
		}
	}
}

var (
	traceIDRoute = regexp.MustCompile(`^[0-9a-f]{32}$`)
	cursorParam  = regexp.MustCompile(`^[0-9]{1,9}$`)
	nameParam    = regexp.MustCompile(`^[a-z_]{1,64}$`)
	eventParam   = regexp.MustCompile(`^[a-z_]{1,32}$`)
	textParam    = regexp.MustCompile(`^[A-Za-z0-9 ._:/-]{1,64}$`)
	statusParam  = regexp.MustCompile(`^(OK|ERROR|UNSET)$`)
	orderParam   = regexp.MustCompile(`^(asc|desc)$`)
)

// Register mounts every /api/v1/brain/* route on mux.
func (s *Store) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/brain/episodes", s.listEpisodes)
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/summary", s.withEpisode(s.summary))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/topology", s.withEpisode(s.topologyH))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/health", s.withEpisode(s.healthH))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/quality", s.withEpisode(s.qualityH))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/metrics", s.withEpisode(s.metrics))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/logs", s.withEpisode(s.logs))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/spans", s.withEpisode(s.spans))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/traces/{trace}", s.withEpisode(s.trace))
	mux.HandleFunc("GET /api/v1/brain/episodes/{ep}/kubernetes", s.withEpisode(s.kubernetes))
	for _, c := range Capabilities {
		mux.HandleFunc("GET /api/v1/brain/"+c.Route, s.capability(c))
	}
	s.registerODYS(mux)
	mux.HandleFunc("GET /api/v1/brain/odys/live", s.serveLive)
	mux.HandleFunc("GET /api/v1/brain/odys/live/world", s.serveLiveWorld)
	mux.HandleFunc("GET /api/v1/brain/odys/live/decision", s.serveLiveDecision)
	mux.HandleFunc("GET /api/v1/brain/odys/live/series", s.serveLiveSeries)
	mux.HandleFunc("GET /api/v1/brain/odys/live/thoughts", s.serveLiveThoughts)
	mux.HandleFunc("GET /api/v1/brain/odys/live-operations", s.serveLiveOperations)
	mux.HandleFunc("GET /api/v1/brain/odys/approvals", s.serveApprovals)
	mux.HandleFunc("POST /api/v1/brain/odys/approvals/{hash}/{verdict}", s.decideApproval)
	mux.HandleFunc("GET /api/v1/brain/odys/live-episode", s.serveLiveRemediation)
	mux.HandleFunc("GET /api/v1/brain/odys/incident-reports/{id}", s.serveIncidentReport)
	mux.HandleFunc("GET /api/v1/brain/odys/self-telemetry", s.serveSelfTelemetry)
	mux.HandleFunc("/api/v1/brain/", func(w http.ResponseWriter, _ *http.Request) {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
	})
}

func (s *Store) withEpisode(h func(http.ResponseWriter, *http.Request, *loaded)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("ep")
		l, ok := s.eps[id]
		if !EpisodeIDPattern.MatchString(id) || !ok {
			envelope.WriteError(w, http.StatusNotFound, "not_found")
			return
		}
		h(w, r, l)
	}
}

func (s *Store) ok(w http.ResponseWriter, l *loaded, derivation string, data any) {
	src := envelope.Source{Kind: s.sourceKind(), Schema: EpisodeSchema, SHA256: l.sha}
	if derivation != "" {
		src.Kind = envelope.SourceDerived
		src.Derivation = derivation
	}
	w.Header().Set("ETag", `"`+l.sha[:32]+`"`)
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), src, data))
}

func badParam(w http.ResponseWriter) { envelope.WriteError(w, http.StatusBadRequest, "bad_param") }

// EpisodeRef is one entry of the Brain episode index.
type EpisodeRef struct {
	EpisodeID string `json:"episode_id"`
	Window    Window `json:"window"`
	// TwinEpisodeID names, in a dual-cadence bundle, the same episode at
	// its other cadence (window.profile tells which is the BRAIN_5S one)
	TwinEpisodeID string `json:"twin_episode_id,omitempty"`
}

// EpisodeList is a page of the index.
type EpisodeList struct {
	Episodes   []EpisodeRef `json:"episodes"`
	Total      int          `json:"total"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

func (s *Store) listEpisodes(w http.ResponseWriter, r *http.Request) {
	off, limit, err := page(r, 200)
	if err != nil {
		badParam(w)
		return
	}
	out := EpisodeList{Episodes: []EpisodeRef{}, Total: len(s.ids)}
	for i := off; i < len(s.ids) && len(out.Episodes) < limit; i++ {
		out.Episodes = append(out.Episodes, EpisodeRef{EpisodeID: s.ids[i], Window: s.eps[s.ids[i]].h.Window, TwinEpisodeID: s.twin[s.ids[i]]})
	}
	if off+limit < len(s.ids) {
		out.NextCursor = strconv.Itoa(off + limit)
	}
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.sourceKind(), Schema: bundle.BrainManifestSchema}, out))
}

func page(r *http.Request, maxLimit int) (int, int, error) {
	c, err := httpx.Match(r, "cursor", cursorParam)
	if err != nil {
		return 0, 0, err
	}
	off := 0
	if c != "" {
		off, _ = strconv.Atoi(c)
	}
	limit, err := httpx.Int(r, "limit", maxLimit, 1, maxLimit)

	return off, limit, err
}

// Summary describes one episode without its records.
type Summary struct {
	EpisodeID     string       `json:"episode_id"`
	TwinEpisodeID string       `json:"twin_episode_id,omitempty"`
	Origin        Origin       `json:"origin"`
	Window        Window       `json:"window"`
	Completeness  Completeness `json:"completeness"`
	Services      []string     `json:"services"`
	MetricSeries  int          `json:"metric_series"`
	LogRecords    int          `json:"log_records"`
	Spans         int          `json:"spans"`
	Pods          int          `json:"pods"`
	Events        int          `json:"events"`
}

func (s *Store) summary(w http.ResponseWriter, _ *http.Request, l *loaded) {
	svcs := make([]string, 0, len(l.topology.Nodes))
	for _, n := range l.topology.Nodes {
		svcs = append(svcs, n.Service)
	}
	s.ok(w, l, "", Summary{EpisodeID: l.h.EpisodeID, TwinEpisodeID: s.twin[l.h.EpisodeID], Origin: l.h.Origin, Window: l.h.Window, Completeness: l.h.Completeness,
		Services: svcs, MetricSeries: l.h.Counts.MetricSeries, LogRecords: l.h.Counts.Logs, Spans: l.h.Counts.Spans, Pods: l.pods, Events: l.h.Counts.Events})
}

func (s *Store) topologyH(w http.ResponseWriter, _ *http.Request, l *loaded) {
	s.ok(w, l, DerivationTopology, l.topology)
}

func (s *Store) healthH(w http.ResponseWriter, _ *http.Request, l *loaded) {
	s.ok(w, l, DerivationHealth, l.health)
}

func (s *Store) qualityH(w http.ResponseWriter, _ *http.Request, l *loaded) {
	s.ok(w, l, DerivationQuality, l.quality)
}

// SeriesPage is a bounded page of metric series.
type SeriesPage struct {
	Series []MetricSeries `json:"series"`
	Total  int            `json:"total"`
}

func (s *Store) metrics(w http.ResponseWriter, r *http.Request, l *loaded) {
	svc, err1 := httpx.Match(r, "service", serviceNamePattern)
	name, err2 := httpx.Match(r, "name", nameParam)
	if err1 != nil || err2 != nil {
		badParam(w)
		return
	}
	out := SeriesPage{Series: []MetricSeries{}}
	for _, m := range l.metrics {
		if (svc != "" && m.Service != svc) || (name != "" && m.Name != name) {
			continue
		}
		out.Total++
		if len(out.Series) < MaxSeriesPage {
			out.Series = append(out.Series, m)
		}
	}
	s.ok(w, l, "", out)
}

func timeRange(r *http.Request, win Window) (float64, float64, error) {
	from, err := httpx.Float(r, "from_s", 0, 0, win.DurationS)
	if err != nil {
		return 0, 0, err
	}
	to, err := httpx.Float(r, "to_s", win.DurationS, 0, win.DurationS)
	if err != nil || to < from {
		return 0, 0, errors.Join(err, httpx.ErrBadParam)
	}

	return from, to, nil
}

// LogPage is a bounded page of log records. Total counts the records of
// the time range before any other filter; NextCursor resumes the scan.
type LogPage struct {
	Records    []LogRecord `json:"records"`
	Total      int         `json:"total"`
	NextCursor string      `json:"next_cursor,omitempty"`
	PrevCursor string      `json:"prev_cursor,omitempty"`
}

// SpanPage is a bounded page of spans.
type SpanPage struct {
	Spans      []Span `json:"spans"`
	Total      int    `json:"total"`
	NextCursor string `json:"next_cursor,omitempty"`
	PrevCursor string `json:"prev_cursor,omitempty"`
}

func (s *Store) logs(w http.ResponseWriter, r *http.Request, l *loaded) {
	q, err := pageParams(r, l.h.Window, MaxLogPage)
	svc, err2 := httpx.Match(r, "service", serviceNamePattern)
	ev, err3 := httpx.Match(r, "event", eventParam)
	text, err4 := httpx.Match(r, "q", textParam)
	if err != nil || err2 != nil || err3 != nil || err4 != nil {
		badParam(w)
		return
	}
	text = strings.ToLower(text)
	match := func(rec *LogRecord) bool {
		return (svc == "" || rec.Service == svc) && (ev == "" || rec.Event == ev) && (text == "" || logMatches(rec, text))
	}
	p := plane[LogRecord]{s: s, l: l, name: PlaneLogs, chunks: l.h.LogChunks, starts: l.logStart,
		recs: func(e *cacheEntry) []LogRecord { return e.logs }, ts: func(r *LogRecord) float64 { return r.TS }}
	pg, err := p.page(q, match)
	if errors.Is(err, ErrBadCursor) {
		badParam(w)
		return
	}
	if err != nil {
		unavailable(w, err)
		return
	}
	s.ok(w, l, "", LogPage{Records: pg.recs, Total: pg.total, NextCursor: pg.next, PrevCursor: pg.prev})
}

// logMatches is the q filter: a case-insensitive substring of the record's
// Brain-safe text fields.
func logMatches(r *LogRecord, q string) bool {
	for _, f := range []string{r.Event, r.Service, r.Role, r.RequestID, r.TraceID, r.SpanID, r.OrderID, r.EventID, r.DecisionID,
		r.Endpoint, r.Outcome, r.CallSlot, r.QueueSlot, r.DatastoreSlot, r.Kind, r.Op} {
		if f != "" && strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}

	return r.Status != nil && strings.Contains(strconv.Itoa(*r.Status), q)
}

func (s *Store) spans(w http.ResponseWriter, r *http.Request, l *loaded) {
	q, err := pageParams(r, l.h.Window, MaxSpanPage)
	svc, err2 := httpx.Match(r, "service", serviceNamePattern)
	st, err3 := httpx.Match(r, "status", statusParam)
	if err != nil || err2 != nil || err3 != nil {
		badParam(w)
		return
	}
	match := func(sp *Span) bool { return (svc == "" || sp.Service == svc) && (st == "" || sp.Status == st) }
	p := plane[Span]{s: s, l: l, name: PlaneSpans, chunks: l.h.SpanChunks, starts: l.spanStart,
		recs: func(e *cacheEntry) []Span { return e.spans }, ts: func(sp *Span) float64 { return sp.StartS }}
	pg, err := p.page(q, match)
	if errors.Is(err, ErrBadCursor) {
		badParam(w)
		return
	}
	if err != nil {
		unavailable(w, err)
		return
	}
	s.ok(w, l, "", SpanPage{Spans: pg.recs, Total: pg.total, NextCursor: pg.next, PrevCursor: pg.prev})
}

// trace finds a trace through the trace-ordered chunk index (binary search
// on trace id ranges; a trace may straddle chunks).
func (s *Store) trace(w http.ResponseWriter, r *http.Request, l *loaded) {
	id := r.PathValue("trace")
	if !traceIDRoute.MatchString(id) {
		badParam(w)
		return
	}
	tc := l.h.TraceChunks
	out := SpanPage{Spans: []Span{}}
	for i := sort.Search(len(tc), func(i int) bool { return tc[i].LastTraceID >= id }); i < len(tc) && tc[i].FirstTraceID <= id; i++ {
		e, err := s.chunk(l, PlaneTraces, i)
		if err != nil {
			unavailable(w, err)
			return
		}
		for _, sp := range e.spans {
			if sp.TraceID != id {
				continue
			}
			out.Total++
			if len(out.Spans) < MaxSpanPage {
				out.Spans = append(out.Spans, sp)
			}
		}
	}
	if out.Total == 0 {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
		return
	}
	sort.SliceStable(out.Spans, func(i, j int) bool { return out.Spans[i].StartS < out.Spans[j].StartS })
	s.ok(w, l, "", out)
}

func unavailable(w http.ResponseWriter, err error) {
	if errors.Is(err, resource.ErrLimit) {
		envelope.WriteError(w, http.StatusServiceUnavailable, "resource_limit")
		return
	}
	envelope.WriteError(w, http.StatusInternalServerError, "internal")
}

func (s *Store) kubernetes(w http.ResponseWriter, _ *http.Request, l *loaded) {
	s.ok(w, l, "", l.kube)
}
