#!/usr/bin/env bash
# Install Guard into the kind cluster with test values:
#   - a demo namespace, labelled guard.odys.dev/protected=true, with a sample Deployment `web`;
#   - test tokens generated now (never committed) for agent:e2e and operator:e2e, in a Secret;
#   - the chart with the demo namespace allowed, agent:e2e listed, and the admission policy enforcing.
# Writes ${E2E_OUT}/env with what the Rust end-to-end tests need. Safe to run again.
#
#   EXTRA_VALUES="a.yaml b.yaml"  more values files for helm, applied last
#   WAIT=0                        do not wait for the Guard pod to become ready
set -euo pipefail
# shellcheck source=tests/e2e/scripts/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need kubectl helm sha256sum base32

cluster_exists || die "kind cluster ${CLUSTER_NAME} does not exist (run kind-up.sh)"
mkdir -p "${E2E_OUT}/tokens"
chmod 700 "${E2E_OUT}/tokens"

repo="${GUARD_IMAGE%:*}"
tag="${GUARD_IMAGE##*:}"
[[ "${repo}" != "${GUARD_IMAGE}" && "${tag}" != */* ]] || die "GUARD_IMAGE must be <repository>:<tag>"

# --- namespaces --------------------------------------------------------------------------------------
for ns in "${GUARD_NAMESPACE}" "${DEMO_NAMESPACE}"; do
  kc create namespace "${ns}" --dry-run=client -o yaml | kc apply -f - >/dev/null
done
log "namespaces ${GUARD_NAMESPACE} and ${DEMO_NAMESPACE} ready"

# --- tokens ------------------------------------------------------------------------------------------
# A Guard token is ogd_<class>_ followed by 256 random bits in base32; Guard stores only its SHA-256.
new_token() {
  local class="$1" bits
  bits="$(head -c 32 /dev/urandom | base32 -w0 | tr -d '=' | tr '[:upper:]' '[:lower:]')"
  printf 'ogd_%s_%s' "${class}" "${bits}"
}
token_file() { # <file> <class>: create the token once, keep it on later runs
  local file="$1" class="$2"
  if [[ ! -s "${file}" ]]; then
    (umask 077 && new_token "${class}" > "${file}")
  fi
}
hash_line() { # <principal> <token file>
  printf '%s sha256:%s\n' "$1" "$(tr -d '\n' < "$2" | sha256sum | cut -d' ' -f1)"
}

token_file "${E2E_OUT}/tokens/agent.token" agent
token_file "${E2E_OUT}/tokens/agent2.token" agent
token_file "${E2E_OUT}/tokens/operator.token" op
token_file "${E2E_OUT}/tokens/odys.token" agent
hash_line agent:e2e "${E2E_OUT}/tokens/agent.token" > "${E2E_OUT}/tokens/agents"
hash_line agent:e2e2 "${E2E_OUT}/tokens/agent2.token" >> "${E2E_OUT}/tokens/agents"
hash_line agent:odys "${E2E_OUT}/tokens/odys.token" >> "${E2E_OUT}/tokens/agents"
hash_line operator:e2e "${E2E_OUT}/tokens/operator.token" > "${E2E_OUT}/tokens/operators"
kc -n "${GUARD_NAMESPACE}" create secret generic "${GUARD_RELEASE}-tokens" \
  --from-file=agents="${E2E_OUT}/tokens/agents" \
  --from-file=operators="${E2E_OUT}/tokens/operators" \
  --dry-run=client -o yaml | kc apply -f - >/dev/null
log "tokens for agent:e2e, agent:e2e2, agent:odys and operator:e2e in secret ${GUARD_NAMESPACE}/${GUARD_RELEASE}-tokens"

# --- demo workload -----------------------------------------------------------------------------------
kc apply -f - >/dev/null <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: ${DEMO_NAMESPACE}
  labels:
    app: web
spec:
  replicas: 2
  revisionHistoryLimit: 5
  selector:
    matchLabels:
      app: web
  template:
    metadata:
      labels:
        app: web
    spec:
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 65535
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: web
          image: ${DEMO_IMAGE}
          imagePullPolicy: IfNotPresent
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop: ["ALL"]
EOF
log "deployment ${DEMO_NAMESPACE}/web applied"
# Labelled after the workload exists: once the policy enforces, only exempt identities change it.
kc label namespace "${DEMO_NAMESPACE}" guard.odys.dev/protected=true --overwrite >/dev/null
log "namespace ${DEMO_NAMESPACE} labelled guard.odys.dev/protected=true"

# --- chart -------------------------------------------------------------------------------------------
values="${E2E_OUT}/values.yaml"
cat > "${values}" <<EOF
image:
  repository: ${repo}
  tag: "${tag}"
  pullPolicy: Never
tokens:
  existingSecret: ${GUARD_RELEASE}-tokens
persistence:
  size: 1Gi
policy:
  apiVersion: guard.odys.dev/v1alpha1
  kind: Policy
  metadata:
    name: e2e
  namespaces:
    allow: [${DEMO_NAMESPACE}]
  requesters:
    - id: "agent:e2e"
admission:
  validationActions: [${ADMISSION_ACTIONS//,/, }]
EOF

extra=()
for f in ${EXTRA_VALUES:-}; do
  extra+=(-f "${f}")
done

log "installing release ${GUARD_RELEASE} into ${GUARD_NAMESPACE}"
helm upgrade --install "${GUARD_RELEASE}" "${GUARD_ROOT}/deploy/helm/odys-guard" \
  --kube-context "${KUBE_CONTEXT}" \
  --namespace "${GUARD_NAMESPACE}" \
  -f "${values}" "${extra[@]}"

cat > "${E2E_OUT}/env" <<EOF
KUBE_CONTEXT=${KUBE_CONTEXT}
GUARD_NAMESPACE=${GUARD_NAMESPACE}
GUARD_RELEASE=${GUARD_RELEASE}
GUARD_SERVICE=${GUARD_RELEASE}.${GUARD_NAMESPACE}.svc
DEMO_NAMESPACE=${DEMO_NAMESPACE}
GUARD_AGENT_TOKEN_FILE=${E2E_OUT}/tokens/agent.token
GUARD_AGENT2_TOKEN_FILE=${E2E_OUT}/tokens/agent2.token
GUARD_OPERATOR_TOKEN_FILE=${E2E_OUT}/tokens/operator.token
GUARD_ODYS_TOKEN_FILE=${E2E_OUT}/tokens/odys.token
EOF

kc -n "${DEMO_NAMESPACE}" rollout status deploy/web --timeout=120s
if [[ "${WAIT:-1}" == "1" ]]; then
  kc -n "${GUARD_NAMESPACE}" rollout status "deploy/${GUARD_RELEASE}" --timeout=180s
fi
log "installed; settings in ${E2E_OUT}/env"
