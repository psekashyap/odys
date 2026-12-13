package live

// The no-fault control actions of the healthy-control scenarios
// (internal/healthycontrol): a behaviour-preserving rolling update of one
// world service and a scale of the world's own traffic driver. Both act only
// inside the bound episode namespace, only on Deployments arena-ctl owns, and
// fail closed: an action that does not complete exactly as planned is an
// error the harness turns into a FAILED episode, never a silent success.

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// controlPoll spaces the reads while a control action completes.
const controlPoll = 2 * time.Second

var _ healthycontrol.Actuator = (*Resolver)(nil)

// controlNamespace is the bound episode namespace, after checking arena-ctl
// owns it.
func (r *Resolver) controlNamespace(ctx context.Context) (string, error) {
	ep := r.boundEpisode()
	if ep == nil {
		return "", fmt.Errorf("healthy control: the resolver is not bound to an episode world")
	}
	ns, found, err := r.kube.GetNamespace(ctx, ep.namespace)
	if err != nil {
		return "", fmt.Errorf("healthy control: read namespace: %w", err)
	}
	if !found || ns.Deleting || ns.Labels[ownedLabel] != "true" || ns.Labels[managedByLabel] != managedByValue {
		return "", fmt.Errorf("healthy control: namespace %s is not an owned arena-ctl world", ep.namespace)
	}

	return ep.namespace, nil
}

func ownedWorkload(d kubectl.Deployment, name string) error {
	if d.Deleting || d.Labels[ownedLabel] != "true" || d.Labels[managedByLabel] != managedByValue || d.Labels[appNameLabel] != name {
		return fmt.Errorf("healthy control: deployment %s is not an owned arena-ctl workload", name)
	}

	return nil
}

// servingPods are the non-terminating pods of a selector, and how many of
// them are Ready on exactly the given template images.
func (r *Resolver) servingPods(ctx context.Context, ns, selector string, images map[string]string) (names []string, ready, notReady int, err error) {
	pods, err := r.kube.ListPods(ctx, ns, selector)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, p := range pods {
		if p.Terminating {
			continue
		}
		names = append(names, p.Name)
		if p.Ready && maps.Equal(p.Images, images) {
			ready++
		} else {
			notReady++
		}
	}
	sort.Strings(names)

	return names, ready, notReady, nil
}

// HarmlessRollout rolls one world service to a pod template that differs
// only by the healthycontrol.RolloutAnnotation, and waits until the rollout
// completed: every serving pod replaced, Ready, on the unchanged images, at
// the unchanged replica count. The service must keep at least one Ready pod
// at every read (the controller's RollingUpdate never takes the last one
// down); a read with none fails the control.
func (r *Resolver) HarmlessRollout(ctx context.Context, service, value string) (healthycontrol.RolloutEvidence, error) {
	ev := healthycontrol.RolloutEvidence{Service: service, Annotation: healthycontrol.RolloutAnnotation, Value: value}
	if !healthycontrol.ServicePattern.MatchString(service) {
		return ev, fmt.Errorf("healthy control: %q is not a world service", service)
	}
	ns, err := r.controlNamespace(ctx)
	if err != nil {
		return ev, err
	}
	d, err := r.kube.GetDeployment(ctx, ns, service)
	if err != nil {
		return ev, fmt.Errorf("healthy control: read deployment %s: %w", service, err)
	}
	if err := ownedWorkload(d, service); err != nil {
		return ev, err
	}
	if d.TemplateAnnotations[healthycontrol.RolloutAnnotation] == value {
		return ev, fmt.Errorf("healthy control: deployment %s already carries this rollout", service)
	}
	ev.Images, ev.Replicas = maps.Clone(d.Images), d.Replicas
	before, ready, notReady, err := r.servingPods(ctx, ns, d.Selector, d.Images)
	if err != nil {
		return ev, fmt.Errorf("healthy control: list pods of %s: %w", service, err)
	}
	if ready < d.Replicas || notReady > 0 {
		return ev, fmt.Errorf("healthy control: %s is not healthy before the rollout (%d of %d replicas Ready, %d not Ready)",
			service, ready, d.Replicas, notReady)
	}
	ev.PodsBefore = before
	if err := r.kube.PatchTemplateAnnotation(ctx, ns, service, healthycontrol.RolloutAnnotation, value); err != nil {
		return ev, fmt.Errorf("healthy control: patch %s: %w", service, err)
	}
	old := map[string]bool{}
	for _, n := range before {
		old[n] = true
	}
	deadline := r.deps.Now().Add(healthycontrol.MaxRolloutWait)
	for {
		cur, err := r.kube.GetDeployment(ctx, ns, service)
		if err != nil {
			return ev, fmt.Errorf("healthy control: read deployment %s: %w", service, err)
		}
		if !maps.Equal(cur.Images, ev.Images) || cur.Replicas != ev.Replicas {
			return ev, fmt.Errorf("healthy control: the rollout of %s changed its images or replicas", service)
		}
		if cur.TemplateAnnotations[healthycontrol.RolloutAnnotation] != value {
			return ev, fmt.Errorf("healthy control: the template of %s does not carry the rollout", service)
		}
		names, ready, notReady, err := r.servingPods(ctx, ns, cur.Selector, cur.Images)
		if err != nil {
			return ev, fmt.Errorf("healthy control: list pods of %s: %w", service, err)
		}
		if ready == 0 {
			return ev, fmt.Errorf("healthy control: %s had no Ready pod during the rollout (the service was down)", service)
		}
		replaced := true
		for _, n := range names {
			replaced = replaced && !old[n]
		}
		if replaced && notReady == 0 && ready >= ev.Replicas {
			ev.PodsAfter, ev.ReadyPods = names, ready

			return ev, nil
		}
		if !r.deps.Now().Before(deadline) {
			return ev, fmt.Errorf("healthy control: the rollout of %s did not complete within %s", service, healthycontrol.MaxRolloutWait)
		}
		if err := r.deps.Sleep(ctx, controlPoll); err != nil {
			return ev, err
		}
	}
}

// ScaleTraffic sets the world traffic driver's replica count (1 or
// healthycontrol.SurgeReplicas) and waits until exactly that many driver
// pods serve, Ready, on the driver's unchanged image.
func (r *Resolver) ScaleTraffic(ctx context.Context, replicas int) (healthycontrol.ScaleEvidence, error) {
	name := healthycontrol.TrafficDeployment
	ev := healthycontrol.ScaleEvidence{Deployment: name, To: replicas}
	if replicas != healthycontrol.TrafficReplicas && replicas != healthycontrol.SurgeReplicas {
		return ev, fmt.Errorf("healthy control: the traffic driver runs %d or %d replicas, not %d",
			healthycontrol.TrafficReplicas, healthycontrol.SurgeReplicas, replicas)
	}
	ns, err := r.controlNamespace(ctx)
	if err != nil {
		return ev, err
	}
	d, err := r.kube.GetDeployment(ctx, ns, name)
	if err != nil {
		return ev, fmt.Errorf("healthy control: read deployment %s: %w", name, err)
	}
	if err := ownedWorkload(d, name); err != nil {
		return ev, err
	}
	ev.From = d.Replicas
	if err := r.kube.Scale(ctx, ns, name, replicas); err != nil {
		return ev, fmt.Errorf("healthy control: scale %s: %w", name, err)
	}
	deadline := r.deps.Now().Add(healthycontrol.MaxRolloutWait)
	for {
		cur, err := r.kube.GetDeployment(ctx, ns, name)
		if err != nil {
			return ev, fmt.Errorf("healthy control: read deployment %s: %w", name, err)
		}
		if cur.Replicas != replicas || !maps.Equal(cur.Images, d.Images) {
			return ev, fmt.Errorf("healthy control: %s is not at %d replicas of its image", name, replicas)
		}
		names, ready, notReady, err := r.servingPods(ctx, ns, cur.Selector, cur.Images)
		if err != nil {
			return ev, fmt.Errorf("healthy control: list pods of %s: %w", name, err)
		}
		if len(names) == replicas && ready == replicas && notReady == 0 {
			ev.ReadyPods = ready

			return ev, nil
		}
		if !r.deps.Now().Before(deadline) {
			return ev, fmt.Errorf("healthy control: %s did not reach %d Ready replicas within %s", name, replicas, healthycontrol.MaxRolloutWait)
		}
		if err := r.deps.Sleep(ctx, controlPoll); err != nil {
			return ev, err
		}
	}
}
