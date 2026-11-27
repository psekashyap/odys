package odysrec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// JSON pointer (RFC 6901) resolution against the exact bytes of a verified
// source. Large BrainViews are resolved in one streaming pass for every
// pointer a decision cites, while the bytes are re-hashed: a value is
// returned only if the whole stream still matches the verified digest.

// Resolution states of one pointer.
const (
	Resolved              = "RESOLVED"
	NotFound              = "NOT_FOUND"
	TooLarge              = "TOO_LARGE"
	SourceNotLoaded       = "SOURCE_NOT_LOADED"
	SourceIntegrityFailed = "SOURCE_INTEGRITY_FAILED"
)

// MaxExcerptBytes bounds one resolved value. A larger value is TOO_LARGE
// (its size is reported, its content is not served).
const MaxExcerptBytes = 64 << 10

// Excerpt is one resolved pointer.
type Excerpt struct {
	Status string
	Bytes  int
	Value  json.RawMessage
}

func parsePointer(p string) ([]string, error) {
	if p == "" {
		return nil, nil
	}
	if !strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("pointer %q does not start with /", p)
	}
	parts := strings.Split(p[1:], "/")
	for i, s := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
	}

	return parts, nil
}

type walker struct {
	dec    *json.Decoder
	want   map[string][]string // pointer -> tokens
	result map[string]Excerpt
}

// ResolveStream resolves every pointer in one pass over r, whose sha256
// must equal wantSHA; otherwise every pointer is SOURCE_INTEGRITY_FAILED.
func ResolveStream(r io.Reader, wantSHA string, pointers []string) map[string]Excerpt {
	h := sha256.New()
	cr := &countingReader{r: io.TeeReader(r, h)}
	w := &walker{dec: json.NewDecoder(cr), want: map[string][]string{}, result: map[string]Excerpt{}}
	whole := false
	for _, p := range pointers {
		toks, err := parsePointer(p)
		switch {
		case err != nil:
			w.result[p] = Excerpt{Status: NotFound}
		case len(toks) == 0:
			whole = true // the whole document: never served as an excerpt
		default:
			w.want[p] = toks
		}
	}
	var err error
	if len(w.want) > 0 {
		err = w.value(nil)
	}
	// hash every remaining byte, so the digest covers the whole source
	_, _ = io.Copy(io.Discard, cr)
	if whole {
		w.result[""] = Excerpt{Status: TooLarge, Bytes: int(cr.n)}
	}
	if err != nil || hex.EncodeToString(h.Sum(nil)) != wantSHA {
		out := map[string]Excerpt{}
		for _, p := range pointers {
			out[p] = Excerpt{Status: SourceIntegrityFailed}
		}

		return out
	}
	for _, p := range pointers {
		if _, ok := w.result[p]; !ok {
			w.result[p] = Excerpt{Status: NotFound}
		}
	}

	return w.result
}

// ResolveBytes resolves pointers in an in-memory verified document.
func ResolveBytes(raw []byte, pointers []string) map[string]Excerpt {
	return ResolveStream(bytes.NewReader(raw), sha256Hex(raw), pointers)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// relation of the path to the wanted pointers: exact matches and whether
// any wanted pointer lies strictly below it.
func (w *walker) relation(path []string) (exact []string, below bool) {
	for p, toks := range w.want {
		if len(toks) < len(path) {
			continue
		}
		match := true
		for i := range path {
			if toks[i] != path[i] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if len(toks) == len(path) {
			exact = append(exact, p)
		} else {
			below = true
		}
	}

	return exact, below
}

var errSyntax = errors.New("odysrec: malformed JSON")

// value consumes the next value at path.
func (w *walker) value(path []string) error {
	exact, below := w.relation(path)
	if len(exact) > 0 {
		var raw json.RawMessage
		if err := w.dec.Decode(&raw); err != nil {
			return err
		}
		ex := Excerpt{Status: Resolved, Bytes: len(raw), Value: raw}
		if len(raw) > MaxExcerptBytes {
			ex = Excerpt{Status: TooLarge, Bytes: len(raw)}
		}
		for _, p := range exact {
			w.result[p] = ex
		}
		if below {
			// pointers deeper inside the captured value resolve from it
			for p, toks := range w.want {
				if len(toks) > len(path) && hasPrefix(toks, path) {
					sub := ResolveBytes(raw, []string{"/" + joinPointer(toks[len(path):])})
					w.result[p] = sub["/"+joinPointer(toks[len(path):])]
				}
			}
		}

		return nil
	}
	tok, err := w.dec.Token()
	if err != nil {
		return err
	}
	d, isDelim := tok.(json.Delim)
	if !isDelim {
		return nil
	}
	switch d {
	case '{':
		for w.dec.More() {
			kt, err := w.dec.Token()
			if err != nil {
				return err
			}
			k, ok := kt.(string)
			if !ok {
				return errSyntax
			}
			if err := w.child(path, k, below); err != nil {
				return err
			}
		}
	case '[':
		for i := 0; w.dec.More(); i++ {
			if err := w.child(path, strconv.Itoa(i), below); err != nil {
				return err
			}
		}
	default:
		return errSyntax
	}
	_, err = w.dec.Token() // closing delimiter

	return err
}

func (w *walker) child(path []string, key string, below bool) error {
	next := append(append([]string(nil), path...), key)
	if below {
		if ex, b := w.relation(next); b || len(ex) > 0 {
			return w.value(next)
		}
	}

	return w.skip()
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err
}

// skip consumes one value without retaining it.
func (w *walker) skip() error {
	depth := 0
	for {
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

func hasPrefix(toks, path []string) bool {
	if len(toks) < len(path) {
		return false
	}
	for i := range path {
		if toks[i] != path[i] {
			return false
		}
	}

	return true
}

func joinPointer(toks []string) string {
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = strings.ReplaceAll(strings.ReplaceAll(t, "~", "~0"), "/", "~1")
	}

	return strings.Join(out, "/")
}
