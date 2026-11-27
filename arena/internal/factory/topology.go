package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ErrInvalidTopologyCorpus reports a corpus that cannot be compared against.
var ErrInvalidTopologyCorpus = errors.New("factory: invalid topology corpus")

// NearDuplicateThreshold is the near-duplicate score at or above which an
// episode's world is a near duplicate of an existing one (DQ REVIEW).
const NearDuplicateThreshold = 0.98

// wlIterations is the number of Weisfeiler-Lehman refinement rounds of the
// normalized fingerprint.
const wlIterations = 3

// The fingerprints are computed from the world's structure only. They take
// a worldgen.WorldSpec, which carries no fault truth, and read none of its
// identity, version, traffic, load-profile or fault-schema fields: the same
// structure always has the same fingerprints, whatever seed, generator,
// traffic or fault produced or later acted on it. They are evaluator/DQ
// metadata, never scientific truth and never Brain-visible.

// exactTopology is the named structure the exact fingerprint hashes.
type exactTopology struct {
	TrafficEntry  []string               `json:"traffic_entry_services"`
	EntryServices []string               `json:"entry_services"`
	Services      []exactService         `json:"services"`
	Edges         []exactEdge            `json:"edges"`
	Queues        []worldgen.QueueSpec   `json:"queues"`
	Datastores    []exactDatastore       `json:"datastores"`
	AsyncProvider string                 `json:"async_provider"`
	Components    [][]worldgen.TargetRef `json:"components"`
	Motifs        []exactMotif           `json:"motifs"`
	Bindings      []worldgen.BindingSpec `json:"bindings"`
}

type exactService struct {
	Name       string   `json:"name"`
	Role       string   `json:"role"`
	Component  string   `json:"component"`
	Datastores []string `json:"datastores"`
}

type exactEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"`
	Queue    string `json:"queue"`
	Required bool   `json:"required"`
	Parallel bool   `json:"parallel"`
}

type exactDatastore struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Services []string `json:"services"`
}

type exactMotif struct {
	Kind      string   `json:"kind"`
	Actors    []string `json:"actors"`
	Resources []string `json:"resources"`
}

// TopologyFeatures is the name-free structural summary the normalized
// fingerprint hashes and novelty compares. Multisets are count maps, which
// encode with sorted keys.
type TopologyFeatures struct {
	ServiceCount        int            `json:"service_count"`
	EntrypointCount     int            `json:"entrypoint_count"`
	ComponentCount      int            `json:"component_count"`
	EdgeCount           int            `json:"edge_count"`
	SyncEdgeCount       int            `json:"sync_edge_count"`
	AsyncEdgeCount      int            `json:"async_edge_count"`
	GraphDepth          int            `json:"graph_depth"`
	MaxFanIn            int            `json:"max_fan_in"`
	MaxFanOut           int            `json:"max_fan_out"`
	FanInHistogram      map[string]int `json:"fan_in_histogram"`
	FanOutHistogram     map[string]int `json:"fan_out_histogram"`
	QueueCount          int            `json:"queue_count"`
	QueueBackingKinds   map[string]int `json:"queue_backing_kinds"`
	QueueFanHistogram   map[string]int `json:"queue_fan_histogram"`
	AsyncProvider       string         `json:"async_provider"`
	DatastoreKinds      map[string]int `json:"datastore_kinds"`
	DatastoreSharing    map[string]int `json:"datastore_sharing"`
	RoleCounts          map[string]int `json:"role_counts"`
	MotifKinds          map[string]int `json:"motif_kinds"`
	WeisfeilerLehmanSHA string         `json:"weisfeiler_lehman_sha256"`
}

// TopologyFingerprint is one world's fingerprints and features.
type TopologyFingerprint struct {
	Version                       string           `json:"topology_fingerprint_version"`
	ExactTopologyFingerprint      string           `json:"exact_topology_fingerprint"`
	NormalizedTopologyFingerprint string           `json:"normalized_topology_fingerprint"`
	Features                      TopologyFeatures `json:"features"`
}

// CorpusWorld is one already-accepted world of the corpus.
type CorpusWorld struct {
	WorldID     string              `json:"world_id"`
	Fingerprint TopologyFingerprint `json:"fingerprint"`
}

// TopologyDiversity is the evaluator-side diversity sidecar of one world
// against an existing corpus. With an empty corpus there is no nearest
// world (null), the near-duplicate score is 0 and novelty is 1.
type TopologyDiversity struct {
	TopologyFingerprint
	CorpusSize           int     `json:"corpus_size"`
	NearestExistingWorld *string `json:"nearest_existing_world"`
	NearDuplicateScore   float64 `json:"near_duplicate_score"`
	NoveltyScore         float64 `json:"novelty_score"`
}

// FingerprintTopology computes a world's exact and normalized fingerprints.
func FingerprintTopology(w worldgen.WorldSpec) (TopologyFingerprint, error) {
	exact := exactTopologyOf(w)
	exactRaw, err := json.Marshal(exact)
	if err != nil {
		return TopologyFingerprint{}, err
	}
	features := topologyFeaturesOf(w)
	featureRaw, err := json.Marshal(features)
	if err != nil {
		return TopologyFingerprint{}, err
	}

	return TopologyFingerprint{
		Version:                       TopologyFingerprintVersion,
		ExactTopologyFingerprint:      domainSHA256("arena.factory.topology.exact."+TopologyFingerprintVersion, exactRaw),
		NormalizedTopologyFingerprint: domainSHA256("arena.factory.topology.normalized."+TopologyFingerprintVersion, featureRaw),
		Features:                      features,
	}, nil
}

// AssessTopologyDiversity fingerprints a world and compares it with the
// existing corpus. The nearest world is the most similar one, ties broken
// by the smaller world ID, so the result is independent of corpus order.
func AssessTopologyDiversity(w worldgen.WorldSpec, worldID string, corpus []CorpusWorld) (TopologyDiversity, error) {
	fp, err := FingerprintTopology(w)
	if err != nil {
		return TopologyDiversity{}, err
	}
	out := TopologyDiversity{TopologyFingerprint: fp, CorpusSize: len(corpus), NoveltyScore: 1}

	sorted := append([]CorpusWorld(nil), corpus...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].WorldID < sorted[j].WorldID })
	for i, c := range sorted {
		if c.WorldID == "" || (i > 0 && c.WorldID == sorted[i-1].WorldID) {
			return TopologyDiversity{}, fmt.Errorf("%w: empty or duplicate world id %q", ErrInvalidTopologyCorpus, c.WorldID)
		}
		if c.WorldID == worldID {
			return TopologyDiversity{}, fmt.Errorf("%w: world %q compared with itself", ErrInvalidTopologyCorpus, worldID)
		}
		if c.Fingerprint.Version != TopologyFingerprintVersion {
			return TopologyDiversity{}, fmt.Errorf("%w: world %q fingerprint version %q", ErrInvalidTopologyCorpus, c.WorldID, c.Fingerprint.Version)
		}
		score := TopologySimilarity(fp, c.Fingerprint)
		if out.NearestExistingWorld == nil || score > out.NearDuplicateScore {
			id := c.WorldID
			out.NearestExistingWorld = &id
			out.NearDuplicateScore = score
		}
	}
	out.NoveltyScore = round6(1 - out.NearDuplicateScore)

	return out, nil
}

// TopologySimilarity is a deterministic structural similarity in [0,1]:
// 1 exactly when the normalized fingerprints are equal; otherwise 0.95 of
// the mean feature similarity plus 0.05 when the Weisfeiler-Lehman graph
// hashes agree.
func TopologySimilarity(a, b TopologyFingerprint) float64 {
	if a.NormalizedTopologyFingerprint == b.NormalizedTopologyFingerprint {
		return 1
	}
	fa, fb := a.Features, b.Features
	scalar := func(x, y int) float64 {
		return 1 - math.Abs(float64(x-y))/math.Max(1, math.Max(float64(x), float64(y)))
	}
	scores := []float64{
		scalar(fa.ServiceCount, fb.ServiceCount),
		scalar(fa.EntrypointCount, fb.EntrypointCount),
		scalar(fa.ComponentCount, fb.ComponentCount),
		scalar(fa.EdgeCount, fb.EdgeCount),
		scalar(fa.SyncEdgeCount, fb.SyncEdgeCount),
		scalar(fa.AsyncEdgeCount, fb.AsyncEdgeCount),
		scalar(fa.GraphDepth, fb.GraphDepth),
		scalar(fa.MaxFanIn, fb.MaxFanIn),
		scalar(fa.MaxFanOut, fb.MaxFanOut),
		scalar(fa.QueueCount, fb.QueueCount),
		weightedJaccard(fa.FanInHistogram, fb.FanInHistogram),
		weightedJaccard(fa.FanOutHistogram, fb.FanOutHistogram),
		weightedJaccard(fa.QueueBackingKinds, fb.QueueBackingKinds),
		weightedJaccard(fa.QueueFanHistogram, fb.QueueFanHistogram),
		weightedJaccard(fa.DatastoreKinds, fb.DatastoreKinds),
		weightedJaccard(fa.DatastoreSharing, fb.DatastoreSharing),
		weightedJaccard(fa.RoleCounts, fb.RoleCounts),
		weightedJaccard(fa.MotifKinds, fb.MotifKinds),
	}
	if fa.AsyncProvider == fb.AsyncProvider {
		scores = append(scores, 1)
	} else {
		scores = append(scores, 0)
	}
	sum := 0.0
	for _, s := range scores {
		sum += s
	}
	wl := 0.0
	if fa.WeisfeilerLehmanSHA == fb.WeisfeilerLehmanSHA {
		wl = 1
	}

	return round6(math.Min(0.999999, 0.95*sum/float64(len(scores))+0.05*wl))
}

func exactTopologyOf(w worldgen.WorldSpec) exactTopology {
	out := exactTopology{
		TrafficEntry:  sortedCopy(w.Traffic.EntryServices),
		EntryServices: sortedCopy(w.EntryServices),
		Queues:        append([]worldgen.QueueSpec{}, w.Queues...),
		Bindings:      append([]worldgen.BindingSpec{}, w.Bindings...),
		Services:      []exactService{},
		Edges:         []exactEdge{},
		Datastores:    []exactDatastore{},
		Components:    [][]worldgen.TargetRef{},
		Motifs:        []exactMotif{},
	}
	if w.AsyncTransport != nil {
		out.AsyncProvider = w.AsyncTransport.Provider
	}
	for _, s := range w.Services {
		out.Services = append(out.Services, exactService{Name: s.Name, Role: s.Role, Component: s.Component, Datastores: append([]string{}, s.Datastores...)})
	}
	for _, e := range w.Edges {
		out.Edges = append(out.Edges, exactEdge{From: e.From, To: e.To, Kind: e.Kind, Queue: e.Queue, Required: e.Required, Parallel: e.Parallel})
	}
	for _, d := range w.Datastores {
		out.Datastores = append(out.Datastores, exactDatastore{Name: d.Name, Kind: d.Kind, Services: sortedCopy(d.Services)})
	}
	for _, c := range w.Components {
		out.Components = append(out.Components, append([]worldgen.TargetRef{}, c.Members...))
	}
	for _, m := range w.MotifInstances {
		out.Motifs = append(out.Motifs, exactMotif{Kind: m.Kind, Actors: append([]string{}, m.Actors...), Resources: append([]string{}, m.Resources...)})
	}
	sort.Slice(out.Services, func(i, j int) bool { return out.Services[i].Name < out.Services[j].Name })
	sort.Slice(out.Edges, func(i, j int) bool { return edgeKey(out.Edges[i]) < edgeKey(out.Edges[j]) })
	sort.Slice(out.Queues, func(i, j int) bool { return out.Queues[i].Name < out.Queues[j].Name })
	sort.Slice(out.Datastores, func(i, j int) bool { return out.Datastores[i].Name < out.Datastores[j].Name })

	return out
}

func edgeKey(e exactEdge) string {
	return strings.Join([]string{e.From, e.To, e.Kind, e.Queue}, "\x00")
}

func topologyFeaturesOf(w worldgen.WorldSpec) TopologyFeatures {
	f := TopologyFeatures{
		ServiceCount:      len(w.Services),
		EntrypointCount:   len(w.EntryServices),
		ComponentCount:    len(w.Components),
		EdgeCount:         len(w.Edges),
		QueueCount:        len(w.Queues),
		FanInHistogram:    map[string]int{},
		FanOutHistogram:   map[string]int{},
		QueueBackingKinds: map[string]int{},
		QueueFanHistogram: map[string]int{},
		DatastoreKinds:    map[string]int{},
		DatastoreSharing:  map[string]int{},
		RoleCounts:        map[string]int{},
		MotifKinds:        map[string]int{},
	}
	if w.AsyncTransport != nil {
		f.AsyncProvider = w.AsyncTransport.Provider
	}

	for _, e := range w.Edges {
		switch e.Kind {
		case "sync":
			f.SyncEdgeCount++
		case "async":
			f.AsyncEdgeCount++
		}
	}
	in := map[string]int{}
	out := map[string]int{}
	adj := map[string][]string{}
	arcs := structuralArcs(w)
	for _, a := range arcs {
		in[a.to]++
		out[a.from]++
		adj[a.from] = append(adj[a.from], a.to)
	}
	for _, s := range w.Services {
		f.RoleCounts[s.Role]++
		f.FanInHistogram[fmt.Sprint(in[s.Name])]++
		f.FanOutHistogram[fmt.Sprint(out[s.Name])]++
		if in[s.Name] > f.MaxFanIn {
			f.MaxFanIn = in[s.Name]
		}
		if out[s.Name] > f.MaxFanOut {
			f.MaxFanOut = out[s.Name]
		}
	}

	kind := map[string]string{}
	for _, d := range w.Datastores {
		kind[d.Name] = d.Kind
		f.DatastoreKinds[d.Kind]++
		f.DatastoreSharing[fmt.Sprint(len(d.Services))]++
	}
	producers := map[string]int{}
	for _, q := range w.Queues {
		backing := kind[q.BackingResource]
		if backing == "" {
			backing = f.AsyncProvider
		}
		f.QueueBackingKinds[backing]++
		producers[q.Producer]++
	}
	for _, n := range producers {
		f.QueueFanHistogram[fmt.Sprint(n)]++
	}
	for _, m := range w.MotifInstances {
		f.MotifKinds[m.Kind]++
	}

	f.GraphDepth = graphDepth(w.Traffic.EntryServices, adj)
	f.WeisfeilerLehmanSHA = weisfeilerLehman(w, arcs, kind)

	return f
}

type arc struct{ from, to, kind string }

// structuralArcs are the world's edges plus its front-door round-robin
// routes, which are motifs rather than edges (the front door's first
// FrontDoor motif, as worldgen's workload arcs read it). Fan-in, fan-out,
// depth and the graph hash are over these arcs.
func structuralArcs(w worldgen.WorldSpec) []arc {
	out := make([]arc, 0, len(w.Edges))
	for _, e := range w.Edges {
		out = append(out, arc{e.From, e.To, e.Kind})
	}
	routed := map[string]bool{}
	for _, m := range w.MotifInstances {
		if m.Kind != "FrontDoor" || len(m.Actors) < 2 || routed[m.Actors[0]] {
			continue
		}
		routed[m.Actors[0]] = true
		for _, to := range m.Actors[1:] {
			out = append(out, arc{m.Actors[0], to, "route"})
		}
	}

	return out
}

// graphDepth is the longest path, in arcs, from a traffic entry service,
// by a memoized depth-first walk over sorted arcs that never follows an arc
// closing a cycle. On an acyclic graph it is the exact longest path; with
// cycles it is a deterministic structural depth, not a proven maximum.
func graphDepth(entries []string, adj map[string][]string) int {
	for k := range adj {
		sort.Strings(adj[k])
	}
	memo := map[string]int{}
	onPath := map[string]bool{}
	var depth func(string) int
	depth = func(n string) int {
		if d, ok := memo[n]; ok {
			return d
		}
		onPath[n] = true
		best := 0
		for _, m := range adj[n] {
			if onPath[m] {
				continue
			}
			if d := 1 + depth(m); d > best {
				best = d
			}
		}
		onPath[n] = false
		memo[n] = best

		return best
	}
	max := 0
	for _, e := range sortedCopy(entries) {
		if d := depth(e); d > max {
			max = d
		}
	}

	return max
}

// weisfeilerLehman is a name-free graph hash: each service starts labelled
// by its role, entry flag and datastore kinds, and is refined by the sorted
// labels of its in- and out-neighbours with the arc kind.
func weisfeilerLehman(w worldgen.WorldSpec, arcs []arc, datastoreKind map[string]string) string {
	entry := map[string]bool{}
	for _, e := range w.Traffic.EntryServices {
		entry[e] = true
	}
	label := map[string]string{}
	for _, s := range w.Services {
		kinds := make([]string, 0, len(s.Datastores))
		for _, d := range s.Datastores {
			kinds = append(kinds, datastoreKind[d])
		}
		sort.Strings(kinds)
		label[s.Name] = fmt.Sprintf("%s|%t|%s", s.Role, entry[s.Name], strings.Join(kinds, ","))
	}
	for i := 0; i < wlIterations; i++ {
		outs := map[string][]string{}
		ins := map[string][]string{}
		for _, a := range arcs {
			outs[a.from] = append(outs[a.from], a.kind+">"+label[a.to])
			ins[a.to] = append(ins[a.to], a.kind+"<"+label[a.from])
		}
		next := make(map[string]string, len(label))
		for name, l := range label {
			sort.Strings(outs[name])
			sort.Strings(ins[name])
			sum := sha256.Sum256([]byte(l + "\x00" + strings.Join(outs[name], "\x01") + "\x00" + strings.Join(ins[name], "\x01")))
			next[name] = hex.EncodeToString(sum[:8])
		}
		label = next
	}
	all := make([]string, 0, len(label))
	for _, l := range label {
		all = append(all, l)
	}
	sort.Strings(all)

	return domainSHA256("arena.factory.topology.wl."+TopologyFingerprintVersion, []byte(strings.Join(all, ",")))
}

func weightedJaccard(a, b map[string]int) float64 {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	if len(keys) == 0 {
		return 1
	}
	num, den := 0, 0
	for k := range keys {
		x, y := a[k], b[k]
		if x < y {
			num += x
			den += y
		} else {
			num += y
			den += x
		}
	}
	if den == 0 {
		return 1
	}

	return float64(num) / float64(den)
}

func domainSHA256(domain string, raw []byte) string {
	h := sha256.New()
	h.Write([]byte(domain))
	h.Write([]byte{0})
	h.Write(raw)

	return hex.EncodeToString(h.Sum(nil))
}

func sortedCopy(xs []string) []string {
	out := append([]string{}, xs...)
	sort.Strings(out)

	return out
}

func round6(x float64) float64 { return math.Round(x*1e6) / 1e6 }
