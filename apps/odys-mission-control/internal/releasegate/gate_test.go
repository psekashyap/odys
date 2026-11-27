package releasegate

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is a wall clock and a monotonic clock a test moves
// independently (a wall clock can be set back; the monotonic one cannot).
type fakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{wall: t} }

func (c *fakeClock) read() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.wall, c.mono
}

// advance moves both clocks forward.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.wall, c.mono = c.wall.Add(d), c.mono+d
	c.mu.Unlock()
}

// setWall moves the wall clock only (an administrator or NTP step).
func (c *fakeClock) setWall(t time.Time) {
	c.mu.Lock()
	c.wall = t
	c.mu.Unlock()
}

var t0 = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func okGrant(deadline time.Time, seq uint64) func(time.Time) (Grant, error) {
	return func(time.Time) (Grant, error) {
		return Grant{Deadline: deadline, ReleaseSeq: seq, KeysetSeq: 1, ReleaseID: "rel-test-0001"}, nil
	}
}

func failLoad(time.Time) (Grant, error) { return Grant{}, errors.New("revoked") }

// grantedGate is a gate granted until t0+10m on a fake clock at t0.
func grantedGate(t *testing.T) (*Gate, *fakeClock) {
	t.Helper()
	c := newFakeClock(t0)
	g := New(okGrant(t0.Add(10*time.Minute), 7), c.read, time.Hour, t.Logf)
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("grant: %v", err)
	}

	return g, c
}

func TestGateExpiry(t *testing.T) {
	g, c := grantedGate(t)
	c.advance(10*time.Minute - time.Second)
	if !g.Valid() {
		t.Fatal("invalid before the deadline")
	}
	c.advance(time.Second)
	if g.Valid() {
		t.Fatal("valid at the deadline")
	}
}

// Once expiry is observed, setting the wall clock back never reactivates
// the same authority, and re-verification sees the observed time.
func TestGateObservedExpirySurvivesClockRollback(t *testing.T) {
	g, c := grantedGate(t)
	c.advance(11 * time.Minute)
	if g.Valid() {
		t.Fatal("valid after the deadline")
	}
	c.setWall(t0)
	if g.Valid() {
		t.Fatal("wall-clock rollback reactivated an expired authority")
	}
	var seen time.Time
	g.load = func(now time.Time) (Grant, error) {
		seen = now
		return Grant{Deadline: t0.Add(10 * time.Minute), ReleaseSeq: 7, KeysetSeq: 1, ReleaseID: "rel-test-0001"}, nil
	}
	_ = g.Reload()
	if !seen.Equal(t0.Add(11 * time.Minute)) {
		t.Fatalf("reload verified at %s, want the observed high-water mark %s", seen, t0.Add(11*time.Minute))
	}
	if g.Valid() {
		t.Fatal("reload with a rolled-back clock reactivated the expired authority")
	}
}

// A clock set back before expiry is observed does not extend validity:
// the monotonic deadline still ends it on time.
func TestGateUnobservedRollbackStillExpires(t *testing.T) {
	g, c := grantedGate(t)
	c.setWall(t0.Add(-time.Hour))
	c.advance(10 * time.Minute) // wall t0-50m, monotonic +10m
	if g.Valid() {
		t.Fatal("a wall clock set back an hour extended the authority past its monotonic deadline")
	}
}

// A verification is honoured for at most its maximum age: when refreshes
// stop (or stop succeeding), serving stops before the cryptographic
// deadline; the next successful verification restores it.
func TestGateStaleVerificationRefuses(t *testing.T) {
	c := newFakeClock(t0)
	g := New(okGrant(t0.Add(24*time.Hour), 7), c.read, 2*time.Minute, t.Logf)
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	c.advance(2*time.Minute - time.Second)
	if !g.Valid() {
		t.Fatal("invalid within the maximum age")
	}
	c.advance(time.Second)
	if g.Valid() {
		t.Fatal("a verification older than its maximum age is still honoured")
	}
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("re-verification did not restore serving: %v", err)
	}
	if want := 2*refreshMinimum + ProvisionalReloadTimeout; MaxAge(refreshMinimum) != want {
		t.Fatalf("MaxAge(%s) = %s, want %s", refreshMinimum, MaxAge(refreshMinimum), want)
	}
}

const refreshMinimum = ProvisionalRefreshInterval

func TestGateFailedReloadRefuses(t *testing.T) {
	g, _ := grantedGate(t)
	g.load = failLoad
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("failed reload: err %v, valid %v", err, g.Valid())
	}
	g.load = okGrant(t0.Add(10*time.Minute), 7)
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("valid reload after a failure: %v", err)
	}
}

// Sequences never go below the highest this process accepted.
func TestGateSequenceHighWaterMarks(t *testing.T) {
	g, _ := grantedGate(t)
	g.load = okGrant(t0.Add(10*time.Minute), 8)
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	g.load = okGrant(t0.Add(10*time.Minute), 7)
	if err := g.Reload(); err == nil || g.Valid() {
		t.Fatal("an older release sequence was accepted after a newer one")
	}
	g.load = func(time.Time) (Grant, error) {
		return Grant{Deadline: t0.Add(10 * time.Minute), ReleaseSeq: 8, KeysetSeq: 0, ReleaseID: "rel-test-0001"}, nil
	}
	if err := g.Reload(); err == nil || g.Valid() {
		t.Fatal("an older keyset sequence was accepted")
	}
	g.load = okGrant(t0.Add(10*time.Minute), 8)
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("the accepted sequence again: %v", err)
	}
}

// An integrity failure is terminal: no later reload restores serving.
func TestGateFailIsTerminal(t *testing.T) {
	g, _ := grantedGate(t)
	g.Fail(errors.New("chunk changed after open"))
	if g.Valid() {
		t.Fatal("valid after Fail")
	}
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("reload after Fail: %v, valid %v", err, g.Valid())
	}
}

// A reload that does not finish within its deadline refuses; its late
// success is discarded; while it is still running no other reload starts
// a second one, and once it has ended a reload can succeed again.
func TestGateBoundedReload(t *testing.T) {
	g, _ := grantedGate(t)
	release := make(chan struct{})
	g.timeout = 50 * time.Millisecond
	g.load = func(time.Time) (Grant, error) {
		<-release
		return Grant{Deadline: t0.Add(10 * time.Minute), ReleaseSeq: 7, KeysetSeq: 1, ReleaseID: "rel-test-0001"}, nil
	}
	start := time.Now()
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("timed-out reload: %v, valid %v", err, g.Valid())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("reload took %s, not bounded by its timeout", d)
	}
	var calls atomic.Int32
	g.load = func(time.Time) (Grant, error) {
		calls.Add(1)
		return Grant{Deadline: t0.Add(10 * time.Minute), ReleaseSeq: 7, KeysetSeq: 1, ReleaseID: "rel-test-0001"}, nil
	}
	if err := g.Reload(); err == nil || g.Valid() || calls.Load() != 0 {
		t.Fatalf("a reload ran beside an unfinished one: %v, calls %d", err, calls.Load())
	}
	close(release) // the late success arrives: it must not apply
	for g.loading.Load() {
		time.Sleep(time.Millisecond)
	}
	if g.Valid() {
		t.Fatal("a late result of a timed-out reload revalidated the authority")
	}
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("reload after the stuck one ended: %v", err)
	}
}

// Concurrent reloads (SIGHUP and the timer, or many signals) never
// overlap, and the state is always the result of the last reload to
// finish: a failure is never undone by an earlier, stale success.
func TestGateConcurrentReloadsSerialized(t *testing.T) {
	g, _ := grantedGate(t)
	g.logf = func(string, ...any) {}
	var running, maxRunning atomic.Int32
	g.load = func(now time.Time) (Grant, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for {
			m := maxRunning.Load()
			if n <= m || maxRunning.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		if time.Now().UnixNano()%2 == 0 {
			return Grant{}, errors.New("revoked")
		}
		return Grant{Deadline: t0.Add(10 * time.Minute), ReleaseSeq: 7, KeysetSeq: 1, ReleaseID: "rel-test-0001"}, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = g.Reload()
		}()
	}
	wg.Wait()
	if maxRunning.Load() != 1 {
		t.Fatalf("%d verifications ran at once", maxRunning.Load())
	}
	// whatever came before, the state is the outcome of the last reload
	g.load = failLoad
	_ = g.Reload()
	if g.Valid() {
		t.Fatal("valid after the last reload failed")
	}
	g.load = okGrant(t0.Add(10*time.Minute), 7)
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("invalid after the last reload succeeded: %v", err)
	}
}

// ---- C1: every response emission is gated ----

// stagedServer serves h behind g. The handler signals each stage and waits
// for the test before going on.
func stagedServer(t *testing.T, g *Gate, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(g.Wrap(h))
	t.Cleanup(srv.Close)

	return srv
}

func TestGateRefusesBeforeResponse(t *testing.T) {
	g, c := grantedGate(t)
	var called atomic.Bool
	srv := stagedServer(t, g, func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.Header().Set("X-App", "1")
		_, _ = w.Write([]byte("chunk:app"))
	})
	c.advance(time.Hour)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 || !strings.Contains(string(b), "release_not_valid") || called.Load() ||
		resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-App") != "" {
		t.Fatalf("expired before the response: %d %q called=%v", resp.StatusCode, b, called.Load())
	}
}

// A response not yet started when the authority lapses is replaced by the
// constant refusal, headers the handler set included.
func TestGateRefusesUnstartedResponse(t *testing.T) {
	g, c := grantedGate(t)
	srv := stagedServer(t, g, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-App", "1")
		c.advance(time.Hour) // expires while the handler works
		_, _ = w.Write([]byte("chunk:app"))
		_, _ = w.Write([]byte("chunk:more"))
	})
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 || strings.Contains(string(b), "chunk:") || resp.Header.Get("X-App") != "" {
		t.Fatalf("unstarted response: %d %q", resp.StatusCode, b)
	}
}

// stagedStream writes headers, then part 1, then waits for the test to
// lapse the authority, then tries part 2. The client must see the headers
// and part 1, then a broken connection, and never part 2.
func stagedStream(t *testing.T, lapse func(*Gate, *fakeClock), headersOnly bool) {
	t.Helper()
	g, c := grantedGate(t)
	sent, lapsed := make(chan struct{}), make(chan struct{})
	srv := stagedServer(t, g, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if !headersOnly {
			_, _ = w.Write([]byte("chunk:part1;"))
		}
		w.(http.Flusher).Flush()
		close(sent)
		<-lapsed
		// larger than net/http's response and connection buffers (2 KiB
		// and 4 KiB), so an unchecked Write would reach the wire by itself,
		// before the (checked) Flush: the test fails if only Flush is gated
		_, _ = w.Write([]byte(strings.Repeat("chunk:part2;", 1024)))
		w.(http.Flusher).Flush()
	})
	go func() {
		<-sent
		lapse(g, c)
		close(lapsed)
	}()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status rewritten to %d after the response started", resp.StatusCode)
	}
	b, err := io.ReadAll(bufio.NewReader(resp.Body))
	if err == nil {
		t.Fatalf("connection completed normally after the authority lapsed; body %q", b)
	}
	want := "chunk:part1;"
	if headersOnly {
		want = ""
	}
	if string(b) != want || strings.Contains(string(b), "part2") {
		t.Fatalf("body %q, want %q and nothing after the lapse", b, want)
	}
}

func TestGateExpiryBetweenHeadersAndBody(t *testing.T) {
	stagedStream(t, func(_ *Gate, c *fakeClock) { c.advance(time.Hour) }, true)
}

func TestGateExpiryBetweenWrites(t *testing.T) {
	stagedStream(t, func(_ *Gate, c *fakeClock) { c.advance(time.Hour) }, false)
}

func TestGateInvalidationDuringInFlightRequest(t *testing.T) {
	stagedStream(t, func(g *Gate, _ *fakeClock) {
		g.load = failLoad
		_ = g.Reload()
	}, false)
}

func TestGateIntegrityFailureDuringInFlightRequest(t *testing.T) {
	stagedStream(t, func(g *Gate, _ *fakeClock) { g.Fail(errors.New("integrity")) }, false)
}

// A Flush after the authority lapsed transmits nothing: content written
// (but still buffered) before the lapse is not pushed out by it.
func TestGateFlushAfterLapse(t *testing.T) {
	g, c := grantedGate(t)
	written, lapsed := make(chan struct{}), make(chan struct{})
	srv := stagedServer(t, g, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("chunk:buffered;"))
		close(written)
		<-lapsed
		w.(http.Flusher).Flush()
		time.Sleep(50 * time.Millisecond)
	})
	go func() {
		<-written
		c.advance(time.Hour)
		close(lapsed)
	}()
	resp, err := http.Get(srv.URL)
	if err != nil {
		return // aborted before anything was sent
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(b), "chunk:") {
		t.Fatalf("a Flush after the lapse transmitted %q", b)
	}
}

// A handler that writes nothing still passes its implicit header write
// through the gate.
func TestGateImplicitWriteIsChecked(t *testing.T) {
	g, c := grantedGate(t)
	srv := stagedServer(t, g, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-App", "1")
		c.advance(time.Hour)
	})
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || resp.Header.Get("X-App") != "" {
		t.Fatalf("implicit response: %d", resp.StatusCode)
	}
}

// The writer offers no path around Write: no Unwrap, ReadFrom, Hijack or
// Push, so http.ResponseController and io.Copy cannot reach the
// connection.
func TestGuardWriterHasNoBypass(t *testing.T) {
	var w any = &guardWriter{}
	if _, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
		t.Error("guardWriter unwraps")
	}
	if _, ok := w.(io.ReaderFrom); ok {
		t.Error("guardWriter implements io.ReaderFrom")
	}
	if _, ok := w.(http.Hijacker); ok {
		t.Error("guardWriter implements http.Hijacker")
	}
	if _, ok := w.(http.Pusher); ok {
		t.Error("guardWriter implements http.Pusher")
	}
	g, _ := grantedGate(t)
	srv := stagedServer(t, g, func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).EnableFullDuplex(); !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("ResponseController reached the connection: %v", err)
		}
		if _, _, err := http.NewResponseController(w).Hijack(); !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("hijack through ResponseController: %v", err)
		}
	})
	resp, err := http.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
	}
}

// Concurrent emission and reloads (run under -race in the gate): many
// handlers stream sequence-tagged chunks while reloads alternate failure
// and success. A recorder between the gate and the connection sees every
// application emission and asserts none happens while the authority is
// known invalid: after a failed reload returns and before the next grant
// begins.
func TestGateConcurrentReloadAndEmission(t *testing.T) {
	g, _ := grantedGate(t)
	g.logf = func(string, ...any) {}
	const (
		invalid = iota + 1
		granting
	)
	var phase atomic.Int32
	phase.Store(granting)
	var violations, emitted atomic.Int64
	app := func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < 200; i++ {
			if _, err := fmt.Fprintf(w, "chunk:%d;", i); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}
	rec := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(&recorder{ResponseWriter: w, check: func(app bool) {
				if app {
					emitted.Add(1)
					if phase.Load() == invalid {
						violations.Add(1)
					}
				}
			}}, r)
		})
	}
	srv := httptest.NewServer(rec(g.Wrap(http.HandlerFunc(app))))
	defer srv.Close()
	stop := make(chan struct{})
	var tg sync.WaitGroup
	tg.Add(1)
	go func() {
		defer tg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			g.load = failLoad
			_ = g.Reload()
			phase.Store(invalid)
			time.Sleep(200 * time.Microsecond)
			phase.Store(granting)
			g.load = okGrant(t0.Add(10*time.Minute), 7)
			_ = g.Reload()
			time.Sleep(200 * time.Microsecond)
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				resp, err := http.Get(srv.URL)
				if err != nil {
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	close(stop)
	tg.Wait()
	if violations.Load() != 0 {
		t.Fatalf("%d application emissions while the authority was invalid", violations.Load())
	}
	if emitted.Load() == 0 {
		t.Fatal("nothing was emitted: the test exercised nothing")
	}
	t.Logf("%d application emissions checked", emitted.Load())
}

// recorder sees what the gate passes to the connection. Application
// content is the handler's "chunk:" writes and any non-503 status.
type recorder struct {
	http.ResponseWriter
	check func(app bool)
}

func (r *recorder) WriteHeader(code int) {
	r.check(code != http.StatusServiceUnavailable)
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.check(strings.HasPrefix(string(b), "chunk:"))
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Flush() { r.ResponseWriter.(http.Flusher).Flush() }

// ---- M-1: effective time advances with the monotonic clock ----

// reloadEveryMinute runs a successful reload each minute of monotonic time
// with the wall clock held at hold, and returns the number of minutes until
// the gate refused.
func reloadEveryMinute(t *testing.T, g *Gate, c *fakeClock, hold time.Time, minutes int) int {
	t.Helper()
	for i := 1; i <= minutes; i++ {
		c.advance(time.Minute)
		c.setWall(hold)
		if err := g.Reload(); err != nil || !g.Valid() {
			return i
		}
	}

	return minutes + 1
}

// M1-T1: with the wall clock frozen and successful reloads every minute,
// a 10-minute authority still ends after 10 minutes of monotonic time,
// and reloading the expired authority does not restore serving.
func TestGateFrozenWallClockAcrossReloads(t *testing.T) {
	c := newFakeClock(t0)
	g := New(okGrant(t0.Add(10*time.Minute), 7), c.read, MaxAge(time.Minute), t.Logf)
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	if n := reloadEveryMinute(t, g, c, t0, 30); n != 10 {
		t.Fatalf("serving stopped after %d minutes of monotonic time under a frozen wall clock, want 10", n)
	}
	if _, mono := c.read(); mono < 10*time.Minute {
		t.Fatalf("clock did not advance: %s", mono)
	}
	for i := 0; i < 3; i++ {
		c.advance(time.Minute)
		c.setWall(t0)
		if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
			t.Fatalf("reload of the expired authority restored serving: %v, valid %v", err, g.Valid())
		}
	}
}

// M1-T2: the wall clock is set back before expiry and reloads keep
// succeeding; the authority still ends at its original elapsed deadline.
func TestGateRollbackBeforeExpiryWithReloads(t *testing.T) {
	c := newFakeClock(t0)
	g := New(okGrant(t0.Add(10*time.Minute), 7), c.read, MaxAge(time.Minute), t.Logf)
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	c.advance(3 * time.Minute)
	back := t0.Add(-time.Hour)
	if n := reloadEveryMinute(t, g, c, back, 30); n != 7 {
		t.Fatalf("serving stopped %d minutes after the rollback (3 minutes in), want 7", n)
	}
}

// M1-T3: a forward jump past expiry followed by a rollback leaves the old
// authority invalid, through Valid and through Reload.
func TestGateForwardJumpThenRollback(t *testing.T) {
	g, c := grantedGate(t)
	c.setWall(t0.Add(11 * time.Minute)) // wall jumps forward, monotonic does not
	if g.Valid() {
		t.Fatal("valid after the wall clock jumped past the deadline")
	}
	c.setWall(t0)
	if g.Valid() {
		t.Fatal("rollback after an observed expiry revalidated the authority")
	}
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("reload after rollback: %v, valid %v", err, g.Valid())
	}
	if eff, _ := g.Now(); eff.Before(t0.Add(11 * time.Minute)) {
		t.Fatalf("effective time %s moved backwards", eff)
	}
}

// M1-T4: a replacement release with a greater sequence and a later expiry
// is accepted and then enforced on its own deadline; the previous
// authority can never come back.
func TestGateReplacementRelease(t *testing.T) {
	g, c := grantedGate(t)
	next := func(time.Time) (Grant, error) {
		return Grant{Deadline: t0.Add(30 * time.Minute), ReleaseSeq: 8, KeysetSeq: 1, ReleaseID: "rel-test-0002"}, nil
	}
	g.load = next
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("replacement release refused: %v", err)
	}
	c.advance(15 * time.Minute) // past the first authority's deadline
	if !g.Valid() {
		t.Fatal("the replacement is not enforced on its own deadline")
	}
	g.load = okGrant(t0.Add(time.Hour), 7)
	if err := g.Reload(); err == nil || g.Valid() {
		t.Fatal("rollback to the previous release accepted")
	}
	g.load = next
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("replacement again: %v", err)
	}
	c.advance(15 * time.Minute)
	c.setWall(t0)
	if g.Valid() {
		t.Fatal("replacement valid past its deadline under a rolled-back clock")
	}
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("expired replacement revived: %v", err)
	}
}

// M1-T5: effective time never moves backwards for any reader while the
// wall clock is stepped back and forth under concurrent reloads, requests
// and expiry (run under -race in the gate).
func TestGateEffectiveTimeMonotonicUnderConcurrency(t *testing.T) {
	c := newFakeClock(t0)
	g := New(okGrant(t0.Add(10*time.Minute), 7), c.read, time.Hour, func(string, ...any) {})
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var regressions atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var last time.Time
			for {
				select {
				case <-stop:
					return
				default:
				}
				eff, _ := g.Now()
				if eff.Before(last) {
					regressions.Add(1)
				}
				last = eff
				_ = g.Valid()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = g.Reload()
		}
	}()
	for i := 0; i < 200; i++ {
		c.advance(5 * time.Second)
		if i%3 == 0 {
			c.setWall(t0.Add(-time.Duration(i) * time.Minute))
		}
		if i%7 == 0 {
			c.setWall(t0.Add(time.Duration(i) * 2 * time.Second))
		}
	}
	close(stop)
	wg.Wait()
	if regressions.Load() != 0 {
		t.Fatalf("effective time moved backwards %d times", regressions.Load())
	}
	// 200 x 5 s of monotonic time passed: the authority is gone, whatever
	// the wall clock says, and no reload brings it back
	c.setWall(t0)
	if g.Valid() {
		t.Fatal("valid after 1000 s of monotonic time against a 600 s authority")
	}
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("expired authority revived: %v", err)
	}
}

// M1-T6: the authority ends at the earliest of the release expiry, the
// signing key's not_after and the keyset's expiry; each one alone ends it.
func TestEarliestDeadline(t *testing.T) {
	rel := t0.Add(3 * time.Hour)
	key, ks := t0.Add(2*time.Hour).Format(time.RFC3339), t0.Add(time.Hour).Format(time.RFC3339)
	for name, c := range map[string]struct {
		rel     time.Time
		key, ks string
		want    time.Time
	}{
		"release earliest": {t0.Add(30 * time.Minute), key, ks, t0.Add(30 * time.Minute)},
		"key earliest":     {rel, t0.Add(15 * time.Minute).Format(time.RFC3339), ks, t0.Add(15 * time.Minute)},
		"keyset earliest":  {rel, key, ks, t0.Add(time.Hour)},
	} {
		got, err := earliestDeadline(c.rel, c.key, c.ks)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%s: %s (%v), want %s", name, got, err, c.want)
		}
	}
	if _, err := earliestDeadline(rel, key, "not a time"); err == nil {
		t.Error("an unparseable expiry was accepted")
	}
}

// L-1: a different release presented at the sequence this process already
// accepted is refused like a rollback; the same release at that sequence
// is still accepted.
func TestGateSameSequenceOtherReleaseRefused(t *testing.T) {
	g, _ := grantedGate(t)
	g.load = func(time.Time) (Grant, error) {
		return Grant{Deadline: t0.Add(10 * time.Minute), ReleaseSeq: 7, KeysetSeq: 1, ReleaseID: "rel-test-0002"}, nil
	}
	if err := g.Reload(); !errors.Is(err, ErrNotValid) || g.Valid() {
		t.Fatalf("another release at the accepted sequence: %v, valid %v", err, g.Valid())
	}
	g.load = okGrant(t0.Add(10*time.Minute), 7)
	if err := g.Reload(); err != nil || !g.Valid() {
		t.Fatalf("the accepted release again: %v", err)
	}
}

// The monotonic deadline is the grant's own end of validity (or the
// maximum age if sooner) on the monotonic clock, anchored at the
// verification; it is never the maximum age alone.
func TestGateMonotonicDeadlineAnchoredToGrant(t *testing.T) {
	c := newFakeClock(t0)
	g := New(okGrant(t0.Add(10*time.Minute), 7), c.read, time.Hour, t.Logf)
	c.advance(90 * time.Second)
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	// verified 90 s in with 8 m 30 s left: the grant ends at monotonic 10 m
	if got, want := g.state.Load().monoDeadline, 10*time.Minute; got != want {
		t.Fatalf("monotonic deadline %s, want the grant's own end %s", got, want)
	}
	g.maxAge = 2 * time.Minute
	if err := g.Reload(); err != nil {
		t.Fatal(err)
	}
	if got, want := g.state.Load().monoDeadline, 90*time.Second+2*time.Minute; got != want {
		t.Fatalf("monotonic deadline %s, want the maximum age %s", got, want)
	}
}

// A reload that follows a delivered result never finds the previous
// verification still running: results are delivered after the running
// flag is cleared.
func TestGateReloadAfterReloadNeverSeesItRunning(t *testing.T) {
	g, _ := grantedGate(t)
	g.logf = func(string, ...any) {}
	for i := 0; i < 3000; i++ {
		if err := g.Reload(); err != nil {
			t.Fatalf("reload %d after a delivered result: %v", i, err)
		}
	}
}
