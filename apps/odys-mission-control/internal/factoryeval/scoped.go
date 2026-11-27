package factoryeval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
)

// Scoped exemptions (review MINOR-3, SI3 decision 3). The second-precision
// rule and the truth-named key rule exempt a value only at a JSON path of
// the member kind that produces it, never by bare key name in any member at
// any depth (the BrainTimeKeys rule of docs/PHASE-H-FIX.md, which stays for
// the browser corpus only, where the DOM has no JSON paths). A path is the
// dotted object keys from the member root, with [] for every array element.

// SecondPaths are, per member kind, the JSON paths whose exact string value
// is one of the Brain side's own instants: the view's (arena.brainview.v1,
// both profiles), the ODYS records' (internal/odysrec: decision, trace,
// sequence, features, score), the governance verdicts' and the bundle
// index's. Measured: every path the genuine 15 s and 5 s partitions hold an
// RFC 3339 value under is listed, and none other (survey in
// docs/DUAL-CADENCE-INGEST.md).
var SecondPaths = map[Member][]string{
	MemberView: func() []string {
		out := []string{"window.start", "window.end", "window.metrics_from", "logs[].at", "metrics[].samples[].at",
			"traces[].start", "traces[].end", "kubernetes.pods[].observed_at", "kubernetes.deployments[].observed_at", "kubernetes.events[].at"}
		for _, p := range []string{"logs", "metrics", "traces", "kubernetes"} {
			for _, k := range []string{"start", "end", "metrics_from"} {
				out = append(out, "completeness."+p+".covered."+k)
			}
		}

		return out
	}(),
	MemberDecision: {"data_cutoff", "decided_at", "ended_at", "expires_at", "started_at", "produced_at", "decisions[].data_cutoff",
		"incident.opened_at", "rounds[].started_at"},
	MemberODYS: {"data_cutoff", "decided_at", "ended_at", "expires_at", "started_at", "produced_at", "decisions[].data_cutoff",
		"incident.opened_at", "rounds[].started_at", "provenance.produced_at", "source.observed_through", "window.from", "window.to",
		"binding.observed_through", "binding.window.from", "binding.window.to", "runtime.started_at"},
	MemberGovernance: {"evaluated_at", "expires_at", "approval_request.opened_at", "connector_request.issued_at",
		"rules[].values.now", "rules[].values.decided_at", "rules[].values.expires_at"},
	MemberIndex: {"episodes[].window.start", "episodes[].window.end", "episodes[].window.metrics_from"},
}

// KeyPaths are, per member kind, the truth-named keys (truthKeyWord) a
// Brain-side record legitimately carries, at one JSON path and only with the
// value Scanner.Context names: a governance verdict's connector request
// correlates by connector_request.correlation.experiment_id, which is the
// arena episode id of the bundle (not a token for this kind: the Brain's own
// records and the index carry it). Any other value, path or member is a hit.
var KeyPaths = map[Member]map[string]string{
	MemberGovernance: {"connector_request.correlation.experiment_id": "episode"},
}

// scanGridSample scans the 5 s-only lattice tokens (Tokens.GridSample): in
// the view, a raw occurrence is exempt only as the exact, unescaped value at
// metrics[].samples[].at; every other occurrence, member and spelling is a
// hit (MINOR-2).
func scanGridSample(m Member, b []byte, tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	exempt := map[string]int{}
	if m == MemberView {
		jsonWalk(b, func(p, v string, raw []byte) {
			if p == "metrics[].samples[].at" && raw != nil {
				exempt[v]++
			}
		})
	}
	var hits []string
	for _, tok := range tokens {
		if n := bytes.Count(b, []byte(tok)); n > exempt[tok] {
			hits = append(hits, fmt.Sprintf("%s (5 s lattice spelling outside a metric sample time, %d of %d)", tok, n-exempt[tok], n))
			continue
		}
		if lt := strings.ToLower(tok); lt != tok && bytes.Contains(b, []byte(lt)) {
			hits = append(hits, fmt.Sprintf("%s (as %q)", tok, lt))
			continue
		}
		lower := bytes.ToLower(b)
		for _, f := range leakscan.Forms(tok) {
			if f == tok || f == strings.ToLower(tok) {
				continue
			}
			if bytes.Contains(lower, []byte(strings.ToLower(f))) {
				hits = append(hits, fmt.Sprintf("%s (as %q)", tok, f))
				break
			}
		}
	}

	return hits
}

// unscopable replaces a JSON key that contains ".", "[" or "]" in a path:
// such a key could alias a nested path ("a.b", "rules[]"), so no path under
// it equals a scoped one. It is printable (hit and refusal messages quote
// paths; a NUL byte truncated grep output, review I-1), and it holds "[",
// so no real key yields it as a segment (such a key is itself replaced) and
// no scoped path, whose only brackets are "[]", contains it.
const unscopable = "[unscopable-key]"

// jsonWalk calls fn for every string value of the JSON document b with its
// path and whether its raw bytes are exactly a quoted string without
// escapes (raw holds them). It reports false when b is not one JSON value.
func jsonWalk(b []byte, fn func(path, value string, raw []byte)) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	type frame struct {
		obj     bool
		key     string
		wantKey bool
	}
	var stack []frame
	paths := []string{""}
	cur := func() string {
		if len(stack) == 0 {
			return ""
		}
		f := stack[len(stack)-1]
		base := paths[len(paths)-1]
		if f.obj {
			if base == "" {
				return f.key
			}

			return base + "." + f.key
		}

		return base + "[]"
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return len(stack) == 0
		}
		if err != nil {
			return false
		}
		if len(stack) > 0 && stack[len(stack)-1].obj && stack[len(stack)-1].wantKey {
			if k, ok := tok.(string); ok {
				// MINOR-4: a key that could alias a nested path (".", "[",
				// "]") makes every path under it match no scoped path
				if strings.ContainsAny(k, ".[]") {
					k = unscopable
				}
				stack[len(stack)-1].key, stack[len(stack)-1].wantKey = k, false
				continue
			}
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{', '[':
				p := cur()
				stack = append(stack, frame{obj: t == '{', wantKey: t == '{'})
				paths = append(paths, p)
				continue
			default:
				stack, paths = stack[:len(stack)-1], paths[:len(paths)-1]
			}
		case string:
			end := int(dec.InputOffset())
			var raw []byte
			if q := end - len(t) - 2; q >= 0 && b[end-1] == '"' && b[q] == '"' && string(b[q+1:end-1]) == t {
				raw = b[q+1 : end-1]
			}
			fn(cur(), t, raw)
		}
		if len(stack) > 0 && stack[len(stack)-1].obj {
			stack[len(stack)-1].wantKey = true
		}
	}
}

// walkKeys calls fn for every object key of b with the path it names and
// the key's string value ("" when the value is not a string). It reports
// false when b is not one JSON value.
func walkKeys(b []byte, fn func(path, key, value string)) bool {
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || dec.More() {
		return false
	}
	var walk func(p string, x any)
	walk = func(p string, x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, y := range t {
				seg := k
				if strings.ContainsAny(k, ".[]") {
					seg = unscopable // MINOR-4: no exemption under an aliasing key
				}
				q := seg
				if p != "" {
					q = p + "." + seg
				}
				s, _ := y.(string)
				fn(q, k, s)
				walk(q, y)
			}
		case []any:
			for _, y := range t {
				walk(p+"[]", y)
			}
		}
	}
	walk("", v)

	return true
}

// ViewSeconds returns the whole-second instants the view itself holds at
// its own time paths (SecondPaths[MemberView]), exactly as spelled there:
// Kubernetes event times are whole seconds. A second-precision truth
// spelling that the view already holds is information the Brain was given,
// so the Brain's records may quote it (free text included); see Context.
func ViewSeconds(view []byte) map[string]bool {
	out := map[string]bool{}
	allowed := pathSet(MemberView)
	jsonWalk(view, func(p, v string, raw []byte) {
		if allowed[p] && raw != nil && len(v) == len("2006-01-02T15:04:05Z") && strings.HasSuffix(v, "Z") && !strings.Contains(v, ".") {
			out[v] = true
		}
	})

	return out
}

func pathSet(m Member) map[string]bool {
	out := map[string]bool{}
	for _, p := range SecondPaths[m] {
		out[p] = true
	}

	return out
}

// Context scopes a scanner to one bundle: the arena episode id (the only
// value KeyPaths admit) and the view's own whole-second instants
// (ViewSeconds), which Brain decision and trace members (MemberDecision)
// may quote. This view-quoted rule was added after a genuine hit (a
// decision quoting a Kubernetes event time the view holds, equal to a truth
// instant truncated to the second); every exempted occurrence is counted
// (ViewQuoted) and reported, never silently passed.
func (s *Scanner) Context(episodeID string, viewSeconds map[string]bool) *Scanner {
	s.episodeID, s.viewSeconds = episodeID, viewSeconds

	return s
}

// scanSeconds is the scoped second-precision rule on the raw bytes of a
// member of kind m: a raw occurrence of a second token is not a hit only as
// the exact, unescaped value at one of SecondPaths[m], or, in an ODYS record
// or governance member, when the scanner's view holds that exact spelling at
// its own time paths. Every other spelling (lowercase, base64, hex,
// URL-encoded) is a hit anywhere.
func (s *Scanner) scanSeconds(m Member, b []byte) []string {
	var hits []string
	var exempt map[string]int
	walked := false
	var lower []byte
	for _, tok := range s.tokens.Second {
		n := bytes.Count(b, []byte(tok))
		if n > 0 && s.viewSeconds[tok] && m == MemberDecision {
			// quoted by a Brain decision or trace from its own input view:
			// only an occurrence with no adjacent fractional or offset
			// fragment (MINOR-1); any other occurrence is a hit
			clean := cleanSecondOccurrences(b, tok)
			if s.viewQuoted == nil {
				s.viewQuoted = map[string]int{}
			}
			s.viewQuoted[tok] += clean
			if n > clean {
				hits = append(hits, fmt.Sprintf("%s (as %q beside a sub-second or offset fragment, %d of %d)", tok, tok, n-clean, n))
				continue
			}
			n = 0
		}
		if n > 0 {
			if !walked {
				walked, exempt = true, map[string]int{}
				allowed := pathSet(m)
				if len(allowed) > 0 && !jsonWalk(b, func(p, v string, raw []byte) {
					if allowed[p] && raw != nil {
						exempt[v]++
					}
				}) {
					exempt = map[string]int{}
				}
			}
			if n > exempt[tok] {
				hits = append(hits, fmt.Sprintf("%s (as %q outside the member's own time paths, %d of %d)", tok, tok, n-exempt[tok], n))
				continue
			}
		}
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

// escapedSeconds reports a second token that occurs in the JSON-unescaped
// form u more often than in the raw bytes b: it was spelled with escapes,
// which no Brain-side producer writes, so it is a hit wherever it is.
func (s *Scanner) escapedSeconds(b, u []byte) []string {
	var hits []string
	for _, tok := range s.tokens.Second {
		if nu, nb := bytes.Count(u, []byte(tok)), bytes.Count(b, []byte(tok)); nu > nb {
			hits = append(hits, fmt.Sprintf("%s (spelled with JSON escapes, %d occurrence(s))", tok, nu-nb))
		}
	}

	return hits
}

// scanKeys is the truth-named key rule on a member of kind m: a matching key
// is a hit unless it is at a KeyPaths path of m with the value the scanner's
// context names. A member that is not one JSON value gets the unscoped rule.
func (s *Scanner) scanKeys(m Member, b []byte) []string {
	scoped := KeyPaths[m]
	if len(scoped) == 0 {
		return ScanTruthKeys(b)
	}
	var hits []string
	seen := map[string]bool{}
	ok := walkKeys(b, func(p, k, v string) {
		w := truthKeyWord(k)
		if w == "" {
			return
		}
		if role, listed := scoped[p]; listed && role == "episode" && s.episodeID != "" && v == s.episodeID {
			s.keyExempted++
			return
		}
		if !seen[p] {
			seen[p] = true
			hits = append(hits, fmt.Sprintf("truth-named key %q at %s (%s)", k, p, w))
		}
	})
	if !ok {
		return ScanTruthKeys(b)
	}

	return hits
}

// KeyExempted returns the number of truth-named keys the scoped key rule
// exempted so far (KeyPaths: governance connector_request experiment_id
// with the bundle's own episode id).
func (s *Scanner) KeyExempted() int { return s.keyExempted }

// cleanSecondOccurrences counts the occurrences of the second spelling tok
// in b that carry no adjacent fraction or offset: after it (past spaces) no
// digit, "(", "+", or "."/","/"-" followed by a digit; before it (past
// spaces) no digit, "+", "-" or ")".
func cleanSecondOccurrences(b []byte, tok string) int {
	n := 0
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte(tok))
		if j < 0 {
			return n
		}
		at, end := i+j, i+j+len(tok)
		i = at + 1
		k := end
		for k < len(b) && (b[k] == ' ' || b[k] == '\t') {
			k++
		}
		if k < len(b) {
			c := b[k]
			if digit(c) || c == '+' || (c == '.' || c == ',' || c == '-') && k+1 < len(b) && digit(b[k+1]) || c == '(' && offsetFragment(b[k+1:]) {
				continue
			}
		}
		p := at - 1
		for p >= 0 && (b[p] == ' ' || b[p] == '\t') {
			p--
		}
		if p >= 0 && (digit(b[p]) || b[p] == '+' || b[p] == '-' || b[p] == ')') {
			continue
		}
		n++
	}
}

// offsetFragment reports whether b (after an opening parenthesis) starts a
// time offset: a signed number, or a number followed by a time unit (s, ms,
// us, µs, ns), as in "(+123.456789 ms)" or "(0.5 s)". "(1 crash/kill events
// ...)" is not one.
func offsetFragment(b []byte) bool {
	k := 0
	for k < len(b) && b[k] == ' ' {
		k++
	}
	signed := k < len(b) && (b[k] == '+' || b[k] == '-')
	if signed {
		k++
	}
	d := k
	for k < len(b) && digit(b[k]) {
		k++
	}
	if k == d {
		return false
	}
	if k+1 < len(b) && (b[k] == '.' || b[k] == ',') && digit(b[k+1]) {
		k++
		for k < len(b) && digit(b[k]) {
			k++
		}
	}
	if signed {
		return true
	}
	for k < len(b) && b[k] == ' ' {
		k++
	}
	for _, u := range []string{"ms", "us", "µs", "ns", "s"} {
		if bytes.HasPrefix(b[k:], []byte(u)) && (k+len(u) == len(b) || !alnum(b[k+len(u)])) {
			return true
		}
	}

	return false
}

// ViewQuoted returns the number of distinct second tokens and of raw
// occurrences the view-quoted rule exempted so far.
func (s *Scanner) ViewQuoted() (tokens, occurrences int) {
	for _, n := range s.viewQuoted {
		tokens++
		occurrences += n
	}

	return tokens, occurrences
}

// SecondHits is the scoped second-precision rule alone on a member of kind
// m (its raw bytes and, when it carries JSON escapes, the extra occurrences
// unescaping reveals): the hits a browser corpus check compares with.
func (s *Scanner) SecondHits(m Member, b []byte) []string {
	hits := s.scanSeconds(m, b)
	if u, ok := JSONUnescaped(b); ok {
		hits = append(hits, s.escapedSeconds(b, u)...)
	}

	return hits
}
