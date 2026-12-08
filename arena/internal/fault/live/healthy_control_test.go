package live

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// hcCluster is a fake kube-apiserver + Deployment controller for the two
// healthy-control actions: each Sleep advances the controller one step.
type hcCluster struct {
	ns       string
	owned    bool
	deps     map[string]*hcDeploy
	seq      int
	calls    []string
	now      time.Time
	downStep bool // the controller takes every old pod down before the new one is Ready
	stuck    bool // the new revision never becomes Ready
}

type hcDeploy struct {
	replicas int
	image    string
	ann      map[string]string
	pods     []hcPod
}

type hcPod struct {
	name  string
	ready bool
	rev   string
}

func newHCCluster() *hcCluster {
	c := &hcCluster{ns: "arena-ep-1", owned: true, deps: map[string]*hcDeploy{}, now: time.Unix(1_700_000_000, 0)}
	for _, n := range []string{"svc-001", healthycontrol.TrafficDeployment} {
		d := &hcDeploy{replicas: 1, image: "reg.example/arena/node@sha256:11", ann: map[string]string{}}
		c.deps[n] = d
		c.addPod(n, d)
	}

	return c
}

func (c *hcCluster) rev(d *hcDeploy) string { return fmt.Sprint(d.ann) }

func (c *hcCluster) addPod(name string, d *hcDeploy) {
	c.seq++
	d.pods = append(d.pods, hcPod{name: fmt.Sprintf("%s-%d", name, c.seq), rev: c.rev(d)})
}

// step is one reconcile of every deployment.
func (c *hcCluster) step() {
	for name, d := range c.deps {
		var keep []hcPod
		cur := c.rev(d)
		newPods, oldReady := 0, 0
		for _, p := range d.pods {
			if p.rev == cur {
				newPods++
			} else if p.ready {
				oldReady++
			}
		}
		for i := range d.pods {
			if d.pods[i].rev == cur && !c.stuck {
				d.pods[i].ready = true
			}
		}
		newReady := 0
		for _, p := range d.pods {
			if p.rev == cur && p.ready {
				newReady++
			}
		}
		for _, p := range d.pods {
			if p.rev != cur && (newReady >= d.replicas || c.downStep) {
				continue // old pod removed once the new revision serves (maxUnavailable 0)
			}
			keep = append(keep, p)
		}
		d.pods = keep
		for n := 0; n < d.replicas-newPods; n++ {
			c.addPod(name, d)
		}
		for len(d.pods) > d.replicas && d.pods[0].rev == cur {
			d.pods = d.pods[1:] // scale down
		}
	}
}

func (c *hcCluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	cmd := strings.Join(args, " ")
	c.calls = append(c.calls, cmd)
	out := func(v any) (kubectl.Result, error) {
		b, _ := json.Marshal(v)
		return kubectl.Result{Stdout: b}, nil
	}
	labels := func(name string) map[string]string {
		if !c.owned {
			return map[string]string{}
		}

		return map[string]string{ownedLabel: "true", managedByLabel: managedByValue, appNameLabel: name}
	}
	switch {
	case args[0] == "get" && args[1] == "namespace":
		return out(map[string]any{"metadata": map[string]any{"name": c.ns, "labels": labels("")}})
	case args[0] == "get" && args[1] == "deployment":
		d := c.deps[args[2]]
		return out(map[string]any{"metadata": map[string]any{"labels": labels(args[2])}, "spec": map[string]any{
			"replicas": d.replicas, "selector": map[string]any{"matchLabels": map[string]string{appNameLabel: args[2]}},
			"template": map[string]any{"metadata": map[string]any{"annotations": d.ann},
				"spec": map[string]any{"containers": []any{map[string]string{"name": "arena-node", "image": d.image}}}}}})
	case args[0] == "get" && args[1] == "pods":
		name := strings.TrimPrefix(args[5], appNameLabel+"=")
		var items []any
		for _, p := range c.deps[name].pods {
			st := "False"
			if p.ready {
				st = "True"
			}
			items = append(items, map[string]any{"metadata": map[string]any{"name": p.name},
				"spec":   map[string]any{"containers": []any{map[string]string{"name": "arena-node", "image": c.deps[name].image}}},
				"status": map[string]any{"phase": "Running", "conditions": []any{map[string]string{"type": "Ready", "status": st}}}})
		}
		return out(map[string]any{"items": items})
	case args[0] == "patch":
		var p struct {
			Spec struct {
				Template struct {
					Metadata struct {
						Annotations map[string]string `json:"annotations"`
					} `json:"metadata"`
				} `json:"template"`
			} `json:"spec"`
		}
		_ = json.Unmarshal([]byte(args[len(args)-1]), &p)
		d := c.deps[strings.TrimPrefix(args[1], "deployment/")]
		for k, v := range p.Spec.Template.Metadata.Annotations {
			d.ann[k] = v
		}
		return kubectl.Result{}, nil
	case args[0] == "scale":
		var n int
		_, _ = fmt.Sscanf(args[2], "--replicas=%d", &n)
		c.deps[strings.TrimPrefix(args[1], "deployment/")].replicas = n
		return kubectl.Result{}, nil
	}

	return kubectl.Result{}, fmt.Errorf("unexpected kubectl %s", cmd)
}

func (c *hcCluster) resolver(t *testing.T) *Resolver {
	t.Helper()
	kube, err := kubectl.New(c)
	if err != nil {
		t.Fatal(err)
	}

	return &Resolver{kube: kube, episode: &episodeBinding{namespace: c.ns}, deps: Deps{
		Now:   func() time.Time { return c.now },
		Sleep: func(context.Context, time.Duration) error { c.now = c.now.Add(controlPoll); c.step(); return nil },
	}}
}

func TestHarmlessRolloutReplacesEveryPodOnTheSameImage(t *testing.T) {
	c := newHCCluster()
	c.step() // the initial pods are Ready
	ev, err := c.resolver(t).HarmlessRollout(context.Background(), "svc-001", "ep-1")
	if err != nil {
		t.Fatal(err)
	}
	if ev.Images["arena-node"] != "reg.example/arena/node@sha256:11" || ev.Replicas != 1 || ev.ReadyPods != 1 {
		t.Fatalf("evidence %+v", ev)
	}
	if len(ev.PodsBefore) != 1 || len(ev.PodsAfter) != 1 || ev.PodsBefore[0] == ev.PodsAfter[0] {
		t.Fatalf("not every pod was replaced: %+v", ev)
	}
	if c.deps["svc-001"].ann[healthycontrol.RolloutAnnotation] != "ep-1" || c.deps["svc-001"].image != "reg.example/arena/node@sha256:11" {
		t.Fatalf("template %+v", c.deps["svc-001"])
	}
	for _, call := range c.calls {
		if strings.HasPrefix(call, "set ") || strings.HasPrefix(call, "delete ") || strings.HasPrefix(call, "scale ") {
			t.Fatalf("the harmless rollout did more than patch the template annotation: %s", call)
		}
	}
}

func TestHarmlessRolloutFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		set     func(c *hcCluster)
		service string
		want    string
	}{
		"service down mid-rollout": {func(c *hcCluster) { c.step(); c.downStep = true }, "svc-001", "no Ready pod"},
		"never completes":          {func(c *hcCluster) { c.step(); c.stuck = true }, "svc-001", "did not complete"},
		"not healthy before":       {func(*hcCluster) {}, "svc-001", "not healthy before"},
		"not owned":                {func(c *hcCluster) { c.step(); c.owned = false }, "svc-001", "not an owned arena-ctl"},
		"not a world service":      {func(c *hcCluster) { c.step() }, "kube-dns", "not a world service"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newHCCluster()
			tc.set(c)
			_, err := c.resolver(t).HarmlessRollout(context.Background(), tc.service, "ep-1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHarmlessRolloutNeedsABoundEpisode(t *testing.T) {
	c := newHCCluster()
	r := c.resolver(t)
	r.episode = nil
	if _, err := r.HarmlessRollout(context.Background(), "svc-001", "ep-1"); err == nil || len(c.calls) != 0 {
		t.Fatalf("err %v calls %v", err, c.calls)
	}
}

func TestScaleTrafficSurgeAndBack(t *testing.T) {
	c := newHCCluster()
	c.step()
	r := c.resolver(t)
	up, err := r.ScaleTraffic(context.Background(), healthycontrol.SurgeReplicas)
	if err != nil {
		t.Fatal(err)
	}
	if up.From != 1 || up.To != 2 || up.ReadyPods != 2 {
		t.Fatalf("surge %+v", up)
	}
	down, err := r.ScaleTraffic(context.Background(), healthycontrol.TrafficReplicas)
	if err != nil {
		t.Fatal(err)
	}
	if down.From != 2 || down.To != 1 || down.ReadyPods != 1 {
		t.Fatalf("back %+v", down)
	}
	if _, err := r.ScaleTraffic(context.Background(), 3); err == nil {
		t.Fatal("a surge above the bound was accepted")
	}
	if n := c.deps["svc-001"]; n.replicas != 1 || len(n.ann) != 0 {
		t.Fatalf("the surge touched a world service: %+v", n)
	}
}

func TestScaleTrafficRefusesAnUnownedDriver(t *testing.T) {
	c := newHCCluster()
	c.step()
	c.owned = false
	if _, err := c.resolver(t).ScaleTraffic(context.Background(), 2); err == nil {
		t.Fatal("an unowned namespace was scaled")
	}
	for _, call := range c.calls {
		if strings.HasPrefix(call, "scale ") {
			t.Fatalf("scaled: %v", c.calls)
		}
	}
}
