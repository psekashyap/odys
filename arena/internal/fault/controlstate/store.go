package controlstate

import (
	"context"
	"errors"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/episode"
)

// Store is the control-state durability seam.
//
// Contract every implementation must honour:
//
//   - Durability: Create and CompareAndSwap return only after the record is
//     durable. A record they return is exactly what a fresh process reading
//     the store will see.
//   - Isolation: records are independent per Key. A write to one fault never
//     reads, blocks on, or changes another fault's record.
//   - Compare-and-swap: every write names the version it read. A write
//     against a stale version fails with ErrVersionConflict and changes
//     nothing. The store, not the caller, assigns the new version.
//   - Journal discipline: records are created in PLANNED or PREPARED (before
//     any mutation), change state only along the frozen per-fault edges, never
//     change their identity or deadlines, and are immutable once terminal.
//   - Plain data: records round-trip through a byte encoding; nothing
//     process-local (timers, handles, clients) survives.
//
// This package provides the interface and a fake. The durable local
// filesystem implementation belongs to CP6.
type Store interface {
	Create(ctx context.Context, rec Record) (Record, error)
	Get(ctx context.Context, key Key) (Record, error)
	CompareAndSwap(ctx context.Context, next Record) (Record, error)
	List(ctx context.Context) ([]Record, error)
}

// Owner is an optional Store capability: exclusive live-controller authority
// over one journal. It is not part of Store, so the frozen interface and
// every store without it (the in-memory Fake, which models one process) are
// unchanged. A durable journal that offers it refuses every operation without
// a held Ownership, so a second live controller cannot read, settle or act on
// a record it does not own.
type Owner interface {
	AcquireOwnership() (Ownership, error)
}

// Ownership is held authority over one journal. Release is idempotent; the
// authority also ends when the owning process exits.
type Ownership interface {
	Release() error
}

// Unwrapper lets a decorating Store expose the store it wraps, so ownership
// is discoverable through decorators.
type Unwrapper interface {
	Unwrap() Store
}

// OwnerOf finds the ownership capability of s or of a store it wraps.
func OwnerOf(s Store) (Owner, bool) {
	for s != nil {
		if o, ok := s.(Owner); ok {
			return o, true
		}
		u, ok := s.(Unwrapper)
		if !ok {
			return nil, false
		}
		s = u.Unwrap()
	}

	return nil, false
}

// createStates are the only states a record may be journaled in: before any
// mutation can have touched the target.
var createStates = map[episode.FaultState]bool{
	episode.FaultPlanned:  true,
	episode.FaultPrepared: true,
}

// CheckCreate enforces the journal discipline for a new record.
func CheckCreate(rec Record) error {
	if rec.Version != 0 {
		return &Error{Kind: ErrorInvalidRecord, Key: rec.Key(), Detail: "new record must carry version 0"}
	}
	if !createStates[rec.State] {
		return &Error{Kind: ErrorIllegalTransition, Key: rec.Key(), Detail: fmt.Sprintf("record created in %s", rec.State)}
	}

	return rec.Validate()
}

// CheckSwap enforces the journal discipline for replacing cur with next.
// Callers hold whatever isolation the implementation uses for cur's key.
func CheckSwap(cur, next Record) error {
	key := next.Key()

	if next.Version != cur.Version {
		return &Error{Kind: ErrorVersionConflict, Key: key, Expected: next.Version, Actual: cur.Version}
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if cur.State.Terminal() {
		return &Error{Kind: ErrorIllegalTransition, Key: key, Detail: fmt.Sprintf("record is terminal in %s", cur.State)}
	}
	if next.State != cur.State && !episode.FaultTransitionAllowed(cur.State, next.State) {
		return &Error{Kind: ErrorIllegalTransition, Key: key, Detail: fmt.Sprintf("%s -> %s", cur.State, next.State)}
	}
	if !sameIdentity(cur, next) {
		return &Error{Kind: ErrorImmutableField, Key: key, Detail: "identity, provider, recovery mode or deadlines changed"}
	}
	if next.LastProgressAt.Before(cur.LastProgressAt) {
		return &Error{Kind: ErrorInvalidRecord, Key: key, Detail: "last_progress_at moved backwards"}
	}

	return nil
}

func sameIdentity(a, b Record) bool {
	if a.IdempotencyKey != b.IdempotencyKey ||
		a.WorldOwnerID != b.WorldOwnerID ||
		a.ProviderKind != b.ProviderKind ||
		a.ProviderRef != b.ProviderRef ||
		a.RecoveryMode != b.RecoveryMode ||
		a.RecoveryIntent != b.RecoveryIntent ||
		!a.Deadline.Equal(b.Deadline) ||
		!a.RecoveryDeadline.Equal(b.RecoveryDeadline) ||
		len(a.Params) != len(b.Params) {
		return false
	}
	for k, v := range a.Params {
		if bv, ok := b.Params[k]; !ok || bv != v {
			return false
		}
	}

	return true
}

type ErrorKind string

const (
	ErrorNotFound          ErrorKind = "NOT_FOUND"
	ErrorAlreadyExists     ErrorKind = "ALREADY_EXISTS"
	ErrorVersionConflict   ErrorKind = "VERSION_CONFLICT"
	ErrorInvalidRecord     ErrorKind = "INVALID_RECORD"
	ErrorIllegalTransition ErrorKind = "ILLEGAL_TRANSITION"
	ErrorImmutableField    ErrorKind = "IMMUTABLE_FIELD"
	// ErrorJournalOwned: another live controller authority holds the journal.
	ErrorJournalOwned ErrorKind = "JOURNAL_OWNED"
	// ErrorNotOwner: the operation was attempted without journal ownership.
	ErrorNotOwner ErrorKind = "NOT_OWNER"
)

// Error is the typed control-state error. Match a class with errors.Is
// against the Err* sentinels.
type Error struct {
	Kind     ErrorKind
	Key      Key
	Expected uint64 // VERSION_CONFLICT: version the writer read
	Actual   uint64 // VERSION_CONFLICT: version currently stored
	Detail   string
}

var (
	ErrNotFound          = &Error{Kind: ErrorNotFound}
	ErrAlreadyExists     = &Error{Kind: ErrorAlreadyExists}
	ErrVersionConflict   = &Error{Kind: ErrorVersionConflict}
	ErrInvalidRecord     = &Error{Kind: ErrorInvalidRecord}
	ErrIllegalTransition = &Error{Kind: ErrorIllegalTransition}
	ErrImmutableField    = &Error{Kind: ErrorImmutableField}
	ErrJournalOwned      = &Error{Kind: ErrorJournalOwned}
	ErrNotOwner          = &Error{Kind: ErrorNotOwner}
)

func (e *Error) Error() string {
	if e.Kind == ErrorVersionConflict {
		return fmt.Sprintf("control state %s %s: wrote against version %d, stored %d", e.Kind, e.Key, e.Expected, e.Actual)
	}

	return fmt.Sprintf("control state %s %s: %s", e.Kind, e.Key, e.Detail)
}

func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}

	return t.Kind == e.Kind
}
