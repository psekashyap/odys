package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport/brainexporttest"
	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

var rt = production.Runtime{GeneratorSHA: "fd139d4fa89e2925922474641e66d5c8f5c0aa37",
	ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	ArenaImageDigest:     "sha256:2c18156dad793e418265f9be04e16673e464448e053d32ca2a0fa924645fc051"}

func hx(parts ...string) string {
	s := sha256.Sum256([]byte(fmt.Sprint(parts)))

	return hex.EncodeToString(s[:])
}

type judge struct{}

func (judge) Judge(regime string, seed int64, profile, episodeID string) (production.Judgment, error) {
	s := strconv.FormatInt(seed, 10)
	h := sha256.Sum256([]byte(regime + s))
	n := int(binary.BigEndian.Uint64(h[:8]) % 40)
	fp := factory.TopologyFingerprint{Version: factory.TopologyFingerprintVersion, ExactTopologyFingerprint: hx("e", regime, s), NormalizedTopologyFingerprint: hx("n", regime, s),
		Features: factory.TopologyFeatures{ServiceCount: 10 + n, EdgeCount: 20 + 2*n, GraphDepth: 3 + n%17, WeisfeilerLehmanSHA: hx("wl", s)}}
	j := production.Judgment{Verdict: production.VerdictEligible, TargetMilliRPS: 4000, WorldBundleSHA256: hx("b", s), MaterializedBundleSHA256: hx("m", s), Fingerprint: &fp}
	for _, f := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		j.Targets = append(j.Targets, production.TargetFact{Family: f, Service: "svc-001", Slot: "d0", ExpectedRPS: 3, MinCallerTimeoutMs: 1000, WorstCallLatencyMs: 10})
	}

	return j, nil
}

type world struct {
	root, out string
	s         production.Sealed
	sim       *productionrun.Sim
}

// production runs n slots of an offline production whose episodes carry
// real finalized archive fixtures; leak plants one slot's covert channel.
func runProduction(t *testing.T, n int, leak func(seq int64, truth experimenttruth.Record) []brainview.RawSeries, window func(seq int64) time.Duration) world {
	t.Helper()
	s, err := production.Load()
	if err != nil {
		t.Fatal(err)
	}
	p := production.SealedParameters{Schema: production.SealedParametersSchema, CampaignID: production.CampaignID, AuthoritySHA256: s.SHA256,
		ArenaGateSHA256: strings.Repeat("1", 64), GeneratorSHA: rt.GeneratorSHA, KubeContext: "kind-arena-day6", ClusterUID: s.Authority.Cohort.KubeSystemUID,
		SealedBy: "t", SealedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}
	receipts := map[string]string{}
	canonical := map[string]string{}
	gateBuild := qualification.BuildIdentity{ExecutableSHA256: p.ArenaGateSHA256, VCSRevision: rt.GeneratorSHA, GoVersion: "go1.22.12"}
	recDir := t.TempDir()
	for _, f := range []string{"DB_LOCK_CONTENTION", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"} {
		fam, _ := s.Authority.Family(f)
		rb, err := productionrun.SimReceipt(fam.ActuatorID, qualification.Binding{Build: gateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: p.KubeContext, ClusterUID: p.ClusterUID}})
		if err != nil {
			t.Fatal(err)
		}
		rawSum := sha256.Sum256(rb)
		canonical[fam.ActuatorID] = hex.EncodeToString(rawSum[:])
		var compact bytes.Buffer
		if err := json.Compact(&compact, rb); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(compact.Bytes())
		receipts[fam.ActuatorID] = hex.EncodeToString(sum[:])
		_ = os.WriteFile(filepath.Join(recDir, fam.ActuatorID+".json"), rb, 0o400)
		p.Families = append(p.Families, production.SealedFamily{Family: f, ActuatorID: fam.ActuatorID, Params: fam.Ladder[0], ReceiptSHA256: receipts[fam.ActuatorID], CalibrationSHA256: hx("c", f)})
	}
	raw, _ := json.Marshal(p)
	params, err := production.DecodeSealedParameters(raw, s)
	if err != nil {
		t.Fatal(err)
	}
	ca := canary.Authority{SourceManifestSHA256: strings.Repeat("4", 64), ArenaGateSHA256: strings.Repeat("1", 64), ArenaCtlSHA256: strings.Repeat("2", 64),
		RuntimeImageID: "sha256:" + strings.Repeat("5", 64), FrozenDatasets: map[string]map[string]string{"dataset-v1": {"SHA256SUMS": "a"}}}
	w := world{root: filepath.Join(t.TempDir(), "factory-v4-production-v1"), out: filepath.Join(t.TempDir(), "factory-v4-production-v1-snapshots"), s: s}
	w.sim = productionrun.NewSim(s, rt, ca)
	w.sim.Archiver = func(plan production.SlotPlan, truth experimenttruth.Record) error {
		var extra []brainview.RawSeries
		if leak != nil {
			extra = leak(plan.Sequence, truth)
		}
		win := 720 * time.Second
		if window != nil {
			win = window(plan.Sequence)
		}
		start := truth.WindowStart
		brain, err := brainexporttest.View(start, win, extra...)
		if err != nil {
			return err
		}
		tr, _ := experimenttruth.Encode(truth)

		return brainexporttest.Write(filepath.Join(plan.RunDir, "archive"), plan.EpisodeID, brain, map[string][]byte{"evaluator/truth.json": tr}, "")
	}
	bins := productionrun.Binaries{ArenaGateSHA256: strings.Repeat("1", 64), ArenaCtlSHA256: strings.Repeat("2", 64), ArenaProductionSHA256: strings.Repeat("3", 64)}
	auth := productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: productionrun.ModeDryRun, CampaignID: production.CampaignID,
		ProductionAuthoritySHA256: s.SHA256, Runtime: rt, Binaries: bins, SealedParametersSHA256: params.SHA256, GateAReceipts: receipts, QualificationReceipts: canonical,
		EpisodeModes: []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, FaultFamilies: []string{"DB_LOCK_CONTENTION", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"},
		ControlledFaultSlotPolicy: production.SlotPolicyPause, CanaryReviewRef: "review", QualificationMode: "NONE", FirstSequence: 1, AuthorizedBy: "t",
		AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	araw, _ := json.Marshal(auth)
	asum := sha256.Sum256(araw)
	c := &productionrun.Controller{Cfg: productionrun.Config{Root: w.root, Mode: productionrun.ModeDryRun, Sealed: s, Runtime: rt, Params: &params, Binaries: bins,
		Canary: ca, Reference: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}, ReceiptDir: recDir, GateBuild: gateBuild, Judge: judge{}, Disk: w.sim.Disk,
		PID: 1, Host: "t", Now: w.sim.Clock.Now, After: w.sim.After, Alive: func(campaignrun.LockInfo) bool { return false }, StopAfter: n},
		Observer: w.sim, Runner: w.sim, Evidence: w.sim}
	if _, err := c.Run(context.Background(), auth, hex.EncodeToString(asum[:])); err != nil {
		t.Fatal(err)
	}

	return w
}

func (w world) snapshot(t *testing.T, id string) (Result, error) {
	t.Helper()
	// Published snapshots are read-only by design; let the test clean up.
	t.Cleanup(func() {
		_ = filepath.Walk(w.out, func(p string, info os.FileInfo, err error) error {
			if err == nil {
				_ = os.Chmod(p, 0o700)
			}

			return nil
		})
	})

	return Build(Config{ProductionRoot: w.root, Mode: productionrun.ModeDryRun, OutRoot: w.out, Sealed: w.s, ID: id,
		Now: func() time.Time { return time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC) }})
}

func fullDigest(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		raw, _ := os.ReadFile(p)
		fmt.Fprintf(&b, "%s|%v|%s\n", p, info.Mode(), hx(string(raw)))

		return nil
	})

	return b.String()
}

func TestSnapshotPublishesSeparatedImmutableCumulativeSnapshot(t *testing.T) {
	w := runProduction(t, 24, nil, nil)
	before := fullDigest(t, w.root)
	res, err := w.snapshot(t, "S20261008")
	if err != nil {
		t.Fatal(err)
	}
	if fullDigest(t, w.root) != before {
		t.Fatal("the snapshot mutated the production root")
	}
	r := res.Record
	if !res.Published || r.EvaluatorTruthLeakCount != 0 || r.SentinelSelfTest != "PASSED" || r.ThroughSequence != 24 {
		t.Fatalf("record %+v", r)
	}
	st := r.Stats
	if st.HealthyEligible != 14 || st.ControlledFaultEligible != 10 || st.FaultFamilyDistribution["LATENCY_DEGRADATION"] != 3 ||
		st.HealthyLoadProfiles["HEALTHY_HIGH"] != 4 || st.NoveltyMedian == nil {
		t.Fatalf("stats %+v", st)
	}
	// Physical separation: brain/ is the index of digests only; labels/ is
	// a separate tree.
	idx, _ := os.ReadFile(filepath.Join(res.Dir, "brain", "INDEX.jsonl"))
	for _, k := range []string{"episode_mode", "fault", "CONTROLLED", "regime", "injection"} {
		if bytes.Contains(idx, []byte(k)) {
			t.Fatalf("brain index carries %s", k)
		}
	}
	labels, _ := os.ReadFile(filepath.Join(res.Dir, "labels", "LABELS.jsonl"))
	if !bytes.Contains(labels, []byte(`"episode_mode":"CONTROLLED_FAULT"`)) || !bytes.Contains(labels, []byte(`"injection_time"`)) ||
		!bytes.Contains(labels, []byte(`"harness_recovery_role":"EXPERIMENT_RESTORATION"`)) {
		t.Fatal("labels lack evaluator truth")
	}
	entries, _ := os.ReadDir(filepath.Join(res.Dir, "brain"))
	if len(entries) != 1 {
		t.Fatalf("brain/ holds %d files", len(entries))
	}
	// Every indexed brain view is in the content-addressed store.
	sc := bufio.NewScanner(bytes.NewReader(idx))
	rows := 0
	for sc.Scan() {
		var row BrainRow
		_ = json.Unmarshal(sc.Bytes(), &row)
		if _, err := os.Stat(filepath.Join(res.Dir, "brain", row.StorePath)); err != nil {
			t.Fatalf("store file %s: %v", row.StorePath, err)
		}
		rows++
	}
	if rows != 24 {
		t.Fatalf("%d brain rows", rows)
	}
	// Immutable: read-only and never rebuilt under the same id.
	info, _ := os.Stat(filepath.Join(res.Dir, "SNAPSHOT.json"))
	if info.Mode().Perm()&0o222 != 0 {
		t.Fatal("snapshot is writable")
	}
	if _, err := w.snapshot(t, "S20261008"); err == nil {
		t.Fatal("a snapshot was rebuilt in place")
	}
	// Cumulative: a later snapshot reuses the store (no duplicate copies).
	store, _ := os.ReadDir(filepath.Join(w.out, "brain-store"))
	if _, err := w.snapshot(t, "S20261009"); err != nil {
		t.Fatal(err)
	}
	store2, _ := os.ReadDir(filepath.Join(w.out, "brain-store"))
	if len(store2) != len(store) {
		t.Fatal("a cumulative snapshot duplicated the brain store")
	}
}

// A covert channel that passes the allowlist (a sample stamped at the exact
// injection instant) is caught by the per-episode truth-token scan, and the
// snapshot is not published.
func TestSnapshotRefusesATruthLeak(t *testing.T) {
	var leakedSeq int64
	w := runProduction(t, 6, func(seq int64, truth experimenttruth.Record) []brainview.RawSeries {
		if truth.InjectionTime == nil || leakedSeq != 0 {
			return nil
		}
		leakedSeq = seq

		return []brainview.RawSeries{{Labels: map[string]string{"__name__": "inflight_requests", "service": "svc-003"},
			Samples: []brainview.RawSample{{At: *truth.InjectionTime, Value: "1"}}}}
	}, nil)
	res, err := w.snapshot(t, "S20261008")
	if !errors.Is(err, ErrRefused) || res.Published {
		t.Fatalf("leaking snapshot published: %v", err)
	}
	if res.Record.EvaluatorTruthLeakCount == 0 || !has(res.Record.Leaks, DefenseTokenScan) {
		t.Fatalf("leaks %+v", res.Record.Leaks)
	}
	if _, err := os.Stat(filepath.Join(w.out, "snapshots", res.Record.SnapshotID)); err == nil {
		t.Fatal("refused snapshot exists")
	}
	refused, _ := os.ReadDir(filepath.Join(w.out, "refused"))
	if len(refused) != 1 {
		t.Fatal("no refusal record")
	}
}

func TestSnapshotRefusesAStructuralSideChannel(t *testing.T) {
	w := runProduction(t, 4, nil, func(seq int64) time.Duration {
		if seq == 3 { // the CONTROLLED_FAULT slot
			return 600 * time.Second
		}

		return 720 * time.Second
	})
	res, err := w.snapshot(t, "S20261008")
	if !errors.Is(err, ErrRefused) || !has(res.Record.Leaks, DefenseStructure) {
		t.Fatalf("shape side channel published: %v %+v", err, res.Record.Leaks)
	}
}

func TestSentinelSelfTestFires(t *testing.T) {
	s, _ := production.Load()
	if missed := SelfTest(Vocabulary(s.Authority)); len(missed) > 0 {
		t.Fatal(missed)
	}
	// And an empty vocabulary would be caught by the self-test.
	if missed := SelfTest(nil); len(missed) == 0 {
		t.Fatal("self-test passes with no vocabulary")
	}
}

func TestSnapshotNeverReadsAnInFlightSlot(t *testing.T) {
	w := runProduction(t, 5, nil, nil)
	// Plant a half-written slot directory beyond the boundary.
	_ = os.MkdirAll(filepath.Join(w.root, "episodes", "P000006", "run"), 0o700)
	res, err := w.snapshot(t, "S20261008")
	if err != nil || res.Record.ThroughSequence != 5 {
		t.Fatalf("%v through %d", err, res.Record.ThroughSequence)
	}
}
