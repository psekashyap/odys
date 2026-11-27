package liveworld

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// Continuous episode log capture (NEW-FS1-01).
//
// kubectl can only read the logs of containers that still exist, so a log
// read taken after the window closes cannot see a pod that was replaced or
// deleted during it. The capture therefore runs for the whole fixed
// observation window, for EVERY episode, with one generic mechanism:
//
//	DISCOVER  one pod watch over the world's owned runtime pods (the same
//	          arena.aiops/owned selector and arena-node container every
//	          other episode read uses): every pod UID and every container
//	          instance that exists during the window is observed, including
//	          pods that are created and deleted between any two reads.
//	CAPTURE   every runtime container instance is followed while it runs
//	          (kubectl logs -f, which drains the container until it exits,
//	          so a deleted or crashed instance's last lines are kept), and an
//	          instance that ended without a followed end is read whole with
//	          --previous while its pod still exists.
//	FINALIZE  the capture stops at or after the window end; the result is
//	          the lines of every instance, deduplicated per instance, sorted
//	          deterministically, with a completeness proof: every instance
//	          observed in the window has proven coverage, discovery never
//	          broke and started before the window opened. Anything unproven
//	          is INCOMPLETE.
//
// Nothing here knows the episode's scenario, arm, fault or target: the scope
// is the world's operational membership only. The capture is read-only, is
// owned by one episode, and every worker and kubectl process it starts ends
// with Finish or Stop (or its context).

// kubectlStreamer runs one long-lived read-only kubectl command, handing
// its standard output to consume while the process runs. It returns nil
// only when the process exited cleanly and consume accepted all of it.
type kubectlStreamer interface {
	Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error
}

// execKubectlStreamer is the production streamer: the kubectl binary with
// an explicit context. Stderr is discarded (never surfaced), and the process
// is killed when ctx ends and always reaped before Stream returns.
type execKubectlStreamer struct {
	binary      string
	contextName string
}

func (s execKubectlStreamer) Stream(ctx context.Context, consume func(io.Reader) error, args ...string) error {
	if ctx == nil || consume == nil {
		return errors.New("kubectl stream context and consumer are required")
	}
	if s.contextName == "" || strings.TrimSpace(s.contextName) != s.contextName {
		return errors.New("kubectl stream requires an explicit context")
	}
	binary := s.binary
	if binary == "" {
		binary = "kubectl"
	}
	command := exec.CommandContext(ctx, binary, append([]string{"--context", s.contextName}, args...)...)
	stderr := &boundedTail{limit: kubectlStreamStderrTailBytes}
	command.Stderr = stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		return errors.New("kubectl stream pipe")
	}
	if err := command.Start(); err != nil {
		return errors.New("start kubectl stream")
	}
	consumeErr := consume(stdout)
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := command.Wait()
	switch {
	case consumeErr != nil:
		// A consumer failure (an over-long line) is reported even when the
		// stream was later canceled: masking it as a cancellation made a
		// follow that stopped consuming look like one that read to the
		// capture's stop (D6-LOG-02).
		return consumeErr
	case ctx.Err() != nil:
		return fmt.Errorf("kubectl stream canceled: %w", ctx.Err())
	case waitErr != nil:
		// Never include stderr or the process error text in the error
		// message; the bounded tail is kept only for the operator-side
		// capture diagnostics (D6-LOG-01).
		exit := -1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exit = exitErr.ExitCode()
		}

		return &kubectlStreamError{exitCode: exit, stderrTail: stderr.String()}
	}

	return nil
}

// kubectlStreamStderrTailBytes bounds the stderr kept per failed stream.
const kubectlStreamStderrTailBytes = 512

// kubectlStreamError is a failed kubectl stream. Its message is fixed; the
// exit code and bounded stderr tail are diagnostics only.
type kubectlStreamError struct {
	exitCode   int
	stderrTail string
}

func (e *kubectlStreamError) Error() string { return "kubectl stream failed" }

// boundedTail keeps the last limit bytes written to it.
type boundedTail struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (b *boundedTail) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.limit; over > 0 {
		b.buf = append([]byte(nil), b.buf[over:]...)
	}

	return len(p), nil
}

func (b *boundedTail) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return strings.TrimSpace(string(b.buf))
}

// errLogLineTooLong is a log line over episodeLogMaxLineBytes: the read
// is refused, never truncated.
var errLogLineTooLong = errors.New("read runtime container log")

// kubeletInBandError is a log read kubelet failed after it had already
// answered (D7-FV4-010). Kubelet's container-log endpoint streams the lines
// it reads with status 200, so a later failure of the same read -- in a
// follow, creating the fsnotify watcher it waits on ("failed to create
// fsnotify watcher: too many open files" once the node's inotify instances
// are exhausted) -- can only be appended to the body as plain text. kubectl
// prints it to stdout and exits 0. The read is a collection failure: not an
// end of the stream, and none of its lines are log content.
type kubeletInBandError struct {
	// lines and bytes are what the read delivered before the failure;
	// tail is the bounded failure text. Operator diagnostics only.
	lines int
	bytes int64
	tail  string
}

func (e *kubeletInBandError) Error() string { return "kubelet failed the log stream in-band" }

// kubeletInBandFailure returns the in-band kubelet failure of a
// `--timestamps` read, or nil. Kubelet prefixes every container log line it
// writes with its RFC3339Nano timestamp and a space, so the first line
// without one, and everything after it, is not the container's.
func kubeletInBandFailure(lines []string) error {
	for i, line := range lines {
		if sep := strings.IndexByte(line, ' '); sep > 0 {
			if _, err := time.Parse(time.RFC3339Nano, line[:sep]); err == nil {
				continue
			}
		}
		tail := &boundedTail{limit: kubectlStreamStderrTailBytes}
		_, _ = tail.Write([]byte(strings.Join(lines[i:], "\n")))

		return &kubeletInBandError{lines: i, bytes: linesBytes(lines[:i]), tail: tail.String()}
	}

	return nil
}

// screenRead applies kubeletInBandFailure to a read that kubectl reported
// as clean or that the capture canceled: such a read is a failure, and its
// lines are dropped. Any other failure is already reported as one.
func screenRead(lines []string, err error) ([]string, error) {
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return lines, err
	}
	if inBand := kubeletInBandFailure(lines); inBand != nil {
		return nil, inBand
	}

	return lines, err
}

// Capture bounds.
const (
	// episodeLogCaptureStartTimeout bounds how long starting a capture
	// waits for the pod watch to report the world's pods.
	episodeLogCaptureStartTimeout = 30 * time.Second
	// episodeLogMaxReads bounds follow attaches and --previous reads per
	// container instance.
	episodeLogMaxReads = 8
	// episodeLogRetryDelay separates re-reads of one instance.
	episodeLogRetryDelay = 2 * time.Second
	// episodeLogRecheckDelay is how long a clean follow end seen while the
	// status still said running waits for the status to catch up before the
	// instance is followed again (LOGCAP-ROLLOUT-1). A re-follow re-reads
	// from the capture's horizon, so waiting loses no line.
	episodeLogRecheckDelay = 10 * time.Second
	// episodeLogMaxLineBytes bounds one captured log line.
	episodeLogMaxLineBytes = 1 << 20
	// episodeLogFinalReadTimeout bounds, all together, the final plain reads
	// Finish takes of instances a stop-cancelled re-follow could not prove
	// (C9 review MINOR-1).
	episodeLogFinalReadTimeout = 10 * time.Second
	// episodeLogIdentityTimeout bounds each of the three live identity
	// checks of a final read (before, after, after the settle);
	// episodeLogIdentitySettle is how long an instance's identity must stay
	// unchanged after the read (kubelet serves a restarted container before
	// its status reaches the API server). The reads run concurrently, so
	// Finish waits at most about 3 x 5 s + 10 s + 2 s = 27 s for them.
	episodeLogIdentityTimeout = 5 * time.Second
	episodeLogIdentitySettle  = 2 * time.Second
)

// EpisodeLogCaptureResult is one window's continuously captured log plane.
type EpisodeLogCaptureResult struct {
	// Complete: every runtime container instance observed in the window
	// has proven coverage (see Finish).
	Complete bool
	// Reason says why the capture is not complete. Diagnostic only.
	Reason string
	// Lines are the application log lines inside the window, in the
	// deterministic order (timestamp, pod UID, container, ordinal).
	Lines []string
	// Pods are the UIDs of every runtime pod observed in the window, when
	// the capture is complete.
	Pods []string
	// Diagnostics is the operator-side record of the capture (D6-LOG-01).
	// It never changes Complete.
	Diagnostics *EpisodeLogCaptureDiagnostics
}

// EpisodeLogCapturer is one episode's running log capture.
type EpisodeLogCapturer interface {
	// Finish stops the capture (it must be called at or after the window
	// end) and returns the window's lines and completeness. It can be
	// called once.
	Finish(windowStart, windowEnd time.Time) EpisodeLogCaptureResult
	// Stop ends every worker and process without a result. It is
	// idempotent and safe after Finish.
	Stop()
}

// logContainer is one container instance (pod UID + containerID).
type logContainer struct {
	// lines are the raw `--timestamps` lines of the best read; previous
	// marks them as a whole read of the terminated instance.
	lines    []string
	previous bool
	// covered: the instance's lines are proven complete, through its own
	// end or through the capture's stop.
	covered bool
	// pendingEnd: a follow of this instance ended cleanly; its end is
	// confirmed once the pod's status shows the instance ended.
	pendingEnd bool
	// cleanEndAt is when the latest follow of this instance ended cleanly
	// (LOGCAP-ROLLOUT-1). A clean end seen while the status still said
	// running is retried; if that retry fails because the pod is gone, the
	// clean end still covers the instance once the pod's own status shows
	// it terminated no later than cleanEndAt.
	cleanEndAt time.Time
	// cleanLines is how many lines the instance had when that follow ended
	// cleanly; a later read that found more proves the end was premature.
	cleanLines int
	// recheckPending: a clean end seen while the status still said running
	// waits one recheck delay for the status to catch up (recheck).
	recheckPending bool
	// finalRead: a re-follow (after a clean end or a failed follow) ran
	// until Finish stopped it,
	// which does not prove it replayed the backlog; Finish reads the
	// instance once more, whole from the horizon (finalReads).
	finalRead bool
	// endSeenRunning: the pending clean end was seen while the status said
	// the instance still ran, so only a terminated status whose finishedAt
	// is no later than the clean end confirms it (C7 review MAJOR-1).
	endSeenRunning bool
	// coveredBy names a coverage proven other than by the pod status
	// confirming a pending end, a whole --previous read or a follow to the
	// capture's stop (diagnostics; LOGCAP-ROLLOUT-1).
	coveredBy string
	// tainted: two reads disagreed; the instance is not covered.
	tainted bool
	// follows and previousReads count the reads of this instance.
	follows, previousReads int
	// beforeCapture: the instance had already ended when the pod was first
	// observed at capture start; it holds no in-window line.
	beforeCapture bool
	// reads records every follow / --previous read (diagnostics only).
	reads []EpisodeLogReadDiagnostic
	// inWindow is the number of the instance's lines inside the window,
	// set by Finish (diagnostics only).
	inWindow int
}

// LogEvidenceState is the explicit evidence state of one container
// instance's window log (D7-FV4-010), in the Factory-v4 completeness
// vocabulary. A silent covered instance is OBSERVED_ZERO, not MISSING; an
// instance a read failed for is COLLECTION_FAILED, not malformed content;
// an instance that ended before the capture is NOT_APPLICABLE. Only
// OBSERVED_VALUE, OBSERVED_ZERO and NOT_APPLICABLE are proven coverage.
type LogEvidenceState string

const (
	LogEvidenceObservedValue    LogEvidenceState = "OBSERVED_VALUE"
	LogEvidenceObservedZero     LogEvidenceState = "OBSERVED_ZERO"
	LogEvidenceMissing          LogEvidenceState = "MISSING"
	LogEvidenceNotApplicable    LogEvidenceState = "NOT_APPLICABLE"
	LogEvidenceCollectionFailed LogEvidenceState = "COLLECTION_FAILED"
)

// logFailureReadsDisagree is the collection failure of a tainted instance.
const logFailureReadsDisagree = "reads_disagree"

// evidence classifies the instance. An unproven instance whose last read
// failed is COLLECTION_FAILED with that read's outcome; one with no failed
// last read (never read, or an unconfirmed end) is MISSING.
func (lc *logContainer) evidence() (LogEvidenceState, string) {
	switch {
	case lc.beforeCapture:
		return LogEvidenceNotApplicable, ""
	case lc.covered && !lc.tainted && lc.inWindow == 0:
		return LogEvidenceObservedZero, ""
	case lc.covered && !lc.tainted:
		return LogEvidenceObservedValue, ""
	case lc.tainted:
		return LogEvidenceCollectionFailed, logFailureReadsDisagree
	}
	if n := len(lc.reads); n > 0 && !cleanReadOutcome(lc.reads[n-1].Outcome) {
		return LogEvidenceCollectionFailed, lc.reads[n-1].Outcome
	}

	return LogEvidenceMissing, ""
}

// logPod is one runtime pod as the watch last reported it.
type logPod struct {
	uid, name string
	// current is the containerID of the arena-node container the status
	// names now; running / terminated describe its state; last is the
	// containerID of the previously terminated instance.
	current             string
	running, terminated bool
	// finishedAt is the terminated current instance's own finish time.
	finishedAt time.Time
	last       string
	restarts   int
	deleted    bool
	containers map[string]*logContainer
	// following / previousBusy: a follow or --previous read is running.
	// abortFollow cancels the running follow; followAborted marks a follow
	// cancelled because its instance was proven by a whole read.
	following      string
	abortFollow    context.CancelFunc
	followAborted  bool
	previousBusy   bool
	skippedRestart bool
}

func (p *logPod) container(id string) *logContainer {
	c, ok := p.containers[id]
	if !ok {
		c = &logContainer{}
		p.containers[id] = c
	}

	return c
}

// episodeLogCapture is the running capture.
type episodeLogCapture struct {
	streamer     kubectlStreamer
	namespace    string
	now          func() time.Time
	retryDelay   time.Duration
	recheckDelay time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// parent is the episode's context: it still bounds Finish's final reads
	// once ctx is cancelled; finalReadTimeout bounds the reads together and
	// each identity check has its own bound (episodeLogIdentityTimeout).
	parent           context.Context
	finalReadTimeout time.Duration
	identitySettle   time.Duration

	mu sync.Mutex
	// since is the read horizon: the instant the pod watch had reported
	// the world, at or before which every instance's reads begin.
	since     time.Time
	pods      map[string]*logPod
	lost      string
	stopping  bool
	finished  bool
	stoppedAt time.Time
	firstSeen chan struct{}
	firstOnce sync.Once

	// Watch diagnostics (D6-LOG-01).
	watchEvents     map[string]int
	watchDecodeErrs int
	watchEndErr     string
}

// startEpisodeLogCapture starts the pod watch and returns once the watch has
// reported the world's pods, so discovery is continuous from that instant.
func startEpisodeLogCapture(
	ctx context.Context,
	streamer kubectlStreamer,
	namespace string,
	now func() time.Time,
) (*episodeLogCapture, error) {
	if ctx == nil || streamer == nil || now == nil {
		return nil, errors.New("episode log capture context, streamer and clock are required")
	}
	if namespace == "" || strings.TrimSpace(namespace) != namespace {
		return nil, errors.New("episode log capture namespace is invalid")
	}
	c := newEpisodeLogCapture(ctx, streamer, namespace, now)
	if err := c.start(); err != nil {
		return nil, err
	}

	return c, nil
}

func newEpisodeLogCapture(ctx context.Context, streamer kubectlStreamer, namespace string, now func() time.Time) *episodeLogCapture {
	cctx, cancel := context.WithCancel(ctx)

	return &episodeLogCapture{
		streamer: streamer, namespace: namespace, now: now, retryDelay: episodeLogRetryDelay, recheckDelay: episodeLogRecheckDelay,
		ctx: cctx, cancel: cancel, parent: ctx, finalReadTimeout: episodeLogFinalReadTimeout, identitySettle: episodeLogIdentitySettle,
		pods: map[string]*logPod{}, firstSeen: make(chan struct{}),
	}
}

// start runs the pod watch and waits until it has reported the world.
func (c *episodeLogCapture) start() error {
	c.wg.Add(1)
	go c.watch()

	timer := time.NewTimer(episodeLogCaptureStartTimeout)
	defer timer.Stop()
	select {
	case <-c.firstSeen:
	case <-c.ctx.Done():
		c.Stop()

		return errors.New("episode log capture canceled before discovery")
	case <-timer.C:
		c.Stop()

		return errors.New("episode log capture discovered no runtime pod")
	}
	c.mu.Lock()
	lost := c.lost
	c.mu.Unlock()
	if lost != "" {
		c.Stop()

		return fmt.Errorf("episode log capture: %s", lost)
	}

	return nil
}

// watchEvent is one `kubectl get --watch --output-watch-events` event.
type watchEvent struct {
	Type   string                  `json:"type"`
	Object episodeLogPodProjection `json:"object"`
}

func (c *episodeLogCapture) watch() {
	defer c.wg.Done()
	err := c.streamer.Stream(c.ctx, c.consumeWatch,
		"get", "pods", "-n", c.namespace, "-l", episodeOwnedPodSelector,
		"--watch", "--output-watch-events", "--output", "json")
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.watchEndErr = describeStreamErr(err)
	}
	if !c.stopping && c.lost == "" {
		c.lost = "pod discovery ended before the capture stopped"
		if err != nil {
			c.lost = "pod discovery failed"
		}
	}
	c.firstOnce.Do(func() { close(c.firstSeen) })
}

func (c *episodeLogCapture) consumeWatch(r io.Reader) error {
	decoder := json.NewDecoder(r)
	for {
		var ev watchEvent
		if err := decoder.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}

			c.mu.Lock()
			c.watchDecodeErrs++
			c.mu.Unlock()

			return errors.New("decode pod watch event")
		}
		c.observe(ev)
	}
}

// observe applies one watch event to the pod it names.
func (c *episodeLogCapture) observe(ev watchEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping {
		return
	}
	if c.watchEvents == nil {
		c.watchEvents = map[string]int{}
	}
	c.watchEvents[ev.Type]++
	first := c.since.IsZero()
	if first {
		// The watch lists every existing pod before it streams changes:
		// discovery is continuous from here.
		c.since = c.now().UTC()
		c.firstOnce.Do(func() { close(c.firstSeen) })
	}
	switch ev.Type {
	case "ADDED", "MODIFIED", "DELETED":
	default:
		// ERROR (an expired watch) or anything unknown: continuity lost.
		c.lost = "pod discovery reported " + ev.Type

		return
	}
	pods, err := runtimePodsOf([]episodeLogPodProjection{ev.Object})
	if err != nil {
		c.lost = "pod identity cannot be reconciled"

		return
	}
	if len(pods) == 0 {
		return // not a runtime pod
	}
	o := ev.Object
	if o.Metadata.UID == "" {
		c.lost = "runtime pod without a UID"

		return
	}
	p, seen := c.pods[o.Metadata.UID]
	if !seen {
		p = &logPod{uid: o.Metadata.UID, name: o.Metadata.Name, containers: map[string]*logContainer{}}
		c.pods[p.uid] = p
	}
	if p.name != o.Metadata.Name {
		c.lost = "runtime pod identity cannot be reconciled"

		return
	}
	var status *episodeLogContainerStatusProjection
	for i := range o.Status.ContainerStatuses {
		if o.Status.ContainerStatuses[i].Name == episodeRuntimeContainerName {
			status = &o.Status.ContainerStatuses[i]
		}
	}
	if status != nil {
		if seen && status.RestartCount > p.restarts+1 {
			// A container instance started and ended between two
			// observations: it was never seen, so never read.
			p.skippedRestart = true
		}
		if status.RestartCount < p.restarts {
			c.lost = "runtime container restart count went backwards"

			return
		}
		p.restarts = status.RestartCount
		p.running = status.State.Running != nil
		p.terminated = status.State.Terminated != nil
		p.finishedAt = time.Time{}
		if t := status.State.Terminated; t != nil {
			p.finishedAt = t.FinishedAt
		}
		p.current = ""
		if p.running || p.terminated || status.State.Waiting != nil {
			p.current = status.ContainerID
		}
		if p.current != "" && (p.running || p.terminated) {
			p.container(p.current)
		}
		p.last = ""
		if t := status.LastState.Terminated; t != nil && t.ContainerID != "" {
			p.last = t.ContainerID
			last := p.container(p.last)
			if !seen && !o.Metadata.CreationTimestamp.After(c.since) {
				// Ended before the capture began: no line of it is
				// inside a window that opens after the capture.
				last.beforeCapture = true
			}
		}
		if status.State.Waiting != nil && status.ContainerID != "" && p.last == "" {
			// A waiting container's ID names its last instance.
			p.container(status.ContainerID)
		}
	}
	if ev.Type == "DELETED" {
		p.deleted = true
	}
	c.reconcile(p)
}

// reconcile resolves ended follows and starts the reads the pod now needs.
// It holds c.mu.
func (c *episodeLogCapture) reconcile(p *logPod) {
	if c.stopping {
		return
	}
	for id, lc := range p.containers {
		if !lc.covered && !lc.tainted && !lc.pendingEnd && !lc.cleanEndAt.IsZero() && p.following != id && len(lc.lines) == lc.cleanLines &&
			p.current == id && p.terminated && !p.finishedAt.IsZero() && !p.finishedAt.After(lc.cleanEndAt) {
			// LOGCAP-ROLLOUT-1 fallback: the status lagged past the recheck
			// and the re-follow failed, but the pod's own status shows the
			// instance finished no later than the clean end, and no later
			// read found more lines. finishedAt is whole seconds, so a
			// premature clean end less than a second before the finish is
			// not excluded: the coverage is marked for disclosure.
			lc.covered, lc.coveredBy = true, coveredByCleanEndLaggedStatus

			continue
		}
		if !lc.pendingEnd || lc.covered || lc.tainted {
			continue
		}
		switch {
		case lc.endSeenRunning && (p.last == id || p.current == id && p.terminated || p.deleted && p.current == id):
			lc.pendingEnd, lc.endSeenRunning = false, false
			if p.current == id && p.terminated && !p.finishedAt.IsZero() && !p.finishedAt.After(lc.cleanEndAt) && len(lc.lines) == lc.cleanLines {
				// The instance finished no later than the clean end that
				// was seen while the status lagged (whole-second finishedAt:
				// disclosed with the marker).
				lc.covered, lc.coveredBy = true, coveredByCleanEndLaggedStatus
			}
			// Otherwise the clean end was premature or unproven: a pod
			// that still exists is followed again (from the horizon) or
			// its last instance read whole below; a deleted one stays
			// uncovered.
		case p.last == id, p.current == id && p.terminated, p.deleted && p.current == id:
			// The pod's own status shows exactly this instance ended.
			lc.pendingEnd, lc.covered = false, true
		case p.current == id && p.running && p.following == "":
			// A follow that ended while the same instance still runs
			// proves nothing by itself; but the status may only lag the
			// instance's end (a rollout-replaced pod, LOGCAP-ROLLOUT-1).
			// The end stays pending for one retry delay: a status showing
			// the instance ended confirms it above; otherwise the recheck
			// follows it again.
			lc.endSeenRunning = true
			if !lc.recheckPending {
				lc.recheckPending = true
				c.wg.Add(1)
				go c.recheck(p, id)
			}
		}
	}
	if p.deleted {
		return
	}
	// The last terminated instance is read whole with --previous once it no
	// longer runs, even while a follow is attributed to it: a follow started
	// just as the container restarted may be bound to the new instance.
	if id := p.last; id != "" && !p.previousBusy && !(p.current == id && p.running) {
		if lc := p.containers[id]; lc != nil && !lc.covered && !lc.pendingEnd && !lc.beforeCapture && lc.previousReads < episodeLogMaxReads {
			lc.previousReads++
			p.previousBusy = true
			c.wg.Add(1)
			go c.readPrevious(p, id, lc.previousReads > 1)
		}
	}
	if id := p.current; id != "" && p.following == "" && (p.running || p.terminated) {
		if lc := p.containers[id]; lc != nil && !lc.covered && !lc.pendingEnd && !lc.tainted && lc.follows < episodeLogMaxReads {
			lc.follows++
			fctx, cancel := context.WithCancel(c.ctx)
			p.following, p.abortFollow, p.followAborted = id, cancel, false
			c.wg.Add(1)
			go c.follow(fctx, p, id, lc.follows > 1)
		}
	}
}

// coveredByCleanEndLaggedStatus marks a LOGCAP-ROLLOUT-1 fallback coverage.
const coveredByCleanEndLaggedStatus = "clean_end_lagged_status"

// coveredByFinalRead marks a coverage proven by Finish's final plain read of
// an instance a stop-cancelled re-follow could not prove (C9 review MINOR-1).
const coveredByFinalRead = "final_read_at_finish"

// recheck re-examines, one recheck delay later, a clean follow end the
// pod's status did not yet confirm: if the instance still runs, its follow
// ended prematurely and it is followed again.
func (c *episodeLogCapture) recheck(p *logPod, id string) {
	defer c.wg.Done()
	timer := time.NewTimer(c.recheckDelay)
	ok := true
	select {
	case <-c.ctx.Done():
		ok = false
	case <-timer.C:
	}
	timer.Stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	lc := p.containers[id]
	lc.recheckPending = false
	if !ok || c.stopping {
		return
	}
	if lc.pendingEnd && !lc.covered && p.current == id && p.running && p.following == "" {
		lc.pendingEnd, lc.endSeenRunning = false, false
	}
	c.reconcile(p)
}

// scanLines collects every line of a log read.
func scanLines(dst *[]string) func(io.Reader) error {
	return func(r io.Reader) error {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64<<10), episodeLogMaxLineBytes)
		for scanner.Scan() {
			if line := scanner.Text(); line != "" {
				*dst = append(*dst, line)
			}
		}
		if err := scanner.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return errLogLineTooLong
			}

			return errors.New("read runtime container log")
		}

		return nil
	}
}

// pause waits between re-reads of one instance, returning false when the
// capture is ending.
func (c *episodeLogCapture) pause(retry bool) bool {
	if !retry {
		return true
	}
	timer := time.NewTimer(c.retryDelay)
	defer timer.Stop()
	select {
	case <-c.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// keep records one read of an instance. A whole --previous read of the
// terminated instance is authoritative. Follows all start at the capture's
// read horizon, so follows of one instance must agree on their common
// prefix: the longest is kept, and a disagreement taints the instance.
func (lc *logContainer) keep(lines []string, previous bool) {
	if previous {
		lc.lines, lc.previous = lines, true

		return
	}
	if lc.previous {
		return
	}
	shorter, longer := lc.lines, lines
	if len(shorter) > len(longer) {
		shorter, longer = longer, shorter
	}
	for i := range shorter {
		if shorter[i] != longer[i] {
			lc.tainted = true

			return
		}
	}
	lc.lines = longer
}

func (c *episodeLogCapture) follow(ctx context.Context, p *logPod, id string, retry bool) {
	defer c.wg.Done()
	var lines []string
	var ended time.Time
	err := error(nil)
	if c.pause(retry) {
		c.mu.Lock()
		since := c.since
		c.mu.Unlock()
		err = c.streamer.Stream(ctx, scanLines(&lines),
			"logs", "-f", p.name, "-n", c.namespace, "-c", episodeRuntimeContainerName,
			"--timestamps", "--since-time", since.Format(time.RFC3339Nano))
		ended = c.now()
	} else {
		err = c.ctx.Err()
	}
	lines, err = screenRead(lines, err)

	c.mu.Lock()
	defer c.mu.Unlock()
	aborted := p.followAborted
	p.following, p.followAborted = "", false
	if p.abortFollow != nil {
		p.abortFollow()
		p.abortFollow = nil
	}
	lc := p.containers[id]
	lc.reads = append(lc.reads, readDiagnostic("follow", c.now(), lines, err, c.stopping, aborted))
	if c.stopping {
		// Stopped by Finish: the follow ran to the capture's stop. It
		// covers the instance only if that instance is still the pod's
		// current, running one; otherwise it may have been bound to
		// another instance and proves nothing.
		// A follow proves coverage to the stop only if it read until it was
		// stopped: one that failed (an over-long line) stopped consuming
		// earlier and would silently drop the rest (D6-LOG-02).
		// A follow cancelled before it streamed (Stop during its retry
		// pause) read nothing and proves nothing (NF29 review MINOR-A).
		readToStop := !ended.IsZero() && (err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
		if readToStop && p.current == id && !p.deleted && (p.running || p.terminated) && p.last != id {
			lc.keep(lines, false)
			switch {
			case lc.tainted:
			case !lc.cleanEndAt.IsZero() || lc.follows > 1:
				// A stream that ran proves only the lines it delivered. A
				// first follow attached when the instance was observed and
				// streamed live up to the stop. Any re-follow -- after a clean
				// end that proved premature, or after a failed follow (an
				// in-band kubelet error) -- restarts at the horizon: Stop can
				// cancel it before kubectl replayed that backlog, keep() then
				// keeps the earlier, shorter follow, and every line written
				// between the earlier end and the stop would be lost while
				// the instance read covered (C9 review MINOR-1). Such an
				// instance is proven only by Finish's one final plain read
				// (finalReads); until then, and whenever that read does not
				// prove it, it stays uncovered.
				lc.finalRead = true
			default:
				lc.covered = true
			}
		}

		return
	}
	if aborted {
		// The instance was proven by a whole --previous read; this follow
		// may have been bound to its successor and proves nothing.
		c.reconcile(p)

		return
	}
	lc.keep(lines, false)
	if err == nil && !lc.tainted {
		lc.pendingEnd = true
		lc.cleanEndAt, lc.cleanLines = ended, len(lc.lines)
	}
	c.reconcile(p)
}

func (c *episodeLogCapture) readPrevious(p *logPod, id string, retry bool) {
	defer c.wg.Done()
	var lines []string
	err := error(nil)
	if c.pause(retry) {
		c.mu.Lock()
		since := c.since
		c.mu.Unlock()
		err = c.streamer.Stream(c.ctx, scanLines(&lines),
			"logs", p.name, "-n", c.namespace, "-c", episodeRuntimeContainerName, "--previous",
			"--timestamps", "--since-time", since.Format(time.RFC3339Nano))
	} else {
		err = c.ctx.Err()
	}
	lines, err = screenRead(lines, err)

	c.mu.Lock()
	defer c.mu.Unlock()
	p.previousBusy = false
	if c.stopping {
		return
	}
	lc := p.containers[id]
	lc.reads = append(lc.reads, readDiagnostic("previous", c.now(), lines, err, false, false))
	// --previous reads the pod's last terminated instance: the read is this
	// instance's only if the status still names it as that instance.
	if err == nil && p.last == id && !p.deleted {
		lc.keep(lines, true)
		lc.covered, lc.pendingEnd, lc.tainted = true, false, false
		if p.following == id && p.abortFollow != nil {
			p.followAborted = true
			p.abortFollow()
		}
	}
	c.reconcile(p)
}

// finalReads proves, once every worker has ended, the instances whose
// re-follow after a clean end ran to the stop (C9 review MINOR-1). Each is
// read once more without -f, whole from the capture's horizon: such a read
// ends on its own after delivering every line the container wrote until
// now, which is after the stop. It is taken only while the instance is
// still its pod's current, non-deleted instance as the watch last reported
// it (the identity every read at the stop relies on); a deleted pod is never
// read and its instance stays uncovered. The read covers the instance only
// when it succeeded, passed screenRead, agrees with the common prefix of the
// earlier reads (otherwise keep() taints the instance) and is at least as
// long as what they kept (a shorter read -- a rotated log -- proves
// nothing). Any other outcome leaves the instance uncovered: fail closed.
// The reads run concurrently under one deadline (finalReadTimeout) derived
// from the episode's context, and every live identity check (before the
// read, after it and after a settle) has its own bound, so Finish cannot
// hang on them; each is recorded as a "final" read.
func (c *episodeLogCapture) finalReads() {
	type finalRead struct {
		p        *logPod
		name, id string
		uid      string
		restarts int
		running  bool
		lines    []string
		err      error
		identity string
	}
	c.mu.Lock()
	since := c.since
	var todo []*finalRead
	for _, p := range c.pods {
		for id, lc := range p.containers {
			if !lc.finalRead {
				continue
			}
			lc.finalRead = false
			// A capture whose discovery broke is INCOMPLETE whatever the
			// read proves: it is not taken.
			if c.lost == "" && !lc.covered && !lc.tainted && p.current == id && !p.deleted && (p.running || p.terminated) && p.last != id {
				todo = append(todo, &finalRead{p: p, name: p.name, id: id, uid: p.uid, restarts: p.restarts, running: p.running})
			}
		}
	}
	c.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(c.parent, c.finalReadTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, f := range todo {
		wg.Add(1)
		go func(f *finalRead) {
			defer wg.Done()
			// The watch is frozen once stopping (observe drops events), so
			// the instance is re-identified live, before and after the read:
			// kubectl logs reads whatever instance is current at read time,
			// and an empty kept prefix proves nothing about which one it was
			// (C10 review MAJOR-1). A changed pod UID, container ID or
			// restart count leaves the instance uncovered.
			// Each check has its own bound, the read keeps its own. A running
			// instance is checked once more after a settle: kubelet can serve
			// a restarted container to a plain read before the new status
			// reaches the API server (C10 delta review MINOR-1).
			check := func() bool {
				ictx, icancel := context.WithTimeout(c.parent, episodeLogIdentityTimeout)
				defer icancel()
				if why := c.sameInstance(ictx, f.name, f.uid, f.id, f.restarts); why != "" {
					if err := c.parent.Err(); err != nil {
						f.err = err // the episode ended: not an identity change
						return false
					}
					f.identity, f.err = why, errors.New(why)
					return false
				}
				return true
			}
			if !check() {
				return
			}
			f.err = c.streamer.Stream(ctx, scanLines(&f.lines),
				"logs", f.name, "-n", c.namespace, "-c", episodeRuntimeContainerName,
				"--timestamps", "--since-time", since.Format(time.RFC3339Nano))
			f.lines, f.err = screenRead(f.lines, f.err)
			// Every instance is settled, not only a running one: a
			// terminated current instance can be restarted by kubelet
			// (back-off) during the read (C10 NF45 review MINOR-1).
			if f.err != nil || !check() {
				return
			}
			t := time.NewTimer(c.identitySettle)
			defer t.Stop()
			select {
			case <-c.parent.Done():
				f.err = c.parent.Err()
				return
			case <-t.C:
			}
			check()
		}(f)
	}
	wg.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range todo {
		lc := f.p.containers[f.id]
		d := readDiagnostic("final", c.now(), f.lines, f.err, false, false)
		if f.identity != "" {
			d.Outcome = logReadFinalIdentityChanged
		}
		if f.err == nil {
			kept := len(lc.lines)
			lc.keep(f.lines, false)
			switch {
			case lc.tainted:
			case len(f.lines) < kept:
				d.Outcome = logReadFinalShort
			default:
				lc.covered, lc.coveredBy = true, coveredByFinalRead
			}
		}
		lc.reads = append(lc.reads, d)
	}
}

// sameInstance reports why the pod name's live arena-node instance is not
// the one a final read must prove (pod UID, container ID, restart count),
// or "" when it is.
func (c *episodeLogCapture) sameInstance(ctx context.Context, name, uid, id string, restarts int) string {
	var pod episodeLogPodProjection
	err := c.streamer.Stream(ctx, func(r io.Reader) error { return json.NewDecoder(r).Decode(&pod) },
		"get", "pod", name, "-n", c.namespace, "--output", "json")
	if err != nil {
		return "final read: the pod's live identity could not be read: " + describeStreamErr(err)
	}
	if pod.Metadata.UID != uid {
		return fmt.Sprintf("final read: pod %s is now UID %q, not %q", name, pod.Metadata.UID, uid)
	}
	for _, st := range pod.Status.ContainerStatuses {
		if st.Name == episodeRuntimeContainerName {
			if st.ContainerID != id || st.RestartCount != restarts {
				return fmt.Sprintf("final read: pod %s runs instance %q (restarts %d), not %q (restarts %d)", name, st.ContainerID, st.RestartCount, id, restarts)
			}
			return ""
		}
	}

	return fmt.Sprintf("final read: pod %s reports no %s container", name, episodeRuntimeContainerName)
}

// Stop ends every worker and kubectl process. It is idempotent.
func (c *episodeLogCapture) Stop() {
	c.mu.Lock()
	if c.stoppedAt.IsZero() {
		c.stoppedAt = c.now().UTC()
	}
	c.stopping = true
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
}

// Finish stops the capture and proves the window's log coverage:
//
//   - discovery reported the world at or before the window opened and never
//     broke, and the capture stopped at or after the window closed;
//   - every runtime container instance observed in the window (every pod
//     UID, every containerID, including pods that no longer exist) has
//     proven coverage: a follow that drained it to its own end, confirmed by
//     the pod's status, or a follow that ran to the capture's stop, or a
//     whole --previous read of the terminated instance, or -- when the
//     follow at the stop was a re-follow after a clean end -- Finish's
//     final plain read that agrees with and extends every earlier read;
//   - no restart went unobserved and every line is a valid runtime record.
//
// Lines from all instances are kept, filtered to the window, and ordered
// deterministically. Anything unproven is INCOMPLETE.
func (c *episodeLogCapture) Finish(windowStart, windowEnd time.Time) EpisodeLogCaptureResult {
	c.mu.Lock()
	again := c.finished
	c.finished = true
	c.mu.Unlock()
	if again {
		return EpisodeLogCaptureResult{Reason: "log capture already finished"}
	}
	c.Stop()
	c.finalReads()

	c.mu.Lock()
	defer c.mu.Unlock()
	var reasons []string
	switch {
	case c.lost != "":
		reasons = append(reasons, c.lost)
	case c.since.IsZero() || c.since.After(windowStart):
		reasons = append(reasons, "log capture started after the window opened")
	}
	if c.stoppedAt.Before(windowEnd) {
		reasons = append(reasons, "log capture stopped before the window closed")
	}

	type record struct {
		episodeTransportLogRecord
		uid, container string
	}
	var (
		records []record
		uids    []string
	)
	for uid, p := range c.pods {
		uids = append(uids, uid)
		if p.skippedRestart {
			reasons = append(reasons, "pod "+p.name+": a container restart was never observed")
		}
		ids := make([]string, 0, len(p.containers))
		for id := range p.containers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			lc := p.containers[id]
			if lc.beforeCapture {
				continue
			}
			parsed, err := parseEpisodeTransportLogs(p.name, []byte(strings.Join(lc.lines, "\n")), windowStart, windowEnd)
			if err != nil {
				reasons = append(reasons, "pod "+p.name+": container "+id+" log is malformed")
			}
			lc.inWindow = len(parsed)
			if !lc.covered || lc.tainted {
				reasons = append(reasons, "pod "+p.name+": container "+id+" has no proven log coverage")
				if state, failure := lc.evidence(); state == LogEvidenceCollectionFailed {
					reasons = append(reasons, "pod "+p.name+": container "+id+" log collection failed: "+failure)
				}
			}
			if err != nil {
				continue
			}
			for _, r := range parsed {
				records = append(records, record{r, uid, id})
			}
		}
	}
	sort.Slice(records, func(i, j int) bool {
		a, b := records[i], records[j]
		if !a.timestamp.Equal(b.timestamp) {
			return a.timestamp.Before(b.timestamp)
		}
		if a.uid != b.uid {
			return a.uid < b.uid
		}
		if a.container != b.container {
			return a.container < b.container
		}

		return a.ordinal < b.ordinal
	})
	out := EpisodeLogCaptureResult{Lines: make([]string, 0, len(records))}
	for _, r := range records {
		out.Lines = append(out.Lines, r.raw)
	}
	if err := validateEpisodeLogLines(out.Lines); err != nil {
		reasons = append(reasons, "log lines are not valid runtime records")
		out.Lines = nil
	}
	if len(uids) == 0 {
		reasons = append(reasons, "no runtime pod was observed")
	}
	sort.Strings(reasons)
	if len(reasons) > 0 {
		out.Reason = strings.Join(reasons, "; ")
		out.Diagnostics = c.diagnosticsLocked(windowStart, windowEnd, reasons, false)

		return out
	}
	sort.Strings(uids)
	out.Complete, out.Pods = true, uids
	out.Diagnostics = c.diagnosticsLocked(windowStart, windowEnd, nil, true)

	return out
}
