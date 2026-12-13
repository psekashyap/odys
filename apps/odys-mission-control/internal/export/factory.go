package export

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/classify"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// FACTORY_V2_EPISODE export (design path A). One sealed Factory V2
// episode, from an operator-authorized isolated copy, becomes one bundle:
//
//	brain/episodes/<opaque>/...       the chunked projection of the archive's one BRAIN member
//	brain/odys/<ep>.brainview.json    that member's bytes (the evidence pack copy, proven identical by sha256)
//	brain/odys/BRAIN-INDEX.json       odys.bundle.brain-index.v1, one entry
//	brain/odys/records/**             odysrec-verified decisions, traces, sequence, features, scores
//	brain/odys/governance/**          odysrec-verified governance verdicts
//	evaluator/factory/**              lifecycle, events, stage seal, sealed truth, dataset record, journals,
//	                                  world, guard ledger, the scenario entry
//	evaluator/odys/**                 the independent evaluator's sequence evaluation, intake and truth-access log, governance
//	                                  sequence and ledger (references), the evaluator's copies of the records
//	evaluator/EVAL-MANIFEST.json, PROVENANCE.json, APPROVAL.json
//
// The source roots are namespaced for classification: factory: (the copy of
// the episode directory: lifecycle/ and run/state/), odys: (the copy of the
// episode's ODYS record directory) and pack: (the copy of the evidence
// pack). Classification stays default-deny.

// Factory source and partition paths.
const (
	factoryNS = "factory:"
	odysNS    = "odys:"
	packNS    = "pack:"
	// EFactoryRefused covers a lifecycle, chain or binding refusal of the
	// Factory V2 records (internal/factoryeval).
	EFactoryRefused = "E_FACTORY_RECORD_REFUSED"
	// EPostSealLeak refuses an export whose independent-evaluator post-seal leakage check
	// (sequence evaluation leakage_post_seal.ok) is false;
	// EPostSealUnverified one whose sequence evaluation has no readable
	// verdict, a SEALED_EXPORT whose source carries ODYS records but no
	// sequence evaluation (a partial record set never skips the check),
	// and a 5 s view that cannot be withheld. No exemption: the chain's
	// verdict stands.
	EPostSealLeak       = "E_POST_SEAL_LEAK"
	EPostSealUnverified = "E_POST_SEAL_UNVERIFIED"
	// PostSealNotVerified is the evaluator-side withheld code of an ARCHIVED
	// 5 s view whose source has no sequence evaluation of the independent evaluator.
	PostSealNotVerified = "POST_SEAL_NOT_VERIFIED"
)

// FactoryOptions configure one FACTORY_V2_EPISODE export. As for a Day 9
// case, no field sets the bundle kind.
type FactoryOptions struct {
	EvidenceRoot string
	// Episode is the copy of the sealed episode directory (lifecycle/,
	// run/state/); ODYS the copy of the episode's ODYS record directory
	// (brain/, models/, eval-seq/, governance-seq/, _governance/); Pack the
	// copy of the evidence pack (brain/BRAIN-INDEX.json, the view,
	// evaluator/SCENARIOS.json). All lie inside EvidenceRoot.
	Episode, ODYS, Pack string
	EpisodeID           string
	Out                 string
	ProtectedRoots      []string
	Classification      string
	AllowSynthetic      bool
	OracleBin           string
	Limits              archive.Limits
	Approval            string
	TrustAnchor         string
	TrustAnchorSHA256   string
	PlanSources         bool
	Now                 func() time.Time
	Timeout             time.Duration
	// MaxRealBrainViewBytes bounds a SEALED_EXPORT BrainView.
	MaxRealBrainViewBytes int64
	// EvidenceLabel is the evidence source's provenance label (for example
	// "RESHAPED REAL OVERNIGHT EPISODES (NOT AN INSTALLED RELEASE)"), shown
	// beside the data label on both origins. It is operator text, never
	// derived from evaluator records, limited to EvidenceLabelPattern (no
	// "/", "\\", "~" or colon, and never ".."), and truth-token scanned with
	// every Brain byte. It is NOT bound by the signed export approval: fine
	// for TEST authority only; released authority needs it (and
	// EvidenceClass) bound into the approval.
	EvidenceLabel string
	// EvidenceClass, when set, is odysrec.EvidenceClassReshaped: the source
	// is a reshaped qualification store, not an installed release, so both
	// origins label the episode odysrec.LabelReshaped, never a fresh live
	// experiment. Any other value is refused.
	EvidenceClass string
}

// EvidenceLabelOK reports an acceptable evidence label: the pattern (no "/",
// "\\", "~" or ":"), no "..", and no word starting with "." (a hidden-file
// form). The Brain-side reader applies the same rule (odysrec).
func EvidenceLabelOK(l string) bool {
	return EvidenceLabelPattern.MatchString(l) && !strings.Contains(l, "..") && !strings.Contains(" "+l, " .")
}

// EvidenceLabelPattern bounds an evidence label.
var EvidenceLabelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 (),.;_-]{0,159}$`)

// factoryApprovalPurpose is the key purpose a FACTORY_V2_EPISODE
// SEALED_EXPORT approval must carry: OPERATOR. A test may replace it to run
// the export under TEST authority (the purpose is then recorded in the
// provenance, and only a TEST deployment would serve the bundle); no flag
// or option reaches it.
var factoryApprovalPurpose = func() string { return approval.PurposeOperator }

// froot is one classified source root.
type froot struct {
	ns      string
	dir     string // physical
	rel     string // relative to the evidence root
	root    *os.Root
	classes map[string]classify.Class
}

type factorySource struct {
	roots    map[string]*froot
	refs     []evalplane.SourceRef
	read     map[string]string // namespaced path -> sha256
	recBytes int64
}

func (s *factorySource) file(ns, rel, schema string, want classify.Class) ([]byte, error) {
	r := s.roots[ns]
	cls, ok := r.classes[rel]
	if !ok {
		return nil, fail(EMissingRecord, "%s%s is missing from the copy", ns, rel)
	}
	if cls != want {
		return nil, fail(EUnclassifiedPath, "%s%s is classified %s, not %s", ns, rel, cls, want)
	}
	f, err := r.root.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		return nil, fail(EMissingRecord, "%s%s: %v", ns, rel, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return nil, fail(EMissingRecord, "%s%s: %v", ns, rel, err)
	}
	if len(b) > maxRecordBytes {
		return nil, fail(EResourceLimit, "%s%s exceeds the %d byte record budget", ns, rel, maxRecordBytes)
	}
	sum := sha256Hex(b)
	key := ns + rel
	if _, seen := s.read[key]; !seen {
		s.refs = append(s.refs, evalplane.SourceRef{Path: path.Join(r.rel, rel), SHA256: sum, Schema: schema})
		s.recBytes += int64(len(b))
	}
	s.read[key] = sum

	return b, nil
}

// optional reads rel when the copy holds it.
func (s *factorySource) optional(ns, rel, schema string) ([]byte, error) {
	if _, ok := s.roots[ns].classes[rel]; !ok {
		return nil, nil
	}

	return s.file(ns, rel, schema, classify.Eval)
}

func (s *factorySource) consumed() []approval.SourceDigest {
	out := make([]approval.SourceDigest, 0, len(s.refs))
	for _, r := range s.refs {
		out = append(out, approval.SourceDigest{Path: r.Path, SHA256: r.SHA256})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })

	return out
}

// RunFactoryEpisode performs one FACTORY_V2_EPISODE export.
func RunFactoryEpisode(o FactoryOptions) (Result, error) {
	start := time.Now()
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Minute
	}
	expired := func(stage string) error {
		if time.Since(start) > o.Timeout {
			return &Error{Code: EResourceLimit, Detail: fmt.Sprintf("max_export_duration: the export exceeded %v before %s", o.Timeout, stage)}
		}

		return nil
	}
	if o.EvidenceLabel != "" && !EvidenceLabelOK(o.EvidenceLabel) {
		return Result{}, fail(EProtectedSource, "--evidence-label must match %s, with no \"..\" and no word starting with \".\" (no path-like form)", EvidenceLabelPattern)
	}
	if o.EvidenceClass != "" && o.EvidenceClass != odysrec.EvidenceClassReshaped {
		return Result{}, fail(EProtectedSource, "--evidence-class must be %s", odysrec.EvidenceClassReshaped)
	}
	if !arenaEpisodeID(o.EpisodeID) {
		return Result{}, fail(EProtectedSource, "--episode %q is not an arena episode id (ep-<20 hex>)", o.EpisodeID)
	}
	ep := o.EpisodeID
	er, err := authorizeRoot(o.EvidenceRoot, o.ProtectedRoots)
	if err != nil {
		return Result{}, err
	}
	src := &factorySource{roots: map[string]*froot{}, read: map[string]string{}}
	for ns, dir := range map[string]string{factoryNS: o.Episode, odysNS: o.ODYS, packNS: o.Pack} {
		if dir == "" {
			return Result{}, fail(EProtectedSource, "--factory-episode, --odys-dir and --evidence-pack are all required")
		}
		pp, rel, err := er.resolveIn(strings.TrimSuffix(ns, ":")+" root", dir)
		if err != nil {
			return Result{}, err
		}
		src.roots[ns] = &froot{ns: ns, dir: pp, rel: rel, classes: map[string]classify.Class{}}
	}
	for _, a := range []string{factoryNS, odysNS, packNS} {
		for _, b := range []string{factoryNS, odysNS, packNS} {
			if a < b && overlap(src.roots[a].dir, src.roots[b].dir) {
				return Result{}, fail(EProtectedSource, "the %s and %s roots overlap", a, b)
			}
		}
	}
	out := ""
	if !o.PlanSources {
		roots := append(append([]string(nil), er.protected...), er.root)
		if out, err = resolveOut(o.Out, roots); err != nil {
			return Result{}, err
		}
	}
	var ap *approval.FactoryVerified
	anchorSHA := ""
	switch {
	case o.PlanSources:
	case o.Approval == "" && o.TrustAnchor == "":
	case o.Approval == "" || o.TrustAnchor == "":
		return Result{}, fail(EApprovalInvalid, "--approval and --trust-anchor must be given together")
	default:
		forbidden := append([]string{er.root, out}, er.protected...)
		an, sha, err := approval.LoadAnchor(o.TrustAnchor, forbidden, o.TrustAnchorSHA256)
		if err != nil {
			return Result{}, approvalFail(err)
		}
		now := time.Now()
		if o.Now != nil {
			now = o.Now()
		}
		if ap, err = an.ReadFactoryFile(o.Approval, now); err != nil {
			return Result{}, approvalFail(err)
		}
		anchorSHA = sha
	}
	if o.Classification == "" {
		o.Classification = "CLASSIFICATION.json"
	}
	cls, err := classify.Load(o.Classification)
	if err != nil {
		return Result{}, fail(EUnclassifiedPath, "classification: %v", err)
	}
	clsRaw, _ := os.ReadFile(o.Classification)
	checks := []evalplane.Check{}
	pass := func(name, detail string) {
		checks = append(checks, evalplane.Check{Check: name, Result: "PASS", Detail: detail})
	}
	pass("evidence root authorized", fmt.Sprintf("evidence root authorized by %q (%s)", er.auth.AuthorizedBy, er.authSHA[:12]))

	// 1. walk and classify every file of the three roots (default-deny)
	total := 0
	for _, ns := range []string{factoryNS, odysNS, packNS} {
		r := src.roots[ns]
		root, err := os.OpenRoot(r.dir)
		if err != nil {
			return Result{}, fail(EProtectedSource, "%s root: %v", ns, err)
		}
		defer root.Close()
		r.root = root
		var unclassified []string
		err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return fail(EUnsafeSource, "symlink %s%s", ns, rel)
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return fail(EUnsafeSource, "non-regular file %s%s", ns, rel)
			}
			c, _, err := cls.Classify(ns + rel)
			if err != nil {
				unclassified = append(unclassified, ns+rel)
				return nil
			}
			r.classes[rel] = c

			return nil
		})
		if err != nil {
			var e *Error
			if errors.As(err, &e) {
				return Result{}, e
			}

			return Result{}, fail(EUnsafeSource, "walk: %v", err)
		}
		if len(unclassified) > 0 {
			sort.Strings(unclassified)

			return Result{}, fail(EUnclassifiedPath, "%d path(s) match no classification rule (default-deny): %s", len(unclassified), strings.Join(unclassified, ", "))
		}
		total += len(r.classes)
	}
	pass("default-deny classification", fmt.Sprintf("%d files classified (factory:, odys:, pack:)", total))

	// 2. the evaluator records of the episode
	fx := factoryNS
	stage := "run/state/"
	runRel := stage + "run/"
	sources := factoryeval.Sources{Journals: map[string][]byte{}}
	if sources.Lifecycle, err = src.file(fx, "lifecycle/EPISODE.json", factoryeval.LifecycleSchema, classify.Eval); err != nil {
		return Result{}, err
	}
	if sources.Events, err = src.file(fx, "lifecycle/EVENTS.jsonl", "odys.factory.v2.events", classify.Eval); err != nil {
		return Result{}, err
	}
	if sources.StageSums, err = src.file(fx, stage+stageSeal, "sha256sums", classify.Eval); err != nil {
		return Result{}, err
	}
	if sources.Dataset, err = src.file(fx, runRel+"dataset/"+ep+".json", "arena.dataset.manifest.v1", classify.Eval); err != nil {
		return Result{}, err
	}
	for rel, c := range src.roots[fx].classes {
		if strings.HasPrefix(rel, runRel+"journal/"+ep+"/") && strings.HasSuffix(rel, ".json") && c == classify.Eval {
			b, err := src.file(fx, rel, "arena.fault.control-state", classify.Eval)
			if err != nil {
				return Result{}, err
			}
			sources.Journals[strings.TrimSuffix(path.Base(rel), ".json")] = b
		}
	}
	worlds, _ := fs.Glob(src.roots[fx].root.FS(), runRel+"world-artifacts/worlds/materialized-*.json")
	if len(worlds) > 1 {
		return Result{}, fail(EMissingRecord, "more than one materialized world")
	}
	if len(worlds) == 1 {
		if sources.World, err = src.file(fx, worlds[0], "arena.liveworld.materialized-world", classify.Eval); err != nil {
			return Result{}, err
		}
		sources.WorldDigest = strings.TrimSuffix(strings.TrimPrefix(path.Base(worlds[0]), "materialized-"), ".json")
	}
	if sources.GuardLedger, err = src.optional(fx, stage+"GUARD-LEDGER.jsonl", "arena.guard.ledger"); err != nil {
		return Result{}, err
	}
	if sources.GuardLedger != nil {
		if sources.GuardResult, err = src.file(fx, stage+"GUARD-RESULT.json", "arena.guard.result", classify.Eval); err != nil {
			return Result{}, err
		}
	}

	// 3. the CP6 archive, projected while it streams
	storeRel := runRel + "archive"
	for _, f := range []string{"archive.tar.zst", "archive.sha256", "COMPLETE"} {
		rel := storeRel + "/episodes/" + ep + "/" + f
		if c := src.roots[fx].classes[rel]; c != classify.Container && c != classify.Eval {
			return Result{}, fail(EUnclassifiedPath, "%s%s is classified %q", fx, rel, c)
		}
	}
	staging := ""
	if !o.PlanSources {
		if err = os.MkdirAll(filepath.Dir(out), 0o755); err == nil {
			staging, err = os.MkdirTemp(filepath.Dir(out), "."+filepath.Base(out)+".staging-")
		}
		if err != nil {
			return Result{}, fail(EOutputOverlap, "staging beside the output: %v", err)
		}
		defer os.RemoveAll(staging)
	}
	store, err := src.roots[fx].root.OpenRoot(storeRel)
	if err != nil {
		return Result{}, fail(EMissingRecord, "%s: %v", storeRel, err)
	}
	var stats Stats
	var sink, sink5 brainplane.ElementSink = brainplane.DiscardSink{}, brainplane.DiscardSink{}
	var proj, proj5 *brainplane.ArenaProjector
	if staging != "" {
		dir, dir5 := filepath.Join(staging, "episode"), filepath.Join(staging, "episode-5s")
		for _, d := range []string{dir, dir5} {
			if err := os.Mkdir(d, 0o700); err != nil {
				store.Close()
				return Result{}, err
			}
		}
		proj = brainplane.NewArenaProjector(dir)
		// dual-cadence: the optional BRAIN_5S member is projected on its
		// own 5 s step while it streams; it is kept only when the dataset
		// record names it ARCHIVED (step 6)
		proj5 = brainplane.NewArenaProjectorShape(dir5, brainplane.ShapeRC5S)
		sink, sink5 = proj, proj5
	}
	t := time.Now()
	v, err := archive.Open(store, ep, archive.Options{Limits: o.Limits, BrainView: sink, BrainView5s: sink5})
	store.Close()
	if proj != nil {
		proj.EndRecords()
		proj5.EndRecords()
	}
	stats.ArchiveRead = time.Since(t)
	if err != nil {
		return Result{}, refused(err)
	}
	stats.BrainViewBytes, stats.CompressedBytes, stats.DecompressedBytes = v.BrainViewSize, v.Stats.CompressedBytes, v.Stats.DecompressedBytes
	src.refs = append(src.refs, evalplane.SourceRef{Path: path.Join(src.roots[fx].rel, storeRel, "episodes", ep, "archive.tar.zst"),
		SHA256: v.ArchiveSHA256, Schema: arenafmt.ArchiveSchema})
	pass("CP6 archive", fmt.Sprintf("%s verified by the ODYS CP6 reader (%d members, truth seal verified)", ep, len(v.Digests)+1))
	if v.HasBrainView5s {
		pass("dual-cadence Brain plane", fmt.Sprintf("brain/brainview-5s.json (BRAIN_5S, %d bytes, sha256 %s) verified under the release-candidate shape; its raw record observation/brain-metrics-5s.json verified by digest only (EVALUATOR)",
			v.BrainView5sSize, v.BrainView5sSHA256[:16]))
	}
	sources.Truth, sources.TruthSeal = v.TruthBytes, v.TruthSeal

	// 4. the evidence pack: the index entry and the view, which must be
	// the archive's BRAIN member byte for byte
	ixRaw, err := src.file(packNS, "brain/BRAIN-INDEX.json", odysrec.IndexEvidencePack, classify.Eval)
	if err != nil {
		return Result{}, err
	}
	pe, err := packEntryOf(ixRaw, ep, v)
	if err != nil {
		return Result{}, err
	}
	packKind := pe.kind
	// each pack view is one of the archive's BRAIN members, byte for byte:
	// the 15 s view and, for a dual-cadence pack, the BRAIN_5S view
	staged := map[string]string{} // bundle name -> staged copy
	for _, pv := range pe.views {
		viewRel := "brain/" + pv.file
		if c := src.roots[packNS].classes[viewRel]; c != classify.BrainDerived {
			return Result{}, fail(EUnclassifiedPath, "%s%s is classified %q, not %s", packNS, viewRel, c, classify.BrainDerived)
		}
		dst := ""
		if staging != "" {
			dst = filepath.Join(staging, pv.bundleName)
		}
		sha, n, err := copyHashed(src.roots[packNS].root, viewRel, dst)
		if err != nil {
			return Result{}, fail(EMissingRecord, "%s%s: %v", packNS, viewRel, err)
		}
		if sha != pv.sha || n != pv.size {
			return Result{}, fail(EIdentityMismatch, "the evidence pack's view %s is not the archive's BRAIN member %s (sha256 %s, archive %s)", pv.file, pv.member, sha[:12], pv.sha[:12])
		}
		staged[pv.bundleName] = dst
		src.refs = append(src.refs, evalplane.SourceRef{Path: path.Join(src.roots[packNS].rel, viewRel), SHA256: sha, Schema: odysrec.BrainViewSchema})
		pass("evidence pack view", "byte-identical to the archive's BRAIN member "+pv.member+" (sha256 "+sha[:16]+")")
	}
	// the 5 s view reaches the Brain partition only when the pack's
	// brainview_5s block is EXPORTED with a PASS precheck and its digest is
	// the verified archive member (pe.has5s), and the dataset record names
	// it ARCHIVED (decided after Parse, below)
	packWithheld, packReason := "", ""
	if v.HasBrainView5s && !pe.has5s() {
		switch {
		case pe.nested5s != "":
			packWithheld, packReason = "PACK_"+pe.nested5s, pe.nested5sReason
		default:
			packWithheld = "PACK_NO_5S_VIEW"
		}
	}
	scRaw, err := src.file(packNS, "evaluator/SCENARIOS.json", factoryeval.ScenariosSchema, classify.Eval)
	if err != nil {
		return Result{}, err
	}
	entryRaw, err := scenarioEntry(scRaw, ep, packKind)
	if err != nil {
		return Result{}, err
	}
	sources.Scenario = entryRaw

	// 5. the independent evaluator's records (evaluator-only)
	if sources.SeqEval, err = src.optional(odysNS, "eval-seq/SEQUENCE-EVALUATION.json", factoryeval.SequenceEvalSchema); err != nil {
		return Result{}, err
	}
	if sources.Intake, err = src.optional(odysNS, "eval-seq/INTAKE.json", factoryeval.IntakeSchema); err != nil {
		return Result{}, err
	}
	if sources.PostSealV2, err = src.optional(odysNS, factoryeval.PostSealV2Member, factoryeval.PostSealV2Schema); err != nil {
		return Result{}, err
	}
	if sources.GovSequence, err = src.optional(odysNS, "governance-seq/SEQUENCE-GOVERNANCE.json", factoryeval.GovSequenceSchema); err != nil {
		return Result{}, err
	}
	evalFiles := map[string][]byte{} // evaluator partition path under odys/ -> bytes
	evalSet := []approval.SourceDigest{}
	for rel, c := range src.roots[odysNS].classes {
		if c != classify.Eval {
			continue
		}
		b, err := src.file(odysNS, rel, "odys.evaluator-record", classify.Eval)
		if err != nil {
			return Result{}, err
		}
		evalFiles[rel] = b
		evalSet = append(evalSet, approval.SourceDigest{Path: rel, SHA256: sha256Hex(b)})
	}

	// 6. verify the Factory V2 records together (internal/factoryeval)
	parsed, err := factoryeval.Parse(sources, factoryeval.Expect{EpisodeID: ep, ArchiveSHA256: v.ArchiveSHA256, BrainViewSHA256: v.BrainViewSHA256,
		BrainView5sSHA256: v.BrainView5sSHA256})
	if err != nil {
		return Result{}, &Error{Code: EFactoryRefused, Detail: err.Error(), Cause: err}
	}
	// a 5 s view the dataset record does not name ARCHIVED (WITHHELD: it
	// failed verification against its raw record, or carries a privileged
	// value) never reaches the Brain partition
	// the independent evaluator's own post-seal leakage verdict is read, never only copied
	// without a sequence evaluation the verdict is NOT_VERIFIED, never
	// a pass: no 5 s view reaches the Brain partition (below), and a
	// SEALED_EXPORT whose source carries ODYS records refuses (step 9)
	// P5: a LEAK-VERDICT-V2 verdict (odys.post-seal-leakage.v2), which Parse
	// accepted only bound to this evaluation, view and truth, decides when
	// present (factoryeval.Parsed.PostSealOK); its ok:false refuses whatever
	// the recorded verdict says. Without one, today's rule exactly.
	postSealOK := false
	switch {
	case parsed.SeqEval == nil:
		checks = append(checks, evalplane.Check{Check: "lane D post-seal leakage check", Result: "NOT_VERIFIED",
			Detail: "the source has no lane D sequence evaluation, so there is no post-seal verdict to read: NOT_VERIFIED, and no 5 s view is exported"})
	case parsed.PostSealMalformed || parsed.PostSeal == nil:
		return Result{}, fail(EPostSealUnverified, "the sequence evaluation of %s has no readable leakage_post_seal.ok", ep)
	case parsed.PostSealV2 != nil && !*parsed.PostSealV2 && parsed.PostSealV2Record.Status == "NOT_VERIFIED":
		// A2: no hit, but the governance verdicts were not all scanned and bound: never a pass
		return Result{}, fail(EPostSealUnverified, "the separately versioned post-seal leakage verdict (%s, %s) of %s is NOT_VERIFIED: the governance verdicts were not all scanned and bound to the governance ledger; refused",
			factoryeval.PostSealV2Schema, factoryeval.PostSealV2Rule, ep)
	case parsed.PostSealV2 != nil && !*parsed.PostSealV2:
		return Result{}, fail(EPostSealLeak, "the separately versioned post-seal leakage verdict (%s, %s) of %s is ok:false: the chain counted a truth hit in the Brain-side data; refused, no exemption",
			factoryeval.PostSealV2Schema, factoryeval.PostSealV2Rule, ep)
	case parsed.PostSealV2 == nil && !*parsed.PostSeal:
		return Result{}, fail(EPostSealLeak, "the sequence evaluation's post-seal leakage check of %s is ok:false: the chain counted a truth hit in the Brain-side data; refused, no exemption", ep)
	case parsed.PostSealV2 != nil:
		postSealOK = true
		pass("lane D post-seal leakage check", fmt.Sprintf("the separately versioned post-seal verdict (%s, %s), bound to this sequence evaluation and its view, is ok:true; the evaluation's own leakage_post_seal.ok (%t) is kept as recorded",
			factoryeval.PostSealV2Schema, factoryeval.PostSealV2Rule, *parsed.PostSeal))
	default:
		postSealOK = true
		pass("lane D post-seal leakage check", "the sequence evaluation's leakage_post_seal.ok is true")
	}
	// the replay index names every pack view, withheld or not (step 7)
	packSHAs := pe.shas()
	// the verdict must be about the 5 s view itself (a 5 s evaluation
	// bound to the verified archive member), not only a true one
	cover5s := postSealOK && parsed.PostSealCovers5s(v.BrainView5sSHA256)
	export5s := parsed.Plane5s.Exported && pe.has5s() && cover5s
	// withheld5s: an ARCHIVED 5 s view the pack does not export (recorded
	// on the evaluator side); a view the record does not name ARCHIVED is
	// never exported anyway (its dataset status is the reason)
	withheld5s, withheldReason := "", ""
	switch {
	case packWithheld != "" && parsed.Plane5s.Exported:
		withheld5s, withheldReason = packWithheld, packReason
		pass("dual-cadence 5 s view withheld", "the dataset record names the 5 s view ARCHIVED, but the evidence pack does not export it ("+withheld5s+
			"): the 5 s view and its projection are withheld from the Brain partition; the chain's status and reason are recorded on the evaluator side only")
	case packWithheld != "":
		pass("evidence pack 5 s view", "the pack exports no 5 s view for this episode ("+packWithheld+")")
	case parsed.Plane5s.Exported && pe.has5s() && !cover5s:
		// the pack and the record would export it, but no
		// post-seal verdict covers it (none, or one about another view): the
		// view, its projection and its index block are withheld from the
		// Brain partition
		why := "the source has no lane D sequence evaluation"
		if parsed.SeqEval != nil {
			why = "lane D's sequence evaluation (" + parsed.SeqEval.Schema + ") is not a 5 s evaluation bound to this 5 s view, so its post-seal verdict does not cover it"
		}
		var ok bool
		if pe, ok = pe.without5s(PostSealNotVerified); !ok {
			return Result{}, fail(EPostSealUnverified, "the evidence pack's only view of %s is the 5 s view, and %s", ep, why)
		}
		withheld5s, withheldReason = PostSealNotVerified, why+": the post-seal leakage check of the 5 s view is NOT_VERIFIED"
		checks = append(checks, evalplane.Check{Check: "dual-cadence 5 s view withheld", Result: "NOT_VERIFIED",
			Detail: "the dataset record names the 5 s view ARCHIVED and the pack exports it, but no lane D post-seal verdict covers it (" + withheld5s +
				"): the 5 s view and its projection are withheld from the Brain partition"})
	}
	if pe.has5s() && !parsed.Plane5s.Exported {
		return Result{}, fail(EIdentityMismatch, "the evidence pack names the archive's 5 s view, which the dataset record states %s, not ARCHIVED", parsed.Plane5s.Status)
	}
	switch pl := parsed.Plane5s; {
	case pl.Exported:
		pass("dual-cadence dataset binding", "brainview_5s_status ARCHIVED; brainview_5s_sha256 is the archive's brain/brainview-5s.json")
	case pl.Status != "":
		pass("dual-cadence dataset binding", "brainview_5s_status "+pl.Status+": no 5 s view is exported (recorded reason shown on the evaluator origin)")
	}
	runDirSHA := sha256Hex(sources.StageSums)
	pass("stage seal and lifecycle", fmt.Sprintf("SHA256SUMS %s is the lifecycle's sealed evidence; content stamp and %d-event chain verified",
		runDirSHA[:16], len(parsed.Events)+len(parsed.EventsTail)))
	if parsed.SeqEval != nil {
		pass("identity chain", "lifecycle, sealed truth, dataset record, journals, world, guard, scenario entry and sequence evaluation agree")
	} else {
		pass("identity chain", "lifecycle, sealed truth, dataset record, journals, world, guard and scenario entry agree (the source has no sequence evaluation)")
	}

	// 7. the ODYS records: every BRAIN_DERIVED member re-verified by
	// odysrec, bound to this view, with no refusal
	var odys *odysrec.Set
	set, recs, govs, err := verifyODYS(src, ep, sha256Hex(ixRaw), o.AllowSynthetic, packSHAs, func(s *odysrec.Set) { odys = s })
	if err != nil {
		return Result{}, err
	}
	// MEDIUM-1: the evaluation's decision count is the verified Brain sequence's and decision records'
	if se := parsed.SeqEval; se != nil {
		n, found := odys.SequenceDecisions(se.Sequence.ContentSHA256)
		if err := parsed.CheckDecisionCount(n, found, odys.DecisionRecords()); err != nil {
			return Result{}, &Error{Code: EFactoryRefused, Detail: err.Error(), Cause: err}
		}
		if err := parsed.CheckGovSequence(odys.SequenceIdentity(se.Sequence.ContentSHA256)); err != nil { // M4
			return Result{}, &Error{Code: EFactoryRefused, Detail: err.Error(), Cause: err}
		}
	}
	odysSet := make([]approval.SourceDigest, 0, len(recs)+len(govs))
	for _, f := range append(append([]odysrec.FileRef(nil), recs...), govs...) {
		odysSet = append(odysSet, approval.SourceDigest{Path: odysSourcePath(f), SHA256: f.SHA256})
	}
	pass("ODYS records (odysrec)", fmt.Sprintf("%d records and %d governance verdicts schema-, rule-, seal- and binding-verified, 0 refused (set %s)",
		len(recs), len(govs), set))
	// the evaluator's copies of the records must be the Brain records
	if err := evaluatorCopies(evalFiles, recs); err != nil {
		return Result{}, err
	}
	ds := sha256Hex(sources.Dataset)

	sigs := factorySignatures(src, er, parsed)
	if o.PlanSources {
		if sigs == nil {
			sigs = []string{}
		}

		return Result{FactoryPlan: &approval.FactoryPlan{Schema: approval.FactoryConsumedSchema, ExportKind: approval.ExportKindFactoryEpisode,
			EpisodeID: ep, RunDirSHA256: runDirSHA, ArchiveSHA256: v.ArchiveSHA256, DatasetRecordSHA256: ds,
			ODYSRecordSetSHA256: approval.SetDigest(odysSet), EvaluationRecordSetSHA256: approval.SetDigest(evalSet),
			SyntheticSignatures: sigs, Sources: src.consumed()}}, nil
	}

	// 8. the operator approval, against the bytes verified
	approvalProv := evalplane.ApprovalProvenance{Status: "NOT_PROVIDED", Statement: "no operator approval was given for this export"}
	if ap != nil {
		act := approval.FactoryActual{EpisodeID: ep, EvidenceRootAuthorizationSHA256: er.authSHA, RunDirSHA256: runDirSHA, ArchiveSHA256: v.ArchiveSHA256,
			DatasetRecordSHA256: ds, ODYSRecordSetSHA256: approval.SetDigest(odysSet), EvaluationRecordSetSHA256: approval.SetDigest(evalSet),
			ConsumedSources: src.consumed(), Destination: out, ClassificationSHA256: sha256Hex(clsRaw)}
		if err := ap.Approval.Check(act); err != nil {
			return Result{}, approvalFail(err)
		}
		a, k := ap.Approval, ap.Key
		approvalProv = evalplane.ApprovalProvenance{Status: "VERIFIED", ApprovalID: a.ApprovalID, KeyID: k.KeyID, KeyPurpose: k.Purpose,
			Operator: a.Operator, ApprovalSHA256: ap.SHA256, TrustAnchorSHA256: anchorSHA, ExpiresAt: a.ExpiresAt, Statement: approval.Statement}
		pass("operator approval", fmt.Sprintf("%s signed by %s key %s; episode, run directory, archive, dataset record, ODYS and evaluation record sets, %d consumed sources, destination and classification bound",
			a.ApprovalID, k.Purpose, k.KeyID, len(a.ConsumedSources)))
	}

	// 9. kind, from provenance only
	kind, reason, err := decideFactoryKind(sigs, o.AllowSynthetic, ap)
	if err != nil {
		return Result{}, err
	}
	// a source that carries ODYS records for the episode but omits the
	// sequence evaluation is a partial record set; as a SEALED_EXPORT it
	// never skips the post-seal check. A source with no ODYS records at all
	// is unchanged.
	laneD := len(evalFiles)
	if sources.Intake != nil || sources.GovSequence != nil {
		laneD++
	}
	if err := postSealGate(kind, ep, parsed.SeqEval != nil, len(recs), len(govs), laneD); err != nil {
		return Result{}, err
	}
	if kind == bundle.KindSealedExport {
		limit := o.MaxRealBrainViewBytes
		if limit <= 0 {
			limit = 64 << 20
		}
		if v.BrainViewSize > limit {
			return Result{}, fail(EResourceLimit, "max_real_brainview_bytes: the BrainView is %d bytes; real evidence above %d bytes is refused", v.BrainViewSize, limit)
		}
		if export5s && v.BrainView5sSize > limit {
			return Result{}, fail(EResourceLimit, "max_real_brainview_bytes: the BRAIN_5S view is %d bytes; real evidence above %d bytes is refused", v.BrainView5sSize, limit)
		}
	}
	if err := expired("the oracle"); err != nil {
		return Result{}, err
	}
	oracleProv := evalplane.OracleProvenance{Status: "NOT_RUN", Results: []evalplane.Check{}}
	if o.OracleBin != "" {
		t := time.Now()
		oracleProv, err = runOracleOn(o.OracleBin, kind, []oracleItem{{label: "episode", arenaID: ep, verified: v,
			dir: filepath.Join(src.roots[fx].dir, filepath.FromSlash(storeRel), "episodes", ep)}})
		stats.OracleTime = time.Since(t)
		if err != nil {
			return Result{}, err
		}
	} else if kind == bundle.KindSealedExport {
		return Result{}, fail(EOracleRequired, "a non-synthetic export needs the pinned oracle (--oracle-bin): SEALED_EXPORT requires independent verification")
	}
	if ap != nil {
		switch want := ap.Approval.Policy.OracleArenaRevision; {
		case oracleProv.Status != "PASS":
			pass("approval oracle policy", "not exercised: the pinned oracle was not run (synthetic export)")
		case oracleProv.ArenaRevision != want:
			return Result{}, fail(EApprovalMismatch, "the oracle was built from arena %s, the approval names %s", oracleProv.ArenaRevision, want)
		default:
			pass("approval oracle policy", "oracle built from the approved arena revision "+want)
		}
	}

	// 10. the Brain partition, then the pre-seal truth-token scan of every
	// Brain byte (projection, view, index, records, manifest)
	origin := "SEALED_ARCHIVE"
	if kind == bundle.KindSyntheticTest {
		origin = "SYNTHETIC_FIXTURE"
	}
	sd := &slotData{slot: "episode", proj: proj, verified: v}
	if err := projected(sd, origin); err != nil {
		return Result{}, err
	}
	var sd5 *slotData
	if export5s {
		if sd5, err = projected5s(proj5, v, origin); err != nil {
			return Result{}, err
		}
		if sd5.window.DurationS != sd.window.DurationS {
			return Result{}, fail(EIdentityMismatch, "the 5 s view's window (%v s) is not the 15 s view's (%v s)", sd5.window.DurationS, sd.window.DurationS)
		}
	}
	if err := expired("writing the bundle"); err != nil {
		return Result{}, err
	}
	w, err := bundle.NewWriter(out)
	if err != nil {
		return Result{}, fail(EOutputOverlap, "%v", err)
	}
	tokens := parsed.TruthTokensFor(export5s)
	// the scoped rules' bundle context: the arena episode id and the
	// whole-second instants the exported view itself holds
	viewSeconds := map[string]bool{}
	var lattices []factoryeval.ViewLattice
	for _, pv := range pe.views {
		vb, err := os.ReadFile(staged[pv.bundleName])
		if err != nil {
			return Result{}, err
		}
		for k := range factoryeval.ViewSeconds(vb) {
			viewSeconds[k] = true
		}
		// the model-record lattice rule's time base: this staged view, by
		// the sha256 the archive and the evidence pack verified (pv.sha)
		l, err := factoryeval.NewViewLattice(pv.sha, vb)
		if err != nil {
			return Result{}, fail(EIdentityMismatch, "%v", err)
		}
		lattices = append(lattices, l)
	}
	scanner := factoryeval.NewScanner(tokens).Context(ep, viewSeconds).WithModelLattice(lattices...)
	var brainBytes int64
	var hits []string
	brainFiles := 0
	scan := func(name string, b []byte) {
		brainBytes += int64(len(b))
		brainFiles++
		for _, h := range scanner.Scan(factoryeval.MemberOf(name), b) {
			hits = append(hits, name+": "+h)
		}
	}
	episodes := []*slotData{sd}
	if sd5 != nil {
		episodes = append(episodes, sd5)
	}
	for _, e := range episodes {
		for _, f := range e.brainFiles {
			rel := "episodes/" + e.odysID + "/" + f.Name
			b, err := os.ReadFile(f.Path)
			if err != nil {
				return Result{}, err
			}
			scan(rel, b)
			if err := w.AddFile(bundle.PartitionBrain, rel, f.Path, f.SHA256); err != nil {
				return Result{}, err
			}
		}
	}
	var viewMember, viewMember5s string
	for _, pv := range pe.views {
		member := odysrec.BundleODYSDir + "/" + pv.bundleName
		vb, err := os.ReadFile(staged[pv.bundleName])
		if err != nil {
			return Result{}, err
		}
		scan(member, vb)
		vb = nil
		if err := w.AddFile(bundle.PartitionBrain, member, staged[pv.bundleName], pv.sha); err != nil {
			return Result{}, err
		}
		if pv.nested {
			viewMember5s = member
		} else {
			viewMember = member
		}
	}
	state := providers.DataReplay
	if kind == bundle.KindSyntheticTest {
		state = providers.DataSynthetic
	}
	bixEntry, err := bundleIndexEntry(pe)
	if err != nil {
		return Result{}, err
	}
	ixm := map[string]any{"schema": odysrec.IndexBundle, "data_state": state, "pack_kind": packKind, "exporter": Exporter,
		"source": "odys-export FACTORY_V2_EPISODE: each view is a sealed CP6 archive BRAIN member, sha256-identical to the evidence pack copy",
		"source_index_sha256": sha256Hex(ixRaw), "episodes": []json.RawMessage{bixEntry}}
	if o.EvidenceLabel != "" {
		ixm["evidence_label"] = o.EvidenceLabel
	}
	if o.EvidenceClass != "" {
		ixm["evidence_class"] = o.EvidenceClass
	}
	bix, err := encode(ixm)
	if err != nil {
		return Result{}, err
	}
	scan(odysrec.BundleIndexFile, bix)
	if err := w.Add(bundle.PartitionBrain, odysrec.BundleIndexFile, bix); err != nil {
		return Result{}, err
	}
	man := bundle.BrainODYS{Index: odysrec.BundleIndexFile, View: viewMember, View5s: viewMember5s, Records: []string{}, Governance: []string{}}
	for _, f := range append(append([]odysrec.FileRef(nil), recs...), govs...) {
		srcRel := odysSourcePath(f)
		b, err := src.file(odysNS, srcRel, f.Contract, classify.BrainDerived)
		if err != nil {
			return Result{}, err
		}
		if sha256Hex(b) != f.SHA256 {
			return Result{}, fail(ESealMismatch, "%s%s changed after verification", odysNS, srcRel)
		}
		if withheld5s == PostSealNotVerified && bytes.Contains(b, []byte(v.BrainView5sSHA256)) {
			return Result{}, fail(EPostSealUnverified, "%s%s cites the 5 s view, which is withheld for want of a lane D post-seal verdict covering it", odysNS, srcRel)
		}
		member := odysrec.BundleRecordsDir + "/" + f.Path
		if f.Kind == "governance" {
			member = odysrec.BundleGovernanceDir + "/" + f.Path
			man.Governance = append(man.Governance, member)
		} else {
			man.Records = append(man.Records, member)
		}
		scan(member, b)
		if err := w.Add(bundle.PartitionBrain, member, b); err != nil {
			return Result{}, err
		}
	}
	sort.Strings(man.Records)
	sort.Strings(man.Governance)
	brainEps, ep5 := []string{sd.odysID}, ""
	if sd5 != nil {
		ep5 = sd5.odysID
		brainEps = append(brainEps, ep5)
		sort.Strings(brainEps)
	}
	bm, _ := encode(bundle.BrainManifest{Schema: bundle.BrainManifestSchema, Synthetic: kind == bundle.KindSyntheticTest, Episodes: brainEps,
		ExportKind: bundle.ExportKindFactoryEpisode, ODYS: &man, Episode5s: ep5})
	scan("BRAIN-MANIFEST.json", bm)
	if err := w.Add(bundle.PartitionBrain, "BRAIN-MANIFEST.json", bm); err != nil {
		return Result{}, err
	}
	if len(hits) > 0 {
		return Result{}, fail(ELeakDetected, "evaluator truth found in the Brain partition: %s", strings.Join(hits, ", "))
	}
	quotedTokens, quoted := scanner.ViewQuoted()
	keyExempted := scanner.KeyExempted()
	latOcc, latMembers, latTruth := scanner.ModelLatticeExempted()
	pass("Brain partition truth-token scan", fmt.Sprintf("%d tokens in 6 spellings, %d short codes as whole tokens and %d sample-spelled instants over %d files, 0 hits; "+
		"view-quoted rule: %d raw occurrence(s) of %d whole-second instant(s) the view holds, quoted by Brain decision/trace records, exempted (raw hits before that rule: %d); "+
		"connector-key rule: %d governance connector_request.correlation.experiment_id key(s) equal to this episode id exempted; %d 5 s lattice spelling(s) scoped to metric sample times; "+
		"model-lattice rule: %d exact window.from/window.to/observed_through value(s) in %d ODYS model record(s), each proven to be the bound view's own FIXED_GRID window instant (view window.start + index x 15 s) or one of its metric sample times, exempted; "+
		"TIMING SIDE CHANNEL DISCLOSED: %d distinct exempted value(s) coincide with evaluator-private fault-schedule instants (the Factory schedules fault actions on the view's lattice; the evaluator's side_channel), so this episode is NON_BLIND and no blind claim may rest on it",
		len(tokens.Long), len(tokens.Short), len(tokens.Grid), brainFiles, quoted, quotedTokens, quoted, keyExempted, len(tokens.GridSample), latOcc, latMembers, latTruth))

	// 11. the evaluator partition: the verified sources verbatim
	evRec := map[string]string{}
	addEval := func(role, rel string, b []byte) error {
		if b == nil {
			return nil
		}
		evRec[role] = rel

		return w.Add(bundle.PartitionEvaluator, rel, b)
	}
	for _, x := range []struct {
		role, rel string
		b         []byte
	}{{"lifecycle", "factory/lifecycle/EPISODE.json", sources.Lifecycle}, {"events", "factory/lifecycle/EVENTS.jsonl", sources.Events},
		{"stage_sums", "factory/run/SHA256SUMS", sources.StageSums}, {"truth", "factory/archive/truth.json", sources.Truth},
		{"dataset", "factory/run/dataset.json", sources.Dataset}, {"world", "factory/run/world-" + sources.WorldDigest + ".json", sources.World},
		{"guard_ledger", "factory/run/GUARD-LEDGER.jsonl", sources.GuardLedger}, {"guard_result", "factory/run/GUARD-RESULT.json", sources.GuardResult},
		{"scenario", "factory/SCENARIO-ENTRY.json", sources.Scenario}} {
		if err := addEval(x.role, x.rel, x.b); err != nil {
			return Result{}, err
		}
	}
	for id, b := range sources.Journals {
		if err := addEval("journal:"+id, "factory/run/journal/"+id+".json", b); err != nil {
			return Result{}, err
		}
	}
	for rel, b := range evalFiles {
		if err := addEval("odys:"+rel, "odys/"+rel, b); err != nil {
			return Result{}, err
		}
	}
	em := evalplane.Manifest{Schema: evalplane.EvalManifestSchema, Synthetic: kind == bundle.KindSyntheticTest, Cases: []evalplane.Case{},
		ExportKind: bundle.ExportKindFactoryEpisode, Factory: &evalplane.FactoryManifest{EpisodeID: sd.odysID, ArenaEpisodeID: ep, Sources: evRec,
			ArchiveSHA256: v.ArchiveSHA256, BrainViewSHA256: v.BrainViewSHA256, TruthSeal: v.TruthSeal,
			BrainView5sSHA256: v.BrainView5sSHA256, EpisodeID5s: ep5, EvidenceLabel: o.EvidenceLabel, EvidenceClass: o.EvidenceClass,
			BrainView5sWithheld: withheld5s, BrainView5sWithheldReason: withheldReason}}
	emb, err := encode(em)
	if err != nil {
		return Result{}, err
	}
	if err := w.Add(bundle.PartitionEvaluator, "EVAL-MANIFEST.json", emb); err != nil {
		return Result{}, err
	}
	sort.Slice(src.refs, func(i, j int) bool { return src.refs[i].Path < src.refs[j].Path })
	if sigs == nil {
		sigs = []string{}
	}
	prov := evalplane.ExportProvenance{Schema: evalplane.ProvenanceSchema, BundleKind: kind, KindReason: reason, SyntheticSignatures: sigs,
		Exporter: Exporter, ClassificationSHA: sha256Hex(clsRaw), Sources: src.refs, StageSeals: []evalplane.Check{{Check: "stage seal run/state",
			Result: "PASS", Detail: fmt.Sprintf("%d consumed run records verified against SHA256SUMS (%s), the lifecycle's sealed evidence", len(parsed.Journals)+2, runDirSHA[:16])}},
		Checks: checks, Oracle: oracleProv, RealProductionParity: "FACTORY_V2_EPISODE: the pinned oracle verified this archive; no Day 9 case is involved",
		Approval: approvalProv, ExportKind: bundle.ExportKindFactoryEpisode,
		Archives: []evalplane.ArchiveProvenance{{EpisodeID: sd.odysID, ArenaEpisodeID: ep, ArchiveSHA256: v.ArchiveSHA256, TruthSeal: v.TruthSeal,
			BrainViewSHA: v.BrainViewSHA256, MemberCount: len(v.Digests) + 1, BrainView5sSHA: v.BrainView5sSHA256, EpisodeID5s: ep5}}}
	if ap != nil {
		if err := w.Add(bundle.PartitionEvaluator, ApprovalMember, ap.Raw); err != nil {
			return Result{}, err
		}
	}
	pb, err := encode(prov)
	if err != nil {
		return Result{}, err
	}
	if err := w.Add(bundle.PartitionEvaluator, "PROVENANCE.json", []byte(evalplane.Redact(string(pb)))); err != nil {
		return Result{}, err
	}
	if ap != nil {
		if d := approval.DiffConsumed(ap.Approval.ConsumedSources, src.consumed()); d != "" {
			return Result{}, fail(EApprovalMismatch, "consumed sources changed during the export: %s", d)
		}
	}
	id, err := w.Seal(kind, Exporter)
	if err != nil {
		return Result{}, err
	}
	stats.SourceFiles = total
	stats.RecordBytes = src.recBytes
	stats.BrainBytes = brainBytes
	stats.Total = time.Since(start)
	if s := stats.ArchiveRead.Seconds(); s > 0 {
		stats.ThroughputMBPerSec = float64(int64(float64(stats.DecompressedBytes)/1e6/s*10)) / 10
	}

	return Result{BundleID: id, Kind: kind, Out: out, Episodes: brainEps, Provenance: prov, Stats: stats}, nil
}

func arenaEpisodeID(s string) bool { return arenafmt.ValidEpisodeID(s) && len(s) == 23 && strings.HasPrefix(s, "ep-") }

// odysSourcePath is the odys: source path of a verified record or verdict.
func odysSourcePath(f odysrec.FileRef) string {
	if f.Kind == "governance" {
		return "governance-seq/" + f.Path
	}

	return f.Path
}

// verifyODYS runs odysrec over exactly the BRAIN_DERIVED members of the
// odys: root, with the pack's replay index; any refusal refuses the export.
func verifyODYS(src *factorySource, ep, indexSHA string, allowSynthetic bool, viewSHAs []string, keep func(*odysrec.Set)) (string, []odysrec.FileRef, []odysrec.FileRef, error) {
	r := src.roots[odysNS]
	include := func(kind, rel string) bool {
		if kind == "governance" {
			rel = "governance-seq/" + rel
		}

		return r.classes[rel] == classify.BrainDerived
	}
	o := odysrec.Options{RecordsDir: r.dir, Include: include, AllowSynthetic: allowSynthetic,
		ReplayIndexes: []string{filepath.Join(src.roots[packNS].dir, "brain", "BRAIN-INDEX.json")},
		IndexEpisodes: func(id string) bool { return id == ep }}
	if _, err := os.Stat(filepath.Join(r.dir, "governance-seq")); err == nil {
		o.GovernanceDir = filepath.Join(r.dir, "governance-seq")
	}
	// the governance walk is rooted at governance-seq: records must not be
	// read twice, so the records walk skips it
	recInclude := o.Include
	o.Include = func(kind, rel string) bool {
		if kind == "records" && strings.HasPrefix(rel, "governance-seq/") {
			return false
		}

		return recInclude(kind, rel)
	}
	set, err := odysrec.Load(o)
	if err != nil {
		return "", nil, nil, fail(ERecordRefused, "ODYS records: %v", err)
	}
	if set.Refused() > 0 {
		return "", nil, nil, fail(ERecordRefused, "ODYS records refused by odysrec: %s", strings.Join(set.RefusalLog(), "; "))
	}
	if set.IntegrityFailed() {
		return "", nil, nil, fail(ERecordRefused, "a cited BrainView changed while excerpts were resolved")
	}
	if vs, want := sortedCopy(set.Views()), sortedCopy(viewSHAs); strings.Join(vs, ",") != strings.Join(want, ",") {
		return "", nil, nil, fail(EIdentityMismatch, "the replay index must name exactly this episode's view(s)")
	}
	if set.IndexSHA256() != indexSHA {
		return "", nil, nil, fail(ESealMismatch, "the replay index changed during the export")
	}
	var recs, govs []odysrec.FileRef
	for _, f := range set.Files() {
		if f.Kind == "governance" {
			govs = append(govs, f)
		} else {
			recs = append(recs, f)
		}
	}
	want := 0
	for rel, c := range r.classes {
		if c == classify.BrainDerived {
			want++
			_ = rel
		}
	}
	if len(recs)+len(govs) != want {
		return "", nil, nil, fail(ERecordRefused, "%d BRAIN_DERIVED members, %d verified", want, len(recs)+len(govs))
	}
	for _, f := range append(append([]odysrec.FileRef(nil), recs...), govs...) {
		rel := odysSourcePath(f)
		src.read[odysNS+rel] = f.SHA256
		src.refs = append(src.refs, evalplane.SourceRef{Path: path.Join(r.rel, rel), SHA256: f.SHA256, Schema: f.Contract})
	}
	sum := sha256.Sum256([]byte(fmt.Sprint(set.Summary())))
	keep(set)

	return hex.EncodeToString(sum[:])[:16], recs, govs, nil
}

// evaluatorCopies requires the independent evaluator's copies of the decision records
// (eval-seq/*.DECISION.v2.json, *.TRACE.v1.json, SEQUENCE.v1.json) to be
// byte-identical to Brain records that odysrec verified.
func evaluatorCopies(evalFiles map[string][]byte, recs []odysrec.FileRef) error {
	verified := map[string]bool{}
	for _, f := range recs {
		verified[f.SHA256] = true
	}
	for rel, b := range evalFiles {
		base := path.Base(rel)
		if strings.HasPrefix(rel, "eval-seq/") && (strings.HasSuffix(base, ".DECISION.v2.json") || strings.HasSuffix(base, ".TRACE.v1.json") || base == "SEQUENCE.v1.json") {
			if !verified[sha256Hex(b)] {
				return fail(EIdentityMismatch, "odys:%s is not byte-identical to a verified Brain record", rel)
			}
		}
	}

	return nil
}

func sortedCopy(xs []string) []string {
	out := append([]string(nil), xs...)
	sort.Strings(out)

	return out
}

// scenarioEntry wraps the one SCENARIOS.json entry of ep.
func scenarioEntry(raw []byte, ep, packKind string) ([]byte, error) {
	var sc struct {
		Schema    string            `json:"schema"`
		Scenarios []json.RawMessage `json:"scenarios"`
	}
	if err := factoryeval.Exact(raw, &sc); err != nil { // MEDIUM-2
		return nil, fail(ERecordRefused, "pack:evaluator/SCENARIOS.json: %v", err)
	}
	if err := json.Unmarshal(raw, &sc); err != nil || sc.Schema != factoryeval.ScenariosSchema {
		return nil, fail(ERecordRefused, "pack:evaluator/SCENARIOS.json is not a %s record", factoryeval.ScenariosSchema)
	}
	var entry json.RawMessage
	for _, e := range sc.Scenarios {
		var x struct {
			EpisodeID string `json:"episode_id"`
		}
		if err := factoryeval.Exact(e, &x); err != nil {
			return nil, fail(ERecordRefused, "pack:evaluator/SCENARIOS.json entry: %v", err)
		}
		if json.Unmarshal(e, &x) == nil && x.EpisodeID == ep {
			if entry != nil {
				return nil, fail(EIdentityMismatch, "SCENARIOS.json names %s twice", ep)
			}
			entry = e
		}
	}
	if entry == nil {
		return nil, fail(EMissingRecord, "SCENARIOS.json has no entry for %s", ep)
	}

	return encode(map[string]any{"schema": factoryeval.ScenarioEntrySchema, "scenarios_sha256": sha256Hex(raw), "pack_kind": packKind, "entry": entry})
}

// copyHashed streams rel out of root into dst (when set) and returns its
// sha256 and size; the source is only read.
func copyHashed(root *os.Root, rel, dst string) (string, int64, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	var w io.Writer = h
	var out *os.File
	if dst != "" {
		if out, err = os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err != nil {
			return "", 0, err
		}
		defer out.Close()
		w = io.MultiWriter(h, out)
	}
	n, err := io.Copy(w, io.LimitReader(f, odysrec.MaxBrainViewBytes+1))
	if err != nil {
		return "", 0, err
	}
	if n > odysrec.MaxBrainViewBytes {
		return "", 0, fmt.Errorf("larger than %d bytes", odysrec.MaxBrainViewBytes)
	}
	if out != nil {
		if err := out.Close(); err != nil {
			return "", 0, err
		}
	}

	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// factorySignatures lists every synthetic signature of a factory source.
func factorySignatures(src *factorySource, er evidenceRoot, p *factoryeval.Parsed) []string {
	var out []string
	for _, ns := range []string{factoryNS, odysNS, packNS} {
		if _, ok := src.roots[ns].classes[syntheticMarkerFile]; ok {
			out = append(out, "marker "+ns+syntheticMarkerFile)
		}
	}
	if strings.Contains(er.auth.AuthorizedBy, syntheticGenerator) {
		out = append(out, "evidence root authorized by "+syntheticGenerator)
	}
	if strings.HasPrefix(p.Truth.PlanID, syntheticPlanPrefix) {
		out = append(out, "plan_id "+p.Truth.PlanID)
	}
	if p.Truth.World.GeneratorSHA == syntheticGenerator {
		out = append(out, "generator "+syntheticGenerator)
	}
	if strings.HasPrefix(p.Scenario.Entry.CampaignID, syntheticPlanPrefix) {
		out = append(out, "campaign "+p.Scenario.Entry.CampaignID)
	}
	if strings.HasPrefix(p.Lifecycle.ExperimentID, syntheticPlanPrefix) {
		out = append(out, "experiment "+p.Lifecycle.ExperimentID)
	}

	return out
}

// postSealGate refuses a SEALED_EXPORT whose source carries ODYS
// records for ep (Brain records, governance verdicts or other independent-evaluator
// evaluator files) but no sequence evaluation of the independent evaluator: a partial record set
// never skips the post-seal check. A source with no ODYS records at all, and
// a SYNTHETIC_TEST (whose 5 s view is withheld instead), pass.
func postSealGate(kind, ep string, seqEval bool, records, governance, laneD int) error {
	if kind != bundle.KindSealedExport || seqEval || records+governance+laneD == 0 {
		return nil
	}

	return fail(EPostSealUnverified, "the source carries ODYS records for %s (%d records, %d governance verdicts, %d lane D evaluator files) but no lane D sequence evaluation: the post-seal leakage check cannot be verified; refused",
		ep, records, governance, laneD)
}

// decideFactoryKind is decideKind for a factory approval: a synthetic
// signature always gives SYNTHETIC_TEST; otherwise SEALED_EXPORT needs a
// verified approval whose key has the required purpose (OPERATOR).
func decideFactoryKind(sigs []string, allowSynthetic bool, ap *approval.FactoryVerified) (kind, reason string, err error) {
	want := factoryApprovalPurpose()
	switch {
	case len(sigs) > 0 && !allowSynthetic:
		return "", "", fail(ESyntheticMislabeled, "the source carries synthetic signatures (%s); it can only be exported, with --allow-synthetic, as SYNTHETIC_TEST", strings.Join(sigs, "; "))
	case len(sigs) > 0:
		return bundle.KindSyntheticTest, "synthetic signatures in the source: never upgraded to SEALED_EXPORT", nil
	case ap == nil:
		return "", "", fail(EApprovalRequired, "the source carries no synthetic signature, so it can only become SEALED_EXPORT, which requires a signed operator approval (--approval, --trust-anchor)")
	case ap.Key.Purpose != want:
		return "", "", fail(EUntrustedKey, "approval key %s has purpose %s; only an %s key can authorize a SEALED_EXPORT", ap.Key.KeyID, ap.Key.Purpose, want)
	case ap.Approval.Policy.AllowedKind != bundle.KindSealedExport:
		return "", "", fail(EApprovalMismatch, "the approval does not allow %s", bundle.KindSealedExport)
	}
	reason = "operator-approved FACTORY_V2_EPISODE source (signature verified), complete verification chain and pinned-oracle parity on the archive"
	if want == approval.PurposeTest {
		reason = "TEST AUTHORITY: a FACTORY_V2_EPISODE source approved with a disposable TEST-purpose key (only a TEST deployment serves it); complete verification chain and pinned-oracle parity on the archive"
	}

	return bundle.KindSealedExport, reason, nil
}
