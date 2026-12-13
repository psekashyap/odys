package live

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

// Runtime-control enablement is qualification SETUP, not actuator behaviour.
// The arena-node binary defaults to the control listener disabled. Generated
// Arena worlds enable it on every service (so an episode needs no setup and
// episode-scoped targets refuse EnableRuntimeControl); for any other
// workload the operator opts a designated qualification target in
// (Target.EnableRuntimeControl). Setup
// then sets the one allowlisted variable through the shared kubectl adapter,
// after journaling the original setting on the Deployment, and restore puts
// the original setting back. Both steps are idempotent, and nothing here is
// reachable from an actuator or an EpisodePlan.
const (
	setupAnnotation = "arena.internal/qualify-runtime-control"
	rolloutTimeout  = 180
	enabledValue    = "enabled"
)

// setupJournal is the captured original configuration.
type setupJournal struct {
	Had  bool   `json:"h"`
	Prev string `json:"p"`
}

func (r *Resolver) setupTarget(ref provider.Ref) (Target, error) {
	t, ok := r.cfg.Targets[ref]
	if !ok || !t.EnableRuntimeControl || t.Deployment == "" {
		return Target{}, fmt.Errorf("runtime control setup was not explicitly requested for %q", ref)
	}

	return t, nil
}

// EnableRuntimeControl prepares the operator-designated workload. Repeating it
// changes nothing further.
func (r *Resolver) EnableRuntimeControl(ctx context.Context, ref provider.Ref) error {
	t, err := r.setupTarget(ref)
	if err != nil {
		return err
	}

	d, err := r.kube.GetDeployment(ctx, t.Namespace, t.Deployment)
	if err != nil {
		return fmt.Errorf("read workload for runtime control setup: %w", err)
	}
	current, has := d.Env[t.Container][intervention.EnvControl]

	// Journal first: once the original is recorded, a crash anywhere later
	// still leaves restore able to put it back.
	if _, journaled := d.Annotations[setupAnnotation]; !journaled {
		raw, _ := json.Marshal(setupJournal{Had: has, Prev: current})
		if err := r.kube.Annotate(ctx, t.Namespace, t.Deployment, setupAnnotation, string(raw)); err != nil {
			return fmt.Errorf("journal original runtime control setting: %w", err)
		}
	}

	if has && current == enabledValue {
		return nil
	}
	if err := r.kube.SetEnv(ctx, t.Namespace, t.Deployment, t.Container, intervention.EnvControl, enabledValue); err != nil {
		return fmt.Errorf("enable runtime control: %w", err)
	}

	return r.kube.RolloutStatus(ctx, t.Namespace, t.Deployment, rolloutTimeout)
}

// RestoreRuntimeControl returns the workload to the journaled original
// setting. With no journal it is a no-op, so repeating it is safe.
func (r *Resolver) RestoreRuntimeControl(ctx context.Context, ref provider.Ref) error {
	t, err := r.setupTarget(ref)
	if err != nil {
		return err
	}

	d, err := r.kube.GetDeployment(ctx, t.Namespace, t.Deployment)
	if err != nil {
		return fmt.Errorf("read workload for runtime control restore: %w", err)
	}
	raw, ok := d.Annotations[setupAnnotation]
	if !ok {
		return nil
	}

	var j setupJournal
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return fmt.Errorf("runtime control journal is unreadable")
	}

	current, has := d.Env[t.Container][intervention.EnvControl]
	switch {
	case j.Had && (!has || current != j.Prev):
		if err := r.kube.SetEnv(ctx, t.Namespace, t.Deployment, t.Container, intervention.EnvControl, j.Prev); err != nil {
			return fmt.Errorf("restore runtime control: %w", err)
		}
		if err := r.kube.RolloutStatus(ctx, t.Namespace, t.Deployment, rolloutTimeout); err != nil {
			return err
		}
	case !j.Had && has:
		if err := r.kube.UnsetEnv(ctx, t.Namespace, t.Deployment, t.Container, intervention.EnvControl); err != nil {
			return fmt.Errorf("restore runtime control: %w", err)
		}
		if err := r.kube.RolloutStatus(ctx, t.Namespace, t.Deployment, rolloutTimeout); err != nil {
			return err
		}
	}

	return r.kube.RemoveAnnotation(ctx, t.Namespace, t.Deployment, setupAnnotation)
}

func restoreContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Minute)
}
