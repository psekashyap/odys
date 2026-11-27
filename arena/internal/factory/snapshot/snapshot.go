// Package snapshot builds immutable, cumulative production snapshots: the
// only thing training ever consumes. A snapshot reads the live production
// root strictly read-only up to its last closed slot, verifies each closed
// slot's sealed SHA256SUMS, exports eligible BrainViews through
// internal/brainexport into a content-addressed brain store, writes the
// evaluator labels into a physically separate labels/ tree, records the
// coverage statistics, and is published -- renamed into place, read-only --
// only when EVALUATOR_TRUTH_LEAK_COUNT=0. It never stops, pauses, locks or
// writes the production.
package snapshot

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// Schema names a snapshot record.
const Schema = "arena.factory.production-snapshot.v1"

// ErrRefused reports a snapshot that was not published.
var ErrRefused = errors.New("snapshot: publication refused")

// Config configures one snapshot.
type Config struct {
	ProductionRoot string
	Mode           string
	// OutRoot holds snapshots/<id>/, brain-store/ and refused/.
	OutRoot string
	Sealed  production.Sealed
	// ID names the snapshot (e.g. S20261008); the boundary is appended.
	ID  string
	Now func() time.Time
}

// LabelRow is one eligible episode's evaluator labels (labels/ only).
type LabelRow struct {
	EpisodeID                     string                  `json:"episode_id"`
	Sequence                      int64                   `json:"sequence"`
	ProductionID                  string                  `json:"production_id"`
	EpisodeMode                   factory.EpisodeMode     `json:"episode_mode"`
	FaultFamily                   string                  `json:"fault_family,omitempty"`
	FaultTarget                   *experimenttruth.Target `json:"fault_target,omitempty"`
	FaultConfig                   *experimenttruth.Config `json:"fault_config,omitempty"`
	ExpectedExperimentalCondition string                  `json:"expected_experimental_condition,omitempty"`
	InjectionTime                 *time.Time              `json:"injection_time,omitempty"`
	RecoveryStart                 *time.Time              `json:"recovery_start,omitempty"`
	RecoveryComplete              *time.Time              `json:"recovery_complete,omitempty"`
	Regime                        string                  `json:"regime"`
	LoadProfile                   string                  `json:"load_profile"`
	AsyncProvider                 string                  `json:"async_provider"`
	Disposition                   string                  `json:"disposition"`
	Fitness                       string                  `json:"dataset_fitness"`
	HarnessRecoveryRole           string                  `json:"harness_recovery_role"`
	BrainRemediationUnderTest     string                  `json:"brain_remediation_under_test"`
	ExperimentTruthSHA256         string                  `json:"experiment_truth_sha256"`
}

// BrainRow is one eligible episode's brain-side index row: identity and
// digests only.
type BrainRow struct {
	EpisodeID       string `json:"episode_id"`
	BrainViewSHA256 string `json:"brainview_sha256"`
	StorePath       string `json:"store_path"`
	ArchiveSHA256   string `json:"archive_sha256"`
}

// Stats are the coverage statistics.
type Stats struct {
	ClosedSlots               int            `json:"closed_slots"`
	Executed                  int            `json:"executed"`
	HealthyEligible           int            `json:"healthy_eligible"`
	ControlledFaultEligible   int            `json:"controlled_fault_eligible"`
	ByOutcome                 map[string]int `json:"by_outcome"`
	ProviderDistribution      map[string]int `json:"provider_distribution"`
	RegimeDistribution        map[string]int `json:"regime_distribution"`
	HealthyLoadProfiles       map[string]int `json:"healthy_load_profile_distribution"`
	FaultFamilyDistribution   map[string]int `json:"fault_family_distribution"`
	ModeByLoadProfile         map[string]int `json:"mode_by_load_profile"`
	TelemetryDQFailures       map[string]int `json:"telemetry_dq_failure_reasons"`
	NoveltyMin                *float64       `json:"novelty_score_min"`
	NoveltyMedian             *float64       `json:"novelty_score_median"`
	NoveltyMax                *float64       `json:"novelty_score_max"`
	NearDuplicateRejections   int            `json:"near_duplicate_rejections"`
	NearDuplicateDQReasons    int            `json:"near_duplicate_dq_reasons"`
	RepeatedFailureSignatures map[string]int `json:"repeated_failure_signatures"`
}

// Record is SNAPSHOT.json.
type Record struct {
	Schema                  string    `json:"schema"`
	SnapshotID              string    `json:"snapshot_id"`
	CampaignID              string    `json:"campaign_id"`
	AuthoritySHA256         string    `json:"production_authority_sha256"`
	CreatedAt               time.Time `json:"created_at"`
	ThroughSequence         int64     `json:"through_sequence"`
	LedgerSeq               int64     `json:"ledger_seq"`
	LedgerEntrySHA256       string    `json:"ledger_boundary_entry_sha256"`
	LedgerSegments          []string  `json:"ledger_segments"`
	Stats                   Stats     `json:"stats"`
	EvaluatorTruthLeakCount int       `json:"evaluator_truth_leak_count"`
	LeakDefenses            []string  `json:"leak_defenses"`
	SentinelSelfTest        string    `json:"sentinel_self_test"`
	Leaks                   []Leak    `json:"leaks"`
	StructuralInvariants    string    `json:"structural_invariants"`
	TrainingContract        string    `json:"training_contract"`
	ProductionMutated       bool      `json:"production_mutated"`
}

// Result is what Build reports.
type Result struct {
	Published bool
	Dir       string
	Record    Record
}

// Build makes one snapshot. It refuses publication on any leak, any failed
// sentinel self-test, any sealed-evidence mismatch or any production
// mutation during the snapshot.
func Build(cfg Config) (Result, error) {
	now := time.Now().UTC()
	if cfg.Now != nil {
		now = cfg.Now().UTC()
	}
	a := cfg.Sealed.Authority
	l, err := productionrun.OpenLedger(filepath.Join(cfg.ProductionRoot, "ledger"), cfg.Mode)
	if err != nil {
		return Result{}, err
	}
	entries := l.Entries()
	st, err := productionrun.DeriveState(entries)
	if err != nil {
		return Result{}, err
	}
	through := st.LastClosed()
	// The production keeps running while a snapshot reads it; only the
	// closed, sealed slots up to the boundary are read, and those trees are
	// write-once -- they must be byte-identical before and after.
	sealedTrees := func() (string, error) { return closedDigest(cfg.ProductionRoot, through) }
	before, err := sealedTrees()
	if err != nil {
		return Result{}, err
	}
	// The boundary is the last GENERATION_CLOSED entry: the snapshot pins
	// it and never reads an in-flight slot.
	var boundary productionrun.Entry
	for _, e := range entries {
		if e.Kind == productionrun.KindClosed && e.Sequence == through {
			boundary = e
		}
	}
	line, _ := json.Marshal(boundary)
	rec := Record{Schema: Schema, SnapshotID: fmt.Sprintf("%s-%s", cfg.ID, production.ProductionID(through)), CampaignID: a.CampaignID,
		AuthoritySHA256: cfg.Sealed.SHA256, CreatedAt: now, ThroughSequence: through, LedgerSeq: boundary.Seq, LedgerEntrySHA256: sha256Hex(line),
		Leaks: []Leak{}, LeakDefenses: []string{DefenseAllowlist, DefenseTokenScan, DefenseVocabulary, DefenseStructure, DefenseTree, DefenseSentinel},
		TrainingContract: "train only from snapshots/<id>/brain (BrainView only) joined by episode_id to snapshots/<id>/labels; never from the live production root. " + a.Epoch.TrainingStratification}
	for s := int64(1); s <= l.Segment(); s++ {
		rec.LedgerSegments = append(rec.LedgerSegments, filepath.Base(productionrun.SegmentPath("", s)))
	}
	vocab := Vocabulary(a)
	if missed := SelfTest(vocab); len(missed) > 0 {
		rec.SentinelSelfTest = "FAILED: " + strings.Join(missed, "; ")

		return refuse(cfg, rec, "sentinel self-test failed")
	}
	rec.SentinelSelfTest = "PASSED"
	inv := StructuralInvariants{WindowSeconds: float64(a.Contracts.ObservationWindowSeconds), StepSeconds: 15, SchemaVersion: "arena.brainview.v1"}
	rec.StructuralInvariants = fmt.Sprintf("schema %s, window %.0f s in both modes, metric step %.0f s, metrics coverage = window", inv.SchemaVersion, inv.WindowSeconds, inv.StepSeconds)

	stats := Stats{ByOutcome: map[string]int{}, ProviderDistribution: map[string]int{}, RegimeDistribution: map[string]int{}, HealthyLoadProfiles: map[string]int{},
		FaultFamilyDistribution: map[string]int{}, ModeByLoadProfile: map[string]int{}, TelemetryDQFailures: map[string]int{}, RepeatedFailureSignatures: map[string]int{}}
	layout := production.Layout{Root: cfg.ProductionRoot}
	schedules := map[int64]production.Schedule{}
	var novelty []float64
	var brains []BrainRow
	var labels []LabelRow
	exports := map[string][]byte{}
	signature := map[string]int{}
	for e := int64(1); e <= int64(len(st.Epochs)); e++ {
		er := st.Epochs[e]
		sc, err := productionrun.ReadSchedule(layout, e, er.ScheduleSHA256)
		if err != nil {
			return Result{}, fmt.Errorf("snapshot: schedule E%04d: %w", e, err)
		}
		schedules[e] = sc
		for _, sl := range sc.Slots {
			if sl.Sequence > through {
				continue
			}
			if sl.Novelty != nil {
				novelty = append(novelty, sl.Novelty.NoveltyScore)
			}
			for _, r := range sl.RejectedBeforeSelected {
				if r.Verdict == production.NoveltyNearDuplicate || r.Verdict == production.NoveltyNormalizedDuplicate || r.Verdict == production.NoveltyExactDuplicate {
					stats.NearDuplicateRejections++
				}
			}
		}
	}
	for seq := int64(1); seq <= through; seq++ {
		g := st.Gen(seq)
		stats.ClosedSlots++
		c := g.Closing
		stats.ByOutcome[c.Outcome]++
		if c.Outcome != productionrun.OutcomeAccepted {
			continue
		}
		stats.Executed++
		epoch, _ := production.EpochOf(seq)
		sl, _ := schedules[epoch].SlotFor(seq)
		for _, r := range c.Reasons {
			if c.Fitness != string(factory.FitnessInclude) {
				stats.TelemetryDQFailures[r]++
			}
			if r == string(factory.DQNearDuplicateTopology) || r == string(factory.DQExactDuplicateNormTopology) {
				stats.NearDuplicateDQReasons++
			}
			key := r + "|" + string(sl.EpisodeMode) + "|" + sl.FaultFamily + "|" + sl.Regime
			signature[key]++
		}
		// Sealed evidence must be intact.
		id := production.ProductionID(seq)
		if err := verifySums(cfg.ProductionRoot, filepath.Join(layout.EpisodeDir(seq), "SHA256SUMS"), c.SumsSHA256); err != nil {
			return Result{}, fmt.Errorf("snapshot: %s sealed evidence: %w", id, err)
		}
		if c.Disposition != "TRAINABLE" || c.Fitness != string(factory.FitnessInclude) {
			continue
		}
		truth, truthRaw, err := experimenttruth.Read(filepath.Join(layout.PrivateDir(seq), "experiment-truth"), sl.EpisodeID)
		if err != nil {
			return Result{}, fmt.Errorf("snapshot: %s experiment truth: %w", id, err)
		}
		exp, err := brainexport.ReadBrainView(filepath.Join(layout.EpisodeDir(seq), "run", "archive"), sl.EpisodeID)
		if err != nil {
			rec.Leaks = append(rec.Leaks, Leak{EpisodeID: sl.EpisodeID, Defense: DefenseAllowlist, Detail: err.Error()})

			continue
		}
		rec.Leaks = append(rec.Leaks, ScanBrainView(sl.EpisodeID, exp.Raw, TruthTokens(truth), vocab)...)
		structure, err := brainexport.StructureOf(exp.Raw)
		if err != nil {
			return Result{}, err
		}
		rec.Leaks = append(rec.Leaks, CheckStructure(sl.EpisodeID, structure, inv)...)
		exports[exp.BrainViewSHA256] = exp.Raw
		brains = append(brains, BrainRow{EpisodeID: sl.EpisodeID, BrainViewSHA256: exp.BrainViewSHA256, StorePath: storeRel(exp.BrainViewSHA256), ArchiveSHA256: exp.ArchiveSHA256})
		labels = append(labels, LabelRow{EpisodeID: sl.EpisodeID, Sequence: seq, ProductionID: id, EpisodeMode: truth.EpisodeMode, FaultFamily: truth.FaultFamily,
			FaultTarget: truth.FaultTarget, FaultConfig: truth.FaultConfig, ExpectedExperimentalCondition: truth.ExpectedExperimentalCondition,
			InjectionTime: truth.InjectionTime, RecoveryStart: truth.RecoveryStart, RecoveryComplete: truth.RecoveryComplete, Regime: sl.Regime,
			LoadProfile: sl.LoadProfile, AsyncProvider: providerOf(sl), Disposition: c.Disposition, Fitness: c.Fitness,
			HarnessRecoveryRole: truth.HarnessRecoveryRole, BrainRemediationUnderTest: truth.BrainRemediationUnderTest, ExperimentTruthSHA256: sha256Hex(truthRaw)})
		stats.ProviderDistribution[providerOf(sl)]++
		stats.RegimeDistribution[sl.Regime]++
		stats.ModeByLoadProfile[string(truth.EpisodeMode)+"/"+sl.LoadProfile]++
		if truth.EpisodeMode == factory.EpisodeModeHealthy {
			stats.HealthyEligible++
			stats.HealthyLoadProfiles[sl.LoadProfile]++
		} else {
			stats.ControlledFaultEligible++
			stats.FaultFamilyDistribution[truth.FaultFamily]++
		}
	}
	for k, n := range signature {
		if n >= 2 {
			stats.RepeatedFailureSignatures[k] = n
		}
	}
	if len(novelty) > 0 {
		sort.Float64s(novelty)
		lo, md, hi := novelty[0], novelty[len(novelty)/2], novelty[len(novelty)-1]
		stats.NoveltyMin, stats.NoveltyMedian, stats.NoveltyMax = &lo, &md, &hi
	}
	rec.Stats = stats
	rec.EvaluatorTruthLeakCount = len(rec.Leaks)
	if rec.EvaluatorTruthLeakCount > 0 {
		return refuse(cfg, rec, fmt.Sprintf("EVALUATOR_TRUTH_LEAK_COUNT=%d", rec.EvaluatorTruthLeakCount))
	}

	// Stage, audit the brain tree, then publish by rename.
	final := filepath.Join(cfg.OutRoot, "snapshots", rec.SnapshotID)
	if _, err := os.Stat(final); err == nil {
		return Result{}, fmt.Errorf("snapshot: %s already exists (snapshots are immutable)", final)
	}
	stage := final + ".staging"
	if err := os.MkdirAll(filepath.Join(stage, "brain"), 0o700); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Join(stage, "labels"), 0o700); err != nil {
		return Result{}, err
	}
	for sha, raw := range exports {
		if err := writeStore(cfg.OutRoot, sha, raw); err != nil {
			return Result{}, err
		}
	}
	if err := writeJSONL(filepath.Join(stage, "brain", "INDEX.jsonl"), brains); err != nil {
		return Result{}, err
	}
	if err := writeJSONL(filepath.Join(stage, "labels", "LABELS.jsonl"), labels); err != nil {
		return Result{}, err
	}
	// Brain-tree audit: brain/ holds only the index, and the index names no
	// evaluator token.
	if leaks := auditBrainTree(filepath.Join(stage, "brain"), vocab); len(leaks) > 0 {
		rec.Leaks = append(rec.Leaks, leaks...)
		rec.EvaluatorTruthLeakCount = len(rec.Leaks)

		return refuse(cfg, rec, "brain tree audit")
	}
	after, err := sealedTrees()
	if err != nil {
		return Result{}, err
	}
	rec.ProductionMutated = before != after
	if rec.ProductionMutated {
		return refuse(cfg, rec, "a closed, sealed slot tree changed while the snapshot read it")
	}
	raw, _ := json.MarshalIndent(rec, "", "  ")
	if err := os.WriteFile(filepath.Join(stage, "SNAPSHOT.json"), append(raw, '\n'), 0o444); err != nil {
		return Result{}, err
	}
	if err := writeSums(stage); err != nil {
		return Result{}, err
	}
	if err := readOnlyTree(stage); err != nil {
		return Result{}, err
	}
	if err := os.Rename(stage, final); err != nil {
		return Result{}, err
	}

	return Result{Published: true, Dir: final, Record: rec}, nil
}

func providerOf(sl production.Slot) string {
	if sl.AsyncProvider == "" {
		return "none"
	}

	return sl.AsyncProvider
}

// storeRel is a store file's path relative to snapshots/<id>/brain/.
func storeRel(sha string) string {
	return filepath.Join("..", "..", "..", "brain-store", sha+".brainview.json.zst")
}

// writeStore writes one BrainView into the content-addressed store once
// (deterministic single-threaded zstd).
func writeStore(outRoot, sha string, raw []byte) error {
	dir := filepath.Join(outRoot, "brain-store")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, sha+".brainview.json.zst")
	if _, err := os.Stat(path); err == nil {
		stored, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		decoded, err := dec.DecodeAll(stored, nil)
		dec.Close()
		if err != nil || sha256Hex(decoded) != sha || !bytes.Equal(decoded, raw) {
			return fmt.Errorf("%w: existing brain store object %s has invalid contents", ErrRefused, sha)
		}
		return brainexport.CheckAllowlisted(decoded)
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return err
	}
	comp := enc.EncodeAll(raw, nil)
	_ = enc.Close()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, comp, 0o444); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}

func writeJSONL[T any](path string, rows []T) error {
	var buf bytes.Buffer
	for _, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(append(line, '\n'))
	}

	return os.WriteFile(path, buf.Bytes(), 0o444)
}

func auditBrainTree(dir string, vocab []string) []Leak {
	var leaks []Leak
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() != "INDEX.jsonl" {
			leaks = append(leaks, Leak{Defense: DefenseTree, Detail: "unexpected file in brain/: " + d.Name()})

			return nil
		}
		raw, _ := os.ReadFile(p)
		for _, v := range vocab {
			if bytes.Contains(raw, []byte(v)) {
				leaks = append(leaks, Leak{Defense: DefenseTree, Detail: "brain index names " + v})
			}
		}
		for _, k := range []string{"episode_mode", "fault", "regime", "load_profile", "provider", "disposition", "fitness"} {
			if bytes.Contains(raw, []byte(`"`+k)) {
				leaks = append(leaks, Leak{Defense: DefenseTree, Detail: "brain index carries label key " + k})
			}
		}

		return nil
	})

	return leaks
}

func refuse(cfg Config, rec Record, why string) (Result, error) {
	dir := filepath.Join(cfg.OutRoot, "refused")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		raw, _ := json.MarshalIndent(rec, "", "  ")
		_ = os.WriteFile(filepath.Join(dir, "REFUSED-"+rec.SnapshotID+"-"+rec.CreatedAt.Format("20060102T150405Z")+".json"), append(raw, '\n'), 0o444)
	}

	return Result{Record: rec}, fmt.Errorf("%w: %s", ErrRefused, why)
}

// verifySums checks a sealed SHA256SUMS (its own digest pinned by the
// ledger) and every file it lists.
func verifySums(root, path, want string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if sha256Hex(raw) != want {
		return fmt.Errorf("SHA256SUMS digest is not the ledger's")
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), "  ", 2)
		if len(f) != 2 {
			return fmt.Errorf("malformed line")
		}
		b, err := os.ReadFile(filepath.Join(root, f[1]))
		if err != nil || sha256Hex(b) != f[0] {
			return fmt.Errorf("%s does not match its sealed digest", f[1])
		}
	}

	return sc.Err()
}

func writeSums(dir string) error {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		lines = append(lines, sha256Hex(raw)+"  "+rel)

		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(lines)

	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o444)
}

func readOnlyTree(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0o555)
		}

		return os.Chmod(p, 0o444)
	})
}

// closedDigest is a read-only digest (paths, sizes, contents) of the
// closed slots' episode and evaluator-private trees through seq.
func closedDigest(root string, through int64) (string, error) {
	l := production.Layout{Root: root}
	var b strings.Builder
	for seq := int64(1); seq <= through; seq++ {
		for _, dir := range []string{l.EpisodeDir(seq), l.PrivateDir(seq)} {
			err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				if err != nil || d.IsDir() {
					return err
				}
				raw, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				fmt.Fprintf(&b, "%s|%s\n", p, sha256Hex(raw))

				return nil
			})
			if err != nil {
				return "", err
			}
		}
	}

	return sha256Hex([]byte(b.String())), nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}
