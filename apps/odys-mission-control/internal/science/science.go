// Package science parses the evaluator-private scientific records of a
// Day 9 case: Q01 / q01c verdicts, experiment truth, control-state
// journals, dataset manifests, materialized worlds, CASE-RESULT, external
// DQ v4 and training eligibility, Prometheus stage exports, guard ledgers
// and selection disclosures. Each parser mirrors its producer's wire
// contract from source (file references in docs/EXPORT.md), accepts only
// the schema versions it knows, and refuses anything else with a stable
// code. Parsers check recorded results for internal consistency; they never
// re-derive, upgrade or reinterpret a scientific outcome.
//
// Everything here is evaluator-private: the Brain server must not import
// this package (internal/boundary_test.go).
package science

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Stable refusal codes (docs/EXPORT.md).
const (
	EUnsupportedSchema = "E_UNSUPPORTED_SCHEMA"
	EUnknownField      = "E_UNKNOWN_FIELD"
	ENonCanonical      = "E_NONCANONICAL"
	EInvalidRecord     = "E_INVALID_RECORD"
	EQ01Inconsistent   = "E_Q01_INCONSISTENT"
	EGuardChainBroken  = "E_GUARD_CHAIN_BROKEN"
	EIdentityMismatch  = "E_IDENTITY_MISMATCH"
	EDigestMismatch    = "E_DIGEST_MISMATCH"
)

// Error is a typed record refusal.
type Error struct {
	Record string `json:"record"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func (e *Error) Error() string { return fmt.Sprintf("science: %s %s: %s", e.Record, e.Code, e.Detail) }

func refuse(record, code, format string, args ...any) *Error {
	return &Error{Record: record, Code: code, Detail: fmt.Sprintf(format, args...)}
}

// CodeOf returns the refusal code of err ("" if untyped).
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}

	return ""
}

// SHA256Hex is the lowercase hex SHA-256 of b.
func SHA256Hex(b []byte) string {
	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:])
}

// strict decodes exactly one JSON value with unknown fields refused.
func strict(record string, data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		code := EInvalidRecord
		if bytes.Contains([]byte(err.Error()), []byte("unknown field")) {
			code = EUnknownField
		}

		return refuse(record, code, "%v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return refuse(record, EInvalidRecord, "trailing data")
	}

	return nil
}

// loose decodes exactly one JSON value, unknown fields allowed (for records
// whose producers are Python dicts with optional keys; the key set is then
// checked separately where the contract is closed).
func loose(record string, data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return refuse(record, EInvalidRecord, "%v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return refuse(record, EInvalidRecord, "trailing data")
	}

	return nil
}

// keys refuses top-level keys outside allowed and reports missing required
// ones.
func keys(record string, data []byte, required, optional []string) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return refuse(record, EInvalidRecord, "%v", err)
	}
	allowed := map[string]bool{}
	for _, k := range required {
		allowed[k] = true
		if _, ok := m[k]; !ok {
			return refuse(record, EInvalidRecord, "missing key %q", k)
		}
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] {
			return refuse(record, EUnknownField, "unknown key %q", k)
		}
	}

	return nil
}

// goIndent is Go's json.MarshalIndent(v, "", "  ") + "\n" (HTML escaped).
func goIndent(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil
	}

	return append(b, '\n')
}

// goEncoderIndent is a json.Encoder with SetEscapeHTML(false) and
// SetIndent("", "  ") (Encode appends the newline).
func goEncoderIndent(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil
	}

	return buf.Bytes()
}
