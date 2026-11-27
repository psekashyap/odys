// Package sandboxgate is a pure, fail-closed authorization policy for an
// action in an isolated local sandbox. It evaluates a fully described
// request against a pinned environment and namespace and answers with a
// verdict; it never chooses, schedules or executes an action.
//
// What this package is not: it has no Kubernetes client, no network, no
// credentials, no clock of its own (the caller states Now) and no way to
// verify the approval, qualification or evidence facts it is told; those
// assertions are the caller's and must themselves be independently
// established before a permit means anything. A permit is the reason string
// POLICY_PERMIT_ONLY_NOT_EXECUTED: a policy answer, not permission to actuate.
// No qualified sandbox environment, RBAC, approval channel or action adapter
// exists at the time of writing; live remediation is not operational.
package sandboxgate
