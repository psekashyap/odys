// Package resource holds the ODYS memory budget and the preflight that
// refuses a decode before its allocation when the decoded form could not
// fit. A refusal is RESOURCE_LIMIT: an operational budget, never a verdict
// on the evidence.
package resource

import (
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

// Amplification is the assumed ratio of peak decode memory to encoded
// bytes for BrainView-shaped JSON. G2 measured about 12x on labelled
// synthetic inputs; 16 keeps a margin.
const Amplification = 16

// DefaultBudget is the default memory ceiling of every ODYS process.
const DefaultBudget int64 = 2 << 30

// LargeRealEvidenceBytes is the largest BrainView a non-synthetic export or
// a SEALED_EXPORT server accepts until the streaming canonical verifier
// (G4) bounds memory independently of size.
const LargeRealEvidenceBytes int64 = 64 << 20

var budget atomic.Int64

func init() { budget.Store(DefaultBudget) }

// ErrLimit is wrapped by every preflight refusal.
var ErrLimit = errors.New("RESOURCE_LIMIT")

// Error names the budget that refused an input.
type Error struct {
	Limit      string
	LimitBytes int64
	Observed   int64
	Detail     string
}

func (e *Error) Error() string {
	return fmt.Sprintf("RESOURCE_LIMIT %s: %s (limit %d bytes, needed %d)", e.Limit, e.Detail, e.LimitBytes, e.Observed)
}

// Unwrap makes errors.Is(err, ErrLimit) hold.
func (e *Error) Unwrap() error { return ErrLimit }

// SetBudget sets the process memory ceiling: the Go soft memory limit and
// the decode preflight budget. n <= 0 keeps the default.
func SetBudget(n int64) {
	if n <= 0 {
		n = DefaultBudget
	}
	budget.Store(n)
	debug.SetMemoryLimit(n)
}

// Budget is the current memory ceiling.
func Budget() int64 { return budget.Load() }

// Preflight refuses decoding size encoded bytes when the estimated peak
// (size x Amplification) exceeds the budget.
func Preflight(what string, size int64) error {
	if need := size * Amplification; size < 0 || need/Amplification != size || need > Budget() {
		return &Error{Limit: "max_decode_memory", LimitBytes: Budget(), Observed: need, Detail: what + " is too large to decode within the memory budget"}
	}

	return nil
}

// Account accumulates the estimated decode memory of everything one
// consumer (an export, an opened bundle partition) keeps decoded, so the
// budget bounds the total, not each file separately.
type Account struct {
	mu   sync.Mutex
	used int64
}

// Reserve refuses decoding size more encoded bytes when the account's total
// estimated peak would exceed the budget; otherwise it records them.
func (a *Account) Reserve(what string, size int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	need := size * Amplification
	if size < 0 || need/Amplification != size || a.used+need > Budget() || a.used+need < a.used {
		return &Error{Limit: "max_decode_memory", LimitBytes: Budget(), Observed: a.used + need,
			Detail: what + " would bring the decoded total beyond the memory budget"}
	}
	a.used += need

	return nil
}

// Remaining is the budget not yet reserved.
func (a *Account) Remaining() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()

	return max(0, Budget()-a.used)
}

// WithPreflightBudget sets only the decode preflight budget (not the Go
// memory limit) and returns a function restoring the previous value. It
// exists for tests that exercise refusals without starving the process.
func WithPreflightBudget(n int64) (restore func()) {
	old := budget.Swap(n)

	return func() { budget.Store(old) }
}

// ReserveBytes records n bytes of estimated memory (no amplification),
// refusing when the account's total would exceed the budget. Callers that
// drop what they decoded give it back with Release.
func (a *Account) ReserveBytes(what string, n int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if n < 0 || a.used+n > Budget() || a.used+n < a.used {
		return &Error{Limit: "max_decode_memory", LimitBytes: Budget(), Observed: a.used + n,
			Detail: what + " would bring the decoded total beyond the memory budget"}
	}
	a.used += n

	return nil
}

// Release returns n bytes reserved earlier.
func (a *Account) Release(n int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.used = max(0, a.used-n)
}

// Used is the memory currently reserved.
func (a *Account) Used() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.used
}
