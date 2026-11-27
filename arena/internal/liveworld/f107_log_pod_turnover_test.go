package liveworld

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// f107Pod renders one runtime pod of a kubectl pod list.
func f107Pod(name, uid string, created, running time.Time) string {
	return fmt.Sprintf(`{"metadata":{"name":%q,"uid":%q,"creationTimestamp":%q},`+
		`"spec":{"containers":[{"name":"arena-node"}]},`+
		`"status":{"containerStatuses":[{"name":"arena-node","state":{"running":{"startedAt":%q}}}]}}`,
		name, uid, created.Format(time.RFC3339), running.Format(time.RFC3339))
}

// F1-07, the reviewer's counterexample: a pod emits in-window logs and is
// replaced (a bad deployment, a crash); the final pod list holds only its
// replacement, whose own logs have valid in-window edge timestamps. The
// earlier pod's in-window lines are gone from what kubectl can read, so the
// capture must never be COMPLETE; it is recorded logs_incomplete with the
// bounded reason pod_identity_discontinuity.
func TestF107ReplacedPodNeverYieldsCompleteLogs(t *testing.T) {
	start, end := d4Found020EpisodeWindow()
	before := start.Add(-time.Hour)
	identity := d4Found020Identity()
	line := func(at time.Time) []byte {
		return []byte(d4Found020TransportLog(at, d4Found020RawLine("request_complete")))
	}

	cases := map[string]struct {
		pods     string
		wantErr  bool
		wantPods []string
	}{
		"replacement created in the window": {
			// orders-a logged from start and was deleted; orders-c replaced it.
			pods:    f107Pod("orders-c", "uid-c", start.Add(2*time.Minute), start.Add(2*time.Minute)),
			wantErr: true,
		},
		"container restarted in the window": {
			pods:    f107Pod("orders-a", "uid-a", before, start.Add(time.Minute)),
			wantErr: true,
		},
		"pod without identity": {
			pods:    `{"metadata":{"name":"orders-a"},"spec":{"containers":[{"name":"arena-node"}]}}`,
			wantErr: true,
		},
		"continuous pod": {
			pods:     f107Pod("orders-a", "uid-a", before, before),
			wantPods: []string{"uid-a"},
		},
	}
	for name, tc := range cases {
		runner := &d4Found020KubectlRunner{results: []kubectlResult{
			{Stdout: []byte(`{"items":[` + tc.pods + `]}`)},
			{Stdout: append(line(start.Add(time.Minute)), line(end.Add(-time.Second))...)},
		}}
		collector := kubectlEpisodeLogCollector{runner: runner, contextName: identity.KubectlContext}

		got, err := collector.Collect(context.Background(), identity, start, end)
		if tc.wantErr {
			if !errors.Is(err, ErrEpisodeLogPodTurnover) {
				t.Fatalf("%s: err %v, want ErrEpisodeLogPodTurnover", name, err)
			}
		} else if err != nil || fmt.Sprint(got.Pods) != fmt.Sprint(tc.wantPods) || len(got.Lines) != 2 {
			t.Fatalf("%s: %+v %v", name, got, err)
		}

		// Through the finalizer the arena-ctl and Gate-B path share.
		runner.calls = nil
		recorder := &d4Found020LogRecorder{}
		artifact, ferr := episodeLogFinalizer{collector: collector, recorder: recorder}.Finalize(context.Background(),
			episodeLogFinalizeRequest{Identity: identity, CapturePhase: EpisodeCaptureFinal, Start: start, End: end})
		if tc.wantErr {
			if !errors.Is(ferr, ErrEpisodeLogsIncomplete) || artifact.CaptureStatus != "logs_incomplete" ||
				artifact.Reason != "pod_identity_discontinuity" || len(artifact.RawLines) != 0 {
				t.Fatalf("LOG_COMPLETE_AFTER_UNCAPTURED_POD_TURNOVER: %s: %+v %v", name, artifact, ferr)
			}

			continue
		}
		if ferr != nil || artifact.CaptureStatus != "logs_complete" || fmt.Sprint(artifact.CollectedPods) != fmt.Sprint(tc.wantPods) {
			t.Fatalf("%s: %+v %v", name, artifact, ferr)
		}
	}
}

// F1-07: RuntimePodUIDs names the runtime pods of a snapshot, and refuses
// to name a set it cannot identify.
func TestF107RuntimePodUIDsOfASnapshot(t *testing.T) {
	at := time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC)
	objects := []EpisodeKubernetesObject{
		{ObservedAt: at, JSON: []byte(`{"kind":"Pod",` + f107Pod("b", "uid-b", at, at)[1:])},
		{ObservedAt: at, JSON: []byte(`{"kind":"Pod","metadata":{"name":"redis-0","uid":"uid-r"},"spec":{"containers":[{"name":"redis"}]}}`)},
		{ObservedAt: at, JSON: []byte(`{"kind":"Deployment","metadata":{"name":"b","uid":"uid-d"},"spec":{"template":{"spec":{"containers":[{"name":"arena-node"}]}}}}`)},
		{ObservedAt: at, JSON: []byte(`{"kind":"Pod",` + f107Pod("a", "uid-a", at, at)[1:])},
	}
	if uids, ok := RuntimePodUIDs(objects); !ok || fmt.Sprint(uids) != "[uid-a uid-b]" {
		t.Fatalf("uids %v ok %v", uids, ok)
	}
	anonymous := append(objects, EpisodeKubernetesObject{ObservedAt: at,
		JSON: []byte(`{"kind":"Pod","metadata":{"name":"c"},"spec":{"containers":[{"name":"arena-node"}]}}`)})
	if _, ok := RuntimePodUIDs(anonymous); ok {
		t.Fatal("a runtime pod without a UID was accepted as an identified set")
	}
}
