"""Fault-family registry F01-F09 (data, not code paths).

Each family names the existing arena actuator that injects it (arena/internal/fault/actuator), the capabilities an environment
must offer, the telemetry needed to observe it, its application-remediation action (arena/internal/remediation catalogue, mode
FACTORY_AUTO_REMEDIATION=true only) and its V1 qualification state, cited from evidence. A V1 state is scoped to the V1 runtime and
the arena small_sparse worlds it was earned on; it is NOT a claim for any other environment (`scope`).

v2_status is the evidence-backed V2 result: QUALIFIED | INVALID | BLOCKED | CANNOT_MEET | NOT_YET_TESTED. Nothing is QUALIFIED for
V2 until a live V2 experiment earns it (lifecycle verdict + independent review).
"""
from . import common

REGISTRY_VERSION = 'odys.factory.v2.families.v1'

FAMILIES = {
    'F01': {'name': 'POD_CRASH_RESTART', 'actuator': 'F-POD-CRASH',
            'requires': {'workload_kinds': ['deployment', 'statefulset'], 'rbac': ['delete pods'], 'technology': []},
            'telemetry': ['kube_state', 'metrics'], 'remediation': 'platform_self_heal',
            'v1': {'state': 'QUALIFIED', 'releases': ['C12', 'C13'],
                   'note': 'F01 visibility rule (PV-F01V-1) not adopted: V1 production excluded F01 after S01'},
            'v2_concern': 'adopt a visibility rule as a prospective contract (observability requirement kept)'},
    'F02': {'name': 'LATENCY_DEGRADATION', 'actuator': 'F-SERVICE-LATENCY',
            'requires': {'workload_kinds': ['deployment'], 'rbac': [], 'technology': [], 'runtime_control': True},
            'telemetry': ['metrics', 'traces'], 'remediation': 'restart_workload',
            'v1': {'state': 'QUALIFIED', 'releases': ['C12'], 'note': 'operator traffic-risk hold af6da589 (traffic under-prediction)'},
            'v2_concern': 'measured traffic factor per world before admission (prospective mitigation)'},
    'F03': {'name': 'SERVICE_ERROR', 'actuator': 'F-ERROR-RATE',
            'requires': {'workload_kinds': ['deployment'], 'rbac': [], 'technology': [], 'runtime_control': True},
            'telemetry': ['metrics'], 'remediation': 'restart_workload',
            'v1': {'state': 'RE-BLOCKED', 'releases': ['C13'], 'note': 'U123: one C4 tail draw on lr-d3-p23; investigation 49e6fc6e; operator decision pending'},
            'v2_concern': 'fault-ratio acceptance with an explicit binomial false-fail rate (calibration proposal)'},
    'F04': {'name': 'DB_LOCK_CONTENTION', 'actuator': 'F-PG-LOCK-CONTENTION',
            'requires': {'workload_kinds': ['statefulset', 'deployment'], 'rbac': ['create pods/exec'], 'technology': ['db.postgres']},
            'telemetry': ['metrics', 'traces'], 'remediation': 'none',
            'v1': {'state': 'NOT_QUALIFIED', 'releases': [], 'note': 'C13 BLOCKED (D7); unsigned bounded-lock feasibility lane only'},
            'v2_concern': 'needs genuine initial qualification: mechanism, target, safety envelope, independent verdict'},
    'F05': {'name': 'REDIS_SLOW', 'actuator': 'F-REDIS-LATENCY',
            'requires': {'workload_kinds': ['deployment', 'statefulset'], 'rbac': [], 'technology': ['cache.redis'], 'runtime_control': True},
            'telemetry': ['metrics', 'traces'], 'remediation': 'none',
            'v1': {'state': 'QUALIFIED', 'releases': ['C12'], 'note': 'no admissible D3/D4 world (topology), 1 pair in V1'},
            'v2_concern': 'separate topology incompatibility (no redis on a request path) from planner limits'},
    'F06': {'name': 'BAD_DEPLOY', 'actuator': 'F-BAD-DEPLOY',
            'requires': {'workload_kinds': ['deployment'], 'rbac': ['patch deployments'], 'technology': [], 'rollout_strategy': 'RollingUpdate'},
            'telemetry': ['metrics', 'kube_state'], 'remediation': 'rollout_undo',
            'v1': {'state': 'QUALIFIED', 'releases': ['C12'], 'note': 'Q01 v2 POST-RECOVERY scrape-phase sensitivity (4 REJECT / 11)'},
            'v2_concern': 'reuse; rollout_undo is a genuine application remediation'},
    'F07': {'name': 'KAFKA_CONSUMER_SLOWDOWN', 'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN',
            'requires': {'workload_kinds': ['deployment'], 'rbac': [], 'technology': ['queue.kafka'], 'runtime_control': True},
            'telemetry': ['metrics'], 'remediation': 'restart_workload',
            'v1': {'state': 'QUALIFIED', 'releases': ['C13'], 'note': 'provider unverified opt-in; queue admission K0-K7; QUEUE-DRAIN scrape-phase sensitivity'},
            'v2_concern': 'admissible-world discovery without weakening K0-K7'},
    'F08': {'name': 'RABBIT_CONSUMER_SLOWDOWN', 'actuator': 'F-RABBIT-CONSUMER-SLOWDOWN',
            'requires': {'workload_kinds': ['deployment'], 'rbac': [], 'technology': ['queue.amqp'], 'runtime_control': True},
            'telemetry': ['metrics'], 'remediation': 'restart_workload',
            'v1': {'state': 'QUALIFIED', 'releases': ['C12', 'C13'], 'note': 'no free admissible D3/D4 world left'},
            'v2_concern': 'admissible-world discovery without weakening R0-R5'},
    'F09': {'name': 'MINIO_LATENCY', 'actuator': 'F-MINIO-LATENCY',
            'requires': {'workload_kinds': ['deployment', 'statefulset'], 'rbac': [], 'technology': ['objectstore.s3'], 'runtime_control': True},
            'telemetry': ['metrics', 'traces'], 'remediation': 'none',
            'v1': {'state': 'QUALIFIED', 'releases': ['C12'], 'note': 'provider unverified opt-in'},
            'v2_concern': 'reuse where compatible'},
}

for _f in FAMILIES.values():
    _f.setdefault('v2_status', 'NOT_YET_TESTED')
    _f['scope'] = 'V1 state applies to the V1 runtime on arena small_sparse worlds of kind-arena-day9 only'

# Representative compound classes (candidate, NOT qualified). Only DC-1 has an implemented harness path today
# (arena/internal/dc1, authority revision 4); the others are expressible as specs and need their own admission + live verdict.
COMPOUND_CLASSES = {
    'DC-1': {'relationship': 'causal_chain', 'steps': [('F02', 'caller'), ('F01', 'direct_sync_callee')],
             'harness': 'implemented (arena/internal/dc1, S-DEPENDENT-COMPOUND, E4)', 'status': 'NOT_YET_TESTED'},
    'IC-1': {'relationship': 'independent', 'steps': [('F03', 'branch_a_leaf'), ('F06', 'branch_b_leaf')],
             'harness': 'E3 S-INDEPENDENT-COMPOUND (independence proven structurally on small_dense)', 'status': 'NOT_YET_TESTED'},
    'QW-1': {'relationship': 'causal_chain', 'steps': [('F07', 'consumer'), ('F01', 'consumer')],
             'harness': 'expressible; needs queue admission for both members', 'status': 'NOT_YET_TESTED'},
}


# S14: "IC-1" names two different compounds. The keys above are the V2 family registry's (kept so existing specs and
# artifacts still resolve); the Go scenario catalogue (arena/internal/episodeharness/catalogue.go) has its own IC-1 =
# F-SERVICE-LATENCY + F-REDIS-LATENCY. Reports and campaign records use these scoped, unambiguous ids.
COMPOUND_QUALIFIED_IDS = {'DC-1': 'V2-DC-1:F02>F01', 'IC-1': 'V2-IC-1:F03+F06', 'QW-1': 'V2-QW-1:F07>F01'}
GO_CATALOGUE_COMPOUNDS = {'IC-1': 'GO-CATALOGUE-IC-1:F-SERVICE-LATENCY+F-REDIS-LATENCY',
                          'DC-1': 'GO-CATALOGUE-DC-1:dependent compound (compound_dc1.go)'}


def compound_qualified_id(name, source='v2'):
    """'v2' (this registry) or 'go' (the Go scenario catalogue) -> the scoped id; unknown -> None."""
    return (COMPOUND_QUALIFIED_IDS if source == 'v2' else GO_CATALOGUE_COMPOUNDS).get(name)


def registry_sha256():
    return common.sha256_obj({'version': REGISTRY_VERSION, 'families': FAMILIES, 'compound': COMPOUND_CLASSES})


def public_view():
    """Brain-safe family catalogue: names and observable signals only (no per-experiment truth)."""
    return [{'family': k, 'name': v['name'], 'observable_signals': v['telemetry']} for k, v in sorted(FAMILIES.items())]
