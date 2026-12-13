package brainview_test

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

const goodImage = "registry.invalid/arena-node@" + otherDigest

func minute(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

// A crash fault on a revision that finished rolling out is no rollout: the
// Deployment loses an available replica and gets it back, but its revision
// and image never change.
func TestCrashOnAStableRevisionIsNoRollout(t *testing.T) {
	v, _ := rolloutView(t, sentinelImageSalt,
		rolloutDeployment(t, minute(1), 3, 2, 2, goodImage, "NewReplicaSetAvailable", minute(0)),
		rolloutDeployment(t, minute(2), 3, 2, 1, goodImage, "NewReplicaSetAvailable", minute(0)),
		rolloutDeployment(t, minute(3), 3, 2, 0, goodImage, "ReplicaSetUpdated", minute(3)),
		rolloutDeployment(t, minute(5), 3, 2, 2, goodImage, "NewReplicaSetAvailable", minute(4)),
	)
	if rs := v.Kubernetes.Rollouts; len(rs) != 0 {
		t.Fatalf("a crash on a stable revision gave rollouts %+v", rs)
	}
	if len(v.Kubernetes.Deployments) != 4 {
		t.Fatalf("deployments %d, want every read kept", len(v.Kubernetes.Deployments))
	}
}

// A revision first seen already rolled out, and seen alone, is no rollout:
// nothing in the window changed it.
func TestARevisionSeenAloneIsNoRollout(t *testing.T) {
	v, _ := rolloutView(t, sentinelImageSalt,
		rolloutDeployment(t, minute(1), 1, 1, 0, goodImage, "NewReplicaSetCreated", minute(0)),
		rolloutDeployment(t, minute(2), 1, 2, 2, goodImage, "NewReplicaSetAvailable", minute(2)),
	)
	if rs := v.Kubernetes.Rollouts; len(rs) != 0 {
		t.Fatalf("one revision gave rollouts %+v", rs)
	}
}

// A new revision with a new image is exactly one rollout, which starts when
// the controller created the new ReplicaSet and ends when it reported every
// replica updated and available.
func TestANewRevisionIsExactlyOneRollout(t *testing.T) {
	v, _ := rolloutView(t, sentinelImageSalt,
		rolloutDeployment(t, minute(1), 1, 2, 2, goodImage, "NewReplicaSetAvailable", minute(0)),
		rolloutDeployment(t, minute(3), 2, 1, 1, sentinelPinnedImage, "NewReplicaSetCreated", minute(2)),
		rolloutDeployment(t, minute(4), 2, 2, 1, sentinelPinnedImage, "ReplicaSetUpdated", minute(4)),
		// A crash of the new revision while it rolls out changes nothing.
		rolloutDeployment(t, minute(5), 2, 2, 0, sentinelPinnedImage, "ReplicaSetUpdated", minute(5)),
		rolloutDeployment(t, minute(7), 2, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", minute(6)),
		rolloutDeployment(t, minute(9), 2, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", minute(6)),
	)
	rs := v.Kubernetes.Rollouts
	if len(rs) != 1 {
		t.Fatalf("rollouts %+v, want exactly revision 2", rs)
	}
	r := rs[0]
	if r.Workload != frontService || r.Revision != 2 || r.ImageID != brainview.ImageID([]byte(sentinelImageSalt), []string{sentinelPinnedImage}) {
		t.Fatalf("rollout %+v", r)
	}
	if r.Start == nil || !r.Start.Equal(minute(2)) || r.End == nil || !r.End.Equal(minute(6)) {
		t.Fatalf("rollout timing %+v, want start %s end %s", r, minute(2), minute(6))
	}
}

// A new revision of the same image (a restart) is no rollout: the image
// identity did not change.
func TestANewRevisionOfTheSameImageIsNoRollout(t *testing.T) {
	v, _ := rolloutView(t, sentinelImageSalt,
		rolloutDeployment(t, minute(1), 1, 2, 2, goodImage, "NewReplicaSetAvailable", minute(0)),
		rolloutDeployment(t, minute(3), 2, 1, 1, goodImage, "NewReplicaSetCreated", minute(2)),
		rolloutDeployment(t, minute(5), 2, 2, 2, goodImage, "NewReplicaSetAvailable", minute(4)),
	)
	if rs := v.Kubernetes.Rollouts; len(rs) != 0 {
		t.Fatalf("a restart gave rollouts %+v", rs)
	}
}

// A rollout still in progress at the end of the window has a start and no
// end; one that finished between two reads has an end and no start.
func TestRolloutTimingAtTheEdgesOfTheReads(t *testing.T) {
	v, _ := rolloutView(t, sentinelImageSalt,
		rolloutDeployment(t, minute(1), 1, 2, 2, goodImage, "NewReplicaSetAvailable", minute(0)),
		rolloutDeployment(t, minute(4), 2, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", minute(3)),
		rolloutDeployment(t, minute(6), 3, 1, 1, goodImage, "ReplicaSetUpdated", minute(6)),
	)
	rs := v.Kubernetes.Rollouts
	if len(rs) != 2 {
		t.Fatalf("rollouts %+v, want revisions 2 and 3", rs)
	}
	if rs[0].Revision != 2 || rs[0].Start != nil || rs[0].End == nil || !rs[0].End.Equal(minute(3)) {
		t.Fatalf("revision 2 %+v: want no start, end %s", rs[0], minute(3))
	}
	if rs[1].Revision != 3 || rs[1].Start == nil || !rs[1].Start.Equal(minute(6)) || rs[1].End != nil {
		t.Fatalf("revision 3 %+v: want start %s, no end", rs[1], minute(6))
	}
}

// The opaque image id of a rollout differs across episodes and is stable
// within one, whatever the window or read order.
func TestRolloutImageIDIsPerEpisode(t *testing.T) {
	objs := func(order ...int) []brainview.RawKubernetesObject {
		all := map[int]brainview.RawKubernetesObject{
			1: rolloutDeployment(t, minute(1), 1, 2, 2, goodImage, "NewReplicaSetAvailable", minute(0)),
			3: rolloutDeployment(t, minute(3), 2, 1, 1, sentinelPinnedImage, "NewReplicaSetCreated", minute(2)),
			5: rolloutDeployment(t, minute(5), 2, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", minute(4)),
		}
		out := make([]brainview.RawKubernetesObject, 0, len(order))
		for _, m := range order {
			out = append(out, all[m])
		}

		return out
	}
	id := func(salt string, order ...int) string {
		t.Helper()
		v, _ := rolloutView(t, salt, objs(order...)...)
		if len(v.Kubernetes.Rollouts) != 1 {
			t.Fatalf("salt %q order %v: rollouts %+v", salt, order, v.Kubernetes.Rollouts)
		}

		return v.Kubernetes.Rollouts[0].ImageID
	}
	a1, a2, b := id("episode-a-salt", 1, 3, 5), id("episode-a-salt", 5, 1, 3), id("episode-b-salt", 1, 3, 5)
	if a1 == "" || a1 != a2 {
		t.Fatalf("one episode gave %q and %q for one rollout", a1, a2)
	}
	if a1 == b {
		t.Fatalf("two episodes gave the same id %q", a1)
	}
}
