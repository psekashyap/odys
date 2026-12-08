#!/usr/bin/env bash
# The PostgreSQL fixture of tests/lane_db.rs (fixtures/postgres.yaml): load the image, generate a CA, a
# server certificate for pg.guard-e2e.svc and the passwords once (kept in ${E2E_OUT}/pg, never
# committed), create the Secrets, apply the fixture and wait for the three servers. Guard's
# credentials go into ${GUARD_NAMESPACE}/pg-guard-db (username, password, ca.crt), which
# fixtures/helm-values.yaml mounts as databaseCredentials `pg`. Safe to run again.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${here}/lib.sh"
need kind kubectl docker openssl

PG_IMAGE="${PG_IMAGE:-postgres:17-alpine}"
if ! docker image inspect "${PG_IMAGE}" >/dev/null 2>&1; then
  printf 'FROM mirror.gcr.io/library/%s\n' "${PG_IMAGE}" | docker build -q -t "${PG_IMAGE}" - >/dev/null
fi
kind load docker-image "${PG_IMAGE}" --name "${CLUSTER_NAME}" >/dev/null

dir="${E2E_OUT}/pg"
mkdir -p "${dir}"
chmod 700 "${dir}"
if [[ ! -s "${dir}/server.crt" ]]; then
  (
    cd "${dir}"
    umask 077
    openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=guard-e2e-pg-ca" \
      -keyout ca.key -out ca.crt 2>/dev/null
    openssl req -newkey rsa:2048 -nodes -subj "/CN=pg.guard-e2e.svc" \
      -keyout server.key -out server.csr 2>/dev/null
    printf 'subjectAltName=DNS:pg.guard-e2e.svc\nextendedKeyUsage=serverAuth\n' > server.ext
    openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 3650 \
      -extfile server.ext -out server.crt 2>/dev/null
    for p in postgres guard app; do
      [[ -s "${p}.password" ]] || openssl rand -hex 24 | tr -d '\n' > "${p}.password"
    done
  )
fi

# guard-e2e comes from fixtures/workloads.yaml (with its protected label); apply must not rewrite it.
for ns in guard-e2e-dbclients "${GUARD_NAMESPACE}"; do
  kc create namespace "${ns}" --dry-run=client -o yaml | kc apply -f - >/dev/null
done
secret() { # <namespace> <name> <args...>
  local ns="$1" name="$2"
  shift 2
  kc -n "${ns}" create secret generic "${name}" "$@" --dry-run=client -o yaml | kc apply -f - >/dev/null
}
secret guard-e2e pg-tls --from-file=tls.crt="${dir}/server.crt" --from-file=tls.key="${dir}/server.key"
secret guard-e2e pg-auth --from-file=postgres-password="${dir}/postgres.password" \
  --from-file=guard-password="${dir}/guard.password" --from-file=app-password="${dir}/app.password"
secret guard-e2e-dbclients pg-client --from-file=postgres-password="${dir}/postgres.password" \
  --from-file=app-password="${dir}/app.password"
secret "${GUARD_NAMESPACE}" pg-guard-db --from-literal=username=guard \
  --from-file=password="${dir}/guard.password" --from-file=ca.crt="${dir}/ca.crt"

kc apply -f "${E2E_DIR}/fixtures/postgres.yaml" >/dev/null
kc -n guard-e2e rollout status statefulset/pg --timeout=240s >/dev/null
log "postgres fixture ready (guard-e2e/pg-0..2; clients in guard-e2e-dbclients, 0 replicas)"
