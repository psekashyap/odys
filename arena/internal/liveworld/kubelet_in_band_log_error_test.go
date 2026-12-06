package liveworld

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// D7-FV4-010: kubelet fails a `kubectl logs -f` in-band.
//
// Live (repair2 episode ep-5e0001405e5e5e5e5e5e, 17/17 containers): the
// node's inotify instances were exhausted, so kubelet could not create the
// fsnotify watcher a follow waits on. Kubelet had already answered 200 and
// streamed the lines it read since --since-time, so it appended the error
// text to the stream body; kubectl printed it to stdout and exited 0. The
// capture took the read as a clean end with one more "log line", the next
// follow's longer read disagreed with that trailer at the same position,
// every container was tainted and the final log plane was MISSING.

// kubeletFsnotifyTrailer is kubelet's exact in-band failure text.
const kubeletFsnotifyTrailer = "failed to create fsnotify watcher: too many open files"

// d7fv4010Streamer serves follows of one pod the way the live kubelet did:
// each failed follow streams what the container logged so far (one more
// line per attempt), then the in-band trailer, and kubectl exits 0. After
// `failures` such follows (every follow when negative) it is the fake
// kubelet again.
type d7fv4010Streamer struct {
	*fakeKube
	pod      string
	lines    []string
	failures int

	mu     sync.Mutex
	served int
}

func (s *d7fv4010Streamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if len(args) > 2 && args[0] == "logs" && args[1] == "-f" && args[2] == s.pod {
		s.mu.Lock()
		fail := s.failures < 0 || s.served < s.failures
		upto := s.served + 1
		if fail {
			s.served++
		}
		s.mu.Unlock()
		if fail {
			if upto > len(s.lines) {
				upto = len(s.lines)
			}
			body := strings.Join(s.lines[:upto], "\n") + "\n" + kubeletFsnotifyTrailer + "\n"

			return consume(strings.NewReader(body))
		}
	}

	return s.fakeKube.Stream(ctx, consume, args...)
}

func (s *d7fv4010Streamer) inBandServed() int { s.mu.Lock(); defer s.mu.Unlock(); return s.served }

func containerDiag(t *testing.T, d *EpisodeLogCaptureDiagnostics, pod string) EpisodeLogContainerDiagnostic {
	t.Helper()
	for _, p := range d.Pods {
		if p.Name == pod && len(p.Containers) == 1 {
			return p.Containers[0]
		}
	}
	t.Fatalf("no single-container diagnostics for %s: %+v", pod, d.Pods)

	return EpisodeLogContainerDiagnostic{}
}

func noTrailer(t *testing.T, lines []string) {
	t.Helper()
	for _, l := range lines {
		if strings.Contains(l, "fsnotify") {
			t.Fatalf("kubelet's in-band failure text reached the log plane: %q", l)
		}
	}
}

// A follow kubelet failed in-band is a collection failure of that read --
// retried, never a stream end, never log content and never a disagreement
// between reads. Once a follow works, the instance is covered and the
// window is COMPLETE with exactly the container's real lines.
func TestD7FV4010KubeletInBandFollowFailureIsRetriedNotTainted(t *testing.T) {
	ca := container("containerd://a1", capLine(2*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	cb := container("containerd://b1",
		capLine(2*time.Minute, "request_complete"), capLine(3*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	kube := newFakeKube()
	s := &d7fv4010Streamer{fakeKube: kube, pod: "svc-b-1", lines: cb.lines, failures: 2}
	r := d6Log01Rig(t, s, kube, map[string]*capPod{"svc-a-1": {current: ca}, "svc-b-1": {current: cb}},
		running("svc-a-1", "uid-a", ca.id, longAgo), running("svc-b-1", "uid-b", cb.id, longAgo))
	r.waitFor("follow a", func() bool { return r.kube.attaches(ca.id) > 0 })
	r.waitFor("a working follow of b after two in-band failures", func() bool {
		return s.inBandServed() == 2 && r.kube.attaches(cb.id) > 0
	})
	res := r.finish()
	d := res.Diagnostics
	if !res.Complete || d == nil || !d.Complete {
		t.Fatalf("an in-band failed follow that was retried must not cost the window its logs: %+v reasons %v", res.Reason, d.Reasons)
	}
	if len(res.Lines) != 5 {
		t.Fatalf("lines=%d want 5 (2 of a, 3 of b)", len(res.Lines))
	}
	noTrailer(t, res.Lines)
	b := containerDiag(t, d, "svc-b-1")
	// C10 (C9 review MINOR-1): the working follow is a re-follow, so the
	// stop alone does not prove it replayed the backlog; Finish's final
	// plain read does.
	if b.Tainted || !b.Covered || b.EvidenceState != LogEvidenceObservedValue || b.Follows != 3 || len(b.Reads) != 4 || b.CoveredBy != coveredByFinalRead {
		t.Fatalf("svc-b-1 container %+v", b)
	}
	if rd := b.Reads[3]; rd.Kind != "final" || rd.Lines != 3 {
		t.Fatalf("final read %+v", rd)
	}
	for i, rd := range b.Reads[:2] {
		if rd.Outcome != logReadKubeletInBandError || rd.StreamErrorTail != kubeletFsnotifyTrailer || rd.Lines != i+1 {
			t.Fatalf("in-band read %d: %+v", i, rd)
		}
	}
	if o := b.Reads[2].Outcome; o != "ran_to_capture_stop" && o != "canceled_at_capture_stop" {
		t.Fatalf("working follow outcome %q", o)
	}
	if d.Totals.KubeletInBandErrors != 2 || d.Totals.ContainersTainted != 0 || d.Totals.ContainersCovered != 2 {
		t.Fatalf("totals %+v", d.Totals)
	}
}

// When kubelet fails every follow in-band, the instance has no proven
// coverage and the window is INCOMPLETE -- as a COLLECTION_FAILED container
// with kubelet's reason, never as malformed or disagreeing log content.
func TestD7FV4010PersistentInBandFailureIsCollectionFailedNotMalformed(t *testing.T) {
	ca := container("containerd://a1", capLine(2*time.Minute, "request_complete"))
	cb := container("containerd://b1", capLine(2*time.Minute, "request_complete"), capLine(3*time.Minute, "request_complete"))
	kube := newFakeKube()
	s := &d7fv4010Streamer{fakeKube: kube, pod: "svc-b-1", lines: cb.lines, failures: -1}
	r := d6Log01Rig(t, s, kube, map[string]*capPod{"svc-a-1": {current: ca}, "svc-b-1": {current: cb}},
		running("svc-a-1", "uid-a", ca.id, longAgo), running("svc-b-1", "uid-b", cb.id, longAgo))
	r.waitFor("follow a", func() bool { return r.kube.attaches(ca.id) > 0 })
	r.waitFor("every follow of b failed in-band", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		p := r.cap.pods["uid-b"]
		if p == nil {
			return false
		}
		lc := p.containers[cb.id]

		return lc != nil && lc.follows >= episodeLogMaxReads && p.following == ""
	})
	res := r.finish()
	d := res.Diagnostics
	if res.Complete || d == nil || d.Complete {
		t.Fatalf("a container no follow could read was called complete: %+v", res)
	}
	noTrailer(t, res.Lines)
	reasons := strings.Join(d.Reasons, ";")
	if !strings.Contains(reasons, "svc-b-1: container "+cb.id+" log collection failed: "+logReadKubeletInBandError) || strings.Contains(reasons, "malformed") {
		t.Fatalf("reasons %v", d.Reasons)
	}
	b := containerDiag(t, d, "svc-b-1")
	if b.Tainted || b.Covered || b.EvidenceState != LogEvidenceCollectionFailed || b.CollectionFailure != logReadKubeletInBandError ||
		len(b.Reads) != episodeLogMaxReads {
		t.Fatalf("svc-b-1 container %+v", b)
	}
	for _, rd := range b.Reads {
		if rd.Outcome != logReadKubeletInBandError || rd.StreamErrorTail != kubeletFsnotifyTrailer {
			t.Fatalf("read %+v", rd)
		}
	}
	if a := containerDiag(t, d, "svc-a-1"); a.EvidenceState != LogEvidenceObservedValue {
		t.Fatalf("the healthy container is %+v", a)
	}
}

// Each container instance carries one explicit evidence state: a silent
// but covered container is OBSERVED_ZERO, not MISSING; an instance that had
// ended before the capture is NOT_APPLICABLE; a follow that ended because
// its container really ended is OBSERVED_VALUE, not a collection failure.
func TestD7FV4010ContainerEvidenceStatesAreExplicit(t *testing.T) {
	quiet := container("containerd://q1")
	loud := container("containerd://l1", capLine(2*time.Minute, "request_complete"))
	ending := container("containerd://e1", capLine(2*time.Minute, "request_complete"))
	next := container("containerd://n1", capLine(6*time.Minute, "request_complete"))
	restarted := running("svc-q-1", "uid-q", quiet.id, longAgo)
	restarted.restarts, restarted.lastCID = 1, "containerd://q0"
	old := running("svc-e-1", "uid-e", ending.id, longAgo)
	r := startRig(t, context.Background(), map[string]*capPod{
		"svc-q-1": {current: quiet}, "svc-l-1": {current: loud}, "svc-e-1": {current: ending},
	}, restarted, running("svc-l-1", "uid-l", loud.id, longAgo), old)
	r.waitFor("follows", func() bool { return r.kube.attaches(quiet.id) > 0 && r.kube.attaches(loud.id) > 0 })
	r.replace(old, ending, running("svc-e-2", "uid-e2", next.id, capBase.Add(5*time.Minute)), next)
	res := r.finish()
	d := res.Diagnostics
	if !res.Complete || d == nil {
		t.Fatalf("capture %+v", res.Reason)
	}
	want := map[string]LogEvidenceState{
		quiet.id: LogEvidenceObservedZero, "containerd://q0": LogEvidenceNotApplicable,
		loud.id: LogEvidenceObservedValue, ending.id: LogEvidenceObservedValue, next.id: LogEvidenceObservedValue,
	}
	got := map[string]EpisodeLogContainerDiagnostic{}
	for _, p := range d.Pods {
		for _, c := range p.Containers {
			got[c.ContainerID] = c
		}
	}
	for id, state := range want {
		if got[id].EvidenceState != state {
			t.Fatalf("container %s: %+v want %s", id, got[id], state)
		}
	}
	if rd := got[ending.id].Reads; len(rd) == 0 || rd[0].Outcome != "ended_cleanly" {
		t.Fatalf("the ended container's follow: %+v", rd)
	}
}

// The detection is exact: every line of a --timestamps read starts with an
// RFC3339Nano timestamp and a space; the first one that does not, and all
// after it, are kubelet's in-band failure, bounded.
func TestD7FV4010InBandFailureDetection(t *testing.T) {
	good := capLine(2*time.Minute, "request_complete")
	if err := kubeletInBandFailure([]string{good, good}); err != nil {
		t.Fatalf("valid read flagged: %v", err)
	}
	if err := kubeletInBandFailure(nil); err != nil {
		t.Fatalf("an empty read is a read of no lines, not a failure: %v", err)
	}
	err := kubeletInBandFailure([]string{good, kubeletFsnotifyTrailer})
	ib, ok := err.(*kubeletInBandError)
	if !ok || ib.tail != kubeletFsnotifyTrailer || ib.Error() != "kubelet failed the log stream in-band" {
		t.Fatalf("trailer: %#v", err)
	}
	long := strings.Repeat("x", 4*kubectlStreamStderrTailBytes)
	if ib, ok := kubeletInBandFailure([]string{long}).(*kubeletInBandError); !ok || len(ib.tail) != kubectlStreamStderrTailBytes {
		t.Fatalf("unbounded tail: %#v", ib)
	}
	for _, bad := range []string{"2026-09-23T12:00:00Z", " {}", "not-a-time {}", "2026-09-23 12:00:00 {}"} {
		if kubeletInBandFailure([]string{good, bad, good}) == nil {
			t.Fatalf("%q is not a --timestamps record", bad)
		}
	}
}
