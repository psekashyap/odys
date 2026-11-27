// Package leakscan finds evaluator tokens in Brain-facing bytes, in every
// spelling a leak could take (raw, lowercased, base64, base64url, hex and
// URL-encoded). The exporter scans every Brain-partition file with the
// truth tokens of each exported episode; the test suites use the same scan
// on responses, DOM text, storage and static assets.
package leakscan

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
)

// Forms returns the spellings of tok that are at least 4 bytes long.
func Forms(tok string) []string {
	forms := []string{tok, strings.ToLower(tok), base64.StdEncoding.EncodeToString([]byte(tok)),
		base64.RawURLEncoding.EncodeToString([]byte(tok)), hex.EncodeToString([]byte(tok)), url.QueryEscape(tok)}
	out := forms[:0]
	seen := map[string]bool{}
	for _, f := range forms {
		if len(f) >= 4 && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}

	return out
}

// Scan returns every token (in any spelling) found in corpus.
func Scan(corpus []byte, tokens []string) []string {
	var hits []string
	lower := bytes.ToLower(corpus)
	for _, tok := range tokens {
		for _, f := range Forms(tok) {
			if bytes.Contains(corpus, []byte(f)) || bytes.Contains(lower, []byte(strings.ToLower(f))) {
				hits = append(hits, fmt.Sprintf("%s (as %q)", tok, f))

				break
			}
		}
	}

	return hits
}

// Matcher scans many corpora for one token set in a single pass each: an
// Aho-Corasick automaton over the ASCII-lowercased spellings, so a large
// partition costs one read per file whatever the number of tokens. It
// reports exactly what Scan reports (Scan's "raw or lowercased" match is
// the lowercased match); tokens with non-ASCII spellings use Scan itself.
type Matcher struct {
	tokens []string
	forms  [][]string
	// goto table (256 entries per state), output (pattern ids) per state
	next     []int32
	out      [][]int32
	patterns []struct{ tok, form int }
	fallback []string
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + 'a' - 'A'
	}

	return b
}

func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}

	return true
}

// NewMatcher builds the automaton for tokens.
func NewMatcher(tokens []string) *Matcher {
	m := &Matcher{next: make([]int32, 256), out: [][]int32{nil}}
	for i := range m.next {
		m.next[i] = -1
	}
	for _, tok := range tokens {
		forms := Forms(tok)
		ok := true
		for _, f := range forms {
			ok = ok && ascii(f)
		}
		if !ok {
			m.fallback = append(m.fallback, tok)
			continue
		}
		ti := len(m.tokens)
		m.tokens = append(m.tokens, tok)
		m.forms = append(m.forms, forms)
		for fi, f := range forms {
			s := int32(0)
			for i := 0; i < len(f); i++ {
				c := asciiLower(f[i])
				if m.next[int(s)*256+int(c)] < 0 {
					m.next[int(s)*256+int(c)] = int32(len(m.out))
					m.out = append(m.out, nil)
					row := make([]int32, 256)
					for j := range row {
						row[j] = -1
					}
					m.next = append(m.next, row...)
				}
				s = m.next[int(s)*256+int(c)]
			}
			m.out[s] = append(m.out[s], int32(len(m.patterns)))
			m.patterns = append(m.patterns, struct{ tok, form int }{ti, fi})
		}
	}
	// failure links by breadth-first search, folded into a full goto table
	fail := make([]int32, len(m.out))
	var queue []int32
	for c := 0; c < 256; c++ {
		if t := m.next[c]; t < 0 {
			m.next[c] = 0
		} else {
			fail[t] = 0
			queue = append(queue, t)
		}
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		m.out[s] = append(m.out[s], m.out[fail[s]]...)
		for c := 0; c < 256; c++ {
			t := m.next[int(s)*256+c]
			if t < 0 {
				m.next[int(s)*256+c] = m.next[int(fail[s])*256+c]
				continue
			}
			fail[t] = m.next[int(fail[s])*256+c]
			queue = append(queue, t)
		}
	}

	return m
}

// Scan returns every token found in corpus, as Scan(corpus, tokens) does.
// A corpus with any non-ASCII byte is handed to Scan itself: Unicode
// lowercasing can turn non-ASCII letters into ASCII ones (U+212A to 'k').
func (m *Matcher) Scan(corpus []byte) []string {
	found := make([][]bool, len(m.tokens))
	for i := range found {
		found[i] = make([]bool, len(m.forms[i]))
	}
	s := int32(0)
	for _, b := range corpus {
		if b >= 0x80 {
			return Scan(corpus, append(append([]string{}, m.tokens...), m.fallback...))
		}
		s = m.next[int(s)*256+int(asciiLower(b))]
		for _, p := range m.out[s] {
			pt := m.patterns[p]
			found[pt.tok][pt.form] = true
		}
	}
	var hits []string
	for ti, tok := range m.tokens {
		for fi, f := range m.forms[ti] {
			if found[ti][fi] {
				hits = append(hits, fmt.Sprintf("%s (as %q)", tok, f))

				break
			}
		}
	}
	if len(m.fallback) > 0 {
		hits = append(hits, Scan(corpus, m.fallback)...)
	}

	return hits
}
