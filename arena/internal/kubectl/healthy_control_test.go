package kubectl

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The two adapter operations of the healthy-control scenarios
// (internal/healthycontrol): a pod-template annotation patch and a scale.

func TestTemplateAnnotationPatchAndScaleArguments(t *testing.T) {
	a, r := adapter(t, nil)
	ctx := context.Background()

	if err := a.PatchTemplateAnnotation(ctx, "arena-w1", "svc-002", "arena.aiops/harmless-rollout", "ep-1"); err != nil {
		t.Fatal(err)
	}
	if err := a.Scale(ctx, "arena-w1", "arena-traffic", 2); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`patch deployment/svc-002 -n arena-w1 --type=strategic -p {"spec":{"template":{"metadata":{"annotations":{"arena.aiops/harmless-rollout":"ep-1"}}}}}`,
		"scale deployment/arena-traffic --replicas=2 -n arena-w1",
	}
	if len(r.calls) != len(want) {
		t.Fatalf("calls %v", r.calls)
	}
	for i, w := range want {
		if got := strings.Join(r.calls[i], " "); got != w {
			t.Errorf("call %d\n got %s\nwant %s", i, got, w)
		}
	}
	for _, err := range []error{
		a.PatchTemplateAnnotation(ctx, "ns", "d", "-bad", "v"),
		a.PatchTemplateAnnotation(ctx, "ns", "d", "k", "a\nb"),
		a.Scale(ctx, "ns", "d", -1),
		a.Scale(ctx, "ns", "d", 11),
		a.Scale(ctx, "ns", "--all", 1),
	} {
		if !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("accepted: %v", err)
		}
	}
	if len(r.calls) != len(want) {
		t.Fatalf("invalid input reached kubectl: %v", r.calls)
	}
}

func TestDeploymentReadsTemplateAnnotations(t *testing.T) {
	a, _ := adapter(t, map[string]string{"get deployment svc-002 -n ns -o json": `{"metadata":{"uid":"u"},"spec":{"replicas":1,
		"selector":{"matchLabels":{"app.kubernetes.io/name":"svc-002"}},"template":{"metadata":{"annotations":{"k":"v"}},
		"spec":{"containers":[{"name":"arena-node","image":"img@sha256:00"}]}}}}`})
	d, err := a.GetDeployment(context.Background(), "ns", "svc-002")
	if err != nil {
		t.Fatal(err)
	}
	if d.TemplateAnnotations["k"] != "v" || d.Images["arena-node"] != "img@sha256:00" {
		t.Fatalf("deployment %+v", d)
	}
}
