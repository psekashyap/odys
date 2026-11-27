#!/usr/bin/env bash
# Establish and verify the Day-6 kind inotify capacity authority (D6-LOG-01).
#
# Every kind node runs as a privileged container in the host's initial user
# namespace, so the host and all nodes share ONE root inotify-instance budget
# (fs.inotify.max_user_instances). Each world pod costs ~2 instances and each
# continuous log follow (kubelet `logs -f`) costs 1, so a large world exhausted
# the previous 512 and log capture failed closed.
#
# Derivation (measured on the 32-vCPU arena-day6 cluster, 2026-09-30):
#   baseline with zero Arena worlds          100
#   world pods at the safe pod limit 198 x 2 396
#   log follows at the safe pod limit 198 x 1 198
#   raw requirement                          694
#   + 25% margin                             868
#   smallest power of two >= 868            1024
# Validated live: a 149-service / 185-pod world peaked at 618 (60.4%).
#
# The value is applied at runtime (sysctl -w), not persisted: run this after
# every VM or kind restart, before any Day-6 episode. Only this one sysctl is
# touched. It fails closed unless the host and every node of the cluster read
# exactly the authority afterwards.
#
# usage: kind-inotify-authority.sh
# env:   ARENA_DAY6_KIND_CLUSTER (default arena-day6)
set -euo pipefail

readonly KEY="fs.inotify.max_user_instances"
readonly AUTHORITY=1024
readonly CLUSTER="${ARENA_DAY6_KIND_CLUSTER:-arena-day6}"
# The Day-6 topology: one control plane and two workers.
readonly EXPECTED_NODES=3

fail() {
	echo "kind-inotify-authority: $*" >&2
	exit 1
}

if [ "$#" -ne 0 ]; then
	echo "usage: kind-inotify-authority.sh" >&2
	exit 2
fi

for cmd in docker sudo sysctl; do
	command -v -- "$cmd" >/dev/null 2>&1 || fail "$cmd is required"
done

nodes="$(docker ps --filter "label=io.x-k8s.kind.cluster=${CLUSTER}" --format '{{.Names}}' | sort)"
count="$(printf '%s\n' "$nodes" | grep -c . || true)"
[ "$count" -eq "$EXPECTED_NODES" ] || fail "cluster ${CLUSTER} has ${count} running nodes, want ${EXPECTED_NODES}"

host_before="$(sysctl -n "$KEY")"
if [ "$host_before" != "$AUTHORITY" ]; then
	sudo sysctl -w "${KEY}=${AUTHORITY}" >/dev/null
fi

host_after="$(sysctl -n "$KEY")"
[ "$host_after" = "$AUTHORITY" ] || fail "host ${KEY}=${host_after}, want ${AUTHORITY}"
echo "host ${KEY}=${host_after} (was ${host_before})"

for node in $nodes; do
	value="$(docker exec "$node" cat /proc/sys/fs/inotify/max_user_instances)"
	if [ "$value" != "$AUTHORITY" ]; then
		# A node outside the host's user namespace has its own value.
		docker exec "$node" sysctl -w "${KEY}=${AUTHORITY}" >/dev/null
		value="$(docker exec "$node" cat /proc/sys/fs/inotify/max_user_instances)"
	fi
	[ "$value" = "$AUTHORITY" ] || fail "node ${node} ${KEY}=${value}, want ${AUTHORITY}"
	echo "node ${node} ${KEY}=${value}"
done

echo "INOTIFY_AUTHORITY=${AUTHORITY} ESTABLISHED"
