package liveenv

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

var errKube = errors.New("observe episode Kubernetes pods")

// d6Log01Session records the log-capture diagnostics the environment writes.
type d6Log01Session struct {
	*fakeSession
	recorded []*liveworld.EpisodeLogCaptureDiagnostics
	phases   []liveworld.EpisodeCapturePhase
}

func (s *d6Log01Session) RecordLogCaptureDiagnostics(phase liveworld.EpisodeCapturePhase, d *liveworld.EpisodeLogCaptureDiagnostics) error {
	s.recorded = append(s.recorded, d)
	s.phases = append(s.phases, phase)

	return nil
}

// D6-LOG-01: the environment records its own coverage verdict (snapshot
// pods, read pods, missing UIDs, why the pod set is unknown) with the
// capture's record, and never changes the plane by doing so.
func TestD6LOG01EnvironmentRecordsCoverageVerdict(t *testing.T) {
	w := window()
	for name, tc := range map[string]struct {
		baseline []liveworld.EpisodeKubernetesObject
		kubeErr  error
		read     []string
		want     brainview.CaptureStatus
		missing  int
		unknown  bool
	}{
		"every pod read":  {baseline: []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-a", "uid-a", w.Start)}, read: []string{"uid-a"}, want: brainview.CaptureComplete},
		"pod missing":     {baseline: []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-a", "uid-a", w.Start), f107RuntimePod("svc-001-b", "uid-b", w.Start)}, read: []string{"uid-a"}, want: brainview.CaptureIncomplete, missing: 1},
		"snapshot failed": {kubeErr: errKube, read: []string{"uid-a"}, want: brainview.CaptureIncomplete, unknown: true},
	} {
		fs := healthySession()
		fs.logs.Pods = tc.read
		s := &d6Log01Session{fakeSession: fs}
		env, err := New(Options{Session: s, Resolver: stubResolver{}, Clock: fastClock{}, Warm: time.Millisecond, MetricStep: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		capture, _ := fs.StartLogCapture(context.Background(), fastClock{}.Now)
		env.logCapture = capture
		env.mu.Lock()
		env.windowPods, env.podsUnknown = map[string]bool{}, false
		env.trackPodsLocked(tc.baseline, tc.kubeErr)
		env.mu.Unlock()
		fs.objects, fs.kubeErr = tc.baseline, tc.kubeErr
		if err := env.DriveTraffic(context.Background(), trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10}, fault.ObservationWindow{Start: w.Start, End: w.End}); err != nil {
			t.Fatalf("%s: drive: %v", name, err)
		}
		in, err := env.Collect(context.Background(), w)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if in.Logs.Capture.Status != tc.want || len(s.recorded) != 1 || s.phases[0] != liveworld.EpisodeCaptureFinal {
			t.Fatalf("%s: status %s records %d", name, in.Logs.Capture.Status, len(s.recorded))
		}
		cov := s.recorded[0].Coverage
		if cov == nil || cov.PlaneStatus != string(tc.want) || len(cov.MissingUIDs) != tc.missing || cov.PodsUnknown != tc.unknown ||
			cov.ReadPods != len(tc.read) || (tc.unknown && cov.PodsUnknownReason == "") || cov.Covered != (tc.want == brainview.CaptureComplete) {
			t.Fatalf("%s: coverage %+v", name, cov)
		}
	}
}
