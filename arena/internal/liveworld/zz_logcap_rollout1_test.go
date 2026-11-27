package liveworld

import (
	"context"
	"testing"
	"time"
)

// LOGCAP-ROLLOUT-1 (live C5 F06 E2 a2): the bad-image pod's follow ended
// cleanly while its status still said running, the retry found the pod
// gone (NotFound), and the instance was never covered, so every
// BAD_DEPLOY episode's logs were INCOMPLETE. The clean end covers the
// instance once the pod's own status shows it finished no later than it.
func rolloutRig(t *testing.T, finished time.Duration) (*capRig, *capContainer) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := container("containerd://bad", capLine(2*time.Minute, "request"))
	r := startRig(t, ctx, map[string]*capPod{"svc-009-bad": {current: c}},
		running("svc-009-bad", "uid-bad", "containerd://bad", longAgo))
	r.waitFor("follow attached", func() bool { return r.kube.attaches(c.id) > 0 })
	// The rollout deletes the pod: kubelet no longer serves it, and its
	// container exits while the watch has not yet reported the change.
	r.kube.mu.Lock()
	delete(r.kube.pods, "svc-009-bad")
	r.kube.mu.Unlock()
	end := capBase.Add(5 * time.Minute)
	r.clock.set(end)
	c.exit()
	r.waitFor("retry failed", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		lc := r.cap.pods["uid-bad"].containers[c.id]
		return len(lc.reads) >= 2
	})
	term := running("svc-009-bad", "uid-bad", "containerd://bad", longAgo)
	term.typ, term.state, term.finished = "MODIFIED", "terminated", end.Add(finished)
	r.emit(term)
	del := term
	del.typ = "DELETED"
	r.emit(del)

	return r, c
}

func TestLOGCAPROLLOUT1CleanEndAfterFinishCovers(t *testing.T) {
	r, c := rolloutRig(t, -time.Second)
	r.waitFor("instance covered", func() bool { return r.covered("uid-bad", c.id) })
	r.cap.mu.Lock()
	by := r.cap.pods["uid-bad"].containers[c.id].coveredBy
	r.cap.mu.Unlock()
	if by != coveredByCleanEndLaggedStatus {
		t.Fatalf("fallback coverage marked %q", by)
	}
}

// The usual rollout: the terminated/deleted status arrives within the
// recheck delay, so the clean end is confirmed by the pod's own status, no
// re-follow runs and no read error is recorded (DQ v4 requires read_errors 0).
func TestLOGCAPROLLOUT1StatusWithinRecheckConfirmsWithoutRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := container("containerd://bad", capLine(2*time.Minute, "request"))
	r := startRig(t, ctx, map[string]*capPod{"svc-009-bad": {current: c}},
		running("svc-009-bad", "uid-bad", "containerd://bad", longAgo))
	r.cap.mu.Lock()
	r.cap.recheckDelay = 2 * time.Second
	r.cap.mu.Unlock()
	r.waitFor("follow attached", func() bool { return r.kube.attaches(c.id) > 0 })
	r.kube.mu.Lock()
	delete(r.kube.pods, "svc-009-bad")
	r.kube.mu.Unlock()
	c.exit()
	r.waitFor("clean end pending", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return r.cap.pods["uid-bad"].containers[c.id].recheckPending
	})
	term := running("svc-009-bad", "uid-bad", "containerd://bad", longAgo)
	term.typ, term.state, term.finished = "MODIFIED", "terminated", capBase
	r.emit(term)
	r.waitFor("instance covered", func() bool { return r.covered("uid-bad", c.id) })
	res := r.finish()
	d := res.Diagnostics
	if !res.Complete || d == nil || d.Totals.ReadErrors != 0 || d.Totals.Follows != 1 {
		t.Fatalf("complete=%t diagnostics=%+v", res.Complete, d)
	}
}

// A re-follow that read more lines than the clean follow proves the clean
// end was premature: the fallback never covers that instance.
func TestLOGCAPROLLOUT1RetryWithMoreLinesVoidsTheCleanEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := container("containerd://bad", capLine(2*time.Minute, "request"))
	r := startRig(t, ctx, map[string]*capPod{"svc-009-bad": {current: first}},
		running("svc-009-bad", "uid-bad", "containerd://bad", longAgo))
	r.waitFor("follow attached", func() bool { return r.kube.attaches(first.id) > 0 })
	// The same instance kept logging: the re-follow sees one more line and
	// then its stream breaks.
	more := container("containerd://bad", capLine(2*time.Minute, "request"), capLine(3*time.Minute, "request"))
	more.broken = true
	more.exit()
	r.kube.mu.Lock()
	r.kube.pods["svc-009-bad"] = &capPod{current: more}
	r.kube.mu.Unlock()
	end := capBase.Add(5 * time.Minute)
	r.clock.set(end)
	first.exit()
	r.waitFor("re-follow read", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return len(r.cap.pods["uid-bad"].containers[first.id].reads) >= 2
	})
	term := running("svc-009-bad", "uid-bad", "containerd://bad", longAgo)
	term.typ, term.state, term.finished = "MODIFIED", "terminated", end.Add(-time.Second)
	r.emit(term)
	del := term
	del.typ = "DELETED"
	r.emit(del)
	time.Sleep(50 * time.Millisecond)
	if r.covered("uid-bad", first.id) {
		t.Fatal("a clean end a later read proved premature covered the instance")
	}
}

func TestLOGCAPROLLOUT1FinishAfterCleanEndStaysUncovered(t *testing.T) {
	// The instance finished after the follow ended: lines may have been
	// written after the read, so nothing proves the read whole.
	r, c := rolloutRig(t, 10*time.Second)
	time.Sleep(50 * time.Millisecond)
	if r.covered("uid-bad", c.id) {
		t.Fatal("an instance that finished after the clean end was covered")
	}
	if res := r.finish(); res.Complete {
		t.Fatal("capture with an unproven instance is COMPLETE")
	}
}

// C7 review MAJOR-1: a terminated status that arrives during the recheck
// confirms a clean end seen while the status said running only when the
// instance finished no later than that end. Here it finished later (the
// end was premature): the pod still exists, so it is re-read from the
// horizon instead of being covered by the premature end.
func TestLOGCAPROLLOUT1LateFinishDuringRecheckIsReRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := container("containerd://bad", capLine(2*time.Minute, "request"))
	r := startRig(t, ctx, map[string]*capPod{"svc-009-bad": {current: c}},
		running("svc-009-bad", "uid-bad", "containerd://bad", longAgo))
	r.cap.mu.Lock()
	r.cap.recheckDelay = 2 * time.Second
	r.cap.mu.Unlock()
	r.waitFor("follow attached", func() bool { return r.kube.attaches(c.id) > 0 })
	end := capBase.Add(5 * time.Minute)
	r.clock.set(end)
	c.exit()
	r.waitFor("clean end pending", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return r.cap.pods["uid-bad"].containers[c.id].recheckPending
	})
	term := running("svc-009-bad", "uid-bad", "containerd://bad", longAgo)
	term.typ, term.state, term.finished = "MODIFIED", "terminated", end.Add(10*time.Second)
	r.emit(term)
	r.waitFor("re-read and covered", func() bool { return r.covered("uid-bad", c.id) })
	r.cap.mu.Lock()
	lc := r.cap.pods["uid-bad"].containers[c.id]
	follows, by := lc.follows, lc.coveredBy
	r.cap.mu.Unlock()
	if follows != 2 || by != "" {
		t.Fatalf("follows=%d covered_by=%q: the premature end was trusted", follows, by)
	}
}

// The same late finish on a pod that is already deleted cannot be re-read:
// the instance stays uncovered and the capture INCOMPLETE.
func TestLOGCAPROLLOUT1LateFinishDuringRecheckOnDeletedPodStaysUncovered(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := container("containerd://bad", capLine(2*time.Minute, "request"))
	r := startRig(t, ctx, map[string]*capPod{"svc-009-bad": {current: c}},
		running("svc-009-bad", "uid-bad", "containerd://bad", longAgo))
	r.cap.mu.Lock()
	r.cap.recheckDelay = 2 * time.Second
	r.cap.mu.Unlock()
	r.waitFor("follow attached", func() bool { return r.kube.attaches(c.id) > 0 })
	r.kube.mu.Lock()
	delete(r.kube.pods, "svc-009-bad")
	r.kube.mu.Unlock()
	end := capBase.Add(5 * time.Minute)
	r.clock.set(end)
	c.exit()
	r.waitFor("clean end pending", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return r.cap.pods["uid-bad"].containers[c.id].recheckPending
	})
	term := running("svc-009-bad", "uid-bad", "containerd://bad", longAgo)
	term.typ, term.state, term.finished = "MODIFIED", "terminated", end.Add(10*time.Second)
	r.emit(term)
	del := term
	del.typ = "DELETED"
	r.emit(del)
	time.Sleep(50 * time.Millisecond)
	if r.covered("uid-bad", c.id) {
		t.Fatal("a premature clean end on a deleted pod covered the instance")
	}
	if res := r.finish(); res.Complete {
		t.Fatal("capture with an unproven instance is COMPLETE")
	}
}

// NF29 review MINOR-A: a re-follow that Finish cancels during its retry
// pause never streamed; it must not claim coverage to the capture's stop.
func TestLOGCAPROLLOUT1ReFollowCancelledInItsPauseCoversNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := container("containerd://svc", capLine(2*time.Minute, "request"))
	r := startRig(t, ctx, map[string]*capPod{"svc-001-a": {current: c}},
		running("svc-001-a", "uid-a", "containerd://svc", longAgo))
	r.cap.mu.Lock()
	r.cap.retryDelay = time.Hour
	r.cap.mu.Unlock()
	r.waitFor("follow attached", func() bool { return r.kube.attaches(c.id) > 0 })
	// The follow ends cleanly while the instance still runs (premature end);
	// the recheck re-follows, and that re-follow waits in its retry pause.
	c.exit()
	r.waitFor("re-follow pending", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return r.cap.pods["uid-a"].containers[c.id].follows == 2 && r.cap.pods["uid-a"].following == c.id
	})
	if res := r.finish(); res.Complete {
		t.Fatal("a re-follow cancelled before it streamed covered the instance")
	}
}
