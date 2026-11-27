package remediation

import (
	"context"
	"fmt"

	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// Ownership labels every arena-ctl generated world carries (worldgen; the
// same pair fault/live checks for F-BAD-DEPLOY).
const (
	ownedLabel     = "arena.aiops/owned"
	managedByLabel = "app.kubernetes.io/managed-by"
	managedByValue = "arena-ctl"
)

// verbs is the complete allowlist of kubectl invocations this package will
// ever make (besides the read-only namespace ownership check).
var verbs = map[Action][]string{
	ActionRolloutUndo:     {"rollout", "undo"},
	ActionRestartWorkload: {"rollout", "restart"},
}

// KubectlExecutor is the Executor over internal/kubectl. Its Runner must
// carry the run's explicit kube context (kubectl.ExecRunner with
// RequireExplicitContext).
type KubectlExecutor struct {
	Runner kubectl.Runner
	// Namespace is the one world namespace of the episode this executor
	// serves (arena-<episode-id>). Every other namespace is refused, even
	// another owned arena world.
	Namespace string
}

// Run refuses any action outside the allowlist and any namespace that is
// not this episode's own, live, arena-ctl owned world namespace, then runs
// exactly one kubectl rollout verb against deployment/<deployment> there.
func (k KubectlExecutor) Run(ctx context.Context, action Action, namespace, deployment string) error {
	verb, ok := verbs[action]
	if !ok {
		return fmt.Errorf("%w: action %q is not allowlisted", ErrRefused, action)
	}
	if err := CheckWorldNamespace(namespace); err != nil {
		return err
	}
	if namespace != k.Namespace {
		return fmt.Errorf("%w: namespace %q is not this episode's world namespace %q", ErrRefused, namespace, k.Namespace)
	}
	if !targetRe.MatchString(deployment) {
		return fmt.Errorf("%w: deployment %q", ErrRefused, deployment)
	}
	adapter, err := kubectl.New(k.Runner)
	if err != nil {
		return err
	}
	ns, found, err := adapter.GetNamespace(ctx, namespace)
	if err != nil {
		return fmt.Errorf("read namespace: %w", err)
	}
	if !found || ns.Deleting || ns.Labels[ownedLabel] != "true" || ns.Labels[managedByLabel] != managedByValue {
		return fmt.Errorf("%w: namespace %q is not an owned arena-ctl world", ErrRefused, namespace)
	}
	args := append(append([]string{}, verb...), "deployment/"+deployment, "-n", namespace)
	_, err = k.Runner.Run(ctx, args...)

	return err
}
