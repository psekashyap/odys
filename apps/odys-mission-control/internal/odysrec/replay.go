package odysrec

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Replay indexes: the only thing that makes a BrainView REPLAY. A BrainView
// is served as REPLAY when its sha256 is listed by a replay index the
// operator named, and the file named by that index re-hashes to that value
// and passes the arena.brainview.v1 verifier (internal/brainplane). Two
// index formats exist:
//
//   - odys.evidence-pack.brain-index.v1 (BRAIN-INDEX.json, written by
//     apps/odys-demo/evidence_pack.py beside the sealed Factory views it
//     verified, each with leakage_precheck PASS);
//   - the Factory V2 P6 test-fixture PROVENANCE.json
//     (factory/tests/fixtures/brainview_episodes), whose reduced views are subsets of
//     sealed views: served as REPLAY with reduced=true and the full view's
//     sha256.
//
// Index paths name only Brain-safe files. The P6 fixture directories are
// named after fault families, so neither those names nor any index path
// other than the index's own base name is ever served.

// Index kinds.
const (
	IndexEvidencePack = "odys.evidence-pack.brain-index.v1"
	IndexP6Fixture    = "factory-v2.p6-fixture-provenance"
	// IndexD9Fixture is lane B's index of historical Day 9 5 s custody
	// fixtures projected to arena.brainview.v1 (apps/odys-models): accepted
	// only with origin DAY9_CUSTODY_RAW_5S_FIXTURE, and every view it lists
	// is labelled a fixture, never a Factory episode.
	IndexD9Fixture = "odys.models.fixture-index.v1"
	d9Origin       = "DAY9_CUSTODY_RAW_5S_FIXTURE"
	// IndexD9FixtureRC is lane B's index of the same fixtures projected to
	// the release-candidate shape (RC-1..RC-4): origin
	// DAY9_CUSTODY_RAW_5S_FIXTURE_RC, per-entry data_state, leakage precheck
	// PASS_RC4 (the 72427b7 allowlist's only finding is metrics_from).
	IndexD9FixtureRC = "odys.models.fixture-index.v2"
	// IndexBundle is the index odys-export writes into the Brain partition
	// of a FACTORY_V2_EPISODE bundle (Phase H): one entry, the episode's
	// view, byte-identical to the archive's one BRAIN member. It is read
	// only from a sealed bundle partition (LoadBundle). REPLAY takes its
	// label from the source pack kind; SYNTHETIC (a labelled synthetic
	// bundle) needs AllowSynthetic and is never served as REPLAY.
	IndexBundle    = "odys.bundle.brain-index.v1"
	d9OriginRC     = "DAY9_CUSTODY_RAW_5S_FIXTURE_RC"
	rc4OnlyFinding = "key metrics_from at $.window is not in the brainview allowlist"
)

// Display labels (providers.BrainViewRef.DisplayLabel): what a person is
// shown about where a REPLAY view comes from. Decided by the verified index.
const (
	LabelFreshLive = "REPLAY OF FRESH LIVE EXPERIMENT"
	// LabelReshaped replaces LabelFreshLive for a bundle whose export
	// declared its source reshaped (evidence_class RESHAPED_QUALIFICATION_STORE,
	// odys-export --evidence-class): never shown as a fresh live experiment.
	LabelReshaped    = "REPLAY OF RESHAPED EPISODES (NOT AN INSTALLED RELEASE)"
	LabelDevelopment = "REPLAY (development)"
	LabelHistorical  = "HISTORICAL FIXTURE"
	LabelReduced     = "REDUCED TEST FIXTURE"
	LabelSynthetic   = "SYNTHETIC TEST FIXTURE"
)

// View origins (providers.BrainViewRef.Origin), decided by the verified
// index kind, never by a path.
const (
	OriginFactorySealed = "FACTORY_SEALED_VIEW"
	OriginP6Reduced     = "FACTORY_P6_REDUCED_FIXTURE"
	OriginD9Fixture     = "DAY9_CUSTODY_5S_FIXTURE"
	OriginSynthetic     = "SYNTHETIC_FIXTURE"
)

// Arena check outcomes.
const (
	ArenaVerified     = "VERIFIED"
	ArenaNotCanonical = "NOT_CANONICAL"
)

// MaxBrainViewBytes bounds one BrainView (the largest sealed view is 77 MB).
const MaxBrainViewBytes = 512 << 20

var (
	// ErrIndex refuses an unreadable or unrecognized replay index.
	ErrIndex = errors.New("odysrec: replay index")
	shaRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	epRe     = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	// a dual-cadence pack may name its BRAIN_5S view <ep>.brainview-5s.json
	fileRe = regexp.MustCompile(`^ep-[0-9a-f]{20}\.brainview(-5s)?\.json$`)
	keyRe  = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	// evidenceLabelRe mirrors export.EvidenceLabelPattern
	evidenceLabelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 (),.;_-]{0,159}$`)
	d9EpRe          = regexp.MustCompile(`^d9fx-[0-9a-f]{16}(-[a-z0-9]{1,16})?$`)
	d9rcEpRe        = regexp.MustCompile(`^d9rc-[0-9a-f]{16}(-[a-z0-9-]{1,24})?$`)
)

type indexEntry struct {
	// want5s: the index names this view as the dual-cadence BRAIN_5S view,
	// which must verify under the release-candidate shape
	want5s  bool
	episode string
	sha     string
	path    string // absolute; never served
	reduced bool
	full    string
	origin  string
	label   string
	// evidence is a bundle index's evidence_label
	evidence string
	pack     string
	index    providers.IndexRef
	// state is the view's data state (REPLAY unless the index of a synthetic
	// bundle or fixture says SYNTHETIC)
	state string
}

// brainView is one verified BrainView (REPLAY, or SYNTHETIC when its index says so).
type brainView struct {
	ref   providers.BrainViewRef
	path  string
	world providers.ReplayWorld
}

func readIndex(path string, allowSynthetic bool) ([]indexEntry, []providers.Refusal, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrIndex, err)
	}
	if _, err := Canonical(raw); err != nil { // strict: one object, no duplicate keys
		return nil, nil, fmt.Errorf("%w: %s: %v", ErrIndex, filepath.Base(path), err)
	}
	ref := providers.IndexRef{File: filepath.Base(path), SHA256: sha256Hex(raw)}
	dir := filepath.Dir(path)
	var probe struct {
		Schema    string          `json:"schema"`
		DataState string          `json:"data_state"`
		Origin    string          `json:"origin"`
		PackKind  string          `json:"pack_kind"`
		Episodes  json.RawMessage `json:"episodes"`
		// bundle index only (odys-export --evidence-label, --evidence-class)
		EvidenceLabel string `json:"evidence_label"`
		EvidenceClass string `json:"evidence_class"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, nil, fmt.Errorf("%w: %s: %v", ErrIndex, ref.File, err)
	}
	var out []indexEntry
	var refused []providers.Refusal
	switch {
	case probe.Schema == IndexBundle:
		ref.Kind = IndexBundle
		var eps []packIndexItem
		if err := json.Unmarshal(probe.Episodes, &eps); err != nil || len(eps) != 1 {
			return nil, nil, fmt.Errorf("%w: %s: a bundle index names exactly one episode", ErrIndex, ref.File)
		}
		e := eps[0]
		// the view member is <ep>.brainview.json, or <ep>.brainview-5s.json
		// for a dual-cadence BRAIN_5S view, which must then verify under
		// the release-candidate shape (LoadBundle); a nested brainview_5s
		// block names the second view of a dual-cadence pack
		views, ok := e.views(true)
		if !ok || e.LeakagePrecheck != "PASS" || len(e.LeakageProblems) > 0 {
			return nil, nil, fmt.Errorf("%w: %s: malformed bundle index entry", ErrIndex, ref.File)
		}
		if l := probe.EvidenceLabel; l != "" && (!evidenceLabelRe.MatchString(l) || strings.Contains(l, "..") || strings.Contains(" "+l, " .")) {
			return nil, nil, fmt.Errorf("%w: %s: evidence_label", ErrIndex, ref.File)
		}
		if probe.EvidenceClass != "" && probe.EvidenceClass != EvidenceClassReshaped {
			return nil, nil, fmt.Errorf("%w: %s: evidence_class %q", ErrIndex, ref.File, probe.EvidenceClass)
		}
		ie := indexEntry{episode: e.EpisodeID, pack: probe.PackKind, index: ref,
			state: providers.DataReplay, origin: OriginFactorySealed, label: LabelDevelopment, evidence: probe.EvidenceLabel}
		switch probe.DataState {
		case providers.DataReplay:
			switch {
			case probe.EvidenceClass == EvidenceClassReshaped:
				ie.label = LabelReshaped
			case probe.PackKind == "CAMPAIGN":
				ie.label = LabelFreshLive
			}
		case providers.DataSynthetic:
			if !allowSynthetic {
				return nil, nil, fmt.Errorf("%w: %s: a SYNTHETIC bundle index needs --allow-synthetic", ErrIndex, ref.File)
			}
			ie.state, ie.origin, ie.label = providers.DataSynthetic, OriginSynthetic, LabelSynthetic
		default:
			return nil, nil, fmt.Errorf("%w: %s: data_state %q", ErrIndex, ref.File, probe.DataState)
		}
		for _, v := range views {
			x := ie
			x.sha, x.path, x.want5s = v.sha, filepath.Join(dir, v.file), v.is5s
			out = append(out, x)
		}
	case probe.Schema == IndexEvidencePack:
		ref.Kind = IndexEvidencePack
		if probe.DataState != providers.DataReplay {
			return nil, nil, fmt.Errorf("%w: %s: data_state %q is not REPLAY", ErrIndex, ref.File, probe.DataState)
		}
		var eps []packIndexItem
		if err := json.Unmarshal(probe.Episodes, &eps); err != nil {
			return nil, nil, fmt.Errorf("%w: %s: episodes: %v", ErrIndex, ref.File, err)
		}
		for _, e := range eps {
			views, ok := e.views(false)
			if !ok {
				return nil, nil, fmt.Errorf("%w: %s: malformed episode entry", ErrIndex, ref.File)
			}
			if e.LeakagePrecheck != "PASS" || len(e.LeakageProblems) > 0 {
				refused = append(refused, providers.Refusal{RecordID: e.EpisodeID, FileSHA256: e.SHA256, Contract: BrainViewSchema,
					Code: "LEAKAGE_PRECHECK_NOT_PASS", Problems: []string{}})
				continue
			}
			label := LabelDevelopment // CREDITED_14 (or a pack that names no kind): development replay
			if probe.PackKind == "CAMPAIGN" {
				label = LabelFreshLive
			}
			for _, v := range views {
				out = append(out, indexEntry{episode: e.EpisodeID, sha: v.sha, path: filepath.Join(dir, v.file), origin: OriginFactorySealed,
					label: label, pack: probe.PackKind, index: ref, want5s: v.is5s})
			}
		}
	case probe.Schema == IndexD9FixtureRC:
		ref.Kind = IndexD9FixtureRC
		if probe.DataState != providers.DataReplay || probe.Origin != d9OriginRC {
			return nil, nil, fmt.Errorf("%w: %s: a candidate fixture index must be REPLAY with origin %s", ErrIndex, ref.File, d9OriginRC)
		}
		var eps []struct {
			SHA256          string   `json:"brainview_sha256"`
			EpisodeID       string   `json:"episode_id"`
			File            string   `json:"file"`
			DataState       string   `json:"data_state"`
			LeakagePrecheck string   `json:"leakage_precheck"`
			LeakageProblems []string `json:"leakage_problems"`
		}
		if err := json.Unmarshal(probe.Episodes, &eps); err != nil {
			return nil, nil, fmt.Errorf("%w: %s: episodes: %v", ErrIndex, ref.File, err)
		}
		for _, e := range eps {
			if !shaRe.MatchString(e.SHA256) || !d9rcEpRe.MatchString(e.EpisodeID) || e.File != e.EpisodeID+".brainview.json" {
				return nil, nil, fmt.Errorf("%w: %s: malformed fixture entry", ErrIndex, ref.File)
			}
			ok := e.LeakagePrecheck == "PASS" && len(e.LeakageProblems) == 0
			if e.LeakagePrecheck == "PASS_RC4" {
				ok = len(e.LeakageProblems) > 0
				for _, p := range e.LeakageProblems {
					ok = ok && p == rc4OnlyFinding
				}
			}
			if !ok {
				refused = append(refused, providers.Refusal{RecordID: e.EpisodeID, FileSHA256: e.SHA256, Contract: BrainViewSchema,
					Code: "LEAKAGE_PRECHECK_NOT_PASS", Problems: []string{}})
				continue
			}
			if e.DataState != providers.DataReplay {
				// a SYNTHETIC entry (an edited copy) is never served as REPLAY
				refused = append(refused, providers.Refusal{RecordID: e.EpisodeID, FileSHA256: e.SHA256, Contract: BrainViewSchema,
					Code: "VIEW_NOT_REPLAY", Problems: []string{"the index declares this view " + e.DataState}})
				continue
			}
			out = append(out, indexEntry{episode: e.EpisodeID, sha: e.SHA256, path: filepath.Join(dir, e.File), origin: OriginD9Fixture,
				label: LabelHistorical, index: ref})
		}
	case probe.Schema == IndexD9Fixture:
		ref.Kind = IndexD9Fixture
		if probe.DataState != providers.DataReplay || probe.Origin != d9Origin {
			return nil, nil, fmt.Errorf("%w: %s: a fixture index must be REPLAY with origin %s", ErrIndex, ref.File, d9Origin)
		}
		var eps []struct {
			SHA256          string   `json:"brainview_sha256"`
			EpisodeID       string   `json:"episode_id"`
			File            string   `json:"file"`
			LeakagePrecheck string   `json:"leakage_precheck"`
			LeakageProblems []string `json:"leakage_problems"`
		}
		if err := json.Unmarshal(probe.Episodes, &eps); err != nil {
			return nil, nil, fmt.Errorf("%w: %s: episodes: %v", ErrIndex, ref.File, err)
		}
		for _, e := range eps {
			if !shaRe.MatchString(e.SHA256) || !d9EpRe.MatchString(e.EpisodeID) || e.File != e.EpisodeID+".brainview.json" {
				return nil, nil, fmt.Errorf("%w: %s: malformed fixture entry", ErrIndex, ref.File)
			}
			if e.LeakagePrecheck != "PASS" || len(e.LeakageProblems) > 0 {
				refused = append(refused, providers.Refusal{RecordID: e.EpisodeID, FileSHA256: e.SHA256, Contract: BrainViewSchema,
					Code: "LEAKAGE_PRECHECK_NOT_PASS", Problems: []string{}})
				continue
			}
			out = append(out, indexEntry{episode: e.EpisodeID, sha: e.SHA256, path: filepath.Join(dir, e.File), origin: OriginD9Fixture,
				label: LabelHistorical, index: ref})
		}
	case probe.Schema == "" && len(probe.Episodes) > 0 && probe.Episodes[0] == '{':
		ref.Kind = IndexP6Fixture
		// the index's data_state decides what its views are: absent or REPLAY,
		// reduced subsets of sealed Factory views (REPLAY); SYNTHETIC, generated
		// fixtures (the public tree's), served only with allowSynthetic and never
		// as REPLAY. An episode entry may repeat the state, never contradict it.
		state, origin, label := providers.DataReplay, OriginP6Reduced, LabelReduced
		switch probe.DataState {
		case "", providers.DataReplay:
		case providers.DataSynthetic:
			if !allowSynthetic {
				return nil, nil, fmt.Errorf("%w: %s: a SYNTHETIC fixture index needs --allow-synthetic", ErrIndex, ref.File)
			}
			state, origin, label = providers.DataSynthetic, OriginSynthetic, LabelSynthetic
		default:
			return nil, nil, fmt.Errorf("%w: %s: data_state %q", ErrIndex, ref.File, probe.DataState)
		}
		var eps map[string]struct {
			EpisodeID string `json:"episode_id"`
			Reduced   string `json:"reduced_brainview_sha256"`
			Full      string `json:"source_brainview_sha256"`
			DataState string `json:"data_state"`
		}
		if err := json.Unmarshal(probe.Episodes, &eps); err != nil {
			return nil, nil, fmt.Errorf("%w: %s: episodes: %v", ErrIndex, ref.File, err)
		}
		keys := make([]string, 0, len(eps))
		for k := range eps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			e := eps[k]
			if !keyRe.MatchString(k) || !shaRe.MatchString(e.Reduced) || !shaRe.MatchString(e.Full) || !epRe.MatchString(e.EpisodeID) {
				return nil, nil, fmt.Errorf("%w: %s: malformed episode entry", ErrIndex, ref.File)
			}
			if e.DataState != "" && e.DataState != state {
				return nil, nil, fmt.Errorf("%w: %s: episode data_state %q contradicts the index (%s)", ErrIndex, ref.File, e.DataState, state)
			}
			out = append(out, indexEntry{episode: e.EpisodeID, sha: e.Reduced, path: filepath.Join(dir, k, "brainview.json"),
				reduced: true, full: e.Full, origin: origin, label: label, index: ref, state: state})
		}
	default:
		return nil, nil, fmt.Errorf("%w: %s is not a recognized replay index", ErrIndex, ref.File)
	}

	return out, refused, nil
}

// packIndexItem is one entry of an evidence-pack or bundle index: the
// episode's view and, in the dual-cadence shape
// (apps/odys-demo/evidence_pack.py), a nested brainview_5s block.
type packIndexItem struct {
	SHA256          string   `json:"brainview_sha256"`
	EpisodeID       string   `json:"episode_id"`
	File            string   `json:"file"`
	LeakagePrecheck string   `json:"leakage_precheck"`
	LeakageProblems []string `json:"leakage_problems"`
	Cadence         string   `json:"cadence"`
	Profile         string   `json:"profile"`
	BrainView5s     *struct {
		Status          string   `json:"status"`
		File            string   `json:"file"`
		SHA256          string   `json:"brainview_5s_sha256"`
		Cadence         string   `json:"cadence"`
		Profile         string   `json:"profile"`
		LeakagePrecheck string   `json:"leakage_precheck"`
		LeakageProblems []string `json:"leakage_problems"`
	} `json:"brainview_5s"`
}

type itemView struct {
	sha, file string
	is5s      bool
}

// views returns the entry's views: its own (a 5 s view when it states
// cadence 5s / BRAIN_5S or is named <ep>.brainview-5s.json) and an EXPORTED
// nested 5 s block's, which must state 5s / BRAIN_5S, be named
// <ep>.brainview-5s.json and pass its leakage precheck. bundle requires the
// bundle names (<ep>.brainview[-5s].json); a pack may also name a 5 s-only
// view <ep>.brainview.json. A nested block that is not EXPORTED names no view.
func (e packIndexItem) views(bundle bool) ([]itemView, bool) {
	if !shaRe.MatchString(e.SHA256) || !epRe.MatchString(e.EpisodeID) || !fileRe.MatchString(e.File) {
		return nil, false
	}
	own5s := e.Cadence == "5s" || e.Profile == brainplane.ProfileBrain5S || e.File == e.EpisodeID+".brainview-5s.json"
	switch {
	case own5s && (e.Cadence != "5s" && e.Cadence != "" || e.Profile != brainplane.ProfileBrain5S && e.Profile != "" || e.BrainView5s != nil):
		return nil, false
	case !own5s && (e.Cadence != "15s" && e.Cadence != "" || e.Profile != brainplane.ProfileFactory72427B7 && e.Profile != ""):
		return nil, false
	case bundle && e.File != e.EpisodeID+".brainview.json" && !(own5s && e.File == e.EpisodeID+".brainview-5s.json"):
		return nil, false
	}
	out := []itemView{{sha: e.SHA256, file: e.File, is5s: own5s}}
	if n := e.BrainView5s; n != nil && n.Status == "EXPORTED" {
		if !shaRe.MatchString(n.SHA256) || n.File != e.EpisodeID+".brainview-5s.json" || n.Cadence != "5s" || n.Profile != brainplane.ProfileBrain5S ||
			n.LeakagePrecheck != "PASS" || len(n.LeakageProblems) > 0 || n.SHA256 == e.SHA256 {
			return nil, false
		}
		out = append(out, itemView{sha: n.SHA256, file: n.File, is5s: true})
	}

	return out, true
}

// EvidenceClassReshaped is the one evidence class an export may declare:
// the episodes come from a reshaped qualification store, not an installed
// release (odys-export --evidence-class).
const EvidenceClassReshaped = "RESHAPED_QUALIFICATION_STORE"

// BundleViewName reports whether file is a bundle view member name of
// episode ep: <ep>.brainview.json (a 72427b7 view) or <ep>.brainview-5s.json
// (the dual-cadence BRAIN_5S view).
func BundleViewName(ep, file string) bool {
	return file == ep+".brainview.json" || file == ep+".brainview-5s.json"
}

// header captures the verified view's window and completeness.
type header struct {
	win  brainplane.ArenaWindow
	comp brainplane.ArenaCompleteness
}

func (h *header) Header(_ string, w brainplane.ArenaWindow, c brainplane.ArenaCompleteness) error {
	h.win, h.comp = w, c

	return nil
}
func (*header) Log(brainplane.ArenaLogRecord) error               { return nil }
func (*header) Metric(brainplane.ArenaMetricSeries) error         { return nil }
func (*header) Span(brainplane.ArenaSpan) error                   { return nil }
func (*header) Pod(brainplane.ArenaPodStatus) error               { return nil }
func (*header) Deployment(brainplane.ArenaDeploymentStatus) error { return nil }
func (*header) Event(brainplane.ArenaKubernetesEvent) error       { return nil }
func (*header) Rollout(brainplane.ArenaRollout) error             { return nil }

// verifyBrainView streams the file through the arena verifier. It returns
// the view or a refusal code.
func verifyBrainView(e indexEntry) (*brainView, string, []string) {
	f, err := os.Open(e.path)
	if err != nil {
		return nil, "BRAINVIEW_UNREADABLE", []string{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, "BRAINVIEW_UNREADABLE", []string{}
	}
	if st.Size() > MaxBrainViewBytes {
		return nil, "BRAINVIEW_TOO_LARGE", []string{fmt.Sprintf("%d bytes", st.Size())}
	}
	// the world is measured in the verification pass and kept only when
	// the bytes verify. The 72427b7 shape first; a view it refuses is
	// verified once more under the release-candidate shape, and accepted
	// there only when it actually uses a candidate-only feature.
	ws := newWorldSink()
	sum, err := brainplane.VerifyArenaStream(io.LimitReader(f, MaxBrainViewBytes+1), ws, 0)
	shape := brainplane.ShapeArena72427b7
	if errors.Is(err, brainplane.ErrArenaViewInvalid) && sum.SHA256 == e.sha {
		if g, rerr := os.Open(e.path); rerr == nil {
			rc := newWorldSink()
			rsum, rcErr := brainplane.VerifyArenaStreamShape(io.LimitReader(g, MaxBrainViewBytes+1), rc, 0, brainplane.ShapeRC5S)
			g.Close()
			if rcErr == nil && rsum.SHA256 == e.sha && rc.rcUsed {
				ws, sum, err, shape = rc, rsum, nil, brainplane.ShapeRC5S
			}
		}
	}
	h := &ws.header
	if e.want5s && err == nil && shape != brainplane.ShapeRC5S {
		// a view the index names as BRAIN_5S that the 72427b7 rules accept
		// uses no 5 s feature: it is not the 5 s view it is named as
		return nil, "BRAINVIEW_CADENCE_MISMATCH", []string{"indexed as BRAIN_5S, verified as " + shape.String()}
	}
	if sum.SHA256 != e.sha {
		return nil, "BRAINVIEW_SHA256_MISMATCH", []string{"the file does not hash to the indexed sha256"}
	}
	check, detail := ArenaVerified, ""
	switch {
	case err == nil:
	case errors.Is(err, brainplane.ErrArenaViewInvalid) && strings.Contains(err.Error(), ": not canonical: "):
		// the first verifier finding is a canonical-form one (the reduced
		// fixtures are re-serialized subsets). The verifier keeps only its
		// first finding, so this does not establish that every Validate
		// rule holds: REPLAY rests on the indexed sha256, which the bytes
		// match exactly, not on the arena check.
		check = ArenaNotCanonical
		detail = err.Error()[strings.Index(err.Error(), "not canonical: ")+len("not canonical: "):]
	default:
		return nil, "BRAINVIEW_INVALID", []string{err.Error()}
	}
	ts := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	state := e.state
	if state == "" {
		state = providers.DataReplay
	}
	ref := providers.BrainViewRef{EpisodeID: e.episode, SHA256: e.sha, Bytes: sum.Bytes, DataState: state,
		Window: providers.TimeWindow{Start: ts(h.win.Start), End: ts(h.win.End)},
		Completeness: providers.PlaneCompleteness{Logs: string(h.comp.Logs.Status), Metrics: string(h.comp.Metrics.Status),
			Traces: string(h.comp.Traces.Status), Kubernetes: string(h.comp.Kubernetes.Status)},
		Counts: providers.ViewCounts{Logs: sum.Logs, Metrics: sum.Metrics, Spans: sum.Spans, Pods: sum.Pods, Deployments: sum.Deployments,
			Events: sum.Events},
		Reduced: e.reduced, FullSHA256: e.full, Origin: e.origin, DisplayLabel: e.label, PackKind: e.pack, EvidenceLabel: e.evidence, Shape: shape.String(),
		Index: e.index, ArenaCheck: check, ArenaDetail: detail}

	return &brainView{ref: ref, path: e.path, world: ws.world(e.episode, e.sha)}, "", nil
}

// resolve resolves pointers against the view's file, re-verifying its
// digest in the same pass.
func (b *brainView) resolve(pointers []string) map[string]Excerpt {
	f, err := os.Open(b.path)
	if err != nil {
		out := map[string]Excerpt{}
		for _, p := range pointers {
			out[p] = Excerpt{Status: SourceIntegrityFailed}
		}

		return out
	}
	defer f.Close()

	return ResolveStream(io.LimitReader(f, MaxBrainViewBytes+1), b.ref.SHA256, pointers)
}
