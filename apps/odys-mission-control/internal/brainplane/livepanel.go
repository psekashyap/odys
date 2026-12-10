package brainplane

// Live episode panels (Brain-safe, read while an episode runs):
//
//   GET /api/v1/brain/odys/live/world?episode=ep-...      the newest live-lane BrainView of the episode, measured per
//                                                          service over its last 60 s (requests, 5xx errors, pods ready)
//   GET /api/v1/brain/odys/live/decision?episode=&seq=     the live loop's sealed Brain decision of one window (newest
//                                                          when seq is absent), checked against the sha256 its
//                                                          OBSERVATION.json records: the decision with its explanation
//
// Both read only Brain-safe inputs: the live lane holds the executor's Brain-safe live views (metrics and Kubernetes
// status; traces and logs are absent until the final capture, so the live world has no edges), and the decision is the
// Brain's own sealed output on those views. No fault, target or evaluator truth is read.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

const (
	liveWorldRecentS  = 60.0
	maxLiveViewBytes  = 256 << 20
	maxLiveDecisionsB = 8 << 20
)

var (
	liveEpisodeRe = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	liveViewRe    = regexp.MustCompile(`^live-(\d{4})\.brainview(-5s)?\.json$`)
	liveSeqDirRe  = regexp.MustCompile(`^\d{4}$`)
	liveSvcRe     = regexp.MustCompile(`^svc-\d{3}$`)
)

var liveWorldDefinitions = []string{
	"live: the newest Brain-safe live view of the episode (the executor's live lane); traces are not in live views, so no calls are drawn",
	"requests / errors: the increase of http_requests_total over the last 60 s of the view; an error is an HTTP status >= 500",
	"pods / ready / restarts: the last Kubernetes snapshot of the workload in the view",
	"symptoms are factual flags, not detections: ERRORS_OBSERVED, PODS_NOT_READY",
}

// SetLiveLane names the executor's live lane root (<local home>/live-lane: one directory per episode).
func (s *Store) SetLiveLane(dir string) { s.liveLane = dir }

type liveSample struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

type liveView struct {
	Window struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"window"`
	Metrics []struct {
		Name    string       `json:"name"`
		Service string       `json:"service"`
		Status  string       `json:"status"`
		Samples []liveSample `json:"samples"`
	} `json:"metrics"`
	Kubernetes struct {
		Pods []struct {
			ObservedAt time.Time `json:"observed_at"`
			Workload   string    `json:"workload"`
			Pod        string    `json:"pod"`
			Ready      bool      `json:"ready"`
			Containers []struct {
				RestartCount int `json:"restart_count"`
			} `json:"containers"`
		} `json:"pods"`
	} `json:"kubernetes"`
}

// newestLiveView is the newest live view file of the episode (the 5 s view when present).
func newestLiveView(dir string) (string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	best, bestSeq, best5 := "", -1, false
	for _, e := range ents {
		m := liveViewRe.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		five := m[2] != ""
		if n > bestSeq || (n == bestSeq && five && !best5) {
			best, bestSeq, best5 = e.Name(), n, five
		}
	}
	if best == "" {
		return "", os.ErrNotExist
	}

	return filepath.Join(dir, best), nil
}

// increase is a counter's increase after from (a reset counts from zero).
func increase(ss []liveSample, from time.Time) float64 {
	var prev *liveSample
	total := 0.0
	for i := range ss {
		s := ss[i]
		if !s.At.After(from) { // the baseline: the sample at or just before the start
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

// LiveWorld measures one live view: per application service, its requests and 5xx errors over the last 60 s and its pods.
func LiveWorld(path, episode string) (providers.ReplayWorld, error) {
	f, err := os.Open(path)
	if err != nil {
		return providers.ReplayWorld{}, err
	}
	defer f.Close()
	h := sha256.New()
	var v liveView
	if err := json.NewDecoder(io.TeeReader(io.LimitReader(f, maxLiveViewBytes), h)).Decode(&v); err != nil {
		return providers.ReplayWorld{}, err
	}
	from := v.Window.End.Add(-time.Duration(liveWorldRecentS * float64(time.Second)))
	type acc struct {
		req, errs     float64
		pods, ready   int
		restarts      int
		latest        map[string]time.Time
		hasPodsRecord bool
	}
	svcs := map[string]*acc{}
	get := func(n string) *acc {
		a := svcs[n]
		if a == nil {
			a = &acc{latest: map[string]time.Time{}}
			svcs[n] = a
		}
		return a
	}
	for _, m := range v.Metrics {
		if m.Name != "http_requests_total" || !liveSvcRe.MatchString(m.Service) {
			continue
		}
		a := get(m.Service)
		d := increase(m.Samples, from)
		a.req += d
		if code, err := strconv.Atoi(m.Status); err == nil && code >= 500 {
			a.errs += d
		}
	}
	type podSeen struct {
		at       time.Time
		ready    bool
		restarts int
	}
	pods := map[string]map[string]podSeen{}
	for _, p := range v.Kubernetes.Pods {
		if !liveSvcRe.MatchString(p.Workload) {
			continue
		}
		r := 0
		for _, c := range p.Containers {
			r += c.RestartCount
		}
		if pods[p.Workload] == nil {
			pods[p.Workload] = map[string]podSeen{}
		}
		if old, ok := pods[p.Workload][p.Pod]; !ok || p.ObservedAt.After(old.at) {
			pods[p.Workload][p.Pod] = podSeen{at: p.ObservedAt, ready: p.Ready, restarts: r}
		}
	}
	for wl, ps := range pods {
		a := get(wl)
		a.hasPodsRecord = true
		for _, p := range ps {
			a.pods++
			if p.ready {
				a.ready++
			}
			a.restarts += p.restarts
		}
	}
	names := make([]string, 0, len(svcs))
	for n := range svcs {
		names = append(names, n)
	}
	sort.Strings(names)
	out := providers.ReplayWorld{EpisodeID: episode, BrainViewSHA256: hex.EncodeToString(h.Sum(nil)), BucketS: liveWorldRecentS,
		Window:   providers.TimeWindow{Start: v.Window.Start.UTC().Format(time.RFC3339), End: v.Window.End.UTC().Format(time.RFC3339)},
		Services: []providers.WorldService{}, Edges: []providers.WorldEdge{}, Definitions: liveWorldDefinitions}
	for _, n := range names {
		a := svcs[n]
		ws := providers.WorldService{Service: n, Requests: int(a.req + 0.5), Errors: int(a.errs + 0.5), Pods: a.pods, PodsReady: a.ready,
			Restarts: a.restarts, Application: true, Buckets: []providers.WorldBucket{}, Datastores: []providers.WorldDatastore{},
			Events: []providers.WorldEvent{}, Symptoms: []string{}}
		if a.req > 0 {
			r := a.errs / a.req
			ws.ErrorRate = &r
		}
		if ws.Errors > 0 {
			ws.Symptoms = append(ws.Symptoms, "ERRORS_OBSERVED")
		}
		if a.hasPodsRecord && a.ready < a.pods {
			ws.Symptoms = append(ws.Symptoms, "PODS_NOT_READY")
		}
		out.Services = append(out.Services, ws)
	}

	return out, nil
}

func (s *Store) serveLiveWorld(w http.ResponseWriter, r *http.Request) {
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
	world, err := LiveWorld(p, ep)
	if err != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("LIVE_VIEW_UNREADABLE"))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.LiveObserved(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: "odys.live-world.v1"}, world))
}

// LiveBrainDecision is one window's sealed live Brain decision (odys.decision.v2) with where it came from.
type LiveBrainDecision struct {
	Episode string          `json:"episode"`
	Seq     int             `json:"seq"`
	SHA256  string          `json:"sha256"`
	Record  json.RawMessage `json:"record"`
	// Policy: the selected action's tier, TTL and cooldown in the remediation policy (nil: none selected or not configured)
	Policy *ActionPolicy `json:"policy"`
}

// liveDecision reads <root>/<ep>/<seq>/brain/decision.json and checks it against OBSERVATION.json's brain.decision_sha256.
func liveBrainDecision(root, ep string, seq int) (LiveBrainDecision, bool) {
	dir := filepath.Join(root, ep, strconv.Itoa(10000 + seq)[1:])
	ob, err := os.ReadFile(filepath.Join(dir, "OBSERVATION.json"))
	if err != nil || len(ob) > maxLiveDecisionsB {
		return LiveBrainDecision{}, false
	}
	var o struct {
		Brain *struct {
			DecisionSHA256 string `json:"decision_sha256"`
		} `json:"brain"`
	}
	if json.Unmarshal(ob, &o) != nil || o.Brain == nil || o.Brain.DecisionSHA256 == "" {
		return LiveBrainDecision{}, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "brain", "decision.json"))
	if err != nil || len(b) > maxLiveDecisionsB {
		return LiveBrainDecision{}, false
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != o.Brain.DecisionSHA256 {
		return LiveBrainDecision{}, false
	}
	var schema struct {
		Schema string `json:"schema"`
	}
	if json.Unmarshal(b, &schema) != nil || schema.Schema != "odys.decision.v2" {
		return LiveBrainDecision{}, false
	}

	return LiveBrainDecision{Episode: ep, Seq: seq, SHA256: o.Brain.DecisionSHA256, Record: b}, true
}

var liveDecisionIDRe = regexp.MustCompile(`^dec-[0-9a-f]{24}$`)

// ActionPolicy is one action's governance values in the remediation policy (odys.remediation-policy.v1).
type ActionPolicy struct {
	Tier       string `json:"tier"`
	TTLS       int    `json:"ttl_s"`
	CooldownS  int    `json:"cooldown_s"`
	MaxPods    *int   `json:"max_pods"`
	PolicyFile string `json:"policy_file"`
}

// SetRemediationPolicy names the remediation policy file whose per-action TTL and cooldown the live decision answer shows.
func (s *Store) SetRemediationPolicy(path string) { s.remPolicy = path }

func actionPolicy(path, kind string) *ActionPolicy {
	if path == "" || kind == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 1<<20 {
		return nil
	}
	var p struct {
		Schema  string `json:"schema"`
		Actions map[string]struct {
			Tier        string `json:"tier"`
			TTLS        int    `json:"ttl_s"`
			CooldownS   int    `json:"cooldown_s"`
			BlastRadius struct {
				MaxPods *int `json:"max_pods"`
			} `json:"blast_radius"`
		} `json:"actions"`
	}
	if json.Unmarshal(b, &p) != nil || p.Schema != "odys.remediation-policy.v1" {
		return nil
	}
	a, ok := p.Actions[kind]
	if !ok {
		return nil
	}
	return &ActionPolicy{Tier: a.Tier, TTLS: a.TTLS, CooldownS: a.CooldownS, MaxPods: a.BlastRadius.MaxPods, PolicyFile: filepath.Base(path)}
}

// decisionKind is the decision id and the selected action kind of a decision record.
func decisionKind(b []byte) (string, string) {
	var d struct {
		DecisionID string `json:"decision_id"`
		Outcome    struct {
			Selected string `json:"selected_action_id"`
		} `json:"outcome"`
		Candidates []struct {
			ActionID string `json:"action_id"`
			Kind     string `json:"kind"`
		} `json:"candidate_actions"`
	}
	if json.Unmarshal(b, &d) != nil {
		return "", ""
	}
	for _, c := range d.Candidates {
		if d.Outcome.Selected != "" && c.ActionID == d.Outcome.Selected {
			return d.DecisionID, c.Kind
		}
	}
	return d.DecisionID, ""
}

func (s *Store) serveLiveDecision(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ep := q.Get("episode")
	if s.live == nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_CONFIGURED"))
		return
	}
	want := q.Get("decision_id")
	if !liveEpisodeRe.MatchString(ep) || (want != "" && !liveDecisionIDRe.MatchString(want)) {
		badParam(w)
		return
	}
	answer := func(d LiveBrainDecision) {
		_, kind := decisionKind(d.Record)
		d.Policy = actionPolicy(s.remPolicy, kind)
		envelope.Write(w, http.StatusOK, envelope.LiveObserved(envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: "odys.decision.v2"}, d))
	}
	root := s.live.dir
	seq := -1
	if v := q.Get("seq"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 9999 {
			badParam(w)
			return
		}
		seq = n
	}
	if seq < 0 { // the newest window with a sealed decision (with decision_id: the newest window that decided it)
		ents, _ := os.ReadDir(filepath.Join(root, ep))
		var seqs []int
		for _, e := range ents {
			if e.IsDir() && liveSeqDirRe.MatchString(e.Name()) {
				n, _ := strconv.Atoi(strings.TrimLeft(e.Name(), "0"))
				seqs = append(seqs, n)
			}
		}
		sort.Sort(sort.Reverse(sort.IntSlice(seqs)))
		for _, n := range seqs {
			d, ok := liveBrainDecision(root, ep, n)
			if !ok {
				continue
			}
			if id, _ := decisionKind(d.Record); want != "" && id != want {
				continue
			}
			answer(d)
			return
		}
		envelope.Write(w, http.StatusOK, envelope.Unavailable("NO_LIVE_DECISION_YET"))
		return
	}
	d, ok := liveBrainDecision(root, ep, seq)
	if !ok {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
		return
	}
	answer(d)
}
