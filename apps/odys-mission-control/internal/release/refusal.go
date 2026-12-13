package release

import (
	"errors"
	"fmt"
)

// Code names why a release, keyset or binding was refused. Callers branch
// on the code (errors.Is with the matching sentinel, or CodeOf), never on
// the detail text.
type Code string

// Refusal codes.
const (
	CodeMalformed            Code = "malformed"
	CodeNoncanonical         Code = "noncanonical"
	CodeDuplicateKey         Code = "duplicate_key"
	CodeUnknownKey           Code = "unknown_key"
	CodeMissingKey           Code = "missing_key"
	CodeSchema               Code = "schema"
	CodeSignature            Code = "signature"
	CodeUnknownSigner        Code = "unknown_signer"
	CodeWrongPurpose         Code = "wrong_purpose"
	CodeRevoked              Code = "revoked"
	CodeKeyExpired           Code = "key_expired"
	CodeKeyNotYetValid       Code = "key_not_yet_valid"
	CodeKeysetExpired        Code = "keyset_expired"
	CodeKeysetRollback       Code = "keyset_rollback"
	CodeReleaseExpired       Code = "release_expired"
	CodeReleaseNotYetValid   Code = "release_not_yet_valid"
	CodeDeploymentMismatch   Code = "deployment_mismatch"
	CodeReleasePin           Code = "release_pin"
	CodeBundlePin            Code = "bundle_pin"
	CodeSequencePin          Code = "sequence_pin"
	CodeSequenceBelowMinimum Code = "sequence_below_minimum"
	CodeKind                 Code = "kind"
	CodeSeal                 Code = "seal"
	CodeOrigin               Code = "origin"
	CodeBinding              Code = "binding"
	CodeTestAuthority        Code = "test_authority"
	CodeNoClock              Code = "no_clock"
	CodeWebAssets            Code = "web_assets"
	CodePolicy               Code = "policy"
	CodeLifetime             Code = "lifetime"
)

// Refusal is the only error type this package returns.
type Refusal struct {
	Code   Code
	Detail string
}

func (r *Refusal) Error() string {
	if r.Detail == "" {
		return "release refused: " + string(r.Code)
	}

	return "release refused: " + string(r.Code) + ": " + r.Detail
}

// Is matches any Refusal with the same code, so errors.Is(err, Err(code))
// holds whatever the detail.
func (r *Refusal) Is(target error) bool {
	var t *Refusal
	if !errors.As(target, &t) {
		return false
	}

	return t.Code == r.Code
}

// Err is the sentinel for code, for use with errors.Is.
func Err(code Code) error { return &Refusal{Code: code} }

// Refuse builds a refusal with a formatted detail.
func Refuse(code Code, format string, args ...any) error {
	return &Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// CodeOf is the refusal code of err, or "" when err is not a refusal.
func CodeOf(err error) Code {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}

	return ""
}
