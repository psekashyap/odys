package release

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxDocumentBytes bounds every document this package decodes.
const MaxDocumentBytes = 64 << 10

// Canonical is the signed and hashed byte form of v: compact JSON in struct
// field order, without HTML escaping and without a trailing newline.
func Canonical(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, Refuse(CodeMalformed, "%v", err)
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// DecodeCanonical decodes raw into v (a pointer to a struct) only if raw is
// exactly the canonical encoding of the result. Before decoding, every
// object's keys must be exactly the struct's json keys, byte for byte, each
// once: encoding/json would otherwise let the last of two equal keys win
// and match keys case-insensitively, Unicode folds included. After
// decoding, re-encoding must reproduce raw, so whitespace, key order,
// escapes, number forms and trailing data are all refused.
func DecodeCanonical(raw []byte, v any) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.Elem().Kind() != reflect.Struct {
		return Refuse(CodeMalformed, "decode target must be a pointer to a struct")
	}
	switch {
	case len(raw) == 0:
		return Refuse(CodeMalformed, "empty document")
	case len(raw) > MaxDocumentBytes:
		return Refuse(CodeMalformed, "document larger than %d bytes", MaxDocumentBytes)
	case !utf8.Valid(raw):
		return Refuse(CodeMalformed, "document is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := walk(dec, shapeOf(rv.Elem().Type())); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return Refuse(CodeMalformed, "trailing data")
	}
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(v); err != nil {
		return Refuse(CodeMalformed, "%v", err)
	}
	canon, err := Canonical(v)
	if err != nil {
		return err
	}
	if !bytes.Equal(canon, raw) {
		return Refuse(CodeNoncanonical, "document is not in canonical form (compact, struct key order, no escapes beyond JSON's minimum, no trailing newline)")
	}

	return nil
}

// shape is the exact key structure a JSON value must have. A nil shape is a
// scalar (or an array of scalars): its keys, if any, are not inspected
// because the strict decode refuses objects there.
type shape struct {
	obj map[string]*shape // an object with exactly these keys
	arr *shape            // an array of objects of this shape
}

func shapeOf(t reflect.Type) *shape {
	switch t.Kind() {
	case reflect.Struct:
		s := &shape{obj: map[string]*shape{}}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" {
				name = f.Name
			}
			s.obj[name] = shapeOf(f.Type)
		}
		return s
	case reflect.Slice:
		if e := shapeOf(t.Elem()); e != nil {
			return &shape{arr: e}
		}
	}

	return nil
}

func walk(dec *json.Decoder, s *shape) error {
	switch {
	case s == nil:
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return Refuse(CodeMalformed, "%v", err)
		}
		return nil
	case s.arr != nil:
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return Refuse(CodeMalformed, "expected an array")
		}
		for dec.More() {
			if err := walk(dec, s.arr); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return Refuse(CodeMalformed, "%v", err)
		}
		return nil
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return Refuse(CodeMalformed, "expected an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return Refuse(CodeMalformed, "%v", err)
		}
		k, _ := tok.(string)
		sub, known := s.obj[k]
		switch {
		case !known:
			return Refuse(CodeUnknownKey, "unexpected key %q", k)
		case seen[k]:
			return Refuse(CodeDuplicateKey, "duplicate key %q", k)
		}
		seen[k] = true
		if err := walk(dec, sub); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return Refuse(CodeMalformed, "%v", err)
	}
	for k := range s.obj {
		if !seen[k] {
			return Refuse(CodeMissingKey, "missing key %q", k)
		}
	}

	return nil
}

// Field formats.
var (
	hex64Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)
)

// IsSHA256 reports whether s is a lowercase hex sha256.
func IsSHA256(s string) bool { return hex64Pattern.MatchString(s) }

// IsID reports whether s is a valid release or deployment id.
func IsID(s string) bool { return idPattern.MatchString(s) }

// timeLayout is the only accepted timestamp form: UTC, whole seconds.
const timeLayout = "2006-01-02T15:04:05Z"

// ParseTime parses a timestamp in the only accepted form.
func ParseTime(s string) (time.Time, bool) {
	t, err := time.Parse(timeLayout, s)
	if err != nil || t.Format(timeLayout) != s {
		return time.Time{}, false
	}

	return t, true
}

// decodeB64 decodes standard padded base64 of exactly n bytes, refusing any
// non-canonical spelling.
func decodeB64(s string, n int) ([]byte, bool) {
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != n || base64.StdEncoding.EncodeToString(b) != s {
		return nil, false
	}

	return b, true
}
