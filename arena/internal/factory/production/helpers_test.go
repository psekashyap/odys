package production

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
)

var testRuntime = Runtime{
	GeneratorSHA:         "fd139d4fa89e2925922474641e66d5c8f5c0aa37",
	ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	ArenaImageDigest:     "sha256:2c18156dad793e418265f9be04e16673e464448e053d32ca2a0fa924645fc051",
}

func mustLoad(t *testing.T) Sealed {
	t.Helper()
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func h64(parts ...string) uint64 {
	sum := sha256.Sum256([]byte(fmt.Sprint(parts)))

	return binary.BigEndian.Uint64(sum[:8])
}

// fakeJudge is a deterministic stand-in for WorldJudge: about one seed in
// five is ineligible, every world has a seed-unique fingerprint and every
// family has targets whose rates and timeouts derive from the seed.
type fakeJudge struct {
	calls     int
	ineligAll bool
	// dupOf maps a seed to a fingerprint it must duplicate.
	dupOf map[int64]factory.TopologyFingerprint
	// noTargets removes every target fact.
	noTargets bool
}

func (f *fakeJudge) Judge(regime string, seed int64, profile, episodeID string) (Judgment, error) {
	f.calls++
	s := strconv.FormatInt(seed, 10)
	if f.ineligAll || h64("elig", regime, s, profile)%5 == 0 {
		return Judgment{Verdict: VerdictProfileIneligible, Detail: "fake"}, nil
	}
	fp := fakeFingerprint(regime, seed)
	if d, ok := f.dupOf[seed]; ok {
		fp = d
	}
	j := Judgment{Verdict: VerdictEligible, TargetMilliRPS: 4000, TargetPeakMilliRPS: 4000, SafePeakMilliRPS: 9000, ServiceCount: 24,
		WorldBundleSHA256: hexOf("bundle", regime, s, profile), MaterializedBundleSHA256: hexOf("mat", regime, s, profile), Fingerprint: &fp}
	if !f.noTargets {
		for i := 0; i < 6; i++ {
			svc := fmt.Sprintf("svc-%03d", 1+int(h64("svc", s, strconv.Itoa(i))%23))
			rps := float64(h64("rps", s, strconv.Itoa(i))%400) / 100
			j.Targets = append(j.Targets,
				TargetFact{Family: "LATENCY_DEGRADATION", Service: svc, ExpectedRPS: rps, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: float64(h64("w", s, strconv.Itoa(i)) % 500)},
				TargetFact{Family: "SERVICE_ERROR", Service: svc, ExpectedRPS: rps},
				TargetFact{Family: "DB_LOCK_CONTENTION", Service: svc, Slot: "d0", ExpectedRPS: rps},
				TargetFact{Family: "REDIS_SLOW", Service: svc, Slot: "d1", ExpectedRPS: rps, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 100},
			)
		}
	}

	return j, nil
}

func hexOf(parts ...string) string {
	sum := sha256.Sum256([]byte(fmt.Sprint(parts)))

	return hex.EncodeToString(sum[:])
}

func fakeFingerprint(regime string, seed int64) factory.TopologyFingerprint {
	s := strconv.FormatInt(seed, 10)
	n := func(k string, mod uint64) int { return int(h64(k, regime, s) % mod) }

	return factory.TopologyFingerprint{
		Version: factory.TopologyFingerprintVersion, ExactTopologyFingerprint: hexOf("exact", regime, s), NormalizedTopologyFingerprint: hexOf("norm", regime, s),
		Features: factory.TopologyFeatures{
			ServiceCount: 10 + n("sc", 40), EntrypointCount: 1, ComponentCount: 1 + n("cc", 3), EdgeCount: 10 + n("ec", 80), SyncEdgeCount: 5 + n("se", 60),
			AsyncEdgeCount: n("ae", 10), GraphDepth: 3 + n("gd", 20), MaxFanIn: 1 + n("fi", 8), MaxFanOut: 1 + n("fo", 8),
			FanInHistogram: map[string]int{"1": n("h1", 20)}, FanOutHistogram: map[string]int{"1": n("h2", 20)}, QueueCount: n("q", 6),
			QueueBackingKinds: map[string]int{"redis": n("qb", 4)}, QueueFanHistogram: map[string]int{"1": n("qf", 3)}, AsyncProvider: "",
			DatastoreKinds: map[string]int{"postgres": 1, "redis": 1 + n("dr", 2)}, DatastoreSharing: map[string]int{"1": n("ds", 3)},
			RoleCounts: map[string]int{"mid": n("rm", 30)}, MotifKinds: map[string]int{"Chain": n("mk", 5)}, WeisfeilerLehmanSHA: hexOf("wl", regime, s),
		},
	}
}

// sealedParams builds a valid sealed parameter file choosing rung idx of
// every family.
func sealedParams(t *testing.T, s Sealed, rt Runtime, idx int) *SealedParametersFile {
	t.Helper()
	p := SealedParameters{Schema: SealedParametersSchema, CampaignID: CampaignID, AuthoritySHA256: s.SHA256,
		ArenaGateSHA256: hexOf("gate"), GeneratorSHA: rt.GeneratorSHA, KubeContext: "kind-arena-day6", ClusterUID: s.Authority.Cohort.KubeSystemUID,
		SealedBy: "test-human", SealedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}
	for _, f := range []string{"DB_LOCK_CONTENTION", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"} {
		fam, _ := s.Authority.Family(f)
		i := idx
		if i >= len(fam.Ladder) {
			i = len(fam.Ladder) - 1
		}
		p.Families = append(p.Families, SealedFamily{Family: f, ActuatorID: fam.ActuatorID, Params: cloneParams(fam.Ladder[i]), LadderIndex: i,
			ReceiptSHA256: hexOf("r", f), CalibrationSHA256: hexOf("c", f)})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeSealedParameters(raw, s)
	if err != nil {
		t.Fatal(err)
	}

	return &out
}

func derive(t *testing.T, s Sealed, params *SealedParametersFile, epoch int64, prior *Schedule, j Judge) (Schedule, []byte, string) {
	t.Helper()
	in := DeriveInput{Sealed: s, Runtime: testRuntime, Params: params, Epoch: epoch, Prior: prior, Judge: j}
	if prior != nil {
		_, in.PriorSHA256, _ = prior.Encode()
	}
	sc, err := Derive(in)
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sc.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return sc, raw, sha
}
