package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const factoryGeneratorSHA = "0123456789abcdef0123456789abcdef01234567"

// factoryConfig is the day5 Gate-B configuration whose world is the first
// generatable small_sparse world from seed 47001 requesting profile whose
// recorded request accept admits.
func factoryConfig(t *testing.T, profile worldgen.HealthyLoadProfile, accept func(worldgen.LoadProfileRequest) bool) (live.Config, worldgen.Bundle) {
	t.Helper()
	cfg := day5EpisodeConfig()
	cfg.Episode.World.GeneratorSHA = factoryGeneratorSHA
	cfg.Episode.World.LoadProfile = string(profile)
	for seed := int64(47001); seed < 47201; seed++ {
		cfg.Episode.World.Seed = seed
		b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
		if err != nil || !accept(*b.World.LoadProfile) {
			continue
		}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}

		return cfg, b
	}
	t.Fatalf("no world for %s", profile)

	return live.Config{}, worldgen.Bundle{}
}

func eligibleAt(minPeak int) func(worldgen.LoadProfileRequest) bool {
	return func(r worldgen.LoadProfileRequest) bool {
		return r.Eligible() && r.SafePeakMilliRPS >= int64(minPeak)*1000
	}
}

func ineligible(r worldgen.LoadProfileRequest) bool { return !r.Eligible() }

// factoryDeps is gateBDeps with a Factory-v4 campaign context.
func factoryDeps(t *testing.T, mutate func(map[string]any)) (deps, factory.CampaignContext) {
	t.Helper()
	var called bool
	d := gateBDeps(t, &called)
	base := d.getenv
	gen := int64(0)
	sum := sha256.Sum256([]byte("authority"))
	c := map[string]any{
		"schema": factory.CampaignContextSchema, "program": "autonomous-aiops", "campaign_origin": "D7F4-canary-v1",
		"campaign_generation": gen, "selection_mode": "QUALIFICATION_TARGET", "qualification_mode": "CANARY",
		"campaign_authority_sha256": hex.EncodeToString(sum[:]), "runtime_cohort_id": "cohort-16vcpu-01",
		"dq_sidecar_root": t.TempDir(), "topology_reference_set": map[string]any{"mode": "EMPTY"},
	}
	if mutate != nil {
		mutate(c)
	}
	raw, _ := json.Marshal(c)
	path := filepath.Join(t.TempDir(), "factory-context.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	d.getenv = func(key string) string {
		if key == EnvFactoryV4Context {
			return path
		}

		return base(key)
	}
	ctx, err := factory.LoadCampaignContext(path)
	if err != nil && mutate == nil {
		t.Fatal(err)
	}

	return d, ctx
}

func e1(t *testing.T, cfg live.Config) (episodeharness.Scenario, label) {
	t.Helper()
	s, err := buildScenario(episodeharness.E1, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}

	return s, label{catalogueID: "E1", healthy: true}
}

// F (gate part), E: the preflight admits a safe profile and plans it --
// the burst profile as a genuine burst plan -- and refuses an unsafe one
// with its machine-readable reason, with no cluster access at all.
func TestFactoryV4PreflightPlansSafeAndRefusesUnsafeProfiles(t *testing.T) {
	d, _ := factoryDeps(t, nil)

	for _, profile := range []worldgen.HealthyLoadProfile{worldgen.LoadProfileHealthyLow, worldgen.LoadProfileHealthyBurst} {
		cfg, bundle := factoryConfig(t, profile, eligibleAt(4))
		sc, lbl := e1(t, cfg)
		var out, errOut bytes.Buffer
		run, planned, _, code := prepareFactoryV4(sc, lbl, cfg, d, testGateRun, &out, &errOut)
		if code != exitOK || run == nil {
			t.Fatalf("%s: code %d: %s", profile, code, errOut.String())
		}
		want, _ := bundle.World.LoadProfile.TrafficProfile()
		if planned.Plan.Traffic != want || planned.Validate() != nil {
			t.Fatalf("%s: planned traffic %+v want %+v", profile, planned.Plan.Traffic, want)
		}
		if profile == worldgen.LoadProfileHealthyBurst && (want.PeakRPS <= want.BaseRPS || planned.Plan.Variant != "BURSTY") {
			t.Fatalf("burst plan %+v variant %s", want, planned.Plan.Variant)
		}
		if !strings.Contains(out.String(), fmt.Sprintf("factory_v4\tPREFLIGHT_ADMITTED\tload_profile=%s\tderivation=%s\ttarget_milli_rps=%d",
			profile, worldgen.LoadTargetDerivation, bundle.World.LoadProfile.TargetMilliRPS)) {
			t.Fatalf("%s: %q", profile, out.String())
		}
		spec := cfg.Episode.World.LoadProfileSpec("ep-f4")
		if !spec.LoadProfileTraffic || spec.SteadyRPS != 0 || spec.Validate() != nil {
			t.Fatalf("%s: load-profile deploy spec %+v", profile, spec)
		}
	}

	// An ineligible profile/world pair is refused, explicitly, with no
	// cluster access.
	// (From the executable minimum up, HIGH is always eligible; LOW on a
	// world just above it is INSUFFICIENT_EVIDENCE.)
	cfg, bundle := factoryConfig(t, worldgen.LoadProfileHealthyLow, ineligible)
	sc, lbl := e1(t, cfg)
	var out, errOut bytes.Buffer
	run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, testGateRun, &out, &errOut)
	want := fmt.Sprintf("factory_v4\tREFUSED\tLOAD_PROFILE_INELIGIBLE\tload_profile=HEALTHY_LOW\treason=%s\tsafe_peak_milli_rps=%d",
		bundle.World.LoadProfile.IneligibleReason, bundle.World.LoadProfile.SafePeakMilliRPS)
	if code == exitOK || run != nil || !strings.Contains(out.String(), want) {
		t.Fatalf("ineligible HEALTHY_LOW: code %d out %q want %q", code, out.String(), want)
	}

	// A faulted scenario is never a Factory-v4 episode.
	cfg, _ = factoryConfig(t, worldgen.LoadProfileHealthyLow, eligibleAt(4))
	e2, err := buildScenario(episodeharness.E2, []string{actuator.ActuatorPodCrash}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, _, _, code := prepareFactoryV4(e2, label{catalogueID: "E2"}, cfg, d, testGateRun, &out, &errOut); code == exitOK || !strings.Contains(out.String(), "NOT_A_HEALTHY_SCENARIO") {
		t.Fatalf("faulted scenario: code %d %q", code, out.String())
	}

	// C: a context claiming a canary is campaign sampling never starts.
	bad, _ := factoryDeps(t, func(c map[string]any) { c["selection_mode"] = "CAMPAIGN_SAMPLING" })
	out.Reset()
	sc, lbl = e1(t, cfg)
	if _, _, _, code := prepareFactoryV4(sc, lbl, cfg, bad, testGateRun, &out, &errOut); code == exitOK || !strings.Contains(out.String(), "INVALID_CAMPAIGN_CONTEXT") {
		t.Fatalf("masquerading context: code %d %q", code, out.String())
	}

	// Without a context the run is exactly the pre-Factory-v4 run.
	var plain bool
	none := gateBDeps(t, &plain)
	if r, s, _, code := prepareFactoryV4(sc, lbl, cfg, none, testGateRun, &out, &errOut); r != nil || code != exitOK || s.Plan.ID != sc.Plan.ID {
		t.Fatal("a run without a Factory-v4 context changed")
	}
}

// fakeEvidence is the live environment's evaluator evidence.
type fakeEvidence struct {
	world    worldgen.WorldSpec
	identity liveworld.EpisodeWorldIdentity
	traffic  liveworld.EpisodeTraffic
	err      error
	// resources is the sampler evidence, nil when none ran.
	resources *resourceusage.Evidence
}

func (f fakeEvidence) EvaluatorWorld() (liveworld.EvaluatorWorld, error) {
	return liveworld.EvaluatorWorld{Spec: f.world, Identity: f.identity}, f.err
}
func (f fakeEvidence) EpisodeTraffic() liveworld.EpisodeTraffic  { return f.traffic }
func (f fakeEvidence) MetricStep() time.Duration                 { return 15 * time.Second }
func (f fakeEvidence) ResourceEvidence() *resourceusage.Evidence { return f.resources }

func evidenceFor(t *testing.T, b worldgen.Bundle) fakeEvidence {
	t.Helper()
	slots := map[string]config.SlotGroundTruth{}
	for path, raw := range b.Files {
		if strings.HasPrefix(path, "configs/") {
			cfg, err := config.Load(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			slots[cfg.Service.Name] = config.AssignSlots(cfg).GroundTruth()
		}
	}
	req := b.World.LoadProfile

	return fakeEvidence{
		world:    b.World,
		identity: liveworld.EpisodeWorldIdentity{Slots: slots},
		traffic: liveworld.EpisodeTraffic{PlannedMilliRPS: req.TargetMilliRPS, EffectiveMilliRPS: req.TargetMilliRPS,
			EffectivePeakMilliRPS: req.TargetPeakMilliRPS, Profile: req.Shape,
			EffectiveBurstMultiplier: req.BurstMultiplier, LoadProfile: string(req.Profile), IngressServices: []string{"svc-000"}},
	}
}

// writtenManifest records a NOT_TRAINABLE admission exactly as admission
// does, and returns its path and bytes.
func writtenManifest(t *testing.T, dir, episodeID string) (string, []byte) {
	t.Helper()
	m := dataset.Manifest{
		Schema: dataset.ManifestSchema, EpisodeID: episodeID, CatalogueID: "E1", ScenarioShape: "E1",
		EpisodeState: "INVALID", CleanupState: "COMPLETE", Diagnostics: []string{},
		Decision: dataset.Decision{Disposition: dataset.NotTrainable, Reasons: []dataset.Reason{dataset.ReasonEpisodeInvalid}},
	}
	path, err := dataset.Write(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)

	return path, raw
}

// A, B, K, L: after admission wrote its manifest, the live finalization
// produces the private DQ sidecar from the run's evidence and the real
// campaign context, copies the verdict without touching the manifest, and
// writes nowhere but the private sidecar root.
func TestFactoryV4FinalizationProducesThePrivateSidecarAfterAdmission(t *testing.T) {
	d, ctx := factoryDeps(t, nil)
	cfg, bundle := factoryConfig(t, worldgen.LoadProfileHealthyLow, eligibleAt(4))
	sc, lbl := e1(t, cfg)
	var out, errOut bytes.Buffer
	run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, testGateRun, &out, &errOut)
	if code != exitOK {
		t.Fatal(errOut.String())
	}

	datasetDir, archiveDir := d.getenv(EnvDatasetDir), d.getenv(live.EnvEpisodeArchive)
	path, before := writtenManifest(t, datasetDir, "ep-f4-1")
	out.Reset()
	if code := finalizeFactoryV4(run, factoryEpisode{episodeID: "ep-f4-1", manifestPath: path, env: evidenceFor(t, bundle)}, &out, &errOut); code != exitOK {
		t.Fatalf("finalize: %s", errOut.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("DQ finalization rewrote the scientific manifest")
	}

	sidecarPath := filepath.Join(ctx.DQSidecarRoot, "factory-v4-dq", "ep-f4-1.json")
	raw, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatalf("no sidecar: %v", err)
	}
	s, err := factory.DecodeDQSidecar(raw)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(before)
	if s.ScientificVerdict != dataset.NotTrainable || s.ScientificManifestSHA256 != hex.EncodeToString(sum[:]) || s.DatasetFitness != factory.FitnessExclude {
		t.Fatalf("sidecar verdict/binding: %+v", s)
	}
	p := s.Provenance
	if p == nil || p.CampaignOrigin != "D7F4-canary-v1" || p.RuntimeCohortID != "cohort-16vcpu-01" ||
		p.QualificationMode != factory.QualificationCanary || p.GeneratorSHA != factoryGeneratorSHA || p.IsCampaignSample() {
		t.Fatalf("provenance is not the run's context: %+v", p)
	}
	if s.LoadProfile == nil || s.LoadProfile.Requested != *bundle.World.LoadProfile || s.LoadProfile.Effective.EffectiveMilliRPS != bundle.World.LoadProfile.TargetMilliRPS {
		t.Fatalf("load record %+v", s.LoadProfile)
	}
	if !strings.Contains(out.String(), "factory_v4\tSIDECAR\tscientific_verdict=NOT_TRAINABLE\tdataset_fitness=EXCLUDE") {
		t.Fatalf("report %q", out.String())
	}

	// L: nothing reached the label-side dataset directory or the archive
	// except the manifest admission wrote.
	for dir, want := range map[string]int{datasetDir: 1, archiveDir: 0} {
		entries, _ := os.ReadDir(dir)
		if len(entries) != want {
			t.Fatalf("%s holds %d entries, want %d", dir, len(entries), want)
		}
	}

	// No generated world, no sidecar: the run fails closed.
	path2, _ := writtenManifest(t, datasetDir, "ep-f4-2")
	out.Reset()
	gone := evidenceFor(t, bundle)
	gone.err = errors.New("world was never materialized")
	if code := finalizeFactoryV4(run, factoryEpisode{episodeID: "ep-f4-2", manifestPath: path2, env: gone}, &out, &errOut); code == exitOK ||
		!strings.Contains(out.String(), "NO_SIDECAR\tWORLD_NOT_GENERATED") {
		t.Fatalf("missing world: code %d %q", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(ctx.DQSidecarRoot, "factory-v4-dq", "ep-f4-2.json")); err == nil {
		t.Fatal("a sidecar was written without a generated world")
	}
}

// A, F, K: execute orders the stages: the Factory-v4 preflight before any
// cluster contact or environment, scientific admission after the run, and
// the DQ finalization only after admission and only for a Factory-v4 run.
func TestFactoryV4ExecuteOrdersPreflightAdmissionAndDQ(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "run.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var execute *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "execute" {
			execute = fn
		}
	}
	if execute == nil {
		t.Fatal("no execute")
	}
	first := map[string]token.Pos{}
	guarded := false
	ast.Inspect(execute.Body, func(n ast.Node) bool {
		if ifs, ok := n.(*ast.IfStmt); ok {
			if bin, ok := ifs.Cond.(*ast.BinaryExpr); ok {
				if id, ok := bin.X.(*ast.Ident); ok && id.Name == "frun" && bin.Op == token.NEQ {
					ast.Inspect(ifs.Body, func(m ast.Node) bool {
						if c, ok := m.(*ast.CallExpr); ok {
							if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "finalizeFactoryV4" {
								guarded = true
							}
						}

						return true
					})
				}
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch f := call.Fun.(type) {
		case *ast.Ident:
			name = f.Name
		case *ast.SelectorExpr:
			name = f.Sel.Name
		}
		if _, seen := first[name]; !seen && name != "" {
			first[name] = call.Pos()
		}

		return true
	})
	order := []string{"prepareFactoryV4", "ObserveEnvironment", "episodeSpec", "NewProduction", "admitRecorded", "finalizeFactoryV4"}
	for i, name := range order {
		if first[name] == token.NoPos {
			t.Fatalf("execute never calls %s", name)
		}
		if i > 0 && first[name] < first[order[i-1]] {
			t.Fatalf("execute calls %s before %s", name, order[i-1])
		}
	}
	if !guarded {
		t.Fatal("finalizeFactoryV4 is not confined to a Factory-v4 run")
	}
}

// D7-FV4-008: a Factory-v4 load profile's rate is exact thousandths of a
// request per second, so its plan rate is usually fractional (the failed
// Phase-0 canary C1 planned HEALTHY_LOW at 0.994 rps). The pre-Factory-v4
// whole-number gate must not refuse it: the episode deploys the world's own
// load-profile spec. A plain Gate-B run keeps refusing a fractional rate.
func TestFactoryV4FractionalLoadProfileRateReachesItsDeploySpec(t *testing.T) {
	d, _ := factoryDeps(t, nil)
	fractional := func(r worldgen.LoadProfileRequest) bool {
		return r.Eligible() && r.TargetMilliRPS%1000 != 0
	}
	for _, profile := range []worldgen.HealthyLoadProfile{worldgen.LoadProfileHealthyLow, worldgen.LoadProfileHealthyNormal} {
		cfg, bundle := factoryConfig(t, profile, fractional)
		sc, lbl := e1(t, cfg)
		var out, errOut bytes.Buffer
		run, planned, _, code := prepareFactoryV4(sc, lbl, cfg, d, testGateRun, &out, &errOut)
		if code != exitOK || run == nil {
			t.Fatalf("%s: preflight code %d: %s", profile, code, errOut.String())
		}
		rate := planned.Plan.Traffic.BaseRPS
		if rate == float64(int(rate)) || int64(rate*1000+0.5) != bundle.World.LoadProfile.TargetMilliRPS {
			t.Fatalf("%s: planned rate %g is not the fractional target %d milli-rps", profile, rate, bundle.World.LoadProfile.TargetMilliRPS)
		}

		spec, err := episodeSpec(cfg.Episode.World, planned, "ep-f4-frac", true)
		if err != nil {
			t.Fatalf("%s: a fractional Factory-v4 plan (%g rps) was refused: %v", profile, rate, err)
		}
		if want := cfg.Episode.World.LoadProfileSpec("ep-f4-frac"); !spec.LoadProfileTraffic || spec.SteadyRPS != 0 ||
			spec.LoadProfile != want.LoadProfile || spec.Validate() != nil {
			t.Fatalf("%s: deploy spec %+v is not the load-profile spec", profile, spec)
		}

		// Without Factory-v4 the whole-number rule is unchanged.
		if _, err := episodeSpec(cfg.Episode.World, planned, "ep-plain", false); err == nil ||
			!strings.Contains(err.Error(), "is not a whole number of requests per second") {
			t.Fatalf("%s: a plain run accepted the fractional rate %g: %v", profile, rate, err)
		}
	}

	// A plain whole-number plan still deploys its steady spec.
	cfg := day5EpisodeConfig()
	sc, _ := e1(t, cfg)
	spec, err := episodeSpec(cfg.Episode.World, sc, "ep-plain", false)
	if err != nil || spec.LoadProfileTraffic || spec.SteadyRPS != int(sc.Plan.Traffic.BaseRPS) {
		t.Fatalf("plain spec %+v: %v", spec, err)
	}
}

// Repair4: the run's raw kubelet CPU/memory evidence is kept, write-once and
// private, beside the sidecar under the evaluator-private root -- never in
// the dataset directory or the Brain-visible archive.
func TestFactoryV4FinalizationKeepsTheRawResourceEvidencePrivate(t *testing.T) {
	d, ctx := factoryDeps(t, nil)
	cfg, bundle := factoryConfig(t, worldgen.LoadProfileHealthyLow, eligibleAt(4))
	sc, lbl := e1(t, cfg)
	var out, errOut bytes.Buffer
	run, _, _, code := prepareFactoryV4(sc, lbl, cfg, d, testGateRun, &out, &errOut)
	if code != exitOK {
		t.Fatal(errOut.String())
	}
	datasetDir, archiveDir := d.getenv(EnvDatasetDir), d.getenv(live.EnvEpisodeArchive)
	path, _ := writtenManifest(t, datasetDir, "ep-f4-r")
	env := evidenceFor(t, bundle)
	env.resources = &resourceusage.Evidence{Namespace: "arena-ep-f4-r", PollInterval: 5 * time.Second,
		Nodes: []string{"kind-worker"}, Rounds: []resourceusage.Round{}, Pods: []resourceusage.Pod{}}
	if code := finalizeFactoryV4(run, factoryEpisode{episodeID: "ep-f4-r", manifestPath: path, env: env}, &out, &errOut); code != exitOK {
		t.Fatalf("finalize: %s", errOut.String())
	}
	raw := filepath.Join(ctx.DQSidecarRoot, "factory-v4-resource", "ep-f4-r.json")
	info, err := os.Stat(raw)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("raw resource evidence: %v %v", err, info)
	}
	if !strings.Contains(out.String(), "cpu=ABSENT\tmemory=ABSENT") {
		t.Fatalf("an episode with no archived window reported CPU/memory: %q", out.String())
	}
	for dir, want := range map[string]int{datasetDir: 1, archiveDir: 0} {
		entries, _ := os.ReadDir(dir)
		if len(entries) != want {
			t.Fatalf("%s holds %d entries, want %d", dir, len(entries), want)
		}
	}
}
