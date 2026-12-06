package liveworld

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// C9 review MINOR-1: a follow that Finish cancels proves coverage to the
// capture's stop only for the lines it actually streamed. A RE-follow of an
// instance whose earlier follow ended cleanly but prematurely (it kept
// logging) starts again at the capture's horizon; Stop can cancel it before
// kubectl has replayed that backlog, and keep() then keeps the earlier,
// shorter read: every line written between the premature end and the stop
// was lost while the capture read COMPLETE.

// c10Streamer wraps the fake kubelet for one pod: follows numbered holdFrom
// and later attach but deliver nothing until they are cancelled (kubectl has
// not yet replayed the backlog); a plain read (no -f, no --previous) of the
// pod is served the pod's current lines, finalLines, finalErr, or blocks
// until cancelled.
type c10Streamer struct {
	*fakeKube
	pod      string
	holdFrom int

	mu            sync.Mutex
	follows, held int
	finals        []string
	finalErr      error
	finalOverride bool
	finalLines    []string
	finalBlock    bool
}

func (s *c10Streamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if len(args) > 2 && args[0] == "logs" && args[1] == "-f" && args[2] == s.pod {
		s.mu.Lock()
		s.follows++
		hold := s.holdFrom > 0 && s.follows >= s.holdFrom
		if hold {
			s.held++
		}
		s.mu.Unlock()
		if hold {
			<-ctx.Done()

			return fmt.Errorf("kubectl stream canceled: %w", ctx.Err())
		}
	}
	if len(args) > 1 && args[0] == "logs" && args[1] == s.pod && !c10HasArg(args, "--previous") {
		s.mu.Lock()
		s.finals = append(s.finals, strings.Join(args, " "))
		err, override, lines, block := s.finalErr, s.finalOverride, s.finalLines, s.finalBlock
		s.mu.Unlock()
		switch {
		case block:
			<-ctx.Done()

			return fmt.Errorf("kubectl stream canceled: %w", ctx.Err())
		case err != nil:
			return err
		case !override:
			s.fakeKube.mu.Lock()
			p := s.fakeKube.pods[s.pod]
			s.fakeKube.mu.Unlock()
			if p == nil || p.current == nil {
				return &kubectlStreamError{exitCode: 1, stderrTail: "pods not found"}
			}
			lines = p.current.lines
		}

		return consume(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	}

	return s.fakeKube.Stream(ctx, consume, args...)
}

func c10HasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}

	return false
}

func (s *c10Streamer) heldFollows() int { s.mu.Lock(); defer s.mu.Unlock(); return s.held }
func (s *c10Streamer) finalReads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.finals...)
}

// c10Pod is the pod of every scenario here.
const c10Pod = "svc-001-a"

// c10Rig starts a capture over one running pod through a c10Streamer, with
// short retry and recheck delays.
func c10Rig(t *testing.T, first *capContainer, holdFrom int) (*capRig, *c10Streamer) {
	t.Helper()
	kube := newFakeKube()
	kube.pods[c10Pod] = &capPod{current: first}
	s := &c10Streamer{fakeKube: kube, pod: c10Pod, holdFrom: holdFrom}
	r := &capRig{t: t, kube: kube, clock: &capClock{at: capBase}}
	r.cap = newEpisodeLogCapture(context.Background(), s, "arena-ep-1", r.clock.now)
	r.cap.retryDelay, r.cap.identitySettle = time.Millisecond, time.Millisecond
	r.cap.recheckDelay = time.Millisecond
	errc := make(chan error, 1)
	go func() { errc <- r.cap.start() }()
	<-kube.watchReady
	r.emit(running(c10Pod, "uid-a", first.id, longAgo))
	if err := <-errc; err != nil {
		t.Fatalf("start: %v", err)
	}

	return r, s
}

// c10PrematureEnd drives the exact MINOR-1 failure: the instance's follow
// ends cleanly at T1 while the instance keeps logging (two more in-window
// lines), the recheck re-follows it from the horizon, and that re-follow is
// still waiting for kubectl's backlog when Finish stops the capture. It
// returns the rig and the full line set the instance logged in the window.
func c10PrematureEnd(t *testing.T) (*capRig, *c10Streamer, []string) {
	t.Helper()
	first := container("containerd://svc", capLine(2*time.Minute, "request"))
	r, s := c10Rig(t, first, 2)
	r.waitFor("follow attached", func() bool { return r.kube.attaches(first.id) > 0 })
	more := container(first.id, capLine(2*time.Minute, "request"), capLine(5*time.Minute, "request"), capLine(11*time.Minute, "request"))
	r.kube.mu.Lock()
	r.kube.pods[c10Pod] = &capPod{current: more}
	r.kube.mu.Unlock()
	first.exit()
	r.waitFor("re-follow attached and waiting for its backlog", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		lc := r.cap.pods["uid-a"].containers[first.id]
		return s.heldFollows() == 1 && lc.follows == 2 && r.cap.pods["uid-a"].following == first.id && !lc.cleanEndAt.IsZero()
	})

	return r, s, more.lines
}

// Test 1: the stop-cancelled re-follow proves nothing by itself; one final
// plain read at Finish that returns every line covers the instance with all
// of them. Never COMPLETE with a lost line.
func TestLOGCAPC10StopCancelledReFollowNeedsTheFinalRead(t *testing.T) {
	r, s, all := c10PrematureEnd(t)
	res := r.finish()
	if res.Complete && len(res.Lines) != len(all) {
		t.Fatalf("COMPLETE with %d of %d in-window lines: lines written after the premature clean end were lost", len(res.Lines), len(all))
	}
	if !res.Complete || len(res.Lines) != len(all) {
		t.Fatalf("complete=%t lines=%d want %d: %s", res.Complete, len(res.Lines), len(all), res.Reason)
	}
	want := "logs " + c10Pod + " -n arena-ep-1 -c arena-node --timestamps --since-time " + capBase.Format(time.RFC3339Nano)
	if got := s.finalReads(); len(got) != 1 || got[0] != want {
		t.Fatalf("final reads %q want exactly [%q]", got, want)
	}
	d := res.Diagnostics
	cd := containerDiag(t, d, c10Pod)
	last := cd.Reads[len(cd.Reads)-1]
	if cd.CoveredBy != coveredByFinalRead || cd.EvidenceState != LogEvidenceObservedValue || cd.Follows != 2 ||
		last.Kind != "final" || last.Outcome != "ended_cleanly" || last.Lines != len(all) {
		t.Fatalf("container diagnostics %+v", cd)
	}
	if d.Totals.FinalReads != 1 || d.Totals.ReadErrors != 0 || d.Totals.ContainersCovered != 1 || d.Totals.ContainersCoveredByFallback != 0 {
		t.Fatalf("totals %+v", d.Totals)
	}
}

// c10LastRead is the instance's last recorded read and evidence.
func c10LastRead(t *testing.T, res EpisodeLogCaptureResult) (EpisodeLogContainerDiagnostic, EpisodeLogReadDiagnostic) {
	t.Helper()
	cd := containerDiag(t, res.Diagnostics, c10Pod)
	if len(cd.Reads) == 0 {
		t.Fatalf("no read recorded: %+v", cd)
	}

	return cd, cd.Reads[len(cd.Reads)-1]
}

// Test 2: the final read fails: the instance stays uncovered and the capture
// INCOMPLETE (fail closed).
func TestLOGCAPC10FailedFinalReadStaysUncovered(t *testing.T) {
	r, s, _ := c10PrematureEnd(t)
	s.mu.Lock()
	s.finalErr = &kubectlStreamError{exitCode: 1, stderrTail: "error from server"}
	s.mu.Unlock()
	res := r.finish()
	if res.Complete || r.covered("uid-a", "containerd://svc") {
		t.Fatalf("a failed final read covered the instance: %+v", res)
	}
	if !strings.Contains(res.Reason, "no proven log coverage") {
		t.Fatalf("reason %q", res.Reason)
	}
	cd, last := c10LastRead(t, res)
	if last.Kind != "final" || last.Outcome != "kubectl_exit_nonzero" || cd.EvidenceState != LogEvidenceCollectionFailed ||
		res.Diagnostics.Totals.FinalReads != 1 || res.Diagnostics.Totals.ReadErrors != 1 {
		t.Fatalf("container %+v totals %+v", cd, res.Diagnostics.Totals)
	}
}

// The final read is bounded: one that never ends is cancelled at the final
// read deadline, Finish returns, and the instance stays uncovered.
func TestLOGCAPC10HungFinalReadIsBounded(t *testing.T) {
	r, s, _ := c10PrematureEnd(t)
	s.mu.Lock()
	s.finalBlock = true
	s.mu.Unlock()
	r.cap.finalReadTimeout = 100 * time.Millisecond
	done := make(chan EpisodeLogCaptureResult, 1)
	go func() { done <- r.finish() }()
	var res EpisodeLogCaptureResult
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Finish hung on a final read")
	}
	if res.Complete || r.covered("uid-a", "containerd://svc") {
		t.Fatalf("a hung final read covered the instance: %+v", res)
	}
	if _, last := c10LastRead(t, res); last.Kind != "final" || last.Outcome != "canceled" {
		t.Fatalf("final read %+v", last)
	}
}

// Test 3: a final read whose lines disagree with what was kept taints the
// instance; one shorter than what was kept (rotated away) proves nothing.
func TestLOGCAPC10DisagreeingOrShortFinalReadStaysUncovered(t *testing.T) {
	for name, lines := range map[string][]string{
		"disagree": {capLine(2*time.Minute, "downstream_call"), capLine(5*time.Minute, "request"), capLine(11*time.Minute, "request")},
		"short":    {},
	} {
		t.Run(name, func(t *testing.T) {
			r, s, _ := c10PrematureEnd(t)
			s.mu.Lock()
			s.finalOverride, s.finalLines = true, lines
			s.mu.Unlock()
			res := r.finish()
			if res.Complete || r.covered("uid-a", "containerd://svc") {
				t.Fatalf("%s final read covered the instance: %+v", name, res)
			}
			r.cap.mu.Lock()
			tainted := r.cap.pods["uid-a"].containers["containerd://svc"].tainted
			r.cap.mu.Unlock()
			if tainted != (name == "disagree") {
				t.Fatalf("%s: tainted=%t", name, tainted)
			}
			cd, last := c10LastRead(t, res)
			want := map[string]string{"disagree": logFailureReadsDisagree, "short": logReadFinalShort}[name]
			if last.Kind != "final" || cd.EvidenceState != LogEvidenceCollectionFailed || cd.CollectionFailure != want {
				t.Fatalf("%s: container %+v", name, cd)
			}
		})
	}
}

// Test 4: the pod is gone before Finish -- the watch reported the deletion
// (no final read is attempted), or kubelet no longer serves it although the
// watch has not caught up (the final read fails): uncovered either way.
func TestLOGCAPC10PodGoneBeforeFinishStaysUncovered(t *testing.T) {
	t.Run("watch reported the deletion", func(t *testing.T) {
		r, s, _ := c10PrematureEnd(t)
		del := running(c10Pod, "uid-a", "containerd://svc", longAgo)
		del.typ = "DELETED"
		r.emit(del)
		r.waitFor("deletion observed", func() bool {
			r.cap.mu.Lock()
			defer r.cap.mu.Unlock()
			return r.cap.pods["uid-a"].deleted
		})
		res := r.finish()
		if res.Complete || r.covered("uid-a", "containerd://svc") {
			t.Fatalf("a deleted pod's instance was covered: %+v", res)
		}
		if got := s.finalReads(); len(got) != 0 || res.Diagnostics.Totals.FinalReads != 0 {
			t.Fatalf("final read of a deleted pod: %q", got)
		}
	})
	t.Run("kubelet no longer serves the pod", func(t *testing.T) {
		r, s, _ := c10PrematureEnd(t)
		r.kube.mu.Lock()
		delete(r.kube.pods, c10Pod)
		r.kube.mu.Unlock()
		res := r.finish()
		if res.Complete || r.covered("uid-a", "containerd://svc") {
			t.Fatalf("an unreadable pod's instance was covered: %+v", res)
		}
		if got := s.finalReads(); len(got) != 1 {
			t.Fatalf("final reads %q", got)
		}
	})
}

// Test 5 (regression guard): a plain follow running at Stop with no earlier
// clean end covers the instance to the stop as before, without a final read.
func TestLOGCAPC10PlainFollowAtStopStillCovers(t *testing.T) {
	c := container("containerd://svc", capLine(2*time.Minute, "request"), capLine(12*time.Minute, "request"))
	r, s := c10Rig(t, c, 0)
	r.waitFor("follow attached", func() bool { return r.kube.attaches(c.id) > 0 })
	res := r.finish()
	if !res.Complete || len(res.Lines) != 2 {
		t.Fatalf("plain follow at stop: complete=%t lines=%d %s", res.Complete, len(res.Lines), res.Reason)
	}
	if got := s.finalReads(); len(got) != 0 {
		t.Fatalf("a plain follow at stop took a final read: %q", got)
	}
	cd, last := c10LastRead(t, res)
	if cd.CoveredBy != "" || last.Kind != "follow" || cd.Follows != 1 {
		t.Fatalf("container %+v", cd)
	}
	// The new totals are omitted when zero: existing records are unchanged.
	raw, err := json.Marshal(res.Diagnostics.Totals)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "final_reads") || strings.Contains(string(raw), "containers_covered_by_fallback") {
		t.Fatalf("zero totals changed the record: %s", raw)
	}
}

// NIT-1: a LOGCAP-ROLLOUT-1 fallback coverage is counted on its own.
func TestLOGCAPC10FallbackCoverageIsCounted(t *testing.T) {
	r, c := rolloutRig(t, -time.Second)
	r.waitFor("instance covered", func() bool { return r.covered("uid-bad", c.id) })
	res := r.finish()
	if tt := res.Diagnostics.Totals; tt.ContainersCoveredByFallback != 1 || tt.ContainersCovered != 1 || tt.FinalReads != 0 {
		t.Fatalf("totals %+v", tt)
	}
}

// c10InBandStreamer fails the pod's first follow in-band (kubelet's
// fsnotify trailer after one line), then hands every later follow to the
// c10Streamer, which holds it without delivering its backlog.
type c10InBandStreamer struct {
	*c10Streamer
	lines []string

	mu     sync.Mutex
	failed bool
}

func (s *c10InBandStreamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if len(args) > 2 && args[0] == "logs" && args[1] == "-f" && args[2] == s.pod {
		s.mu.Lock()
		first := !s.failed
		s.failed = true
		s.mu.Unlock()
		if first {
			s.c10Streamer.mu.Lock()
			s.c10Streamer.follows++
			s.c10Streamer.mu.Unlock()

			return consume(strings.NewReader(s.lines[0] + "\n" + kubeletFsnotifyTrailer + "\n"))
		}
	}

	return s.c10Streamer.Stream(ctx, consume, args...)
}

// The widened trigger (C10): a re-follow after a FAILED follow (an in-band
// kubelet error), not only after a clean end, restarts at the horizon; one
// that Finish cancels before kubectl replayed its backlog proves nothing by
// itself. Only the final plain read covers the instance; a failed final
// read leaves it uncovered.
func TestLOGCAPC10StopCancelledRetryAfterInBandErrorNeedsTheFinalRead(t *testing.T) {
	for _, finalFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "final read succeeds", true: "final read fails"}[finalFails], func(t *testing.T) {
			c := container("containerd://svc", capLine(2*time.Minute, "request"), capLine(5*time.Minute, "request"), capLine(11*time.Minute, "request"))
			kube := newFakeKube()
			kube.pods[c10Pod] = &capPod{current: c}
			inner := &c10Streamer{fakeKube: kube, pod: c10Pod, holdFrom: 2}
			if finalFails {
				inner.finalErr = &kubectlStreamError{exitCode: 1, stderrTail: "error from server"}
			}
			s := &c10InBandStreamer{c10Streamer: inner, lines: c.lines}
			r := &capRig{t: t, kube: kube, clock: &capClock{at: capBase}}
			r.cap = newEpisodeLogCapture(context.Background(), s, "arena-ep-1", r.clock.now)
			r.cap.retryDelay, r.cap.recheckDelay, r.cap.identitySettle = time.Millisecond, time.Millisecond, time.Millisecond
			errc := make(chan error, 1)
			go func() { errc <- r.cap.start() }()
			<-kube.watchReady
			r.emit(running(c10Pod, "uid-a", c.id, longAgo))
			if err := <-errc; err != nil {
				t.Fatalf("start: %v", err)
			}
			r.waitFor("the retry follow attached and waiting for its backlog", func() bool {
				r.cap.mu.Lock()
				defer r.cap.mu.Unlock()
				p := r.cap.pods["uid-a"]
				if p == nil || p.containers[c.id] == nil {
					return false
				}
				lc := p.containers[c.id]
				return inner.heldFollows() == 1 && lc.follows == 2 && p.following == c.id && lc.cleanEndAt.IsZero()
			})
			res := r.finish()
			if res.Complete && len(res.Lines) != len(c.lines) {
				t.Fatalf("COMPLETE with %d of %d in-window lines after an in-band error", len(res.Lines), len(c.lines))
			}
			cd, last := c10LastRead(t, res)
			if finalFails {
				if res.Complete || cd.Covered || last.Kind != "final" {
					t.Fatalf("a failed final read covered the instance: %+v %+v", res.Reason, cd)
				}

				return
			}
			if !res.Complete || len(res.Lines) != len(c.lines) || cd.CoveredBy != coveredByFinalRead || last.Kind != "final" || last.Lines != len(c.lines) {
				t.Fatalf("complete=%t lines=%d: %+v", res.Complete, len(res.Lines), cd)
			}
		})
	}
}

// c10SwapStreamer changes the fake kubelet's live pod object (a restart or
// a recreation the frozen watch never reports) before or after Finish's
// final read.
type c10SwapStreamer struct {
	*c10InBandStreamer
	kube       *fakeKube
	swapBefore bool
	swapAfter  bool
	// swapAtGet swaps right before the nth live identity check (1-based).
	swapAtGet int
	gets      int
	newObject json.RawMessage
	once      sync.Once
}

func (s *c10SwapStreamer) swap() {
	s.once.Do(func() {
		s.kube.mu.Lock()
		s.kube.status[c10Pod] = s.newObject
		s.kube.mu.Unlock()
	})
}

func (s *c10SwapStreamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if len(args) > 2 && args[0] == "get" && args[1] == "pod" {
		s.gets++
		if s.swapAtGet > 0 && s.gets == s.swapAtGet {
			s.swap()
		}
	}
	plain := len(args) > 1 && args[0] == "logs" && args[1] == c10Pod && !c10HasArg(args, "--previous") && !c10HasArg(args, "-f")
	if plain && s.swapBefore {
		s.swap()
	}
	err := s.c10InBandStreamer.Stream(ctx, consume, args...)
	if plain && s.swapAfter {
		s.swap()
	}
	return err
}

// C10 review MAJOR-1: the final read is bracketed by a live identity check;
// an instance the frozen watch never saw restart (or a pod recreated under
// the same name) is never covered by the new instance's lines.
func TestLOGCAPC10FinalReadNeverCoversAnotherInstance(t *testing.T) {
	newObj := func(uid, cid string, restarts int) json.RawMessage {
		e := running(c10Pod, uid, cid, longAgo)
		e.restarts = restarts
		var ev struct {
			Object json.RawMessage `json:"object"`
		}
		_ = json.Unmarshal(e.json(), &ev)
		return ev.Object
	}
	for name, c := range map[string]struct {
		before, after bool
		atGet         int
		obj           json.RawMessage
	}{
		"restart visible only after the settle": {atGet: 3, obj: newObj("uid-a", "containerd://svc-b", 1)},
		"restarted before the read":             {before: true, obj: newObj("uid-a", "containerd://svc-b", 1)},
		"restarted during the read":             {after: true, obj: newObj("uid-a", "containerd://svc-b", 1)},
		"recreated under the name":              {before: true, obj: newObj("uid-z", "containerd://svc", 0)},
	} {
		t.Run(name, func(t *testing.T) {
			cont := container("containerd://svc", capLine(2*time.Minute, "request"), capLine(5*time.Minute, "request"))
			kube := newFakeKube()
			kube.pods[c10Pod] = &capPod{current: cont}
			inner := &c10Streamer{fakeKube: kube, pod: c10Pod, holdFrom: 2}
			s := &c10SwapStreamer{c10InBandStreamer: &c10InBandStreamer{c10Streamer: inner, lines: cont.lines}, kube: kube,
				swapBefore: c.before, swapAfter: c.after, swapAtGet: c.atGet, newObject: c.obj}
			r := &capRig{t: t, kube: kube, clock: &capClock{at: capBase}}
			r.cap = newEpisodeLogCapture(context.Background(), s, "arena-ep-1", r.clock.now)
			r.cap.retryDelay, r.cap.recheckDelay, r.cap.identitySettle = time.Millisecond, time.Millisecond, time.Millisecond
			errc := make(chan error, 1)
			go func() { errc <- r.cap.start() }()
			<-kube.watchReady
			r.emit(running(c10Pod, "uid-a", cont.id, longAgo))
			if err := <-errc; err != nil {
				t.Fatalf("start: %v", err)
			}
			r.waitFor("the retry follow held", func() bool {
				r.cap.mu.Lock()
				defer r.cap.mu.Unlock()
				p := r.cap.pods["uid-a"]
				return inner.heldFollows() == 1 && p != nil && p.containers[cont.id] != nil && p.containers[cont.id].follows == 2 && p.following == cont.id
			})
			res := r.finish()
			cd, last := c10LastRead(t, res)
			if res.Complete || cd.Covered || last.Kind != "final" || last.Outcome != logReadFinalIdentityChanged {
				t.Fatalf("%s: complete=%t covered=%t last read %+v", name, res.Complete, cd.Covered, last)
			}
		})
	}
}
