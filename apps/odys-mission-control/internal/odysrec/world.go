package odysrec

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// The replayed world: the observed service topology and service symptoms
// of one REPLAY BrainView, computed from the view's own bytes in the same
// streaming pass that verifies them (worldSink is the verifier's element
// sink). Only Brain-safe planes are read: spans, logs (role, datastore
// operations), Kubernetes status and events. Nothing here is a detection:
// the values are descriptive measurements, and the definitions travel with
// the answer.

// WorldBucketS is the width of a world time bucket.
const WorldBucketS = 60.0

var worldDefinitions = []string{
	"requests / errors / latency: SERVER spans of the service; an error is a span with status ERROR or an HTTP status >= 500",
	"edges: a span whose parent span belongs to another service (SYNC), or a CONSUMER span (ASYNC); calls are child spans",
	"buckets: 60 s from the view start; p95 is the nearest-rank 95th percentile of SERVER span durations in the bucket",
	"pods / ready / restarts / revision: the last Kubernetes snapshot of the workload in the view (Kubernetes coverage may be partial)",
	"symptoms are factual flags, not detections: ERRORS_OBSERVED, PODS_NOT_READY, CONTAINER_RESTARTS, WARNING_EVENTS",
}

type worldSpan struct {
	parent string
	svc    int
	err    bool
	cons   bool
}

type svcAcc struct {
	role       string
	req, errs  int
	durs       []float64
	buckets    [][]float64
	bucketErrs []int
	ds         map[string]*providers.WorldDatastore
}

type podAcc struct {
	at                   time.Time
	pods, ready, restart int
}

type worldSink struct {
	header
	svcIdx   map[string]int
	svcs     []string
	acc      []*svcAcc
	spanSvc  map[string]int
	spans    []worldSpan
	pods     map[string]map[string]podAcc // workload -> pod -> latest
	revision map[string]*int
	revAt    map[string]time.Time
	events   []worldEvent
	nb       int
	rcUsed   bool // a release-candidate-only feature was seen
}

type worldEvent struct {
	name, kind string
	ev         providers.WorldEvent
}

func newWorldSink() *worldSink {
	return &worldSink{svcIdx: map[string]int{}, spanSvc: map[string]int{}, pods: map[string]map[string]podAcc{},
		revision: map[string]*int{}, revAt: map[string]time.Time{}}
}

func (w *worldSink) Header(v string, win brainplane.ArenaWindow, c brainplane.ArenaCompleteness) error {
	if err := w.header.Header(v, win, c); err != nil {
		return err
	}
	if win.MetricsFrom != nil {
		w.rcUsed = true
	}
	if d := win.End.Sub(win.Start).Seconds(); d > 0 {
		w.nb = int(math.Ceil(d / WorldBucketS))
	}

	return nil
}

func (w *worldSink) svc(name string) int {
	if i, ok := w.svcIdx[name]; ok {
		return i
	}
	i := len(w.svcs)
	w.svcIdx[name] = i
	w.svcs = append(w.svcs, name)
	a := &svcAcc{ds: map[string]*providers.WorldDatastore{}}
	if w.nb > 0 {
		a.buckets, a.bucketErrs = make([][]float64, w.nb), make([]int, w.nb)
	}
	w.acc = append(w.acc, a)

	return i
}

// Metric only notes whether the release-candidate shape is needed.
func (w *worldSink) Metric(m brainplane.ArenaMetricSeries) error {
	if m.Attempt != "" || m.Name == "downstream_attempts_total" || m.Name == "scrape_timestamp_seconds" ||
		(len(m.CallSlot) > 0 && m.CallSlot[0] == 'r') {
		w.rcUsed = true
	}

	return nil
}

func (w *worldSink) Log(l brainplane.ArenaLogRecord) error {
	if l.Service == "" {
		return nil
	}
	a := w.acc[w.svc(l.Service)]
	if a.role == "" && l.Role != "" {
		a.role = l.Role
	}
	if l.Event == "datastore_op" && l.DatastoreSlot != "" {
		d := a.ds[l.DatastoreSlot]
		if d == nil {
			d = &providers.WorldDatastore{Slot: l.DatastoreSlot, Kind: l.DatastoreKind}
			a.ds[l.DatastoreSlot] = d
		}
		d.Ops++
		if l.Outcome != "" && l.Outcome != "ok" {
			d.Errors++
		}
	}

	return nil
}

func (w *worldSink) Span(s brainplane.ArenaSpan) error {
	i := w.svc(s.Service)
	isErr := s.Status == "ERROR" || (s.HTTPStatusCode != nil && *s.HTTPStatusCode >= 500)
	w.spanSvc[s.SpanID] = i
	w.spans = append(w.spans, worldSpan{parent: s.ParentSpanID, svc: i, err: isErr, cons: s.Kind == "CONSUMER"})
	if s.Kind != "SERVER" {
		return nil
	}
	a := w.acc[i]
	ms := float64(s.End.Sub(s.Start).Nanoseconds()) / 1e6
	a.req++
	a.durs = append(a.durs, ms)
	if isErr {
		a.errs++
	}
	if w.nb > 0 {
		b := int(s.Start.Sub(w.win.Start).Seconds() / WorldBucketS)
		if b >= 0 && b < w.nb {
			a.buckets[b] = append(a.buckets[b], ms)
			if isErr {
				a.bucketErrs[b]++
			}
		}
	}

	return nil
}

func (w *worldSink) Pod(p brainplane.ArenaPodStatus) error {
	m := w.pods[p.Workload]
	if m == nil {
		m = map[string]podAcc{}
		w.pods[p.Workload] = m
	}
	if old, ok := m[p.Pod]; ok && old.at.After(p.ObservedAt) {
		return nil
	}
	r := podAcc{at: p.ObservedAt, pods: 1}
	if p.Ready != nil && *p.Ready {
		r.ready = 1
	}
	for _, c := range p.Containers {
		r.restart += c.RestartCount
	}
	m[p.Pod] = r

	return nil
}

func (w *worldSink) Deployment(d brainplane.ArenaDeploymentStatus) error {
	if at, ok := w.revAt[d.Workload]; !ok || !at.After(d.ObservedAt) {
		w.revAt[d.Workload], w.revision[d.Workload] = d.ObservedAt, d.Revision
	}

	return nil
}

func (w *worldSink) Event(e brainplane.ArenaKubernetesEvent) error {
	w.events = append(w.events, worldEvent{name: e.ObjectName, kind: e.ObjectKind,
		ev: providers.WorldEvent{At: e.At.UTC().Format(time.RFC3339Nano), Type: e.Type, Reason: e.Reason, Count: e.Count}})

	return nil
}

// Rollout: the world view keeps each workload's revision from its
// deployments; rollouts add nothing to it.
func (w *worldSink) Rollout(brainplane.ArenaRollout) error { return nil }

func (w *worldSink) isName(n string, names []string) bool {
	for _, x := range names {
		if x == n {
			return true
		}
	}

	return false
}

// nearestRank is the nearest-rank percentile q of xs (sorted in place).
func nearestRank(xs []float64, q float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	sort.Float64s(xs)
	k := int(math.Ceil(q*float64(len(xs)))) - 1
	if k < 0 {
		k = 0
	}
	v := math.Round(xs[k]*1000) / 1000

	return &v
}

// world builds the answer; it is called once, after a verified pass.
func (w *worldSink) world(episode, sha string) providers.ReplayWorld {
	out := providers.ReplayWorld{EpisodeID: episode, BrainViewSHA256: sha, BucketS: WorldBucketS, Definitions: worldDefinitions,
		Window:   providers.TimeWindow{Start: w.win.Start.UTC().Format(time.RFC3339Nano), End: w.win.End.UTC().Format(time.RFC3339Nano)},
		Services: []providers.WorldService{}, Edges: []providers.WorldEdge{}}
	if c := w.comp.Kubernetes.Covered; c != nil {
		out.KubernetesFrom = c.Start.UTC().Format(time.RFC3339Nano)
	}
	// edges
	type ek struct {
		from, to int
		async    bool
	}
	edges := map[ek]*providers.WorldEdge{}
	for _, s := range w.spans {
		p, ok := w.spanSvc[s.parent]
		if !ok || s.parent == "" || p == s.svc {
			continue
		}
		k := ek{p, s.svc, s.cons}
		e := edges[k]
		if e == nil {
			kind := "SYNC"
			if s.cons {
				kind = "ASYNC"
			}
			e = &providers.WorldEdge{From: w.svcs[p], To: w.svcs[s.svc], Kind: kind}
			edges[k] = e
		}
		e.Calls++
		if s.err {
			e.Errors++
		}
	}
	for _, e := range edges {
		out.Edges = append(out.Edges, *e)
	}
	sort.Slice(out.Edges, func(i, j int) bool {
		a, b := out.Edges[i], out.Edges[j]
		return a.From+"\x00"+a.To+"\x00"+a.Kind < b.From+"\x00"+b.To+"\x00"+b.Kind
	})
	// services: every service seen in spans or logs, plus application
	// workloads seen only in Kubernetes status
	names := append([]string(nil), w.svcs...)
	for wl := range w.pods {
		if _, ok := w.svcIdx[wl]; !ok && strings.HasPrefix(wl, "svc-") {
			names = append(names, wl)
		}
	}
	sort.Strings(names)
	// events name a deployment, a replica set or a pod: resolved to the
	// workload that owns them (a pod by the status snapshot, otherwise the
	// longest service name followed by "-")
	podOwner := map[string]string{}
	for wl, m := range w.pods {
		for pod := range m {
			podOwner[pod] = wl
		}
	}
	events := map[string][]providers.WorldEvent{}
	for _, e := range w.events {
		owner := ""
		switch {
		case w.isName(e.name, names):
			owner = e.name
		case podOwner[e.name] != "":
			owner = podOwner[e.name]
		default:
			for _, n := range names {
				if strings.HasPrefix(e.name, n+"-") && len(n) > len(owner) {
					owner = n
				}
			}
		}
		if owner != "" {
			events[owner] = append(events[owner], e.ev)
		}
	}
	for _, name := range names {
		ws := providers.WorldService{Service: name, Buckets: []providers.WorldBucket{}, Datastores: []providers.WorldDatastore{},
			Events: []providers.WorldEvent{}, Symptoms: []string{}, Application: strings.HasPrefix(name, "svc-")}
		if i, ok := w.svcIdx[name]; ok {
			a := w.acc[i]
			ws.Role, ws.Requests, ws.Errors = a.role, a.req, a.errs
			if a.req > 0 {
				r := math.Round(float64(a.errs)/float64(a.req)*1e6) / 1e6
				ws.ErrorRate = &r
			}
			ws.P50Ms, ws.P95Ms = nearestRank(append([]float64(nil), a.durs...), 0.5), nearestRank(a.durs, 0.95)
			peakErr := -1
			for b := range a.buckets {
				wb := providers.WorldBucket{Requests: len(a.buckets[b]), Errors: a.bucketErrs[b], P95Ms: nearestRank(a.buckets[b], 0.95)}
				ws.Buckets = append(ws.Buckets, wb)
				if wb.Errors > 0 && (peakErr < 0 || wb.Errors > ws.Buckets[peakErr].Errors) {
					peakErr = b
				}
				if wb.P95Ms != nil {
					if ws.FirstP95Ms == nil {
						ws.FirstP95Ms = wb.P95Ms
					}
					if ws.PeakP95Ms == nil || *wb.P95Ms > *ws.PeakP95Ms {
						ws.PeakP95Ms = wb.P95Ms
					}
				}
			}
			if peakErr >= 0 {
				ws.PeakBucket = ptr(peakErr)
			}
			for _, d := range a.ds {
				ws.Datastores = append(ws.Datastores, *d)
			}
			sort.Slice(ws.Datastores, func(i, j int) bool { return ws.Datastores[i].Slot < ws.Datastores[j].Slot })
			if a.errs > 0 {
				ws.Symptoms = append(ws.Symptoms, "ERRORS_OBSERVED")
			}
		}
		if m := w.pods[name]; m != nil {
			for _, p := range m {
				ws.Pods, ws.PodsReady, ws.Restarts = ws.Pods+p.pods, ws.PodsReady+p.ready, ws.Restarts+p.restart
			}
			if ws.PodsReady < ws.Pods {
				ws.Symptoms = append(ws.Symptoms, "PODS_NOT_READY")
			}
			if ws.Restarts > 0 {
				ws.Symptoms = append(ws.Symptoms, "CONTAINER_RESTARTS")
			}
		}
		ws.Revision = w.revision[name]
		if ev := events[name]; len(ev) > 0 {
			ws.Events = append(ws.Events, ev...)
			for _, e := range ev {
				if e.Type == "Warning" {
					ws.Symptoms = append(ws.Symptoms, "WARNING_EVENTS")
					break
				}
			}
		}
		out.Services = append(out.Services, ws)
	}
	// the span index is no longer needed
	w.spanSvc, w.spans = nil, nil

	return out
}
