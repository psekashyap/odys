#!/usr/bin/env bash
# Install the policy file named by GUARD_POLICY_FILE as Guard's policy (GUARD_POLICY_CMD of the suites).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
[[ -f "${GUARD_POLICY_FILE:-}" ]] || die "GUARD_POLICY_FILE must name a policy file"
values="${E2E_OUT}/policy-values.yaml"
{ echo "policy:"; sed 's/^/  /' "${GUARD_POLICY_FILE}"; } > "${values}"
# The policy ConfigMap's checksum is on the pod template: the upgrade rolls a new pod.
helm upgrade "${GUARD_RELEASE}" "${GUARD_ROOT}/deploy/helm/odys-guard" \
  --kube-context "${KUBE_CONTEXT}" --namespace "${GUARD_NAMESPACE}" \
  --reuse-values -f "${values}" >/dev/null
exec "$(dirname "${BASH_SOURCE[0]}")/port-forward.sh"
