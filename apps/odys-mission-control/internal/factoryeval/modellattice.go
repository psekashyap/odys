package factoryeval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Model-record lattice rule (found on the F05 pilot episode).
//
// The ODYS model records (odys.model.features.v1, odys.model.score.v1) carry
// absolute instants their producer derives from the bound view alone:
//
//   - window.from / window.to (features) and binding.window.from / .to
//     (scores): alignment FIXED_GRID_FROM_SOURCE_START, i.e. the view's own
//     window.start + index x length_s, at the view's full precision
//     (apps/odys-models brainview.View.window);
//   - source.observed_through (features) and binding.observed_through
//     (scores): the latest of the view's own metric sample times at or before
//     the window end, in the nine-digit spelling (enforced as that exact
//     instant, not merely some sample before the end).
//
// When the Factory schedules a fault action on that same lattice (the timing
// side channel DECISION-EVAL-SEQ-2 measures and labels side_channel PRESENT),
// such a Brain-derived value is byte-identical to an evaluator-private
// instant. This rule exempts an occurrence only after proving its provenance:
// the record is bound (by sha256) to a view of this bundle, names this
// episode, and the value is exactly the lattice instant (or an actual metric
// sample time) the producer derives for that record's window. Only the exact,
// unescaped string at one of those six paths is exempt, and only when every
// raw occurrence of that quoted value in the member sits at a validated path;
// otherwise nothing is exempted for that value. Every other member kind, path,
// spelling, escape, encoding or substring occurrence stays a hit under every
// R3 and R4 rule, which run unchanged on the masked bytes. Exempted
// occurrences are counted (ModelLatticeExempted) and reported; the side
// channel itself is not hidden: the export reports how many exempted values
// coincide with evaluator-private instants (evaluator plane only).

// ModelWindow is the model window length the rule accepts (odys-models
// features.WINDOW_S); any other length_s is not validated.
const ModelWindow = 15 * time.Second

// ViewLattice is one bundle view's Brain-safe time base for the rule.
type ViewLattice struct {
	SHA256  string
	Start   time.Time
	End     time.Time
	samples map[int64]bool
	// times are the sample instants (Unix ns), ascending
	times []int64
}

// latestAtOrBefore returns the latest metric sample instant (Unix ns) at or
// before t: the value odys-models derives as a window's observed_through
// (brainview.View.latest_sample_at of the window end). The producer reads
// only finite-valued samples and this set holds every sample, so a record
// can validate only when the two agree; a disagreement refuses, it never
// exempts.
func (l ViewLattice) latestAtOrBefore(t time.Time) (int64, bool) {
	n := t.UnixNano()
	i := sort.Search(len(l.times), func(i int) bool { return l.times[i] > n })
	if i == 0 {
		return 0, false
	}

	return l.times[i-1], true
}

// NewViewLattice parses a view (arena.brainview.v1) for the rule: its window
// and the set of its metric sample instants.
func NewViewLattice(sha string, view []byte) (ViewLattice, error) {
	var v struct {
		Window struct {
			Start string `json:"start"`
			End   string `json:"end"`
		} `json:"window"`
		Metrics []struct {
			Samples []struct {
				At string `json:"at"`
			} `json:"samples"`
		} `json:"metrics"`
	}
	if err := json.Unmarshal(view, &v); err != nil {
		return ViewLattice{}, fmt.Errorf("view %s: %v", sha, err)
	}
	st, err1 := time.Parse(time.RFC3339Nano, v.Window.Start)
	en, err2 := time.Parse(time.RFC3339Nano, v.Window.End)
	if err1 != nil || err2 != nil || !en.After(st) {
		return ViewLattice{}, fmt.Errorf("view %s: no valid window", sha)
	}
	l := ViewLattice{SHA256: sha, Start: st.UTC(), End: en.UTC(), samples: map[int64]bool{}}
	for _, m := range v.Metrics {
		for _, s := range m.Samples {
			if t, err := time.Parse(time.RFC3339Nano, s.At); err == nil {
				l.samples[t.UnixNano()] = true
			}
		}
	}
	for n := range l.samples {
		l.times = append(l.times, n)
	}
	sort.Slice(l.times, func(i, j int) bool { return l.times[i] < l.times[j] })

	return l, nil
}

// WithModelLattice adds the bundle's views to the scanner context.
func (s *Scanner) WithModelLattice(views ...ViewLattice) *Scanner {
	if s.lattices == nil {
		s.lattices = map[string]ViewLattice{}
	}
	for _, v := range views {
		s.lattices[v.SHA256] = v
	}

	return s
}

// ModelLatticeExempted returns the exempted occurrences, the members they were
// in, and the distinct exempted values that are also truth tokens (the side
// channel, for the evaluator-plane report only).
func (s *Scanner) ModelLatticeExempted() (occurrences, members, truthCoincident int) {
	return s.latticeOcc, s.latticeMembers, len(s.latticeTruth)
}

// nine is the nine-digit spelling odys-models writes (common.format_ts_ns).
const nine = "2006-01-02T15:04:05.000000000Z07:00"

var featureRecordID = regexp.MustCompile(`^fr:([A-Za-z0-9_.-]+):[A-Za-z0-9_.-]+:w([0-9]{3,6}):[A-Za-z0-9_.-]+$`)

type modelRecord struct {
	Schema string `json:"schema"`
	Source *struct {
		EpisodeRef      string `json:"episode_ref"`
		ObservedThrough string `json:"observed_through"`
		SHA256          string `json:"sha256"`
	} `json:"source"`
	Window *struct {
		Alignment string      `json:"alignment"`
		From      string      `json:"from"`
		Index     json.Number `json:"index"`
		LengthS   json.Number `json:"length_s"`
		To        string      `json:"to"`
	} `json:"window"`
	Binding *struct {
		BrainviewSHA256 string `json:"brainview_sha256"`
		EpisodeRef      string `json:"episode_ref"`
		ObservedThrough string `json:"observed_through"`
		Window          *struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"window"`
	} `json:"binding"`
	FeatureRecord *struct {
		FeatureRecordID string `json:"feature_record_id"`
	} `json:"feature_record"`
}

// validPaths returns path -> value for the record's lattice values that are
// proven Brain-derived, or nil when the record does not validate as a whole.
func (s *Scanner) validPaths(b []byte) map[string]string {
	var r modelRecord
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&r); err != nil || d.More() {
		return nil
	}
	var sha, ep, obs, from, to, pfx string
	var idx int
	switch r.Schema {
	case "odys.model.features.v1":
		if r.Source == nil || r.Window == nil || r.Window.Alignment != "FIXED_GRID_FROM_SOURCE_START" || r.Window.LengthS.String() != "15" {
			return nil
		}
		i, err := strconv.Atoi(r.Window.Index.String())
		if err != nil {
			return nil
		}
		sha, ep, obs, from, to, idx, pfx = r.Source.SHA256, r.Source.EpisodeRef, r.Source.ObservedThrough, r.Window.From, r.Window.To, i, ""
	case "odys.model.score.v1":
		if r.Binding == nil || r.Binding.Window == nil || r.FeatureRecord == nil {
			return nil
		}
		m := featureRecordID.FindStringSubmatch(r.FeatureRecord.FeatureRecordID)
		if m == nil || m[1] != r.Binding.EpisodeRef {
			return nil
		}
		i, err := strconv.Atoi(m[2])
		if err != nil {
			return nil
		}
		sha, ep, obs, from, to, idx, pfx = r.Binding.BrainviewSHA256, r.Binding.EpisodeRef, r.Binding.ObservedThrough, r.Binding.Window.From, r.Binding.Window.To, i, "binding."
	default:
		return nil
	}
	l, ok := s.lattices[sha]
	if !ok || ep == "" || ep != s.episodeID || idx < 0 {
		return nil
	}
	wf := l.Start.Add(time.Duration(idx) * ModelWindow)
	wt := wf.Add(ModelWindow)
	if wt.After(l.End) || from != wf.Format(nine) || to != wt.Format(nine) {
		return nil
	}
	// observed_through: exactly the producer's value, the latest view
	// sample at or before the window end (p2 review: any earlier sample
	// would let a truth instant on the 5 s sample lattice pass as provenance)
	ot, err := time.Parse(time.RFC3339Nano, obs)
	latest, ok := l.latestAtOrBefore(wt)
	if err != nil || obs != ot.UTC().Format(nine) || !ok || !l.samples[ot.UnixNano()] || ot.UnixNano() != latest {
		return nil
	}
	obsPath := "source.observed_through"
	if pfx != "" {
		obsPath = "binding.observed_through"
	}

	return map[string]string{pfx + "window.from": from, pfx + "window.to": to, obsPath: obs}
}

// MaskModelLattice is the rule alone, for re-scans that apply another rule
// set to the same masked bytes (cmd/odys-eval-server's partition scan); it
// counts into this scanner.
func (s *Scanner) MaskModelLattice(m Member, b []byte) []byte { return s.maskModelLattice(m, b) }

// maskModelLattice returns b with every validated lattice value replaced by a
// neutral marker (for scanning only; the bundle keeps the original bytes), or
// b unchanged when the member is not a validating model record.
func (s *Scanner) maskModelLattice(m Member, b []byte) []byte {
	if m != MemberODYS || len(s.lattices) == 0 {
		return b
	}
	paths := s.validPaths(b)
	if paths == nil {
		return b
	}
	// the exact, unescaped values at those paths (jsonWalk reports raw != nil
	// only for a quoted string without escapes)
	want := map[string]int{}
	jsonWalk(b, func(p, v string, raw []byte) {
		if pv, ok := paths[p]; ok && pv == v && raw != nil {
			want[v]++
		}
	})
	out, n := b, 0
	for v, k := range want {
		q := []byte(`"` + v + `"`)
		if bytes.Count(out, q) != k {
			continue // the value also sits elsewhere: nothing exempted for it
		}
		out = bytes.ReplaceAll(out, q, []byte(`"model-lattice-validated"`))
		n += k
		if s.isTruth(v) {
			if s.latticeTruth == nil {
				s.latticeTruth = map[string]bool{}
			}
			s.latticeTruth[v] = true
		}
	}
	if n > 0 {
		s.latticeOcc += n
		s.latticeMembers++
	}

	return out
}

// isTruth reports whether v is one of the scanner's instant tokens.
func (s *Scanner) isTruth(v string) bool {
	for _, set := range [][]string{s.tokens.Long, s.tokens.Grid, s.tokens.GridSample} {
		for _, t := range set {
			if t == v {
				return true
			}
		}
	}

	return false
}

// ValidatedLatticeValues returns a model record's proven lattice values
// (path -> value), or nil when the record does not validate (validPaths).
func (s *Scanner) ValidatedLatticeValues(b []byte) map[string]string { return s.validPaths(b) }

// APIModelPaths are, per Brain API endpoint (the path after /api/v1/, up to
// the last "/"-free segment for decisions), the JSON paths the server fills
// verbatim from sealed ODYS model records (odysrec set.go, rev2set.go): score
// admission entries and the AI Observability rows. "detail" is the admission
// gate's text, which quotes its entry's own window end and observed_through.
var APIModelPaths = map[string]map[string]bool{
	"brain/odys/decisions/": {"data.admission.entries[].window.from": true, "data.admission.entries[].window.to": true,
		"data.admission.entries[].observed_through": true},
	"brain/odys/observability": {"data.features[].window_from": true, "data.features[].window_to": true, "data.features[].observed_through": true,
		"data.subjects[].window_from": true, "data.subjects[].window_to": true, "data.subjects[].observed_through": true,
		"data.subjects[].points[].window_to": true},
}

// apiDetailPaths are the free-text paths whose RFC 3339 substrings may be
// proven lattice values (admission gate details).
var apiDetailPaths = map[string]string{"brain/odys/decisions/": "data.admission.entries[].detail"}

var rfc3339 = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?Z`)

// MaskAPIModelFields is the model-record lattice rule for a captured Brain
// API response (a first line naming the request URL, then the JSON body), for
// the browser corpus. A value is masked only when (a) proven holds it: it is
// a proven lattice value (ValidatedLatticeValues) of a sealed, validated model
// record of this bundle, and (b) every raw occurrence of it in the capture is
// at one of the endpoint's APIModelPaths (exact, unescaped) or inside the
// endpoint's admission detail text. Any other endpoint, path, spelling,
// escape or occurrence leaves the value for the unchanged rules.
func (s *Scanner) MaskAPIModelFields(b []byte, proven map[string]bool) []byte {
	i := bytes.IndexByte(b, '{')
	if i < 0 || len(proven) == 0 {
		return b
	}
	head := string(b[:i])
	var paths map[string]bool
	var detail string
	for ep, ps := range APIModelPaths {
		if j := strings.Index(head, "/api/v1/"+ep); j >= 0 {
			paths, detail = ps, apiDetailPaths[ep]
		}
	}
	if paths == nil {
		return b
	}
	valid := map[string]int{}
	if !jsonWalk(b[i:], func(p, v string, raw []byte) {
		if raw == nil {
			return
		}
		if paths[p] && proven[v] {
			valid[v]++
		}
		if detail != "" && p == detail {
			for _, m := range rfc3339.FindAllString(v, -1) {
				if proven[m] {
					valid[m]++
				}
			}
		}
	}) {
		return b
	}
	out, n := b, 0
	for v, k := range valid {
		if bytes.Count(out, []byte(v)) != k {
			continue // the value also sits elsewhere: nothing exempted for it
		}
		out = bytes.ReplaceAll(out, []byte(v), []byte("model-lattice-validated"))
		n += k
		if s.isTruth(v) {
			if s.latticeTruth == nil {
				s.latticeTruth = map[string]bool{}
			}
			s.latticeTruth[v] = true
		}
	}
	if n > 0 {
		s.latticeOcc += n
		s.latticeMembers++
	}

	return out
}
