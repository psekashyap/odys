package harnesstest

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// SteppedForceAfter is how long the stepped clock waits, in real time, for
// the process to become quiescent before it advances anyway. A forced step
// means some goroutine stayed runnable that long without blocking (a spin
// or a hang), so the run is no longer deterministic; ForcedSteps reports
// how many there were and tests that rely on determinism assert zero.
//
// It is deliberately long: under heavy CPU starvation (a 0.5 CPU quota,
// GOMAXPROCS=1, a CPU hog) a goroutine can stay runnable for seconds of real
// time without spinning, and advancing then would make the run depend on
// real time again. A forced step records the busy goroutines (ForcedDetail).
const SteppedForceAfter = 60 * time.Second

// NewSteppedClock returns a discrete-event virtual clock. Virtual time does
// not follow real time at all: it stands still while any goroutine of the
// process can still run, and jumps to the earliest pending SleepUntil
// instant only once every goroutine (other than the clock's own) is blocked
// -- in SleepUntil, on a channel, a lock or a wait group. Every sleeper due
// at that instant is woken together, and the clock does not move again until
// they have all run and blocked once more.
//
// The consequence is that no amount of real-time delay -- CPU quota
// throttling, GOMAXPROCS=1, a CPU hog, GC, slow file I/O, the race
// detector -- can move virtual time while the harness is working. A phase
// criterion that the scaled clock could miss because a goroutine was
// descheduled for ~100 ms (25 virtual seconds at 250x) is evaluated at
// exactly its planned virtual instants here.
//
// Quiescence is read from the runtime's own goroutine states
// (runtime.Stack with all=true, a stop-the-world snapshot): a goroutine
// that is running, runnable, in a system call or in any state not known to
// be blocked keeps the clock still. Stop ends the clock's goroutine; tests
// call it in t.Cleanup.
func NewSteppedClock() *ScaledClock {
	s := &stepper{now: Base, stop: make(chan struct{}), done: make(chan struct{}), wake: make(chan struct{}, 1)}
	ready := make(chan struct{})
	go s.run(ready)
	<-ready

	return &ScaledClock{base: Base, realStart: time.Now(), factor: 1, step: s}
}

// SteppedClockFor is a NewSteppedClock for one test: a run on it takes the
// real time its work takes instead of window/scale, and no real-time stall
// can move a phase instant. It stops when the test ends, and the test fails
// if the clock ever had to advance without quiescence (the run would then
// not be deterministic).
func SteppedClockFor(t testing.TB) *ScaledClock {
	t.Helper()
	clock := NewSteppedClock()
	t.Cleanup(func() {
		forced, steps, detail := clock.ForcedSteps(), clock.Steps(), clock.ForcedDetail()
		clock.Stop()
		if forced != 0 {
			t.Errorf("STEPPED_CLOCK_FORCED: %d of %d steps advanced without quiescence; busy:\n%s", forced, steps, strings.Join(detail, "\n---\n"))
		}
	})

	return clock
}

// Stop ends a stepped clock's goroutine. It is a no-op on a scaled clock.
func (c *ScaledClock) Stop() {
	if c.step != nil {
		c.step.halt()
	}
}

// ForcedDetail is the busy goroutines' stacks at each forced step (at most
// the first 4), for diagnosis.
func (c *ScaledClock) ForcedDetail() []string {
	if c.step == nil {
		return nil
	}
	c.step.mu.Lock()
	defer c.step.mu.Unlock()

	return append([]string(nil), c.step.detail...)
}

// Steps and ForcedSteps report how many times a stepped clock advanced and
// how many of those advances were forced (SteppedForceAfter). Both are zero
// on a scaled clock.
func (c *ScaledClock) Steps() int {
	if c.step == nil {
		return 0
	}

	return c.step.counts(false)
}

func (c *ScaledClock) ForcedSteps() int {
	if c.step == nil {
		return 0
	}

	return c.step.counts(true)
}

type sleeper struct {
	at time.Time
	ch chan struct{}
}

type stepper struct {
	mu            sync.Mutex
	now           time.Time
	sleepers      []*sleeper
	steps, forced int
	detail        []string

	self     []byte // "goroutine N [" of the clock's own goroutine
	wake     chan struct{}
	stop     chan struct{}
	done     chan struct{}
	haltOnce sync.Once
}

func (s *stepper) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.now
}

func (s *stepper) SleepUntil(ctx context.Context, t time.Time) error {
	s.mu.Lock()
	if !t.After(s.now) {
		s.mu.Unlock()

		return ctx.Err()
	}
	sl := &sleeper{at: t, ch: make(chan struct{})}
	s.sleepers = append(s.sleepers, sl)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	select {
	case <-sl.ch:
		return ctx.Err()
	case <-ctx.Done():
		s.mu.Lock()
		for i, o := range s.sleepers {
			if o == sl {
				s.sleepers = append(s.sleepers[:i], s.sleepers[i+1:]...)

				break
			}
		}
		s.mu.Unlock()

		return ctx.Err()
	}
}

func (s *stepper) halt() {
	s.haltOnce.Do(func() { close(s.stop) })
	<-s.done
}

func (s *stepper) counts(forced bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if forced {
		return s.forced
	}

	return s.steps
}

func (s *stepper) run(ready chan<- struct{}) {
	defer close(s.done)
	hdr := make([]byte, 64)
	hdr = hdr[:runtime.Stack(hdr, false)]
	if i := bytes.IndexByte(hdr, '['); i > 0 {
		s.self = append([]byte(nil), hdr[:i+1]...)
	}
	close(ready)
	buf := make([]byte, 1<<16)
	var busySince time.Time
	// backoff spaces the stop-the-world quiescence reads while the process
	// is busy (50 us doubling to 2 ms), so that under CPU starvation the
	// clock does not take the CPU the harness goroutines need.
	backoff := 50 * time.Microsecond
	for {
		select {
		case <-s.stop:
			return
		default:
		}
		s.mu.Lock()
		pending := len(s.sleepers)
		s.mu.Unlock()
		if pending == 0 {
			// Nothing to advance to: block until a sleeper registers (an
			// idle clock never polls, so it cannot disturb another clock's
			// quiescence read).
			busySince, backoff = time.Time{}, 50*time.Microsecond
			select {
			case <-s.stop:
				return
			case <-s.wake:
			}

			continue
		}
		var quiet bool
		var busy string
		quiet, busy, buf = s.quiescent(buf)
		forced := false
		if !quiet {
			if busySince.IsZero() {
				busySince = time.Now()
			}
			if time.Since(busySince) < SteppedForceAfter {
				time.Sleep(backoff)
				if backoff < 2*time.Millisecond {
					backoff *= 2
				}

				continue
			}
			forced = true
			s.mu.Lock()
			if len(s.detail) < 4 {
				s.detail = append(s.detail, busy)
			}
			s.mu.Unlock()
		}
		busySince, backoff = time.Time{}, 50*time.Microsecond
		s.advance(forced)
	}
}

// advance moves virtual time to the earliest pending instant and wakes
// every sleeper due by then.
func (s *stepper) advance(forced bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sleepers) == 0 {
		return
	}
	next := s.sleepers[0].at
	for _, sl := range s.sleepers[1:] {
		if sl.at.Before(next) {
			next = sl.at
		}
	}
	if next.After(s.now) {
		s.now = next
	}
	s.steps++
	if forced {
		s.forced++
	}
	kept := s.sleepers[:0]
	for _, sl := range s.sleepers {
		if sl.at.After(s.now) {
			kept = append(kept, sl)

			continue
		}
		close(sl.ch)
	}
	for i := len(kept); i < len(s.sleepers); i++ {
		s.sleepers[i] = nil
	}
	s.sleepers = kept
}

// blockedStates are goroutine states (as runtime.Stack prints them) in
// which a goroutine cannot make progress until another goroutine, the
// clock, or an external event (a real timer, I/O readiness) releases it.
// Anything else -- running, runnable, syscall, an unknown state -- is busy.
//
// "semacquire" is deliberately NOT here: it is the runtime's own wait (the
// GC start and stop-the-world semaphores, which this clock's runtime.Stack
// snapshot itself contends for), shown at the user frame that allocated.
// A goroutine parked there is mid-step, not blocked on harness work;
// counting it as blocked let virtual time jump while the traffic driver was
// between reading Now and recording its burst (TestF101SteppedClockIsDeterministic).
// sync primitives report their own states (sync.Mutex.Lock, ...).
var blockedStates = map[string]bool{
	"select":                  true,
	"select (no cases)":       true,
	"chan receive":            true,
	"chan send":               true,
	"chan receive (nil chan)": true,
	"chan send (nil chan)":    true,
	"sleep":                   true,
	"IO wait":                 true,
	"sync.Mutex.Lock":         true,
	"sync.RWMutex.Lock":       true,
	"sync.RWMutex.RLock":      true,
	"sync.Cond.Wait":          true,
	"sync.WaitGroup.Wait":     true,
	"finalizer wait":          true,
	"force gc (idle)":         true,
	"GC sweep wait":           true,
	"GC scavenge wait":        true,
	"GC worker (idle)":        true,
	"wait for GC cycle":       true,
}

// quiescent reports whether every goroutine other than the clock's own is
// blocked, and otherwise the first busy goroutine's stack. buf is reused and
// grown as needed.
func (s *stepper) quiescent(buf []byte) (bool, string, []byte) {
	var n int
	for {
		n = runtime.Stack(buf, true)
		if n < len(buf) {
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	dump := buf[:n]
	prefix := []byte("goroutine ")
	for len(dump) > 0 {
		line := dump
		if i := bytes.IndexByte(dump, '\n'); i >= 0 {
			line, dump = dump[:i], dump[i+1:]
		} else {
			dump = nil
		}
		if !bytes.HasPrefix(line, prefix) {
			continue
		}
		open := bytes.IndexByte(line, '[')
		if open < 0 {
			continue
		}
		if s.self != nil && bytes.Equal(line[:open+1], s.self) {
			continue
		}
		state := line[open+1:]
		if end := bytes.IndexAny(state, ",]"); end >= 0 {
			state = state[:end]
		}
		if !blockedStates[string(state)] {
			end := bytes.Index(dump, []byte("\n\n"))
			if end < 0 {
				end = len(dump)
			}
			// Another stepped clock's own goroutine (an earlier arm's clock,
			// a parallel test's) is never harness work: it does not hold
			// this clock still.
			if bytes.Contains(dump[:end], []byte("harnesstest.(*stepper).run(")) {
				continue
			}
			if end > 2048 {
				end = 2048
			}

			return false, string(line) + "\n" + string(dump[:end]), buf
		}
	}

	return true, "", buf
}
