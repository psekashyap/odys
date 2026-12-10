package brainplane

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// The Brain store keeps, per episode, only the header, the metric series,
// the Kubernetes view and the derivations. Log and span records stay on
// disk in their chunks and are decoded on demand through a cache bounded in
// bytes and charged to the store's memory account.

// DefaultChunkCacheBytes bounds the decoded chunks kept for reuse. A
// cached chunk is charged its retained size (see retained), measured from
// its records rather than estimated from the encoded bytes.
const DefaultChunkCacheBytes int64 = 48 << 20

// chunkDecodes bounds concurrent chunk decodes (each peaks at
// Amplification x its encoded size).
const chunkDecodes = 2

// OpenOptions tunes the store.
type OpenOptions struct {
	// ChunkCacheBytes bounds decoded chunks kept in memory (estimated);
	// <= 0 uses DefaultChunkCacheBytes.
	ChunkCacheBytes int64
	// OnIntegrityFailure, if set, is told about every read refused because
	// a sealed file no longer matches its seal (bundle.ErrInvalid), so a
	// release-enforcing server can stop serving altogether.
	OnIntegrityFailure func(error)
}

type loaded struct {
	h        EpisodeHeader
	sha      string
	metrics  []MetricSeries
	kube     KubernetesView
	pods     int
	topology Topology
	health   Health
	quality  Quality
	// first ordinal of every chunk, plus the total as a sentinel
	logStart   []int
	spanStart  []int
	traceStart []int
}

// Store is the verified Brain plane of one bundle.
type Store struct {
	BundleID  string
	Synthetic bool
	Kind      string
	ids       []string
	eps       map[string]*loaded
	providers providers.Registry
	live      *LiveObservations          // odys-live-v1 (liveobs.go); nil: not configured
	liveLane  string                     // the executor's live lane root (livepanel.go); "": not configured
	remPolicy string                     // the remediation policy file (livepanel.go); "": not configured
	liveOps   LiveOperationsSource       // odys.live-operation.v1 (liveops.go); nil: not configured
	liveRem   *LiveRemediation           // approvals and the connector journal (approvals.go); nil: not configured
	incident  *providers.IncidentReports // odys.incident-report.v1 (incident.go); nil: not configured
	selfTel   *selfTelemetry             // odys.self-telemetry.v1 (selftelemetry.go); nil: not configured
	part      *bundle.Partition
	acct      resource.Account
	cache     *chunkCache
	integrity func(error)
	manifest  bundle.BrainManifest
	// twin maps each episode of a dual-cadence bundle to its other cadence
	// (the same Factory episode); nil otherwise
	twin map[string]string
}

// Manifest is the verified BRAIN-MANIFEST.json.
func (s *Store) Manifest() bundle.BrainManifest { return s.manifest }

// Sealed is the sealed sha256 of a partition-relative path ("" when the
// partition seal does not list it).
func (s *Store) Sealed(rel string) string { return s.part.Sealed(rel) }

// SetProviders replaces the future-Brain providers (default: every
// capability NOT_IMPLEMENTED).
func (s *Store) SetProviders(r providers.Registry) { s.providers = r }

// Close releases the brain partition.
func (s *Store) Close() error { return s.part.Close() }

// Open verifies the bundle's brain/ partition and every episode in it. It
// never opens the evaluator partition.
func Open(dir string, allowSynthetic bool) (*Store, error) {
	return OpenWith(dir, allowSynthetic, OpenOptions{})
}

var episodeFile = regexp.MustCompile(`^episodes/(ep-[0-9a-f]{20})/(EPISODE\.json|metrics\.json|kubernetes\.json|(logs|spans|traces)-([0-9]{5})\.json)$`)

// OpenWith is Open with options. Every chunk is decoded and checked once,
// one at a time, before anything is served.
func OpenWith(dir string, allowSynthetic bool, o OpenOptions) (*Store, error) {
	d, id, err := bundle.ReadDescriptor(dir)
	if err != nil {
		return nil, err
	}
	if d.Synthetic && !allowSynthetic {
		return nil, bundle.ErrSynthetic
	}
	p, err := bundle.OpenPartition(dir, bundle.PartitionBrain, d)
	if err != nil {
		return nil, err
	}
	s, err := open(p, id, d, o)
	if err != nil {
		p.Close()
		return nil, err
	}

	return s, nil
}

// OpenVerified builds the store over a brain partition the caller already
// opened and verified against the descriptor it parsed (see
// bundle.OpenPartitionAt), so the descriptor is never read again by path.
// On error the partition is closed.
func OpenVerified(p *bundle.Partition, d bundle.Descriptor, id string, allowSynthetic bool, o OpenOptions) (*Store, error) {
	if d.Synthetic && !allowSynthetic {
		p.Close()
		return nil, bundle.ErrSynthetic
	}
	s, err := open(p, id, d, o)
	if err != nil {
		p.Close()
		return nil, err
	}

	return s, nil
}

func open(p *bundle.Partition, id string, d bundle.Descriptor, o OpenOptions) (*Store, error) {
	m, err := bundle.ReadBrainManifest(p)
	if err != nil {
		return nil, err
	}
	if m.Synthetic != d.Synthetic {
		return nil, fmt.Errorf("%w: manifest synthetic flag disagrees with BUNDLE.json", bundle.ErrInvalid)
	}
	// a FACTORY_V2_EPISODE partition (Phase H) holds one episode and the
	// ODYS members its manifest lists; nothing else outside episodes/
	// (dual-cadence: or two, its 15 s and its BRAIN_5S projection, the
	// latter named by episode_5s)
	dual := m.Episode5s != ""
	if (m.ExportKind == "") != (m.ODYS == nil) || (m.ExportKind != "" && (m.ExportKind != bundle.ExportKindFactoryEpisode || len(m.Episodes) != 1 && !dual)) {
		return nil, fmt.Errorf("%w: manifest export kind", bundle.ErrInvalid)
	}
	if dual && (m.ExportKind != bundle.ExportKindFactoryEpisode || len(m.Episodes) != 2 || m.Episodes[0] != m.Episode5s && m.Episodes[1] != m.Episode5s) {
		return nil, fmt.Errorf("%w: manifest episode_5s must name one of exactly two FACTORY_V2_EPISODE episodes", bundle.ErrInvalid)
	}
	members := map[string]bool{"BRAIN-MANIFEST.json": true}
	if o := m.ODYS; o != nil {
		for _, rel := range append(append([]string{o.Index, o.View}, o.Records...), o.Governance...) {
			members[rel] = true
		}
		if o.View5s != "" {
			members[o.View5s] = true
		}
	}
	for _, rel := range p.Files("") {
		if !strings.HasPrefix(rel, "episodes/") && !members[rel] {
			return nil, fmt.Errorf("%w: unexpected brain file %s", bundle.ErrInvalid, rel)
		}
	}
	for rel := range members {
		if p.Sealed(rel) == "" {
			return nil, fmt.Errorf("%w: listed brain member %s is not sealed", bundle.ErrInvalid, rel)
		}
	}
	capacity := o.ChunkCacheBytes
	if capacity <= 0 {
		capacity = DefaultChunkCacheBytes
	}
	s := &Store{BundleID: id, Synthetic: d.Synthetic, Kind: d.BundleKind, eps: map[string]*loaded{}, providers: providers.Default(), part: p,
		integrity: o.OnIntegrityFailure, manifest: m}
	s.cache = newChunkCache(capacity, &s.acct)
	listed := map[string]bool{}
	for _, ep := range m.Episodes {
		if !EpisodeIDPattern.MatchString(ep) {
			return nil, fmt.Errorf("%w: manifest episode id", bundle.ErrInvalid)
		}
		listed[ep] = true
	}
	files := map[string]map[string]bool{}
	for _, rel := range p.Files("episodes/") {
		g := episodeFile.FindStringSubmatch(rel)
		if g == nil {
			if strings.Count(rel, "/") == 1 && strings.HasSuffix(rel, ".json") {
				return nil, fmt.Errorf("%w: %s is an odys.brain.episode.v1 file: unsupported schema (E_UNSUPPORTED_SCHEMA), re-export the bundle", bundle.ErrInvalid, rel)
			}

			return nil, fmt.Errorf("%w: unexpected brain file %s", bundle.ErrInvalid, rel)
		}
		if !listed[g[1]] {
			return nil, fmt.Errorf("%w: %s belongs to no listed episode", bundle.ErrInvalid, rel)
		}
		if files[g[1]] == nil {
			files[g[1]] = map[string]bool{}
		}
		files[g[1]][g[2]] = true
	}
	wantOrigin := "SEALED_ARCHIVE"
	if d.Synthetic {
		wantOrigin = "SYNTHETIC_FIXTURE"
	}
	var window *Window
	for _, ep := range m.Episodes {
		l, err := s.load(ep, files[ep], wantOrigin)
		if err != nil {
			return nil, err
		}
		// Structural side-channel defense: every Brain episode of a bundle
		// shares one window and step, so shape cannot reveal the arm. A
		// dual-cadence bundle holds one Factory episode at two cadences: the
		// episode_5s projection is BRAIN_5S on the 5 s step, the other the
		// 72427b7 15 s one, and both share the window duration.
		if is5s := ep == m.Episode5s; is5s != (l.h.Window.Profile == ProfileBrain5S) || !is5s && l.h.Window.Profile != "" {
			return nil, fmt.Errorf("%w: episode %s profile %q disagrees with the manifest's episode_5s", bundle.ErrInvalid, ep, l.h.Window.Profile)
		}
		w := l.h.Window
		if dual {
			w = Window{DurationS: w.DurationS}
		}
		if window == nil {
			window = &w
		} else if *window != w {
			return nil, fmt.Errorf("%w: episode %s window differs from the bundle's (arm side channel)", bundle.ErrInvalid, ep)
		}
		s.eps[ep] = l
		s.ids = append(s.ids, ep)
	}
	sort.Strings(s.ids)
	if dual {
		s.twin = map[string]string{m.Episodes[0]: m.Episodes[1], m.Episodes[1]: m.Episodes[0]}
	}

	return s, nil
}

func decodeStrict(raw []byte, v any) error {
	if err := bundle.StrictJSON(raw, v); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidEpisode, err)
	}

	return nil
}

func starts[T any](idx []T, records func(T) int) []int {
	out := make([]int, 0, len(idx)+1)
	n := 0
	for _, c := range idx {
		out = append(out, n)
		n += records(c)
	}

	return append(out, n)
}

// load verifies one episode completely: header, metric series, Kubernetes
// view, every chunk (strict decode, per-record rules, order, index
// agreement), and that the time-ordered and trace-ordered span chunks hold
// the same spans. The derivations are computed on the way.
func (s *Store) load(id string, have map[string]bool, wantOrigin string) (*loaded, error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: episode %s: %s", bundle.ErrInvalid, id, fmt.Sprintf(format, args...))
	}
	// failed keeps the cause matchable (a resource refusal stays one)
	failed := func(what string, err error) error {
		return fmt.Errorf("%w: episode %s: %s: %w", bundle.ErrInvalid, id, what, err)
	}
	dir := "episodes/" + id + "/"
	raw, sha, err := s.part.Read(dir + HeaderFile)
	if err != nil {
		return nil, failed(HeaderFile, err)
	}
	l := &loaded{sha: sha}
	if err := decodeStrict(raw, &l.h); err != nil {
		return nil, bad("%v", err)
	}
	h := &l.h
	if h.EpisodeID != id || h.Origin.Kind != wantOrigin {
		return nil, bad("identity/origin")
	}
	val := newEpisodeValidator(h.Window)
	val.header(h.Schema, h.EpisodeID, h.Origin)
	val.completeness(h.Completeness, h.Counts.Logs, h.Counts.MetricSeries, h.Counts.Spans, h.Counts.Pods+h.Counts.Deployments+h.Counts.Events)
	if err := val.err(); err != nil {
		return nil, bad("%v", err)
	}
	// the chunk files present are exactly the indexed ones
	want := map[string]bool{HeaderFile: true, MetricsFile: true, KubernetesFile: true}
	for plane, n := range map[string]int{PlaneLogs: len(h.LogChunks), PlaneSpans: len(h.SpanChunks), PlaneTraces: len(h.TraceChunks)} {
		for i := 0; i < n; i++ {
			want[ChunkName(plane, i)] = true
		}
	}
	if len(have) != len(want) {
		return nil, bad("holds %d files, its header indexes %d", len(have), len(want))
	}
	for f := range want {
		if !have[f] {
			return nil, bad("indexed file %s is missing", f)
		}
	}
	// every chunk's index digest is its sealed digest (the index binds its
	// files; the seal is re-checked on every read)
	for plane, n := range map[string]int{PlaneLogs: len(h.LogChunks), PlaneSpans: len(h.SpanChunks), PlaneTraces: len(h.TraceChunks)} {
		for i := 0; i < n; i++ {
			var sha string
			switch plane {
			case PlaneLogs:
				sha = h.LogChunks[i].SHA256
			case PlaneSpans:
				sha = h.SpanChunks[i].SHA256
			default:
				sha = h.TraceChunks[i].SHA256
			}
			if sealed := s.part.Sealed(dir + ChunkName(plane, i)); sha == "" || sha != sealed {
				return nil, bad("%s index digest does not match its seal", ChunkName(plane, i))
			}
		}
	}
	l.logStart = starts(h.LogChunks, func(c TimeChunk) int { return c.Records })
	l.spanStart = starts(h.SpanChunks, func(c TimeChunk) int { return c.Records })
	l.traceStart = starts(h.TraceChunks, func(c TraceChunk) int { return c.Records })
	if l.logStart[len(h.LogChunks)] != h.Counts.Logs || l.spanStart[len(h.SpanChunks)] != h.Counts.Spans ||
		l.traceStart[len(h.TraceChunks)] != h.Counts.Spans {
		return nil, bad("chunk index counts disagree with the header counts")
	}

	raw, _, err = s.part.Read(dir + MetricsFile)
	if err != nil {
		return nil, failed(MetricsFile, err)
	}
	var mf MetricSeriesFile
	if err := decodeStrict(raw, &mf); err != nil {
		return nil, bad("%v", err)
	}
	der := newDeriver(h.Window)
	for i, m := range mf.Series {
		val.metric(i, m)
		der.metric(m)
	}
	l.metrics = nonNil(mf.Series)
	raw, _, err = s.part.Read(dir + KubernetesFile)
	if err != nil {
		return nil, failed(KubernetesFile, err)
	}
	if err := decodeStrict(raw, &l.kube); err != nil {
		return nil, bad("%v", err)
	}
	pods := map[string]bool{}
	for i, p := range l.kube.Pods {
		val.pod(i, p)
		pods[p.Pod] = true
	}
	for i, x := range l.kube.Deployments {
		val.deployment(i, x)
	}
	for i, e := range l.kube.Events {
		val.event(i, e)
	}
	l.pods = len(pods)
	if len(mf.Series) != h.Counts.MetricSeries || len(l.kube.Pods) != h.Counts.Pods ||
		len(l.kube.Deployments) != h.Counts.Deployments || len(l.kube.Events) != h.Counts.Events {
		return nil, bad("metric/Kubernetes counts disagree with the header")
	}
	der.k8s = h.Counts.Pods + h.Counts.Deployments + h.Counts.Events
	if err := val.err(); err != nil {
		return nil, bad("%v", err)
	}

	// logs: time order within and across chunks, index bounds exact
	last := -1.0
	for i, c := range h.LogChunks {
		recs, err := s.readLogChunk(dir, i)
		if err != nil {
			return nil, failed(ChunkName(PlaneLogs, i), err)
		}
		if len(recs) != c.Records || c.Records == 0 || c.Records > MaxChunkRecords || recs[0].TS != c.FromS || recs[len(recs)-1].TS != c.ToS {
			return nil, bad("logs chunk %d disagrees with its index", i)
		}
		for j, r := range recs {
			val.log(l.logStart[i]+j, r)
			if r.TS < last {
				return nil, bad("logs out of time order at %d", l.logStart[i]+j)
			}
			last = r.TS
			der.log(r)
		}
		if err := val.err(); err != nil {
			return nil, bad("%v", err)
		}
	}

	// trace order: traces ascending, one trace at a time to the deriver
	var traceSum, timeSum multisetDigest
	var group []Span
	prevTrace := ""
	for i, c := range h.TraceChunks {
		spans, err := s.readSpanChunk(dir, PlaneTraces, i)
		if err != nil {
			return nil, failed(ChunkName(PlaneTraces, i), err)
		}
		if len(spans) != c.Records || c.Records == 0 || c.Records > MaxChunkRecords || spans[0].TraceID != c.FirstTraceID ||
			spans[len(spans)-1].TraceID != c.LastTraceID {
			return nil, bad("traces chunk %d disagrees with its index", i)
		}
		for j, sp := range spans {
			val.span(l.traceStart[i]+j, sp)
			if sp.TraceID < prevTrace {
				return nil, bad("traces out of trace order at %d", l.traceStart[i]+j)
			}
			if sp.TraceID != prevTrace && len(group) > 0 {
				der.trace(group)
				group = group[:0]
			}
			if len(group) >= MaxTraceSpans {
				return nil, fmt.Errorf("%w: max_trace_spans (%d)", ErrResourceLimit, MaxTraceSpans)
			}
			prevTrace = sp.TraceID
			group = append(group, sp)
			traceSum.add(sp)
		}
		if err := val.err(); err != nil {
			return nil, bad("%v", err)
		}
	}
	if len(group) > 0 {
		der.trace(group)
	}
	group = nil

	// time order: the same spans, ordered by (start, trace, span)
	var prev *Span
	for i, c := range h.SpanChunks {
		spans, err := s.readSpanChunk(dir, PlaneSpans, i)
		if err != nil {
			return nil, failed(ChunkName(PlaneSpans, i), err)
		}
		if len(spans) != c.Records || c.Records == 0 || c.Records > MaxChunkRecords || spans[0].StartS != c.FromS || spans[len(spans)-1].StartS != c.ToS {
			return nil, bad("spans chunk %d disagrees with its index", i)
		}
		for j := range spans {
			val.span(l.spanStart[i]+j, spans[j])
			if prev != nil && spanTimeLess(&spans[j], prev) {
				return nil, bad("spans out of time order at %d", l.spanStart[i]+j)
			}
			sp := spans[j]
			prev = &sp
			timeSum.add(sp)
		}
		if err := val.err(); err != nil {
			return nil, bad("%v", err)
		}
	}
	if traceSum != timeSum {
		return nil, bad("time-ordered and trace-ordered span chunks hold different spans")
	}
	l.topology = der.topology()
	l.health = healthOf(h.Window, l.metrics)
	l.quality = der.quality(h.Completeness)

	return l, nil
}

// multisetDigest is an order-independent digest of a set of spans.
type multisetDigest [4]uint64

func (d *multisetDigest) add(s Span) {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	for i := range d {
		d[i] += binary.BigEndian.Uint64(h[8*i:])
	}
}

func (s *Store) reserveDecode(what string) func(int64) error {
	return func(size int64) error { return s.acct.Reserve(what, size) }
}

// readChunk decodes one chunk file into v, charging the decode peak to the
// store's account only while decoding. It returns the encoded size. A read
// that fails after its reservation gives the reservation back (ReadBounded
// calls the release), so nothing stays charged. Every failure of a sealed
// file but a refused reservation is an integrity failure (bundle.ErrInvalid:
// missing, replaced, resized, unreadable or changed), reported to the
// integrity hook; a refused reservation is the store's own memory limit
// and is not.
func (s *Store) readChunk(rel string, v any) (int64, error) {
	raw, err := s.part.ReadBounded(rel, MaxChunkBytes, s.reserveDecode(rel),
		func(size int64) { s.acct.Release(size * resource.Amplification) })
	if err != nil {
		if s.integrity != nil && errors.Is(err, bundle.ErrInvalid) {
			s.integrity(err)
		}
		return 0, err
	}
	defer s.acct.Release(int64(len(raw)) * resource.Amplification)

	return int64(len(raw)), decodeStrict(raw, v)
}

func (s *Store) readLogChunk(dir string, i int) ([]LogRecord, error) {
	var c LogChunk
	_, err := s.readChunk(dir+ChunkName(PlaneLogs, i), &c)

	return c.Records, err
}

func (s *Store) readSpanChunk(dir, plane string, i int) ([]Span, error) {
	var c SpanChunk
	_, err := s.readChunk(dir+ChunkName(plane, i), &c)

	return c.Spans, err
}

// chunkCache is an LRU of decoded chunks, bounded by estimated bytes and
// charged to the store's account. Chunks are immutable and sealed, so a
// cached chunk is always current.
type chunkCache struct {
	mu   sync.Mutex
	max  int64
	used int64
	ll   *list.List
	m    map[string]*list.Element
	acct *resource.Account
	sem  chan struct{}
	// counters for tests and measurements
	hits, misses, evictions int
}

type cacheEntry struct {
	key   string
	cost  int64
	logs  []LogRecord
	spans []Span
}

func newChunkCache(max int64, acct *resource.Account) *chunkCache {
	return &chunkCache{max: max, ll: list.New(), m: map[string]*list.Element{}, acct: acct, sem: make(chan struct{}, chunkDecodes)}
}

func (c *chunkCache) get(key string) (*cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[key]; ok {
		c.ll.MoveToFront(el)
		c.hits++

		return el.Value.(*cacheEntry), true
	}
	c.misses++

	return nil, false
}

// put keeps e when it fits, evicting least recently used chunks first. A
// chunk larger than the whole cache is served once and not kept.
func (c *chunkCache) put(e *cacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[e.key]; ok || e.cost > c.max {
		return
	}
	for c.used+e.cost > c.max && c.ll.Len() > 0 {
		c.evictLocked()
	}
	for c.acct.ReserveBytes("chunk cache", e.cost) != nil {
		if c.ll.Len() == 0 {
			return
		}
		c.evictLocked()
	}
	c.m[e.key] = c.ll.PushFront(e)
	c.used += e.cost
}

func (c *chunkCache) evictLocked() {
	el := c.ll.Back()
	e := el.Value.(*cacheEntry)
	c.ll.Remove(el)
	delete(c.m, e.key)
	c.used -= e.cost
	c.acct.Release(e.cost)
	c.evictions++
}

// CacheStats reports the cache's state (tests and measurements).
func (s *Store) CacheStats() (used, max int64, entries, hits, misses, evictions int) {
	c := s.cache
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.used, c.max, c.ll.Len(), c.hits, c.misses, c.evictions
}

// chunk returns chunk i of plane of episode l through the cache.
func (s *Store) chunk(l *loaded, plane string, i int) (*cacheEntry, error) {
	key := l.h.EpisodeID + "/" + ChunkName(plane, i)
	if e, ok := s.cache.get(key); ok {
		return e, nil
	}
	s.cache.sem <- struct{}{}
	defer func() { <-s.cache.sem }()
	if e, ok := s.cache.get(key); ok {
		return e, nil
	}
	rel := "episodes/" + key
	e := &cacheEntry{key: key}
	var err error
	if plane == PlaneLogs {
		var c LogChunk
		_, err = s.readChunk(rel, &c)
		e.logs = c.Records
		e.cost = retained(c.Records)
	} else {
		var c SpanChunk
		_, err = s.readChunk(rel, &c)
		e.spans = c.Spans
		e.cost = retained(c.Spans)
	}
	if err != nil {
		return nil, err
	}
	s.cache.put(e)

	return e, nil
}

// retained is the heap a decoded chunk keeps: the record array plus every
// string's bytes and every pointed-to scalar (one 16-byte allocation each,
// the smallest size class that holds it). The cache is charged this, so
// its bound is the memory it actually holds.
func retained[T any](recs []T) int64 {
	var zero T
	n := int64(cap(recs)) * int64(reflect.TypeOf(zero).Size())
	for i := range recs {
		v := reflect.ValueOf(&recs[i]).Elem()
		for f := 0; f < v.NumField(); f++ {
			switch fv := v.Field(f); fv.Kind() {
			case reflect.String:
				n += int64(fv.Len())
			case reflect.Pointer:
				if !fv.IsNil() {
					n += 16
				}
			}
		}
	}

	return n
}
