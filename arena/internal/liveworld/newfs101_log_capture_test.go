package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// NEW-FS1-01: the continuous, generic episode log capture.

var capBase = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

// capClock is the capture's settable clock.
type capClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *capClock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *capClock) set(t time.Time) { c.mu.Lock(); c.at = t; c.mu.Unlock() }

// capContainer is one fake container instance: the lines it logged and when
// it exits.
type capContainer struct {
	id     string
	lines  []string
	exited chan struct{}
	once   sync.Once
	// broken makes a follow of this container end with a stream error
	// instead of a clean end when it exits.
	broken bool
}

func (c *capContainer) exit() { c.once.Do(func() { close(c.exited) }) }

// capPod is the fake kubelet's view of one pod name.
type capPod struct {
	current, previous *capContainer
	followErr         error
}

// fakeKube is a fake kubectl streamer: one pod watch the test drives, and
// log follows / --previous reads served from the fake kubelet.
type fakeKube struct {
	mu         sync.Mutex
	pods       map[string]*capPod
	watch      *io.PipeWriter
	watchReady chan struct{}
	active     int
	calls      [][]string
	attached   map[string]int
	// status is the last pod object emitted per pod name: what a plain
	// "get pod <name>" returns (Finish's identity check, C10).
	status map[string]json.RawMessage
}

func newFakeKube() *fakeKube {
	return &fakeKube{pods: map[string]*capPod{}, watchReady: make(chan struct{}), attached: map[string]int{}, status: map[string]json.RawMessage{}}
}

func (k *fakeKube) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	k.mu.Lock()
	k.active++
	k.calls = append(k.calls, append([]string(nil), args...))
	k.mu.Unlock()
	defer func() { k.mu.Lock(); k.active--; k.mu.Unlock() }()

	switch {
	case args[0] == "get" && len(args) > 2 && args[1] == "pod":
		k.mu.Lock()
		obj, ok := k.status[args[2]]
		k.mu.Unlock()
		if !ok {
			return errors.New("pods not found")
		}

		return consume(bytes.NewReader(obj))
	case args[0] == "get":
		r, w := io.Pipe()
		k.mu.Lock()
		k.watch = w
		k.mu.Unlock()
		close(k.watchReady)
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-ctx.Done():
				_ = w.CloseWithError(ctx.Err())
			case <-done:
			}
		}()
		err := consume(r)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return err
	case args[0] == "logs" && args[1] == "-f":
		k.mu.Lock()
		p := k.pods[args[2]]
		if p == nil || p.current == nil || p.followErr != nil {
			k.mu.Unlock()

			return errors.New("pod not found")
		}
		c := p.current
		k.attached[c.id]++
		k.mu.Unlock()
		r, w := io.Pipe()
		go func() {
			for _, l := range c.lines {
				fmt.Fprintln(w, l)
			}
			select {
			case <-c.exited:
				if c.broken {
					_ = w.CloseWithError(errors.New("stream broke"))
				} else {
					_ = w.Close()
				}
			case <-ctx.Done():
				_ = w.CloseWithError(ctx.Err())
			}
		}()
		err := consume(r)
		_, _ = io.Copy(io.Discard, r)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return err
	case args[0] == "logs" && !slices.Contains(args, "--previous"):
		// A plain read (Finish's final read, C10): the current instance's
		// lines so far, then the read ends on its own.
		k.mu.Lock()
		p := k.pods[args[1]]
		k.mu.Unlock()
		if p == nil || p.current == nil {
			return errors.New("pod not found")
		}

		return consume(strings.NewReader(strings.Join(p.current.lines, "\n") + "\n"))
	case args[0] == "logs":
		k.mu.Lock()
		p := k.pods[args[1]]
		k.mu.Unlock()
		if p == nil || p.previous == nil {
			return errors.New("previous terminated container not found")
		}

		return consume(strings.NewReader(strings.Join(p.previous.lines, "\n") + "\n"))
	}

	return errors.New("unexpected kubectl command")
}

func (k *fakeKube) activeStreams() int { k.mu.Lock(); defer k.mu.Unlock(); return k.active }
func (k *fakeKube) attaches(id string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.attached[id]
}

// podEvent is one watch event for a runtime pod.
type podEvent struct {
	typ, name, uid       string
	created              time.Time
	restarts             int
	state                string // running | terminated | waiting
	containerID, lastCID string
	finished             time.Time // terminated: the instance's finishedAt (zero: absent)
}

func (e podEvent) json() []byte {
	status := map[string]any{"name": "arena-node", "restartCount": e.restarts, "containerID": e.containerID}
	switch e.state {
	case "running":
		status["state"] = map[string]any{"running": map[string]any{"startedAt": e.created.Format(time.RFC3339)}}
	case "terminated":
		term := map[string]any{"containerID": e.containerID}
		if !e.finished.IsZero() {
			term["finishedAt"] = e.finished.Format(time.RFC3339)
		}
		status["state"] = map[string]any{"terminated": term}
	default:
		status["state"] = map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}
	}
	if e.lastCID != "" {
		status["lastState"] = map[string]any{"terminated": map[string]any{"containerID": e.lastCID}}
	}
	b, _ := json.Marshal(map[string]any{"type": e.typ, "object": map[string]any{
		"kind":     "Pod",
		"metadata": map[string]any{"name": e.name, "uid": e.uid, "creationTimestamp": e.created.Format(time.RFC3339)},
		"spec":     map[string]any{"containers": []any{map[string]any{"name": "arena-node"}}},
		"status":   map[string]any{"containerStatuses": []any{status}},
	}})

	return b
}

// capLine is one kubectl --timestamps line of a valid runtime record.
func capLine(at time.Duration, event string) string {
	ts := capBase.Add(at).Format(time.RFC3339Nano)

	return ts + " " + strings.Replace(d4Found020RawLine(event), `{"event"`, `{"time":"`+ts+`","event"`, 1)
}

func container(id string, lines ...string) *capContainer {
	return &capContainer{id: id, lines: lines, exited: make(chan struct{})}
}

// capRig runs one capture against the fake world.
type capRig struct {
	t     *testing.T
	kube  *fakeKube
	clock *capClock
	cap   *episodeLogCapture
}

// window is [capBase+1m, capBase+13m]; the capture starts at capBase.
var (
	capStart = capBase.Add(time.Minute)
	capEnd   = capBase.Add(13 * time.Minute)
)

// startRig starts a capture over the fake world pods, whose watch first
// lists the initial pods.
func startRig(t *testing.T, ctx context.Context, pods map[string]*capPod, initial ...podEvent) *capRig {
	t.Helper()
	r := &capRig{t: t, kube: newFakeKube(), clock: &capClock{at: capBase}}
	for name, p := range pods {
		r.kube.pods[name] = p
	}
	r.cap = newEpisodeLogCapture(ctx, r.kube, "arena-ep-1", r.clock.now)
	r.cap.retryDelay, r.cap.identitySettle = time.Millisecond, time.Millisecond
	r.cap.recheckDelay = time.Millisecond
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

func (r *capRig) emit(e podEvent) {
	r.t.Helper()
	r.kube.mu.Lock()
	w := r.kube.watch
	var ev struct {
		Object json.RawMessage `json:"object"`
	}
	if json.Unmarshal(e.json(), &ev) == nil && e.typ != "DELETED" {
		r.kube.status[e.name] = ev.Object
	} else if e.typ == "DELETED" {
		delete(r.kube.status, e.name)
	}
	r.kube.mu.Unlock()
	if _, err := w.Write(append(e.json(), '\n')); err != nil {
		r.t.Fatalf("watch write: %v", err)
	}
}

// waitFor polls a condition over the capture's state.
func (r *capRig) waitFor(what string, cond func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	r.t.Fatalf("timed out waiting for %s", what)
}

func (r *capRig) covered(uid, id string) bool {
	r.cap.mu.Lock()
	defer r.cap.mu.Unlock()
	p := r.cap.pods[uid]
	if p == nil || p.containers[id] == nil {
		return false
	}

	return p.containers[id].covered
}

func (r *capRig) finish() EpisodeLogCaptureResult {
	r.t.Helper()
	r.clock.set(capEnd.Add(30 * time.Second))
	res := r.cap.Finish(capStart, capEnd)
	if n := r.kube.activeStreams(); n != 0 {
		r.t.Fatalf("%d kubectl stream(s) still running after Finish", n)
	}

	return res
}

// replace drives one pod replacement: the old container exits (its follow
// drains it), the pod terminates and is deleted, and a new pod starts.
func (r *capRig) replace(old podEvent, oldC *capContainer, next podEvent, nextC *capContainer) {
	r.t.Helper()
	r.waitFor("old follow attached", func() bool { return r.kube.attaches(oldC.id) > 0 })
	oldC.exit()
	term := old
	term.typ, term.state = "MODIFIED", "terminated"
	r.emit(term)
	del := term
	del.typ = "DELETED"
	r.emit(del)
	r.waitFor("old container covered", func() bool { return r.covered(old.uid, oldC.id) })
	r.kube.mu.Lock()
	delete(r.kube.pods, old.name)
	r.kube.pods[next.name] = &capPod{current: nextC}
	r.kube.mu.Unlock()
	r.emit(next)
	r.waitFor("new follow attached", func() bool { return r.kube.attaches(nextC.id) > 0 })
}

func running(name, uid, cid string, created time.Time) podEvent {
	return podEvent{typ: "ADDED", name: name, uid: uid, created: created, state: "running", containerID: cid}
}

var longAgo = capBase.Add(-time.Hour)

// NEW-FS1-01-A: a pod that exists for the whole window is captured, COMPLETE.
func TestNEWFS101AStablePodIsComplete(t *testing.T) {
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}}, running("svc-a-1", "uid-a", ca.id, longAgo))
	r.waitFor("follow", func() bool { return r.kube.attaches(ca.id) > 0 })
	res := r.finish()
	if !res.Complete || len(res.Lines) != 2 || !reflect.DeepEqual(res.Pods, []string{"uid-a"}) {
		t.Fatalf("stable pod: %+v", res)
	}
}

// replacementWorld runs: pod A (lines at 2m, 3m) replaced by pod B (lines
// at 5m, 11m), with an unrelated stable pod S in the same world, listed in
// either order.
func replacementWorld(t *testing.T, stableFirst bool) EpisodeLogCaptureResult {
	t.Helper()
	a := running("svc-a-1", "uid-a", "docker://a1", longAgo)
	s := running("svc-s-1", "uid-s", "docker://s1", longAgo)
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"), capLine(3*time.Minute, "downstream_call"))
	cs := container("docker://s1", capLine(4*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	cb := container("docker://b1", capLine(5*time.Minute, "request_complete"), capLine(11*time.Minute, "request_complete"))
	initial := []podEvent{a, s}
	if stableFirst {
		initial = []podEvent{s, a}
	}
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}, "svc-s-1": {current: cs}}, initial...)
	r.replace(a, ca, running("svc-a-2", "uid-b", cb.id, capBase.Add(4*time.Minute)), cb)
	r.waitFor("stable follow", func() bool { return r.kube.attaches(cs.id) > 0 })

	return r.finish()
}

// NEW-FS1-01-B and -L: an old pod logs, is replaced, the replacement logs;
// both generations are captured and the window is COMPLETE. An unrelated
// stable pod in the same world goes through the exact same algorithm.
func TestNEWFS101BReplacementWithCapturedGenerationsIsComplete(t *testing.T) {
	res := replacementWorld(t, false)
	if !res.Complete {
		t.Fatalf("POD_REPLACEMENT_WITH_CAPTURED_LOGS_COMPLETE=NO: %s", res.Reason)
	}
	if !reflect.DeepEqual(res.Pods, []string{"uid-a", "uid-b", "uid-s"}) || len(res.Lines) != 6 {
		t.Fatalf("pods %v lines %d", res.Pods, len(res.Lines))
	}
	// Both generations' lines are present, in time order.
	if !strings.Contains(res.Lines[1], `"downstream_call"`) {
		t.Fatalf("old generation lines missing or out of order: %v", res.Lines)
	}
}

// NEW-FS1-01-H: the same captured input delivered in another order yields
// the byte-identical artifact.
func TestNEWFS101HCaptureIsDeterministic(t *testing.T) {
	a, b := replacementWorld(t, false), replacementWorld(t, true)
	// The plane (completeness, lines, pods) is deterministic. The operator
	// diagnostics record how the capture ran (e.g. one or two follows of an
	// instance) and legitimately vary with scheduling (D6-LOG-01).
	a.Diagnostics, b.Diagnostics = nil, nil
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatalf("nondeterministic capture:\n%s\n%s", ja, jb)
	}
}

// NEW-FS1-01-C: a pod that logged in the window and disappeared before any
// of its logs could be captured leaves the window INCOMPLETE, whatever the
// pods existing now logged.
func TestNEWFS101CUncapturedDeletedPodIsIncomplete(t *testing.T) {
	a := running("svc-a-1", "uid-a", "docker://a1", longAgo)
	unreadable := &capPod{current: container("docker://a1", capLine(2*time.Minute, "request_complete")), followErr: errors.New("unreadable")}
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": unreadable}, a)
	del := a
	del.typ, del.state = "DELETED", "terminated"
	r.emit(del)
	cb := container("docker://b1", capLine(5*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	r.kube.mu.Lock()
	delete(r.kube.pods, "svc-a-1")
	r.kube.pods["svc-a-2"] = &capPod{current: cb}
	r.kube.mu.Unlock()
	r.emit(running("svc-a-2", "uid-b", cb.id, capBase.Add(4*time.Minute)))
	r.waitFor("replacement follow", func() bool { return r.kube.attaches(cb.id) > 0 })
	res := r.finish()
	if res.Complete || !strings.Contains(res.Reason, "svc-a-1") {
		t.Fatalf("POD_REPLACEMENT_WITH_MISSING_LOGS_COMPLETE=YES: %+v", res)
	}
	if len(res.Lines) != 2 {
		t.Fatalf("the replacement's real lines must still be reported: %v", res.Lines)
	}
}

// NEW-FS1-01-D: several sequential replacements, and a container restart
// inside the last pod whose instance ended without a followed end (read
// whole with --previous), are all captured: COMPLETE.
func TestNEWFS101DMultipleReplacementsAreAllCaptured(t *testing.T) {
	c1 := container("docker://c1", capLine(2*time.Minute, "request_complete"))
	c2 := container("docker://c2", capLine(4*time.Minute, "request_complete"))
	c3 := container("docker://c3", capLine(6*time.Minute, "request_complete"))
	c3.broken = true
	c4 := container("docker://c4", capLine(9*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
	p1 := running("svc-a-1", "uid-1", c1.id, longAgo)
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: c1}}, p1)
	p2 := running("svc-a-2", "uid-2", c2.id, capBase.Add(3*time.Minute))
	r.replace(p1, c1, p2, c2)
	p3 := running("svc-a-3", "uid-3", c3.id, capBase.Add(5*time.Minute))
	r.replace(p2, c2, p3, c3)
	// c3's follow breaks when it crashes, and it restarts as c4: c3 is read
	// whole with --previous.
	r.kube.mu.Lock()
	r.kube.pods["svc-a-3"].followErr = errors.New("container restarting")
	r.kube.pods["svc-a-3"].previous = c3
	r.kube.mu.Unlock()
	c3.exit()
	r.kube.mu.Lock()
	r.kube.pods["svc-a-3"].current, r.kube.pods["svc-a-3"].followErr = c4, nil
	r.kube.mu.Unlock()
	r.emit(podEvent{typ: "MODIFIED", name: "svc-a-3", uid: "uid-3", created: capBase.Add(5 * time.Minute), restarts: 1,
		state: "running", containerID: c4.id, lastCID: c3.id})
	r.waitFor("c3 covered", func() bool { return r.covered("uid-3", c3.id) })
	// The capture itself must attribute a follow to c4 (a re-follow issued
	// as c3 restarted may have been bound to c4 under c3's name and is
	// aborted once c3 is proven whole).
	r.waitFor("c4 followed", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return r.cap.pods["uid-3"].following == c4.id
	})
	res := r.finish()
	if !res.Complete || len(res.Lines) != 5 || !reflect.DeepEqual(res.Pods, []string{"uid-1", "uid-2", "uid-3"}) {
		t.Fatalf("MULTI_REPLACEMENT_LOG_CONTINUITY=NO: %+v", res)
	}
}

// NEW-FS1-01-E: one observed instance without coverage (a restart that was
// never observed) makes the window INCOMPLETE, even with every other pod
// captured.
func TestNEWFS101EOneUncoveredInstanceIsIncomplete(t *testing.T) {
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"))
	cb := container("docker://b1", capLine(3*time.Minute, "request_complete"))
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}, "svc-b-1": {current: cb}},
		running("svc-a-1", "uid-a", ca.id, longAgo), running("svc-b-1", "uid-b", cb.id, longAgo))
	r.waitFor("follows", func() bool { return r.kube.attaches(ca.id) > 0 && r.kube.attaches(cb.id) > 0 })
	// svc-b-1 restarted twice between two observations.
	r.emit(podEvent{typ: "MODIFIED", name: "svc-b-1", uid: "uid-b", created: longAgo, restarts: 2, state: "running",
		containerID: "docker://b3", lastCID: "docker://b2"})
	r.waitFor("restart observed", func() bool {
		r.cap.mu.Lock()
		defer r.cap.mu.Unlock()
		return r.cap.pods["uid-b"].skippedRestart
	})
	res := r.finish()
	if res.Complete || !strings.Contains(res.Reason, "svc-b-1") {
		t.Fatalf("an uncovered instance was COMPLETE: %+v", res)
	}
}

// NEW-FS1-01-F: discovery continuity breaking (the watch ends, or reports an
// error) leaves the window INCOMPLETE.
func TestNEWFS101FDiscoveryBreakIsIncomplete(t *testing.T) {
	for name, brk := range map[string]func(w *io.PipeWriter){
		"watch ended": func(w *io.PipeWriter) { _ = w.Close() },
		"watch error": func(w *io.PipeWriter) { _, _ = w.Write([]byte(`{"type":"ERROR","object":{"kind":"Status"}}` + "\n")) },
	} {
		ca := container("docker://a1", capLine(2*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
		r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}}, running("svc-a-1", "uid-a", ca.id, longAgo))
		r.waitFor("follow", func() bool { return r.kube.attaches(ca.id) > 0 })
		r.kube.mu.Lock()
		w := r.kube.watch
		r.kube.mu.Unlock()
		brk(w)
		r.waitFor("continuity lost", func() bool { r.cap.mu.Lock(); defer r.cap.mu.Unlock(); return r.cap.lost != "" })
		if res := r.finish(); res.Complete {
			t.Fatalf("%s: COMPLETE after discovery broke", name)
		}
	}
}

// A capture that started after the window opened, or stopped before it
// closed, cannot prove the window; a capture finishes once.
func TestNEWFS101CaptureMustSpanTheWindow(t *testing.T) {
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"))
	r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}}, running("svc-a-1", "uid-a", ca.id, longAgo))
	r.waitFor("follow", func() bool { return r.kube.attaches(ca.id) > 0 })
	r.clock.set(capEnd.Add(-time.Minute))
	if res := r.cap.Finish(capStart, capEnd); res.Complete || !strings.Contains(res.Reason, "stopped before") {
		t.Fatalf("early stop: %+v", res)
	}
	if res := r.cap.Finish(capStart, capEnd); res.Complete {
		t.Fatal("a second Finish produced a result")
	}

	late := &capRig{t: t, kube: newFakeKube(), clock: &capClock{at: capStart.Add(time.Second)}}
	late.kube.pods["svc-a-1"] = &capPod{current: container("docker://a1", capLine(2*time.Minute, "request_complete"))}
	late.cap = newEpisodeLogCapture(context.Background(), late.kube, "arena-ep-1", late.clock.now)
	errc := make(chan error, 1)
	go func() { errc <- late.cap.start() }()
	<-late.kube.watchReady
	late.emit(running("svc-a-1", "uid-a", "docker://a1", longAgo))
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	late.waitFor("follow", func() bool { return late.kube.attaches("docker://a1") > 0 })
	if res := late.finish(); res.Complete || !strings.Contains(res.Reason, "started after") {
		t.Fatalf("capture started after the window opened: %+v", res)
	}
}

// NEW-FS1-01-G and -K: every episode runs the same capture, scoped by the
// world's operational membership only. The kubectl commands of a healthy
// world and of a replacement world are the same commands (the pod watch
// over the owned selector, follows of whatever runtime pods exist); nothing
// in the capture's inputs or source can name a scenario, arm, fault or
// target.
func TestNEWFS101GKCaptureScopeIsWorldMembershipOnly(t *testing.T) {
	commands := func(replace bool) map[string]bool {
		ca := container("docker://a1", capLine(2*time.Minute, "request_complete"), capLine(12*time.Minute, "request_complete"))
		a := running("svc-a-1", "uid-a", ca.id, longAgo)
		r := startRig(t, context.Background(), map[string]*capPod{"svc-a-1": {current: ca}}, a)
		if replace {
			r.replace(a, ca, running("svc-a-1", "uid-b", "docker://b1", capBase.Add(3*time.Minute)),
				container("docker://b1", capLine(4*time.Minute, "request_complete")))
		} else {
			r.waitFor("follow", func() bool { return r.kube.attaches(ca.id) > 0 })
		}
		if res := r.finish(); !res.Complete {
			t.Fatalf("replace=%v: %s", replace, res.Reason)
		}
		out := map[string]bool{}
		r.kube.mu.Lock()
		defer r.kube.mu.Unlock()
		for _, c := range r.kube.calls {
			out[strings.Join(c, " ")] = true
		}

		return out
	}
	healthy, replaced := commands(false), commands(true)
	since := capBase.Format(time.RFC3339Nano)
	watch := "get pods -n arena-ep-1 -l " + episodeOwnedPodSelector + " --watch --output-watch-events --output json"
	follow := "logs -f svc-a-1 -n arena-ep-1 -c arena-node --timestamps --since-time " + since
	for _, cmds := range []map[string]bool{healthy, replaced} {
		if !cmds[watch] || !cmds[follow] {
			t.Fatalf("LOG_CAPTURE_ARM_DEPENDENCE: commands %v", cmds)
		}
		for c := range cmds {
			if c != watch && c != follow {
				t.Fatalf("unexpected capture command %q", c)
			}
		}
	}
	src, err := os.ReadFile(filepath.Join(".", "episode_log_capture.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"episodeharness", "evaluator", "internal/fault", "Scenario", "FaultID", "ProviderRef", "Relationship", "Arm"} {
		if strings.Contains(string(src), banned) {
			t.Fatalf("LOG_CAPTURE_FAULT_TARGET_DEPENDENCE: the capture references %q", banned)
		}
	}
}

// NEW-FS1-01-I: cancelling the episode ends every capture worker and kubectl
// stream; Stop is idempotent; a cancelled capture is never COMPLETE.
func TestNEWFS101ICancellationLeavesNoWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ca := container("docker://a1", capLine(2*time.Minute, "request_complete"))
	r := startRig(t, ctx, map[string]*capPod{"svc-a-1": {current: ca}}, running("svc-a-1", "uid-a", ca.id, longAgo))
	r.waitFor("follow", func() bool { return r.kube.attaches(ca.id) > 0 })
	cancel()
	r.waitFor("streams ended", func() bool { return r.kube.activeStreams() == 0 })
	r.cap.Stop()
	r.cap.Stop()
	if n := r.kube.activeStreams(); n != 0 {
		t.Fatalf("%d stream(s) left", n)
	}
	if res := r.cap.Finish(capStart, capEnd); res.Complete {
		t.Fatal("a cancelled capture was COMPLETE")
	}
}

// NEW-FS1-01-I (process): the production streamer's kubectl process is
// killed and reaped when the capture's context ends, and a stream without
// an explicit context is refused.
func TestNEWFS101IProductionStreamerReapsItsProcess(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho line\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var got []string
	go func() {
		done <- execKubectlStreamer{binary: bin, contextName: "kind-test"}.Stream(ctx, scanLines(&got), "logs", "-f", "x")
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("stream err %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the kubectl process was not killed on cancellation")
	}
	if len(got) != 1 || got[0] != "line" {
		t.Fatalf("lines %v", got)
	}
	var none []string
	if err := (execKubectlStreamer{binary: bin}).Stream(context.Background(), scanLines(&none), "x"); err == nil {
		t.Fatal("a stream without an explicit context was started")
	}
}

// NEW-FS1-01-J: the captured plane adds no pod, container or capture
// identity to the lines; the projected BrainView carries none of it.
func TestNEWFS101JCaptureLeaksNothingIntoTheBrainView(t *testing.T) {
	res := replacementWorld(t, false)
	lines := make([][]byte, 0, len(res.Lines))
	for _, l := range res.Lines {
		lines = append(lines, []byte(l))
	}
	view, err := brainview.Build(brainview.Input{
		Window: brainview.Window{Start: capStart, End: capEnd},
		Logs:   brainview.LogInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Lines: lines},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := brainview.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Logs) == 0 {
		t.Fatal("vacuous leak check")
	}
	for _, banned := range []string{"uid-a", "uid-b", "uid-s", "docker://", "svc-a-1", "svc-a-2", "generation", "replacement"} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("LOG_CAPTURE_BRAINVIEW_LEAK: BrainView carries %q", banned)
		}
	}
}
