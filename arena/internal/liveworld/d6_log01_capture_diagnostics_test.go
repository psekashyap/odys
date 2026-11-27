package liveworld

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// D6-LOG-01: the continuous log capture records exactly why its plane is or
// is not complete. Diagnostics never change completeness.

// d6Log01Streamer wraps the fake kubelet: follows of the named pods fail as
// a real kubectl would (non-zero exit, stderr), every time.
type d6Log01Streamer struct {
	*fakeKube
	failFollow map[string]*kubectlStreamError
}

func (s *d6Log01Streamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if len(args) > 2 && args[0] == "logs" && args[1] == "-f" {
		if e, ok := s.failFollow[args[2]]; ok {
			return e
		}
	}

	return s.fakeKube.Stream(ctx, consume, args...)
}

func d6Log01Rig(t *testing.T, streamer kubectlStreamer, kube *fakeKube, pods map[string]*capPod, initial ...podEvent) *capRig {
	t.Helper()
	r := &capRig{t: t, kube: kube, clock: &capClock{at: capBase}}
	for name, p := range pods {
		r.kube.pods[name] = p
	}
	r.cap = newEpisodeLogCapture(context.Background(), streamer, "arena-ep-1", r.clock.now)
	r.cap.retryDelay, r.cap.identitySettle = time.Millisecond, time.Millisecond
	errc := make(chan error, 1)
	go func() { errc <- r.cap.start() }()
	<-r.kube.watchReady
	for _, e := range initial {
		r.emit(e)
	}
	if err := <-errc; err != nil {
		t.Fatalf("start: %v", err)
	}

	return r
}

func TestD6LOG01CompleteCaptureRecordsCountsBytesAndLimits(t *testing.T) {
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	cb := container("docker://b1", capLine(3*time.Minute, "request_complete"))
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}, "svc-b-1": {current: cb}},
		running("svc-a-1", "uid-a", ca.id, longAgo), running("svc-b-1", "uid-b", cb.id, longAgo))
	r.waitFor("follows", func() bool { return r.kube.attaches(ca.id) > 0 && r.kube.attaches(cb.id) > 0 })
	res := r.finish()
	d := res.Diagnostics
	if !res.Complete || d == nil || !d.Complete || len(d.Reasons) != 0 {
		t.Fatalf("complete capture: %+v diag %+v", res, d)
	}
	wantBytes := linesBytes(ca.lines) + linesBytes(cb.lines)
	if d.Totals.PodsObserved != 2 || d.Totals.ContainersObserved != 2 || d.Totals.ContainersCovered != 2 ||
		d.Totals.ContainersUncovered != 0 || d.Totals.TotalLines != 3 || d.Totals.TotalBytes != wantBytes {
		t.Fatalf("totals %+v want bytes %d", d.Totals, wantBytes)
	}
	if d.Limits.MaxReadsPerInstance != episodeLogMaxReads || d.Limits.MaxLineBytes != episodeLogMaxLineBytes || d.Watch.Events["ADDED"] != 2 {
		t.Fatalf("limits %+v watch %+v", d.Limits, d.Watch)
	}
	for _, p := range d.Pods {
		if len(p.Containers) != 1 || p.Bytes == 0 || len(p.Containers[0].Reads) == 0 || (p.Containers[0].Reads[0].Outcome != "ran_to_capture_stop" && p.Containers[0].Reads[0].Outcome != "canceled_at_capture_stop") {
			t.Fatalf("pod %+v", p)
		}
	}
}

func TestD6LOG01FailedFollowsRecordExitCodeAndStderr(t *testing.T) {
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"))
	cb := container("docker://b1", capLine(3*time.Minute, "request_complete"))
	kube := newFakeKube()
	s := &d6Log01Streamer{fakeKube: kube, failFollow: map[string]*kubectlStreamError{
		"svc-b-1": {exitCode: 1, stderrTail: "error: failed to watch file: too many open files"},
	}}
	r := d6Log01Rig(t, s, kube, map[string]*capPod{"svc-a-1": {current: ca}, "svc-b-1": {current: cb}},
		running("svc-a-1", "uid-a", ca.id, longAgo), running("svc-b-1", "uid-b", cb.id, longAgo))
	r.waitFor("follow a", func() bool { return r.kube.attaches(ca.id) > 0 })
	r.waitFor("follows of b exhausted", func() bool {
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
	if res.Complete || d == nil || d.Complete || d.Totals.ContainersUncovered != 1 || d.Totals.ReadErrors < episodeLogMaxReads {
		t.Fatalf("result %+v diag totals %+v", res, d.Totals)
	}
	var b EpisodeLogContainerDiagnostic
	for _, p := range d.Pods {
		if p.Name == "svc-b-1" {
			b = p.Containers[0]
		}
	}
	if b.Covered || b.Follows != episodeLogMaxReads || len(b.Reads) != episodeLogMaxReads {
		t.Fatalf("svc-b-1 container %+v", b)
	}
	for _, rd := range b.Reads {
		if rd.Outcome != "kubectl_exit_nonzero" || rd.ExitCode == nil || *rd.ExitCode != 1 || !strings.Contains(rd.StderrTail, "too many open files") {
			t.Fatalf("read %+v", rd)
		}
	}
	if !strings.Contains(strings.Join(d.Reasons, ";"), "svc-b-1") {
		t.Fatalf("reasons %v", d.Reasons)
	}
	// The error crossing the boundary is still fixed text.
	if (&kubectlStreamError{exitCode: 1, stderrTail: "secret"}).Error() != "kubectl stream failed" {
		t.Fatal("stderr leaked into the error message")
	}
}

// d6Log02LongLineStreamer serves one follow whose second line exceeds the
// line bound, then keeps the stream open until canceled, as kubectl -f does.
type d6Log02LongLineStreamer struct {
	*fakeKube
	pod  string
	good string
}

func (s *d6Log02LongLineStreamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if len(args) > 2 && args[0] == "logs" && args[1] == "-f" && args[2] == s.pod {
		s.fakeKube.mu.Lock()
		s.fakeKube.attached["long"]++
		s.fakeKube.mu.Unlock()
		r, w := io.Pipe()
		go func() {
			_, _ = io.WriteString(w, s.good+"\n"+strings.Repeat("x", episodeLogMaxLineBytes+1)+"\n"+s.good+"\n")
			<-ctx.Done()
			_ = w.CloseWithError(ctx.Err())
		}()
		err := consume(r)
		_, _ = io.Copy(io.Discard, r)
		// Production ordering: the consumer's failure wins (D6-LOG-02).
		if err != nil {
			return err
		}

		return ctx.Err()
	}

	return s.fakeKube.Stream(ctx, consume, args...)
}

// D6-LOG-02: a follow that hit an over-long line stopped consuming; it must
// not be taken as coverage to the capture's stop (it would silently drop
// every later line). It is recorded as line_too_long and INCOMPLETE.
func TestD6LOG02OverlongLineIsNeverSilentCoverage(t *testing.T) {
	good := capLine(2*time.Minute, "request_complete")
	ca := container("docker://a1", good)
	kube := newFakeKube()
	s := &d6Log02LongLineStreamer{fakeKube: kube, pod: "svc-a-1", good: good}
	r := d6Log01Rig(t, s, kube, map[string]*capPod{"svc-a-1": {current: ca}}, running("svc-a-1", "uid-a", ca.id, longAgo))
	r.waitFor("follow", func() bool { return r.kube.attaches("long") > 0 })
	res := r.finish()
	if res.Complete {
		t.Fatalf("a follow truncated by an over-long line was COMPLETE: %+v", res)
	}
	if res.Diagnostics.Totals.LineTooLong == 0 || res.Diagnostics.Totals.ContainersUncovered != 1 {
		t.Fatalf("totals %+v", res.Diagnostics.Totals)
	}
}

func TestD6LOG01BrokenWatchIsRecorded(t *testing.T) {
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"))
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}}, running("svc-a-1", "uid-a", ca.id, longAgo))
	r.waitFor("follow", func() bool { return r.kube.attaches(ca.id) > 0 })
	r.kube.mu.Lock()
	w := r.kube.watch
	r.kube.mu.Unlock()
	_, _ = w.Write([]byte(`{"type":"ERROR","object":{"kind":"Status"}}` + "\n"))
	r.waitFor("lost", func() bool { r.cap.mu.Lock(); defer r.cap.mu.Unlock(); return r.cap.lost != "" })
	res := r.finish()
	d := res.Diagnostics
	if res.Complete || d.Watch.Events["ERROR"] != 1 || d.Watch.Lost == "" {
		t.Fatalf("watch %+v", d.Watch)
	}
}

// The session writes the record under the log root with the canonical
// artifact name, once.
func TestD6LOG01SessionWritesTheDiagnosticsArtifact(t *testing.T) {
	root := t.TempDir()
	s := &EpisodeSession{spec: EpisodeSpec{EpisodeID: "ep-0123456789abcdef0123"}, deps: Dependencies{logDiagnosticsRoot: root}}
	d := &EpisodeLogCaptureDiagnostics{SchemaVersion: episodeLogCaptureDiagnosticsSchema, Reasons: []string{"x"}}
	if err := s.RecordLogCaptureDiagnostics(EpisodeCaptureFinal, d); err != nil {
		t.Fatal(err)
	}
	name, _ := episodeArtifactName("ep-0123456789abcdef0123", EpisodeCaptureFinal, "log-capture-diagnostics")
	raw, err := os.ReadFile(filepath.Join(root, "episodes", name))
	if err != nil {
		t.Fatal(err)
	}
	var back EpisodeLogCaptureDiagnostics
	if err := json.Unmarshal(raw, &back); err != nil || back.Reasons[0] != "x" {
		t.Fatalf("round trip: %v %+v", err, back)
	}
	if err := s.RecordLogCaptureDiagnostics(EpisodeCaptureFinal, d); err == nil {
		t.Fatal("the artifact was overwritten")
	}
	none := &EpisodeSession{spec: s.spec}
	if err := none.RecordLogCaptureDiagnostics(EpisodeCaptureFinal, d); err != nil {
		t.Fatalf("no root must record nothing without error: %v", err)
	}
}
