// Package releasegate is the release gate both ODYS servers put outermost
// in release mode: it admits a request and authorizes every response
// emission only while a verified release authority is valid, re-verifies
// that authority on SIGHUP and on a timer, and refuses for good after an
// integrity failure. It knows neither server's role: the caller supplies
// the verification (LoadFunc), the clock and the logging. It imports no
// evaluator or Brain plane code (pinned by internal/boundary_test.go).
package releasegate

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
)

// Provisional engineering values (decision D-4 pending). The refresh
// interval is NOT an approved production revocation SLA: revocation and
// pin changes are discovered only when the authority is re-verified, on
// SIGHUP immediately and otherwise at most ProvisionalRefreshInterval plus
// one reload later. Cryptographic expiry needs no reload: it is checked
// continuously. A verification is honoured for at most MaxAge (two refresh
// intervals plus the reload timeout): if refreshes stop succeeding or stop
// running at all, serving stops.
const (
	ProvisionalRefreshInterval = 60 * time.Second
	ProvisionalReloadTimeout   = 10 * time.Second
)

// MaxAge is how long one successful verification is honoured.
func MaxAge(interval time.Duration) time.Duration { return 2*interval + ProvisionalReloadTimeout }

// ErrNotValid is returned by a reload that left the server refusing.
var ErrNotValid = errors.New("releasegate: release authority is not valid; serving refused")

// Grant is what one successful verification authorizes.
type Grant struct {
	Deadline   time.Time // earliest of release, signing key and keyset expiry
	ReleaseSeq uint64
	KeysetSeq  uint64
	ReleaseID  string
}

// LoadFunc re-verifies the authority at the effective time now and returns
// what it grants, or the refusal.
type LoadFunc func(now time.Time) (Grant, error)

// authState is the serving authority. ok false refuses everything.
type authState struct {
	ok           bool
	deadline     time.Time     // end of validity, in effective time
	monoDeadline time.Duration // the same end, or the verification's maximum age if sooner, on the monotonic clock
	gen          uint64
	reason       string
}

// clockAnchor ties an effective wall-clock reading to the monotonic
// instant it was taken at. Effective time is the later of the current wall
// clock and the anchor advanced by the monotonic time elapsed since it was
// set, so it keeps moving with the monotonic clock while the wall clock is
// frozen or set back, and a forward step of the wall clock is kept.
type clockAnchor struct {
	wall time.Time
	mono time.Duration
}

// at projects the anchor to the monotonic instant mono. A reading older
// than the anchor (a racing goroutine) projects to the anchor itself,
// never behind it.
func (a *clockAnchor) at(mono time.Duration) time.Time {
	return a.wall.Add(max(0, mono-a.mono))
}

// Clock returns the wall-clock time (no monotonic reading) and the
// monotonic time since process start.
type Clock func() (time.Time, time.Duration)

var processStart = time.Now()

// SystemClock is the process's own clocks.
func SystemClock() (time.Time, time.Duration) {
	now := time.Now()

	return now.Round(0), now.Sub(processStart)
}

// Gate admits requests and authorizes every response emission only while
// the release authority is valid. It is the outermost handler.
//
// Invariants:
//   - a request is admitted only while the authority is valid; otherwise it
//     gets a constant 503 release_not_valid and reaches no handler;
//   - every WriteHeader, Write and Flush is authorized by a validity check
//     made under rw (read side); invalidation (a failed or timed-out
//     reload, Fail) takes rw's write side, so when it completes no
//     authorized emission is in progress and none is authorized afterwards.
//     Bytes handed to net/http before that, buffered or transmitted, are
//     outside the gate's control;
//   - a response not yet started is replaced by the 503; one already
//     started is aborted (http.ErrAbortHandler: the connection is closed,
//     the status is never rewritten);
//   - validity is effective time before the deadline. Effective time never
//     moves backwards and advances with the monotonic clock even while the
//     wall clock is frozen or set back (clockAnchor); a forward step of
//     the wall clock advances it and a later rollback cannot undo that. An
//     observed expiry is therefore never revalidated, a rollback before
//     expiry never extends the authority, and repeated successful reloads
//     of the same authority never carry it past its deadline. The monotonic
//     deadline is kept as an independent second check;
//   - a verification is honoured for at most MaxAge on the monotonic
//     clock, so serving stops if re-verification stops succeeding;
//   - reloads are serialized; a result arriving after its deadline is
//     discarded; release and keyset sequences never go below the highest
//     this process accepted, and a different release at the sequence
//     already accepted is refused; an integrity failure is terminal.
//
// All of this is in-process: the anchor and the high-water marks are lost
// on restart, where the deployment's clock_floor is the only persistent
// lower bound on time.
type Gate struct {
	rw     sync.RWMutex
	state  atomic.Pointer[authState]
	failed atomic.Bool
	anchor atomic.Pointer[clockAnchor]
	clock  Clock

	mu      sync.Mutex // serializes reloads
	gen     uint64
	relSeq  uint64
	ksSeq   uint64
	relID   string // the release accepted at relSeq
	loading atomic.Bool
	load    LoadFunc
	timeout time.Duration
	maxAge  time.Duration
	logf    func(format string, args ...any)
}

// New makes a refusing gate; Reload grants it. load is run by every
// verification, clock supplies the time, maxAge bounds how long one
// verification is honoured (MaxAge), logf (optional) receives one line per
// grant or refusal.
func New(load LoadFunc, clock Clock, maxAge time.Duration, logf func(string, ...any)) *Gate {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	g := &Gate{load: load, clock: clock, timeout: ProvisionalReloadTimeout, maxAge: maxAge, logf: logf}
	g.state.Store(&authState{reason: "not_loaded"})

	return g
}

// Now returns the effective time and the monotonic reading. Effective time
// is the later of the wall clock and the anchor projected by elapsed
// monotonic time; a wall-clock reading ahead of that projection becomes
// the new anchor, so effective time never moves backwards and never stops
// while the monotonic clock runs.
func (g *Gate) Now() (time.Time, time.Duration) {
	wall, mono := g.clock()
	wall = wall.UTC()
	for {
		a := g.anchor.Load()
		if a != nil {
			if proj := a.at(mono); !wall.After(proj) {
				return proj, mono
			}
			// the anchor never moves to an older monotonic instant
			mono = max(mono, a.mono)
		}
		if g.anchor.CompareAndSwap(a, &clockAnchor{wall: wall, mono: mono}) {
			return wall, mono
		}
	}
}

// Valid reports whether the authority allows serving now.
func (g *Gate) Valid() bool {
	if g.failed.Load() {
		return false
	}
	s := g.state.Load()
	if !s.ok {
		return false
	}
	eff, mono := g.Now()

	return eff.Before(s.deadline) && mono < s.monoDeadline
}

// Deadline is the current authority's end of validity (zero when refusing).
func (g *Gate) Deadline() time.Time {
	if s := g.state.Load(); s.ok && !g.failed.Load() {
		return s.deadline
	}

	return time.Time{}
}

// Reload re-verifies the authority (bounded by the reload timeout) and
// atomically replaces the state: success grants, any failure refuses.
func (g *Gate) Reload() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failed.Load() {
		return ErrNotValid
	}
	g.gen++
	gen := g.gen
	if !g.loading.CompareAndSwap(false, true) {
		g.invalidate(gen, "previous_reload_unfinished")
		return ErrNotValid
	}
	eff, mono := g.Now()
	type result struct {
		gr  Grant
		err error
	}
	ch := make(chan result, 1)
	load := g.load
	go func() {
		gr, err := load(eff)
		// the verification is over before its result is delivered, so a
		// reload that follows a delivered result never sees it as running
		g.loading.Store(false)
		ch <- result{gr, err}
	}()
	timer := time.NewTimer(g.timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			g.invalidate(gen, r.err.Error())
			return errors.Join(ErrNotValid, r.err)
		}
		if r.gr.ReleaseSeq < g.relSeq || r.gr.KeysetSeq < g.ksSeq {
			g.invalidate(gen, "sequence below the highest accepted by this process")
			return ErrNotValid
		}
		if r.gr.ReleaseSeq == g.relSeq && g.relID != "" && r.gr.ReleaseID != g.relID {
			g.invalidate(gen, "a different release at the sequence already accepted by this process")
			return ErrNotValid
		}
		// a verification is made at the effective time, so an authority
		// whose deadline it has reached is expired, however the wall clock
		// reads: it is never granted, and never revived
		if !eff.Before(r.gr.Deadline) {
			g.invalidate(gen, "authority expired at "+r.gr.Deadline.Format(time.RFC3339))
			return ErrNotValid
		}
		g.relSeq, g.ksSeq, g.relID = r.gr.ReleaseSeq, r.gr.KeysetSeq, r.gr.ReleaseID
		g.state.Store(&authState{ok: true, deadline: r.gr.Deadline, monoDeadline: mono + min(r.gr.Deadline.Sub(eff), g.maxAge), gen: gen})
		g.logf("releasegate: release %s (sequence %d) verified; valid until %s", r.gr.ReleaseID, r.gr.ReleaseSeq, r.gr.Deadline.Format(time.RFC3339))

		return nil
	case <-timer.C:
		// the late result, if any, goes to the abandoned channel
		g.invalidate(gen, "reload did not finish within its deadline")
		return ErrNotValid
	}
}

// invalidate refuses serving. It waits for authorized emissions in
// progress; new ones cannot be authorized once it has begun.
func (g *Gate) invalidate(gen uint64, reason string) {
	g.rw.Lock()
	g.state.Store(&authState{gen: gen, reason: reason})
	g.rw.Unlock()
	g.logf("releasegate: serving refused: %s", reason)
}

// Fail refuses serving for the rest of the process's life (an integrity
// failure). No reload can undo it.
func (g *Gate) Fail(err error) {
	g.failed.Store(true)
	g.invalidate(0, "integrity failure: "+err.Error())
}

// Run re-verifies on every SIGHUP and every interval until ctx ends. Both
// triggers are handled here, one at a time.
func (g *Gate) Run(ctx context.Context, interval time.Duration, hup <-chan os.Signal) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-hup:
		}
		_ = g.Reload()
	}
}

// Wrap puts h behind the gate.
func (g *Gate) Wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.Valid() {
			writeRefusal(w)
			return
		}
		gw := &guardWriter{w: w, g: g}
		h.ServeHTTP(gw, r)
		if !gw.started && !gw.refused {
			gw.WriteHeader(http.StatusOK)
		}
	})
}

// writeRefusal replaces whatever the handler prepared with the constant
// refusal.
func writeRefusal(w http.ResponseWriter) {
	hd := w.Header()
	for k := range hd {
		delete(hd, k)
	}
	httpx.SecurityHeaders(hd)
	hd.Set("Cache-Control", "no-store")
	envelope.WriteError(w, http.StatusServiceUnavailable, "release_not_valid")
}

// guardWriter is the only ResponseWriter handlers see. It deliberately has
// no Unwrap, ReadFrom, Hijack or Push: every byte goes through Write.
type guardWriter struct {
	w       http.ResponseWriter
	g       *Gate
	started bool // something reached the underlying writer
	refused bool // the refusal was sent instead
}

func (gw *guardWriter) Header() http.Header { return gw.w.Header() }

// emit runs f if the authority is valid; otherwise it refuses: the
// refusal replaces a response not yet started, and one already started is
// aborted.
func (gw *guardWriter) emit(f func()) bool {
	if gw.authorized(f) {
		return true
	}
	if gw.started {
		// headers or bytes already left: abort, never rewrite the status
		panic(http.ErrAbortHandler)
	}
	gw.refused = true
	writeRefusal(gw.w)

	return false
}

// authorized checks validity and runs f holding the read side of rw, so an
// invalidation waits for f and no f starts once an invalidation has begun.
func (gw *guardWriter) authorized(f func()) bool {
	gw.g.rw.RLock()
	defer gw.g.rw.RUnlock()
	if !gw.g.Valid() {
		return false
	}
	gw.started = true
	f()

	return true
}

func (gw *guardWriter) WriteHeader(code int) {
	if gw.refused {
		return
	}
	gw.emit(func() { gw.w.WriteHeader(code) })
}

func (gw *guardWriter) Write(b []byte) (int, error) {
	if gw.refused {
		return len(b), nil
	}
	var n int
	var err error
	if !gw.emit(func() { n, err = gw.w.Write(b) }) {
		return len(b), nil
	}

	return n, err
}

func (gw *guardWriter) Flush() {
	if gw.refused {
		return
	}
	f, ok := gw.w.(http.Flusher)
	if !ok {
		return
	}
	gw.emit(f.Flush)
}
