// Package export is the read-only ODYS exporter: it turns one completed
// case, from an operator-authorized isolated evidence copy, into an ODYS
// Evidence Bundle with physically separate Brain and evaluator partitions.
//
// The exporter only reads its source (os.Root, read-only handles); the
// pinned arena oracle, when used, runs on an ODYS-owned scratch copy. The
// bundle kind is decided here, from verified provenance only: any synthetic
// signature makes the bundle SYNTHETIC_TEST, and SEALED_EXPORT requires the
// complete verification chain including the pinned oracle. No caller field
// can set or upgrade the kind. Every refusal carries a stable code
// (docs/EXPORT.md).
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
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/classify"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/oracle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/science"
)

// Exporter identifies this exporter in every bundle it writes.
const Exporter = "odys-export/v1"

// Stable refusal codes (docs/EXPORT.md). Archive and record codes come from
// internal/archive and internal/science.
const (
	EProtectedSource      = "E_PROTECTED_SOURCE"
	EOutputOverlap        = "E_OUTPUT_OVERLAP"
	EUnclassifiedPath     = "E_UNCLASSIFIED_PATH"
	EUnsafeSource         = "E_UNSAFE_SOURCE"
	ESealMismatch         = "E_STAGE_SEAL_MISMATCH"
	EUnsealedEvidence     = "E_UNSEALED_EVIDENCE"
	EMissingRecord        = "E_MISSING_RECORD"
	EIdentityMismatch     = "E_IDENTITY_MISMATCH"
	EUnbalancedCase       = "E_UNBALANCED_CASE"
	EWindowMismatch       = "E_WINDOW_MISMATCH"
	EStepIrregular        = "E_STEP_IRREGULAR"
	ELeakDetected         = "E_LEAK_DETECTED"
	ESyntheticMislabeled  = "E_SYNTHETIC_MISLABELED"
	EOracleRequired       = "E_ORACLE_REQUIRED"
	EOracleMismatch       = "E_ORACLE_MISMATCH"
	EResourceLimit        = "E_RESOURCE_LIMIT"
	EApprovalRequired     = "E_APPROVAL_REQUIRED"
	EApprovalInvalid      = "E_APPROVAL_INVALID"
	EApprovalMismatch     = "E_APPROVAL_MISMATCH"
	EUntrustedKey         = "E_UNTRUSTED_KEY"
	EArchiveRefused       = "E_ARCHIVE_REFUSED"
	ERecordRefused        = "E_RECORD_REFUSED"
	maxRecordBytes        = 64 << 20
	recordSourceNamespace = "record:"
	caseSourceNamespace   = "case:"
	stageSeal             = "SHA256SUMS"
	syntheticPlanPrefix   = "odys-synthetic"
	syntheticGenerator    = "odys-synth"
	syntheticDetailMarker = "SYNTHETIC FIXTURE"
	syntheticMarkerFile   = "ODYS-SYNTHETIC-SOURCE.json"
	realProductionParity  = "PENDING (B-1): real-production replay and oracle parity require an operator-approved sealed evidence export"
)

// ApprovalMember is the evaluator-partition copy of the operator approval.
const ApprovalMember = "APPROVAL.json"

// decideKind decides the bundle kind from provenance only. A synthetic
// signature always yields SYNTHETIC_TEST: no approval, key or policy field
// can change that. Without any signature the source is exported only as
// SEALED_EXPORT, and only under a verified approval signed by an OPERATOR
// key; an untrusted tree is never treated as production-authorized. (The
// pinned oracle is required after this decision.)
func decideKind(sigs []string, allowSynthetic bool, ap *approval.Verified) (kind, reason string, err error) {
	switch {
	case len(sigs) > 0 && !allowSynthetic:
		return "", "", fail(ESyntheticMislabeled, "the source carries synthetic signatures (%s); it can only be exported, with --allow-synthetic, as SYNTHETIC_TEST", strings.Join(sigs, "; "))
	case len(sigs) > 0:
		return bundle.KindSyntheticTest, "synthetic signatures in the source: never upgraded to SEALED_EXPORT", nil
	case ap == nil:
		return "", "", fail(EApprovalRequired, "the source carries no synthetic signature, so it can only become SEALED_EXPORT, which requires a signed operator approval (--approval, --trust-anchor)")
	case ap.Key.Purpose != approval.PurposeOperator:
		return "", "", fail(EUntrustedKey, "approval key %s has purpose %s; only an OPERATOR key can authorize a SEALED_EXPORT", ap.Key.KeyID, ap.Key.Purpose)
	case ap.Approval.Policy.AllowedKind != bundle.KindSealedExport:
		return "", "", fail(EApprovalMismatch, "the approval does not allow %s", bundle.KindSealedExport)
	}

	return bundle.KindSealedExport, "operator-approved source (signature verified), complete verification chain and pinned-oracle parity on every archive", nil
}

// consumed is the canonical consumed-source manifest: every file read,
// by path relative to the evidence root, sorted.
func consumed(src *source) []approval.SourceDigest {
	out := make([]approval.SourceDigest, 0, len(src.refs))
	for _, r := range src.refs {
		out = append(out, approval.SourceDigest{Path: r.Path, SHA256: r.SHA256})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })

	return out
}

// realEvidenceSize bounds real evidence: a SEALED_EXPORT BrainView above
// limit (--max-real-brainview-bytes, default resource.LargeRealEvidenceBytes)
// is refused. Streaming verification and projection bound memory
// independently of size (G4); raising the default awaits Command Center
// acceptance of the measured evidence.
func realEvidenceSize(kind string, slots []*slotData, limit int64) error {
	if kind != bundle.KindSealedExport {
		return nil
	}
	if limit <= 0 {
		limit = resource.LargeRealEvidenceBytes
	}
	for _, sd := range slots {
		if n := sd.verified.BrainViewSize; n > limit {
			return fail(EResourceLimit, "max_real_brainview_bytes: %s BrainView is %d bytes; real evidence above %d bytes is refused (--max-real-brainview-bytes)",
				sd.slot, n, limit)
		}
	}

	return nil
}

// Error is a typed export refusal. Cause is the archive or record refusal
// underneath, when there is one.
type Error struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Cause  error  `json:"-"`
}

func (e *Error) Error() string { return fmt.Sprintf("odys-export: %s: %s", e.Code, e.Detail) }

// Unwrap exposes the archive or record refusal.
func (e *Error) Unwrap() error { return e.Cause }

func fail(code, format string, args ...any) *Error {
	return &Error{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// CodeOf returns the export code of err ("" if untyped).
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}

	return ""
}

// Options configure one export. There is deliberately no field that sets
// the bundle kind.
type Options struct {
	EvidenceRoot   string
	CaseRoot       string
	CaseResult     string
	Disclosure     string
	Out            string
	ProtectedRoots []string
	Classification string
	// AllowSynthetic accepts a synthetic source; the result is always
	// SYNTHETIC_TEST.
	AllowSynthetic bool
	// OracleBin is the pinned oracle bin directory (scripts/build-oracle.sh).
	OracleBin string
	Limits    archive.Limits
	// Approval is the operator's signed approval file and TrustAnchor the
	// operator trust anchor, held outside the evidence copy. A source
	// without synthetic signatures is exported only with both.
	Approval    string
	TrustAnchor string
	// TrustAnchorSHA256 pins the trust anchor's identity; it comes from
	// operator configuration, never from the evidence copy.
	TrustAnchorSHA256 string
	// PlanSources verifies the source without writing anything and returns
	// the consumed-source manifest the operator reviews and signs.
	PlanSources bool
	// Now is the clock for approval validity (default time.Now).
	Now func() time.Time
	// Timeout bounds the whole export (default 30 minutes); it is checked
	// between stages and an expired export writes nothing.
	Timeout time.Duration
	// MaxRealBrainViewBytes bounds a SEALED_EXPORT BrainView (default
	// resource.LargeRealEvidenceBytes).
	MaxRealBrainViewBytes int64
}

// Stats are export measurements.
type Stats struct {
	SourceFiles        int           `json:"source_files"`
	CompressedBytes    int64         `json:"archive_compressed_bytes"`
	DecompressedBytes  int64         `json:"archive_decompressed_bytes"`
	BrainViewBytes     int64         `json:"brainview_bytes"`
	RecordBytes        int64         `json:"record_bytes"`
	BrainBytes         int64         `json:"brain_partition_bytes"`
	EvaluatorBytes     int64         `json:"evaluator_partition_bytes"`
	ArchiveRead        time.Duration `json:"archive_read_ns"`
	OracleTime         time.Duration `json:"oracle_ns"`
	Total              time.Duration `json:"total_ns"`
	ThroughputMBPerSec float64       `json:"archive_throughput_mb_per_s"`
}

// Result describes a written bundle.
type Result struct {
	BundleID   string                     `json:"bundle_id"`
	Kind       string                     `json:"bundle_kind"`
	Out        string                     `json:"out"`
	Episodes   []string                   `json:"episodes"`
	Provenance evalplane.ExportProvenance `json:"provenance"`
	Stats      Stats                      `json:"stats"`
	// Plan is set by a PlanSources run.
	Plan *approval.Consumed `json:"plan,omitempty"`
	// FactoryPlan is set by a FACTORY_V2_EPISODE PlanSources run.
	FactoryPlan *approval.FactoryPlan `json:"factory_plan,omitempty"`
}

var gitObject = regexp.MustCompile(`^[0-9a-f]{40}$`)

// noDuplicateKeys refuses a JSON document in which any object repeats a key
// (encoding/json would let the last one win), at every nesting level.
func noDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var stack []map[string]bool // one key set per open object; nil for an array
	expectKey := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				stack = append(stack, map[string]bool{})
				expectKey = true
			case '[':
				stack = append(stack, nil)
				expectKey = false
			case '}', ']':
				stack = stack[:len(stack)-1]
				expectKey = len(stack) > 0 && stack[len(stack)-1] != nil
			}
		case string:
			if expectKey && len(stack) > 0 && stack[len(stack)-1] != nil {
				if stack[len(stack)-1][v] {
					return fmt.Errorf("duplicate key %q", v)
				}
				stack[len(stack)-1][v] = true
				expectKey = false
				continue
			}
			expectKey = len(stack) > 0 && stack[len(stack)-1] != nil
		default:
			expectKey = len(stack) > 0 && stack[len(stack)-1] != nil
		}
	}
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:])
}

// source reads from the case root without ever writing to it.
type source struct {
	root     *os.Root
	classes  map[string]classify.Class
	rules    map[string]string
	read     map[string]string // rel -> sha256 of what was consumed
	refs     []evalplane.SourceRef
	prefix   string // path of the case root relative to the evidence root
	recBytes int64
}

func (s *source) file(rel, schema string) ([]byte, error) {
	cls, ok := s.classes[rel]
	if !ok {
		return nil, fail(EMissingRecord, "%s is missing from the case", rel)
	}
	if cls != classify.Eval {
		return nil, fail(EUnclassifiedPath, "%s is classified %s, not EVAL", rel, cls)
	}
	f, err := s.root.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		return nil, fail(EMissingRecord, "%s: %v", rel, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return nil, fail(EMissingRecord, "%s: %v", rel, err)
	}
	if len(b) > maxRecordBytes {
		return nil, fail(EResourceLimit, "%s exceeds the %d byte record budget", rel, maxRecordBytes)
	}
	sum := sha256Hex(b)
	if _, seen := s.read[rel]; !seen {
		s.refs = append(s.refs, evalplane.SourceRef{Path: path.Join(s.prefix, rel), SHA256: sum, Schema: schema})
	}
	s.read[rel] = sum
	s.recBytes += int64(len(b))

	return b, nil
}

func (s *source) ref(rel string) evalplane.SourceRef {
	for _, r := range s.refs {
		if r.Path == path.Join(s.prefix, rel) {
			return r
		}
	}

	return evalplane.SourceRef{}
}

func refused(err error) error {
	var ae *archive.Error
	if errors.As(err, &ae) {
		code := EArchiveRefused
		if ae.Category == archive.CatResourceLimit {
			code = EResourceLimit
		}

		return &Error{Code: code, Detail: ae.Error(), Cause: err}
	}
	var se *science.Error
	if errors.As(err, &se) {
		code := ERecordRefused
		if se.Code == science.EIdentityMismatch {
			code = EIdentityMismatch
		}

		return &Error{Code: code, Detail: se.Error(), Cause: err}
	}

	return err
}

// slotData is everything verified about one slot.
type slotData struct {
	slot, arenaID, odysID string
	seq                   int
	verified              *archive.Verified
	exp                   science.ExperimentTruth
	dataset               science.DatasetManifest
	world                 science.MaterializedWorld
	dq                    science.DQ
	guard                 science.Guard
	prom                  science.PromExport
	q01                   *science.Q01
	// proj projects the BrainView into a chunked episode while the archive
	// streams; brainFiles are its files once the export is decided
	proj        *brainplane.ArenaProjector
	brainFiles  []brainplane.WrittenFile
	window      brainplane.Window
	origin      string
	stageSums   string
	stageListed map[string]string
}

// Run performs one export.
func Run(o Options) (Result, error) {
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
	p, err := authorize(o)
	if err != nil {
		return Result{}, err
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
	pass("evidence root authorized", describe(p))

	root, err := os.OpenRoot(p.caseRoot)
	if err != nil {
		return Result{}, fail(EProtectedSource, "case root: %v", err)
	}
	defer root.Close()
	src := &source{root: root, classes: map[string]classify.Class{}, rules: map[string]string{}, read: map[string]string{}, prefix: p.caseRel}

	// 1. walk and classify every path (default-deny); refuse any symlink
	var unclassified []string
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fail(EUnsafeSource, "symlink %s in the case root", rel)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fail(EUnsafeSource, "non-regular file %s", rel)
		}
		c, rule, err := cls.Classify(caseSourceNamespace + rel)
		if err != nil {
			unclassified = append(unclassified, rel)

			return nil
		}
		src.classes[rel], src.rules[rel] = c, rule.Pattern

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
	pass("default-deny classification", fmt.Sprintf("%d files classified", len(src.classes)))

	// 2. stages: exactly the slots present, each sealed by its SHA256SUMS
	slotsSeen := map[string]bool{}
	for rel := range src.classes {
		if parts := strings.Split(rel, "/"); len(parts) > 2 && parts[0] == "episodes" {
			slotsSeen[parts[1]] = true
		}
	}
	slotNames := make([]string, 0, len(slotsSeen))
	for s := range slotsSeen {
		slotNames = append(slotNames, s)
	}
	sort.Strings(slotNames)
	if len(slotNames) != 2 {
		return Result{}, fail(EUnbalancedCase, "a case export needs exactly two slots, found %v", slotNames)
	}
	var stageSeals []evalplane.Check

	// 3. CASE-RESULT and disclosure (records outside the case root)
	evRoot, err := os.OpenRoot(p.root)
	if err != nil {
		return Result{}, fail(EProtectedSource, "%v", err)
	}
	defer evRoot.Close()
	readRecord := func(rel, kind string) ([]byte, error) {
		if _, _, err := cls.Classify(recordSourceNamespace + kind); err != nil {
			return nil, fail(EUnclassifiedPath, "record %s: %v", rel, err)
		}
		f, err := evRoot.OpenFile(rel, os.O_RDONLY, 0)
		if err != nil {
			return nil, fail(EMissingRecord, "%s: %v", rel, err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
		if err != nil || len(b) > maxRecordBytes {
			return nil, fail(EResourceLimit, "%s exceeds the record budget", rel)
		}
		src.refs = append(src.refs, evalplane.SourceRef{Path: rel, SHA256: sha256Hex(b), Schema: kind})

		return b, nil
	}
	crRaw, err := readRecord(p.caseResultRel, "CASE-RESULT.json")
	if err != nil {
		return Result{}, err
	}
	cr, err := science.DecodeCaseResult(crRaw)
	if err != nil {
		return Result{}, refused(err)
	}
	var disclosure *science.Disclosure
	discSHA := ""
	if p.disclosureRel != "" {
		dRaw, err := readRecord(p.disclosureRel, "SELECTION-DISCLOSURE.json")
		if err != nil {
			return Result{}, err
		}
		d, err := science.DecodeDisclosure(dRaw, cr.CaseID)
		if err != nil {
			return Result{}, refused(err)
		}
		disclosure = &d
		discSHA = sha256Hex(dRaw)
	}

	// 4. per slot: archive, records, cross-identity
	var slots []*slotData
	var stats Stats
	// the BrainView is verified and projected element by element into a
	// staging directory beside the output (never held whole); a plan run
	// projects nothing and writes nothing
	staging := ""
	if !o.PlanSources {
		if err = os.MkdirAll(filepath.Dir(p.out), 0o755); err == nil {
			staging, err = os.MkdirTemp(filepath.Dir(p.out), "."+filepath.Base(p.out)+".staging-")
		}
		if err != nil {
			return Result{}, fail(EOutputOverlap, "staging beside the output: %v", err)
		}
		defer os.RemoveAll(staging)
	}
	for _, slot := range slotNames {
		sd, err := readSlot(src, slot, o.Limits, &stats, staging)
		if err != nil {
			return Result{}, err
		}
		stageSeals = append(stageSeals, evalplane.Check{Check: "stage seal " + slot, Result: "PASS",
			Detail: fmt.Sprintf("%d files verified against %s/SHA256SUMS (%s)", len(sd.stageListed), slot, sd.stageSums[:16])})
		slots = append(slots, sd)
		if err := expired("the next slot"); err != nil {
			return Result{}, err
		}
	}
	if err := crossCheck(slots, cr, &checks); err != nil {
		return Result{}, err
	}

	if o.PlanSources {
		sigs := signatures(src, slots, cr, p)
		if sigs == nil {
			sigs = []string{}
		}

		return Result{Plan: &approval.Consumed{Schema: approval.ConsumedSchema, CaseID: cr.CaseID, SyntheticSignatures: sigs,
			Sources: consumed(src)}}, nil
	}

	// 5. the operator approval, checked against the bytes actually verified
	approvalProv := evalplane.ApprovalProvenance{Status: "NOT_PROVIDED", Statement: "no operator approval was given for this export"}
	if p.approval != nil {
		act := approval.Actual{CaseID: cr.CaseID, EvidenceRootAuthorizationSHA256: p.authSHA, CaseResultSHA256: sha256Hex(crRaw),
			DisclosureSHA256: discSHA, Destination: p.out, ClassificationSHA256: sha256Hex(clsRaw), ConsumedSources: consumed(src)}
		for _, sd := range slots {
			act.Slots = append(act.Slots, approval.SlotBinding{Slot: sd.slot, StageSHA256SumsSHA256: sd.stageSums, ArchiveSHA256: sd.verified.ArchiveSHA256})
		}
		if err := p.approval.Approval.Check(act); err != nil {
			return Result{}, approvalFail(err)
		}
		a, k := p.approval.Approval, p.approval.Key
		approvalProv = evalplane.ApprovalProvenance{Status: "VERIFIED", ApprovalID: a.ApprovalID, KeyID: k.KeyID, KeyPurpose: k.Purpose,
			Operator: a.Operator, ApprovalSHA256: p.approval.SHA256, TrustAnchorSHA256: p.anchorSHA, ExpiresAt: a.ExpiresAt, Statement: approval.Statement}
		pass("operator approval", fmt.Sprintf("%s signed by %s key %s; case, root, %d consumed sources, stage seals, archives, destination and classification bound",
			a.ApprovalID, k.Purpose, k.KeyID, len(a.ConsumedSources)))
	}

	// 6. synthetic signatures and the kind decision (provenance only)
	sigs := signatures(src, slots, cr, p)
	kind, reason, err := decideKind(sigs, o.AllowSynthetic, p.approval)
	if err != nil {
		return Result{}, err
	}
	if err := realEvidenceSize(kind, slots, o.MaxRealBrainViewBytes); err != nil {
		return Result{}, err
	}
	if err := expired("the oracle"); err != nil {
		return Result{}, err
	}
	oracleProv := evalplane.OracleProvenance{Status: "NOT_RUN", Results: []evalplane.Check{}}
	if o.OracleBin != "" {
		t := time.Now()
		oracleProv, err = runOracle(o.OracleBin, p.caseRoot, kind, slots)
		stats.OracleTime = time.Since(t)
		if err != nil {
			return Result{}, err
		}
	} else if kind == bundle.KindSealedExport {
		return Result{}, fail(EOracleRequired, "a non-synthetic export needs the pinned oracle (--oracle-bin): SEALED_EXPORT requires independent verification")
	}
	if p.approval != nil {
		switch want := p.approval.Approval.Policy.OracleArenaRevision; {
		case oracleProv.Status != "PASS":
			pass("approval oracle policy", "not exercised: the pinned oracle was not run (synthetic export)")
		case oracleProv.ArenaRevision != want:
			return Result{}, fail(EApprovalMismatch, "the oracle was built from arena %s, the approval names %s", oracleProv.ArenaRevision, want)
		default:
			pass("approval oracle policy", "oracle built from the approved arena revision "+want)
		}
	}

	// 7. Brain partition and the per-episode truth-token leak scan
	origin := "SEALED_ARCHIVE"
	if kind == bundle.KindSyntheticTest {
		origin = "SYNTHETIC_FIXTURE"
	}
	for _, sd := range slots {
		if err := projected(sd, origin); err != nil {
			return Result{}, err
		}
	}
	if slots[0].window.DurationS != slots[1].window.DurationS {
		return Result{}, fail(EWindowMismatch, "Brain windows differ across arms (%.3f s vs %.3f s): the window length would reveal the arm",
			slots[0].window.DurationS, slots[1].window.DurationS)
	}
	pass("equal Brain window across arms", fmt.Sprintf("%.3f s, step %.0f s", slots[0].window.DurationS, brainplane.StepS))

	if err := expired("writing the bundle"); err != nil {
		return Result{}, err
	}
	w, err := bundle.NewWriter(p.out)
	if err != nil {
		return Result{}, fail(EOutputOverlap, "%v", err)
	}
	// the truth-token scan reads every Brain file once, one file at a time
	tokens := truthTokens(slots, cr)
	matcher := leakscan.NewMatcher(tokens)
	var brainBytes int64
	var hits []string
	scan := func(name string, b []byte) {
		brainBytes += int64(len(b))
		for _, h := range matcher.Scan(b) {
			hits = append(hits, name+": "+h)
		}
	}
	ids := []string{}
	files := 0
	for _, sd := range slots {
		for _, f := range sd.brainFiles {
			rel := "episodes/" + sd.odysID + "/" + f.Name
			b, err := os.ReadFile(f.Path)
			if err != nil {
				return Result{}, err
			}
			scan(rel, b)
			if err := w.AddFile(bundle.PartitionBrain, rel, f.Path, f.SHA256); err != nil {
				return Result{}, err
			}
			files++
		}
		ids = append(ids, sd.odysID)
	}
	sort.Strings(ids)
	bm, _ := encode(bundle.BrainManifest{Schema: bundle.BrainManifestSchema, Synthetic: kind == bundle.KindSyntheticTest, Episodes: ids})
	scan("BRAIN-MANIFEST.json", bm)
	if err := w.Add(bundle.PartitionBrain, "BRAIN-MANIFEST.json", bm); err != nil {
		return Result{}, err
	}
	if len(hits) > 0 {
		return Result{}, fail(ELeakDetected, "evaluator truth found in the Brain partition: %s", strings.Join(hits, ", "))
	}
	pass("Brain partition truth-token scan", fmt.Sprintf("%d tokens in 6 spellings over %d files, 0 hits", len(tokens), files+1))

	// 8. evaluator partition
	ev, err := evaluatorPartition(w, src, slots, cr, disclosure)
	if err != nil {
		return Result{}, err
	}
	sort.Slice(src.refs, func(i, j int) bool { return src.refs[i].Path < src.refs[j].Path })
	prov := evalplane.ExportProvenance{Schema: evalplane.ProvenanceSchema, BundleKind: kind, KindReason: reason, SyntheticSignatures: sigs,
		Exporter: Exporter, ClassificationSHA: sha256Hex(clsRaw), Sources: src.refs, StageSeals: stageSeals, Checks: checks, Oracle: oracleProv,
		RealProductionParity: realProductionParity, Approval: approvalProv}
	if sigs == nil {
		prov.SyntheticSignatures = []string{}
	}
	for _, sd := range slots {
		prov.Archives = append(prov.Archives, evalplane.ArchiveProvenance{EpisodeID: sd.odysID, ArenaEpisodeID: sd.arenaID,
			ArchiveSHA256: sd.verified.ArchiveSHA256, TruthSeal: sd.verified.TruthSeal, BrainViewSHA: sd.verified.BrainViewSHA256,
			MemberCount: len(sd.verified.Digests) + 1})
	}
	if p.approval != nil {
		// kept byte-exact (it is signed); evaluator-only, re-verified by the
		// evaluator server against the operator trust anchor
		if err := w.Add(bundle.PartitionEvaluator, ApprovalMember, p.approval.Raw); err != nil {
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
	ev.bytes += int64(len(pb))
	if p.approval != nil {
		// nothing was consumed after the approval check
		if d := approval.DiffConsumed(p.approval.Approval.ConsumedSources, consumed(src)); d != "" {
			return Result{}, fail(EApprovalMismatch, "consumed sources changed during the export: %s", d)
		}
	}
	id, err := w.Seal(kind, Exporter)
	if err != nil {
		return Result{}, err
	}

	stats.SourceFiles = len(src.classes)
	stats.RecordBytes = src.recBytes
	stats.BrainBytes = brainBytes
	stats.EvaluatorBytes = ev.bytes
	stats.Total = time.Since(start)
	if s := stats.ArchiveRead.Seconds(); s > 0 {
		stats.ThroughputMBPerSec = math.Round(float64(stats.DecompressedBytes)/1e6/s*10) / 10
	}

	return Result{BundleID: id, Kind: kind, Out: p.out, Episodes: ids, Provenance: prov, Stats: stats}, nil
}

func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// projected finishes one slot's chunked Brain episode once the export kind
// (and so its origin) is decided. Projection refusals are reported here,
// after every verification verdict, as before streaming.
func projected(sd *slotData, origin string) error {
	if err := sd.proj.Err(); err != nil {
		switch {
		case errors.Is(err, brainplane.ErrStepIrregular):
			return fail(EStepIrregular, "%s: %v", sd.slot, err)
		case errors.Is(err, brainplane.ErrResourceLimit):
			return fail(EResourceLimit, "%s projection: %v", sd.slot, err)
		}

		return fail(EArchiveRefused, "%s projection: %v", sd.slot, err)
	}
	files, err := sd.proj.Finish(sd.verified.BrainViewSHA256, origin)
	if err != nil {
		return fail(EArchiveRefused, "%s projection: %v", sd.slot, err)
	}
	sd.brainFiles, sd.odysID, sd.window, sd.origin = files, brainplane.OpaqueEpisodeID(sd.verified.BrainViewSHA256), sd.proj.Window(), origin

	return nil
}

// projected5s finishes the dual-cadence BRAIN_5S projection of an archive
// whose dataset record names its 5 s view ARCHIVED: its own opaque episode
// id (from the 5 s view digest), the 5 s step and the metric pre-roll.
func projected5s(p *brainplane.ArenaProjector, v *archive.Verified, origin string) (*slotData, error) {
	sd := &slotData{slot: "episode-5s", proj: p, verified: v}
	if err := p.Err(); err != nil {
		if errors.Is(err, brainplane.ErrStepIrregular) {
			return nil, fail(EStepIrregular, "%s: %v", sd.slot, err)
		}

		return nil, fail(EArchiveRefused, "%s projection: %v", sd.slot, err)
	}
	files, err := p.Finish(v.BrainView5sSHA256, origin)
	if err != nil {
		return nil, fail(EArchiveRefused, "%s projection: %v", sd.slot, err)
	}
	sd.brainFiles, sd.odysID, sd.window, sd.origin = files, brainplane.OpaqueEpisodeID(v.BrainView5sSHA256), p.Window(), origin

	return sd, nil
}

// readSlot verifies one slot's stage seal, archive and records. With a
// staging directory the BrainView is projected while it streams; without
// one (a plan run) it is verified and discarded.
func readSlot(src *source, slot string, lim archive.Limits, stats *Stats, staging string) (*slotData, error) {
	seq, err := strconv.Atoi(strings.TrimPrefix(slot, "P"))
	if err != nil || !strings.HasPrefix(slot, "P") || len(slot) != 7 {
		return nil, fail(EUnbalancedCase, "slot directory %q is not P%%06d", slot)
	}
	sd := &slotData{slot: slot, seq: seq, stageListed: map[string]string{}}
	stage := "episodes/" + slot
	sums, err := src.file(stage+"/"+stageSeal, "sha256sums")
	if err != nil {
		return nil, err
	}
	sd.stageSums = sha256Hex(sums)
	for _, line := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		want, name, ok := strings.Cut(line, "  ")
		if !ok || len(want) != 64 || name == "" || strings.Contains(name, "..") {
			return nil, fail(ESealMismatch, "%s/SHA256SUMS line %q", slot, line)
		}
		sd.stageListed[name] = want
	}
	sealed := func(rel string) error {
		name := strings.TrimPrefix(rel, stage+"/")
		want, ok := sd.stageListed[name]
		if !ok {
			return fail(EUnsealedEvidence, "%s is consumed but not sealed by %s/SHA256SUMS", rel, slot)
		}
		if got := src.read[rel]; got != want {
			return fail(ESealMismatch, "%s does not match its stage seal", rel)
		}

		return nil
	}
	// every sealed file must still verify (check_sums semantics)
	for name, want := range sd.stageListed {
		rel := stage + "/" + name
		if _, ok := src.classes[rel]; !ok {
			return nil, fail(ESealMismatch, "%s is sealed but missing", rel)
		}
		f, err := src.root.OpenFile(rel, os.O_RDONLY, 0)
		if err != nil {
			return nil, fail(ESealMismatch, "%s: %v", rel, err)
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil || hex.EncodeToString(h.Sum(nil)) != want {
			return nil, fail(ESealMismatch, "%s does not match its stage seal", rel)
		}
	}

	// the CP6 archive (single episode in the stage's archive store)
	storeRel := stage + "/run/archive"
	entries, err := fs.ReadDir(src.root.FS(), storeRel+"/episodes")
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return nil, fail(EMissingRecord, "%s must hold exactly one finalized archive episode", storeRel)
	}
	sd.arenaID = entries[0].Name()
	for _, f := range []string{"archive.tar.zst", "archive.sha256", "COMPLETE"} {
		rel := storeRel + "/episodes/" + sd.arenaID + "/" + f
		c := src.classes[rel]
		if c != classify.Container && c != classify.Eval {
			return nil, fail(EUnclassifiedPath, "%s is classified %q", rel, c)
		}
		if _, ok := sd.stageListed[strings.TrimPrefix(rel, stage+"/")]; !ok {
			return nil, fail(EUnsealedEvidence, "%s is not sealed by the stage SHA256SUMS", rel)
		}
	}
	store, err := src.root.OpenRoot(storeRel)
	if err != nil {
		return nil, fail(EMissingRecord, "%s: %v", storeRel, err)
	}
	t := time.Now()
	var sink brainplane.ElementSink = brainplane.DiscardSink{}
	if staging != "" {
		dir := filepath.Join(staging, slot)
		if err := os.Mkdir(dir, 0o700); err != nil {
			store.Close()
			return nil, err
		}
		sd.proj = brainplane.NewArenaProjector(dir)
		sink = sd.proj
	}
	v, err := archive.Open(store, sd.arenaID, archive.Options{Limits: lim, BrainView: sink})
	store.Close()
	if sd.proj != nil {
		// the next slot streams while this one waits for the export kind
		sd.proj.EndRecords()
	}
	stats.ArchiveRead += time.Since(t)
	if err != nil {
		return nil, refused(err)
	}
	stats.BrainViewBytes += v.BrainViewSize
	stats.CompressedBytes += v.Stats.CompressedBytes
	stats.DecompressedBytes += v.Stats.DecompressedBytes
	if sealedSHA := sd.stageListed[strings.TrimPrefix(storeRel, stage+"/")+"/episodes/"+sd.arenaID+"/archive.tar.zst"]; sealedSHA != v.ArchiveSHA256 {
		return nil, fail(ESealMismatch, "archive digest differs from its stage seal")
	}
	src.refs = append(src.refs, evalplane.SourceRef{Path: path.Join(src.prefix, storeRel, "episodes", sd.arenaID, "archive.tar.zst"),
		SHA256: v.ArchiveSHA256, Schema: arenafmt.ArchiveSchema})
	sd.verified = v

	// stage records (sealed)
	stageRecord := func(rel, schema string) ([]byte, error) {
		b, err := src.file(rel, schema)
		if err != nil {
			return nil, err
		}

		return b, sealed(rel)
	}
	dsRel := stage + "/run/dataset/" + sd.arenaID + ".json"
	raw, err := stageRecord(dsRel, science.DatasetManifestSchema)
	if err != nil {
		return nil, err
	}
	if sd.dataset, err = science.DecodeDatasetManifest(raw); err != nil {
		return nil, refused(err)
	}
	worlds, _ := fs.Glob(src.root.FS(), stage+"/run/world-artifacts/worlds/materialized-*.json")
	if len(worlds) != 1 {
		return nil, fail(EMissingRecord, "%s needs exactly one materialized world artifact, found %d", slot, len(worlds))
	}
	if raw, err = stageRecord(worlds[0], "arena.liveworld.materialized-world"); err != nil {
		return nil, err
	}
	digest := strings.TrimSuffix(strings.TrimPrefix(path.Base(worlds[0]), "materialized-"), ".json")
	if sd.world, err = science.DecodeMaterializedWorld(raw, sd.arenaID, digest); err != nil {
		return nil, refused(err)
	}
	summary, err := stageRecord(stage+"/prometheus-export/SUMMARY.json", "prometheus-export.summary")
	if err != nil {
		return nil, err
	}
	derived, err := stageRecord(stage+"/prometheus-export/DERIVED.json", "prometheus-export.derived")
	if err != nil {
		return nil, err
	}
	if sd.prom, err = science.DecodePromExport(summary, derived, sd.arenaID); err != nil {
		return nil, refused(err)
	}
	ledger, err := stageRecord(stage+"/state/GUARD-LEDGER.jsonl", science.GuardLedgerSchema)
	if err != nil {
		return nil, err
	}
	result, err := stageRecord(stage+"/state/GUARD-RESULT.json", science.GuardResultSchema)
	if err != nil {
		return nil, err
	}
	if sd.guard, err = science.VerifyGuard(ledger, result); err != nil {
		return nil, refused(err)
	}
	for _, f := range sd.verified.Truth.Faults {
		jr := stage + "/run/journal/" + sd.arenaID + "/" + f.FaultID + ".json"
		if raw, err = stageRecord(jr, "arena.fault.control-state"); err != nil {
			return nil, err
		}
		if _, err := science.DecodeJournal(raw, sd.arenaID, f.FaultID); err != nil {
			return nil, refused(err)
		}
	}

	// evaluator-private records (bound by identity and the stage seal)
	private := "evaluator-private/" + slot
	if raw, err = src.file(private+"/experiment-truth/"+sd.arenaID+".json", science.ExperimentTruthSchema); err != nil {
		return nil, err
	}
	if sd.exp, err = science.DecodeExperimentTruth(raw); err != nil {
		return nil, refused(err)
	}
	dq, err := src.file(private+"/external-dq/out/dq.json", science.DQV4Schema)
	if err != nil {
		return nil, err
	}
	el, err := src.file(private+"/external-dq/out/eligibility.json", science.EligibilityV4Schema)
	if err != nil {
		return nil, err
	}
	if sd.dq, err = science.VerifyDQ(dq, el); err != nil {
		return nil, refused(err)
	}
	qRel := private + "/q01/Q01-VERDICT.json"
	if _, present := src.classes[qRel]; present || sd.verified.Truth.Arm == "FAULTED" {
		if raw, err = src.file(qRel, "arena.d9.q01-verdict"); err != nil {
			return nil, err
		}
		q, err := science.DecodeQ01(raw)
		if err != nil {
			return nil, refused(err)
		}
		sd.q01 = &q
	}

	return sd, nil
}

// crossCheck binds every record of both slots to one identity chain.
func crossCheck(slots []*slotData, cr science.CaseResult, checks *[]evalplane.Check) error {
	mismatch := func(format string, args ...any) error { return fail(EIdentityMismatch, format, args...) }
	arms := map[string]int{}
	for _, sd := range slots {
		v, id := sd.verified, sd.arenaID
		mode := map[string]string{"HEALTHY": science.ModeHealthy, "FAULTED": science.ModeControlledFault}[v.Truth.Arm]
		arms[mode]++
		e := sd.exp
		switch {
		case e.EpisodeID != id || e.Sequence != int64(sd.seq) || e.EpisodeMode != mode:
			return mismatch("%s experiment truth names %s seq %d %s", sd.slot, e.EpisodeID, e.Sequence, e.EpisodeMode)
		case e.TruthSeal != v.TruthSeal:
			return mismatch("%s experiment truth seal differs from the archive seal", sd.slot)
		case sd.dataset.EpisodeID != id || sd.dataset.TruthSeal != v.TruthSeal || sd.dataset.ArchiveSHA256 != v.ArchiveSHA256 ||
			sd.dataset.BrainViewSHA256 != v.BrainViewSHA256:
			return mismatch("%s dataset manifest is not bound to this archive", sd.slot)
		case sd.world.WorldBundleSHA256 != v.Truth.World.WorldBundleSHA256:
			return mismatch("%s materialized world digest differs from the sealed truth", sd.slot)
		case sd.guard.Namespace != "arena-"+id:
			return mismatch("%s guard ledger belongs to %s", sd.slot, sd.guard.Namespace)
		case sd.dq.StageSealSHA256 != "" && sd.dq.StageSealSHA256 != sd.stageSums:
			return mismatch("%s DQ eligibility binds another stage seal", sd.slot)
		}
		for k, want := range map[string]string{"episode_id": id, "world_bundle_sha256": v.Truth.World.WorldBundleSHA256, "archive_sha256": v.ArchiveSHA256} {
			if got, ok := sd.dq.Identity[k]; ok && got != want {
				return mismatch("%s DQ identity %s differs", sd.slot, k)
			}
		}
		if e.EpisodeMode == science.ModeControlledFault {
			if len(v.Truth.Faults) == 0 || e.FaultTarget == nil || e.FaultTarget.Service != v.Truth.Faults[0].Target.Service {
				return mismatch("%s fault target differs between experiment truth and the sealed truth", sd.slot)
			}
		}
		if q := sd.q01; q != nil {
			if q.EpisodeID != id {
				return mismatch("%s Q01 verdict names %s", sd.slot, q.EpisodeID)
			}
			if !q.Fallback && e.FaultConfig != nil && q.Compound == nil && q.ActuatorID != e.FaultConfig.ActuatorID {
				return mismatch("%s Q01 actuator %s, experiment %s", sd.slot, q.ActuatorID, e.FaultConfig.ActuatorID)
			}
		}
		var row *science.CaseSlot
		for i := range cr.Slots {
			if cr.Slots[i].Sequence == int64(sd.seq) {
				row = &cr.Slots[i]
			}
		}
		if row == nil || science.Str(row.EpisodeID) != id || science.Str(row.EpisodeMode) != mode ||
			(row.WorldBundleSHA256 != nil && *row.WorldBundleSHA256 != v.Truth.World.WorldBundleSHA256) {
			return mismatch("%s CASE-RESULT slot row does not name this episode", sd.slot)
		}
		if sd.q01 != nil {
			if err := row.BindQ01(*sd.q01); err != nil {
				return refused(err)
			}
		} else if row.Q01 != nil {
			return mismatch("%s CASE-RESULT records a Q01 verdict that is not in the case", sd.slot)
		}
		*checks = append(*checks, evalplane.Check{Check: "identity chain " + sd.slot, Result: "PASS",
			Detail: "archive, seal, experiment truth, dataset manifest, world, guard, DQ, Q01 and CASE-RESULT agree"})
	}
	if arms[science.ModeHealthy] != 1 || arms[science.ModeControlledFault] != 1 {
		return fail(EUnbalancedCase, "a case export needs one HEALTHY and one CONTROLLED_FAULT episode, got %v", arms)
	}
	*checks = append(*checks, evalplane.Check{Check: "balanced case", Result: "PASS", Detail: "one HEALTHY and one CONTROLLED_FAULT episode"})

	return nil
}

// signatures lists every synthetic signature in the source.
func signatures(src *source, slots []*slotData, cr science.CaseResult, p paths) []string {
	var out []string
	if _, ok := src.classes[syntheticMarkerFile]; ok {
		out = append(out, "marker "+syntheticMarkerFile)
	}
	if strings.Contains(p.auth.AuthorizedBy, syntheticGenerator) {
		out = append(out, "evidence root authorized by "+syntheticGenerator)
	}
	if strings.HasPrefix(cr.Campaign, syntheticPlanPrefix) {
		out = append(out, "campaign "+cr.Campaign)
	}
	for _, sd := range slots {
		t := sd.verified.Truth
		if strings.HasPrefix(t.PlanID, syntheticPlanPrefix) {
			out = append(out, sd.slot+" plan_id "+t.PlanID)
		}
		if t.World.GeneratorSHA == syntheticGenerator || sd.world.Spec.GeneratorSHA == syntheticGenerator {
			out = append(out, sd.slot+" generator "+syntheticGenerator)
		}
		if q := sd.q01; q != nil {
			for _, c := range q.Checks {
				if strings.Contains(c.Detail, syntheticDetailMarker) {
					out = append(out, sd.slot+" Q01 detail "+syntheticDetailMarker)

					break
				}
			}
		}
	}

	return out
}

// truthTokens are the evaluator facts that must never appear in the Brain
// partition, in any spelling.
func truthTokens(slots []*slotData, cr science.CaseResult) []string {
	set := map[string]bool{}
	add := func(s ...string) {
		for _, x := range s {
			if len(x) >= 4 {
				set[x] = true
			}
		}
	}
	add(cr.CaseID, cr.Campaign, cr.Code, cr.Family, "CONTROLLED_FAULT", "EXPERIMENT_RESTORATION", "FAULT_INJECTION_START",
		"HARNESS_RECOVERY_COMPLETE", "truth_seal", "fault_family")
	for _, sd := range slots {
		v := sd.verified
		add(sd.arenaID, sd.slot, v.TruthSeal, strings.TrimPrefix(v.TruthSeal, "sha256:"), v.ArchiveSHA256, v.Truth.PlanID,
			v.Truth.World.WorldBundleSHA256, v.Truth.World.WorldTruthSHA256, sd.world.MaterializedBundleSHA256, sd.dataset.ScenarioDigest,
			sd.guard.Step, "arena-"+sd.arenaID)
		ws := sd.proj.WindowStart().UTC()
		add(ws.Format("2006-01-02T15:04:05"), strconv.FormatInt(ws.UnixMilli(), 10), strconv.FormatInt(ws.UnixNano(), 10))
		for _, f := range v.Truth.Faults {
			add(f.FaultID, f.Target.ProviderRef)
		}
		if sd.exp.FaultConfig != nil {
			add(sd.exp.FaultConfig.ActuatorID, sd.exp.FaultConfig.SealedParametersSHA256)
		}
		if sd.exp.FaultFamily != "" {
			add(sd.exp.FaultFamily)
		}
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)

	return out
}

// runOracle verifies each archive with the pinned binaries on an ODYS-owned
// scratch copy, and requires byte parity of the Brain member.
func runOracle(bin, caseRoot, kind string, slots []*slotData) (evalplane.OracleProvenance, error) {
	items := make([]oracleItem, 0, len(slots))
	for _, sd := range slots {
		items = append(items, oracleItem{label: sd.slot, arenaID: sd.arenaID, verified: sd.verified,
			dir: filepath.Join(caseRoot, "episodes", sd.slot, "run", "archive", "episodes", sd.arenaID)})
	}

	return runOracleOn(bin, kind, items)
}

// oracleItem is one archive for the pinned oracle: a display label, the
// archive episode directory and what ODYS verified of it.
type oracleItem struct {
	label, dir, arenaID string
	verified            *archive.Verified
}

// runOracleOn runs the pinned oracle on a scratch copy of each archive.
func runOracleOn(bin, kind string, items []oracleItem) (evalplane.OracleProvenance, error) {
	prov := evalplane.OracleProvenance{Status: "PASS", Binaries: map[string]string{}, Results: []evalplane.Check{}}
	// ORACLE.json (scripts/build-oracle.sh) names the pinned arena revision
	// and tree the binaries were built from; their digests must match it.
	// The record is decoded strictly and its exact bytes are digested: a
	// release binding commits to the oracle's identity through the
	// provenance (evalbind.Oracle).
	var rec struct {
		Schema        string            `json:"schema"`
		ArenaRevision string            `json:"arena_revision"`
		ArenaTree     string            `json:"arena_tree"`
		GoVersion     string            `json:"go_version"`
		BuildFlags    string            `json:"build_flags"`
		Binaries      map[string]string `json:"binaries"`
	}
	recRaw, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Clean(bin)), "ORACLE.json"))
	if err != nil || bundle.StrictJSON(recRaw, &rec) != nil || noDuplicateKeys(recRaw) != nil || rec.Schema != "odys.oracle.v1" ||
		!gitObject.MatchString(rec.ArenaRevision) || !gitObject.MatchString(rec.ArenaTree) {
		return prov, fail(EOracleRequired, "the oracle directory has no valid ORACLE.json build record (schema, 40-hex arena_revision and arena_tree) beside %s", bin)
	}
	prov.ArenaRevision, prov.ArenaTree, prov.RecordSHA256 = rec.ArenaRevision, rec.ArenaTree, sha256Hex(recRaw)
	// O-2: a SEALED_EXPORT (the decided kind, whatever flags were given)
	// accepts only the pinned arena source (revision and tree); an
	// ODYS_ORACLE_REV override is honoured for SYNTHETIC_TEST exports only.
	// These are source pins; expected binary digests are an operator
	// decision (D-8) and are not pinned here.
	pinned, dual := oracle.PinnedSource(rec.ArenaRevision, rec.ArenaTree)
	if kind == bundle.KindSealedExport && !pinned {
		return prov, fail(EOracleMismatch, "the oracle was built from arena %s (tree %s), not the pinned %s (tree %s) or the dual-cadence pin %s (tree %s); a SEALED export needs the pinned oracle",
			rec.ArenaRevision, rec.ArenaTree, oracle.PinnedRevision, oracle.PinnedArenaTree, oracle.DualCadencePinnedRevision, oracle.DualCadencePinnedArenaTree)
	}
	for _, sd := range items {
		if kind == bundle.KindSealedExport && sd.verified.HasBrainView5s && !dual {
			return prov, fail(EOracleMismatch, "%s: a dual-cadence archive needs the dual-cadence oracle pin %s (tree %s), not arena %s",
				sd.label, oracle.DualCadencePinnedRevision, oracle.DualCadencePinnedArenaTree, rec.ArenaRevision)
		}
	}
	// O-4: the binaries are copied into a private directory, following no
	// symlink; the digests are of the bytes written, and the copy is what
	// runs, so what was hashed is what executes
	priv, err := oracle.PrivateCopy(bin)
	if err != nil {
		return prov, fail(EOracleRequired, "oracle binaries: %v", err)
	}
	defer priv.Close()
	for _, b := range oracle.Binaries {
		prov.Binaries[b] = priv.SHA256[b]
		if rec.Binaries[b] != prov.Binaries[b] {
			return prov, fail(EOracleMismatch, "oracle binary %s does not match its ORACLE.json build record", b)
		}
	}
	bin = priv.Dir
	scratch, err := os.MkdirTemp("", "odys-oracle-scratch-")
	if err != nil {
		return prov, err
	}
	defer os.RemoveAll(scratch)
	for _, sd := range items {
		store := filepath.Join(scratch, sd.label)
		if err := oracle.ScratchCopy(sd.dir, filepath.Join(store, "episodes", sd.arenaID)); err != nil {
			return prov, fail(EOracleMismatch, "scratch copy: %v", err)
		}
		vr, err := oracle.Verify(bin, store, sd.arenaID)
		if err != nil || vr.Exit != 0 || !bytes.Contains(vr.Stdout, []byte("result: VERIFIED")) ||
			!bytes.Contains(vr.Stdout, []byte("archive_sha256: "+sd.verified.ArchiveSHA256)) {
			return prov, fail(EOracleMismatch, "%s: episode-archive verify did not verify the archive ODYS verified (%s)", sd.label, vr.Code())
		}
		// the oracle's brain-safe output is streamed and digested, never
		// buffered: its compacted brain_view must be the member ODYS verified
		var got oracle.FieldDigest
		br, err := oracle.InspectStream(bin, "brain-safe", store, sd.arenaID, func(r io.Reader) error {
			var err error
			got, err = oracle.DigestField(r, "brain_view", nil)

			return err
		})
		if err != nil || br.Exit != 0 || !got.Found || got.SHA256 != sd.verified.BrainViewSHA256 || got.Bytes != sd.verified.BrainViewSize {
			return prov, fail(EOracleMismatch, "%s: episode-inspect --brain-safe brain_view differs from the ODYS-verified member", sd.label)
		}
		detail := "episode-archive verify VERIFIED; episode-inspect --brain-safe brain_view streamed, byte-identical by digest (scratch copy)"
		if sd.verified.HasBrainView5s {
			// No arena binary prints or re-decodes the dual-cadence member:
			// episode-inspect prints only the 15 s view, and arena's reader
			// checks the 5 s member by manifest digest and pairing only (its
			// writer decoded it before COMPLETE). So the oracle's coverage of
			// it is the verify of the same archive digest, nothing more; its
			// content was verified by ODYS alone (archive.Open).
			detail += "; the dual-cadence member brain/brainview-5s.json is covered only by that verify of the same archive_sha256 (manifest digest and pairing): no arena binary checks its content independently"
		}
		prov.Results = append(prov.Results, evalplane.Check{Check: evalplane.Redact("oracle " + sd.label), Result: "PASS", Detail: detail})
	}
	// the digest is computed over the results as they will be served
	// (every field already redacted), so the server recomputes it exactly
	if prov.ResultsSHA256, err = evalplane.OracleResultsSHA256(prov.Results); err != nil {
		return prov, err
	}

	return prov, nil
}
