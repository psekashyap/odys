// Package provider is the narrow seam through which fault actuators touch a
// provider (PostgreSQL, Redis, Redis Streams, Kubernetes, later brokers).
//
// Actuators never hold SDK clients. They describe a Mutation and hand it to a
// Handle; the Handle implementation owns every provider-specific call. Real
// Handles wrap the existing Day-3/Day-4 provider infrastructure; this package
// adds no parallel client stack.
//
// A Handle is addressed by an opaque, non-secret Ref. Only the Ref is ever
// persisted; after a controller restart the runtime Resolver turns the Ref
// back into a live Handle.
package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Kind names a provider family. It is an open identifier so post-DAY4_FINAL
// providers need no interface change.
type Kind string

const (
	KindPostgreSQL   Kind = "postgresql"
	KindRedis        Kind = "redis"
	KindRedisStreams Kind = "redis_streams"
	KindKubernetes   Kind = "kubernetes"
)

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func (k Kind) Valid() bool { return kindPattern.MatchString(string(k)) }

// Ref is an opaque, non-secret locator for one provider target, for example
// "redis/cache-a". It is resolved by runtime provider infrastructure; it is
// never a URL, DSN, host:port, credential or token. The grammar forbids the
// characters every connection string needs (':', '@', '=', '?', whitespace).
type Ref string

const maxRefLength = 200

var (
	refPattern = regexp.MustCompile(
		`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?(/[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?){0,3}$`,
	)

	// secretMarkers are refused inside any persisted identifier even when the
	// grammar would otherwise admit them.
	secretMarkers = []string{
		"password", "passwd", "secret", "token", "credential", "apikey", "api-key", "api_key", "bearer",
	}
)

// ValidateRef enforces the opaque non-secret locator grammar.
func ValidateRef(r Ref) error {
	if len(r) == 0 || len(r) > maxRefLength || !refPattern.MatchString(string(r)) {
		return &Error{Kind: ErrorInvalidRef, Ref: r, Detail: "not an opaque locator"}
	}
	if ContainsSecretMarker(string(r)) {
		return &Error{Kind: ErrorInvalidRef, Ref: r, Detail: "contains a secret marker"}
	}

	return nil
}

// ContainsSecretMarker reports whether s names a credential-like concept.
func ContainsSecretMarker(s string) bool {
	lower := strings.ToLower(s)
	for _, m := range secretMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}

	return false
}

// MutationKey is the idempotency key of one mutation. A key is single-use: a
// provider applies it at most once for the lifetime of the target, even after
// the mutation has been cleared, so a stale retry can never re-inject.
type MutationKey string

var mutationKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

func (k MutationKey) Valid() bool {
	return mutationKeyPattern.MatchString(string(k)) && !ContainsSecretMarker(string(k))
}

// Operation names what a Handle should do to its target, e.g. "latency".
// Its meaning is defined by the Handle implementation for its Kind.
type Operation string

var operationPattern = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)

func (o Operation) Valid() bool { return operationPattern.MatchString(string(o)) }

// ParamNamePattern constrains every persisted numeric parameter name.
var ParamNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// MaxParams bounds the parameter set of a mutation.
const MaxParams = 16

// ValidateParams checks a numeric parameter set. Parameters are numbers
// only, so they cannot carry a credential or connection string.
func ValidateParams(params map[string]int64) error {
	if len(params) > MaxParams {
		return fmt.Errorf("%d params exceeds %d", len(params), MaxParams)
	}
	for name := range params {
		if !ParamNamePattern.MatchString(name) || ContainsSecretMarker(name) {
			return fmt.Errorf("param name %q not allowed", name)
		}
	}

	return nil
}

// Expiry binds a mutation to the mechanism that clears it without a Revert.
type Expiry string

const (
	// ExpiryNone: only Revert clears the mutation (CONTROLLER_RECONCILE).
	ExpiryNone Expiry = "NONE"
	// ExpiryTargetNative: the target itself clears the mutation at ExpiresAt.
	ExpiryTargetNative Expiry = "TARGET_NATIVE"
	// ExpiryExternalLease: an external lease holder clears the mutation once
	// its lease, expiring at ExpiresAt, lapses.
	ExpiryExternalLease Expiry = "EXTERNAL_LEASE"
)

func (e Expiry) Valid() bool {
	return e == ExpiryNone || e == ExpiryTargetNative || e == ExpiryExternalLease
}

// Mutation is the complete, non-secret description of one fault mutation.
type Mutation struct {
	Key       MutationKey
	Operation Operation
	Params    map[string]int64
	Expiry    Expiry
	// ExpiresAt is an absolute instant, required iff Expiry != ExpiryNone.
	ExpiresAt time.Time
}

func (m Mutation) Validate() error {
	bad := func(detail string) error {
		return &Error{Kind: ErrorInvalidMutation, Detail: detail}
	}

	if !m.Key.Valid() {
		return bad(fmt.Sprintf("invalid key %q", m.Key))
	}
	if !m.Operation.Valid() {
		return bad(fmt.Sprintf("invalid operation %q", m.Operation))
	}
	if err := ValidateParams(m.Params); err != nil {
		return bad(err.Error())
	}
	if !m.Expiry.Valid() {
		return bad(fmt.Sprintf("invalid expiry %q", m.Expiry))
	}
	if (m.Expiry == ExpiryNone) != m.ExpiresAt.IsZero() {
		return bad("expires_at is required iff expiry is bound")
	}

	return nil
}

// Presence is what the target reports for one mutation key.
type Presence string

const (
	Present Presence = "PRESENT"
	Absent  Presence = "ABSENT"
)

// ClearCause records which mechanism removed a mutation.
type ClearCause string

const (
	ClearedNotApplied   ClearCause = ""
	ClearedByRevert     ClearCause = "REVERT"
	ClearedByTargetTTL  ClearCause = "TARGET_EXPIRY"
	ClearedByLeaseLapse ClearCause = "LEASE_EXPIRY"
)

type Inspection struct {
	Presence  Presence
	Applied   bool // the key has been applied at some point
	AppliedAt time.Time
	ClearedAt time.Time
	Cause     ClearCause
	// TargetIdentity identifies the exact target instance that answered, for
	// targets whose mutation lives inside one process (a runtime
	// intervention in one pod). It is empty for targets whose mutation is
	// durable beyond any one instance, such as a Deployment annotation.
	//
	// A mutation cannot outlive the instance that held it, so an instance
	// that differs from the one the mutation was applied to has no evidence
	// about it: absence there is not removal, and healthy traffic there is
	// not recovery (DB5-010).
	TargetIdentity string
}

type ApplyResult struct {
	Created   bool // false: the key had already been applied
	AppliedAt time.Time
	// TargetIdentity is the instance the mutation landed on, when the target
	// reports one (see Inspection.TargetIdentity).
	TargetIdentity string
	// TargetIdentityKnown distinguishes an intentionally unbound durable
	// mutation (known, empty identity) from a provider that failed to report
	// identity at the mutation boundary.
	TargetIdentityKnown bool
}

type RevertResult struct {
	Removed bool // false: nothing was present to remove
}

// Sample counts target traffic inside a half-open window [From, To).
type Sample struct {
	Exercised int64 // operations that reached the target
	Affected  int64 // of those, operations issued while the mutation was present
	// TargetIdentity is the instance whose counters these are, when the
	// target reports one (see Inspection.TargetIdentity).
	TargetIdentity string
	// TargetReplaced is the control plane's own account of a mutation that
	// replaces its target instance (kubernetes.pod_crash): the instance the
	// mutation landed on was terminated and a new instance (a new UID) took
	// its place inside the window. It is plane evidence, independent of the
	// traffic counts above; providers that cannot report it leave it false.
	TargetReplaced bool
}

// Handle is the narrow provider seam. Every method is safe to call
// repeatedly; Apply and Revert are idempotent by MutationKey.
type Handle interface {
	Ref() Ref
	Kind() Kind
	Apply(ctx context.Context, m Mutation) (ApplyResult, error)
	Inspect(ctx context.Context, key MutationKey) (Inspection, error)
	Revert(ctx context.Context, key MutationKey) (RevertResult, error)
	Sample(ctx context.Context, key MutationKey, from, to time.Time) (Sample, error)
}

// Resolver turns a persisted Ref into a live Handle. A fresh process builds a
// fresh Resolver over its own runtime provider infrastructure.
type Resolver interface {
	Resolve(ctx context.Context, ref Ref) (Handle, error)
}

type ErrorKind string

const (
	ErrorUnknownRef      ErrorKind = "UNKNOWN_REF"
	ErrorInvalidRef      ErrorKind = "INVALID_REF"
	ErrorUnreachable     ErrorKind = "UNREACHABLE"
	ErrorInvalidMutation ErrorKind = "INVALID_MUTATION"
	ErrorKeyConflict     ErrorKind = "KEY_CONFLICT"
)

// Error is the typed provider-seam error. Match a class with errors.Is
// against the Err* sentinels.
type Error struct {
	Kind   ErrorKind
	Ref    Ref
	Detail string
}

var (
	ErrUnknownRef      = &Error{Kind: ErrorUnknownRef}
	ErrInvalidRef      = &Error{Kind: ErrorInvalidRef}
	ErrUnreachable     = &Error{Kind: ErrorUnreachable}
	ErrInvalidMutation = &Error{Kind: ErrorInvalidMutation}
	ErrKeyConflict     = &Error{Kind: ErrorKeyConflict}
)

func (e *Error) Error() string {
	return fmt.Sprintf("provider %s (ref %q): %s", e.Kind, e.Ref, e.Detail)
}

func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}

	return t.Kind == e.Kind
}
