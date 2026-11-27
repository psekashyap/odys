package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/psekashyap/odys/arena/internal/remediation"
	"io"
	"os"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/liveenv"
)

// EnvDatasetDir names the directory the per-episode dataset manifests are
// written to. It is label-side: it never shares a directory with a feature
// artifact.
const EnvDatasetDir = "ARENA_DATASET_DIR"

// EnvProviderOperator is the operator's explicit opt-in for provider
// qualification (Kafka, RabbitMQ, MinIO). Its value names the operator; an
// empty value is no consent.
const EnvProviderOperator = "ARENA_PROVIDER_QUALIFY_OPERATOR"

// selectable reports whether id may be named in a Gate-B scenario: F1-F6 or
// a provider actuator. Naming is not admission: EPISODE_PLAN still admits
// QUALIFIED only, so a provider actuator without a receipt is refused before
// anything runs.
func selectable(id string) bool {
	return provisional(id) || actuator.IsProviderActuator(id)
}

// label is the label-side identity of a run: never Brain-visible.
type label struct {
	catalogueID      string
	catalogueVersion int
	// catalogueVariant is a parameterized family's variant.
	catalogueVariant string
	healthy          bool
	requiredSignals  []episodeharness.SignalRequirement
	// requiredLoadRPS is the tier an under-load variant must realize.
	requiredLoadRPS int
}

// runScenario is Gate B for one catalogue scenario:
//
//	arena-gate scenario <S-ID> <receipt-dir> <episode-id> <episode-seed>
//
// The catalogue entry picks the reference shape, the one actuator, the
// traffic tier and the required signals; the operator's episode configuration
// supplies only the actuator's real target. Execution is identical to run.
func runScenario(args []string, stdout, stderr io.Writer, d deps) int {
	// A parameterized family is named <S-FAMILY>/<VARIANT>.
	family, variantID, _ := strings.Cut(args[0], "/")
	entry, ok := episodeharness.LookupCatalogue(episodeharness.CatalogueID(family))
	if !ok {
		fmt.Fprintf(stderr, "arena-gate: unknown catalogue scenario %q\n", args[0])

		return exitUsage
	}
	receiptDir := args[1]
	seed, episodeID, code := runIdentity(args[2], args[3], stderr, d)
	if code != exitOK {
		return code
	}
	r, store, build, code := setup(receiptDir, stderr, d)
	if code != exitOK {
		return code
	}
	defer r.Close()

	if entry.Family() {
		v, ok := entry.Variant(variantID)
		if !ok {
			fmt.Fprintf(stderr, "arena-gate: scenario %s needs a variant (<family>/<variant>)\n", entry.ID)

			return exitUsage
		}
		bindings := make([]episodeharness.FaultChoice, 0, len(v.Actuators))
		for _, id := range v.Actuators {
			target, params, err := r.Config().EpisodeBinding(id)
			if err != nil {
				fmt.Fprintf(stderr, "arena-gate: scenario %s/%s: %v\n", entry.ID, v.ID, err)

				return exitUsage
			}
			bindings = append(bindings, episodeharness.FaultChoice{FaultID: id, Target: target, Params: params})
		}
		scenario, v, err := entry.BuildVariant(v.ID, bindings)
		if err != nil {
			fmt.Fprintf(stderr, "arena-gate: scenario %s/%s: %v\n", entry.ID, v.ID, err)

			return exitUsage
		}
		return execute(scenario, variantLabel(entry, v), r, store, build, episodeID, seed, stdout, stderr, d, nil)
	}

	var choice episodeharness.FaultChoice
	if !entry.Healthy() {
		target, params, err := r.Config().EpisodeBinding(entry.Actuator)
		if err != nil {
			fmt.Fprintf(stderr, "arena-gate: scenario %s: %v\n", entry.ID, err)

			return exitUsage
		}
		choice = episodeharness.FaultChoice{FaultID: entry.Actuator, Target: target, Params: params}
	}
	scenario, err := entry.Build(choice)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: scenario %s: %v\n", entry.ID, err)

		return exitUsage
	}

	return execute(scenario, entryLabel(entry), r, store, build, episodeID, seed, stdout, stderr, d, nil)
}

// entryLabel is the label-side identity of a single catalogue entry. An
// entry at the load tier claims an under-load condition, so its realized
// rate is required (LOAD_NOT_REALIZED otherwise).
func entryLabel(entry episodeharness.CatalogueEntry) label {
	return label{
		catalogueID: string(entry.ID), catalogueVersion: episodeharness.CatalogueVersion,
		healthy: entry.Healthy(), requiredSignals: entry.RequiredSignals,
		requiredLoadRPS: entry.RequiredLoadRPS(),
	}
}

// variantLabel is the label-side identity of one family variant.
func variantLabel(entry episodeharness.CatalogueEntry, v episodeharness.CatalogueVariant) label {
	return label{
		catalogueID: string(entry.ID), catalogueVersion: episodeharness.CatalogueVersion,
		catalogueVariant: v.ID, requiredSignals: v.RequiredSignals,
		requiredLoadRPS: v.RequiredLoadRPS(),
	}
}

// admission is everything the dataset decision is assembled from.
type admission struct {
	factory      bool // a FACTORY episode: never TRAINABLE (dataset.ReasonFactoryNotQualified)
	label        label
	scenario     episodeharness.Scenario
	result       episodeharness.Result
	runErr       error
	archive      *episodestore.LocalStore
	cleanupState string
	build        qualification.BuildIdentity
	cfg          live.Config
	cluster      string
	seed         int64
	configSHA256 string
	episodeID    string
	attemptStart time.Time
	attemptEnd   time.Time
	// phases is the adaptive-phase policy the run used.
	phases episodeharness.PhasePolicy
	// notes are operator diagnostics the run itself produced: traffic
	// throttling (DBLV-004) and trace-capture failure causes (DBLV-002).
	notes []string
	// gate is the run-level pre-injection gate record (nil without one).
	gate *dataset.PreInjectionGate
}

// admit decides TRAINABLE / NOT_TRAINABLE for one finished run and records
// the manifest. It never deletes or rewrites the run's archive.
func admit(a admission, dir string, stdout, stderr io.Writer) int {
	_, code := admitRecorded(a, dir, stdout, stderr)

	return code
}

// admitRecorded is admit, also returning the written manifest's path: the
// scientific verdict's one record, which the Factory-v4 DQ layer reads and
// never writes.
func admitRecorded(a admission, dir string, stdout, stderr io.Writer) (string, int) {
	ev, m := assemble(a)
	m.Decision = dataset.Decide(ev)
	path, err := dataset.Write(dir, m)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: dataset manifest: %v\n", err)

		return "", exitFailed
	}
	reasons := make([]string, 0, len(m.Decision.Reasons))
	for _, r := range m.Decision.Reasons {
		reasons = append(reasons, string(r))
	}
	fmt.Fprintf(stdout, "dataset\t%s\treasons=%s\trecovery_class=%s\tmanifest=%s\n",
		m.Decision.Disposition, strings.Join(reasons, ","), m.Decision.RecoveryClass, path)

	return path, exitOK
}

func assemble(a admission) (dataset.Evidence, dataset.Manifest) {
	res := a.result
	ev := dataset.Evidence{
		FactoryEpisode:        a.factory,
		Healthy:               a.label.healthy,
		EpisodeState:          string(res.State),
		Validity:              string(res.Verdict.Validity),
		RunFailed:             a.runErr != nil,
		BaselineFailed:        errors.Is(a.runErr, liveenv.ErrBaselineAdmission),
		TelemetryFailed:       errors.Is(a.runErr, episodeharness.ErrRequiredTelemetry),
		BaselineObservedRPS:   res.Traffic.ObservedBaselineRPS,
		EffectiveRPS:          res.Traffic.EffectiveRPS,
		EffectiveMilliRPS:     res.Traffic.EffectiveMilliRPS,
		RequiredLoadRPS:       a.label.requiredLoadRPS,
		ObservationStart:      nanos(res.Window.Start),
		ObservationEnd:        nanos(res.Window.End),
		ForeignJournalRecords: len(res.ForeignJournalRecords),
		ArchiveFinalized:      res.Finalized(),
	}
	// A destroyed world with no envelope is a completed cleanup of an
	// unsealed run; the manifest keeps the honest state name.
	if a.cleanupState == string(episode.EnvelopeComplete) || a.cleanupState == cleanupDestroyedNoEnvelope {
		ev.CleanupState = dataset.CleanupStateComplete
	} else {
		ev.CleanupState = a.cleanupState
	}
	var diags []string
	if a.runErr != nil {
		diags = append(diags, "run: "+a.runErr.Error())
	}
	if tier := a.label.requiredLoadRPS; tier > 0 {
		diags = append(diags, fmt.Sprintf("load tier %d rps: effective %d rps, measured %.2f rps (%s, min fraction %.2f)",
			tier, res.Traffic.EffectiveRPS, res.Traffic.ObservedBaselineRPS, dataset.LoadRealizationPolicy, dataset.MinRealizedLoadFraction))
	}
	for _, f := range res.Faults {
		ff := dataset.FaultFacts{
			Actuation: string(f.Outcome.Actuation), Effect: string(f.Outcome.Effect), Recovery: string(f.Outcome.Recovery),
			AppliedAt: nanos(f.AppliedAt), RemovedAt: nanos(f.RemovedAt),
			Expected: expectedEffect(a.scenario, f.FaultID),
		}
		if r := f.Remediation; r != nil && (r.Outcome == remediation.OutcomeSucceeded || r.Outcome == remediation.OutcomeFailed) {
			ff.Intervened = true
		}
		for _, s := range f.Steps {
			if s.Status == dataset.StepTargetReplaced {
				ff.TargetReplaced = true
			}
		}
		ev.Faults = append(ev.Faults, ff)
	}

	m := dataset.Manifest{
		Schema: dataset.ManifestSchema, EpisodeID: res.EpisodeID,
		CatalogueID: a.label.catalogueID, CatalogueVersion: a.label.catalogueVersion,
		CatalogueVariant: a.label.catalogueVariant,
		ScenarioShape:    string(a.scenario.ID), ScenarioVersion: a.scenario.Version, ScenarioDigest: res.ScenarioDigest,
		EpisodeSeed: a.seed, WindowStart: res.Window.Start.UTC(), WindowEnd: res.Window.End.UTC(),
		Provenance: dataset.Provenance{
			SourceRevision: a.build.VCSRevision, SourceModified: a.build.VCSModified,
			GateSHA256: a.build.ExecutableSHA256, GoVersion: a.build.GoVersion,
			ClusterUID: a.cluster, ConfigSHA256: a.configSHA256,
		},
		ArchiveSHA256: res.Archive.ArchiveSHA256, ArchiveComplete: res.Finalized(),
		EpisodeState: string(res.State), CleanupState: a.cleanupState,
		Phases: phaseManifestForAdmission(
			res.Phases, a.phases, a.attemptStart, a.attemptEnd,
		),
	}
	// V2: the run's FACTORY_AUTO_REMEDIATION record (nil without a mode).
	m.Remediation = res.Remediation
	// Path A: the run-level pre-injection gate (nil without one).
	m.PreInjectionGate = a.gate
	// V2 experiment options: the onset jitter actually used (v8 only).
	if m.Phases != nil && a.scenario.Version == episodeharness.ExperimentVersion {
		shift := int64(res.OnsetShift)
		m.Phases.OnsetShiftNS = &shift
		// The live discovery lag of every recovery (v8 only).
		for i := range m.Phases.Faults {
			if i < len(res.Phases.Faults) && m.Phases.Faults[i].Recovery != nil && res.Phases.Faults[i].Recovery != nil {
				lag := res.Phases.Faults[i].Recovery.RecoveryEntryLagS
				m.Phases.Faults[i].Recovery.RecoveryEntryLagS = &lag
			}
		}
	}
	if m.EpisodeID == "" {
		m.EpisodeID = a.episodeID
	}
	if m.EpisodeID == "" {
		m.EpisodeID = "unidentified"
	}
	if w := a.cfg.Episode; w != nil {
		m.Provenance.RuntimeImage = w.World.ArenaImageRepository
		m.Provenance.RuntimeImageDigest = w.World.ArenaImageDigest
		m.Provenance.WorldSeed = w.World.Seed
		m.Provenance.WorldProfile = w.World.ProfileName
		m.Provenance.GeneratorSHA = w.World.GeneratorSHA
	}

	if res.Finalized() {
		extra := []string{a.label.catalogueID}
		if bare := string(a.scenario.ID); strings.HasPrefix(a.label.catalogueID, bare+"/v") {
			// A versioned factory-run label (E3/v10, E4/v11): the bare
			// scenario ID stays a forbidden BrainView token, as for v4.
			extra = append(extra, bare)
		}
		brainJSON, leaked, err := episodeharness.ArchivedViews(a.archive, a.scenario, res, extra...)
		if err != nil {
			diags = append(diags, "archive: "+err.Error())
		} else {
			ev.ArchiveReadable = true
			ev.TruthPresent = !res.TruthSeal.IsZero()
			m.TruthSeal = res.TruthSeal.String()
			sum := sha256.Sum256(brainJSON)
			m.BrainViewSHA256 = hex.EncodeToString(sum[:])
			ev.LeakedTokens = leaked
			if keys, kerr := dataset.ForbiddenKeys(brainJSON); kerr != nil {
				diags = append(diags, "brainview keys: "+kerr.Error())
			} else {
				ev.LeakedTokens = append(ev.LeakedTokens, keys...)
			}
			facts := dataset.InspectBrainView(brainJSON, planePolicy(a.scenario), requiredSignals(a))
			ev.BrainViewValid, ev.RequiredPlanesComplete, ev.RequiredSignals = facts.Valid, facts.PlanesComplete, facts.Signals
			if verr := episodeharness.Verify(a.archive, a.scenario, res); verr != nil {
				ev.ExpectationErrors = append(ev.ExpectationErrors, verr.Error())
				diags = append(diags, "verify: "+verr.Error())
			}
			for _, l := range ev.LeakedTokens {
				diags = append(diags, "brainview leak: "+l)
			}
			for _, s := range ev.RequiredSignals {
				diags = append(diags, fmt.Sprintf("signal %s present=%v known=%v", s.Name, s.Present, s.Known))
			}
			diags = append(diags, brainView5sDigest(a, res, extra, &m)...)
		}
	}
	m.Diagnostics = append(diags, a.notes...)

	return ev, m
}

// planePolicy is the scenario's runtime telemetry policy as admission reads
// the archived BrainView: the same required planes, the same snapshot rule
// for the Kubernetes plane (F1-08) and the same edge tolerance as the
// required-signal coverage bound (F1-04).
func planePolicy(sc episodeharness.Scenario) dataset.PlanePolicy {
	out := dataset.PlanePolicy{
		Required:       make([]string, 0, len(sc.Telemetry.Required)),
		SnapshotMaxAge: sc.Telemetry.SnapshotMaxAge,
		SignalMaxGap:   sc.Telemetry.EdgeTolerance,
	}
	for _, p := range sc.Telemetry.Required {
		out.Required = append(out.Required, string(p))
	}

	return out
}

// requiredSignals narrows each catalogue requirement to the fault's real
// target where the requirement is target-scoped.
func requiredSignals(a admission) []dataset.RequiredSignal {
	out := make([]dataset.RequiredSignal, 0, len(a.label.requiredSignals))
	for _, r := range a.label.requiredSignals {
		rs := dataset.RequiredSignal{Name: r.Name}
		if r.Scope == episodeharness.ScopeTarget && len(a.scenario.Faults) > 0 {
			rs.Service = a.scenario.Faults[0].Target.Service
			if slot := a.scenario.Faults[0].Target.Slot; strings.HasPrefix(slot, "q") || strings.HasPrefix(slot, "d") {
				rs.Slot = slot
			}
		}
		out = append(out, rs)
	}

	return out
}

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixNano()
}

// configDigest is the SHA-256 of the operator's targets file, the run's
// execution configuration.
func configDigest(getenv func(string) string) string {
	path := getenv(live.EnvTargets)
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}

// corpus lists the training corpus: exactly the manifests that validate,
// say TRAINABLE and whose referenced evidence bundle verifies against the
// episode archive (ARENA_EPISODE_ARCHIVE_DIR). Everything else is listed as
// excluded with its reasons.
//
//	arena-gate corpus <dataset-dir>
func corpus(dir, archiveDir string, stdout, stderr io.Writer) int {
	if archiveDir == "" {
		fmt.Fprintf(stderr, "arena-gate: not_configured: set %s so the corpus can verify every referenced archive\n", live.EnvEpisodeArchive)

		return exitUsage
	}
	if info, err := os.Stat(archiveDir); err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "arena-gate: corpus: episode archive %s is not a directory\n", archiveDir)

		return exitFailed
	}
	archive, err := episodestore.NewLocalStore(archiveDir, nil)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: corpus: episode archive: %v\n", err)

		return exitFailed
	}
	trainable, excluded, err := dataset.Corpus(dir, bundleVerifier(archive))
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: corpus: %v\n", err)

		return exitFailed
	}
	for _, e := range trainable {
		m := e.Manifest
		fmt.Fprintf(stdout, "trainable\t%s\t%s\t%s\tbrainview=%s\ttruth_seal=%s\n",
			m.EpisodeID, m.CatalogueID, m.Decision.RecoveryClass, m.BrainViewSHA256, m.TruthSeal)
	}
	for _, e := range excluded {
		if e.Err != nil {
			fmt.Fprintf(stdout, "excluded\t%s\tunreadable\t%v\n", e.File, e.Err)

			continue
		}
		reasons := make([]string, 0, len(e.Manifest.Decision.Reasons))
		for _, r := range e.Manifest.Decision.Reasons {
			reasons = append(reasons, string(r))
		}
		fmt.Fprintf(stdout, "excluded\t%s\t%s\t%s\t%s\n", e.Manifest.EpisodeID, e.Manifest.CatalogueID,
			e.Manifest.Decision.Disposition, strings.Join(reasons, ","))
	}
	fmt.Fprintf(stdout, "corpus\ttrainable=%d\texcluded=%d\n", len(trainable), len(excluded))

	return exitOK
}

// bundleVerifier verifies a TRAINABLE manifest's referenced evidence bundle
// through the CP6 evaluator reader, which itself fails closed on a missing
// or unfinalized archive, a sidecar/marker/member digest mismatch, a
// non-canonical manifest, a truth that does not verify against its seal, or
// an archive bound to another episode. On top of that every identity the
// manifest promises must equal the archive's own (F1-06):
//
//   - the archive SHA-256;
//   - the SHA-256 of the archived BrainView entry;
//   - the truth seal, and the sealed truth's episode (linkage);
//   - the phase-policy digest, recomputed from the recorded policy.
func bundleVerifier(store *episodestore.LocalStore) dataset.BundleVerifier {
	return func(m dataset.Manifest) error {
		ev, err := store.OpenEvaluator(m.EpisodeID)
		if err != nil {
			return fmt.Errorf("archive of %s: %w", m.EpisodeID, err)
		}
		if ev.ArchiveSHA256() != m.ArchiveSHA256 {
			return fmt.Errorf("archive sha256 %s, manifest names %s", ev.ArchiveSHA256(), m.ArchiveSHA256)
		}
		sum := sha256.Sum256(ev.BrainViewJSON())
		if got := hex.EncodeToString(sum[:]); got != m.BrainViewSHA256 {
			return fmt.Errorf("brainview sha256 %s, manifest names %s", got, m.BrainViewSHA256)
		}
		if got := ev.TruthSeal().String(); got != m.TruthSeal {
			return fmt.Errorf("truth seal %s, manifest names %s", got, m.TruthSeal)
		}
		if ev.Truth().Truth().EpisodeID != m.EpisodeID || ev.Meta().EpisodeID != m.EpisodeID {
			return fmt.Errorf("archive evidence is bound to another episode")
		}
		if m.Phases == nil {
			return errors.New("no phase-policy record")
		}
		if got := phasePolicyOf(*m.Phases).Digest(); got != m.Phases.PolicyDigest {
			return fmt.Errorf("phase-policy digest %s, manifest names %s", got, m.Phases.PolicyDigest)
		}
		// DUAL-CADENCE CANDIDATE: a BRAIN_5S view the manifest names is the
		// archive's (a withheld one is in the archive but never named), and
		// the record's Brain-plane status agrees with what it names.
		if err := brainView5sRecordConsistent(m); err != nil {
			return err
		}
		if m.BrainView5sSHA256 != "" {
			// R2 M2: the record-holding reader; it fails closed on any
			// status, archive or digest mismatch.
			if _, err := ev.AuthorizedBrainView5sJSON(m.BrainView5sStatus, m.ArchiveSHA256, m.BrainView5sSHA256); err != nil {
				return fmt.Errorf("brainview-5s: %w", err)
			}
		}
		// R1 (Day 9 A4): the manifest's TRAINABLE is never taken as proof
		// that the archived planes are complete; corpus admission re-reads
		// the verified BrainView itself.
		if err := corpusPlanesComplete(ev.BrainViewJSON()); err != nil {
			return err
		}

		return nil
	}
}

// errCorpusPlanes reports an archived BrainView whose planes do not meet
// the corpus contract.
var errCorpusPlanes = errors.New("archived BrainView planes are not corpus-complete")

// corpusPlanesComplete is the corpus-admission plane re-check (R1). A
// TRAINABLE manifest enters the corpus only when its archived BrainView,
// read back from the verified archive, satisfies the Gate-B telemetry
// contract every built-in scenario uses (episodeharness.GateBTelemetry):
//
//   - the view decodes strictly and passes brainview Validate (a COMPLETE
//     flag whose coverage is not the window, or a MISSING plane carrying
//     data, is a contradiction and refuses);
//   - logs, metrics and traces are COMPLETE (never MISSING or INCOMPLETE);
//   - each of them is non-empty: a COMPLETE continuous plane with zero
//     records in an episode that carried traffic is a self-contradiction
//     (the same rule the external validator applies to the archived logs
//     and metrics planes and to trace records), so it refuses;
//   - the Kubernetes snapshot plane meets the snapshot rule (F1-08).
//
// The corpus contract is fixed, not taken from the manifest: a manifest
// cannot lower the bar it is judged by. A scenario built under a reduced
// telemetry policy is therefore never corpus-admissible.
func corpusPlanesComplete(raw []byte) error {
	tp := episodeharness.GateBTelemetry()
	policy := dataset.PlanePolicy{SnapshotMaxAge: tp.SnapshotMaxAge, SignalMaxGap: tp.EdgeTolerance}
	for _, p := range tp.Required {
		policy.Required = append(policy.Required, string(p))
	}
	facts := dataset.InspectBrainView(raw, policy, nil)
	if !facts.Valid {
		return fmt.Errorf("%w: the BrainView does not decode or validate", errCorpusPlanes)
	}
	if !facts.PlanesComplete {
		return fmt.Errorf("%w: a required plane is not COMPLETE (or the Kubernetes snapshot is not adequate)", errCorpusPlanes)
	}
	var v brainview.BrainView
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("%w: %v", errCorpusPlanes, err)
	}
	for plane, n := range map[string]int{"logs": len(v.Logs), "metrics": len(v.Metrics), "traces": len(v.Traces)} {
		if n == 0 {
			return fmt.Errorf("%w: %s plane is COMPLETE with zero records", errCorpusPlanes, plane)
		}
	}

	return nil
}

// phasePolicyOf is the runner policy a manifest's phase record describes.
func phasePolicyOf(ph dataset.Phases) episodeharness.PhasePolicy {
	p := ph.Policy

	return episodeharness.PhasePolicy{
		Version:               ph.PolicyVersion,
		BaselineConsecutive:   p.BaselineConsecutive,
		BaselinePoll:          time.Duration(p.BaselinePollNS),
		BaselineTimeout:       time.Duration(p.BaselineTimeoutNS),
		HealthyMinObservation: time.Duration(p.HealthyMinObservationNS),
		EffectMinEvidence:     time.Duration(p.EffectMinEvidenceNS),
		EffectConsecutive:     p.EffectConsecutive,
		EffectPoll:            time.Duration(p.EffectPollNS),
		RecoveryMinEvidence:   time.Duration(p.RecoveryMinEvidenceNS),
		RecoveryConsecutive:   p.RecoveryConsecutive,
		RecoveryPoll:          time.Duration(p.RecoveryPollNS),
	}
}

// phaseManifestForAdmission records only a real terminal attempt interval
// when a policy-bearing run failed before scientific phases began.
func phaseManifestForAdmission(
	r episodeharness.PhaseReport,
	p episodeharness.PhasePolicy,
	attemptStart, attemptEnd time.Time,
) *dataset.Phases {
	out := phaseManifest(r, p)
	if out == nil || !out.EpisodeStart.IsZero() {
		return out
	}
	if attemptStart.IsZero() || attemptEnd.IsZero() ||
		attemptEnd.Before(attemptStart) {
		return out
	}

	start := attemptStart.UTC()
	end := attemptEnd.UTC()

	out.EpisodeStart = start
	out.EpisodeEnd = end
	out.EpisodeDurationNS = int64(end.Sub(start))

	return out
}

// phaseManifest converts the run's adaptive-phase record into the manifest's
// label-side reproducibility block. It is nil when the run recorded no
// policy (it never started).
func phaseManifest(r episodeharness.PhaseReport, p episodeharness.PhasePolicy) *dataset.Phases {
	if r.PolicyDigest == "" {
		return nil
	}
	if p == (episodeharness.PhasePolicy{}) {
		p = episodeharness.DefaultPhasePolicy
	}
	out := &dataset.Phases{
		PolicyVersion: r.PolicyVersion,
		PolicyDigest:  r.PolicyDigest,
		Policy: dataset.PhasePolicy{
			BaselineConsecutive: p.BaselineConsecutive, BaselinePollNS: int64(p.BaselinePoll),
			BaselineTimeoutNS: int64(p.BaselineTimeout), HealthyMinObservationNS: int64(p.HealthyMinObservation),
			EffectMinEvidenceNS: int64(p.EffectMinEvidence), EffectConsecutive: p.EffectConsecutive,
			EffectPollNS: int64(p.EffectPoll), RecoveryMinEvidenceNS: int64(p.RecoveryMinEvidence),
			RecoveryConsecutive: p.RecoveryConsecutive, RecoveryPollNS: int64(p.RecoveryPoll),
		},
		Baseline:    phaseRecord(r.Baseline),
		Observation: phaseRecord(r.Observation),
	}
	if r.Baseline != nil {
		out.EpisodeStart = r.Baseline.Start.UTC()
		out.EpisodeEnd = out.EpisodeStart
		if !r.Baseline.End.IsZero() {
			out.EpisodeEnd = r.Baseline.End.UTC()
		}
	}
	if r.Observation != nil && !r.Observation.End.IsZero() {
		out.EpisodeEnd = r.Observation.End.UTC()
	}
	out.EpisodeDurationNS = int64(out.EpisodeEnd.Sub(out.EpisodeStart))
	for _, f := range r.Faults {
		out.Faults = append(out.Faults, dataset.FaultPhases{
			FaultID: f.FaultID, AppliedAt: f.AppliedAt.UTC(), ClearedAt: f.ClearedAt.UTC(),
			Effect: phaseRecord(f.Effect), Recovery: phaseRecord(f.Recovery),
			// DEF-033: set only for a self-clearing CONTROLLER_RECONCILE
			// fault whose recovery starts at its effect phase's end.
			RecoveryAnchor: f.RecoveryAnchor, RecoveryMode: string(f.RecoveryMode), RecoveryTailNS: f.RecoveryTailNS,
			RecoveryConfirmation: confirmation(f.RecoveryConfirmation),
			DrainChecks:          drainChecks(f.DrainChecks), CompoundReads: compoundReads(f.CompoundReads),
			// E4 v11 effect member only (omitted otherwise).
			RecoveryDeferral: f.RecoveryDeferral,
		})
	}
	out.Compound, out.CompoundEdges = compoundRecord(r.Compound), compoundEdges(r.CompoundEdges)

	return out
}

// confirmation copies the harness's anchored confirmation record (C13).
func confirmation(c *episodeharness.RecoveryConfirmation) *dataset.RecoveryConfirmation {
	if c == nil {
		return nil
	}
	out := &dataset.RecoveryConfirmation{ConfirmationRead: confirmationRead(c.ConfirmationRead), AfterVerdictAt: c.AfterVerdictAt.UTC(),
		TargetClearedAt: c.TargetClearedAt.UTC(), Confirmed: c.Confirmed, TailAffected: c.TailAffected, InflightBound: c.InflightBound}
	if p := c.PreRemoval; p != nil {
		r := confirmationRead(*p)
		out.PreRemoval = &r
	}
	if d := c.TailDecision; d != nil {
		out.TailDecision = &dataset.TailDecision{PreCount: d.PreCount, PreFailures: d.PreFailures, PreWindowNS: d.PreWindowNS,
			FailureLowerP: d.FailureLowerP, TailExercised: d.TailExercised, BrokenCDF: d.BrokenCDF, RateLowerPerS: d.RateLowerPerS,
			InflightBound: d.InflightBound, Alpha: d.Alpha, MinPreCount: d.MinPreCount, Verdict: d.Verdict}
	}
	if a := c.Attribution; a != nil {
		r := confirmationRead(*a)
		out.Attribution = &r
	}

	return out
}

func confirmationRead(r episodeharness.ConfirmationRead) dataset.ConfirmationRead {
	return dataset.ConfirmationRead{WindowStart: r.WindowStart.UTC(), WindowEnd: r.WindowEnd.UTC(), Outcome: r.Outcome, NaturalEvidence: r.NaturalEvidence,
		TargetReplaced: r.TargetReplaced, Observations: r.Observations, Reason: r.Reason}
}

func phaseRecord(r *episodeharness.PhaseRecord) *dataset.PhaseRecord {
	if r == nil || r.StopReason == "" {
		return nil
	}

	return &dataset.PhaseRecord{
		Phase: r.Phase, Start: r.Start.UTC(), End: r.End.UTC(), DurationNS: r.DurationNS,
		StopReason: string(r.StopReason), Criterion: r.Criterion, Samples: r.Samples, Consecutive: r.Consecutive,
	}
}

// expectedEffect is the plan's expected effect for one fault.
func expectedEffect(sc episodeharness.Scenario, faultID string) string {
	for _, f := range sc.Plan.Faults {
		if f.FaultID == faultID {
			return string(f.Expected)
		}
	}

	return ""
}

// C14-COMPOUND (scenario_version 6): the harness's DC-1 records, copied
// field for field. All nil for every other scenario.

func drainChecks(in []episodeharness.DrainCheckRecord) []dataset.DrainCheck {
	if in == nil {
		return nil
	}
	out := make([]dataset.DrainCheck, 0, len(in))
	for _, d := range in {
		out = append(out, dataset.DrainCheck{At: d.At.UTC(), Deferred: d.Deferred, OtherFault: d.OtherFault, Drained: d.Drained, Error: d.Error})
	}

	return out
}

func compoundReads(in []episodeharness.CompoundRead) []dataset.CompoundRead {
	if in == nil {
		return nil
	}
	out := make([]dataset.CompoundRead, 0, len(in))
	for _, r := range in {
		out = append(out, dataset.CompoundRead{Window: r.Window, Start: r.Start.UTC(), End: r.End.UTC(), EffectOutcome: r.EffectOutcome,
			RecoveryOutcome: r.RecoveryOutcome, NaturalEvidence: r.NaturalEvidence, TargetReplaced: r.TargetReplaced, Observations: r.Observations, Reason: r.Reason})
	}

	return out
}

func compoundRecord(c *episodeharness.CompoundRecord) *dataset.CompoundRecord {
	if c == nil {
		return nil
	}
	slots := func(in []episodeharness.CallerSlot) []dataset.CallerSlot {
		out := make([]dataset.CallerSlot, 0, len(in))
		for _, s := range in {
			out = append(out, dataset.CallerSlot{Service: s.Service, Slot: s.Slot})
		}

		return out
	}
	p := c.Proof
	out := &dataset.CompoundRecord{ScenarioID: c.ScenarioID, OnsetShiftNS: c.OnsetShiftNS, DrainRule: c.DrainRule, MemberRule: c.MemberRule,
		Proof: dataset.CompoundProof{Rule: p.Rule, CallerX: p.CallerX, CalleeY: p.CalleeY, EdgeSlots: append([]string{}, p.EdgeSlots...),
			XCallers: slots(p.XCallers), YCallers: slots(p.YCallers), EntryServices: append([]string{}, p.EntryServices...), EntryBasis: p.EntryBasis},
		Windows: []dataset.CompoundWindow{}}
	for _, w := range c.Windows {
		out.Windows = append(out.Windows, dataset.CompoundWindow{Name: w.Name, Start: w.Start.UTC(), End: w.End.UTC(), Active: append([]string{}, w.Active...), Reason: w.Reason})
	}

	return out
}

func compoundEdges(in []episodeharness.EdgeRead) []dataset.EdgeRead {
	if in == nil {
		return nil
	}
	out := make([]dataset.EdgeRead, 0, len(in))
	for _, e := range in {
		r := dataset.EdgeRead{Window: e.Window, Start: e.Start.UTC(), End: e.End.UTC(), Reason: e.Reason}
		if e.Counts != nil {
			r.Counts = []dataset.CallSlotCount{}
			for _, n := range e.Counts {
				r.Counts = append(r.Counts, dataset.CallSlotCount{Service: n.Service, Slot: n.Slot, Exercised: n.Exercised, Failed: n.Failed})
			}
		}
		out = append(out, r)
	}

	return out
}
