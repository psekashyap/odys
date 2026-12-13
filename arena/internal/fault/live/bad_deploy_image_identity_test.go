package live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// F-BAD-DEPLOY: the running-digest check against how images are REALLY
// pinned in kind-arena-day6, using byte copies of sealed evidence (the
// originals are recorded live evidence, not part of this repository):
//
//   testdata/bad-deploy/sealed/independent-verification.txt
//     = INDEPENDENT-VERIFICATION.txt of the L0 completion diagnostics
//   testdata/bad-deploy/sealed/check-only-real-nodes.json
//     = evidence/CHECK-ONLY-REAL-NODES.json of the L0 completion run
//
// The runtime image is built locally and pinned as <repo>@sha256:<docker
// image ID>. With docker's containerd image store that ID is the image
// MANIFEST digest (c93b7415...; CHECK-ONLY "derivation"); the kind nodes get
// the reference by "ctr images tag <repo>:<tag> <repo>@sha256:<ID>". The CRI
// image id is the CONFIG digest (f653834e...), and after the tag step its
// repoDigests contain the pinned ref. containerd's CRI ContainerStatus
// reports imageRef = repoDigests[0] when the image has any repo digest, else
// the CRI image id (containerd pkg/cri/server/container_status.go
// toCRIContainerStatus), and the kubelet copies that into
// status.containerStatuses[].imageID. criImageRef below is that rule.

const (
	sealedL0CVerificationSHA = "b7d2bda07b83f25f1e7f00639a15f0d11f41738fa581a83a21c8ab1033377df4"
	sealedL0CCheckOnlySHA    = "481acbfe15e1a75358a571e5429ea1c4b4bb2004cf0b9a229ff2893a7d51e7b2"

	realRepo      = "registry.example.invalid/retired-project/arena-dependencies/arena-runtime"
	realGoodRef   = realRepo + "@sha256:c93b741557bcacc9e73c92b1210cf49745e1f971b930e6c87b161c9f3b7dae8e"
	realGoodCfgID = "sha256:f653834e54403bc65c236a3271a8651f434eb4fedec512924657f78db6cb6a7e"
)

// The bad analog: a derived image of the same repo, loaded and tagged the
// same way (its own manifest digest and config digest; synthetic values).
var (
	realBadRef   = realRepo + "@sha256:" + strings.Repeat("b0", 32)
	realBadCfgID = "sha256:" + strings.Repeat("c1", 32)
)

type criImage struct {
	ID          string
	RepoDigests []string
}

// criImageRef is containerd's CRI imageRef rule (see above).
func criImageRef(img criImage) string {
	if len(img.RepoDigests) > 0 {
		return img.RepoDigests[0]
	}

	return img.ID
}

func sealedBytes(t *testing.T, name, want string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/bad-deploy/sealed/" + name)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("%s is not the sealed evidence copy: %s", name, got)
	}

	return raw
}

var l0cKubeletLine = regexp.MustCompile(`^kubelet_id (sha256:[0-9a-f]{64}) repoDigests \[(.*)\]$`)

// sealedPostTag returns, per node, the candidate image as the CRI reported
// it after the L0-completion tag step.
func sealedPostTag(t *testing.T) map[string]criImage {
	t.Helper()
	out := map[string]criImage{}
	node := ""
	for _, line := range strings.Split(string(sealedBytes(t, "independent-verification.txt", sealedL0CVerificationSHA)), "\n") {
		if strings.HasPrefix(line, "== ") {
			node = strings.TrimPrefix(line, "== ")

			continue
		}
		m := l0cKubeletLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		img := criImage{ID: m[1]}
		for _, d := range strings.Split(m[2], ",") {
			if d = strings.Trim(strings.TrimSpace(d), "'"); d != "" {
				img.RepoDigests = append(img.RepoDigests, d)
			}
		}
		out[node] = img
	}
	if len(out) != 3 {
		t.Fatalf("sealed post-tag state has %d nodes", len(out))
	}

	return out
}

// sealedPreTag returns the same image before the tag step (no digest ref).
func sealedPreTag(t *testing.T) map[string]criImage {
	t.Helper()
	var doc struct {
		Before map[string]struct {
			KubeletImageID string   `json:"kubelet_image_id"`
			RepoDigests    []string `json:"repo_digests"`
		} `json:"before"`
	}
	if err := json.Unmarshal(sealedBytes(t, "check-only-real-nodes.json", sealedL0CCheckOnlySHA), &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]criImage{}
	for n, b := range doc.Before {
		out[n] = criImage{ID: b.KubeletImageID, RepoDigests: b.RepoDigests}
	}
	if len(out) != 3 {
		t.Fatalf("sealed pre-tag state has %d nodes", len(out))
	}

	return out
}

func sortedNodes(m map[string]criImage) []string {
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)

	return out
}

// realBinding is the binding the v6 driver emits for a replicas=1 world
// target (min_replicas 1) with the real good ref.
func realBinding(t Target) Target {
	t.BadImages = map[string]string{"1": realBadRef}
	b := bdBinding(1)
	b.GoodImage = realGoodRef
	v := b.Variants["1"]
	v.Image = realBadRef
	b.Variants["1"] = v
	t.BadDeploy = b

	return t
}

func newRealRefWorld(t *testing.T, good, bad criImage) *bdWorld {
	t.Helper()
	c := newBDClusterRefs(1, realGoodRef, realBadRef, map[string]string{realGoodRef: criImageRef(good), realBadRef: criImageRef(bad)})

	return newBDWorldOn(t, c, func(cfg *Config) { cfg.Targets[refKube] = realBinding(cfg.Targets[refKube]) })
}

func TestDEF010C2SealedContainerdMapping(t *testing.T) {
	for _, n := range sortedNodes(sealedPostTag(t)) {
		img := sealedPostTag(t)[n]
		if img.ID != realGoodCfgID || criImageRef(img) != realGoodRef {
			t.Fatalf("%s: CRI id %s, imageRef %s", n, img.ID, criImageRef(img))
		}
		if d, ok := runningDigest(criImageRef(img)); !ok || "sha256:"+d != realGoodRef[len(realRepo)+1:] {
			t.Fatalf("%s: running digest %q of the real imageRef is not the pinned digest", n, d)
		}
	}
	for n, img := range sealedPreTag(t) {
		if criImageRef(img) != realGoodCfgID {
			t.Fatalf("%s: pre-tag imageRef %s", n, criImageRef(img))
		}
	}
}

// TestDEF010C2RealGoodRefPassesAndRestores: with the sealed post-tag CRI
// state on every node, the strict path injects and recovers at replicas=1,
// and the restored pods run exactly the pinned good digest again.
func TestDEF010C2RealGoodRefPassesAndRestores(t *testing.T) {
	bad := criImage{ID: realBadCfgID, RepoDigests: []string{realBadRef}}
	for _, n := range sortedNodes(sealedPostTag(t)) {
		t.Run(n, func(t *testing.T) {
			w := newRealRefWorld(t, sealedPostTag(t)[n], bad)
			ctx := context.Background()
			h := w.handle(t)
			m := imageSwap("ep-qualify/F-BAD-DEPLOY")
			if res, err := h.Apply(ctx, m); err != nil || !res.Created {
				t.Fatalf("apply on the real good ref: %+v %v", res, err)
			}
			if good, b := w.c.servingImages(); good != 0 || b != 1 {
				t.Fatalf("after Apply good=%d bad=%d", good, b)
			}
			if rr, err := h.Revert(ctx, m.Key); err != nil || !rr.Removed {
				t.Fatalf("revert: %+v %v", rr, err)
			}
			for _, p := range w.c.pods {
				if !p.terminating && (p.image != realGoodRef || p.imageID != realGoodRef) {
					t.Fatalf("restored pod %s runs %s / %s", p.name, p.image, p.imageID)
				}
			}
		})
	}
}

// TestDEF010C2GateAShapedQualificationAtOneReplicaRealRefs is the Gate-A
// target shape (replicas=1, min_replicas=1, real refs) through the real
// qualification harness.
func TestDEF010C2GateAShapedQualificationAtOneReplicaRealRefs(t *testing.T) {
	w := newRealRefWorld(t, sealedPostTag(t)["arena-day6-worker"], criImage{ID: realBadCfgID, RepoDigests: []string{realBadRef}})
	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err != nil || !rep.Passed {
		t.Fatalf("qualification: passed=%v err=%v steps=%+v", rep.Passed, err, rep.Steps)
	}
	effect, recovered := false, false
	for _, s := range rep.Steps {
		if s.Name == actuator.StepCleanupRecover {
			t.Fatalf("a passing run needed cleanup: %+v", rep.Steps)
		}
		if s.Evidence == nil {
			continue
		}
		ex, aff := f6obs(*s.Evidence, "exercised_ops"), f6obs(*s.Evidence, "bad_image_ops")
		switch s.Name {
		case actuator.StepObserveEffect:
			effect = ex >= 20 && aff > 0 && aff*100 <= ex*50
			t.Logf("faulted phase at replicas=1: %d/%d probes failed", aff, ex)
		case actuator.StepVerifyRecovery:
			recovered = ex >= 20 && aff == 0
		}
	}
	if !effect || !recovered {
		t.Fatalf("effect=%v recovery=%v", effect, recovered)
	}
	if good, bad := w.c.servingImages(); good != 1 || bad != 0 {
		t.Fatalf("after qualification good=%d bad=%d", good, bad)
	}
}

// TestDEF010C2NodeWithoutDigestRefFailsClosedBeforeAnyWrite: the sealed
// pre-tag state (no repo digest, so the kubelet reports the CONFIG digest)
// is refused before anything is written. (In that state a pod could not
// have been started from the digest ref at all; the commander's node check
// in verify_bad_image_v1.py nodes refuses it before any GO.)
func TestDEF010C2NodeWithoutDigestRefFailsClosedBeforeAnyWrite(t *testing.T) {
	w := newRealRefWorld(t, sealedPreTag(t)["arena-day6-worker"], criImage{ID: realBadCfgID, RepoDigests: []string{realBadRef}})
	_, err := w.handle(t).Apply(context.Background(), imageSwap("ep-qualify/F-BAD-DEPLOY"))
	if err == nil || !strings.Contains(err.Error(), "not wholly the pinned good digest") {
		t.Fatalf("pre-tag state: %v", err)
	}
	if n := w.c.count("set image") + w.c.count("annotate"); n != 0 {
		t.Fatalf("refused Apply wrote %d times", n)
	}
}

// TestDEF010C2BadWithoutDigestRefFailsClosedAndCleanupRestores: the bad
// image was loaded but its digest ref was not tagged, so the kubelet
// reports its config digest. Activation fails closed and the qualification
// cleanup restores the exact good digest.
func TestDEF010C2BadWithoutDigestRefFailsClosedAndCleanupRestores(t *testing.T) {
	w := newRealRefWorld(t, sealedPostTag(t)["arena-day6-worker"], criImage{ID: realBadCfgID})
	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err == nil || rep.Passed || !strings.Contains(err.Error(), "digest other than the pinned one") {
		t.Fatalf("untagged bad image: passed=%v err=%v", rep.Passed, err)
	}
	requireCleanupOK(t, rep)
	if good, bad := w.c.servingImages(); good != 1 || bad != 0 {
		t.Fatalf("cleanup left good=%d bad=%d", good, bad)
	}
	for _, p := range w.c.pods {
		if !p.terminating && p.imageID != realGoodRef {
			t.Fatalf("restored pod %s runs %s", p.name, p.imageID)
		}
	}
	if in, err := w.handle(t).Inspect(context.Background(), provider.MutationKey("ep-qualify/F-BAD-DEPLOY")); err == nil && in.Presence == provider.Present {
		t.Fatalf("fault still present after cleanup: %+v", in)
	}
}

// episodeBDTarget is the E-bad-deploy episode target: the world service as
// deployment, no namespace, and a binding without UIDs (they do not exist
// until the episode world is materialized; ownership labels still apply).
func episodeBDTarget() Target {
	t := realBinding(Target{Kind: provider.KindKubernetes, Scope: ScopeEpisode, Deployment: testDeploy, Container: testContainer, ReplacementTimeoutSec: 30})
	t.BadDeploy.NamespaceUID, t.BadDeploy.DeploymentUID = "", ""

	return t
}

// TestDEF010C2EpisodeBindingInjectsAndRestoresOnTheBoundWorld: the episode
// shape validates without UIDs (and refuses UIDs), resolves only after the
// episode world is bound, injects and rolls back through the same strict
// path, never claims recovery without the episode's caller evidence, and
// still refuses a namespace that is not an owned arena-ctl world.
func TestDEF010C2EpisodeBindingInjectsAndRestoresOnTheBoundWorld(t *testing.T) {
	withUIDs := episodeBDTarget()
	withUIDs.BadDeploy.NamespaceUID = bdNSUID
	if err := (Config{Targets: map[provider.Ref]Target{refKube: withUIDs}}).Validate(); err == nil {
		t.Fatal("an episode binding naming UIDs was accepted")
	}
	for _, owned := range []bool{true, false} {
		c := newBDClusterRefs(1, realGoodRef, realBadRef, map[string]string{realGoodRef: realGoodRef, realBadRef: realBadRef})
		if !owned {
			delete(c.nsLabels, ownedLabel)
		}
		w := newBDWorldOn(t, c, func(cfg *Config) {
			cfg.Targets = map[provider.Ref]Target{refKube: episodeBDTarget()}
			cfg.Qualify = map[string]provider.Ref{}
		})
		if _, err := w.r.Resolve(context.Background(), refKube); err == nil {
			t.Fatal("an episode target resolved before its world was bound")
		}
		if err := w.r.BindEpisode(BoundWorld{Namespace: testNS}); err != nil {
			t.Fatal(err)
		}
		h := w.handle(t)
		m := imageSwap("ep-d8c2/F-BAD-DEPLOY")
		res, err := h.Apply(context.Background(), m)
		if !owned {
			if err == nil || !strings.Contains(err.Error(), "owned") || w.c.count("set image") != 0 {
				t.Fatalf("unowned episode namespace: %v (writes %d)", err, w.c.count("set image"))
			}

			continue
		}
		if err != nil || !res.Created {
			t.Fatalf("episode apply: %+v %v", res, err)
		}
		// The strict path rolls the exact good digest back onto every
		// serving pod, but an episode F6 recovery is dated only from the
		// episode's own caller evidence (kube.go awaitWorkloadSettled).
		// This bound world has no callers of the target, so the
		// recovery is NOT claimed and the journal stays active: E-bad-deploy
		// must target a service with in-world callers.
		rr, err := h.Revert(context.Background(), m.Key)
		if err == nil || rr.Removed || !strings.Contains(err.Error(), "no in-world workload") {
			t.Fatalf("episode revert without caller evidence: %+v %v", rr, err)
		}
		if good, bad := w.c.servingImages(); good != 1 || bad != 0 {
			t.Fatalf("episode restore good=%d bad=%d", good, bad)
		}
		if !strings.Contains(w.c.journal(), `"s":"`+stateActive+`"`) {
			t.Fatalf("journal cleared without caller evidence: %s", w.c.journal())
		}
	}
}
