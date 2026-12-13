package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/safefs"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// DQSidecarSchema identifies the post-episode data-quality sidecar.
const DQSidecarSchema = "arena.factory.dq_sidecar.v1"

// MinTelemetryCoveragePct is the least coverage an applicable expected
// signal may have before the episode needs review.
const MinTelemetryCoveragePct = 90.0

var (
	// ErrInvalidDQSidecar reports a sidecar or DQ input that is malformed.
	ErrInvalidDQSidecar = errors.New("factory: invalid DQ sidecar")
	// ErrScientificVerdictRewrite reports a sidecar whose recorded
	// scientific verdict differs from the authoritative admission decision.
	ErrScientificVerdictRewrite = errors.New("factory: DQ sidecar rewrote the scientific verdict")
	// ErrDQSidecarCollision reports an attempt to replace an existing,
	// different sidecar: a written sidecar is never mutated.
	ErrDQSidecarCollision = errors.New("factory: DQ sidecar identity collision")

	dqEpisodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// DatasetFitness is the DQ layer's dataset-fitness outcome. It is separate
// from, and never changes, the scientific verdict.
type DatasetFitness string

const (
	FitnessInclude DatasetFitness = "INCLUDE"
	FitnessReview  DatasetFitness = "REVIEW"
	FitnessExclude DatasetFitness = "EXCLUDE"
)

// DQReason names why an episode is not INCLUDE.
type DQReason string

// EXCLUDE reasons.
const (
	DQScientificallyNotTrainable   DQReason = "SCIENTIFICALLY_NOT_TRAINABLE"
	DQProvenanceMissing            DQReason = "PROVENANCE_MISSING"
	DQProvenanceInvalid            DQReason = "PROVENANCE_INVALID"
	DQHistoricalGenerationSemantic DQReason = "HISTORICAL_GENERATION_SEMANTICS"
	DQLoadRecordMissing            DQReason = "LOAD_PROFILE_RECORD_MISSING"
	DQTelemetryRecordMissing       DQReason = "TELEMETRY_COMPLETENESS_MISSING"
	DQTopologyRecordMissing        DQReason = "TOPOLOGY_DIVERSITY_MISSING"
)

// REVIEW reasons.
const (
	DQNotCampaignSample          DQReason = "NOT_CAMPAIGN_SAMPLE"
	DQLoadProfileNotQualified    DQReason = "LOAD_PROFILE_NOT_QUALIFIED"
	DQTelemetrySignalMissing     DQReason = "TELEMETRY_SIGNAL_MISSING"
	DQTelemetryCollectionFailed  DQReason = "TELEMETRY_COLLECTION_FAILED"
	DQTelemetryCoverageLow       DQReason = "TELEMETRY_COVERAGE_LOW"
	DQNearDuplicateTopology      DQReason = "NEAR_DUPLICATE_TOPOLOGY"
	DQExactDuplicateNormTopology DQReason = "DUPLICATE_NORMALIZED_TOPOLOGY"
	// DQResourceTelemetryMissing: the episode carries no CPU/memory record
	// at all; CPU and memory are required evidence (contract v2).
	DQResourceTelemetryMissing DQReason = "RESOURCE_TELEMETRY_MISSING"
)

var excludeReasons = map[DQReason]bool{
	DQScientificallyNotTrainable: true, DQProvenanceMissing: true, DQProvenanceInvalid: true,
	DQHistoricalGenerationSemantic: true, DQLoadRecordMissing: true, DQTelemetryRecordMissing: true,
	DQTopologyRecordMissing: true,
}

var reviewReasons = map[DQReason]bool{
	DQNotCampaignSample: true, DQLoadProfileNotQualified: true, DQTelemetrySignalMissing: true,
	DQTelemetryCollectionFailed: true, DQTelemetryCoverageLow: true, DQNearDuplicateTopology: true,
	DQExactDuplicateNormTopology: true, DQResourceTelemetryMissing: true,
}

// DQInput is everything the DQ layer reads about one episode. The
// scientific verdict is input only: it comes from dataset admission.
type DQInput struct {
	EpisodeID         string
	ScientificVerdict dataset.Disposition
	World             worldgen.WorldSpec
	Provenance        *ProvenanceV2
	Load              *LoadProfileRecord
	Telemetry         *TelemetryCompletenessReport
	// ResourceUsage is the world workloads' CPU/memory record; its signals
	// are part of Telemetry.
	ResourceUsage *ResourceUsageRecord
	Topology      *TopologyDiversity
	// ScientificManifestSHA256 binds the sidecar to the written dataset
	// manifest whose verdict it copies; the sidecar never owns the verdict.
	ScientificManifestSHA256 string
	// ReferenceSet records the topology corpus the novelty was assessed
	// against.
	ReferenceSet *ReferenceSetRecord
	// EvidenceNotes explain how observations were derived or why one is
	// absent. They never change any outcome.
	EvidenceNotes []string
	// ControlledFaultLoad is the controlled_fault_load_qualification v1
	// record of a CONTROLLED_FAULT episode (nil for HEALTHY): its outcome
	// replaces the whole-window load outcome, and Load is then the
	// pre-injection segment's record.
	ControlledFaultLoad *ControlledFaultLoadRecord
	// CompoundFaultLoad (compound episodes) is member B's record on member A's
	// pre-fault segment (nil otherwise); it can only add a reason.
	CompoundFaultLoad *ControlledFaultLoadRecord
}

// DQSidecar is the post-episode, evaluator-private data-quality record.
// ScientificVerdict is a verbatim copy of the admission decision, recorded
// so that any rewrite is detectable; DatasetFitness is the DQ outcome.
type DQSidecar struct {
	Schema                 string              `json:"schema"`
	DatasetQualityContract string              `json:"dataset_quality_contract"`
	EpisodeID              string              `json:"episode_id"`
	ScientificVerdict      dataset.Disposition `json:"scientific_verdict"`
	// ScientificManifestSHA256 is the SHA-256 of the dataset manifest the
	// verdict was copied from (empty only for offline evaluation).
	ScientificManifestSHA256 string                        `json:"scientific_manifest_sha256,omitempty"`
	GenerationConfigVersion  string                        `json:"generation_config_version"`
	Provenance               *ProvenanceV2                 `json:"provenance"`
	LoadProfile              *LoadProfileRecord            `json:"load_profile"`
	TelemetryCompleteness    *TelemetryCompletenessReport  `json:"telemetry_completeness"`
	TelemetrySummary         *TelemetryCompletenessSummary `json:"telemetry_summary"`
	ResourceUsage            *ResourceUsageRecord          `json:"resource_usage"`
	Topology                 *TopologyDiversity            `json:"topology"`
	TopologyReferenceSet     *ReferenceSetRecord           `json:"topology_reference_set,omitempty"`
	EvidenceNotes            []string                      `json:"evidence_notes,omitempty"`
	DatasetFitness           DatasetFitness                `json:"dataset_fitness"`
	FitnessReasons           []DQReason                    `json:"fitness_reasons"`
	// ControlledFaultLoad is present only for a CONTROLLED_FAULT episode.
	ControlledFaultLoad *ControlledFaultLoadRecord `json:"controlled_fault_load_qualification,omitempty"`
	// CompoundFaultLoad is present only for a compound episode.
	CompoundFaultLoad *ControlledFaultLoadRecord `json:"compound_fault_load,omitempty"`
}

// EvaluateDQ builds the DQ sidecar of one scientifically admitted episode.
// It never changes the scientific verdict: TRAINABLE stays TRAINABLE (its
// fitness may be REVIEW or EXCLUDE) and NOT_TRAINABLE stays NOT_TRAINABLE
// (its fitness is always EXCLUDE). Missing DQ evidence fails closed to
// EXCLUDE; an input that contradicts the world is an error.
func EvaluateDQ(in DQInput) (DQSidecar, error) {
	bad := func(format string, args ...any) (DQSidecar, error) {
		return DQSidecar{}, fmt.Errorf("%w: %s", ErrInvalidDQSidecar, fmt.Sprintf(format, args...))
	}
	if !dqEpisodeIDPattern.MatchString(in.EpisodeID) {
		return bad("episode id %q", in.EpisodeID)
	}
	if in.ScientificVerdict != dataset.Trainable && in.ScientificVerdict != dataset.NotTrainable {
		return bad("scientific verdict %q is not an admission decision", in.ScientificVerdict)
	}
	if in.ScientificManifestSHA256 != "" && !sha256Pattern.MatchString(in.ScientificManifestSHA256) {
		return bad("scientific manifest sha256 %q", in.ScientificManifestSHA256)
	}

	reasons := map[DQReason]bool{}
	add := func(r DQReason) { reasons[r] = true }

	if in.ScientificVerdict == dataset.NotTrainable {
		add(DQScientificallyNotTrainable)
	}
	if in.World.GenerationConfigVersion != GenerationConfigVersion || in.World.LoadProfile == nil {
		add(DQHistoricalGenerationSemantic)
	}

	s := DQSidecar{
		Schema:                   DQSidecarSchema,
		DatasetQualityContract:   DatasetQualityContract,
		EpisodeID:                in.EpisodeID,
		ScientificVerdict:        in.ScientificVerdict,
		ScientificManifestSHA256: in.ScientificManifestSHA256,
		GenerationConfigVersion:  in.World.GenerationConfigVersion,
		EvidenceNotes:            append([]string(nil), in.EvidenceNotes...),
	}
	if in.ReferenceSet != nil {
		r := *in.ReferenceSet
		s.TopologyReferenceSet = &r
	}

	switch {
	case in.Provenance == nil:
		add(DQProvenanceMissing)
	case in.Provenance.ValidateAgainst(in.World) != nil:
		add(DQProvenanceInvalid)
		p := *in.Provenance
		s.Provenance = &p
	default:
		p := *in.Provenance
		s.Provenance = &p
		if !p.IsCampaignSample() {
			add(DQNotCampaignSample)
		}
	}

	if in.Load == nil {
		add(DQLoadRecordMissing)
	} else {
		if err := in.Load.Validate(); err != nil {
			return bad("load profile record: %v", err)
		}
		if in.World.LoadProfile == nil || in.Load.Requested != *in.World.LoadProfile {
			return bad("load profile record does not request the world's own load profile")
		}
		l := *in.Load
		s.LoadProfile = &l
		if cf := in.ControlledFaultLoad; cf != nil {
			if err := cf.Validate(); err != nil {
				return bad("%v", err)
			}
			if cf.PreInjectionLoadQualified != l.LoadProfileQualified {
				return bad("controlled-fault record's pre-injection outcome %q is not the load record's %q", cf.PreInjectionLoadQualified, l.LoadProfileQualified)
			}
			c := *cf
			s.ControlledFaultLoad = &c
			if c.Verdict != LoadQualifiedYes {
				add(DQLoadProfileNotQualified)
			}
			if b := in.CompoundFaultLoad; b != nil {
				if err := b.Validate(); err != nil {
					return bad("compound: %v", err)
				}
				if b.PreInjectionLoadQualified != l.LoadProfileQualified || !b.SegmentEnd.Equal(c.SegmentEnd) || b.TargetService == c.TargetService {
					return bad("compound member-B record is not on member A's pre-fault segment")
				}
				x := *b
				s.CompoundFaultLoad = &x
				if x.Verdict != LoadQualifiedYes {
					add(DQLoadProfileNotQualified)
				}
			}
		} else if in.CompoundFaultLoad != nil {
			return bad("compound member-B record without member A's")
		} else if l.LoadProfileQualified != LoadQualifiedYes {
			add(DQLoadProfileNotQualified)
		}
	}

	if in.Telemetry == nil {
		add(DQTelemetryRecordMissing)
	} else {
		if err := in.Telemetry.Validate(); err != nil {
			return bad("telemetry completeness: %v", err)
		}
		t := *in.Telemetry
		sum := t.Summary()
		s.TelemetryCompleteness = &t
		s.TelemetrySummary = &sum
		if sum.Missing > 0 {
			add(DQTelemetrySignalMissing)
		}
		if sum.CollectionFailed > 0 {
			add(DQTelemetryCollectionFailed)
		}
		if sum.MinCoveragePct != nil && *sum.MinCoveragePct < MinTelemetryCoveragePct {
			add(DQTelemetryCoverageLow)
		}
	}

	if in.ResourceUsage == nil {
		add(DQResourceTelemetryMissing)
	} else {
		r := *in.ResourceUsage
		if err := r.Validate(); err != nil {
			return bad("%v", err)
		}
		if err := checkResourceRecordAgainst(r, in.World, in.Telemetry); err != nil {
			return bad("%v", err)
		}
		// Only the episode's own namespace can carry its CPU/memory.
		if ns, err := materialize.EpisodeNamespace(in.EpisodeID); err != nil || r.Namespace != ns {
			return bad("resource record of namespace %q is not episode %s's (%q)", r.Namespace, in.EpisodeID, ns)
		}
		if in.Load != nil {
			// A CONTROLLED_FAULT load record's pressures are the
			// pre-injection segment's, recorded beside it.
			cpu, mem := r.CPUPressure, r.MemoryPressure
			if cf := in.ControlledFaultLoad; cf != nil {
				cpu, mem = cf.PreInjectionCPUPressure, cf.PreInjectionMemoryPressure
			}
			for _, c := range []struct {
				name     string
				observed *float64
				record   EvidenceValue
			}{
				{"cpu", in.Load.Observed.ObservedCPUPressure, cpu},
				{"memory", in.Load.Observed.ObservedMemoryPressure, mem},
			} {
				if (c.observed != nil) != c.record.observed() || c.observed != nil && *c.observed != *c.record.Value {
					return bad("observed %s pressure %v contradicts the resource record (%s)", c.name, c.observed, c.record.State)
				}
			}
		}
		s.ResourceUsage = &r
	}

	if in.Topology == nil {
		add(DQTopologyRecordMissing)
	} else {
		fp, err := FingerprintTopology(in.World)
		if err != nil {
			return bad("fingerprint world: %v", err)
		}
		if fp.ExactTopologyFingerprint != in.Topology.ExactTopologyFingerprint ||
			fp.NormalizedTopologyFingerprint != in.Topology.NormalizedTopologyFingerprint {
			return bad("topology diversity record is not the world's own fingerprint")
		}
		t := *in.Topology
		s.Topology = &t
		if t.NearestExistingWorld != nil {
			if t.NearDuplicateScore >= 1 {
				add(DQExactDuplicateNormTopology)
			} else if t.NearDuplicateScore >= NearDuplicateThreshold {
				add(DQNearDuplicateTopology)
			}
		}
	}

	s.FitnessReasons = []DQReason{}
	for r := range reasons {
		s.FitnessReasons = append(s.FitnessReasons, r)
	}
	sort.Slice(s.FitnessReasons, func(i, j int) bool { return s.FitnessReasons[i] < s.FitnessReasons[j] })
	s.DatasetFitness = fitnessOf(s.FitnessReasons)

	if s.ScientificVerdict != in.ScientificVerdict {
		return bad("scientific verdict changed while building the sidecar")
	}

	return s, s.Validate()
}

func fitnessOf(reasons []DQReason) DatasetFitness {
	fitness := FitnessInclude
	for _, r := range reasons {
		if excludeReasons[r] {
			return FitnessExclude
		}
		if reviewReasons[r] {
			fitness = FitnessReview
		}
	}

	return fitness
}

// Validate checks the sidecar's internal consistency.
func (s DQSidecar) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidDQSidecar, fmt.Sprintf(format, args...))
	}
	if s.Schema != DQSidecarSchema || s.DatasetQualityContract != DatasetQualityContract {
		return bad("schema %q / contract %q", s.Schema, s.DatasetQualityContract)
	}
	if !dqEpisodeIDPattern.MatchString(s.EpisodeID) {
		return bad("episode id %q", s.EpisodeID)
	}
	if s.ScientificVerdict != dataset.Trainable && s.ScientificVerdict != dataset.NotTrainable {
		return bad("scientific verdict %q", s.ScientificVerdict)
	}
	for _, r := range s.FitnessReasons {
		if !excludeReasons[r] && !reviewReasons[r] {
			return bad("unknown fitness reason %q", r)
		}
	}
	if s.FitnessReasons == nil || !sort.SliceIsSorted(s.FitnessReasons, func(i, j int) bool { return s.FitnessReasons[i] < s.FitnessReasons[j] }) {
		return bad("fitness reasons must be a sorted list")
	}
	if want := fitnessOf(s.FitnessReasons); s.DatasetFitness != want {
		return bad("dataset fitness %q, its reasons give %q", s.DatasetFitness, want)
	}
	// The DQ layer can never make a NOT_TRAINABLE episode usable.
	if s.ScientificVerdict == dataset.NotTrainable && s.DatasetFitness != FitnessExclude {
		return bad("NOT_TRAINABLE episode with dataset fitness %s", s.DatasetFitness)
	}
	if cf := s.ControlledFaultLoad; cf != nil {
		if err := cf.Validate(); err != nil {
			return err
		}
		if s.LoadProfile == nil || s.LoadProfile.LoadProfileQualified != cf.PreInjectionLoadQualified {
			return bad("controlled-fault record without its pre-injection load record")
		}
	}
	if b := s.CompoundFaultLoad; b != nil {
		if err := b.Validate(); err != nil {
			return err
		}
		if s.ControlledFaultLoad == nil || !b.SegmentEnd.Equal(s.ControlledFaultLoad.SegmentEnd) || b.PreInjectionLoadQualified != s.ControlledFaultLoad.PreInjectionLoadQualified {
			return bad("compound member-B record without member A's pre-fault segment")
		}
	}

	return nil
}

// DecodeDQSidecar strictly decodes and validates a sidecar.
func DecodeDQSidecar(raw []byte) (DQSidecar, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s DQSidecar
	if err := dec.Decode(&s); err != nil {
		return DQSidecar{}, fmt.Errorf("%w: %v", ErrInvalidDQSidecar, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return DQSidecar{}, fmt.Errorf("%w: trailing data", ErrInvalidDQSidecar)
	}

	return s, s.Validate()
}

// CumulativeDQReview is the corpus-level DQ review. It reports the dataset
// fitness distribution and how many sidecars disagree with the
// authoritative scientific verdicts; that count must be zero.
type CumulativeDQReview struct {
	DatasetQualityContract        string   `json:"dataset_quality_contract"`
	Episodes                      int      `json:"episodes"`
	ScientificallyTrainable       int      `json:"scientifically_trainable"`
	ScientificallyNotTrainable    int      `json:"scientifically_not_trainable"`
	Include                       int      `json:"include"`
	Review                        int      `json:"review"`
	Exclude                       int      `json:"exclude"`
	LoadProfileQualified          int      `json:"load_profile_qualified"`
	DuplicateNormalizedTopologies int      `json:"duplicate_normalized_topologies"`
	ScientificVerdictRewriteCount int      `json:"scientific_verdict_rewrite_count"`
	RewrittenEpisodes             []string `json:"rewritten_episodes"`
}

// ReviewCorpus reviews sidecars against the authoritative admission
// verdicts (episode ID -> dataset decision). A sidecar without an
// authoritative verdict is an error. A non-zero rewrite count is returned
// together with ErrScientificVerdictRewrite.
func ReviewCorpus(sidecars []DQSidecar, authoritative map[string]dataset.Disposition) (CumulativeDQReview, error) {
	out := CumulativeDQReview{DatasetQualityContract: DatasetQualityContract, RewrittenEpisodes: []string{}}
	seenEpisode := map[string]bool{}
	seenTopology := map[string]bool{}
	for _, s := range sidecars {
		if err := s.Validate(); err != nil {
			return CumulativeDQReview{}, err
		}
		if seenEpisode[s.EpisodeID] {
			return CumulativeDQReview{}, fmt.Errorf("%w: duplicate episode %q", ErrInvalidDQSidecar, s.EpisodeID)
		}
		seenEpisode[s.EpisodeID] = true
		verdict, ok := authoritative[s.EpisodeID]
		if !ok {
			return CumulativeDQReview{}, fmt.Errorf("%w: episode %q has no authoritative scientific verdict", ErrInvalidDQSidecar, s.EpisodeID)
		}
		out.Episodes++
		if verdict != s.ScientificVerdict {
			out.ScientificVerdictRewriteCount++
			out.RewrittenEpisodes = append(out.RewrittenEpisodes, s.EpisodeID)
		}
		switch verdict {
		case dataset.Trainable:
			out.ScientificallyTrainable++
		case dataset.NotTrainable:
			out.ScientificallyNotTrainable++
		}
		switch s.DatasetFitness {
		case FitnessInclude:
			out.Include++
		case FitnessReview:
			out.Review++
		case FitnessExclude:
			out.Exclude++
		}
		if s.LoadProfile != nil && s.LoadProfile.LoadProfileQualified == LoadQualifiedYes {
			out.LoadProfileQualified++
		}
		if s.Topology != nil {
			if seenTopology[s.Topology.NormalizedTopologyFingerprint] {
				out.DuplicateNormalizedTopologies++
			}
			seenTopology[s.Topology.NormalizedTopologyFingerprint] = true
		}
	}
	sort.Strings(out.RewrittenEpisodes)
	if out.ScientificVerdictRewriteCount != 0 {
		return out, fmt.Errorf("%w: %d episode(s): %v", ErrScientificVerdictRewrite, out.ScientificVerdictRewriteCount, out.RewrittenEpisodes)
	}

	return out, nil
}

// dqSidecarDirectory is where sidecars live under an evaluator-private
// root. It is never a Brain-visible location.
const dqSidecarDirectory = "factory-v4-dq"

// WriteDQSidecar publishes a validated sidecar atomically, mode 0600, under
// <root>/factory-v4-dq/<episode>.json. An identical existing sidecar is
// accepted; a different one is a collision and is never overwritten.
func WriteDQSidecar(root string, s DQSidecar) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", fmt.Errorf("%w: sidecar root %q must be an absolute clean path", ErrInvalidDQSidecar, root)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	raw := buf.Bytes()

	dir, err := safefs.EnsureDirectory(filepath.Join(root, dqSidecarDirectory), 0o700, -1, -1, false)
	if err != nil {
		return "", fmt.Errorf("prepare DQ sidecar directory: %w", err)
	}
	defer func() { _ = dir.Close() }()

	name := s.EpisodeID + ".json"
	path := filepath.Join(root, dqSidecarDirectory, name)
	err = safefs.AtomicCreate(dir, name, raw, 0o600, -1, -1)
	if err == nil {
		return path, nil
	}
	if !errors.Is(err, safefs.ErrDestinationExists) {
		return "", fmt.Errorf("publish DQ sidecar: %w", err)
	}
	existing, mode, err := safefs.ReadRegularFile(dir, name)
	if err != nil {
		return "", fmt.Errorf("read existing DQ sidecar: %w", err)
	}
	if mode.Perm() != os.FileMode(0o600) || !bytes.Equal(existing, raw) {
		return "", fmt.Errorf("%w: %s", ErrDQSidecarCollision, path)
	}

	return path, nil
}

// ReadDQSidecar reads the sidecar of episodeID under an evaluator-private
// root read-only and strictly, and validates it. A missing, unreadable,
// malformed or invalid sidecar is an error: the canary safety controller
// treats it as failed sidecar production.
func ReadDQSidecar(root, episodeID string) (DQSidecar, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !dqEpisodeIDPattern.MatchString(episodeID) {
		return DQSidecar{}, fmt.Errorf("%w: sidecar root %q / episode %q", ErrInvalidDQSidecar, root, episodeID)
	}
	raw, err := readOnly(filepath.Join(root, dqSidecarDirectory, episodeID+".json"))
	if err != nil {
		return DQSidecar{}, fmt.Errorf("%w: %v", ErrInvalidDQSidecar, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s DQSidecar
	if err := dec.Decode(&s); err != nil {
		return DQSidecar{}, fmt.Errorf("%w: %v", ErrInvalidDQSidecar, err)
	}
	if s.EpisodeID != episodeID {
		return DQSidecar{}, fmt.Errorf("%w: sidecar names episode %q", ErrInvalidDQSidecar, s.EpisodeID)
	}

	return s, s.Validate()
}
