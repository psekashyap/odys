package liveenv

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

func f107RuntimePod(name, uid string, at time.Time) liveworld.EpisodeKubernetesObject {
	return liveworld.EpisodeKubernetesObject{ObservedAt: at, JSON: []byte(`{"kind":"Pod","metadata":{"name":"` + name +
		`","uid":"` + uid + `","labels":{"app.kubernetes.io/name":"svc-001","arena.aiops/owned":"true"}},` +
		`"spec":{"containers":[{"name":"arena-node"}]},` +
		`"status":{"phase":"Running","containerStatuses":[{"name":"arena-node","ready":true,"restartCount":0,"state":{"running":{}}}]}}`)}
}

// F1-07: the runtime pods the window's Kubernetes snapshots showed must all
// have been read by the log capture. A pod that existed at the baseline
// snapshot and vanished before collection (deleted with no replacement yet)
// took its in-window lines with it: the log plane is INCOMPLETE even though
// the collector read every pod that exists now and called it complete.
func TestF107LogPlaneRequiresEveryPodTheWindowShowed(t *testing.T) {
	w := window()
	for name, tc := range map[string]struct {
		baseline, final []liveworld.EpisodeKubernetesObject
		read            []string
		want            brainview.CaptureStatus
	}{
		"pod vanished during the window": {
			baseline: []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-a", "uid-a", w.Start), f107RuntimePod("svc-001-b", "uid-b", w.Start)},
			final:    []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-b", "uid-b", w.End.Add(-30*time.Second))},
			read:     []string{"uid-b"},
			want:     brainview.CaptureIncomplete,
		},
		"pod set unidentifiable": {
			baseline: []liveworld.EpisodeKubernetesObject{{ObservedAt: w.Start, JSON: []byte(`{"kind":"Pod","metadata":{"name":"x"},"spec":{"containers":[{"name":"arena-node"}]}}`)}},
			final:    []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-b", "uid-b", w.End.Add(-30*time.Second))},
			read:     []string{"uid-b"},
			want:     brainview.CaptureIncomplete,
		},
		"every pod read": {
			baseline: []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-a", "uid-a", w.Start), f107RuntimePod("svc-001-b", "uid-b", w.Start)},
			final:    []liveworld.EpisodeKubernetesObject{f107RuntimePod("svc-001-a", "uid-a", w.End.Add(-30*time.Second)), f107RuntimePod("svc-001-b", "uid-b", w.End.Add(-30*time.Second))},
			read:     []string{"uid-a", "uid-b"},
			want:     brainview.CaptureComplete,
		},
	} {
		s := healthySession()
		s.logs.Pods = tc.read
		env := newEnv(t, s)
		// The pod set when OBSERVING opens, then the in-window snapshot.
		env.mu.Lock()
		env.windowPods, env.podsUnknown = map[string]bool{}, false
		env.trackPodsLocked(tc.baseline, nil)
		env.mu.Unlock()
		s.objects = tc.final
		if err := env.DriveTraffic(context.Background(), trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10},
			fault.ObservationWindow{Start: w.Start, End: w.End}); err != nil {
			t.Fatalf("%s: drive: %v", name, err)
		}
		in, err := env.Collect(context.Background(), w)
		if err != nil {
			t.Fatalf("%s: collect: %v", name, err)
		}
		if in.Logs.Capture.Status != tc.want {
			t.Fatalf("LOG_COMPLETE_AFTER_UNCAPTURED_POD_TURNOVER: %s: logs %s, want %s", name, in.Logs.Capture.Status, tc.want)
		}
		if len(in.Logs.Lines) == 0 {
			t.Fatalf("%s: the real lines read must still be reported", name)
		}
	}
}
