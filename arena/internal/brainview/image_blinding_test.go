package brainview_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

// rolloutDeployment is one read of an arena-owned Deployment of frontService
// at a revision, pinned to image, with the Progressing condition's reason
// and update time.
func rolloutDeployment(t *testing.T, at time.Time, revision, updated, available int, image, reason string, updatedAt time.Time) brainview.RawKubernetesObject {
	t.Helper()

	return brainview.RawKubernetesObject{ObservedAt: at, JSON: jsonLine(t, map[string]any{
		"kind": "Deployment",
		"metadata": map[string]any{
			"name":        frontService,
			"labels":      map[string]any{"app.kubernetes.io/name": frontService, "arena.aiops/owned": "true"},
			"annotations": map[string]any{"deployment.kubernetes.io/revision": strconv.Itoa(revision)},
		},
		"spec": map[string]any{"replicas": 2, "template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "arena-node", "image": image}},
		}}},
		"status": map[string]any{
			"updatedReplicas": updated, "availableReplicas": available, "readyReplicas": available, "unavailableReplicas": 2 - available,
			"conditions": []any{map[string]any{"type": "Progressing", "status": "True", "reason": reason, "lastUpdateTime": updatedAt.Format(time.RFC3339)}},
		},
	})}
}

func rolloutView(t *testing.T, salt string, objects ...brainview.RawKubernetesObject) (brainview.BrainView, string) {
	t.Helper()
	unavailable := brainview.Capture{Status: brainview.CaptureUnavailable}
	v, b := buildAndMarshal(t, brainview.Input{
		Window: window,
		Logs:   brainview.LogInput{Capture: unavailable}, Metrics: brainview.MetricInput{Capture: unavailable},
		Traces:     brainview.TraceInput{Capture: unavailable},
		Kubernetes: brainview.KubernetesInput{Capture: completeCapture(), Objects: objects, ImageSalt: []byte(salt)},
	})

	return v, string(b)
}

const otherDigest = "sha256:0be1f0be1f0be1f0be1f0be1f0be1f0be1f0be1f0be1f0be1f0be1f0be1f0be1"

// A bad deploy and its undo: revision 1 (good image), revision 2 (the
// sentinel image) rolling out then complete, revision 3 putting the good
// image back. The view has the revisions, their timing and opaque ids;
// never the image.
func TestRolloutsCarryRevisionTimingAndOpaqueImageIDs(t *testing.T) {
	good := "registry.invalid/arena-node@" + otherDigest
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	objs := []brainview.RawKubernetesObject{
		rolloutDeployment(t, at(1), 1, 2, 2, good, "NewReplicaSetAvailable", at(0)),
		rolloutDeployment(t, at(3), 2, 1, 1, sentinelPinnedImage, "NewReplicaSetCreated", at(2)),
		rolloutDeployment(t, at(4), 2, 2, 1, sentinelPinnedImage, "ReplicaSetUpdated", at(4)),
		rolloutDeployment(t, at(6), 2, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", at(5)),
		rolloutDeployment(t, at(8), 3, 2, 2, good, "NewReplicaSetAvailable", at(7)),
	}
	v, out := rolloutView(t, sentinelImageSalt, objs...)
	rs := v.Kubernetes.Rollouts
	if len(rs) != 3 {
		t.Fatalf("rollouts %+v, want revisions 1, 2, 3", rs)
	}
	for i, r := range rs {
		if r.Workload != frontService || r.Revision != i+1 || !strings.HasPrefix(r.ImageID, "img-") || len(r.ImageID) != len("img-")+16 {
			t.Fatalf("rollout %d: %+v", i, r)
		}
	}
	// Revision 1 was already complete when first read: no start, its end
	// is the controller's completion time.
	if rs[0].Start != nil || rs[0].End == nil || !rs[0].End.Equal(at(0)) {
		t.Fatalf("revision 1 timing %+v", rs[0])
	}
	// Revision 2 started at the NewReplicaSetCreated update and ended at
	// the NewReplicaSetAvailable update.
	if rs[1].Start == nil || !rs[1].Start.Equal(at(2)) || rs[1].End == nil || !rs[1].End.Equal(at(5)) {
		t.Fatalf("revision 2 timing %+v", rs[1])
	}
	// The Brain can see that revision 2 changed the image and revision 3
	// put the earlier one back, without seeing either image.
	if rs[0].ImageID != rs[2].ImageID || rs[0].ImageID == rs[1].ImageID {
		t.Fatalf("image ids %s %s %s: want 1 == 3 != 2", rs[0].ImageID, rs[1].ImageID, rs[2].ImageID)
	}
	for _, leak := range []string{sentinelPinnedImage, "bad-image-sentinel", "registry.invalid", sentinelDigest[len("sha256:"):], otherDigest[len("sha256:"):], sentinelImageSalt} {
		if strings.Contains(out, leak) {
			t.Errorf("view leaks %q", leak)
		}
	}
}

// The id is per episode: one image under two episode salts has two ids; the
// same salt gives the same id every time (any window, any read order).
func TestImageIDIsStableInAnEpisodeAndDiffersAcrossEpisodes(t *testing.T) {
	dep := func(m int) brainview.RawKubernetesObject {
		at := t0.Add(time.Duration(m) * time.Minute)

		return rolloutDeployment(t, at, 1, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", at)
	}
	a1, _ := rolloutView(t, "episode-a-salt", dep(1))
	a2, _ := rolloutView(t, "episode-a-salt", dep(7), dep(2))
	b1, _ := rolloutView(t, "episode-b-salt", dep(1))
	idA1, idA2, idB := a1.Kubernetes.Rollouts[0].ImageID, a2.Kubernetes.Rollouts[0].ImageID, b1.Kubernetes.Rollouts[0].ImageID
	if idA1 == "" || idA1 != idA2 {
		t.Fatalf("one episode gave %q and %q for one image", idA1, idA2)
	}
	if idA1 == idB {
		t.Fatalf("two episodes gave the same id %q for one image", idA1)
	}
	// Only the digest counts: the same digest under another name or tag
	// is the same image.
	if got := brainview.ImageID([]byte("episode-a-salt"), []string{"other.invalid/x:tag@" + sentinelDigest}); got != idA1 {
		t.Fatalf("same digest, other name: %q, want %q", got, idA1)
	}
}

// Without the salt an id cannot be matched to a digest: it is neither a
// prefix of the digest nor of its plain hash, and with no salt no id is made.
func TestImageIDNeverRevealsTheImage(t *testing.T) {
	id := brainview.ImageID([]byte(sentinelImageSalt), []string{sentinelPinnedImage})
	hexID := strings.TrimPrefix(id, "img-")
	plain := sha256.Sum256([]byte(sentinelDigest))
	for _, s := range []string{sentinelDigest[len("sha256:"):], hex.EncodeToString(plain[:])} {
		if strings.Contains(s, hexID) {
			t.Fatalf("id %s is part of %s", id, s)
		}
	}
	if got := brainview.ImageID(nil, []string{sentinelPinnedImage}); got != "" {
		t.Fatalf("unsalted id %q", got)
	}
	v, _ := rolloutView(t, "", rolloutDeployment(t, t0.Add(time.Minute), 1, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", t0))
	if r := v.Kubernetes.Rollouts; len(r) != 1 || r[0].ImageID != "" {
		t.Fatalf("rollouts without a salt %+v", r)
	}
}

// A hand-built view with an image name in the id field does not serialize.
func TestImageIDFieldRefusesAnythingButAnOpaqueID(t *testing.T) {
	v, _ := rolloutView(t, sentinelImageSalt, rolloutDeployment(t, t0.Add(time.Minute), 1, 2, 2, sentinelPinnedImage, "NewReplicaSetAvailable", t0))
	v.Kubernetes.Rollouts[0].ImageID = sentinelPinnedImage
	if _, err := brainview.Marshal(v); err == nil {
		t.Fatal("an image reference serialized as an image id")
	}
}
