// Package odysrec is the file-based reader of the shared ODYS integration
// contracts (odys.model.features.v1, odys.model.score.v1, odys.decision.v2,
// odys.investigation.trace.v1) and of the sealed Factory Brain-safe views
// they cite (arena.brainview.v1, through a replay index). It implements
// providers.ODYSSource.
//
// Every record is checked before it is served: strict JSON (one object, no
// duplicate keys, valid UTF-8), the pinned contract JSON Schema, the
// contract's cross-field rules (a port of contracts/odys_contracts.py), and
// its seal, re-derived from the record's canonical JSON. A record that
// fails any check is listed as a refusal with a code and is never served.
//
// The data state is derived, never taken from the record: a record's own
// data_state claim may only be REPLAY or SYNTHETIC (anything else is
// reserved and refused); SYNTHETIC needs AllowSynthetic; REPLAY is served
// only when the record's source binds by hash to a verified REPLAY
// BrainView (features and decisions directly, scores through their feature
// record, traces through their decision). Scores are SHADOW, with their
// source's state beside it.
//
// The package is Brain-safe: it imports no evaluator code, and it refuses
// any evaluator-shaped record (truth seal, evaluation subject, an
// .evaluation. schema) without repeating its file name or content.
package odysrec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Options configures a Load.
type Options struct {
	// RecordsDir holds the ODYS contract records (searched recursively for
	// *.json); empty means none.
	RecordsDir string
	// ReplayIndexes name replay index files (see replay.go).
	ReplayIndexes []string
	// AllowSynthetic admits records that declare SYNTHETIC (contract
	// examples, synthetic bundles); they are labelled SYNTHETIC everywhere.
	AllowSynthetic bool
	// GovernanceDir holds odys.governance.verdict.v1 files (governance.go);
	// empty means none.
	GovernanceDir string
	// Include, when set, limits the files read from RecordsDir (kind
	// "records") and GovernanceDir (kind "governance") to those it accepts,
	// by directory-relative path. The exporter uses it to verify exactly the
	// BRAIN_DERIVED members of a source copy (Phase H).
	Include func(kind, rel string) bool
	// IndexEpisodes, when set, limits the replay index entries verified to
	// the episodes it accepts; any other entry is skipped (neither verified
	// nor served), so a record citing its view is refused. The exporter
	// uses it to verify one episode's view against a multi-episode evidence
	// pack index (dual-cadence campaign packs list every episode).
	IndexEpisodes func(episodeID string) bool
}

// Limits of one Load.
//
// MaxRecordFiles is a UI ingest bound, not a safety bound (every file is
// still verified one by one, and MaxRecordBytes bounds each). A live
// campaign writes one features and one score record per service, stream
// and feature window, so the count grows linearly with the services: 22 039
// files for 33 services, 31 009 for 38, 39 985 for 55 (staged
// campaign-20261209T*), about 90 000 expected for 120.
//
// Measured (TestMeasureLoad, 24 vCPU host, records staged by
// demo-replay.sh with each campaign's BRAIN-INDEX.json; heap after GC):
//
//	records  load   live heap  process RSS
//	22 039   9.9 s  120 MiB    292 MB (peak 338 MB)
//	31 009   17 s   178 MiB    410 MB (peak 439 MB)
//	39 985   16 s   204 MiB    562 MB
//
// before this bound was raised the 39 985 records took 95 s and 380 MiB
// (811 MB RSS): every feature and score kept its bytes, and duplicate ids
// were found by a scan of every record (quadratic). Features and scores now
// keep only their typed fields (a cited one is re-read and re-hashed),
// duplicate ids are a map, and files are verified in parallel batches.
// About 5-6 KiB of live heap per record: ~100 000 records project to
// ~600 MiB heap and ~1.4 GB RSS per server, the 250 000 bound to ~1.5 GiB
// heap and ~3.5 GB RSS per server (both servers load the set).
//
// Live `odys ui up` (both servers loading at once, RSS after the topology
// rendered): 31 009 records 478/436 MB (brain/eval), 39 985 613/574 MB,
// 66 119 (84 services, campaign-20261209T051000Z) 977/896 MB, the eval
// server listening 18 s, 19 s and 36 s after its start.
//
// MaxGovernanceFiles keeps the earlier bound for governance verdicts (a
// handful per episode).
const (
	MaxRecordBytes     = 32 << 20
	MaxRecordFiles     = 250000
	MaxGovernanceFiles = 20000
)

// recordFileLimit is MaxRecordFiles; a test lowers it to exercise the
// refusal without writing a quarter of a million files.
var recordFileLimit = MaxRecordFiles

// Refusal codes.
const (
	CodeNotStrictJSON     = "NOT_STRICT_JSON"
	CodeEvaluatorRecord   = "EVALUATOR_RECORD_REFUSED"
	CodeBrainViewNotIndex = "BRAINVIEW_NOT_VIA_REPLAY_INDEX"
	CodeUnknownSchema     = "UNKNOWN_SCHEMA"
	CodeSchemaInvalid     = "SCHEMA_INVALID"
	CodeRulesFailed       = "CONTRACT_RULES_FAILED"
	CodeSealMismatch      = "SEAL_MISMATCH"
	CodeUnverifiedSeal    = "UNVERIFIED_SEAL"
	CodeStateReserved     = "DATA_STATE_RESERVED"
	CodeSyntheticRefused  = "SYNTHETIC_NOT_ALLOWED"
	CodeReplayUnbound     = "REPLAY_SOURCE_NOT_BOUND"
	CodeDuplicate         = "DUPLICATE_RECORD"
	CodeDuplicateID       = "DUPLICATE_RECORD_ID"
	CodeTooLarge          = "RECORD_TOO_LARGE"
	CodeUnreadable        = "RECORD_UNREADABLE"
)

// Binding states.
const (
	Bound     = "BOUND"
	Invalid   = "INVALID"
	NotLoaded = "NOT_LOADED"
)

// refusal is a served refusal plus the path it came from (server log
// only).
type refusal struct {
	path string
	ref  providers.Refusal
}

type record struct {
	contract    string
	id          string
	file        string
	fileSHA     string
	sha         string // content seal
	raw         []byte
	claimed     string
	state       string
	sourceState string
	features    *Features
	score       *Score
	trace       *Trace
	decision    *Decision
	sequence    *Sequence
}

// Set is one verified load. It is immutable after Load.
type Set struct {
	records   []*record
	bySeal    map[string]*record
	refusals  []refusal
	views     map[string]*brainView
	viewList  []providers.BrainViewRef
	decisions map[string]providers.DecisionView
	summaries []providers.DecisionSummary
	obs       providers.Observability
	setSHA    string
	// revision 2
	sequences     []providers.SequenceView
	seqByID       map[string]int
	gov           []providers.GovernanceView
	govByDecision map[string]*providers.GovernanceView
	govRefusals   []refusal
	// govFiles are the governance files read (path -> file sha256);
	// integrityFailed is set when a view no longer hashed to its index
	// digest while excerpts were resolved
	govFiles        map[string]string
	integrityFailed bool
	// byID indexes the verified records by contract and id (duplicate
	// ids); recordsDir is where features and scores are re-read from
	byID       map[string]*record
	recordsDir string
}

var _ providers.ODYSSource = (*Set)(nil)

// Load reads, verifies and links everything named by o.
func Load(o Options) (*Set, error) {
	if _, err := schemas(); err != nil {
		return nil, err
	}
	s := &Set{bySeal: map[string]*record{}, views: map[string]*brainView{}, decisions: map[string]providers.DecisionView{},
		seqByID: map[string]int{}, govByDecision: map[string]*providers.GovernanceView{}, govFiles: map[string]string{}, byID: map[string]*record{}, recordsDir: o.RecordsDir}
	for _, ix := range o.ReplayIndexes {
		entries, refused, err := readIndex(ix, o.AllowSynthetic)
		if err != nil {
			return nil, err
		}
		for _, r := range refused {
			if o.IndexEpisodes != nil && !o.IndexEpisodes(r.RecordID) {
				continue
			}
			s.refusals = append(s.refusals, refusal{path: ix, ref: r})
		}
		for _, e := range entries {
			if _, dup := s.views[e.sha]; dup || o.IndexEpisodes != nil && !o.IndexEpisodes(e.episode) {
				continue
			}
			v, code, problems := verifyBrainView(e)
			if v == nil {
				s.refusals = append(s.refusals, refusal{path: e.path, ref: providers.Refusal{RecordID: e.episode, FileSHA256: e.sha,
					Contract: BrainViewSchema, Code: code, Problems: problems}})
				continue
			}
			s.views[e.sha] = v
			s.viewList = append(s.viewList, v.ref)
		}
	}
	sort.Slice(s.viewList, func(i, j int) bool {
		return s.viewList[i].EpisodeID+s.viewList[i].SHA256 < s.viewList[j].EpisodeID+s.viewList[j].SHA256
	})
	if o.RecordsDir != "" {
		if err := s.readDir(o); err != nil {
			return nil, err
		}
	}
	s.bind()
	if o.GovernanceDir != "" {
		if err := s.loadGovernance(o.GovernanceDir, o.Include); err != nil {
			return nil, err
		}
	}
	s.buildDecisions()
	s.buildSequences()
	s.buildObservability()
	s.buildSubjects()
	s.digest()
	for i := range s.refusals {
		if s.refusals[i].ref.Problems == nil {
			s.refusals[i].ref.Problems = []string{}
		}
	}
	sort.SliceStable(s.refusals, func(i, j int) bool { return s.refusals[i].path < s.refusals[j].path })

	return s, nil
}

func (s *Set) refuse(r *record, code string, problems []string) {
	if problems == nil {
		problems = []string{}
	}
	id := r.id
	if code == CodeEvaluatorRecord {
		id = ""
	}
	s.refusals = append(s.refusals, refusal{path: r.file, ref: providers.Refusal{RecordID: id, FileSHA256: r.fileSHA, Contract: r.contract,
		Code: code, Problems: problems}})
}

func (s *Set) readDir(o Options) error {
	root, err := os.OpenRoot(o.RecordsDir)
	if err != nil {
		return fmt.Errorf("odysrec: records directory: %w", err)
	}
	defer root.Close()
	// the index of the files first (bounded by recordFileLimit, before any
	// is read), then the files in walk order, one batch at a time: a batch
	// is verified on every CPU and admitted in order, so at most one
	// batch of file contents is held beyond what the set keeps
	var paths []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".json") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if o.Include != nil && !o.Include("records", p) {
			return nil
		}
		if len(paths) >= recordFileLimit {
			return fmt.Errorf("odysrec: more than %d record files", recordFileLimit)
		}
		paths = append(paths, p)

		return nil
	})
	if err != nil {
		return fmt.Errorf("odysrec: records directory: %w", err)
	}
	workers := runtime.GOMAXPROCS(0)
	batch := make([]checked, verifyBatch)
	for lo := 0; lo < len(paths); lo += verifyBatch {
		part := paths[lo:min(lo+verifyBatch, len(paths))]
		next := make(chan int)
		var wg sync.WaitGroup
		for range min(workers, len(part)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range next {
					batch[i] = verifyFile(root, part[i], o.AllowSynthetic)
				}
			}()
		}
		for i := range part {
			next <- i
		}
		close(next)
		wg.Wait()
		for i := range part {
			s.admit(batch[i])
			batch[i] = checked{}
		}
	}

	return nil
}

// verifyBatch is the number of record files verified at once.
const verifyBatch = 512

// checked is the outcome of verifying one record file on its own: a
// record ready to admit (raw set), or a refusal (code set).
type checked struct {
	r        *record
	raw      []byte
	code     string
	problems []string
}

// verifyFile runs every check of one file that does not depend on the
// other records (strict JSON, schema, contract rules, seal, data state). It
// touches no shared state, so readDir runs it on several files at once.
func verifyFile(root *os.Root, p string, allowSynthetic bool) checked {
	r := &record{file: p}
	f, err := root.Open(p)
	if err != nil {
		return refused(r, CodeUnreadable, nil)
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return refused(r, CodeUnreadable, nil)
	}
	if st.Size() > MaxRecordBytes {
		f.Close()
		return refused(r, CodeTooLarge, []string{fmt.Sprintf("%d bytes", st.Size())})
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxRecordBytes+1))
	f.Close()
	if err != nil || len(raw) > MaxRecordBytes {
		return refused(r, CodeUnreadable, nil)
	}
	r.fileSHA = sha256Hex(raw)
	if _, err := Canonical(raw); err != nil {
		code := CodeNotStrictJSON
		if errors.Is(err, ErrSealUnverifiable) {
			code = CodeUnverifiedSeal
		}
		return refused(r, code, []string{strings.TrimPrefix(err.Error(), "odysrec: ")})
	}
	var h head
	if err := json.Unmarshal(raw, &h); err != nil {
		return refused(r, CodeNotStrictJSON, nil)
	}
	switch {
	case len(h.TruthSeal) > 0 || len(h.SubjectSHA256) > 0 || strings.Contains(h.Schema, ".evaluation.") || strings.Contains(h.Schema, "truth"):
		// evaluator-private: its content is never repeated
		return refused(r, CodeEvaluatorRecord, nil)
	case h.SchemaVersion == BrainViewSchema:
		r.contract = BrainViewSchema
		return refused(r, CodeBrainViewNotIndex, []string{"a BrainView is served only through a replay index"})
	}
	known := false
	for _, c := range Contracts {
		known = known || c == h.Schema
	}
	if !known {
		return refused(r, CodeUnknownSchema, nil)
	}
	r.contract = h.Schema
	problems, err := SchemaProblems(r.contract, raw)
	if err != nil {
		return refused(r, CodeSchemaInvalid, []string{err.Error()})
	}
	if len(problems) > 0 {
		return refused(r, CodeSchemaInvalid, problems)
	}
	var sealed string
	rules, typed, err := rulesOf(r.contract, raw)
	if err != nil {
		return refused(r, CodeSchemaInvalid, []string{"typed decode: " + err.Error()})
	}
	switch t := typed.(type) {
	case *Features:
		r.features = t
		r.id, r.claimed, sealed = t.FeatureRecordID, t.DataState, t.Seal.ContentSHA256
	case *Score:
		r.score = t
		r.id, r.claimed, sealed = t.ScoreID, t.DataState, t.Seal.ContentSHA256
	case *Trace:
		r.trace = t
		r.id, r.claimed, sealed = t.TraceID, t.DataState, t.Seal.ContentSHA256
	case *Decision:
		r.decision = t
		r.id, r.claimed, sealed = t.DecisionID, t.DataState, t.Seal.ContentSHA256
	case *Sequence:
		r.sequence = t
		r.id, r.claimed, sealed = t.SequenceID, t.DataState, t.Seal.ContentSHA256
	}
	if len(rules) > 0 {
		return refused(r, CodeRulesFailed, rules)
	}
	content, err := ContentSHA256(raw)
	switch {
	case errors.Is(err, ErrSealUnverifiable):
		return refused(r, CodeUnverifiedSeal, []string{strings.TrimPrefix(err.Error(), "odysrec: ")})
	case err != nil:
		return refused(r, CodeNotStrictJSON, nil)
	case content != sealed:
		return refused(r, CodeSealMismatch, []string{"content_sha256 does not match the record (edited after sealing, or never sealed)"})
	}
	r.sha = content
	switch r.claimed {
	case providers.DataReplay:
	case providers.DataSynthetic:
		if !allowSynthetic {
			return refused(r, CodeSyntheticRefused, []string{"start the server with --allow-synthetic to show SYNTHETIC records"})
		}
	default:
		return refused(r, CodeStateReserved, []string{"only REPLAY and SYNTHETIC records can be served"})
	}
	return checked{r: r, raw: raw}
}

func refused(r *record, code string, problems []string) checked {
	return checked{r: r, code: code, problems: problems}
}

// admit adds a verified record to s unless it repeats a seal or an id; it
// runs in file order, so the first of two duplicates is the one served.
func (s *Set) admit(c checked) {
	r, raw := c.r, c.raw
	if c.code != "" {
		s.refuse(r, c.code, c.problems)
		return
	}
	if _, dup := s.bySeal[r.sha]; dup {
		s.refuse(r, CodeDuplicate, nil)
		return
	}
	idKey := r.contract + "\x00" + r.id
	if _, dup := s.byID[idKey]; dup {
		s.refuse(r, CodeDuplicateID, []string{"another verified record has id " + r.id})
		return
	}
	// Features and scores are the bulk of a campaign (one per service,
	// stream and window) and are served only through their typed fields; a
	// decision that cites one as evidence re-reads it (rawOf), checked
	// against the file sha256 verified here. Decisions, traces and
	// sequences keep their bytes: their views serve them whole.
	if r.contract != ContractFeatures && r.contract != ContractScore {
		r.raw = raw
	}
	s.records = append(s.records, r)
	s.bySeal[r.sha] = r
	s.byID[idKey] = r
}

// resolveRecord resolves pointers in a verified record: from its bytes when
// they were kept, else by reading its file again, which must still hash to
// the file sha256 verified at load (otherwise every pointer is
// SOURCE_INTEGRITY_FAILED and the set is marked as such).
func (s *Set) resolveRecord(x *record, ptrs []string) map[string]Excerpt {
	if x.raw != nil {
		return ResolveBytes(x.raw, ptrs)
	}
	var out map[string]Excerpt
	root, err := os.OpenRoot(s.recordsDir)
	if err == nil {
		var f *os.File
		if f, err = root.Open(x.file); err == nil {
			out = ResolveStream(io.LimitReader(f, MaxRecordBytes+1), x.fileSHA, ptrs)
			f.Close()
		}
		root.Close()
	}
	if err != nil {
		out = map[string]Excerpt{}
		for _, p := range ptrs {
			out[p] = Excerpt{Status: SourceIntegrityFailed}
		}
	}
	for _, e := range out {
		if e.Status == SourceIntegrityFailed {
			s.integrityFailed = true
		}
	}

	return out
}

// bind derives every record's data state from its hash links, in data-flow
// order; a REPLAY claim that does not bind to a verified REPLAY source is
// refused.
func (s *Set) bind() {
	order := map[string]int{ContractFeatures: 0, ContractScore: 1, ContractDecision: 2, ContractTrace: 3, ContractSequence: 4}
	sort.SliceStable(s.records, func(i, j int) bool {
		a, b := s.records[i], s.records[j]
		if order[a.contract] != order[b.contract] {
			return order[a.contract] < order[b.contract]
		}

		return a.id < b.id
	})
	kept := s.records[:0]
	drop := func(r *record, why string) {
		delete(s.bySeal, r.sha)
		s.refuse(r, CodeReplayUnbound, []string{why})
	}
	for _, r := range s.records {
		replay := r.claimed == providers.DataReplay
		switch r.contract {
		case ContractFeatures:
			if replay && !s.replayView(r.features.Source.SHA256) {
				drop(r, "source.sha256 is not a verified REPLAY BrainView")
				continue
			}
			r.state = r.claimed
		case ContractScore:
			fr := s.bySeal[r.score.FeatureRecord.ContentSHA256]
			if replay && (fr == nil || fr.contract != ContractFeatures || fr.state != providers.DataReplay) {
				drop(r, "feature_record.content_sha256 is not a verified REPLAY feature record")
				continue
			}
			r.state, r.sourceState = providers.DataShadow, r.claimed
		case ContractDecision:
			if replay && !s.replayView(r.decision.Inputs.BrainViewSHA256) {
				drop(r, "inputs.brainview_sha256 is not a verified REPLAY BrainView")
				continue
			}
			r.state = r.claimed
		case ContractTrace:
			if replay {
				ok := false
				for _, d := range kept {
					if d.contract == ContractDecision && d.state == providers.DataReplay && d.decision.Investigation.TraceSHA256 == r.sha &&
						len(decisionTraceProblems(d.decision, r.trace)) == 0 {
						ok = true
					}
				}
				if !ok {
					drop(r, "no verified REPLAY decision binds this trace")
					continue
				}
			}
			r.state = r.claimed
		case ContractSequence:
			// a REPLAY sequence indexes decisions about a verified REPLAY
			// view; its chain is checked in buildSequences
			if replay && !s.replayView(r.sequence.BrainViewSHA256) {
				drop(r, "brainview_sha256 is not a verified REPLAY BrainView")
				continue
			}
			r.state = r.claimed
		}
		kept = append(kept, r)
	}
	s.records = kept
}

// replayView reports whether sha is a verified view served as REPLAY (a
// SYNTHETIC view of a synthetic bundle never makes a record REPLAY).
func (s *Set) replayView(sha string) bool {
	v := s.views[sha]

	return v != nil && v.ref.DataState == providers.DataReplay
}

func (s *Set) find(contract, sha string) *record {
	if r := s.bySeal[sha]; r != nil && r.contract == contract {
		return r
	}

	return nil
}

func ptr[T any](v T) *T { return &v }

func (s *Set) buildDecisions() {
	// each REPLAY BrainView is read once for the pointers of every decision
	// that cites it (a view can be tens of megabytes; an incident's
	// reassessments cite the same view many times)
	viewPtrs := map[string][]string{}
	for _, r := range s.records {
		if r.contract == ContractDecision {
			for _, e := range r.decision.Evidence {
				if s.views[e.SourceSHA256] != nil {
					viewPtrs[e.SourceSHA256] = append(viewPtrs[e.SourceSHA256], e.JSONPointer)
				}
			}
		}
	}
	viewExcerpts := map[string]map[string]Excerpt{}
	for sha, ptrs := range viewPtrs {
		viewExcerpts[sha] = s.views[sha].resolve(ptrs)
		for _, e := range viewExcerpts[sha] {
			if e.Status == SourceIntegrityFailed {
				s.integrityFailed = true
			}
		}
	}
	for _, r := range s.records {
		if r.contract != ContractDecision {
			continue
		}
		d := r.decision
		sum := providers.DecisionSummary{DecisionID: d.DecisionID, IncidentID: d.Incident.IncidentID, EpisodeRef: d.Incident.EpisodeRef,
			DataState: r.state, Mode: d.Mode, DecidedAt: d.DecidedAt, Outcome: d.Outcome.Kind, Confidence: d.Confidence.Value,
			EvidenceGrade: d.Confidence.EvidenceGrade, PolicyResult: d.Policy.Result, ContentSHA256: r.sha}
		if d.Outcome.SelectedActionID != nil {
			for _, a := range d.CandidateActions {
				if a.ActionID == *d.Outcome.SelectedActionID {
					sum.SelectedAction = a.Kind + " " + a.Target
				}
			}
		}
		for _, h := range d.Hypotheses {
			if h.Status == "LEADING" {
				sum.LeadingHypothesis = h.HypothesisID
			}
		}
		view := providers.DecisionView{Record: json.RawMessage(r.raw)}
		// trace binding
		view.Trace = providers.TraceBinding{Status: NotLoaded, SHA256: d.Investigation.TraceSHA256, Problems: []string{}}
		if t := s.find(ContractTrace, d.Investigation.TraceSHA256); t != nil {
			if p := decisionTraceProblems(d, t.trace); len(p) > 0 {
				view.Trace.Status, view.Trace.Problems = Invalid, p
			} else {
				view.Trace.Status, view.Trace.DataState, view.Trace.Record = Bound, t.state, json.RawMessage(t.raw)
			}
		}
		sum.TraceBinding = view.Trace.Status
		// inputs
		bind := func(contract, sha string) providers.Binding {
			b := providers.Binding{SHA256: sha, Status: NotLoaded}
			if x := s.find(contract, sha); x != nil {
				b.Status, b.RecordID, b.DataState = Bound, x.id, x.state
			}
			return b
		}
		view.Inputs.BrainView = providers.Binding{SHA256: d.Inputs.BrainViewSHA256, Status: NotLoaded}
		if v := s.views[d.Inputs.BrainViewSHA256]; v != nil {
			view.Inputs.BrainView.Status, view.Inputs.BrainView.RecordID, view.Inputs.BrainView.DataState = Bound, v.ref.EpisodeID, v.ref.DataState
		}
		view.Inputs.Features, view.Inputs.Scores = []providers.Binding{}, []providers.Binding{}
		for _, h := range d.Inputs.FeatureRecordSHA256s {
			view.Inputs.Features = append(view.Inputs.Features, bind(ContractFeatures, h))
		}
		for _, h := range d.Inputs.ScoreSHA256s {
			view.Inputs.Scores = append(view.Inputs.Scores, bind(ContractScore, h))
		}
		// evidence: one resolution pass per source
		want := map[string][]string{}
		for _, e := range d.Evidence {
			want[e.SourceSHA256] = append(want[e.SourceSHA256], e.JSONPointer)
		}
		resolved := map[string]map[string]Excerpt{}
		kinds, states := map[string]string{}, map[string]string{}
		for sha, ptrs := range want {
			if v := s.views[sha]; v != nil {
				resolved[sha], kinds[sha], states[sha] = viewExcerpts[sha], BrainViewSchema, v.ref.DataState
			} else if x := s.bySeal[sha]; x != nil {
				resolved[sha], kinds[sha], states[sha] = s.resolveRecord(x, ptrs), x.contract, weakest(x.state, x.state, x.sourceState)
			}
		}
		view.Evidence = []providers.EvidenceLink{}
		for _, e := range d.Evidence {
			l := providers.EvidenceLink{EvidenceID: e.EvidenceID, Kind: e.Kind, SourceSHA256: e.SourceSHA256, JSONPointer: e.JSONPointer,
				Summary: e.Summary, SourceKind: kinds[e.SourceSHA256], SourceState: states[e.SourceSHA256], Status: SourceNotLoaded}
			if ex, ok := resolved[e.SourceSHA256][e.JSONPointer]; ok {
				l.Status, l.Bytes = ex.Status, ex.Bytes
				if ex.Status == Resolved {
					l.Value = ex.Value
				}
			}
			view.Evidence = append(view.Evidence, l)
		}
		view.Summary = sum
		view.Revision2 = revision2Of(d)
		view.Explanation = explanationOf(d)
		view.Admission = s.admission(r)
		if g := s.govByDecision[r.sha]; g != nil {
			view.Governance = ptr(*g)
		}
		s.decisions[d.DecisionID] = view
		s.summaries = append(s.summaries, sum)
	}
	sort.Slice(s.summaries, func(i, j int) bool {
		return s.summaries[i].DecidedAt+s.summaries[i].DecisionID < s.summaries[j].DecidedAt+s.summaries[j].DecisionID
	})
}

// StreamIDs are the six frozen SHADOW scoring streams.
var StreamIDs = []string{"M1", "M2", "M3", "M4", "M5-D01", "M5-D02"}

func (s *Set) buildObservability() {
	byStream := map[string][]*record{}
	for _, r := range s.records {
		if r.contract == ContractScore {
			byStream[r.score.Stream.StreamID] = append(byStream[r.score.Stream.StreamID], r)
		}
	}
	for _, id := range StreamIDs {
		rs := byStream[id]
		st := providers.StreamStatus{StreamID: id, Status: "NO_RECORD", Parity: "NOT_REPORTED", DataState: providers.DataShadow, Records: len(rs)}
		if len(rs) == 0 {
			st.Reason = "NO_VERIFIED_SCORE_RECORD"
			s.obs.Streams = append(s.obs.Streams, st)
			continue
		}
		sort.SliceStable(rs, func(i, j int) bool { return rs[i].score.ProducedAt+rs[i].id < rs[j].score.ProducedAt+rs[j].id })
		latest := rs[len(rs)-1]
		sc := latest.score
		// a non-golden evidence class labels the stream when ANY of its
		// SCORED records carries it, not only when the latest one does
		var pe *ScoreParityEvidence
		unattested := 0 // SCORED records without parity_evidence
		for _, r := range rs {
			if r.score.Status == "SCORED" {
				st.Scored++
				if r.score.ParityEvidence != nil {
					pe = r.score.ParityEvidence
				} else {
					unattested++
				}
			} else {
				st.NotScoreable++
			}
		}
		st.Status, st.LatestScoreID, st.SourceDataState = sc.Status, sc.ScoreID, latest.sourceState
		if sc.NotScoreable != nil {
			st.Reason, st.Detail = sc.NotScoreable.Reason, sc.NotScoreable.Detail
		}
		switch {
		case st.Reason == "GOLDEN_VECTOR_PARITY_UNVERIFIED":
			st.Parity = "UNVERIFIED"
		case st.Reason == "GOLDEN_VECTOR_PARITY_FAILED":
			st.Parity = "FAILED"
		case pe != nil:
			// a non-golden evidence class: never shown as golden-attested
			note := pe.Class + ": SHADOW only; NOT historical golden-vector parity. Limitations: " + strings.Join(pe.Limitations, " | ")
			if m5Stream(id) && unattested > 0 {
				note += fmt.Sprintf(". %d SCORED record(s) without parity_evidence are not attested", unattested)
			}
			if st.Reason != "" {
				note += ". Latest record: " + st.Reason + ": " + st.Detail
			}
			st.Parity, st.Detail = pe.Class, note
		case m5Stream(id) && st.Scored > 0:
			// an M5 score without evidence (an old record, or another
			// producer): historical golden parity is unverified for M5, so it
			// is never shown as attested
			note := fmt.Sprintf("%d M5 SCORED record(s) without parity_evidence: historical golden-vector parity is UNVERIFIED for M5; not attested", st.Scored)
			if st.Reason != "" {
				note += ". Latest record: " + st.Reason + ": " + st.Detail
			}
			st.Parity, st.Detail = "UNVERIFIED", note
		case sc.Status == "SCORED":
			// the contract admits SCORED only after parity; Mission Control
			// cannot re-check it
			st.Parity = "PRODUCER_ATTESTED"
		}
		st.Score, st.Threshold = sc.Score, sc.Threshold.Value
		if sc.Verdict != nil {
			st.Verdict = *sc.Verdict
		}
		st.ArtifactHashVerified = ptr(sc.Artifact.HashVerified)
		st.MissingFraction, st.CadenceOK = ptr(sc.DataQuality.MissingFraction), ptr(sc.DataQuality.CadenceOK)
		st.Runtime = &providers.StreamRuntime{DurationMs: sc.Runtime.DurationMs, Platform: sc.Runtime.Platform, Python: sc.Runtime.Python}
		s.obs.Streams = append(s.obs.Streams, st)
	}
	s.obs.Features = []providers.FeatureSummary{}
	for _, r := range s.records {
		if r.contract != ContractFeatures {
			continue
		}
		f := r.features
		s.obs.Features = append(s.obs.Features, providers.FeatureSummary{FeatureRecordID: f.FeatureRecordID, ContractID: f.FeatureContract.ContractID,
			DataState: r.state, SourceSHA256: f.Source.SHA256, WindowFrom: f.Window.From, WindowTo: f.Window.To,
			NFeatures: len(f.Features), NMissing: f.Missingness.NMissing, MissingFraction: f.Missingness.MissingFraction,
			CadenceOK: f.Source.CadenceOK, SampleIntervalS: f.Source.SampleIntervalS, RequiredS: f.FeatureContract.RequiredIntervalS,
			ContentSHA256: r.sha, SubjectKind: subjectKind(f.Subject), SubjectID: subjectID(f.Subject), ObservedThrough: deref(f.Source.ObservedThrough)})
	}
	// disagreement: thresholded SCORED verdicts of different streams over
	// one source window (feature record source sha + window)
	type key struct{ src, from, to string }
	verdicts := map[key]map[string]string{}
	for _, r := range s.records {
		if r.contract != ContractScore || r.score.Status != "SCORED" || r.score.Verdict == nil {
			continue
		}
		v := *r.score.Verdict
		fr := s.find(ContractFeatures, r.score.FeatureRecord.ContentSHA256)
		if fr == nil || (v != "ANOMALOUS" && v != "NOT_ANOMALOUS") {
			continue
		}
		k := key{fr.features.Source.SHA256, fr.features.Window.From, fr.features.Window.To}
		if verdicts[k] == nil {
			verdicts[k] = map[string]string{}
		}
		verdicts[k][r.score.Stream.StreamID] = v
	}
	d := providers.Disagreement{Status: "NOT_COMPUTABLE", Reason: "FEWER_THAN_TWO_THRESHOLDED_STREAMS_SCORED_ONE_WINDOW"}
	for _, m := range verdicts {
		if len(m) < 2 {
			continue
		}
		d.WindowsCompared++
		seen := map[string]bool{}
		for _, v := range m {
			seen[v] = true
		}
		if len(seen) > 1 {
			d.WindowsDisagreeing++
		}
	}
	if d.WindowsCompared > 0 {
		d.Status, d.Reason = "COMPUTED", ""
	}
	s.obs.Disagreement = d
}

func (s *Set) digest() {
	var parts []string
	for _, r := range s.records {
		parts = append(parts, r.contract+":"+r.sha)
	}
	for _, v := range s.viewList {
		parts = append(parts, BrainViewSchema+":"+v.SHA256)
	}
	for _, g := range s.gov {
		parts = append(parts, GovernanceSchema+":"+g.VerdictSHA256)
	}
	sort.Strings(parts)
	s.setSHA = sha256Hex([]byte(strings.Join(parts, "\n")))
}

// rank orders data states by trust.
func rank(state string) int {
	switch state {
	case providers.DataReplay:
		return 3
	case providers.DataShadow:
		return 2
	case providers.DataSynthetic:
		return 1
	}

	return 4 // empty: no constraint
}

// weakest is the least trusted of states (empty ones ignored), or def.
func weakest(def string, states ...string) string {
	out := ""
	for _, st := range states {
		if st != "" && (out == "" || rank(st) < rank(out)) {
			out = st
		}
	}
	if out == "" {
		return def
	}

	return out
}

// ---------------------------------------------------------------- providers.ODYSSource

// Index answers the verified record index and every refusal.
func (s *Set) Index(context.Context) providers.ODYSAnswer {
	ix := providers.RecordIndex{Records: []providers.RecordRef{}, Refusals: []providers.Refusal{}, BrainViews: s.viewList, SetSHA256: s.setSHA}
	for _, r := range s.refusals {
		ix.Refusals = append(ix.Refusals, r.ref)
	}
	if ix.BrainViews == nil {
		ix.BrainViews = []providers.BrainViewRef{}
	}
	var states []string
	for _, r := range s.records {
		ix.Records = append(ix.Records, providers.RecordRef{Contract: r.contract, RecordID: r.id, ContentSHA256: r.sha,
			SealStatus: "VERIFIED", DataState: r.state, SourceDataState: r.sourceState})
		states = append(states, r.state, r.sourceState)
	}
	for _, v := range s.viewList {
		states = append(states, v.DataState)
	}

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, states...), Contract: "odys.records.index", Digest: s.setSHA, Data: ix}
}

// Decisions answers the decision summaries.
func (s *Set) Decisions(context.Context) providers.ODYSAnswer {
	out := append([]providers.DecisionSummary{}, s.summaries...)
	var states []string
	for _, d := range out {
		states = append(states, d.DataState)
	}

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, states...), Contract: ContractDecision, Digest: s.setSHA, Data: out}
}

// Decision answers one decision's Brain view.
func (s *Set) Decision(_ context.Context, id string) (providers.ODYSAnswer, bool) {
	v, ok := s.decisions[id]
	if !ok {
		return providers.ODYSAnswer{}, false
	}
	states := []string{v.Summary.DataState, v.Trace.DataState, v.Inputs.BrainView.DataState}
	for _, e := range v.Evidence {
		if e.Status == Resolved {
			states = append(states, e.SourceState)
		}
	}

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, states...), Contract: ContractDecision, Digest: v.Summary.ContentSHA256, Data: v}, true
}

// Observability answers the six-stream AI Observability view.
func (s *Set) Observability(context.Context) providers.ODYSAnswer {
	states := []string{providers.DataShadow}
	for _, st := range s.obs.Streams {
		if st.Records > 0 {
			states = append(states, st.DataState, st.SourceDataState)
		}
	}
	for _, f := range s.obs.Features {
		states = append(states, f.DataState)
	}

	return providers.ODYSAnswer{State: weakest(providers.DataShadow, states...), Contract: ContractScore, Digest: s.setSHA, Data: s.obs}
}

// Replays answers the verified BrainViews, in the weakest of their data
// states (SYNTHETIC when any is synthetic, or when there is none: nothing is
// claimed).
func (s *Set) Replays(context.Context) providers.ODYSAnswer {
	out := append([]providers.BrainViewRef{}, s.viewList...)
	var states []string
	for _, v := range out {
		states = append(states, v.DataState)
	}

	return providers.ODYSAnswer{State: weakest(providers.DataSynthetic, states...), Contract: BrainViewSchema, Digest: s.setSHA, Data: out}
}

// DecisionSeal reports the decision whose content seal is sha (for the
// evaluator plane, which binds evaluation subjects to decisions).
// SequenceSeal reports the verified decision sequence whose content seal is
// sha.
func (s *Set) SequenceSeal(sha string) (id, state string, ok bool) {
	if r := s.find(ContractSequence, sha); r != nil {
		return r.id, r.state, true
	}

	return "", "", false
}

// SequenceDecisions is the number of decisions the verified sequence record
// with content digest sha lists (ok false when there is none).
func (s *Set) SequenceDecisions(sha string) (int, bool) {
	if r := s.find(ContractSequence, sha); r != nil && r.sequence != nil {
		return len(r.sequence.Decisions), true
	}

	return 0, false
}

// SequenceIdentity is the episode_ref and data_state of the verified sequence
// record with content digest sha (ok false when there is none).
func (s *Set) SequenceIdentity(sha string) (episodeRef, dataState string, ok bool) {
	if r := s.find(ContractSequence, sha); r != nil && r.sequence != nil {
		return r.sequence.EpisodeRef, r.sequence.DataState, true
	}

	return "", "", false
}

// DecisionRecords is the number of verified decision records of the set.
func (s *Set) DecisionRecords() int {
	n := 0
	for _, r := range s.records {
		if r.contract == ContractDecision {
			n++
		}
	}

	return n
}

// EpisodeState reports the least trusted data state of the verified
// decisions and sequences of one episode (SYNTHETIC before REPLAY).
func (s *Set) EpisodeState(episode string) (state string, ok bool) {
	for _, r := range s.records {
		ref := ""
		switch {
		case r.decision != nil:
			ref = r.decision.Incident.EpisodeRef
		case r.sequence != nil:
			ref = r.sequence.EpisodeRef
		}
		if ref != episode || ref == "" {
			continue
		}
		if !ok || r.state == "SYNTHETIC" {
			state, ok = r.state, true
		}
	}

	return state, ok
}

func (s *Set) DecisionSeal(sha string) (id, state string, ok bool) {
	if r := s.find(ContractDecision, sha); r != nil {
		return r.id, r.state, true
	}

	return "", "", false
}
