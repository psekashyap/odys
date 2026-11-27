package odysrec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The ODYS contract seal is sha256 of the canonical JSON of a record without
// its "seal" key, where canonical JSON is Python's
// json.dumps(obj, sort_keys=True, separators=(',', ':'), ensure_ascii=True)
// over the record as Python's json.loads parses it (contracts/odys_contracts.py,
// ops/factory/v2/common.canonical). This file reproduces that byte for byte:
// integers keep their literal digits, floats are printed in Python repr form
// (shortest round-trip digits; exponent form when the decimal exponent is
// below -4 or at least 16), strings are escaped as ensure_ascii does, and
// object keys are sorted by code point.
//
// Two narrow classes cannot be reproduced and are reported as
// ErrSealUnverifiable rather than guessed: a float literal that overflows a
// float64 (Python would print Infinity, which no contract admits), and a
// string holding U+FFFD or an escaped surrogate (Go and Python decode lone
// surrogates differently).

// SealMethod is the only seal method the contracts define.
const SealMethod = "sha256-canonical-json-without-seal"

var (
	// ErrSealUnverifiable: the record's canonical form cannot be reproduced
	// in Go for a named reason (UNVERIFIED_SEAL, never a pass).
	ErrSealUnverifiable = errors.New("odysrec: seal not reproducible in Go")
	// ErrNotCanonicalizable: the bytes are not a single strict JSON object
	// (invalid UTF-8, duplicate keys, trailing data).
	ErrNotCanonicalizable = errors.New("odysrec: not a strict JSON object")
)

// Canonical returns the Python-canonical JSON of the object in raw, with the
// top-level keys in drop removed.
func Canonical(raw []byte, drop ...string) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("%w: invalid UTF-8", ErrNotCanonicalizable)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out bytes.Buffer
	c := canon{dec: dec, out: &out}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotCanonicalizable, err)
	}
	if tok != json.Delim('{') {
		return nil, fmt.Errorf("%w: top level is not an object", ErrNotCanonicalizable)
	}
	if err := c.object(drop); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing data", ErrNotCanonicalizable)
	}

	return out.Bytes(), nil
}

// ContentSHA256 is the contract seal value of raw: sha256 of its canonical
// JSON without the top-level "seal" key.
func ContentSHA256(raw []byte) (string, error) {
	b, err := Canonical(raw, "seal")
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:]), nil
}

type canon struct {
	dec *json.Decoder
	out *bytes.Buffer
}

// value encodes the next value, whose first token is tok.
func (c *canon) value(tok json.Token) error {
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			return c.object(nil)
		case '[':
			return c.array()
		}

		return fmt.Errorf("%w: unexpected %v", ErrNotCanonicalizable, v)
	case string:
		return c.str(v)
	case json.Number:
		return c.number(string(v))
	case bool:
		if v {
			c.out.WriteString("true")
		} else {
			c.out.WriteString("false")
		}
	case nil:
		c.out.WriteString("null")
	default:
		return fmt.Errorf("%w: unexpected token %T", ErrNotCanonicalizable, tok)
	}

	return nil
}

type member struct {
	key string
	val []byte
}

// object encodes the members after an opening '{' with sorted keys,
// refusing duplicate keys (json.loads would keep the last one silently).
func (c *canon) object(drop []string) error {
	var members []member
	seen := map[string]bool{}
	saved := c.out
	for {
		tok, err := c.dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrNotCanonicalizable, err)
		}
		if tok == json.Delim('}') {
			break
		}
		key, ok := tok.(string)
		if !ok {
			return fmt.Errorf("%w: object key", ErrNotCanonicalizable)
		}
		if seen[key] {
			return fmt.Errorf("%w: duplicate key %q", ErrNotCanonicalizable, key)
		}
		seen[key] = true
		vt, err := c.dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrNotCanonicalizable, err)
		}
		var buf bytes.Buffer
		c.out = &buf
		err = c.value(vt)
		c.out = saved
		if err != nil {
			return err
		}
		skip := false
		for _, d := range drop {
			skip = skip || d == key
		}
		if !skip {
			members = append(members, member{key, buf.Bytes()})
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].key < members[j].key })
	c.out.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			c.out.WriteByte(',')
		}
		if err := c.str(m.key); err != nil {
			return err
		}
		c.out.WriteByte(':')
		c.out.Write(m.val)
	}
	c.out.WriteByte('}')

	return nil
}

func (c *canon) array() error {
	c.out.WriteByte('[')
	for i := 0; ; i++ {
		tok, err := c.dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrNotCanonicalizable, err)
		}
		if tok == json.Delim(']') {
			break
		}
		if i > 0 {
			c.out.WriteByte(',')
		}
		if err := c.value(tok); err != nil {
			return err
		}
	}
	c.out.WriteByte(']')

	return nil
}

const hexDigits = "0123456789abcdef"

// str writes s as Python's ensure_ascii encoder does.
func (c *canon) str(s string) error {
	if strings.ContainsRune(s, utf8.RuneError) {
		return fmt.Errorf("%w: string holds U+FFFD or a lone surrogate", ErrSealUnverifiable)
	}
	b := c.out
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r >= 0x20 && r <= 0x7e:
			b.WriteByte(byte(r))
		case r > 0xffff:
			r -= 0x10000
			u4(b, 0xd800|((r>>10)&0x3ff))
			u4(b, 0xdc00|(r&0x3ff))
		default:
			u4(b, r)
		}
	}
	b.WriteByte('"')

	return nil
}

func u4(b *bytes.Buffer, r rune) {
	b.WriteString(`\u`)
	for shift := 12; shift >= 0; shift -= 4 {
		b.WriteByte(hexDigits[(r>>uint(shift))&0xf])
	}
}

// number writes a JSON number literal as Python re-serializes it: an
// integer literal keeps its digits (int), anything with a fraction or
// exponent is a float printed in repr form.
func (c *canon) number(lit string) error {
	if !strings.ContainsAny(lit, ".eE") {
		if lit == "-0" {
			lit = "0"
		}
		c.out.WriteString(lit)

		return nil
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil {
		// ParseFloat reports overflow as ErrRange (Python: inf)
		return fmt.Errorf("%w: float literal %.40s out of range", ErrSealUnverifiable, lit)
	}
	c.out.WriteString(PyFloatRepr(f))

	return nil
}

// PyFloatRepr is Python's repr(float) for a finite f.
func PyFloatRepr(f float64) string {
	e := strconv.FormatFloat(f, 'e', -1, 64) // [-]d[.ddd]e±XX, shortest round-trip
	neg := strings.HasPrefix(e, "-")
	e = strings.TrimPrefix(e, "-")
	mant, expS, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expS)
	digits := strings.Replace(mant, ".", "", 1)
	decpt := exp + 1 // value = 0.digits x 10^decpt
	var s string
	switch {
	case decpt <= -4 || decpt > 16:
		m := digits[:1]
		if len(digits) > 1 {
			m += "." + digits[1:]
		}
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		s = fmt.Sprintf("%se%s%02d", m, sign, exp)
	case decpt <= 0:
		s = "0." + strings.Repeat("0", -decpt) + digits
	case decpt >= len(digits):
		s = digits + strings.Repeat("0", decpt-len(digits)) + ".0"
	default:
		s = digits[:decpt] + "." + digits[decpt:]
	}
	if neg {
		s = "-" + s
	}

	return s
}
