package factoryeval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Case-exact reading of evaluator records (security review MEDIUM-2).
//
// encoding/json matches object keys to struct fields case-insensitively, and
// the last match wins, while the Python chain (and every producer) reads keys
// exactly. A record carrying {"ok":false,"OK":true} or a lone {"Ok":true}
// would then be read differently by Mission Control and by the chain, while
// its content stamp still verifies (case variants are distinct keys). Every
// evaluator record whose fields gate an export or a bundle open is therefore
// read through KeysStrict, and every one decoded into a struct of this package
// (or into a type whose JSON names are known) also through exactCase.

// KeysStrict refuses raw unless every JSON object in it, at any depth, has
// only ASCII keys, no exact duplicate and no two keys equal under Unicode
// case folding (strings.EqualFold). raw must be exactly one JSON value.
func KeysStrict(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := keysValue(dec, "$"); err != nil {
		return err
	}
	if _, err := dec.Token(); err == nil {
		return errors.New("trailing data")
	}

	return nil
}

func keysValue(dec *json.Decoder, path string) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := map[string]string{} // folded key -> key
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			k, _ := kt.(string)
			for i := 0; i < len(k); i++ {
				if k[i] >= utf8.RuneSelf {
					return fmt.Errorf("non-ASCII key %q at %s", k, path)
				}
			}
			// keys are ASCII here, so ASCII lowercasing is exactly strings.EqualFold
			f := strings.ToLower(k)
			if prev, dup := seen[f]; dup {
				if prev == k {
					return fmt.Errorf("duplicate key %q at %s", k, path)
				}

				return fmt.Errorf("keys %q and %q at %s differ only by case", prev, k, path)
			}
			seen[f] = k
			if err := keysValue(dec, path+"."+k); err != nil {
				return err
			}
		}
	case '[':
		for i := 0; dec.More(); i++ {
			if err := keysValue(dec, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // the closing delimiter

	return err
}

var rawMessageType = reflect.TypeOf(json.RawMessage(nil))

// exactCase refuses raw when an object key matches a field of the type t
// decodes into only case-insensitively (the key encoding/json would map, but
// the Python chain would not read). Keys naming no field are left to the
// caller's decoder (strict decoders refuse them). json.RawMessage and
// interface values are not descended: they are decoded, and checked, where
// they are used.
func exactCase(raw []byte, t reflect.Type) error {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return err
	}

	return exactWalk(v, t, "$")
}

func exactWalk(v any, t reflect.Type, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == rawMessageType {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		fields := jsonFields(t)
		for k, x := range m {
			if ft, ok := fields[k]; ok {
				if err := exactWalk(x, ft, path+"."+k); err != nil {
					return err
				}
				continue
			}
			for name := range fields {
				if strings.EqualFold(name, k) {
					return fmt.Errorf("key %q at %s is the field %q in another case", k, path, name)
				}
			}
		}
	case reflect.Slice, reflect.Array:
		if a, ok := v.([]any); ok {
			for i, x := range a {
				if err := exactWalk(x, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case reflect.Map:
		if m, ok := v.(map[string]any); ok {
			for k, x := range m {
				if err := exactWalk(x, t.Elem(), path+"."+k); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// jsonFields are the JSON names of t's fields as encoding/json maps them
// (tag name, else the Go name; embedded structs flattened; "-" skipped).
func jsonFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				for k, x := range jsonFields(ft) {
					if _, ok := out[k]; !ok {
						out[k] = x
					}
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = f.Type
	}

	return out
}

// Exact is KeysStrict and exactCase for a record decoded into v's type.
func Exact(raw []byte, v any) error {
	if err := KeysStrict(raw); err != nil {
		return err
	}

	return exactCase(raw, reflect.TypeOf(v))
}

// unmarshalExact is json.Unmarshal behind Exact.
func unmarshalExact(raw []byte, v any) error {
	if err := Exact(raw, v); err != nil {
		return err
	}

	return json.Unmarshal(raw, v)
}

// exactLines applies Exact to every line of a JSONL record (as v's type).
func exactLines(raw []byte, v any) error {
	for i, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if err := Exact(line, v); err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
	}

	return nil
}
