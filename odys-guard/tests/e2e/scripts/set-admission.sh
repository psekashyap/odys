#!/usr/bin/env bash
# Set admission.validationActions of the installed release (GUARD_ADMISSION_CMD of tests/lane_b.rs):
#   set-admission.sh Warn,Audit      observe
#   set-admission.sh Deny            enforce (the fixture install)
# The bindings change at once; Guard's config carries the value for `guard status`, so the upgrade rolls a
# new pod, and the port-forwards are re-created.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
actions="${1:?usage: set-admission.sh <Deny|Warn,Audit|...>}"
[[ "${actions}" =~ ^[A-Za-z]+(,[A-Za-z]+)*$ ]] || die "not a list of actions: ${actions}"
helm upgrade "${GUARD_RELEASE}" "${GUARD_ROOT}/deploy/helm/odys-guard" \
  --kube-context "${KUBE_CONTEXT}" --namespace "${GUARD_NAMESPACE}" \
  --reuse-values --set "admission.validationActions={${actions}}" >/dev/null
exec "$(dirname "${BASH_SOURCE[0]}")/port-forward.sh"
