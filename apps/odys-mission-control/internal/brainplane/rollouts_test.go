package brainplane_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// viewWithRollouts is the fixture view with the rollouts section the arena
// brainview now carries (brainview.Rollout: workload, revision, opaque
// per-episode image id, start, end), given out of canonical order.
func viewWithRollouts() brainplane.ArenaView {
	v := archivetest.View()
	s, e := v.Window.Start.Add(5*time.Second), v.Window.Start.Add(20*time.Second)
	before := v.Window.Start.Add(-30 * time.Second)
	v.Kubernetes.Rollouts = []brainplane.ArenaRollout{
		{Workload: "svc-a", Revision: 2, ImageID: "img-0123456789abcdef", Start: &s, End: &e},
		{Workload: "svc-a", Revision: 1, ImageID: "img-fedcba9876543210", Start: &before},
		{Workload: "svc-a", Revision: 3},
	}

	return v
}

func TestRolloutsAreAcceptedInTheirExactShape(t *testing.T) {
	b, err := brainplane.MarshalArenaView(viewWithRollouts())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"rollouts":[{"workload":"svc-a","revision":1,"image_id":"img-fedcba9876543210"`)) {
		t.Fatalf("canonical order is workload, revision: %s", b)
	}
	v, err := brainplane.DecodeArenaView(b)
	if err != nil {
		t.Fatal(err)
	}
	var sink brainplane.CollectSink
	sum, err := brainplane.VerifyArenaStream(bytes.NewReader(b), &sink, 0)
	if err != nil || sum.Rollouts != 3 || !reflect.DeepEqual(sink.View, v) {
		t.Fatalf("the streaming verifier: %v %d", err, sum.Rollouts)
	}
	// the writer encodes the same bytes element by element
	metrics, kube := brainplane.CanonicalArenaParts(v)
	var out bytes.Buffer
	w := brainplane.NewArenaViewWriter(&out, v.SchemaVersion, v.Window, v.Completeness)
	for _, x := range v.Logs {
		_ = w.Log(x)
	}
	for _, x := range metrics {
		_ = w.Metric(x)
	}
	for _, x := range v.Traces {
		_ = w.Span(x)
	}
	for _, x := range kube.Pods {
		_ = w.Pod(x)
	}
	for _, x := range kube.Deployments {
		_ = w.Deployment(x)
	}
	for _, x := range kube.Events {
		_ = w.Event(x)
	}
	for _, x := range kube.Rollouts {
		_ = w.Rollout(x)
	}
	if err := w.Close(); err != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatalf("the writer differs from MarshalArenaView: %v\n%s\n%s", err, out.Bytes(), b)
	}
	// projected window-relative, and the episode decodes strictly
	ep, err := brainplane.ProjectArenaView(v, strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	r := ep.Kubernetes.Rollouts
	if len(r) != 3 || *r[0].StartS != -30 || r[0].EndS != nil || *r[1].StartS != 5 || *r[1].EndS != 20 || r[2].ImageID != "" {
		t.Fatalf("projected rollouts: %+v", r)
	}
	raw, _ := json.Marshal(ep)
	if _, err := brainplane.Decode(raw); err != nil {
		t.Fatal(err)
	}
	// a view without rollouts has no rollouts key at all
	plain, _ := brainplane.MarshalArenaView(archivetest.View())
	if bytes.Contains(plain, []byte("rollouts")) {
		t.Fatal("an empty rollouts list is omitted")
	}
}

func TestRolloutsAreStrictAndNeverCarryAnImageNameOrDigest(t *testing.T) {
	base, err := brainplane.MarshalArenaView(viewWithRollouts())
	if err != nil {
		t.Fatal(err)
	}
	rep := func(old, new string) []byte {
		if !bytes.Contains(base, []byte(old)) {
			t.Fatalf("fixture lacks %s", old)
		}
		return bytes.Replace(base, []byte(old), []byte(new), 1)
	}
	id := `"image_id":"img-fedcba9876543210"`
	for name, b := range map[string][]byte{
		"a digest":                     rep(id, `"image_id":"sha256:4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945"`),
		"an image name and tag":        rep(id, `"image_id":"nginx:1.25"`),
		"a registry reference":         rep(id, `"image_id":"registry.example.com/arena/svc-a:v1"`),
		"a reference pinned by digest": rep(id, `"image_id":"svc-a@sha256:4f53cda18c2baa0c"`),
		"upper-case hex":               rep(id, `"image_id":"img-FEDCBA9876543210"`),
		"a short id":                   rep(id, `"image_id":"img-fedcba987654321"`),
		"an image field":               rep(id, id+`,"image":"nginx:1.25"`),
		"a digest field":               rep(id, id+`,"digest":"sha256:4f53"`),
		"a negative revision":          rep(`"revision":1,"image_id"`, `"revision":-1,"image_id"`),
		"an empty list":                bytes.Replace(archivetestView(t), []byte(`]}}`), []byte(`],"rollouts":[]}}`), 1),
		"out of order":                 rep(`"revision":1,"image_id"`, `"revision":9,"image_id"`),
	} {
		_, whole := brainplane.DecodeArenaView(b)
		_, stream := brainplane.VerifyArenaStream(bytes.NewReader(b), nil, 0)
		if !errors.Is(whole, brainplane.ErrArenaViewInvalid) || !errors.Is(stream, brainplane.ErrArenaViewInvalid) {
			t.Errorf("%s: accepted (whole %v, stream %v)", name, whole, stream)
		}
	}
	v := viewWithRollouts()
	v.Kubernetes.Rollouts[0].End = &v.Window.Start
	if _, err := brainplane.MarshalArenaView(v); !errors.Is(err, brainplane.ErrArenaViewInvalid) {
		t.Fatalf("a rollout that ends before it starts: %v", err)
	}
	// the episode side refuses the same image-like ids
	ep, err := brainplane.ProjectArenaView(viewWithRollouts(), strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"nginx:1.25", "sha256:4f53cda18c2baa0c", "img-0123"} {
		ep.Kubernetes.Rollouts[0].ImageID = bad
		if err := brainplane.Validate(ep); !errors.Is(err, brainplane.ErrInvalidEpisode) {
			t.Fatalf("episode image_id %q: %v", bad, err)
		}
	}
}

func archivetestView(t *testing.T) []byte {
	t.Helper()
	b, err := brainplane.MarshalArenaView(archivetest.View())
	if err != nil {
		t.Fatal(err)
	}

	return b
}
