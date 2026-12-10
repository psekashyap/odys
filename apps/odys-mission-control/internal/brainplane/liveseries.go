package brainplane

// Live episode series and the Brain's thoughts over time (Brain-safe, read while an episode runs):
//
//   GET /api/v1/brain/odys/live/series?episode=ep-...    per application service, request rate, 5xx rate and p95 latency
//                                                         at every sample of the newest live view (each point measured
//                                                         over its trailing 60 s), the episode totals, the intervals
//                                                         where 5xx were observed, and each service's own datastores and
//                                                         queues (from metric labels)
//   GET /api/v1/brain/odys/live/thoughts?episode=ep-...  every sealed live Brain decision of the episode, window by
//                                                         window: outcome, confidence and each hypothesis with its prior,
//                                                         posterior and status (each decision checked against the sha256
//                                                         its OBSERVATION.json records)
//
// Live views are cumulative from the episode's start, so the newest view holds every sample so far. They carry metrics
// and Kubernetes status only: no traces until the final capture, so no service-to-service calls are known while the
// episode runs (completeness.traces says so) and none are drawn. Nothing here reads fault, target or evaluator truth.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
)

const liveSeriesTrailingS = 60.0

var liveSeriesDefinitions = []string{
	"each point is measured over the trailing 60 s ending at that sample of the newest live view (shorter at the episode's start)",
	"request rate: the increase of http_requests_total per second; 5xx rate: the same for HTTP status >= 500",
	"p95: the 95th percentile of http_request_duration_seconds over the trailing 60 s, interpolated inside its histogram bucket (as Prometheus histogram_quantile); empty when there were no requests",
	"5xx observed: the samples where any application service answered 5xx in the trailing 60 s; an observation, not a detection and not the fault",
	"dependencies: the service's own datastores (datastore_ops_total labels) and queues (queue_depth labels); errors are datastore operations whose outcome is not ok in the last 60 s",
	"no service-to-service calls: live views carry no traces (completeness.traces), so the call graph is unknown until the seal",
}

// LiveSeriesService is one application service's series.
type LiveSeriesService struct {
	Service  string          `json:"service"`
	RPS      []*float64      `json:"rps"`
	ErrRPS   []*float64      `json:"err_rps"`
	P95MS    []*float64      `json:"p95_ms"`
	Requests int             `json:"requests"`
	Errors   int             `json:"errors"`
	Deps     []LiveSeriesDep `json:"deps"`
}

// LiveSeriesDep is one dependency a service's own metrics name.
type LiveSeriesDep struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Ops60S    int    `json:"ops_60s"`
	Errors60S int    `json:"errors_60s"`
}

// LiveSeriesBand is an interval of 5xx observations, in seconds from the window start.
type LiveSeriesBand struct {
	FromS float64 `json:"from_s"`
	ToS   float64 `json:"to_s"`
}

// LiveSeries is the episode so far, from the newest live view.
type LiveSeries struct {
	EpisodeID   string              `json:"episode_id"`
	View        string              `json:"view"`
	ViewSHA256  string              `json:"view_sha256"`
	WindowStart string              `json:"window_start"`
	WindowEnd   string              `json:"window_end"`
	TrailingS   float64             `json:"trailing_s"`
	TS          []float64           `json:"t_s"`
	Services    []LiveSeriesService `json:"services"`
	TotalRPS    []*float64          `json:"total_rps"`
	TotalErrRPS []*float64          `json:"total_err_rps"`
	// TotalErrStep: 5xx per second over each sample step alone (no trailing window), for when 5xx stopped
	TotalErrStep   []*float64       `json:"total_err_step"`
	ErrorBands     []LiveSeriesBand `json:"error_bands"`
	TracesStatus   string           `json:"traces_status"`
	CallGraphKnown bool             `json:"call_graph_known"`
	Definitions    []string         `json:"definitions"`
}

type seriesView struct {
	Window struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"window"`
	Completeness map[string]struct {
		Status string `json:"status"`
	} `json:"completeness"`
	Metrics []struct {
		Name     string       `json:"name"`
		Service  string       `json:"service"`
		Status   string       `json:"status"`
		Endpoint string       `json:"endpoint"`
		Le       string       `json:"le"`
		Slot     string       `json:"datastore_slot"`
		Kind     string       `json:"kind"`
		Outcome  string       `json:"outcome"`
		Queue    string       `json:"queue_slot"`
		Samples  []liveSample `json:"samples"`
	} `json:"metrics"`
}

// increaseIn is a counter's increase over (from, to] (a reset counts from zero).
func increaseIn(ss []liveSample, from, to time.Time) float64 {
	var prev *liveSample
	total := 0.0
	for i := range ss {
		s := ss[i]
		if s.At.After(to) {
			break
		}
		if !s.At.After(from) {
			prev = &ss[i]
			continue
		}
		if prev != nil {
			if d := s.Value - prev.Value; d >= 0 {
				total += d
			} else {
				total += s.Value
			}
		}
		prev = &ss[i]
	}

	return total
}

// quantile is histogram_quantile over cumulative bucket counts by upper bound (+Inf last); NaN when empty.
func quantile(q float64, les []float64, counts []float64) float64 {
	if len(les) == 0 {
		return math.NaN()
	}
	total := counts[len(counts)-1]
	if total <= 0 {
		return math.NaN()
	}
	rank := q * total
	for i, c := range counts {
		if c >= rank {
			if math.IsInf(les[i], 1) {
				if i == 0 {
					return math.NaN()
				}
				return les[i-1]
			}
			lo, below := 0.0, 0.0
			if i > 0 {
				lo, below = les[i-1], counts[i-1]
			}
			if c == below {
				return les[i]
			}
			return lo + (les[i]-lo)*(rank-below)/(c-below)
		}
	}

	return les[len(les)-1]
}

func fp(v float64) *float64 { return &v }

// BuildLiveSeries measures one live view's series.
func BuildLiveSeries(path, episode string) (LiveSeries, error) {
	f, err := os.Open(path)
	if err != nil {
		return LiveSeries{}, err
	}
	defer f.Close()
	h := sha256.New()
	var v seriesView
	if err := json.NewDecoder(io.TeeReader(io.LimitReader(f, maxLiveViewBytes), h)).Decode(&v); err != nil {
		return LiveSeries{}, err
	}
	out := LiveSeries{EpisodeID: episode, View: filepath.Base(path), ViewSHA256: hex.EncodeToString(h.Sum(nil)),
		WindowStart: v.Window.Start.UTC().Format(time.RFC3339), WindowEnd: v.Window.End.UTC().Format(time.RFC3339),
		TrailingS: liveSeriesTrailingS, TS: []float64{}, Services: []LiveSeriesService{}, TotalRPS: []*float64{},
		TotalErrRPS: []*float64{}, TotalErrStep: []*float64{}, ErrorBands: []LiveSeriesBand{}, TracesStatus: "MISSING", Definitions: liveSeriesDefinitions}
	if c, ok := v.Completeness["traces"]; ok && c.Status != "" {
		out.TracesStatus = c.Status
	}
	// the sample grid: every timestamp of an application service's http_requests_total
	grid := map[time.Time]bool{}
	reqs := map[string][][]liveSample{}
	errs := map[string][][]liveSample{}
	buckets := map[string]map[string][][]liveSample{}
	type depKey struct{ svc, name, kind string }
	depOps := map[depKey][]struct {
		ok bool
		ss []liveSample
	}{}
	for _, m := range v.Metrics {
		if !liveSvcRe.MatchString(m.Service) {
			continue
		}
		switch m.Name {
		case "http_requests_total":
			reqs[m.Service] = append(reqs[m.Service], m.Samples)
			if code, err := strconv.Atoi(m.Status); err == nil && code >= 500 {
				errs[m.Service] = append(errs[m.Service], m.Samples)
			}
			for _, s := range m.Samples {
				grid[s.At] = true
			}
		case "http_request_duration_seconds_bucket":
			if buckets[m.Service] == nil {
				buckets[m.Service] = map[string][][]liveSample{}
			}
			buckets[m.Service][m.Le] = append(buckets[m.Service][m.Le], m.Samples)
		case "datastore_ops_total":
			k := depKey{m.Service, m.Slot + " " + m.Kind, "datastore"}
			depOps[k] = append(depOps[k], struct {
				ok bool
				ss []liveSample
			}{m.Outcome == "ok", m.Samples})
		case "queue_depth":
			k := depKey{m.Service, "queue " + m.Queue, "queue"}
			if _, seen := depOps[k]; !seen {
				depOps[k] = nil
			}
		}
	}
	ts := make([]time.Time, 0, len(grid))
	for t := range grid {
		ts = append(ts, t)
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
	for _, t := range ts {
		out.TS = append(out.TS, t.Sub(v.Window.Start).Seconds())
	}
	names := make([]string, 0, len(reqs))
	for n := range reqs {
		names = append(names, n)
	}
	sort.Strings(names)
	trailing := time.Duration(liveSeriesTrailingS * float64(time.Second))
	span := func(i int) (time.Time, float64) { // the trailing window's start and its length in seconds (nil at the first sample)
		from := ts[i].Add(-trailing)
		if len(ts) > 0 && from.Before(ts[0]) {
			from = ts[0]
		}
		return from, ts[i].Sub(from).Seconds()
	}
	sum := func(sets [][]liveSample, from, to time.Time) float64 {
		t := 0.0
		for _, ss := range sets {
			t += increaseIn(ss, from, to)
		}
		return t
	}
	totR := make([]float64, len(ts))
	totE := make([]float64, len(ts))
	stepE := make([]float64, len(ts))
	for _, n := range names {
		s := LiveSeriesService{Service: n, RPS: make([]*float64, len(ts)), ErrRPS: make([]*float64, len(ts)), P95MS: make([]*float64, len(ts)), Deps: []LiveSeriesDep{}}
		// the bucket bounds of this service, ascending, +Inf last
		type b struct {
			le   float64
			sets [][]liveSample
		}
		var bs []b
		for le, sets := range buckets[n] {
			x, err := strconv.ParseFloat(strings.Replace(le, "+Inf", "Inf", 1), 64)
			if err != nil {
				continue
			}
			bs = append(bs, b{x, sets})
		}
		sort.Slice(bs, func(i, j int) bool { return bs[i].le < bs[j].le })
		for i := range ts {
			from, secs := span(i)
			if secs <= 0 {
				continue
			}
			r, e := sum(reqs[n], from, ts[i]), sum(errs[n], from, ts[i])
			s.RPS[i], s.ErrRPS[i] = fp(r/secs), fp(e/secs)
			totR[i] += r / secs
			totE[i] += e / secs
			if i > 0 {
				stepE[i] += sum(errs[n], ts[i-1], ts[i]) / ts[i].Sub(ts[i-1]).Seconds()
			}
			les, counts := make([]float64, len(bs)), make([]float64, len(bs))
			for j, x := range bs {
				les[j], counts[j] = x.le, sum(x.sets, from, ts[i])
			}
			if q := quantile(0.95, les, counts); !math.IsNaN(q) {
				s.P95MS[i] = fp(math.Round(q*1000*10) / 10)
			}
		}
		if len(ts) > 0 {
			s.Requests = int(sum(reqs[n], ts[0], ts[len(ts)-1]) + 0.5)
			s.Errors = int(sum(errs[n], ts[0], ts[len(ts)-1]) + 0.5)
		}
		out.Services = append(out.Services, s)
	}
	// dependencies, in name order per service
	depNames := make([]depKey, 0, len(depOps))
	for k := range depOps {
		depNames = append(depNames, k)
	}
	sort.Slice(depNames, func(i, j int) bool {
		if depNames[i].svc != depNames[j].svc {
			return depNames[i].svc < depNames[j].svc
		}
		return depNames[i].name < depNames[j].name
	})
	idx := map[string]int{}
	for i, s := range out.Services {
		idx[s.Service] = i
	}
	end, from60 := v.Window.End, v.Window.End.Add(-trailing)
	for _, k := range depNames {
		i, ok := idx[k.svc]
		if !ok {
			continue
		}
		d := LiveSeriesDep{Name: k.name, Kind: k.kind}
		for _, o := range depOps[k] {
			n := increaseIn(o.ss, from60, end)
			d.Ops60S += int(n + 0.5)
			if !o.ok {
				d.Errors60S += int(n + 0.5)
			}
		}
		out.Services[i].Deps = append(out.Services[i].Deps, d)
	}
	in := false
	for i := range ts {
		if i == 0 {
			out.TotalRPS = append(out.TotalRPS, nil)
			out.TotalErrRPS = append(out.TotalErrRPS, nil)
			out.TotalErrStep = append(out.TotalErrStep, nil)
			continue
		}
		out.TotalRPS = append(out.TotalRPS, fp(totR[i]))
		out.TotalErrRPS = append(out.TotalErrRPS, fp(totE[i]))
		out.TotalErrStep = append(out.TotalErrStep, fp(stepE[i]))
		if totE[i] > 0 {
			if !in {
				out.ErrorBands = append(out.ErrorBands, LiveSeriesBand{FromS: out.TS[i], ToS: out.TS[i]})
				in = true
			}
			out.ErrorBands[len(out.ErrorBands)-1].ToS = out.TS[i]
		} else {
			in = false
		}
	}

	return out, nil
}

func (s *Store) serveLiveSeries(w http.ResponseWriter, r *http.Request) {
	ep := r.URL.Query().Get("episode")
	if s.liveLane == "" {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	if !liveEpisodeRe.MatchString(ep) {
		badParam(w)
		return
	}
	p, err := newestLiveView(filepath.Join(s.liveLane, ep))
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NO_LIVE_VIEW_YET"))
		return
	}
	series, err := BuildLiveSeries(p, ep)
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("LIVE_VIEW_UNREADABLE"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.LiveObserved(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: "odys.live-series.v1"}, series))
}

// LiveThoughtHypothesis is one hypothesis of one window's decision.
type LiveThoughtHypothesis struct {
	ID        string  `json:"hypothesis_id"`
	Mechanism string  `json:"mechanism"`
	Component string  `json:"suspected_component"`
	Status    string  `json:"status"`
	Prior     float64 `json:"prior"`
	Posterior float64 `json:"posterior"`
}

// LiveThought is one window's sealed decision, reduced to what the Brain thought.
type LiveThought struct {
	Seq        int                     `json:"seq"`
	DecisionID string                  `json:"decision_id"`
	DecidedAt  string                  `json:"decided_at"`
	Outcome    string                  `json:"outcome"`
	Selected   string                  `json:"selected_action_id"`
	Confidence float64                 `json:"confidence"`
	Grade      string                  `json:"evidence_grade"`
	SHA256     string                  `json:"sha256"`
	Hypotheses []LiveThoughtHypothesis `json:"hypotheses"`
}

// LiveThoughts is every sealed live decision of an episode, in window order.
type LiveThoughts struct {
	EpisodeID string        `json:"episode_id"`
	Windows   []LiveThought `json:"windows"`
}

// BuildLiveThoughts reads every window's sealed decision of the episode (a window without a verified decision is left out).
func BuildLiveThoughts(root, ep string) LiveThoughts {
	out := LiveThoughts{EpisodeID: ep, Windows: []LiveThought{}}
	ents, _ := os.ReadDir(filepath.Join(root, ep))
	var seqs []int
	for _, e := range ents {
		if e.IsDir() && liveSeqDirRe.MatchString(e.Name()) {
			n, _ := strconv.Atoi(strings.TrimLeft(e.Name(), "0"))
			seqs = append(seqs, n)
		}
	}
	sort.Ints(seqs)
	for _, n := range seqs {
		d, ok := liveBrainDecision(root, ep, n)
		if !ok {
			continue
		}
		var rec struct {
			DecisionID string `json:"decision_id"`
			DecidedAt  string `json:"decided_at"`
			Outcome    struct {
				Kind     string `json:"kind"`
				Selected string `json:"selected_action_id"`
			} `json:"outcome"`
			Confidence struct {
				Value float64 `json:"value"`
				Grade string  `json:"evidence_grade"`
			} `json:"confidence"`
			Hypotheses []LiveThoughtHypothesis `json:"hypotheses"`
		}
		if json.Unmarshal(d.Record, &rec) != nil {
			continue
		}
		if rec.Hypotheses == nil {
			rec.Hypotheses = []LiveThoughtHypothesis{}
		}
		out.Windows = append(out.Windows, LiveThought{Seq: n, DecisionID: rec.DecisionID, DecidedAt: rec.DecidedAt, Outcome: rec.Outcome.Kind,
			Selected: rec.Outcome.Selected, Confidence: rec.Confidence.Value, Grade: rec.Confidence.Grade, SHA256: d.SHA256, Hypotheses: rec.Hypotheses})
	}

	return out
}

func (s *Store) serveLiveThoughts(w http.ResponseWriter, r *http.Request) {
	ep := r.URL.Query().Get("episode")
	if s.live == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	if !liveEpisodeRe.MatchString(ep) {
		badParam(w)
		return
	}
	envelope.Write(w, http.StatusOK, envelope.LiveObserved(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: "odys.decision.v2"}, BuildLiveThoughts(s.live.dir, ep)))
}
