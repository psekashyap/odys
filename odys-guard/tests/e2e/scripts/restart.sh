#!/usr/bin/env bash
# Restart Guard (a new pod on the same state volume) and re-create the port-forwards. Used as
# GUARD_RESTART_CMD by the restart scenario: the pending approval must survive, rebuilt from the log.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
kc -n "${GUARD_NAMESPACE}" rollout restart "deploy/${GUARD_RELEASE}" >/dev/null
kc -n "${GUARD_NAMESPACE}" rollout status "deploy/${GUARD_RELEASE}" --timeout=180s >/dev/null
exec "$(dirname "${BASH_SOURCE[0]}")/port-forward.sh"
