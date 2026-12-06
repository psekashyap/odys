package quiescence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// CanonicalJSON re-encodes raw JSON exactly as the Factory V2 Python side
// hashes records (ops/factory/v2/common.canonical: json.dumps(sort_keys=True,
// separators=(',', ':'), ensure_ascii=True)), with the top-level keys in drop
// removed. Numbers are rendered as Python renders the value it parses: an
// integer literal as an integer, any other number as Python's float repr.
// It is what content_sha256 stamps and the contract's scientific_sha256
// are computed over.
func CanonicalJSON(raw []byte, drop ...string) ([]byte, error) {
	// A lone UTF-16 surrogate escape decodes to U+FFFD in Go but stays
	// itself in Python, so the two hashes would differ: refuse it (review NIT).
	if loneSurrogate(raw) {
		return nil, fmt.Errorf("canonical: a lone UTF-16 surrogate escape cannot be hashed identically to the Python side")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if m, ok := v.(map[string]any); ok {
		for _, k := range drop {
			delete(m, k)
		}
	}
	var b bytes.Buffer
	if err := canonical(&b, v); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

// CanonicalSHA256 is sha256(CanonicalJSON(raw, drop...)) in hex.
func CanonicalSHA256(raw []byte, drop ...string) (string, error) {
	c, err := CanonicalJSON(raw, drop...)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c)

	return hex.EncodeToString(sum[:]), nil
}

// VerifyStamp reports whether raw's top-level key (content_sha256) is the
// canonical sha256 of raw without that key (common.verify_stamp).
func VerifyStamp(raw []byte, key string) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	var got string
	if err := json.Unmarshal(top[key], &got); err != nil || got == "" {
		return fmt.Errorf("no %s stamp", key)
	}
	want, err := CanonicalSHA256(raw, key)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s %s is not the canonical sha256 %s of the record", key, got, want)
	}

	return nil
}

func canonical(b *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		s, err := pyNumber(string(t))
		if err != nil {
			return err
		}
		b.WriteString(s)
	case string:
		pyString(b, t)
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := canonical(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		// Python sorts str keys by code point; Go compares strings by UTF-8
		// bytes, which orders code points identically.
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			pyString(b, k)
			b.WriteByte(':')
			if err := canonical(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("canonical: unexpected %T", v)
	}

	return nil
}

// pyNumber renders a JSON number literal as Python's json.dumps renders the
// value json.loads makes of it.
func pyNumber(lit string) (string, error) {
	if !strings.ContainsAny(lit, ".eE") {
		n, ok := new(bigInt).set(lit)
		if !ok {
			return "", fmt.Errorf("canonical: integer %q", lit)
		}

		return n, nil
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return "", fmt.Errorf("canonical: number %q", lit)
	}

	return pyFloatRepr(f), nil
}

// bigInt normalizes an integer literal as Python's int() then str() does
// (sign, no leading zeros, -0 is 0).
type bigInt struct{}

func (bigInt) set(lit string) (string, bool) {
	neg := strings.HasPrefix(lit, "-")
	d := strings.TrimPrefix(lit, "-")
	if d == "" {
		return "", false
	}
	for _, c := range d {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	d = strings.TrimLeft(d, "0")
	if d == "" {
		return "0", true
	}
	if neg {
		return "-" + d, true
	}

	return d, true
}

// pyFloatRepr is Python's repr(float): the shortest round-trip digits, in
// fixed notation when the decimal exponent is in [-4, 16) (with ".0" for an
// integral value), otherwise d[.ddd]e[+-]XX.
func pyFloatRepr(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}

		return "0.0"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // -d.ddde+XX
	neg := strings.HasPrefix(e, "-")
	e = strings.TrimPrefix(e, "-")
	mant, expS, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expS)
	digits := strings.Replace(mant, ".", "", 1)
	sign := ""
	if neg {
		sign = "-"
	}
	if exp >= -4 && exp < 16 {
		var s string
		switch {
		case exp < 0:
			s = "0." + strings.Repeat("0", -exp-1) + digits
		case exp+1 >= len(digits):
			s = digits + strings.Repeat("0", exp+1-len(digits)) + ".0"
		default:
			s = digits[:exp+1] + "." + digits[exp+1:]
		}

		return sign + s
	}
	m := digits[:1]
	if len(digits) > 1 {
		m += "." + digits[1:]
	}
	es := "+"
	if exp < 0 {
		es, exp = "-", -exp
	}

	return fmt.Sprintf("%s%se%s%02d", sign, m, es, exp)
}

// pyString writes s as json.dumps(ensure_ascii=True) does.
func pyString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= 0x20 && r <= 0x7e:
				b.WriteRune(r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}

// loneSurrogate reports a \uD800-\uDFFF escape in raw that is not a high
// surrogate immediately followed by a low one. JSON escapes occur only inside
// strings, and "\\" consumes its second backslash, so a sequential scan of
// escapes is exact.
func loneSurrogate(raw []byte) bool {
	hex4 := func(b []byte) (int, bool) {
		v, err := strconv.ParseUint(string(b), 16, 32)

		return int(v), err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		if raw[i+1] != 'u' || i+6 > len(raw) {
			i++ // a two-byte escape (\\, \", \n, ...)

			continue
		}
		h, ok := hex4(raw[i+2 : i+6])
		switch {
		case !ok:
			return false // malformed: the decoder refuses it
		case h >= 0xD800 && h <= 0xDBFF:
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return true
			}
			l, ok := hex4(raw[i+8 : i+12])
			if !ok || l < 0xDC00 || l > 0xDFFF {
				return true
			}
			i += 11
		case h >= 0xDC00 && h <= 0xDFFF:
			return true
		default:
			i += 5
		}
	}

	return false
}
