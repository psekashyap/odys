package evalplane

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/families"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

var (
	episodeIDPattern = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	slotPattern      = regexp.MustCompile(`^P[0-9]{6}$`)
	lifecycleStages  = map[string]bool{"WORLD_READY": true, "BASELINE_START": true, "BASELINE_CAPTURED": true, "FAULT_INJECTION_START": true,
		"FAULT_INJECTION_CONFIRMED": true, "FAULT_OBSERVATION_START": true, "FAULT_OBSERVATION_WINDOW_COMPLETE": true,
		"EVALUATOR_TRUTH_RECORDED": true, "HARNESS_RECOVERY_START": true, "HARNESS_RECOVERY_COMPLETE": true}
)

type evalEpisode struct {
	ep  Episode
	sha string
}

// Store is the verified evaluator plane: both partitions plus committed
// scientific records.
type Store struct {
	BundleID   string
	Descriptor bundle.Descriptor
	Synthetic  bool
	manifest   Manifest
	eps        map[string]*evalEpisode
	catalogue  *Catalogue
	catErr     string
	keys       *authz.Keyring
	now        func() time.Time
	// G2 scientific records, the case records and the export provenance.
	records   map[string]map[string]loadedRecord
	caseRecs  map[string]loadedRecord
	export    *ExportProvenance
	exportSHA string
	anchor    *approval.Anchor
	anchorSHA string
	approved  *approval.Verified
	// purpose is the key purpose a SEALED_EXPORT approval must carry.
	purpose string
	// binding, in release mode, is the deployment's evaluator binding the
	// bundle's records must match.
	binding *evalbind.VerifiedBinding
	// future evaluator-side integrations (default: none configured)
	lineage   LineageSource
	evaluator FrozenOutputEvaluator
	// evalFiles, when set, are verified file-based decision evaluations
	// (evalrecords.go), served on the decision-evaluations route
	evalFiles *EvaluationFiles
	// science, when set, are verified episode science records (Q1/Q2,
	// sciencerecords.go), served on /api/v1/evaluator/odys/science
	science *ScienceFiles
	// scorecards, when set, are verified evaluator scorecards
	// (scorecards.go), served on /api/v1/evaluator/odys/scorecards
	scorecards *ScorecardFiles
	// factory is set for a FACTORY_V2_EPISODE bundle (factory.go), with
	// its re-verified approval
	factory         *factoryState
	factoryApproved *approval.FactoryVerified
}

// SetEvaluationFiles attaches verified decision evaluations.
func (s *Store) SetEvaluationFiles(e *EvaluationFiles) { s.evalFiles = e }

// SetScienceFiles attaches verified episode science records.
func (s *Store) SetScienceFiles(e *ScienceFiles) { s.science = e }

// SetScorecardFiles attaches verified evaluator scorecards.
func (s *Store) SetScorecardFiles(e *ScorecardFiles) { s.scorecards = e }

// SetFutureSources replaces the lineage source and the frozen-output
// evaluator.
func (s *Store) SetFutureSources(l LineageSource, e FrozenOutputEvaluator) {
	s.lineage, s.evaluator = l, e
}

// Options configures the evaluator plane.
type Options struct {
	BundleDir      string
	AllowSynthetic bool
	// Catalogue, CatalogueSums and CatalogueRepoPath name a committed,
	// SHA256SUMS-sealed factory catalogue (optional).
	Catalogue, CatalogueSums, CatalogueRepoPath string
	Keys                                        *authz.Keyring
	Now                                         func() time.Time
	// TrustAnchor is the operator trust anchor. A SEALED_EXPORT bundle is
	// served only when its signed approval re-verifies against it.
	// TrustAnchorSHA256 is the sha256 of the anchor bytes it was parsed
	// from (in release mode the deployment's pin).
	TrustAnchor       *approval.Anchor
	TrustAnchorSHA256 string
	// Binding, when set (release mode), is the deployment's verified
	// evaluator binding: the bundle's own records must match it field by
	// field (evalbind.Check), and the export-time anchor must be the pinned
	// one.
	Binding *evalbind.VerifiedBinding
	// RequiredApprovalPurpose is the key purpose a SEALED_EXPORT approval
	// must carry ("" means OPERATOR; a TEST deployment requires TEST).
	RequiredApprovalPurpose string
	// ODYS is the bundle's own verified ODYS record set (odysrec.Attach on
	// the Brain partition) of a FACTORY_V2_EPISODE bundle: lane D's
	// sequence evaluation is served only bound to it.
	ODYS *odysrec.Set
}

// Open verifies both partitions, cross-checks episode identity between
// them and loads the optional committed catalogue.
func Open(o Options) (*Store, error) {
	root, err := os.OpenRoot(o.BundleDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, id, _, err := bundle.ReadDescriptorAt(root)
	if err != nil {
		return nil, err
	}

	return OpenAt(root, d, id, o)
}

// OpenAt is Open on a bundle root whose descriptor the caller already read
// once (bundle.ReadDescriptorAt): both partitions are opened through that
// same root, so what is verified is what was described.
func OpenAt(root *os.Root, d bundle.Descriptor, id string, o Options) (*Store, error) {
	if d.Synthetic && !o.AllowSynthetic {
		return nil, bundle.ErrSynthetic
	}
	bp, err := bundle.OpenPartitionAt(root, bundle.PartitionBrain, d)
	if err != nil {
		return nil, err
	}
	bm, err := bundle.ReadBrainManifest(bp)
	bp.Close()
	if err != nil {
		return nil, err
	}
	ep, err := bundle.OpenPartitionAt(root, bundle.PartitionEvaluator, d)
	if err != nil {
		return nil, err
	}
	defer ep.Close()
	raw, _, err := ep.Read("EVAL-MANIFEST.json")
	if err != nil {
		return nil, fmt.Errorf("%w: EVAL-MANIFEST.json: %w", bundle.ErrInvalid, err)
	}
	s := &Store{BundleID: id, Descriptor: d, Synthetic: d.Synthetic, eps: map[string]*evalEpisode{}, keys: o.Keys, now: o.Now,
		anchor: o.TrustAnchor, anchorSHA: o.TrustAnchorSHA256, binding: o.Binding, purpose: o.RequiredApprovalPurpose,
		lineage: notConfiguredLineage{}, evaluator: notImplementedEvaluator{}}
	if s.now == nil {
		s.now = time.Now
	}
	if s.purpose == "" {
		s.purpose = approval.PurposeOperator
	}
	if err := bundle.StrictJSON(raw, &s.manifest); err != nil {
		return nil, err
	}
	if s.manifest.Schema != EvalManifestSchema || s.manifest.Synthetic != d.Synthetic {
		return nil, fmt.Errorf("%w: EVAL-MANIFEST.json fields", bundle.ErrInvalid)
	}
	switch {
	case s.manifest.ExportKind == bundle.ExportKindFactoryEpisode:
		if err := s.loadRecords(ep); err != nil {
			return nil, err
		}
		if err := s.openFactory(ep, bm, o.ODYS); err != nil {
			return nil, err
		}
		if s.binding != nil {
			if err := s.crossCheck(); err != nil {
				return nil, err
			}
		}

		return s, nil
	case s.manifest.ExportKind != "" || s.manifest.Factory != nil:
		return nil, fmt.Errorf("%w: EVAL-MANIFEST.json export kind", bundle.ErrInvalid)
	}
	seen := map[string]bool{}
	for _, c := range s.manifest.Cases {
		if len(c.Episodes) == 0 {
			return nil, fmt.Errorf("%w: case %s has no episodes", bundle.ErrInvalid, c.CaseID)
		}
		for _, ce := range c.Episodes {
			if !episodeIDPattern.MatchString(ce.EpisodeID) || !slotPattern.MatchString(ce.Slot) || (ce.Arm != ArmHealthy && ce.Arm != ArmControlledFault) || seen[ce.EpisodeID] {
				return nil, fmt.Errorf("%w: case %s episode entry", bundle.ErrInvalid, c.CaseID)
			}
			seen[ce.EpisodeID] = true
			raw, sha, err := ep.Read("episodes/" + ce.EpisodeID + ".json")
			if err != nil {
				return nil, fmt.Errorf("%w: evaluator episode %s: %w", bundle.ErrInvalid, ce.EpisodeID, err)
			}
			var e Episode
			if err := bundle.StrictJSON(raw, &e); err != nil {
				return nil, err
			}
			if err := validateEpisode(e, c, ce, d.Synthetic); err != nil {
				return nil, err
			}
			s.eps[e.EpisodeID] = &evalEpisode{ep: e, sha: sha}
		}
	}
	// Identity: the two partitions must describe exactly the same episodes.
	if len(bm.Episodes) != len(seen) {
		return nil, fmt.Errorf("%w: brain partition has %d episodes, evaluator %d", bundle.ErrInvalid, len(bm.Episodes), len(seen))
	}
	for _, id := range bm.Episodes {
		if !seen[id] {
			return nil, fmt.Errorf("%w: brain episode %s has no evaluator record", bundle.ErrInvalid, id)
		}
	}
	if err := s.loadRecords(ep); err != nil {
		return nil, err
	}
	if s.binding != nil {
		if err := s.crossCheck(); err != nil {
			return nil, err
		}
	}
	if o.Catalogue != "" {
		c, err := LoadCatalogue(o.Catalogue, o.CatalogueSums, o.CatalogueRepoPath)
		if err != nil {
			s.catErr = err.Error()
		} else {
			s.catalogue = &c
		}
	}

	return s, nil
}

func validateEpisode(e Episode, c Case, ce CaseEpisode, synthetic bool) error {
	bad := func(what string) error {
		return fmt.Errorf("%w: evaluator episode %s: %s", bundle.ErrInvalid, ce.EpisodeID, what)
	}
	if e.Schema != EvalEpisodeSchema || e.EpisodeID != ce.EpisodeID || e.CaseID != c.CaseID || e.Slot != ce.Slot || e.Arm != ce.Arm {
		return bad("identity")
	}
	if (e.OriginKind == "SYNTHETIC_FIXTURE") != synthetic {
		return bad("origin")
	}
	if _, err := time.Parse(time.RFC3339, e.WindowStart); err != nil {
		return bad("window_start")
	}
	if e.Truth.RestorationRole != "EXPERIMENT_RESTORATION" || e.Truth.BrainRemediationUnderTest != "NO" {
		return bad("restoration semantics")
	}
	if (e.Arm == ArmControlledFault) != (e.Truth.Experiment != nil) {
		return bad("experiment presence disagrees with arm")
	}
	for _, st := range e.Truth.Lifecycle {
		if !lifecycleStages[st.Stage] {
			return bad("lifecycle stage")
		}
	}
	if !sort.SliceIsSorted(e.Truth.Lifecycle, func(i, j int) bool { return e.Truth.Lifecycle[i].TS < e.Truth.Lifecycle[j].TS }) {
		return bad("lifecycle order")
	}

	return nil
}

func (s *Store) state() envelope.State {
	if s.Synthetic {
		return envelope.StateSynthetic
	}

	return envelope.StateReplay
}

func (s *Store) src() envelope.SourceKind {
	if s.Synthetic {
		return envelope.SourceSyntheticFixture
	}

	return envelope.SourceSealedArchive
}

// Authorize is the evaluator gate: every evaluator route passes through it
// and through the per-handler principal check.
func (s *Store) Authorize(h func(http.ResponseWriter, *http.Request, authz.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.keys == nil {
			envelope.WriteError(w, http.StatusForbidden, "forbidden")
			return
		}
		p, err := s.keys.FromRequest(r, s.now())
		if err != nil {
			envelope.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if p.Role != authz.RoleEvaluator {
			envelope.WriteError(w, http.StatusForbidden, "forbidden")
			return
		}
		w.Header().Set("Cache-Control", "no-store, private")
		h(w, r, p)
	}
}

// EvaluationCapabilities answer NOT_IMPLEMENTED until an independent Brain
// evaluation harness exists.
var EvaluationCapabilities = []struct{ Route, Contract string }{
	{"detection-evaluations", "odys.detection.evaluation.v1"},
	{"rca-evaluations", "odys.rca.evaluation.v1"},
	{"xai-evaluations", "odys.xai.evaluation.v1"},
	{"decision-evaluations", "odys.decision.evaluation.v1"},
}

// Register mounts /api/v1/evaluator/*.
func (s *Store) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/evaluator/catalogue", s.Authorize(s.catalogueH))
	mux.HandleFunc("GET /api/v1/evaluator/cases", s.Authorize(s.cases))
	mux.HandleFunc("GET /api/v1/evaluator/episodes/{ep}/truth", s.Authorize(s.withEpisode(s.truth)))
	mux.HandleFunc("GET /api/v1/evaluator/episodes/{ep}/world", s.Authorize(s.withEpisode(s.world)))
	mux.HandleFunc("GET /api/v1/evaluator/episodes/{ep}/factory", s.Authorize(s.withEpisode(s.factoryH)))
	for _, kind := range []string{RecordQ01, RecordDQ, RecordPhases, RecordMetrics, RecordGuard} {
		mux.HandleFunc("GET /api/v1/evaluator/episodes/{ep}/"+kind, s.Authorize(s.withEpisode(s.record(kind))))
	}
	mux.HandleFunc("GET /api/v1/evaluator/cases/{case}", s.Authorize(s.caseRecord))
	mux.HandleFunc("GET /api/v1/evaluator/provenance", s.Authorize(s.provenance))
	mux.HandleFunc("GET /api/v1/evaluator/odys/science", s.Authorize(func(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
		s.serveScience(w)
	}))
	mux.HandleFunc("GET /api/v1/evaluator/odys/scorecards", s.Authorize(func(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
		s.serveScorecards(w)
	}))
	mux.HandleFunc("GET /api/v1/evaluator/model-lineage", s.Authorize(func(w http.ResponseWriter, r *http.Request, _ authz.Principal) {
		items, abs := s.lineage.Lineage(r.Context())
		if abs != nil {
			envelope.Write(w, http.StatusOK, envelope.Unavailable(abs.Reason))
			return
		}
		for _, l := range items {
			if ValidateLineage(l) != nil {
				envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonLineageUnverified))
				return
			}
		}
		// lineage records have no verified, contracted source in v1
		envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonProducerNotVerified))
	}))
	mux.HandleFunc("GET /api/v1/evaluator/live-status/arena-prometheus", s.Authorize(func(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
		envelope.Write(w, http.StatusOK, envelope.LiveNotVerified("NO_LEGITIMATE_LIVE_CHECK"))
	}))
	for _, c := range EvaluationCapabilities {
		contract, kind := c.Contract, strings.TrimSuffix(strings.TrimPrefix(c.Contract, "odys."), ".evaluation.v1")
		mux.HandleFunc("GET /api/v1/evaluator/"+c.Route, s.Authorize(func(w http.ResponseWriter, r *http.Request, _ authz.Principal) {
			if contract == DecisionEvaluationContract && s.evalFiles != nil {
				s.serveEvaluationFiles(w)
				return
			}
			_, abs := s.evaluator.Evaluations(r.Context(), kind)
			switch {
			case abs == nil:
				envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonProducerNotVerified))
			case abs.State == "UNAVAILABLE":
				envelope.Write(w, http.StatusOK, envelope.Unavailable(abs.Reason))
			default:
				envelope.Write(w, http.StatusOK, envelope.NotImplemented(contract))
			}
		}))
	}
	mux.HandleFunc("/api/v1/evaluator/", s.Authorize(func(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
		envelope.WriteError(w, http.StatusNotFound, "not_found")
	}))
}

func (s *Store) withEpisode(h func(http.ResponseWriter, *http.Request, *evalEpisode)) func(http.ResponseWriter, *http.Request, authz.Principal) {
	return func(w http.ResponseWriter, r *http.Request, _ authz.Principal) {
		id := r.PathValue("ep")
		e, ok := s.eps[id]
		if !episodeIDPattern.MatchString(id) || !ok {
			envelope.WriteError(w, http.StatusNotFound, "not_found")
			return
		}
		h(w, r, e)
	}
}

func (s *Store) catalogueH(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
	if s.catalogue == nil {
		reason := "CATALOGUE_NOT_CONFIGURED"
		if s.catErr != "" {
			reason = "CATALOGUE_REFUSED"
		}
		envelope.Write(w, http.StatusOK, envelope.Unavailable(reason))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.OK(envelope.StateReplay,
		envelope.Source{Kind: envelope.SourceCommittedRecord, Schema: CatalogueSourceSchema, SHA256: s.catalogue.Source.SHA256}, s.catalogue))
}

// CaseList is the evaluator case index with family presentation.
type CaseList struct {
	Cases    []Case            `json:"cases"`
	Families []families.Family `json:"families"`
}

func (s *Store) cases(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.src(), Schema: EvalManifestSchema},
		CaseList{Cases: s.manifest.Cases, Families: families.All}))
}

// TruthView is the experiment truth of one episode.
type TruthView struct {
	EpisodeID   string `json:"episode_id"`
	CaseID      string `json:"case_id"`
	Slot        string `json:"slot"`
	Arm         string `json:"arm"`
	WindowStart string `json:"window_start"`
	Truth       Truth  `json:"truth"`
}

func (s *Store) truth(w http.ResponseWriter, _ *http.Request, e *evalEpisode) {
	if s.factory != nil {
		envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonFactoryTruthRoute))
		return
	}
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.src(), Schema: EvalEpisodeSchema, SHA256: e.sha},
		TruthView{EpisodeID: e.ep.EpisodeID, CaseID: e.ep.CaseID, Slot: e.ep.Slot, Arm: e.ep.Arm, WindowStart: e.ep.WindowStart, Truth: e.ep.Truth}))
}

func (s *Store) world(w http.ResponseWriter, _ *http.Request, e *evalEpisode) {
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.src(), Schema: EvalEpisodeSchema, SHA256: e.sha}, e.ep.World))
}

// Provenance is the seal chain of what the evaluator server serves.
type Provenance struct {
	BundleID          string           `json:"bundle_id"`
	BundleKind        string           `json:"bundle_kind"`
	Synthetic         bool             `json:"synthetic"`
	CreatedBy         string           `json:"created_by"`
	BrainSeal         string           `json:"brain_partition_seal"`
	EvaluatorSeal     string           `json:"evaluator_partition_seal"`
	Catalogue         *CatalogueSource `json:"catalogue"`
	CatalogueRefusal  string           `json:"catalogue_refusal,omitempty"`
	FamilyTableSource string           `json:"family_table_source"`
	Disclosures       []string         `json:"disclosures"`
	// Export is the exporter's provenance record (G2 bundles only).
	Export *ExportProvenance `json:"export,omitempty"`
}

func (s *Store) provenance(w http.ResponseWriter, _ *http.Request, _ authz.Principal) {
	p := Provenance{BundleID: s.BundleID, BundleKind: s.Descriptor.BundleKind, Synthetic: s.Synthetic, CreatedBy: s.Descriptor.CreatedBy,
		BrainSeal: s.Descriptor.Partitions.Brain, EvaluatorSeal: s.Descriptor.Partitions.Evaluator, CatalogueRefusal: s.catErr,
		FamilyTableSource: "ops/factory/supervisor/arena_factory.py ACTUATOR (pinned by test; some older documents give family F03, error rate, a different name)",
		Disclosures: []string{
			"LOCAL RESEARCH: CANONICAL_ADMITTED = 0; custody is a second copy on the same VM, not off-VM custody.",
			"Approval records from 2026-10-25T01:22Z onward are DELEGATED (written under operator delegation, not individually confirmed).",
			"Reviews are independent AI-agent reviews; there is no human code review.",
			"Harness recovery is EXPERIMENT_RESTORATION; no Brain remediation was under test.",
		}}
	if s.factory != nil {
		p.Disclosures = append([]string(nil), factoryProvenanceDisclosures...)
		p.FamilyTableSource = "the episode's own lifecycle steps and evidence-pack scenario entry (FACTORY_V2_EPISODE)"
	}
	if s.catalogue != nil {
		c := s.catalogue.Source
		p.Catalogue = &c
	}
	p.Export = s.export
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: envelope.SourceDerived,
		Derivation: "bundle descriptor and committed-record seals as verified at server start"}, p))
}
