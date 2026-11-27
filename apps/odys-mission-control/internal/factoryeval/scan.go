package factoryeval

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
)

// The pre-seal truth-token scan of a FACTORY_V2_EPISODE Brain partition.
// Every exemption is scoped by member and by exact shape: a value that is
// a hit in one member is a hit in every other, and the only contexts in
// which a truth spelling is not a hit are the two the Brain-safe view
// itself produces (request-id counters, its own time keys). Reviewed in
// docs/PHASE-H-SECURITY-VALIDATION.md.

// Member is the kind of Brain-partition member being scanned.
type Member int

const (
	// MemberRecord is every member without an exemption: ODYS records,
	// governance verdicts, the index, the manifest, the chunk store's
	// episode header, metrics, spans and traces.
	MemberRecord Member = iota
	// MemberLogs is a log chunk (episodes/<id>/logs-*.json): request-id
	// counters are exempt.
	MemberLogs
	// MemberView is the sealed BrainView (odys/<ep>.brainview.json, or the
	// dual-cadence odys/<ep>.brainview-5s.json): request-id counters and the
	// values of its own time paths are exempt.
	MemberView
	// MemberODYS is an ODYS record (odys/records/**: decisions, traces, the
	// sequence, features, scores); MemberGovernance a governance verdict
	// (odys/governance/**); MemberIndex the bundle index
	// (odys/BRAIN-INDEX.json). For R3 they are records (no request-id
	// exemption); the scoped R4 rules know their time and key paths.
	MemberODYS
	MemberGovernance
	MemberIndex
	// MemberDecision is a Brain decision, investigation trace or decision
	// sequence (odys/records/brain/**): an ODYS record whose free text may
	// quote the view's own whole-second instants (Scanner.Context).
	MemberDecision
)

// requestIDMember is R3's request-id exemption: logs and the view only.
func requestIDMember(m Member) bool { return m == MemberLogs || m == MemberView }

// MemberOf classifies a Brain-partition member by its bundle path.
func MemberOf(name string) Member {
	dir, file := path.Split(name)
	switch {
	case dir == "odys/" && (strings.HasSuffix(file, ".brainview.json") || strings.HasSuffix(file, ".brainview-5s.json")):
		return MemberView
	case name == "odys/BRAIN-INDEX.json":
		return MemberIndex
	case strings.HasPrefix(name, "odys/records/brain/"):
		return MemberDecision
	case strings.HasPrefix(name, "odys/records/"):
		return MemberODYS
	case strings.HasPrefix(name, "odys/governance/"):
		return MemberGovernance
	case strings.HasPrefix(dir, "episodes/") && strings.Count(dir, "/") == 2 && strings.HasPrefix(file, "logs-") && strings.HasSuffix(file, ".json"):
		return MemberLogs
	default:
		return MemberRecord
	}
}

// SampleStep is the sample step of the views this exporter serves (arena
// 72427b7 writes 15 s views). A view on another step makes its on-step
// instants long tokens, which refuses rather than exempts.
const SampleStep = 15 * time.Second

// Grid is a view's sample lattice: From + k*Step up to the window end, at
// millisecond truncation. Grid15s is the 72427b7 lattice (From = the window
// start). A dual-cadence bundle that exports the BRAIN_5S view uses
// GridDual: the 5 s lattice from MaxPreroll before the window start, which
// contains the 15 s lattice and every pre-roll sample instant arena can
// write (metrics_from is at most 15 s, a whole number of 5 s steps, before
// the start). An instant off the lattice stays a long token, so a wrong
// lattice can only refuse an export, never exempt a value.
type Grid struct {
	Step    time.Duration
	Preroll time.Duration
}

var (
	Grid15s  = Grid{Step: SampleStep}
	GridDual = Grid{Step: 5 * time.Second, Preroll: MaxPreroll}
)

// MaxPreroll is arena's BRAIN_5S metric pre-roll bound (brainview.MaxMetricPreroll).
const MaxPreroll = 15 * time.Second

// maxSamples bounds the sample grid of one window.
const maxSamples = 1 << 16

// InstantSpellings returns the spellings of one truth instant that a
// Brain-side record could carry: full precision and millisecond precision
// (Go's trimmed spelling, and fixed three- and nine-digit ones), all in
// UTC. Second precision is NOT a spelling: Brain records carry whole-second
// times on the Brain's own cadence, and on the genuine episode one of them
// equals a truth instant truncated to the second by coincidence
// (docs/PHASE-H-SECURITY-VALIDATION.md, P21).
func InstantSpellings(t time.Time) []string {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	ms := u.Truncate(time.Millisecond)
	out := []string{}
	seen := map[string]bool{}
	for _, s := range msSpellings(ms, u.Format(time.RFC3339Nano)) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	return out
}

// SampleSpellings returns the spellings of the view's own sample times:
// the window start plus every whole SampleStep up to the window end, at
// millisecond precision (arena truncates sample instants to milliseconds),
// in each millisecond spelling (the Brain's records carry the nine-digit
// one, e.g. "observed_through").
func SampleSpellings(start, end time.Time) map[string]bool {
	return SampleSpellingsGrid(start, end, Grid15s)
}

// SampleSpellingsGrid is SampleSpellings on the lattice g.
func SampleSpellingsGrid(start, end time.Time, g Grid) map[string]bool {
	out := map[string]bool{}
	if start.IsZero() || end.Before(start) || g.Step <= 0 {
		return out
	}
	from := start.Add(-g.Preroll)
	for k := 0; k < maxSamples; k++ {
		t := from.Add(time.Duration(k) * g.Step)
		if t.After(end) {
			break
		}
		for _, s := range msSpellings(t.UTC().Truncate(time.Millisecond)) {
			out[s] = true
		}
	}

	return out
}

// msSpellings returns the spellings of a millisecond instant (trimmed,
// fixed three digits, fixed nine digits), after any extra ones.
func msSpellings(ms time.Time, extra ...string) []string {
	return append(extra, ms.Format(time.RFC3339Nano), ms.Format("2006-01-02T15:04:05.000Z07:00"), ms.Format("2006-01-02T15:04:05.000000000Z07:00"))
}

// Scanner scans Brain-partition members for one episode's truth tokens.
// It applies the R3 rules of docs/PHASE-H-SECURITY-VALIDATION.md (long,
// short and grid tokens) and the R4 additions of docs/PHASE-H-FIX.md: base64
// cores at every alignment, long tokens split across adjacent JSON string
// values, second-precision and numeric instant spellings, and truth-named
// JSON keys. R4 only adds hits: every R3 hit is still a hit.
type Scanner struct {
	tokens Tokens
	long   *leakscan.Matcher
	cores  *exactMatcher
	// coreOf names the token each core pattern encodes
	coreOf []string
	// the bundle context of the scoped rules (Context)
	episodeID   string
	viewSeconds map[string]bool
	// viewQuoted counts, per second token, the raw occurrences the
	// view-quoted rule exempted (they would otherwise be hits)
	viewQuoted map[string]int
	// keyExempted counts the truth-named keys the scoped key rule exempted
	keyExempted int
	// the model-record lattice rule (modellattice.go): the bundle's views,
	// the exempted occurrences and members, and the exempted values that
	// are also truth tokens
	lattices       map[string]ViewLattice
	latticeOcc     int
	latticeMembers int
	latticeTruth   map[string]bool
}

// NewScanner builds the scanner for t.
func NewScanner(t Tokens) *Scanner {
	s := &Scanner{tokens: t, long: leakscan.NewMatcher(t.Long)}
	var pats []string
	seen := map[string]bool{}
	for _, tok := range t.Long {
		for _, c := range Base64Cores(tok) {
			if !seen[c] {
				seen[c] = true
				pats = append(pats, c)
				s.coreOf = append(s.coreOf, tok)
			}
		}
	}
	s.cores = newExactMatcher(pats)

	return s
}

// Scan returns every truth token found in b, a member of kind m: in its
// bytes and, when it carries JSON escapes, in its JSON-unescaped form.
func (s *Scanner) Scan(m Member, b []byte) []string {
	b = s.maskModelLattice(m, b)
	hits := append(s.scanValuesOf(m, b), s.scanKeys(m, b)...)
	if u, ok := JSONUnescaped(b); ok {
		for _, h := range s.scanKeys(m, u) {
			hits = append(hits, h+" (JSON-unescaped)")
		}
	}

	return hits
}

// ScanValues is Scan without the truth-named key rule: the hits of truth
// values in any spelling.
func (s *Scanner) ScanValues(m Member, b []byte) []string {
	return s.scanValuesOf(m, s.maskModelLattice(m, b))
}

// scanValuesOf is ScanValues on bytes the model-lattice rule already masked.
func (s *Scanner) scanValuesOf(m Member, b []byte) []string {
	hits := append(s.scanValues(m, b), s.scanSeconds(m, b)...)
	if u, ok := JSONUnescaped(b); ok {
		for _, h := range s.scanValues(m, u) {
			hits = append(hits, h+" (JSON-unescaped)")
		}
		hits = append(hits, s.escapedSeconds(b, u)...)
	}

	return hits
}

// ScanKeys is the truth-named key rule alone (TruthKeyWords), on b and its
// JSON-unescaped form.
func (s *Scanner) ScanKeys(b []byte) []string {
	hits := ScanTruthKeys(b)
	if u, ok := JSONUnescaped(b); ok {
		for _, h := range ScanTruthKeys(u) {
			hits = append(hits, h+" (JSON-unescaped)")
		}
	}

	return hits
}

func (s *Scanner) scanValues(m Member, b []byte) []string {
	hits := s.scan(m, b)
	for _, i := range s.cores.scan(b) {
		hits = append(hits, fmt.Sprintf("%s (as a base64 core %q inside a larger value)", s.coreOf[i], s.cores.pats[i]))
	}
	if v := StringValues(b); len(v) > 0 {
		for _, h := range s.long.Scan(v) {
			hits = append(hits, h+" (split across adjacent JSON string values)")
		}
	}
	hits = append(hits, ScanNumeric(b, s.tokens.Numeric)...)
	hits = append(hits, scanGridSample(m, b, s.tokens.GridSample)...)

	return hits
}

// scan is the R3 rule set, unchanged.
func (s *Scanner) scan(m Member, b []byte) []string {
	hits := s.long.Scan(b)
	hits = append(hits, ScanShort(b, s.tokens.Short, requestIDMember(m))...)
	hits = append(hits, ScanGrid(b, s.tokens.Grid, m == MemberView)...)

	return hits
}

// ---- R4 additions (docs/PHASE-H-FIX.md, item 3) ----

// minCore is the shortest base64 core scanned: 8 characters encode 6 token
// bytes; a chance occurrence of a given 8-character case-sensitive base64
// string in a 64 MiB member is about 64^-8 x 2^26 = 2.4e-7.
const minCore = 8

// Base64Cores returns the base64 characters that encode tok whatever bytes
// precede and follow it inside a larger value: for each alignment of tok
// (offset 0, 1 or 2 mod 3 in the encoded value) the encoding of its full
// 3-byte groups, without the first group when it mixes in preceding bytes
// and without a trailing partial group, in the standard and URL-safe
// alphabets, for tok and its lowercase spelling. Cores shorter than minCore
// are not returned.
func Base64Cores(tok string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(c string) {
		if len(c) >= minCore && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, sp := range []string{tok, strings.ToLower(tok)} {
		for o := 0; o < 3; o++ {
			enc := base64.StdEncoding.EncodeToString(append(make([]byte, o), sp...))
			first := 0
			if o > 0 {
				first = 4
			}
			full := (o + len(sp)) / 3
			if 4*full <= first {
				continue
			}
			core := enc[first : 4*full]
			add(core)
			add(strings.NewReplacer("+", "-", "/", "_").Replace(core))
		}
	}

	return out
}

// exactMatcher is a case-sensitive Aho-Corasick automaton over patterns of
// the base64 alphabets (other bytes share one class).
type exactMatcher struct {
	pats  []string
	class [256]uint8
	nc    int
	next  []int32
	out   [][]int32
}

func newExactMatcher(pats []string) *exactMatcher {
	m := &exactMatcher{pats: pats}
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/-_"
	for i := 0; i < len(alpha); i++ {
		m.class[alpha[i]] = uint8(i + 1)
	}
	m.nc = len(alpha) + 1
	row := func() {
		for c := 0; c < m.nc; c++ {
			m.next = append(m.next, -1)
		}
		m.out = append(m.out, nil)
	}
	row()
	for pi, p := range pats {
		st := int32(0)
		for i := 0; i < len(p); i++ {
			c := int(m.class[p[i]])
			if m.next[int(st)*m.nc+c] < 0 {
				m.next[int(st)*m.nc+c] = int32(len(m.out))
				row()
			}
			st = m.next[int(st)*m.nc+c]
		}
		m.out[st] = append(m.out[st], int32(pi))
	}
	fail := make([]int32, len(m.out))
	var queue []int32
	for c := 0; c < m.nc; c++ {
		if t := m.next[c]; t < 0 {
			m.next[c] = 0
		} else {
			queue = append(queue, t)
		}
	}
	for len(queue) > 0 {
		st := queue[0]
		queue = queue[1:]
		m.out[st] = append(m.out[st], m.out[fail[st]]...)
		for c := 0; c < m.nc; c++ {
			t := m.next[int(st)*m.nc+c]
			if t < 0 {
				m.next[int(st)*m.nc+c] = m.next[int(fail[st])*m.nc+c]
				continue
			}
			fail[t] = m.next[int(fail[st])*m.nc+c]
			queue = append(queue, t)
		}
	}

	return m
}

// scan returns the indexes of the patterns found in b, each once, in
// pattern order. The class-0 byte (outside the base64 alphabets) never
// occurs in a pattern, so it always returns to the root.
func (m *exactMatcher) scan(b []byte) []int {
	if len(m.pats) == 0 {
		return nil
	}
	found := make([]bool, len(m.pats))
	st := int32(0)
	for _, c := range b {
		st = m.next[int(st)*m.nc+int(m.class[c])]
		for _, p := range m.out[st] {
			found[p] = true
		}
	}
	var out []int
	for i, f := range found {
		if f {
			out = append(out, i)
		}
	}

	return out
}

// jsonStrings calls fn for every JSON string in b (its raw, still escaped
// bytes) and whether it is an object key (followed by ':' after optional
// whitespace). b need not be valid JSON; an unterminated string ends the
// walk.
func jsonStrings(b []byte, fn func(raw []byte, key bool)) {
	for i := 0; i < len(b); i++ {
		if b[i] != '"' {
			continue
		}
		j := i + 1
		for j < len(b) && b[j] != '"' {
			if b[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(b) {
			return
		}
		k := j + 1
		for k < len(b) && (b[k] == ' ' || b[k] == '\t' || b[k] == '\n' || b[k] == '\r') {
			k++
		}
		fn(b[i+1:j], k < len(b) && b[k] == ':')
		i = j
	}
}

// StringValues returns the concatenation, in document order, of every JSON
// string value of b (keys excluded), so that a long token written in pieces
// across adjacent string values (numbers, booleans and nulls between them
// do not separate them) is one substring. A token split across a key and a
// value, or across values with another string value between them, is not
// joined (residual).
func StringValues(b []byte) []byte {
	var out []byte
	jsonStrings(b, func(raw []byte, key bool) {
		if !key {
			out = append(out, raw...)
		}
	})

	return out
}

// TruthKeyWords are evaluator vocabulary that no Brain-side JSON key
// contains: a key with a segment (split at '_', '-', '.', other
// non-alphanumerics and lower-to-upper case boundaries; ASCII
// case-insensitive) that begins with one of them is a hit in every member,
// whatever its value. Segment matching keeps a word from matching inside
// another one ("default" contains "fault"). TruthKeyExact segments match whole only ("experimental" is
// ordinary model vocabulary), and "ground" followed by "truth" matches as
// a pair. Measured on the genuine Brain partition (333 distinct keys, 0
// match) and absent from every Brain-side schema in api/schemas. "truth" is
// not a word: the Brain's own records carry truth_inputs_read and
// truth_accessed (its attestation that it read no truth); "family" is not
// one: the Brain plane's own Quality response carries metric "families";
// "target" is not one: governance names the Brain's own action target.
var TruthKeyWords = []string{"fault", "inject", "catalog", "scenario", "campaign", "actuator", "restor", "seed"}

// TruthKeyExact are segments that match only whole.
var TruthKeyExact = []string{"experiment", "experiments", "groundtruth"}

// keySegments splits a JSON key into lowercase segments.
func keySegments(k string) []string {
	var segs []string
	cur := []byte{}
	flush := func() {
		if len(cur) > 0 {
			segs = append(segs, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		switch {
		case !alnum(c):
			flush()
		case c >= 'A' && c <= 'Z' && i > 0 && k[i-1] >= 'a' && k[i-1] <= 'z':
			flush()
			cur = append(cur, c)
		default:
			cur = append(cur, c)
		}
	}
	flush()

	return segs
}

// truthKeyWord returns the vocabulary a key matches, or "".
func truthKeyWord(k string) string {
	segs := keySegments(k)
	for i, sg := range segs {
		for _, w := range TruthKeyWords {
			if strings.HasPrefix(sg, w) {
				return w
			}
		}
		for _, w := range TruthKeyExact {
			if sg == w {
				return w
			}
		}
		if sg == "ground" && i+1 < len(segs) && segs[i+1] == "truth" {
			return "ground truth"
		}
	}

	return ""
}

// ScanTruthKeys returns a hit for every distinct JSON key of b that
// matches the truth-key vocabulary (truthKeyWord).
func ScanTruthKeys(b []byte) []string {
	var hits []string
	seen := map[string]bool{}
	jsonStrings(b, func(raw []byte, key bool) {
		if !key || seen[string(raw)] {
			return
		}
		seen[string(raw)] = true
		if w := truthKeyWord(string(raw)); w != "" {
			hits = append(hits, fmt.Sprintf("truth-named key %q (%s)", raw, w))
		}
	})

	return hits
}

// BrainTimeKeys are the keys whose values are the Brain side's own instants:
// the view's (viewTimeKeys) and the ODYS records' and governance verdicts'
// (internal/odysrec, including the feature and score windows' from and to;
// evaluated_at on governance verdicts, and now, the verdict's evaluation
// clock among its rules' recorded inputs; the list is every key the genuine
// partition holds an RFC 3339 value under, by value shape). A truth
// instant's
// second-precision spelling is not a hit only as the exact value of one of
// them: Brain records carry whole-second times on the Brain's own cadence,
// one of which equals a genuine truth instant truncated to the second by
// coincidence (docs/PHASE-H-SECURITY-VALIDATION.md, P21).
var BrainTimeKeys = append(append([]string{}, viewTimeKeys...), "data_cutoff", "decided_at", "ended_at", "evaluated_at", "expires_at",
	"observed_through", "opened_at", "produced_at", "started_at", "now", "from", "to")

// SecondSpellings returns the second-precision spelling of a truth instant
// (RFC 3339, UTC, truncated to the second).
func SecondSpellings(t time.Time) []string {
	if t.IsZero() {
		return nil
	}

	return []string{t.UTC().Truncate(time.Second).Format(time.RFC3339)}
}

// NumericSpellings returns the numeric spellings of a truth instant in a
// window [start, end]: seconds since the window start as Go and JSON spell
// a float64 (the chunk store's t_s), for the instant and its millisecond
// truncation, only when the offset has sub-millisecond digits and is not
// one of the view's own sample offsets (a whole-second or whole-millisecond
// offset is a short, common number: scheduled instants are residual); and
// the instant's epoch milliseconds, microseconds and nanoseconds.
func NumericSpellings(t, start, end time.Time) []string {
	return NumericSpellingsGrid(t, start, end, Grid15s)
}

// NumericSpellingsGrid is NumericSpellings with the sample offsets of the
// lattice g (the 5 s offsets of a dual-cadence bundle).
func NumericSpellingsGrid(t, start, end time.Time, g Grid) []string {
	if t.IsZero() {
		return nil
	}
	var out []string
	samples := SampleSpellingsGrid(start, end, g)
	for _, x := range []time.Time{t, t.Truncate(time.Millisecond)} {
		d := x.Sub(start)
		if start.IsZero() || d <= 0 || d%time.Millisecond == 0 || samples[x.UTC().Format(time.RFC3339Nano)] {
			continue
		}
		out = append(out, strconv.FormatFloat(d.Seconds(), 'f', -1, 64))
	}
	out = append(out, strconv.FormatInt(t.UnixMilli(), 10), strconv.FormatInt(t.UnixMicro(), 10), strconv.FormatInt(t.UnixNano(), 10))

	return out
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

// ScanNumeric returns the numeric tokens found in b as whole numbers: not
// preceded by a digit or '.', not followed by a digit, '.', 'e' or 'E'.
func ScanNumeric(b []byte, tokens []string) []string {
	var hits []string
	for _, tok := range tokens {
		for i := 0; ; {
			j := bytes.Index(b[i:], []byte(tok))
			if j < 0 {
				break
			}
			at, end := i+j, i+j+len(tok)
			i = at + 1
			if at > 0 && (digit(b[at-1]) || b[at-1] == '.') {
				continue
			}
			if end < len(b) && (digit(b[end]) || b[end] == '.' || b[end] == 'e' || b[end] == 'E') {
				continue
			}
			hits = append(hits, fmt.Sprintf("%s (as a whole number)", tok))

			break
		}
	}

	return hits
}

// ScanExceptKeys returns the tokens found in b, except a raw occurrence that
// is exactly the value of one of keys ("<key>":"<token>", whitespace allowed
// after the colon); every other
// occurrence and every other spelling (leakscan.Forms) is a hit.
func ScanExceptKeys(b []byte, tokens, keys []string) []string {
	var hits []string
	var lower []byte
	for _, tok := range tokens {
		raw := []byte(tok)
		hit := false
		for i := 0; !hit; {
			j := bytes.Index(b[i:], raw)
			if j < 0 {
				break
			}
			at := i + j
			i = at + 1
			exempt := false
			if at+len(raw) < len(b) && b[at+len(raw)] == '"' && at > 0 && b[at-1] == '"' {
				// the key before the value's opening quote, JSON whitespace
				// allowed after the colon (pretty-printed records)
				p := at - 2
				for p >= 0 && (b[p] == ' ' || b[p] == '\t' || b[p] == '\n' || b[p] == '\r') {
					p--
				}
				for _, k := range keys {
					pre := `"` + k + `":`
					if p+1 >= len(pre) && string(b[p+1-len(pre):p+1]) == pre {
						exempt = true
						break
					}
				}
			}
			if !exempt {
				hits = append(hits, fmt.Sprintf("%s (as %q outside the Brain's own time keys)", tok, tok))
				hit = true
			}
		}
		if hit {
			continue
		}
		// other spellings, as ScanGrid: the lowercase one exactly, the
		// encoded ones case-insensitively
		if lt := strings.ToLower(tok); lt != tok && bytes.Contains(b, []byte(lt)) {
			hits = append(hits, fmt.Sprintf("%s (as %q)", tok, lt))
			continue
		}
		for _, f := range leakscan.Forms(tok) {
			if f == tok || f == strings.ToLower(tok) {
				continue
			}
			if lower == nil {
				lower = bytes.ToLower(b)
			}
			if bytes.Contains(lower, []byte(strings.ToLower(f))) {
				hits = append(hits, fmt.Sprintf("%s (as %q)", tok, f))
				break
			}
		}
	}

	return hits
}

func alnum(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func lowerHexByte(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' }

// requestIDCounter reports whether b[at:end] is exactly the counter of an
// arena request id: "req-" + 16 lowercase hex + "-" before it, the closing
// quote of the JSON string after it, and itself lowercase.
func requestIDCounter(b []byte, at, end int) bool {
	const head = len("req-") + 16 + 1
	if at < head || end >= len(b) || b[end] != '"' {
		return false
	}
	p := b[at-head : at]
	if !bytes.HasPrefix(p, []byte("req-")) || p[head-1] != '-' {
		return false
	}
	for _, c := range p[4 : head-1] {
		if !lowerHexByte(c) {
			return false
		}
	}
	for _, c := range b[at:end] {
		if !lowerHexByte(c) {
			return false
		}
	}
	if at-head > 0 && b[at-head-1] != '"' {
		return false
	}

	return true
}

// ScanShort returns the short tokens found in b as whole tokens (bounded by
// a non-alphanumeric byte or the edge), case-insensitively. With
// requestIDs, a match that is exactly an arena request-id counter (see
// requestIDCounter) is not a hit; nothing else is exempt.
func ScanShort(b []byte, tokens []string, requestIDs bool) []string {
	var hits []string
	// ASCII-only lowering keeps every index of b (bytes.ToLower can change
	// the length of non-ASCII input); short codes are ASCII
	lower := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	for _, tok := range tokens {
		form := []byte(strings.ToLower(tok))
		for i := 0; ; {
			j := bytes.Index(lower[i:], form)
			if j < 0 {
				break
			}
			at := i + j
			end := at + len(form)
			i = at + 1
			if (at > 0 && alnum(b[at-1])) || (end < len(b) && alnum(b[end])) {
				continue
			}
			if requestIDs && requestIDCounter(b, at, end) {
				continue
			}
			hits = append(hits, fmt.Sprintf("%s (as whole token %q)", tok, b[at:end]))

			break
		}
	}

	return hits
}

// viewTimeKeys are the arena.brainview.v1 keys whose values are the view's
// own instants: sample and log times ("at"), Kubernetes snapshot times
// ("observed_at") and the window and coverage bounds ("start", "end").
var viewTimeKeys = []string{"at", "observed_at", "start", "end"}

// ScanGrid returns the grid tokens found in b. In the view (inView) a raw
// occurrence is not a hit only as the exact value of one of the view's own
// time keys ("at":"<instant>", and observed_at, start, end); every other
// occurrence (any other key, free text), and every other spelling
// (lowercase, base64, hex, URL-encoded), is a hit. Outside the view every
// spelling is a hit.
func ScanGrid(b []byte, tokens []string, inView bool) []string {
	if !inView {
		return leakscan.Scan(b, tokens)
	}
	var hits []string
	var lower []byte
	for _, tok := range tokens {
		n, c := bytes.Count(b, []byte(tok)), 0
		for _, k := range viewTimeKeys {
			c += bytes.Count(b, []byte(`"`+k+`":"`+tok+`"`))
		}
		if n > c {
			hits = append(hits, fmt.Sprintf("%s (as %q outside the view's own time keys, %d of %d)", tok, tok, n-c, n))
			continue
		}
		if lt := []byte(strings.ToLower(tok)); bytes.Contains(b, lt) {
			hits = append(hits, fmt.Sprintf("%s (as %q)", tok, lt))
			continue
		}
		for _, f := range leakscan.Forms(tok) {
			if f == tok || f == strings.ToLower(tok) {
				continue
			}
			if lower == nil {
				lower = bytes.ToLower(b)
			}
			if bytes.Contains(lower, []byte(strings.ToLower(f))) {
				hits = append(hits, fmt.Sprintf("%s (as %q)", tok, f))
				break
			}
		}
	}

	return hits
}

// JSONUnescaped returns b with the JSON string escapes \uXXXX (surrogate
// pairs combined) and \/ decoded, and reports whether b carried any. An
// escaped backslash is kept as it is, so "\\u0041" is not decoded. A
// leaked value spelled with escapes ("target\/svc-001", "F-BAD") is
// then visible to the same scan.
func JSONUnescaped(b []byte) ([]byte, bool) {
	if !bytes.Contains(b, []byte(`\u`)) && !bytes.Contains(b, []byte(`\/`)) {
		return nil, false
	}
	out := make([]byte, 0, len(b))
	changed := false
	hex4 := func(i int) (rune, bool) {
		if i+6 > len(b) || b[i] != '\\' || b[i+1] != 'u' {
			return 0, false
		}
		v, err := strconv.ParseUint(string(b[i+2:i+6]), 16, 16)
		if err != nil {
			return 0, false
		}

		return rune(v), true
	}
	for i := 0; i < len(b); {
		if b[i] != '\\' || i+1 >= len(b) {
			out = append(out, b[i])
			i++
			continue
		}
		switch b[i+1] {
		case '/':
			out = append(out, '/')
			i += 2
			changed = true
		case 'u':
			r, ok := hex4(i)
			if !ok {
				out = append(out, b[i], b[i+1])
				i += 2
				continue
			}
			n := 6
			if r >= 0xd800 && r < 0xdc00 {
				if lo, ok := hex4(i + 6); ok && lo >= 0xdc00 && lo < 0xe000 {
					r = 0x10000 + (r-0xd800)<<10 + (lo - 0xdc00)
					n = 12
				}
			}
			if !utf8.ValidRune(r) {
				r = utf8.RuneError
			}
			out = utf8.AppendRune(out, r)
			i += n
			changed = true
		default:
			out = append(out, b[i], b[i+1])
			i += 2
		}
	}

	return out, changed
}
