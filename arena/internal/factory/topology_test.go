package factory

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func cloneWorld(t *testing.T, w worldgen.WorldSpec) worldgen.WorldSpec {
	t.Helper()
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var out worldgen.WorldSpec
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// renameServices consistently renames every service everywhere the
// structure names it: pure naming noise.
func renameServices(t *testing.T, w worldgen.WorldSpec) worldgen.WorldSpec {
	t.Helper()
	w = cloneWorld(t, w)
	r := func(n string) string { return "renamed-" + strings.TrimPrefix(n, "svc-") }
	rs := func(xs []string) {
		for i := range xs {
			xs[i] = r(xs[i])
		}
	}
	for i := range w.Services {
		w.Services[i].Name = r(w.Services[i].Name)
	}
	for i := range w.Edges {
		w.Edges[i].From, w.Edges[i].To = r(w.Edges[i].From), r(w.Edges[i].To)
	}
	for i := range w.Queues {
		w.Queues[i].Producer, w.Queues[i].Consumer = r(w.Queues[i].Producer), r(w.Queues[i].Consumer)
	}
	for i := range w.Datastores {
		rs(w.Datastores[i].Services)
	}
	rs(w.EntryServices)
	rs(w.Traffic.EntryServices)
	for i := range w.MotifInstances {
		rs(w.MotifInstances[i].Actors)
	}

	return w
}

func TestTopologyFingerprintIsDeterministic(t *testing.T) {
	b := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil)
	a, err := FingerprintTopology(b.World)
	if err != nil {
		t.Fatal(err)
	}
	c, err := FingerprintTopology(cloneWorld(t, b.World))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, c) {
		t.Fatal("same world, different fingerprints")
	}
	again := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil)
	d, _ := FingerprintTopology(again.World)
	if !reflect.DeepEqual(a, d) {
		t.Fatal("regenerated world, different fingerprints")
	}
	if len(a.ExactTopologyFingerprint) != 64 || len(a.NormalizedTopologyFingerprint) != 64 || a.Version != TopologyFingerprintVersion {
		t.Fatalf("fingerprint %+v", a)
	}
	f := a.Features
	if f.ServiceCount != len(b.World.Services) || f.EdgeCount != f.SyncEdgeCount+f.AsyncEdgeCount || f.GraphDepth < 1 ||
		f.QueueCount != len(b.World.Queues) || f.MaxFanOut < 1 || f.EntrypointCount != len(b.World.EntryServices) {
		t.Fatalf("features %+v", f)
	}
}

// Fault truth, identity, version, traffic and load profile never
// participate: only structure does.
func TestTopologyFingerprintIgnoresNonStructure(t *testing.T) {
	b := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil)
	base, _ := FingerprintTopology(b.World)

	w := cloneWorld(t, b.World)
	w.Seed = 999
	w.Regime = "large_dense"
	w.GeneratorSHA = strings.Repeat("e", 40)
	w.GenerationConfigVersion = "v9"
	w.FaultSchemaVersion = "fault-v99"
	w.Traffic.RequestsPerSecond = 77
	w.Traffic.Profile = "bursty"
	w.LoadProfile = nil
	got, _ := FingerprintTopology(w)
	if got.ExactTopologyFingerprint != base.ExactTopologyFingerprint || got.NormalizedTopologyFingerprint != base.NormalizedTopologyFingerprint {
		t.Fatal("non-structural fields changed the fingerprint")
	}

	// The same seed under every load profile -- eligible or not -- is one
	// topology.
	for _, p := range worldgen.HealthyLoadProfiles() {
		in := worldgen.GenerationInput{Seed: b.World.Seed, Regime: b.World.Regime, GeneratorSHA: testGeneratorSHA,
			WorldSchemaVersion: "v1", GenerationConfigVersion: worldgen.GenerationConfigVersion, LoadProfile: p}
		pb, err := worldgen.Generate(in)
		if err != nil {
			t.Fatal(err)
		}
		fp, _ := FingerprintTopology(pb.World)
		if fp.ExactTopologyFingerprint != base.ExactTopologyFingerprint {
			t.Fatalf("%s changed the topology fingerprint", p)
		}
	}

	// No fingerprint input type has a fault, truth or seed field.
	for _, typ := range []reflect.Type{reflect.TypeOf(exactTopology{}), reflect.TypeOf(exactService{}), reflect.TypeOf(exactEdge{}),
		reflect.TypeOf(exactDatastore{}), reflect.TypeOf(exactMotif{}), reflect.TypeOf(TopologyFeatures{})} {
		for i := 0; i < typ.NumField(); i++ {
			name := strings.ToLower(typ.Field(i).Name)
			for _, banned := range []string{"fault", "truth", "seed", "inject", "onset", "label"} {
				if strings.Contains(name, banned) {
					t.Errorf("%s.%s: fingerprint input carries %q", typ.Name(), typ.Field(i).Name, banned)
				}
			}
		}
	}
}

func TestNormalizedFingerprintIgnoresNamingNoise(t *testing.T) {
	b := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil)
	base, _ := FingerprintTopology(b.World)
	renamed, _ := FingerprintTopology(renameServices(t, b.World))
	if renamed.ExactTopologyFingerprint == base.ExactTopologyFingerprint {
		t.Fatal("exact fingerprint ignored service names")
	}
	if renamed.NormalizedTopologyFingerprint != base.NormalizedTopologyFingerprint {
		t.Fatal("normalized fingerprint depends on service names")
	}

	// A structural change changes both.
	cut := cloneWorld(t, b.World)
	cut.Edges = cut.Edges[:len(cut.Edges)-1]
	changed, _ := FingerprintTopology(cut)
	if changed.ExactTopologyFingerprint == base.ExactTopologyFingerprint || changed.NormalizedTopologyFingerprint == base.NormalizedTopologyFingerprint {
		t.Fatal("removing an edge did not change the fingerprints")
	}
}

func TestTopologyNoveltyScores(t *testing.T) {
	a := generateWorld(t, 52001, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil).World
	b := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	c := generateWorld(t, a.Seed+1, "medium_mixed", worldgen.LoadProfileHealthyNormal, nil).World
	fa, _ := FingerprintTopology(a)
	fb, _ := FingerprintTopology(b)
	fc, _ := FingerprintTopology(c)
	fr, _ := FingerprintTopology(renameServices(t, a))

	empty, err := AssessTopologyDiversity(a, "w-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty.NearestExistingWorld != nil || empty.NearDuplicateScore != 0 || empty.NoveltyScore != 1 || empty.CorpusSize != 0 {
		t.Fatalf("empty corpus: %+v", empty)
	}

	corpus := []CorpusWorld{{"w-b", fb}, {"w-c", fc}, {"w-renamed-a", fr}}
	d, err := AssessTopologyDiversity(a, "w-a", corpus)
	if err != nil {
		t.Fatal(err)
	}
	if d.NearestExistingWorld == nil || *d.NearestExistingWorld != "w-renamed-a" || d.NearDuplicateScore != 1 || d.NoveltyScore != 0 {
		t.Fatalf("renamed copy is not the exact normalized duplicate: %+v", d)
	}

	far, err := AssessTopologyDiversity(a, "w-a", []CorpusWorld{{"w-b", fb}, {"w-c", fc}})
	if err != nil {
		t.Fatal(err)
	}
	sb, sc := TopologySimilarity(fa, fb), TopologySimilarity(fa, fc)
	want := "w-b"
	if sc > sb {
		want = "w-c"
	}
	if *far.NearestExistingWorld != want || far.NearDuplicateScore >= 1 || far.NoveltyScore <= 0 ||
		far.NoveltyScore+far.NearDuplicateScore < 0.999999 || far.NoveltyScore+far.NearDuplicateScore > 1.000001 {
		t.Fatalf("diversity %+v (sim b=%v c=%v)", far, sb, sc)
	}
	if TopologySimilarity(fa, fb) != TopologySimilarity(fb, fa) {
		t.Fatal("similarity is not symmetric")
	}

	// Corpus order never changes the answer; ties go to the smaller ID.
	rev, _ := AssessTopologyDiversity(a, "w-a", []CorpusWorld{{"w-c", fc}, {"w-b", fb}})
	if !reflect.DeepEqual(rev, far) {
		t.Fatal("corpus order changed the diversity record")
	}
	tie, _ := AssessTopologyDiversity(a, "w-a", []CorpusWorld{{"w-z", fr}, {"w-y", fr}})
	if *tie.NearestExistingWorld != "w-y" {
		t.Fatalf("tie broken to %s", *tie.NearestExistingWorld)
	}

	for name, bad := range map[string][]CorpusWorld{
		"self":      {{"w-a", fb}},
		"duplicate": {{"w-b", fb}, {"w-b", fc}},
		"empty id":  {{"", fb}},
		"version":   {{"w-b", TopologyFingerprint{Version: "v0"}}},
	} {
		if _, err := AssessTopologyDiversity(a, "w-a", bad); !errors.Is(err, ErrInvalidTopologyCorpus) {
			t.Errorf("%s corpus accepted: %v", name, err)
		}
	}
}
