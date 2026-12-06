package worldgen

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/traffic"
)

// Factory-v4 generation contracts: the v4 version boundary, the explicit
// deterministic healthy load profile, and its isolation from topology and
// provider realization.

func TestFactoryV4GenerationConfigVersionBoundary(t *testing.T) {
	if GenerationConfigVersion != "v4" {
		t.Fatalf("GenerationConfigVersion=%q want v4", GenerationConfigVersion)
	}

	input := baseGenerationInput(41001, "small_sparse")
	input.GenerationConfigVersion = "v3"
	refused, err := Generate(input)
	if err == nil {
		t.Fatal("the v4 generator accepted a v3 request")
	}
	if !strings.Contains(err.Error(), "v3") || !strings.Contains(err.Error(), "v4") {
		t.Fatalf("v3 refusal must name both versions, got: %v", err)
	}
	if refused.WorldBundleSHA256 != "" || len(refused.Files) != 0 {
		t.Fatal("a refused v3 request produced a bundle")
	}

	input.GenerationConfigVersion = "v4"
	_, bundle := d6FirstGenerated(t, input, nil)
	if bundle.World.GenerationConfigVersion != "v4" {
		t.Fatalf("world labelled %q want v4", bundle.World.GenerationConfigVersion)
	}
	for _, path := range []string{"world.json", "world_truth.json"} {
		var serialized struct {
			GenerationConfigVersion string `json:"generation_config_version"`
		}
		if err := json.Unmarshal(bundle.Files[path], &serialized); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if serialized.GenerationConfigVersion != "v4" {
			t.Fatalf("%s records generation_config_version %q want v4", path, serialized.GenerationConfigVersion)
		}
	}
}

// Historical worlds keep their own labels and carry no v4 load profile:
// they are never reinterpreted as v4.
func TestFactoryV4HistoricalWorldsAreNotReinterpreted(t *testing.T) {
	for name, want := range map[string]string{
		"world-950180-v2.json": "v2",
		"world-335556-v2.json": "v2",
		"world-270831-v3.json": "v3",
	} {
		world := loadD6RootCauseWorld(t, name)
		if world.GenerationConfigVersion != want {
			t.Fatalf("%s labelled %q want %s", name, world.GenerationConfigVersion, want)
		}
		if world.LoadProfile != nil {
			t.Fatalf("%s decoded with a v4 load profile it never had", name)
		}
		if err := validGenerationConfigVersion(world.GenerationConfigVersion); err == nil {
			t.Fatalf("%s: historical label %s accepted as current semantics", name, want)
		}
	}
}

func TestFactoryV4LoadProfileIsRequiredAndExplicit(t *testing.T) {
	for _, bad := range []HealthyLoadProfile{"", "   ", "healthy_low", "HEALTHY_LOW ", "HEALTHY_EXTREME", "LOW", "NORMAL", "HIGH_SAFE"} {
		input := baseGenerationInput(41001, "small_sparse")
		input.LoadProfile = bad
		b, err := Generate(input)
		if err == nil {
			t.Errorf("load profile %q accepted", bad)
		}
		if !errors.Is(err, ErrUnknownLoadProfile) {
			t.Errorf("load profile %q: err=%v want ErrUnknownLoadProfile", bad, err)
		}
		if b.WorldBundleSHA256 != "" || len(b.Files) != 0 {
			t.Errorf("load profile %q produced a bundle", bad)
		}
	}
}

// A: every target is derived from the safe peak by the documented integer
// rule, deterministically, never above the safe peak, with the tier
// ladder strictly increasing whenever capacity allows it; a pair the
// rounding cannot realize as a distinct tier is explicitly ineligible.
func TestFactoryV4LoadTargetsAreSafePeakRelative(t *testing.T) {
	permille := map[HealthyLoadProfile]int64{
		LoadProfileHealthyLow: 250, LoadProfileHealthyNormal: 500, LoadProfileHealthyHigh: 750,
		LoadProfileHealthyBurst: 300, LoadProfileHealthyQueuePressure: 700, LoadProfileHealthyDBPressure: 700,
	}
	// Peaks in exact thousandths of a request per second: every boundary
	// of the rule, and a sweep across the whole range.
	peaks := []int64{-1, 0, 1, 500, 999, 1000, 1001, 1067, 1068, 1069, 1500, 1999, 2000, 2221, 2222, 2223, 2999, 3000, 3999, 4000, 99_999, 100_000, 100_001, 150_000}
	for p := int64(1000); p <= 120_000; p += 137 {
		peaks = append(peaks, p)
	}
	for _, peak := range peaks {
		p := min(peak, int64(traffic.MaxRequestsPerSecond)*1000)
		reqs := map[HealthyLoadProfile]LoadProfileRequest{}
		for _, profile := range HealthyLoadProfiles() {
			a, errA := DeriveLoadProfile(profile, peak)
			b, errB := DeriveLoadProfile(profile, peak)
			if !reflect.DeepEqual(a, b) || (errA == nil) != (errB == nil) {
				t.Fatalf("%s at %d: non-deterministic derivation", profile, peak)
			}
			target := p * permille[profile] / 1000
			// Independent closed form of LoadEvidenceRule: a steady rate of
			// t milli-rps holds floor(t * s / 1000) requests in every s-second
			// window; a burst adds floor((peak - base) * 5 / 1000).
			wantReason := ""
			switch {
			case peak < 1000:
				wantReason = IneligibleInsufficientCapacity
			case target*75/1000 < MinAnalysisWindowRequests:
				wantReason = IneligibleInsufficientEvidence
			case profile == LoadProfileHealthyBurst && (p*750/1000-target)*5/1000 < MinBurstExtraRequests:
				wantReason = IneligibleInsufficientEvidence
			}
			if errA != nil {
				var ie *IneligibleError
				if !errors.As(errA, &ie) || !errors.Is(errA, ErrLoadProfileIneligible) || ie.Reason != wantReason {
					t.Fatalf("%s at %d: ineligibility %v, want reason %q", profile, peak, errA, wantReason)
				}

				continue
			}
			if wantReason != "" {
				t.Fatalf("%s at %d: eligible, want %s", profile, peak, wantReason)
			}
			reqs[profile] = a
			if a.Eligibility != LoadProfileEligible || a.DerivationRule != LoadTargetDerivation || a.EvidenceRule != LoadEvidenceRule ||
				a.SafePeakMilliRPS != peak || a.DerivationPeakMilliRPS != p {
				t.Fatalf("%s at %d: derivation record %+v", profile, peak, a)
			}
			if a.TargetMilliRPS != target || a.TargetMilliRPS < 1 {
				t.Fatalf("%s at %d: target %d is not floor(%d x %d / 1000)", profile, peak, a.TargetMilliRPS, p, permille[profile])
			}
			if a.TargetPeakMilliRPS > peak || a.TargetPeakMilliRPS > p*750/1000 || a.TargetPeakMilliRPS > int64(traffic.MaxRequestsPerSecond)*1000 {
				t.Fatalf("%s at %d: peak target %d exceeds the safe envelope", profile, peak, a.TargetPeakMilliRPS)
			}
			if want := int((a.TargetPeakMilliRPS*TrafficDriverInFlightSecondsPerArrival + 999) / 1000); a.TargetConcurrency != want || want < 1 {
				t.Fatalf("%s at %d: concurrency %d want %d", profile, peak, a.TargetConcurrency, want)
			}
			if a.MinAnalysisWindowRequests < MinAnalysisWindowRequests || a.MinObservationRequests < MinObservationWindowRequests {
				t.Fatalf("%s at %d: eligible with evidence %d/%d", profile, peak, a.MinAnalysisWindowRequests, a.MinObservationRequests)
			}
			// Queue pressure also records the world's predicted pressure.
			if profile == LoadProfileHealthyQueuePressure {
				a.PredictedQueuePressure = 0.5
			}
			if err := a.Validate(); err != nil {
				t.Fatalf("%s at %d: %v", profile, peak, err)
			}
		}

		low, okL := reqs[LoadProfileHealthyLow]
		normal, okN := reqs[LoadProfileHealthyNormal]
		high, okH := reqs[LoadProfileHealthyHigh]
		// From the executable minimum up, NORMAL and HIGH always exist and
		// the ladder is strictly increasing; LOW joins it once it is
		// observable (>= 0.267 rps, i.e. a peak >= 1.068 rps).
		if peak >= 1000 && (!okN || !okH || !(normal.TargetMilliRPS < high.TargetMilliRPS)) {
			t.Fatalf("at %d: NORMAL/HIGH ladder %t/%t", peak, okN, okH)
		}
		if okL != (peak >= 1068) {
			t.Fatalf("at %d: LOW eligibility %t", peak, okL)
		}
		if okL && !(low.TargetMilliRPS < normal.TargetMilliRPS) {
			t.Fatalf("at %d: ladder %d/%d/%d", peak, low.TargetMilliRPS, normal.TargetMilliRPS, high.TargetMilliRPS)
		}
		for _, pressure := range []HealthyLoadProfile{LoadProfileHealthyQueuePressure, LoadProfileHealthyDBPressure} {
			if r, ok := reqs[pressure]; ok && r.TargetMilliRPS <= p*500/1000 {
				t.Fatalf("at %d: %s target %d is not above NORMAL", peak, pressure, r.TargetMilliRPS)
			}
		}
	}
}

// D7-FV4-004: worlds whose safe peak is 1-3 rps had NO distinct integer
// tiers under load-target v1 (floor(P/4) < floor(P/2) < floor(3P/4) needs
// P >= 4). Under v2 every one of them has LOW < NORMAL < HIGH, at exact
// fractional rates below one request per second where needed, and the
// requested rate is recorded exactly, never rounded to a whole rps.
func TestFactoryV4FractionalTiersOnPreviouslyIneligibleWorlds(t *testing.T) {
	for _, peak := range []int64{1068, 1250, 1500, 1999, 2000, 2500, 3000, 3999} {
		var targets []int64
		for _, p := range []HealthyLoadProfile{LoadProfileHealthyLow, LoadProfileHealthyNormal, LoadProfileHealthyHigh} {
			r, err := DeriveLoadProfile(p, peak)
			if err != nil {
				t.Fatalf("%s at %d milli-rps: %v", p, peak, err)
			}
			if v1 := peak / 1000; v1 >= 4 {
				t.Fatalf("fixture %d is not a v1-ineligible peak", peak)
			}
			targets = append(targets, r.TargetMilliRPS)
		}
		if !(targets[0] < targets[1] && targets[1] < targets[2]) || targets[2] > peak {
			t.Fatalf("at %d milli-rps: tiers %v", peak, targets)
		}
		if targets[0] >= 1000 || targets[0]%1000 == 0 {
			t.Fatalf("at %d milli-rps: LOW %d is not a sub-1-rps exact rate", peak, targets[0])
		}
	}
}

// A: a target rewritten after derivation -- raised, clamped, re-based or
// with a different burst -- is refused.
func TestFactoryV4RewrittenTargetIsRefused(t *testing.T) {
	for _, profile := range HealthyLoadProfiles() {
		// 2.345 rps: every profile eligible, and every target fractional.
		req, err := DeriveLoadProfile(profile, 2345)
		if err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if profile == LoadProfileHealthyQueuePressure {
			req.PredictedQueuePressure = 0.3
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		for name, mutate := range map[string]func(*LoadProfileRequest){
			"raised target":     func(r *LoadProfileRequest) { r.TargetMilliRPS++ },
			"clamped target":    func(r *LoadProfileRequest) { r.TargetMilliRPS-- },
			"rounded target":    func(r *LoadProfileRequest) { r.TargetMilliRPS = (r.TargetMilliRPS + 500) / 1000 * 1000 },
			"raised peak":       func(r *LoadProfileRequest) { r.TargetPeakMilliRPS++ },
			"other safe peak":   func(r *LoadProfileRequest) { r.SafePeakMilliRPS++ },
			"other evidence":    func(r *LoadProfileRequest) { r.MinAnalysisWindowRequests++ },
			"other burst":       func(r *LoadProfileRequest) { r.BurstMultiplier += 0.25 },
			"other concurrency": func(r *LoadProfileRequest) { r.TargetConcurrency++ },
			"marked ineligible": func(r *LoadProfileRequest) { r.Eligibility = LoadProfileIneligible },
		} {
			r := req
			mutate(&r)
			if err := r.Validate(); err == nil {
				t.Errorf("%s: %s validated", profile, name)
			}
		}
	}
}

// eligibleWorld accepts a generated world whose safe peak admits the whole
// tier ladder.
func eligibleWorld(minPeak int) func(Bundle) bool {
	return func(b Bundle) bool {
		return b.World.LoadProfile != nil && b.World.LoadProfile.SafePeakMilliRPS >= int64(minPeak)*1000
	}
}

// Same complete deterministic tuple -> byte-identical bundle and the same
// derived target, for every profile.
func TestFactoryV4SameTupleSameBundle(t *testing.T) {
	base, _ := d6FirstGenerated(t, baseGenerationInput(41001, "small_sparse"), eligibleWorld(4))
	for _, p := range []HealthyLoadProfile{LoadProfileHealthyLow, LoadProfileHealthyHigh, LoadProfileHealthyBurst} {
		in := base
		in.LoadProfile = p
		a, err := Generate(in)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		b, err := Generate(in)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if a.WorldBundleSHA256 != b.WorldBundleSHA256 || !bytes.Equal(canonicalProcessBytes(a.Files), canonicalProcessBytes(b.Files)) {
			t.Fatalf("%s: same tuple produced different bundles", p)
		}
		if a.World.LoadProfile == nil || a.World.LoadProfile.Profile != p || !a.World.LoadProfile.Eligible() ||
			*a.World.LoadProfile != *b.World.LoadProfile {
			t.Fatalf("%s: world does not record one derived request: %+v", p, a.World.LoadProfile)
		}
		c, err := CheckLoadProfileCapacity(a.World)
		if err != nil || c.RequestedPeakMilliRPS > c.SafePeakMilliRPS {
			t.Fatalf("%s: a generated eligible request is not admitted: %+v %v", p, c, err)
		}
	}
}

// A profile changes the world's traffic and nothing else: topology, slots,
// providers and service configs are byte-identical across all six profiles
// (eligible or not), while the traffic, the recorded request and the bundle
// identity differ.
func TestFactoryV4LoadProfileChangesOnlyTraffic(t *testing.T) {
	base, _ := d6FirstGenerated(t, baseGenerationInput(41001, "small_sparse"), eligibleWorld(10))

	bundles := map[HealthyLoadProfile]Bundle{}
	for _, p := range HealthyLoadProfiles() {
		in := base
		in.LoadProfile = p
		b, err := Generate(in)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		bundles[p] = b
	}

	ref := bundles[LoadProfileHealthyNormal]
	invariant := func(files map[string][]byte) map[string][]byte {
		out := map[string][]byte{}
		for path, raw := range files {
			if strings.HasPrefix(path, "private/") || strings.HasPrefix(path, "configs/") ||
				(strings.HasPrefix(path, "manifests/") && !strings.Contains(path, "traffic")) {
				out[path] = raw
			}
		}

		return out
	}
	refInvariant := invariant(ref.Files)
	if len(refInvariant) == 0 {
		t.Fatal("no topology files to compare")
	}

	// Distinct arrival processes render distinct traffic. The two pressure
	// profiles deliberately share one arrival process: they differ in their
	// structural precondition and in what qualification must observe, and
	// so in the recorded request and the bundle identity.
	arrival := func(p HealthyLoadProfile) string {
		r := bundles[p].World.LoadProfile
		raw, _ := json.Marshal([]any{r.Shape, r.TargetMilliRPS, r.TargetPeakMilliRPS, r.BurstMultiplier})

		return string(raw)
	}
	seenTraffic := map[string]string{}
	seenBundle := map[string]HealthyLoadProfile{}
	for _, p := range HealthyLoadProfiles() {
		b := bundles[p]
		got := invariant(b.Files)
		if len(got) != len(refInvariant) {
			t.Fatalf("%s: topology file set differs", p)
		}
		for path, raw := range refInvariant {
			if !bytes.Equal(got[path], raw) {
				t.Fatalf("%s: %s differs from %s's: a load profile perturbed topology/provider realization", p, path, LoadProfileHealthyNormal)
			}
		}
		if !reflect.DeepEqual(b.World.AsyncTransport, ref.World.AsyncTransport) ||
			!reflect.DeepEqual(b.World.Datastores, ref.World.Datastores) {
			t.Fatalf("%s: provider realization differs", p)
		}

		key := string(b.Files["traffic.json"])
		if prev, dup := seenTraffic[key]; dup && prev != arrival(p) {
			t.Fatalf("%s renders the traffic of a different arrival process", p)
		}
		seenTraffic[key] = arrival(p)
		if b.World.LoadProfile == nil || b.World.LoadProfile.Profile != p {
			t.Fatalf("%s: world records %+v", p, b.World.LoadProfile)
		}
		if prev, dup := seenBundle[b.WorldBundleSHA256]; dup {
			t.Fatalf("%s and %s share a bundle identity", prev, p)
		}
		seenBundle[b.WorldBundleSHA256] = p
	}
}

// Provider selection hashes exactly the topology identity tuple. Its
// canonical form is the five-field GenerationInput form of v1-v3, and the
// load profile and execution-only inputs are never in it.
func TestFactoryV4ProviderSelectionMaterialExcludesLoadProfile(t *testing.T) {
	a := baseGenerationInput(41001, "small_sparse")
	b := a
	b.LoadProfile = LoadProfileHealthyBurst
	b.TraceSink = true

	if a.selectionIdentity() != b.selectionIdentity() {
		t.Fatal("selection identity depends on the load profile or the trace sink")
	}

	raw, err := canonicalJSON(a.selectionIdentity())
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(keys))
	for k := range keys {
		got = append(got, k)
	}
	sort.Strings(got)
	want := []string{"generation_config_version", "generator_sha", "regime", "seed", "world_schema_version"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selection material keys %v want %v", got, want)
	}

	candidates := []string{"kafka", "rabbitmq", "redis_streams"}
	for seed := int64(1); seed <= 64; seed++ {
		a.Seed, b.Seed = seed, seed
		pa, err := selectDeterministicProvider(a, ProviderPolicySHA256(), "async_transport", candidates)
		if err != nil {
			t.Fatal(err)
		}
		pb, err := selectDeterministicProvider(b, ProviderPolicySHA256(), "async_transport", candidates)
		if err != nil {
			t.Fatal(err)
		}
		if pa != pb {
			t.Fatalf("seed %d: provider %s vs %s across load profiles", seed, pa, pb)
		}
	}
}

// A: the pressure profiles require compatible topology. Queue pressure is
// eligible only on a world whose binding resource is a serialized queue
// consumer, datastore pressure only with a PostgreSQL contention row
// reachable by admitted traffic; otherwise the pair is explicitly
// INELIGIBLE (TOPOLOGY_NOT_APPLICABLE), runs the executable floor only and
// is refused by the capacity check.
func TestFactoryV4PressureProfilesRequireCompatibleTopology(t *testing.T) {
	cause := func(b Bundle) string {
		c, err := EvaluateWorldExecutionCapacity(b.World)
		if err != nil {
			t.Fatal(err)
		}

		return c.LimitingCause
	}
	gen := func(in GenerationInput, p HealthyLoadProfile) Bundle {
		t.Helper()
		in.LoadProfile = p
		b, err := Generate(in)
		if err != nil {
			t.Fatal(err)
		}

		return b
	}
	assertIneligible := func(b Bundle, reason string) {
		t.Helper()
		r := b.World.LoadProfile
		if r.Eligible() || r.IneligibleReason != reason || r.TargetMilliRPS != 0 || r.Validate() != nil {
			t.Fatalf("%s: record %+v", r.Profile, r)
		}
		if tr := b.World.Traffic; tr.RequestsPerSecond != 0 || tr.RequestsPerSecondMilli != LoadProfileFloorMilliRPS ||
			tr.BurstPeakRequestsPerSecondMilli != 0 || tr.BurstMultiplier != 1 || tr.Profile != "steady" {
			t.Fatalf("%s: an ineligible world runs %+v, not the executable floor", r.Profile, b.World.Traffic)
		}
		if _, err := CheckLoadProfileCapacity(b.World); !errors.Is(err, ErrLoadProfileIneligible) {
			t.Fatalf("%s: capacity check admitted an ineligible pair: %v", r.Profile, err)
		}
		if _, err := r.TrafficProfile(); !errors.Is(err, ErrLoadProfileIneligible) {
			t.Fatalf("%s: an ineligible pair has a traffic plan", r.Profile)
		}
	}

	// A queue is not the binding resource of a world whose load peak trace
	// retention bounds (with fractional peaks and the v4 trace bound, high
	// synchronous-admission peaks are trace-bound).
	traceLimited, _ := d6FirstGenerated(t, baseGenerationInput(60001, "small_sparse"), func(b Bundle) bool {
		return len(b.World.Queues) > 0 && cause(b) == LimitingCauseTraceRetention
	})
	assertIneligible(gen(traceLimited, LoadProfileHealthyQueuePressure), IneligibleTopologyNotApplicable)

	queueLimited, _ := d6FirstGenerated(t, baseGenerationInput(60001, "small_sparse"), func(b Bundle) bool {
		return eligibleWorld(1)(b) && cause(b) == LimitingCauseAsyncQueue
	})
	q := gen(queueLimited, LoadProfileHealthyQueuePressure).World.LoadProfile
	if !q.Eligible() || q.PredictedQueuePressure <= 0 || q.PredictedQueuePressure > 1 || q.Validate() != nil {
		t.Fatalf("queue pressure on a queue-limited world: %+v", q)
	}

	noPG, _ := d6FirstGenerated(t, baseGenerationInput(60001, "small_sparse"), func(b Bundle) bool {
		for _, ok := range ContentionReachable(b.World, 1) {
			if ok {
				return false
			}
		}

		return eligibleWorld(4)(b)
	})
	assertIneligible(gen(noPG, LoadProfileHealthyDBPressure), IneligibleTopologyNotApplicable)

	withPG, _ := d6FirstGenerated(t, baseGenerationInput(41001, "small_sparse"), func(b Bundle) bool {
		reachable := false
		for _, ok := range ContentionReachable(b.World, 1) {
			reachable = reachable || ok
		}

		return reachable && eligibleWorld(10)(b)
	})
	if d := gen(withPG, LoadProfileHealthyDBPressure).World.LoadProfile; !d.Eligible() || d.Validate() != nil {
		t.Fatalf("datastore pressure with a reachable contention row: %+v", d)
	}

	// A world whose safe peak is just above the executable minimum keeps
	// NORMAL and HIGH at exact sub-peak rates, while LOW (one quarter of
	// it) is too thin to observe and is explicitly INSUFFICIENT_EVIDENCE --
	// never rounded up into a different tier.
	tiny, _ := d6FirstGenerated(t, baseGenerationInput(41001, "small_dense"), func(b Bundle) bool {
		return b.World.LoadProfile.SafePeakMilliRPS < 1068
	})
	assertIneligible(gen(tiny, LoadProfileHealthyLow), IneligibleInsufficientEvidence)
	for _, p := range []HealthyLoadProfile{LoadProfileHealthyNormal, LoadProfileHealthyHigh} {
		if r := gen(tiny, p).World.LoadProfile; !r.Eligible() || r.Validate() != nil || r.TargetMilliRPS >= 1000 {
			t.Fatalf("%s at safe peak %d milli-rps: %+v", p, r.SafePeakMilliRPS, r)
		}
	}
}

// The requested profile is private world semantics: it is in the private
// world record, but never in the observation template, the traffic-driver
// wire contract, or any deployable manifest (the Kubernetes plane).
func TestFactoryV4LoadProfileStaysEvaluatorPrivate(t *testing.T) {
	in, _ := d6FirstGenerated(t, baseGenerationInput(41001, "small_sparse"), eligibleWorld(4))
	in.LoadProfile = LoadProfileHealthyHigh
	b, err := Generate(in)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(b.Files["world.json"], []byte(`"load_profile"`)) {
		t.Fatal("private world.json does not record the requested load profile")
	}
	for path, raw := range b.Files {
		if path == "world.json" || path == "world_truth.json" {
			continue
		}
		for _, banned := range []string{"load_profile", "HEALTHY_", "target_concurrency", "derivation_rule", "safe_peak_rps", "eligibility"} {
			if bytes.Contains(raw, []byte(banned)) {
				t.Fatalf("%s carries %q outside the private world record", path, banned)
			}
		}
	}

	// traffic.json keeps the exact arena-traffic wire contract.
	dec := json.NewDecoder(bytes.NewReader(b.Files["traffic.json"]))
	dec.DisallowUnknownFields()
	var cfg traffic.Config
	if err := dec.Decode(&cfg); err != nil {
		t.Fatalf("traffic.json no longer decodes strictly as the driver config: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.RequestsPerSecondMilli != b.World.LoadProfile.TargetMilliRPS || cfg.RequestsPerSecond != 0 || !cfg.Fractional() || cfg.Profile != "steady" {
		t.Fatalf("HEALTHY_HIGH rendered %+v for target %d milli-rps", cfg, b.World.LoadProfile.TargetMilliRPS)
	}
}
