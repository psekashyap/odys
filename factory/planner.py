"""Deterministic world, seed and target selection for the one-command Factory (odys.factory.v2.factory-planner.v1).

The operator names a family; the planner decides the technical details by a published rule, explains every rejected
candidate in plain words, and writes the episode inputs (spec, targets, world) that the unchanged shared path prepares,
admits, preflights and runs.

Facts come only from the production Go packages, through `factory-plan` (arena/cmd/factory-plan): world generation, the
executor's static deploy admission, composition, the healthy load profile and the nine-family static target facts. The
planner binary is built reproducibly (pinned toolchain image, no network) from committed source whose arena/internal,
go.mod and go.sum are byte-identical to the approved release revision, so its judgments are the release's judgments.

Selection rule (SELECTION_RULE): candidate keys <family>.1, <family>.2, ... under the campaign id
odys-factory/<cluster uid prefix>/<family>; seed = campaign.entry_seed(campaign id, key) (outcome-blind, fixed before any
world exists); a seed already consumed by any run is skipped; the FIRST candidate passing every check in order wins:
  1 the world generates and its HEALTHY_LOW load profile is ELIGIBLE
  2 the executor's static deploy admission passes, and every queue can show progress in the deploy's post-activation
    traffic qualification at the traffic the episode deploys (queue_progress_problem: Kafka's own modelled-rate rule,
    Redis Streams' predicted no-progress risk)
  3 the family has a static target fact (first in service order; for slot families the fact names its slot)
  4 the front-door rate the executor will drive is at most INGRESS_SHARE of the guard ingress ceiling: the larger of the
    world's load-profile target and the executor's episode traffic (the scenario's steady plan rate clamped to the world's
    execution capacity, factory-plan episode_traffic); a world without that fact is refused (fails closed). A compound
    member whose executor token runs the world's own load-profile plan (LOAD_PROFILE_SCENARIOS), and a single fault run as
    the bare E2 (its FactoryFaultVersion backstop overlay; drives_load_profile), is judged at that plan's peak instead
    (factory-plan load_profile_traffic), the rate the executor drives
  5 the world's projected internal HTTP peak, cumulative HTTP requests and trace spans stay within TRAFFIC_SHARE of the
    adopted guard ceilings (traffic_projection: executed rate x the world's HTTP amplification, calibrated on the valid
    live episodes in CALIBRATION_EVIDENCE)
  6 the family's own safety rule holds for the chosen target (first fact in service order that passes; FAMILY_RULES):
    latency families keep latency + the target's worst healthy call latency below every caller's timeout; any target that
    consumes a world queue keeps the worst-case backlog (consumption fully stopped for the whole fault) within
    TRAFFIC_SHARE of the guard queue ceiling and drained within the recovery grace; the target carries enough executed
    traffic for its effect to be observable (MIN_TARGET_OPS in the fault window)
  7 physical-host capacity admits the world (host_capacity.admit) with SELECTION_MARGIN_GIB less memory than now
Every scenario in OFFERED is offered (the nine families and five compounds); a scenario is refused only by its own safety
or contract rule (F06 without its verified bad image on every node, a compound contract hold), never by a record.
The world regime and the profile follow the run profile (RUN_PROFILES; `odys run --profile`).
"""
import contextlib
import copy
import fcntl
import hashlib
import json
import os
import re
import subprocess
import tempfile
import threading
import time

from . import build_manifest, campaign as cm, common, families as fam, family_inputs as fi, host_capacity as hc, profile as prof, safety_policy, spec as specmod
from .rules import f02_screen, f04_bounded_lock

SCHEMA = common.schema('factory-planner')
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..'))
GOLANG_IMAGE = 'golang@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253'   # the release toolchain pin
INGRESS_SHARE = 2.0 / 3.0
SELECTION_MARGIN_GIB = 1.0   # host memory headroom kept between selection and the preflight's re-check
CANDIDATES = 128           # bounded deterministic search (provider worlds are rarer: F07 first eligible at f07.41)
STEP_DURATION_S = 240   # a compound member's TTL (E3 / E4 schedules); a single-fault E2 step is E2_BACKSTOP_S
SELECTION_RULE = 'odys.factory.v2.selection-rule.v1 (planner.py docstring)'
# The family table of the one-command Factory. params: the most severe predeclared rung inside the actuator bounds
#   F01 pod_count [1,1]; F03/F05: last ladder entry of production/configs/continuous-production.json;
#   F07 partition -1 (the whole topic of the consumer slot; actuator bound [-1, 2^20]);
#   F08 delay_ms 1000 (top of the V1 C13 ladder [500, 1000]; actuator bound [1, 10000]);
#   F09 latency_ms 300 (V1 lr-d4-p10 rung; actuator bound [1, 10000]).
# V1 references are comparative only; the FAMILY_RULES below are what makes a parameter safe on a given world.
FAMILIES = {
    'F01': {'fact': 'POD_CRASH_RESTART', 'actuator': 'F-POD-CRASH', 'kind': 'kubernetes', 'params': {'pod_count': 1}},
    'F03': {'fact': 'SERVICE_ERROR', 'actuator': 'F-ERROR-RATE', 'kind': 'workload_control', 'params': {'error_ppm': 500000}},
    'F05': {'fact': 'REDIS_SLOW', 'actuator': 'F-REDIS-LATENCY', 'kind': 'redis', 'params': {'latency_ms': 400},
            'latency_param': 'latency_ms', 'technology': 'cache.redis'},
    'F07': {'fact': 'KAFKA_CONSUMER_SLOWDOWN', 'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'kind': 'kafka', 'params': {'partition': -1},
            'provider': True, 'technology': 'queue.kafka', 'topic': True},
    'F08': {'fact': 'RABBIT_CONSUMER_SLOWDOWN', 'actuator': 'F-RABBIT-CONSUMER-SLOWDOWN', 'kind': 'rabbitmq', 'params': {'delay_ms': 1000},
            'provider': True, 'technology': 'queue.amqp'},
    'F09': {'fact': 'MINIO_LATENCY', 'actuator': 'F-MINIO-LATENCY', 'kind': 'minio', 'params': {'latency_ms': 300},
            'latency_param': 'latency_ms', 'provider': True, 'technology': 'objectstore.s3'},
    # F02: the LOWEST V1 ladder rung (conservative); screened in-episode by the executor's pre-injection gate (rules/f02_screen)
    'F02': {'fact': 'LATENCY_DEGRADATION', 'actuator': 'F-SERVICE-LATENCY', 'kind': 'workload_control', 'params': {'latency_ms': 100},
            'latency_param': 'latency_ms'},
    # F04: one row, the E2 TTL, a world lock_timeout on every postgres datastore of the target (rules/f04_bounded_lock.py)
    'F04': {'fact': 'DB_LOCK_CONTENTION', 'actuator': 'F-PG-LOCK-CONTENTION', 'kind': 'postgresql',
            'params': {'hold_ms': f04_bounded_lock.HOLD_MS, 'lock_rows': f04_bounded_lock.LOCK_ROWS},
            # families.py F04 requires db.postgres: the target's PostgreSQL datastore is a fact of the generated world
            # (factory-plan DB_LOCK_CONTENTION target fact), attached as technology_evidence like F05's cache.redis
            'technology': 'db.postgres'},
    # F06: DEF-010 strict image swap to the verified bad-v1 build and back (needs IMAGE-VERIFY + NODES-VERIFY records)
    'F06': {'fact': 'BAD_DEPLOY', 'actuator': 'F-BAD-DEPLOY', 'kind': 'kubernetes', 'params': {'bad_variant': 1, 'restore_on_recover': 1},
            'needs_bad_image': True},
}
LIVE_VERIFIED_FAMILIES = ('F01', 'F03')   # sealed VALID/OBSERVED/CLEAN episodes on this lab (odys factory status)
UNVERIFIED_TRAFFIC_SHARE = 0.5             # tighter projected-load budget for every family never live-verified here
F06_DIR = 'f06'    # <store>/f06/IMAGE-VERIFY.json and NODES-VERIFY.json (factory/f06_image_verify.py outputs)
F06_RECIPE = os.path.join(REPO, 'arena', 'Dockerfile.bad-deploy')
F06_VARIANT = 'bad-v1'
F06_NO_NODE_IDENTITY = ('the lab node identity is unavailable (`kubectl get nodes` failed or listed no node): NODES-VERIFY '
                        'cannot be checked against the lab, so F06 is refused (never offered on unverified nodes)')
F06_NO_CLUSTER_UID = 'the lab kube-system uid is unavailable, so NODES-VERIFY cannot be bound to this cluster (refused)'
F06_WOULD_BUILD = ('the executed run builds the bad-deploy image from %s, loads it on every node and verifies it '
                   '(IMAGE-VERIFY, NODES-VERIFY) before the episode' % 'arena/Dockerfile.bad-deploy')


def f06_image_pending(problems):
    """Whether F06's problems are all ones an executed run removes by building, loading and verifying the bad image
    (world_images.prepare_f06): every problem but a missing lab node or cluster identity."""
    return bool(problems) and not any(p in (F06_NO_NODE_IDENTITY, F06_NO_CLUSTER_UID) for p in problems)
# Compounds: explicit, versioned scenario identities (families.COMPOUND_QUALIFIED_IDS names the V2 registry ones; the Go
# catalogue's own IC-1 is F02+F05, see families.GO_CATALOGUE_COMPOUNDS). IC-2 is new: both members live-verified here.
# (regime, first candidate key index): every regime's candidate list is fixed in advance under the compound's own campaign
# id, in disjoint key ranges, so the experiment id format is unchanged (ic-2.N; small_dense keys start at 100001)
INDEPENDENT_REGIMES = (('small_sparse', 1), ('small_dense', 100001))
COMPOUNDS = {
    # Independent compounds also search small_dense: in small_sparse NO world has two structurally independent non-entry
    # services (0 of 1024 IC-2 and 0 of 1024 IC-1 candidates, 2026-11-12), so the contract can never be met there. Ceilings,
    # the compound reserve and every member rule are unchanged; only the generator regime of the candidate list differs.
    'IC-2': {'id': 'V2-IC-2:F03+F01/v1', 'scenario': 'E3', 'relationship': 'independent', 'members': ('F03', 'F01'),
             'regimes': INDEPENDENT_REGIMES,
             # ep-5e0001865e5e5e5e5e5e (sealed, VALID, both members OBSERVED, F03 RECOVERED): the F01 member is not adaptive
             # in an overlapping compound, so its recovery read sums the effect target's callers from the clearance instant;
             # the crash's own transient failed calls (svc-023 -> svc-004: 3 errors, +0..13 s, cleared at +3 s) sit inside
             # every recovery window -> RECOVERY_NOT_OBSERVED by construction (the DEF-033 mechanism), independent of the
             # other member. The release's member rule (C13 adaptive + anchored recovery) covers DC-1 only.
             'contract_hold': 'RELEASE_CHANGE_REQUIRED: under V2-IC-2:F03+F01/v1 (release c4328fd) the overlapping F01 '
                              'member\'s recovery read starts at its clearance and counts the crash\'s own transient failed '
                              'calls, so F01 recovery can never be observed (ep-5e0001865e5e5e5e5e5e: F01 '
                              'RECOVERY_NOT_OBSERVED); the F01 compound member rule must be extended to E3 in a new release'},
    # DC-2 is new: both members live-verified here; cause F03 on a caller, effect F01 on a DISTINCT direct callee (E4)
    'DC-2': {'id': 'V2-DC-2:F03>F01/v1', 'scenario': 'E4', 'relationship': 'causal_chain', 'members': ('F03', 'F01'),
             'distinct': True,    # distinct: neither member a traffic entry, effect on a distinct direct callee
             # ep-5e0000b55e5e5e5e5e5e (sealed): the release's E4 schedule (episodeharness.NewE4, cause [2m, 8m), effect
             # [4m, 7m)) puts the whole F01 recovery window inside the active F03 cause on the effect's only caller, so the
             # F01 member's recovery cannot be observed (RECOVERY_NOT_OBSERVED, PHASE_TIMEOUT). A corrected contract is a
             # new scenario version in arena/internal (a release change), not a control-plane setting.
             'contract_hold': 'RELEASE_CHANGE_REQUIRED: under V2-DC-2:F03>F01/v1 the E4 schedule keeps the F03 cause active '
                              'through the whole F01 recovery window (ep-5e0000b55e5e5e5e5e5e: F01 RECOVERY_NOT_OBSERVED); '
                              'a corrected, versioned DC-2 contract needs a new release'},
    'DC-1': {'id': 'V2-DC-1:F02>F01/v1', 'scenario': 'E4', 'relationship': 'causal_chain', 'members': ('F02', 'F01'),
             'distinct': True},   # families.COMPOUND_CLASSES: F02 on the caller, F01 on its direct sync callee
    'IC-1': {'id': 'V2-IC-1:F03+F06/v1', 'scenario': 'E3', 'relationship': 'independent', 'members': ('F03', 'F06'),
             'regimes': INDEPENDENT_REGIMES},
    'QW-1': {'id': 'V2-QW-1:F07>F01/v1', 'scenario': 'E4', 'relationship': 'causal_chain', 'members': ('F07', 'F01')},
    # Versioned successors (release candidate v10). Each runs under an
    # exact executor scenario token (family_inputs.VERSIONED_SCENARIOS), which the build of this checkout implements. Distinct keys, so their
    # campaign ids, candidate key lists (ic-2v2.N, ...), experiment ids and family-status credit never meet the v1 ones;
    # the v1 entries, their holds and their evidence stay as they are and are never re-credited. Members stay ordered
    # (non-F01, F01): both tokens require the F01 member second.
    'IC-2v2': {'id': 'V2-IC-2:F03+F01/v2', 'scenario': 'E3/v10', 'relationship': 'independent', 'members': ('F03', 'F01'),
               'regimes': INDEPENDENT_REGIMES, 'supersedes': 'V2-IC-2:F03+F01/v1'},
    'DC-2v2': {'id': 'V2-DC-2:F03>F01/v2', 'scenario': 'E4/v11', 'relationship': 'causal_chain', 'members': ('F03', 'F01'),
               'distinct': True, 'supersedes': 'V2-DC-2:F03>F01/v1'},
    'QW-1v2': {'id': 'V2-QW-1:F07>F01/v2', 'scenario': 'E4/v11', 'relationship': 'causal_chain', 'members': ('F07', 'F01'),
               'supersedes': 'V2-QW-1:F07>F01/v1'},
    # DC-1 v2: the E4/v11 causal chain F02 > F01 behind the run-level pre-injection gate (rules/f02_screen); worlds whose
    # pre-sign B_pred x A x K x stress >= ceiling are skipped offline (failure_retry_bound, the executor's K). The v1 entry
    # DC-1 stays as it is (not offered) and is never re-credited.
    'DC-1v2': {'id': f02_screen.DC1_ID, 'scenario': 'E4/v11', 'relationship': 'causal_chain', 'members': ('F02', 'F01'),
               'distinct': True, 'supersedes': f02_screen.DC1_SUPERSEDES, 'gate': True},
}
# What `odys run` offers: the nine families and the current version of each compound. The superseded v1 compounds stay
# registered (their sealed evidence keeps its identity) but are not offered.
OFFERED_FAMILIES = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
OFFERED_COMPOUNDS = ('DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2', 'QW-1v2')
OFFERED = OFFERED_FAMILIES + OFFERED_COMPOUNDS
# The healthy controls (no fault): run by name only, never by `odys run --all` (which runs OFFERED). Each is the E1 shape
# under its world's own load-profile plan on the fixed Factory timing, through an exact executor token (arena-gate
# factory-run E1/v15, E1/v16, E1/v17; episodeharness FactoryHealthyVersion / FactoryHarmlessDeployVersion /
# FactoryTrafficSurgeVersion). control: the no-fault action at CONTROL_OFFSET_S (none; a rolling update of the world's
# first entry service to a pod template that differs only by an annotation; the front door at CONTROL_SURGE_MULTIPLIER x
# its plan for CONTROL_SURGE_S). They measure false incidents and false actions (decision_eval control scoring).
CONTROLS = {
    'HC-1': {'id': 'V2-HC-1:healthy/v1', 'scenario': 'E1/v15', 'control': 'NONE'},
    'HC-2': {'id': 'V2-HC-2:harmless-deploy/v1', 'scenario': 'E1/v16', 'control': 'HARMLESS_ROLLOUT'},
    'HC-3': {'id': 'V2-HC-3:traffic-surge/v1', 'scenario': 'E1/v17', 'control': 'TRAFFIC_SURGE'},
}
OFFERED_CONTROLS = ('HC-1', 'HC-2', 'HC-3')
RUNNABLE = OFFERED + OFFERED_CONTROLS
CONTROL_OFFSET_S = 180              # episodeharness.ControlOffset (FactoryFaultMinPreInjection)
CONTROL_SURGE_S = 300               # episodeharness.SurgeDuration
CONTROL_SURGE_MULTIPLIER = 2        # healthycontrol.SurgeReplicas: the traffic driver at 2 replicas
# `odys run --profile`: (profile id in profiles/, worldgen regime). large-sparse has no envelope of its own; it is judged
# under the large-dense envelope, an upper bound (large_sparse worlds have 80-150 services, large_dense 120-200).
RUN_PROFILES = {'small-sparse': ('small-sparse', 'small_sparse'), 'small-dense': ('small-dense', 'small_dense'),
                'medium': ('medium-mixed', 'medium_mixed'),
                'large-sparse': ('large-dense', 'large_sparse'), 'large-dense': ('large-dense', 'large_dense')}
DEFAULT_RUN_PROFILE = 'small-sparse'


def run_profile(name=None):
    """(profile id, worldgen regime) for an `odys run --profile` name; raises PlannerRefused for an unknown one."""
    name = name or DEFAULT_RUN_PROFILE
    if name not in RUN_PROFILES:
        raise PlannerRefused('unknown profile %r (one of %s)' % (name, ', '.join(RUN_PROFILES)))
    return RUN_PROFILES[name]


def scenario_shape(compound):
    """The executor scenario shape (E3 / E4) of a compound, whatever its exact token (E3/v10 -> E3)."""
    return COMPOUNDS[compound]['scenario'].split('/', 1)[0]


def installed_build(build_home=None):
    """The build manifest record of `odys setup` (build_manifest.load), or None."""
    try:
        return build_manifest.load(build_manifest.paths(build_home)['manifest'])
    except (build_manifest.BuildRefused, OSError, ValueError):
        return None


def installed_release_revision(store_root=None):
    """The source revision the executor was built from (the build manifest), or None."""
    return ((installed_build() or {}).get('source') or {}).get('revision')


def compound_key(name):
    """The COMPOUNDS / FAMILIES key for a case-insensitive name (experiment ids are lowercase), or None."""
    return {k.lower(): k for k in list(COMPOUNDS) + list(FAMILIES) + list(CONTROLS)}.get(str(name or '').lower())


TRAFFIC_SHARE = 2.0 / 3.0          # projected load kept below this share of every guard ceiling
# Calibration of traffic_projection on the three VALID live episodes (2026-11-11, ep-5e0001665e5e5e5e5e5e,
# ep-5e0001235e5e5e5e5e5e, ep-5e0001255e5e5e5e5e5e): cumulative HTTP / (executed rps x HTTP per request) = 1050, 1024, 791 s;
# spans per HTTP request 3.20, 2.86, 3.62; internal peak / predicted 1.09, 1.11, 1.56 (F03's post-fault catch-up).
CALIBRATION_EVIDENCE = ('ep-5e0001665e5e5e5e5e5e', 'ep-5e0001235e5e5e5e5e5e', 'ep-5e0001255e5e5e5e5e5e')
# The fixed Factory timing (INTERFACES-2, arena episodeharness): a 17 min capture window (1020 s = latest onset 240 s + the
# 600 s fault backstop + a 180 s recovery tail), every single fault held to its backstop (FactoryFaultTTL 600 s). Only the
# CUMULATIVE quantities of the screens follow the window: the cumulative HTTP and trace-span volume of one episode and the
# backlog a stopped queue consumer accumulates over the fault. The rate screens (front door, internal peak), the guard
# ceilings (compiled guardbridge Ceilings = the safety policy guard.ceilings) and the host floors are unchanged.
# Calibration: the three VALID episodes ran the 12 min E2 timeline (720 s window + 180 s recovery grace + 60 s recovery
# observation = 960 s) and carried at most 1050 s of executed traffic; the excess over the timeline is start-up traffic that does
# not depend on the window, so each scenario keeps the calibrated 1100 s and adds its timeline growth (factoryTimeline:
# window + recovery grace + recovery observation): E2, E3, E3/v10 (DefaultTiming, 180 s grace) 1020 + 180 + 60 = 1260 s;
# E4, E4/v11 (CompoundTiming, 300 s grace) 1020 + 300 + 60 = 1380 s.
CALIBRATION_TIMELINE_S = 960       # the 12 min E2 timeline of CALIBRATION_EVIDENCE
CALIBRATED_HTTP_SECONDS = 1100.0   # > the largest observed 1050 s over that timeline
EPISODE_TIMELINE_S = {'E2': 1260, 'E3': 1260, 'E3/v10': 1260, 'E4': 1380, 'E4/v11': 1380}
# COMPOUND-LP: the executor tokens arena-gate factory-run runs under the world's own load-profile plan (the harness's
# load-profile overlays E3 v7, E3/v10 -> v13, E4/v11 -> v14; schedule and timing unchanged), as the bare E2 runs its v5
# backstop overlay. Their front door is factory-plan's load_profile_traffic, never the 10 rps plan clamped to the safe peak.
# The bare E4 (the not-offered v1 compounds) keeps the clamped plan. Every ceiling and share below is unchanged.
LOAD_PROFILE_SCENARIOS = ('E3', 'E3/v10', 'E4/v11')
EPISODE_HTTP_SECONDS = CALIBRATED_HTTP_SECONDS + EPISODE_TIMELINE_S['E2'] - CALIBRATION_TIMELINE_S   # 1400 s: single fault
SPANS_PER_HTTP = 3.62              # the largest observed
INTERNAL_PEAK_FACTOR = 1.6         # > the largest observed 1.56
E2_BACKSTOP_S = 600                # arena episodeharness.FactoryFaultTTL (120 + 300 + 180): a single-fault spec step's duration
FAULT_WINDOW_S = E2_BACKSTOP_S     # the longest a fault stays in effect (held to its backstop): the stopped-consumer backlog
EFFECT_WINDOW_S = 240              # the effect-evidence window the target-ops floor is judged over (unchanged: never loosened)
RECOVERY_GRACE_S = 180             # E2 recovery grace
MIN_TARGET_OPS = 20                # V1 effect receipts need 10-20 affected operations
# The executed-recovery evaluator reads a target's HTTP error rate / latency in 15 s buckets (baseline_observer.BUCKET_S) and
# leaves a bucket with fewer than baseline_observer.MIN_REQ = 5 requests UNMEASURED; RECOVERED needs 3 measured in-band
# buckets in a row. f03.297 (ep-ba7d66ecf2a323ebccc3): its target carried 0.30 rps (4.5 per bucket), buckets alternated
# 5 / 4 and the credited-recovery window measured 7 of 12 (INCONCLUSIVE). A fault target must carry at least this rate at
# the executed front door (owner decision 2026-12-09: a planner floor; bucket size and credit rules unchanged).
MIN_TARGET_RPS = 0.34              # >= MIN_REQ / BUCKET_S = 0.333 rps
# The floor LIFTS (owner decision 2026-12-09, second): a world whose fault target is below MIN_TARGET_RPS is regenerated
# at the next healthy load-profile tier (HEALTHY_LOW 25% -> NORMAL 50% -> HIGH 75% of its safe peak: the plans arena-gate
# executes, production healthyProfiles), which raises every path, the target's included, by 2x / 3x, and judged again
# under every rule: the guard ceilings (ingress, internal, cumulative HTTP, traces), host admission, the load evidence
# and queue rules. It is refused only when no tier lifts the target to the floor within them. The lift is the tier, not
# an exact 0.34 rps: a Factory episode drives its world's own load-profile plan and no per-path targeted load
# (arena-gate refuses targeted load outside V2 experiment options).
LOAD_PROFILE_TIERS = ('HEALTHY_LOW', 'HEALTHY_NORMAL', 'HEALTHY_HIGH')
FLOOR_REASON = 'below the target floor'
# DC-1 v2 D-2 pre-sign baseline bound (tests: factory/tests/test_presign_cache_bound.py). B_pred = executed rps x HTTP per request
# uses each cache-aside origin call's CONFIGURED miss fraction (worldgen request_amplification: factor 1 - hit_ratio); the
# measured miss fraction is a random draw around it. Evidence (sealed baseline telemetry of 21 worlds, one single-caller
# cache-aside edge each, all configured 0.10; review DC1V2-PRESIGN-CACHE-BOUND-REVIEW-1): realized 0.044-0.198, median excess ~0,
# max excess +0.098 (dc-1v2.12, ep-5e0000495e5e5e5e5e5e, whose release gate refused at B 15.08 vs B_pred 10.6). The pre-sign
# raises every cached target's sync inflow by this absolute miss margin (the largest observed excess plus a 0.05 allowance for
# the sampling tail of worlds with few cache-owner calls; capped at all-miss) before B x A x K x stress < ceiling. It only
# narrows selection: the release gate stays authoritative on the measured B. Re-derive the margin as cache-edge evidence accrues.
DC1_CACHE_MISS_MARGIN = 0.15
DC1_CACHE_MISS_MAX_OBSERVED_EXCESS = 0.098
DC1_CACHE_MISS_EVIDENCE = ('ep-5e0000495e5e5e5e5e5e', 'ep-5e00000f5e5e5e5e5e5e', 'ep-5e00017e5e5e5e5e5e5e', 'ep-5e0001035e5e5e5e5e5e',
                           'ep-5e0001545e5e5e5e5e5e', 'ep-5e0000705e5e5e5e5e5e')


class PlannerRefused(ValueError):
    pass


# ---------------------------------------------------------------- the read-only planner binary
def _git(*a):
    return subprocess.run(['git', '-C', REPO] + list(a), capture_output=True, text=True, check=True).stdout.strip()


def planner_identity(release_revision):
    """(source tree, problems): the planner must judge exactly like the release: arena/internal, go.mod and go.sum at HEAD
    equal the release revision, and the planner command is committed."""
    why = []
    if subprocess.run(['git', '-C', REPO, 'diff', '--quiet', release_revision, 'HEAD', '--', 'arena/internal', 'arena/go.mod',
                       'arena/go.sum']).returncode != 0:
        why.append('arena/internal or go.mod/go.sum differ from the release revision %s' % release_revision[:12])
    if _git('status', '--porcelain', '--', 'arena/cmd/factory-plan'):
        why.append('arena/cmd/factory-plan has uncommitted changes')
    return _git('rev-parse', 'HEAD:arena'), why


def ensure_planner(store_root, release_revision, modcache, sh=subprocess.run):
    """Path of the planner binary for the current arena source tree, building it once (pinned image, --network none)."""
    tree, why = planner_identity(release_revision)
    if why:
        raise PlannerRefused('planner identity: %s' % '; '.join(why))
    d = os.path.join(store_root, 'planner')
    os.makedirs(d, mode=0o700, exist_ok=True)
    exe = os.path.join(d, 'factory-plan-' + tree[:16])
    if os.path.exists(exe):
        return exe, tree
    with tempfile.TemporaryDirectory(dir=d) as tmp:
        src = os.path.join(tmp, 'src')
        subprocess.run(['git', '-C', REPO, 'archive', '--format=tar', '-o', os.path.join(tmp, 'a.tar'), 'HEAD', 'arena'], check=True)
        os.makedirs(src)
        subprocess.run(['tar', '-xf', os.path.join(tmp, 'a.tar'), '-C', src], check=True)
        out = os.path.join(tmp, 'out')
        os.makedirs(out)
        cmd = ['docker', 'run', '--rm', '--network', 'none', '--read-only', '--memory', '6g', '--tmpfs', '/tmp:rw,exec,size=4g',
               '--tmpfs', '/gocache:rw,exec,size=4g', '--user', '%d:%d' % (os.getuid(), os.getgid()), '-e', 'HOME=/tmp',
               '-e', 'GOCACHE=/gocache', '-e', 'GOMODCACHE=/gomod', '-e', 'GOFLAGS=-mod=readonly', '-e', 'GOPROXY=off',
               '-e', 'GOTOOLCHAIN=local', '-e', 'CGO_ENABLED=0', '-v', '%s/arena:/src:ro' % src, '-v', '%s:/gomod:ro' % modcache,
               '-v', '%s:/out' % out, GOLANG_IMAGE, 'bash', '-c',
               'cp -r /src /tmp/a && cd /tmp/a && go build -trimpath -buildvcs=false -o /out/factory-plan ./cmd/factory-plan']
        p = sh(cmd, capture_output=True, text=True)
        if p.returncode != 0:
            raise PlannerRefused('planner build failed: %s' % (p.stderr or '')[-400:])
        os.chmod(os.path.join(out, 'factory-plan'), 0o555)
        os.replace(os.path.join(out, 'factory-plan'), exe)
    return exe, tree


# ---------------------------------------------------------------- candidates
def campaign_id(cluster_uid, family):
    return 'odys-factory/%s/%s' % (cluster_uid[:8], family)


def _started_runs(store_root):
    """{seed: [run dir, ...]} of every run directory in the store whose runner GO exists (the runner may have started),
    whether it ran before the seed ledger existed (the manual F01 attempts), through the CLI or inside a campaign. An
    unreadable started run raises PlannerRefused: selection and the GO fail closed rather than risk reusing its seed."""
    import glob
    out = {}
    pats = [os.path.join(store_root, 'runs', '*'), os.path.join(store_root, 'factory', '*', 'campaign', 'episodes', '*', '*', 'run')]
    for rd in sorted(set(d for p in pats for d in glob.glob(p))):
        if not os.path.lexists(os.path.join(rd, 'OPERATOR-GO.json')):
            continue
        t = os.path.join(rd, 'inputs', 'targets.json')
        try:
            seed = common.read_json(t)['episode']['world']['seed']
            if not _is_seed(seed):
                raise TypeError('seed %r is not a non-negative integer' % (seed,))
        except (OSError, ValueError, KeyError, TypeError) as e:
            raise PlannerRefused('started run %s has no readable world seed (%s): refusing to select' % (rd, e))
        out.setdefault(seed, []).append(rd)
    return out


def started_run_seeds(store_root):
    return set(_started_runs(store_root))


def _is_seed(v):
    return isinstance(v, int) and not isinstance(v, bool) and v >= 0


def consumed_seeds(store_root):
    """Every seed that must never be offered again: the seed ledger, every stream's CONSUMED record and the seed of every
    started run on record. Any torn, malformed or unreadable record raises PlannerRefused (fails closed)."""
    led = {x['seed'] for x in _ledger_lines(store_root)}
    for _, st in _all_states(store_root):
        led |= {c['seed'] for c in st['consumed'].values()}
    return led | started_run_seeds(store_root)


def _ledger_lines(store_root):
    """The legacy seed ledger, every line a JSON object with a non-negative integer seed; anything else (torn line, other
    JSON, unreadable file) raises PlannerRefused SEED_LEDGER_CORRUPT. See docs/QUICKSTART.md#seeds."""
    p = os.path.join(store_root, 'seeds', 'CONSUMED.jsonl')
    try:
        with open(p, 'rb') as f:
            data = f.read()
    except FileNotFoundError:
        return []
    except OSError as e:
        raise PlannerRefused('SEED_LEDGER_UNREADABLE: %s (%s): refusing to select or to write a runner GO' % (p, e))
    out = []
    for i, ln in enumerate(data.decode('utf-8', 'replace').splitlines(), 1):
        if not ln.strip():
            continue
        try:
            rec = json.loads(ln)
        except ValueError:
            rec = None
        if not isinstance(rec, dict) or not _is_seed(rec.get('seed')):
            raise PlannerRefused('SEED_LEDGER_CORRUPT: %s line %d is torn or not a seed record: refusing to select or to write a '
                                 'runner GO until it is repaired (see docs/QUICKSTART.md#seeds)' % (p, i))
        out.append(rec)
    if data and not data.endswith(b'\n'):
        raise PlannerRefused('SEED_LEDGER_CORRUPT: %s ends in a torn line: refusing until an operator repairs it' % p)
    return out


def _ledger_append(store_root, rec):
    """One fsync'd line of the legacy seed ledger (caller holds seed_lock). Kept for every consumption so every reader of
    CONSUMED.jsonl stays correct; the hash-chained record of a streamed seed is its stream's CONSUMED event."""
    d = os.path.join(store_root, 'seeds')
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd = os.open(os.path.join(d, 'CONSUMED.jsonl'), os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, (json.dumps(rec, sort_keys=True) + '\n').encode())
        os.fsync(fd)
    finally:
        os.close(fd)


def consume_seed(store_root, seed, episode_id, reason):
    """Record a consumption in the legacy ledger (locked, fsync'd, idempotent per seed and episode). The runner GO path
    (record_go_consumption) has normally recorded it already; the post-run calls are a reconciliation. Raises
    PlannerRefused (never another exception) when the seed records cannot be read or written."""
    try:
        with seed_lock(store_root):
            if any(x.get('seed') == seed and x.get('episode_id') == episode_id for x in _ledger_lines(store_root)):
                return
            _ledger_append(store_root, {'seed': seed, 'episode_id': episode_id, 'reason': reason, 'at': common.utcnow()})
    except OSError as e:
        raise PlannerRefused('SEED_LEDGER_UNWRITABLE: %s' % e)


# ---------------------------------------------------------------- the seed stream (docs/QUICKSTART.md#seeds)
# One durable stream per (campaign id, regime, first key index): <store>/seeds/streams/<stream id[:16]>/STREAM.jsonl, an
# append-only, sha256-chained, fsync'd event log written only under <store>/seeds/SEEDS.lock (flock), plus CURSOR.json, a
# stamped checkpoint of the replayed state and the log offset it covers. Readers trust a checkpoint only when its stamp
# verifies and the log line ending at its offset is exactly its head (hash re-computed); they then read only the tail since
# that offset (bounded cost). Otherwise they verify and replay the whole log. Keys, seeds and campaign ids are unchanged
# (<family>.<i>, campaign.entry_seed); only the order in which indices are judged changes: forward-only bounded batches from
# the cursor, never from 1. Events: OPENED, JUDGED, RESERVED, RELEASED, CONSUMED, DROPPED, REFUSED, EXHAUSTED.
STREAM_VERSION = 'odys.factory.v2.seed-stream.v1'
STREAM_SCHEMA = common.schema('seed-stream-cursor', 2)
MAX_BATCHES = 8                # fresh batches of n keys per regime per invocation (8 x 128 = 1024 worlds: bounded runtime/disk)
INDEX_CEILING = 2 ** 40        # finite, stated: the last key index of a stream (a regime that starts later ends before it)
TRANSIENT_RETRIES = 3          # host-dependent rejections are re-judged at most this many times, then DROPPED (STALE_TRANSIENT)
TRANSIENT_QUEUE_MAX = CANDIDATES
STRUCTURAL_MIN_JUDGED = 2048   # 0 eligible among >= this many release-deterministic judgments -> STRUCTURALLY_EMPTY
REJECTED_KEEP = CANDIDATES     # rejected candidates carried in a selection record (the total is always given)
TRANSIENT_REASONS = ('does not fit this host', 'no planner output')   # judge_candidate's host-capacity rule; a missing record
RULES_SHA256 = common.sha256_file(os.path.abspath(__file__))   # the selection rule's code identity (stats basis only)
LEASE_S = 6 * 3600             # a reservation held by a process on another host counts as live for this long
CHECKPOINT_BACKSCAN = 1 << 20  # bytes searched backwards for the checkpoint's head line (longer: full verification instead)
# reason categories, for the refusal histogram
REASON_CATEGORIES = (
    ('could not be generated', 'generate_error'), ('load profile is not eligible', 'load_profile'),
    ('traffic qualification would refuse', 'queue_progress'),
    ('executor would refuse', 'static_admission'), ('it has no ', 'no_target'), ('front-door rate is unknown', 'front_door_unknown'),
    ('its front door would carry', 'front_door_ceiling'), ('request amplification is unknown', 'amplification_unknown'),
    ('its projected', 'traffic_projection_ceiling'), ('does not fit this host', 'host_capacity'), ('no planner output', 'no_output'),
    ('lock_timeout override', 'f04_regeneration'), ('PostgreSQL the connector can bind', 'postgres_binding'),
    ('target passes the family rule', 'family_rule'),
    ('the compound world projects', 'compound_traffic'), ('no two services', 'no_independent_pair'),
    ('member pair satisfies', 'relation_contract'), ('seed already consumed', 'consumed'), ('already consumed experiment', 'duplicate'),
    ('reserved by a live plan', 'duplicate'))
_LOCKS = threading.local()


class StreamRefused(PlannerRefused):
    """An explicit stream refusal: STREAM_NO_ELIGIBLE_IN_BATCHES, STREAM_STRUCTURALLY_EMPTY or STREAM_EXHAUSTED, with stats."""

    def __init__(self, code, message, stats=None):
        super().__init__('%s: %s' % (code, message))
        self.code, self.stats = code, stats or {}


def reason_category(why):
    return next((c for p, c in REASON_CATEGORIES if p in (why or '')), 'other')


def fold(seed):
    """The Go math/rand topology stream of a seed (rngSource.Seed: seed mod 2^31-1, 0 -> 89482311): equal folds share every
    topology draw (analysis B.1), so it is recorded; it is not an identity (providers hash the full seed)."""
    f = seed % 2147483647
    return f or 89482311


def stream_id(cid, regime, start):
    return hashlib.sha256(('%s|%s|%s|%d' % (STREAM_VERSION, cid, regime, start)).encode()).hexdigest()


def _streams_root(store_root):
    return os.path.join(store_root, 'seeds', 'streams')


@contextlib.contextmanager
def seed_lock(store_root, create=True):
    """The store-wide seed lock (flock on <store>/seeds/SEEDS.lock), re-entrant within one thread (keyed by the store's real
    path, so a symlinked store path never self-deadlocks). create=False (read-only callers) never creates the seeds
    directory or the lock file: with none there is no stream state to protect."""
    held = getattr(_LOCKS, 'held', None)
    if held is None:
        held = _LOCKS.held = {}
    key = os.path.realpath(store_root)
    if held.get(key):
        held[key] += 1
        try:
            yield
        finally:
            held[key] -= 1
        return
    d = os.path.join(store_root, 'seeds')
    path = os.path.join(d, 'SEEDS.lock')
    if not create and not os.path.exists(path):
        yield
        return
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        held[key] = 1
        try:
            yield
        finally:
            held[key] = 0
            fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)


@contextlib.contextmanager
def _select_lock(store_root, cid, persist):
    """One persisted selection per campaign id at a time (flock, held across the whole judging): two concurrent plans of one
    family never judge the same batch twice. Short seed_lock sections nest inside it; the runner GO takes only seed_lock."""
    if not persist:
        yield
        return
    d = _streams_root(store_root)
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd = os.open(os.path.join(d, 'SELECT-%s.lock' % hashlib.sha256(cid.encode()).hexdigest()[:16]), os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        fcntl.flock(fd, fcntl.LOCK_UN)
        os.close(fd)


def _check_event(e, prev, seq):
    try:
        return isinstance(e, dict) and e.get('prev') == prev and e.get('seq') == seq + 1 and isinstance(e.get('kind'), str) and \
            common.sha256_obj({k: v for k, v in e.items() if k != 'sha256'}) == e.get('sha256')
    except (TypeError, ValueError):
        return False


def _parse_chain(path, data, prev, seq, first_line=1):
    """Events of a byte range that must continue the chain (prev, seq); a torn end or a broken link raises."""
    if data and not data.endswith(b'\n'):
        raise PlannerRefused('STREAM_LOG_CORRUPT: %s ends in a torn line (an interrupted append): refusing to select until '
                             'it is repaired (see docs/QUICKSTART.md#seeds)' % path)
    out = []
    for i, ln in enumerate(data.decode('utf-8', 'replace').splitlines(), first_line):
        try:
            e = json.loads(ln)
        except ValueError:
            e = None
        if not _check_event(e, prev, seq):
            raise PlannerRefused('STREAM_LOG_CORRUPT: %s line %d breaks the hash chain: refusing to select '
                                 '(see docs/QUICKSTART.md#seeds)' % (path, i))
        prev, seq = e['sha256'], e['seq']
        out.append(e)
    return out


def _read_bytes(path, offset=0):
    try:
        with open(path, 'rb') as f:
            f.seek(offset)
            return f.read()
    except OSError as e:
        raise PlannerRefused('STREAM_LOG_UNREADABLE: %s (%s): refusing to select or to write a runner GO' % (path, e))


def read_stream(path):
    """Every event of a stream log, the whole hash chain verified; a torn last line or a broken chain raises (fails closed)."""
    if not os.path.lexists(path):
        return []
    return _parse_chain(path, _read_bytes(path), '0' * 64, 0)


def _stream_dirs(store_root):
    import glob
    return sorted(os.path.dirname(p) for p in glob.glob(os.path.join(_streams_root(store_root), '*', 'STREAM.jsonl')))


def _new_state():
    return {'schema': STREAM_SCHEMA, 'stream_id': None, 'campaign_id': None, 'family': None, 'regime': None, 'start': None,
            'next_index': None, 'reserved': {}, 'transient': {}, 'consumed': {}, 'verdicts': {}, 'categories': {}, 'basis': {},
            'judged': 0, 'released': 0, 'dropped': 0, 'refusals': 0, 'same_world': 0, 'exhausted': False, 'events': 0,
            'head': '0' * 64}


def _apply(st, e):
    """Apply one event to a replayed state (the only state transition; full replay and tail replay share it)."""
    k, i = e['kind'], str(e.get('index'))
    st['events'] = e.get('seq', st['events'] + 1)
    st['head'] = e.get('sha256', st['head'])
    if k == 'OPENED':
        st.update({x: e[x] for x in ('stream_id', 'campaign_id', 'family', 'regime', 'start')}, next_index=e['start'])
    elif k == 'JUDGED':
        st['judged'] += 1
        st['verdicts'][e['verdict']] = st['verdicts'].get(e['verdict'], 0) + 1
        st['categories'][e['category']] = st['categories'].get(e['category'], 0) + 1
        if e['verdict'] != 'CONSUMED':   # a seed consumed elsewhere says nothing about this regime's eligibility
            b = st['basis'].setdefault(e['basis'], {'eligible': 0, 'static': 0, 'host': 0})
            b['eligible' if e['verdict'] in ('ELIGIBLE', 'DUPLICATE') else e['reason_class']] += 1
        if e['index'] >= st['next_index']:          # a fresh index: the cursor only moves forward
            st['next_index'] = e['index'] + 1
            if e['verdict'] == 'INELIGIBLE' and e['reason_class'] == 'host':
                st['transient'][i] = {'key': e['key'], 'seed': e['seed'], 'tries': 0}
        elif i in st['transient']:                    # a re-check of a queued host-dependent rejection
            if e['verdict'] == 'INELIGIBLE' and e['reason_class'] == 'host':
                st['transient'][i]['tries'] += 1
            elif e['verdict'] != 'ELIGIBLE':
                del st['transient'][i]
    elif k == 'RESERVED':
        st['transient'].pop(i, None)
        st['reserved'][i] = {x: e.get(x) for x in ('key', 'seed', 'holder', 'lease', 'world_identity', 'scoped_world_identity',
                                                   'experiment_identity')}
        st['same_world'] += 1 if e.get('same_world_as') else 0
    elif k == 'RELEASED':
        st['reserved'].pop(i, None)
        st['released'] += 1
    elif k == 'CONSUMED':
        st['reserved'].pop(i, None)
        n = (st['consumed'].get(i) or {}).get('count', 0) + 1
        st['consumed'][i] = dict({x: e.get(x) for x in ('key', 'seed', 'episode_id', 'run_dir', 'world_identity', 'scoped_world_identity',
                                                         'experiment_identity', 'campaign_approval_sha256', 'campaign_dir',
                                                         'item_key')}, count=n)
    elif k == 'DROPPED':
        st['transient'].pop(i, None)
        st['dropped'] += 1
    elif k == 'REFUSED':
        st['refusals'] += 1
    elif k == 'EXHAUSTED':
        st['exhausted'] = True


def replay(events):
    """The stream state derived from its events alone (deterministic)."""
    st = _new_state()
    for e in events:
        _apply(st, e)
    return st


def _checkpoint(d, size):
    """The trusted state of CURSOR.json, or None: stamp verified, schema and stream directory match, and the log line ending
    exactly at its offset is its head (hash re-computed, seq equal)."""
    try:
        cur = common.read_json(os.path.join(d, 'CURSOR.json'))
        if not (isinstance(cur, dict) and common.verify_stamp(cur) and cur.get('schema') == STREAM_SCHEMA and
                str(cur.get('stream_id') or '')[:16] == os.path.basename(d)):
            return None
        off, head, seq = cur['log_bytes'], cur['head'], cur['events']
        if not (isinstance(off, int) and 0 < off <= size and isinstance(seq, int) and seq > 0):
            return None
        lo = max(0, off - CHECKPOINT_BACKSCAN)
        with open(os.path.join(d, 'STREAM.jsonl'), 'rb') as f:
            f.seek(lo)
            chunk = f.read(off - lo)
        if not chunk.endswith(b'\n'):
            return None
        body = chunk[:-1]
        cut = body.rfind(b'\n')
        if cut < 0 and lo > 0:
            return None
        e = json.loads(body[cut + 1:].decode())
        if not (isinstance(e, dict) and e.get('sha256') == head and e.get('seq') == seq and
                common.sha256_obj({k: v for k, v in e.items() if k != 'sha256'}) == head):
            return None
        return {k: v for k, v in cur.items() if k != 'content_sha256'}
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return None


def load_stream(d):
    """(state, log size) of one stream directory: the trusted checkpoint plus the verified tail since it (bounded cost), or a
    full verified replay. Missing log: (None, 0). Torn, broken, malformed or unreadable: PlannerRefused."""
    p = os.path.join(d, 'STREAM.jsonl')
    try:
        size = os.path.getsize(p)
    except FileNotFoundError:
        return None, 0
    except OSError as e:
        raise PlannerRefused('STREAM_LOG_UNREADABLE: %s (%s)' % (p, e))
    try:
        st = _checkpoint(d, size)
        if st is not None:
            for e in _parse_chain(p, _read_bytes(p, st['log_bytes']), st['head'], st['events'], first_line=st['events'] + 1):
                _apply(st, e)
        else:
            st = replay(_parse_chain(p, _read_bytes(p), '0' * 64, 0))
    except (KeyError, TypeError, AttributeError, ValueError) as e:
        raise PlannerRefused('STREAM_LOG_CORRUPT: %s holds a malformed event (%s: %s): refusing to select' % (p, type(e).__name__, e))
    st['log_bytes'] = size
    return st, size


def _all_states(store_root):
    out = []
    for d in _stream_dirs(store_root):
        st, _ = load_stream(d)
        if st is not None:
            out.append((d, st))
    return out


def _write_cursor(d, st):
    """CURSOR.json, stamped, atomically (tmp + fsync + rename), only when it differs."""
    p = os.path.join(d, 'CURSOR.json')
    data = (json.dumps(common.stamp(dict(st)), indent=1, sort_keys=True) + '\n').encode()
    try:
        with open(p, 'rb') as f:
            if f.read() == data:
                return
    except OSError:
        pass
    tmp = p + '.tmp'
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, data)
        os.fsync(fd)
    finally:
        os.close(fd)
    os.replace(tmp, p)


def rebuild_cursor(d):
    """Verify the whole log and rewrite CURSOR.json from it (the operator's repair step and the tests' reproduction check)."""
    p = os.path.join(d, 'STREAM.jsonl')
    data = _read_bytes(p)
    st = replay(_parse_chain(p, data, '0' * 64, 0))
    st['log_bytes'] = len(data)
    _write_cursor(d, st)
    return st


def _append(store_root, sid, items):
    """Append [(kind, data)] to one stream log under the seed lock; returns the new state. Cost: the checkpoint plus the tail
    since it, never the whole log (the checkpoint is rewritten after every append)."""
    d = os.path.join(_streams_root(store_root), sid[:16])
    p = os.path.join(d, 'STREAM.jsonl')
    with seed_lock(store_root):
        new = not os.path.lexists(p)
        os.makedirs(d, mode=0o700, exist_ok=True)
        st, size = (None, 0) if new else load_stream(d)
        st = st or dict(_new_state(), log_bytes=0)
        prev, seq = st['head'], st['events']
        lines = []
        for kind, data in items:
            seq += 1
            e = dict(data, seq=seq, kind=kind, prev=prev, at=common.utcnow())
            e['sha256'] = prev = common.sha256_obj(e)
            _apply(st, e)
            lines.append(json.dumps(e, sort_keys=True) + '\n')
        blob = ''.join(lines).encode()
        fd = os.open(p, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
        try:
            os.write(fd, blob)
            os.fsync(fd)
        finally:
            os.close(fd)
        if new:
            dfd = os.open(d, os.O_RDONLY)
            try:
                os.fsync(dfd)
            finally:
                os.close(dfd)
        st['log_bytes'] = size + len(blob)
        _write_cursor(d, st)
    return st


def world_identity(rec):
    """L, the labelled structural projection of a factory-plan record (analysis section B.3): service count, entries, async
    provider, every WorldSpec edge (from, to, kind, retry, timeout, backoff), datastores (name, kind, services), queues and the
    per-call worst latency. Equal L = the same world apart from seed, generator SHA and bundle framing. Limits: labelled, so
    two isomorphic but relabelled worlds count as distinct; workload parameters are not part of it (they are part of the
    experiment identity)."""
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    return common.sha256_obj({
        'n': comp.get('services'), 'entries': sorted(comp.get('entry_services') or []), 'prov': comp.get('async_provider'),
        'edges': sorted((e['from'], e['to'], e['kind'], e.get('retry_count'), e.get('timeout_ms'), e.get('backoff_ms'))
                        for e in a.get('world_edges') or []),
        'ds': sorted((d['name'], d['kind'], tuple(sorted(d.get('services') or []))) for d in a.get('datastores') or []),
        'q': sorted((q['queue'], q['producer'], q['consumer']) for q in a.get('queue_links') or []),
        'lat': sorted((c['caller'], c['target'], c.get('worst_latency_ms')) for c in a.get('calls') or [])})


def identity_scope(cid, block):
    """What a duplicate is scoped to: the release generator and the cluster (the campaign id's uid prefix). A new release
    or a new cluster never inherits 'already used' structures."""
    return {'generator_sha': block.get('generator_sha'), 'cluster': cid.split('/')[1] if cid.count('/') >= 2 else cid}


def scoped_world_identity(scope, world_id):
    return common.sha256_obj({'scope': scope, 'world': world_id})


def experiment_identity(family, world_id, choice, scope=None, rec=None):
    """World identity + release/cluster scope + scenario version + target placement + fault parameters + the world's
    workload (healthy load profile and executed episode traffic) + the F04 world overrides."""
    if family in CONTROLS:
        scen = [CONTROLS[family]['id'], CONTROLS[family]['scenario']]
        members = [(family, choice)]
    elif family in COMPOUNDS:
        scen = [COMPOUNDS[family]['id'], COMPOUNDS[family]['scenario']]
        members = list(zip(COMPOUNDS[family]['members'], choice.get('members') or []))
    else:
        scen = [family, (choice.get('executor_contract') or {}).get('scenario_identity')
                or scenario_identity(family).get('scenario_identity') or 'E2']
        members = [(family, choice)]
    rec = rec or {}
    return common.sha256_obj({'world': world_id, 'scope': scope, 'scenario': scen, 'world_overrides': choice.get('world_overrides'),
                              'workload': {'load_profile': rec.get('load_profile'), 'episode_traffic': rec.get('episode_traffic')},
                              'targets': [[m, ch['fact']['service'], ch['fact'].get('slot') or '', ch.get('params')] for m, ch in members]})


def _proc_start(pid):
    """The kernel start time of a process (field 22 of /proc/<pid>/stat), or None where unavailable."""
    try:
        with open('/proc/%d/stat' % pid) as f:
            return int(f.read().rsplit(')', 1)[1].split()[19])
    except (OSError, ValueError, IndexError):
        return None


def _lease():
    import socket
    now = time.time()
    return {'pid': os.getpid(), 'host': socket.gethostname(), 'proc_start': _proc_start(os.getpid()), 'at': round(now, 3),
            'expires_at': round(now + LEASE_S, 3)}


def _lease_live(lease):
    """Is the holder of a reservation still alive? Same host: its process exists (and started when the lease says). Another
    host: until the lease expires. No lease (a v1 reservation): not live."""
    import socket
    if not isinstance(lease, dict) or not isinstance(lease.get('pid'), int):
        return False
    if lease.get('host') != socket.gethostname():
        return isinstance(lease.get('expires_at'), (int, float)) and time.time() < lease['expires_at']
    try:
        os.kill(lease['pid'], 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        pass
    ps = _proc_start(lease['pid'])
    return lease.get('proc_start') is None or ps is None or ps == lease['proc_start']


def _mine(res, holder):
    lease = res.get('lease') or {}
    return res.get('holder') == holder and lease.get('pid') == os.getpid()


def _used_identities(store_root, holder):
    """(experiment identities consumed or reserved by another live plan, {scoped world identity: episode})."""
    exp, worlds = set(), {}
    for _, st in _all_states(store_root):
        for c in st['consumed'].values():
            if c.get('experiment_identity'):
                exp.add(c['experiment_identity'])
            if c.get('scoped_world_identity'):
                worlds.setdefault(c['scoped_world_identity'], c.get('episode_id'))
        for r in st['reserved'].values():
            if r.get('experiment_identity') and not _mine(r, holder) and _lease_live(r.get('lease')):
                exp.add(r['experiment_identity'])
    return exp, worlds


def _stream_pick(family, cid, regimes, judge, planner_fn, exe, store_root, n, persist, holder, basis, max_batches, rejected,
                 tag=False):
    """The stream rule shared by single families and compounds. regimes: [{'regime', 'start', 'ceiling', 'block', 'wd'}].
    Order: keys still reserved by this holder or by a holder that is no longer alive (re-offered), then queued
    host-dependent rejections, then up to max_batches rounds of fresh batches (one per regime per round, from each cursor).
    A key reserved by another live holder is never re-offered. Returns (stream dict, index, key, seed, rec, why, choice)."""
    prefix = cid.rsplit('/', 1)[1].lower()
    consumed = consumed_seeds(store_root)
    used_exp, used_worlds = _used_identities(store_root, holder)
    for r in regimes:
        r['sid'] = stream_id(cid, r['regime'], r['start'])
        r['scope'] = identity_scope(cid, r['block'])
        d = os.path.join(_streams_root(store_root), r['sid'][:16])
        with seed_lock(store_root, create=persist):
            st, _ = load_stream(d)
        opened = {'stream_id': r['sid'], 'campaign_id': cid, 'family': family, 'regime': r['regime'], 'start': r['start'],
                  'version': STREAM_VERSION}
        if st is None:
            if persist:
                st = _append(store_root, r['sid'], [('OPENED', opened)])
            else:
                st = _new_state()
                _apply(st, dict(opened, kind='OPENED'))
        r['state'] = st
        r['before'] = st['next_index']

    def commit(r, items):
        if not items:
            return
        if not persist:
            for k, d in items:
                _apply(r['state'], dict(d, kind=k))
            return
        r['state'] = _append(store_root, r['sid'], items)
        tr = r['state']['transient']
        drops = [('DROPPED', {'index': int(i), 'seed': t['seed'], 'why': 'STALE_TRANSIENT: %d host-dependent re-checks' % t['tries']})
                 for i, t in sorted(tr.items(), key=lambda x: int(x[0])) if t['tries'] >= TRANSIENT_RETRIES]
        over = len(tr) - len(drops) - TRANSIENT_QUEUE_MAX
        if over > 0:
            left = [i for i in sorted(tr, key=int) if tr[i]['tries'] < TRANSIENT_RETRIES]
            drops += [('DROPPED', {'index': int(i), 'seed': tr[i]['seed'],
                                   'why': 'STALE_TRANSIENT: re-check queue full (%d)' % TRANSIENT_QUEUE_MAX}) for i in left[:over]]
        if drops:
            r['state'] = _append(store_root, r['sid'], drops)

    def run_group(r, indices, origin):
        cands = [(i, '%s.%d' % (prefix, i)) for i in indices]
        cands = [(i, k, cm.entry_seed(cid, k)) for i, k in cands]
        gen = [s for _, _, s in cands if s not in consumed]
        recs = planner_fn(exe, r['block'], gen, r['wd']) if gen else {}
        items = []
        for i, key, seed in cands:
            base = {'index': i, 'key': key, 'seed': seed, 'basis': basis}
            if seed in consumed:
                items.append(('JUDGED', dict(base, verdict='CONSUMED', reason_class='static', category='consumed',
                                             reason='seed already consumed')))
                if origin == 'reserved':
                    items.append(('RELEASED', {'index': i, 'seed': seed, 'holder': None, 'why': 'seed already consumed'}))
                continue
            ok, why, choice, rec = judge(recs.get(seed, {'error': 'no planner output'}), seed, r)
            wid = None if rec.get('error') else world_identity(rec)
            if ok:
                eid = experiment_identity(family, wid, choice, r['scope'], rec)
                if eid in used_exp:
                    why = ('already consumed experiment, or reserved by a live plan (world %s, same release, cluster, scenario, '
                           'workload, targets and parameters)' % wid[:16])
                    items.append(('JUDGED', dict(base, verdict='DUPLICATE', reason_class='static', category='duplicate', reason=why,
                                                 world_identity=wid, experiment_identity=eid)))
                    if origin == 'reserved':
                        items.append(('RELEASED', {'index': i, 'seed': seed, 'holder': None, 'why': 'duplicate experiment'}))
                    rejected.append({'key': key, 'seed': seed, 'why': ('%s [%s]' % (why, r['regime'])) if tag else why})
                    continue
                swid = scoped_world_identity(r['scope'], wid)
                items.append(('JUDGED', dict(base, verdict='ELIGIBLE', reason_class='static', category='eligible', reason=why[:300],
                                             world_identity=wid, experiment_identity=eid)))
                items.append(('RESERVED', {'index': i, 'key': key, 'seed': seed, 'holder': holder, 'lease': _lease() if persist else None,
                                           'world_identity': wid, 'scoped_world_identity': swid, 'experiment_identity': eid,
                                           'fold': fold(seed), 'same_world_as': used_worlds.get(swid),
                                           'world_bundle_sha256': rec.get('world_bundle_sha256')}))
                commit(r, items)
                return i, key, seed, rec, why, choice
            cls = 'host' if any(m in why for m in TRANSIENT_REASONS) else 'static'
            items.append(('JUDGED', dict(base, verdict='INELIGIBLE', reason_class=cls, category=reason_category(why), reason=why[:300],
                                         world_identity=wid)))
            if origin == 'reserved':
                items.append(('RELEASED', {'index': i, 'seed': seed, 'holder': None, 'why': 're-judged ineligible: %s' % why[:200]}))
            rejected.append({'key': key, 'seed': seed, 'why': ('%s [%s]' % (why, r['regime'])) if tag else why})
        commit(r, items)
        return None

    def empty(r):
        b = r['state']['basis'].get(basis) or {}
        return not b.get('eligible') and b.get('static', 0) >= STRUCTURAL_MIN_JUDGED

    for origin in ('reserved', 'transient'):
        for r in regimes:
            pool = r['state'][origin]
            idx = sorted(int(i) for i, x in pool.items()
                         if origin != 'reserved' or _mine(x, holder) or not _lease_live(x.get('lease')))
            if idx:
                got = run_group(r, idx, origin)
                if got:
                    return (r,) + got
    for _ in range(max_batches):
        live = [r for r in regimes if r['state']['next_index'] <= r['ceiling'] and not empty(r)]
        if not live:
            break
        for r in live:
            lo = r['state']['next_index']
            got = run_group(r, range(lo, min(lo + n, r['ceiling'] + 1)), 'fresh')
            if got:
                return (r,) + got
    return None, None, None, None, None, None, None


def _stream_refusal(family, regimes, store_root, persist, basis, rejected, extra=''):
    """The explicit refusal (with statistics) when no regime of the stream offered an eligible key in this invocation."""
    stats = []
    for r in regimes:
        st = r['state']
        b = st['basis'].get(basis) or {}
        judged = sum(b.values())
        stats.append({'regime': r['regime'], 'stream_id': r['sid'][:16], 'keys_judged_this_invocation_from': r['before'],
                      'next_index': st['next_index'], 'ceiling': r['ceiling'], 'judged_under_this_basis': judged,
                      'eligible_under_this_basis': b.get('eligible', 0), 'static': b.get('static', 0), 'host': b.get('host', 0),
                      'measured_eligibility': round(b.get('eligible', 0) / judged, 4) if judged else None,
                      'transient_queue': len(st['transient']), 'categories': dict(st['categories']),
                      'exhausted': st['next_index'] > r['ceiling'],
                      'structurally_empty': not b.get('eligible') and b.get('static', 0) >= STRUCTURAL_MIN_JUDGED})
    if all(s['exhausted'] and not s['transient_queue'] for s in stats):
        code = 'STREAM_EXHAUSTED'
        msg = ('every key index of the %s stream up to its stated ceiling has been judged (%s); no further world exists under '
               'this campaign id' % (family, ', '.join('%s <= %d' % (s['regime'], s['ceiling']) for s in stats)))
    elif all(s['exhausted'] or s['structurally_empty'] for s in stats):
        code = 'STREAM_STRUCTURALLY_EMPTY'
        msg = ('%s has measured eligibility 0 over >= %d release-deterministic judgments in every open regime (%s): the contract '
               'cannot be met by worlds of these regimes under this release, policy and rule' % (
                   family, STRUCTURAL_MIN_JUDGED, ', '.join('%s %d judged' % (s['regime'], s['static']) for s in stats)))
    else:
        code = 'STREAM_NO_ELIGIBLE_IN_BATCHES'
        msg = ('no eligible %s world among %d candidates judged in this invocation (%s)%s; the stream continues from %s on the '
               'next invocation. First reasons: %s' % (
                   family, len(rejected),
                   '; '.join('%s keys %d..%d: %d judged under this basis, %d eligible, %d release-deterministic, %d host-dependent '
                             '(queue %d)' % (s['regime'], s['keys_judged_this_invocation_from'], s['next_index'] - 1,
                                             s['judged_under_this_basis'], s['eligible_under_this_basis'], s['static'], s['host'],
                                             s['transient_queue']) for s in stats),
                   extra, ', '.join('%s %d' % (s['regime'], s['next_index']) for s in stats),
                   '; '.join('%s: %s' % (x['key'], x['why']) for x in rejected[:4])))
    if persist:
        for r, s in zip(regimes, stats):
            items = [('REFUSED', {'code': code, 'stats': s})]
            if s['exhausted'] and not r['state']['exhausted']:
                items.append(('EXHAUSTED', {'next_index': s['next_index'], 'ceiling': s['ceiling']}))
            _append(store_root, r['sid'], items)
    raise StreamRefused(code, msg, {'family': family, 'regimes': stats})


def _ceilings(regime_starts):
    """[(regime, start, ceiling)]: a regime whose keys are followed by another regime's range ends just before it, so the
    disjoint key ranges of independent compounds (1..100000 small_sparse, 100001.. small_dense) never meet."""
    out = []
    for j, (rg, start) in enumerate(regime_starts):
        nxt = [s for _, s in regime_starts if s > start]
        out.append((rg, start, (min(nxt) - 1) if nxt else INDEX_CEILING))
    return out


def stream_basis(block, policy):
    return '%s|%s|%s' % (str(block.get('generator_sha') or '')[:12], common.sha256_obj(policy)[:16], RULES_SHA256[:16])


def release_seed(store_root, selection, why):
    """A plan refused before its runner GO: RELEASED for the selection's reservation (only if this holder still holds it and
    the seed is not consumed); the key is not re-offered. A selection without a persisted stream is a no-op."""
    s = (selection or {}).get('stream') or {}
    if not s.get('persisted'):
        return False
    d = os.path.join(_streams_root(store_root), s['stream_id'][:16])
    with seed_lock(store_root):
        st, _ = load_stream(d)
        res = (st or {}).get('reserved', {}).get(str(s['index']))
        if not res or res.get('holder') != s.get('holder'):
            return False
        _append(store_root, s['stream_id'], [('RELEASED', {'index': s['index'], 'seed': selection['seed'], 'holder': s['holder'],
                                                           'why': str(why)[:300]})])
    return True


def campaign_item(run_dir):
    """(campaign directory, item key) of a campaign attempt's run directory (<campaign>/episodes/<key>/a<n>/run), else None."""
    if not isinstance(run_dir, str):
        return None
    parts = os.path.normpath(os.path.abspath(run_dir)).split(os.sep)
    if len(parts) < 5 or parts[-1] != 'run' or not re.match(r'^a[0-9]+$', parts[-2]) or parts[-4] != 'episodes':
        return None
    return os.sep.join(parts[:-4]) or os.sep, parts[-3]


def _approval_unexpired(doc, now):
    try:
        return (time.time() if now is None else now) < calendar_epoch(doc['expires_at'])
    except (KeyError, TypeError, ValueError):
        return False


def calendar_epoch(iso):
    import calendar
    return calendar.timegm(time.strptime(iso, '%Y-%m-%dT%H:%M:%SZ'))


def seed_go_problems(store_root, seed, approval=None, run_dir=None, now=None):
    """Why the runner GO must not consume this seed (caller holds seed_lock): any earlier record holds it (ledger, stream
    CONSUMED, or a started run directory). Every unreadable or malformed record is a refusal reason, never an exception.
    The one exception is a bounded retry inside ONE campaign item: approval = {'sha256', 'doc'} of the campaign approval
    the GO is based on, run_dir = <campaign>/episodes/<key>/a<n>/run; admitted only when the approval is unexpired, every
    earlier consumption (and every started run directory) of the seed is that same approval, campaign directory and item
    key, and their number is below the approval's max_attempts."""
    if not _is_seed(seed):
        return ['the spec seed %r is not a non-negative integer' % (seed,)]
    try:
        prior = {}
        for x in _ledger_lines(store_root):
            if x['seed'] == seed:
                prior[(x.get('episode_id'), x.get('run_dir'))] = x
        for _, st in _all_states(store_root):
            for c in st['consumed'].values():
                if c['seed'] == seed:
                    prior.setdefault((c.get('episode_id'), c.get('run_dir')), c)
        started = _started_runs(store_root).get(seed, [])
    except PlannerRefused as e:
        return ['the seed records cannot be read (%s)' % e]
    except OSError as e:
        return ['the seed records cannot be read (%s: %s)' % (type(e).__name__, e)]
    if not prior and not started:
        return []
    eps = sorted({str(k[0]) for k in prior}) or ['a started run directory']
    why = 'seed %s is already consumed by %s: a seed runs once (two plans of one seed never both run)' % (seed, ', '.join(eps))
    if not approval or not run_dir:
        return [why]
    item = campaign_item(run_dir)
    doc = approval.get('doc') if isinstance(approval.get('doc'), dict) else {}
    try:
        max_attempts = int(doc.get('max_attempts', 1))
    except (TypeError, ValueError):
        max_attempts = 1
    same = item is not None and all(x.get('campaign_approval_sha256') == approval.get('sha256') and
                                    (x.get('campaign_dir'), x.get('item_key')) == item for x in prior.values()) and \
        all(campaign_item(d) == item for d in started)
    if not same:
        return [why + ' (a campaign retry is admitted only for the same approval, campaign directory and item key)']
    if not _approval_unexpired(doc, now):
        return [why + ' (the campaign approval has expired)']
    if len(prior) >= max_attempts:
        return [why + ' (%d attempt(s) already consumed it; the approval allows max_attempts %d)' % (len(prior), max_attempts)]
    return []


def record_go_consumption(store_root, seed, episode_id, run_dir, campaign_approval_sha256=None):
    """CONSUMED, written at the runner GO before the GO file exists (caller holds seed_lock and has checked
    seed_go_problems): the stream that reserved the seed gets a chained CONSUMED event, and the legacy ledger a line. A seed
    no stream reserved (a plan made outside the stream) is recorded in the ledger only."""
    hit = None
    for _, st in _all_states(store_root):
        for i, r in st['reserved'].items():
            if r['seed'] == seed:
                hit = (st, int(i), r)
        if hit:
            break
    item = campaign_item(run_dir)
    rec = {'seed': seed, 'episode_id': episode_id, 'run_dir': run_dir, 'campaign_approval_sha256': campaign_approval_sha256,
           'campaign_dir': item[0] if item else None, 'item_key': item[1] if item else None}
    if hit:
        st, i, r = hit
        rec.update(stream=st['stream_id'][:16], index=i)
        _append(store_root, st['stream_id'], [('CONSUMED', dict(rec, key=r.get('key'), world_identity=r.get('world_identity'),
                                                                scoped_world_identity=r.get('scoped_world_identity'),
                                                                experiment_identity=r.get('experiment_identity')))])
    _ledger_append(store_root, dict(rec, reason='runner GO (planner.record_go_consumption, before the GO file)', at=common.utcnow()))
    return rec


def ledger_consumed_without_go(store_root):
    """Read-only: ledger consumptions with a run directory whose runner GO file does not exist (a failure between CONSUMED
    and the GO file), streamed or ledger-only alike. Unreadable ledger: PlannerRefused."""
    return [{'seed': x['seed'], 'episode_id': x.get('episode_id'), 'run_dir': x['run_dir'], 'stream': x.get('stream')}
            for x in _ledger_lines(store_root)
            if isinstance(x.get('run_dir'), str) and not os.path.lexists(os.path.join(x['run_dir'], 'OPERATOR-GO.json'))]


def stream_report(store_root):
    """Read-only: every stream's cursor, verdicts, eligibility, queue, reservations, consumption (incl. CONSUMED without a GO
    file), duplicates and world diversity, each log's WHOLE hash chain verified (the GO and selection paths verify only the
    checkpoint boundary and the tail). Never writes (no lock file is created)."""
    out = []
    for d in _stream_dirs(store_root):
        p = os.path.join(d, 'STREAM.jsonl')
        try:
            data = _read_bytes(p)
            st = replay(_parse_chain(p, data, '0' * 64, 0))
            st['log_bytes'] = len(data)
        except (PlannerRefused, KeyError, TypeError, AttributeError, ValueError) as e:
            out.append({'dir': d, 'status': 'CORRUPT', 'error': str(e)})
            continue
        cur_ok = _checkpoint(d, st['log_bytes']) == json.loads(json.dumps(st))
        worlds = [c.get('world_identity') for c in st['consumed'].values() if c.get('world_identity')]
        no_go = [c['episode_id'] for c in st['consumed'].values()
                 if c.get('run_dir') and not os.path.lexists(os.path.join(c['run_dir'], 'OPERATOR-GO.json'))]
        elig = sum(b['eligible'] for b in st['basis'].values())
        judged = sum(sum(b.values()) for b in st['basis'].values())
        status = 'EXHAUSTED' if st['exhausted'] else ('STRUCTURALLY_EMPTY' if any(
            not b['eligible'] and b['static'] >= STRUCTURAL_MIN_JUDGED for b in st['basis'].values()) else 'OPEN')
        out.append({'dir': d, 'stream_id': st['stream_id'], 'campaign_id': st['campaign_id'], 'family': st['family'],
                    'regime': st['regime'], 'start': st['start'], 'next_index': st['next_index'], 'status': status,
                    'judged': st['judged'], 'verdicts': st['verdicts'], 'measured_eligibility': round(elig / judged, 4) if judged else None,
                    'reserved': sorted(int(i) for i in st['reserved']),
                    'reserved_live': sorted(int(i) for i, r in st['reserved'].items() if _lease_live(r.get('lease'))),
                    'transient_queue': len(st['transient']),
                    'consumed': len(st['consumed']), 'consumed_without_go': no_go, 'duplicates_skipped': st['verdicts'].get('DUPLICATE', 0),
                    'distinct_consumed_worlds': len(set(worlds)), 'same_world_selections': st['same_world'],
                    'released': st['released'], 'dropped': st['dropped'], 'refusals': st['refusals'], 'cursor_checkpoint_current': cur_ok,
                    'events': st['events']})
    return out


def candidate_seeds(cluster_uid, family, skip, n=CANDIDATES, start=1):
    cid = campaign_id(cluster_uid, family)
    out = []
    for i in range(start, start + 10 * n):
        key = '%s.%d' % (family.lower(), i)
        s = cm.entry_seed(cid, key)
        if s not in skip:
            out.append((key, s))
        if len(out) == n:
            break
    return cid, out


def world_block(release_candidate, image_repository, image_digest, authority, regime='small_sparse'):
    """The episode.world block every candidate shares (only the seed differs): the build's generator, its runtime image,
    the judge authority's deployment (cluster_capacity.judge_authority: the discovered cluster capacity) and the regime of
    the run profile (RUN_PROFILES)."""
    d = common.read_json(authority)['deployment']
    return {'arena_image_digest': image_digest, 'arena_image_repository': image_repository,
            'cluster_cpu_milli': d['cluster_cpu_milli'], 'cluster_memory_mib': d['cluster_memory_mib'], 'cluster_pods': d['cluster_pods'],
            'generation_config_version': 'v4', 'generator_sha': release_candidate['source']['revision'], 'load_profile': 'HEALTHY_LOW',
            'profile_name': d['profile_name'], 'regime': regime, 'seed': 0, 'world_schema_version': 'v1'}


def run_planner(exe, block, seeds, workdir, sh=subprocess.run):
    path = os.path.join(workdir, 'world-block.json')
    with open(path, 'w') as f:
        json.dump(block, f, sort_keys=True)
    argv = [exe, '-world', path, '-episode-prefix', 'ep-plan']
    for s in seeds:
        argv += ['-seed', str(s)]
    p = sh(argv, capture_output=True, text=True, env={'PATH': '/usr/bin:/bin', 'HOME': os.environ.get('HOME', '/tmp')})
    if p.returncode != 0:
        raise PlannerRefused('factory-plan failed: %s' % (p.stderr or '')[-300:])
    return {r['seed']: r for r in (json.loads(ln) for ln in p.stdout.splitlines() if ln.strip())}


# ---------------------------------------------------------------- the rule
def drives_load_profile(family, scenario=None):
    """True when the executor drives this episode at its world's own load-profile plan: a compound token in
    LOAD_PROFILE_SCENARIOS (COMPOUND-LP), or a single fault that runs as the bare E2 (no scenario identity of its own):
    arena-gate factory-run runs the bare E2 v0 as the FactoryFaultVersion backstop overlay of the world's load-profile
    plan (factoryBackstopScenario), never the steady plan clamped to the safe peak. Measured: F03 f03.297
    (ep-ba7d66ecf2a323ebccc3) was judged at 1.00 rps under the steady rule; its guard saw at most 0.36 rps at the front door
    and an internal peak of 12.9 rps, against 15.8 projected at its 0.306 rps load-profile plan and 51.6 at 1 rps. F02
    (E2/v1) keeps the steady plan."""
    if scenario is not None:
        return scenario in LOAD_PROFILE_SCENARIOS
    return family in FAMILIES and not scenario_identity(family)


def front_door_rps(rec, scenario=None, load_profile=False):
    """(rps, explanation) the executor will drive at the world's front door, or (None, why). The executor deploys an E2
    episode at the scenario's steady plan rate clamped to the world's execution capacity, not at the world's own
    load-profile rate (ep-5e00006a5e5e5e5e5e5e: load profile 1.03 rps, executed 4 rps, guard abort at 4.08 rps).
    A compound in LOAD_PROFILE_SCENARIOS runs its world's own load-profile plan instead (COMPOUND-LP): the rate is
    factory-plan's load_profile_traffic, the plan the executor overlays with, at its highest instantaneous rate; a record
    without it (an older planner build) or with its error is refused (fails closed)."""
    if scenario in LOAD_PROFILE_SCENARIOS or load_profile:
        lt = rec.get('load_profile_traffic') or {}
        if lt.get('error') or not lt.get('effective_milli_rps'):
            return None, lt.get('error') or 'the planner reported no load-profile traffic (a factory-plan build before COMPOUND-LP)'
        return lt['effective_milli_rps'] / 1000.0, 'the world\'s own %s load-profile plan (%s), peak %.3f rps' % (
            lt.get('kind'), scenario or 'E2 backstop overlay', lt['effective_milli_rps'] / 1000.0)
    et = rec.get('episode_traffic') or {}
    if et.get('error') or not et.get('effective_milli_rps'):
        return None, et.get('error') or 'the planner reported no episode traffic'
    lp = ((rec.get('load_profile') or {}).get('target_milli_rps') or 0) / 1000.0
    ep = et['effective_milli_rps'] / 1000.0
    return max(lp, ep), 'plan %s rps clamped to %.2f rps by %s' % (et.get('planned_rps'), ep, et.get('limiting_cause') or 'capacity')


# ---------------------------------------------------------------- the deploy's post-activation queue qualification
# Kafka: arena/internal/liveworld/kafka_traffic_qualification.go checkKafkaTrafficQualificationFeasible refuses a world when a
# queue's modelled arrival rate (attachQueueNoiseModels: effective milli-rps / 1000 x effective burst x the queue's arrival
# multiplicity) carries fewer than KAFKA_MIN_EXPECTED_PROGRESS_RECORDS x KAFKA_PROGRESS_MODEL_MARGIN records in its progress
# window: a refusal AFTER the world was deployed (F05 ep-d9055c0e7903115e5fae, F04 ep-aa8a95584de16b865ec8). The same rule,
# constants and message here; the shared fixture arena/internal/liveworld/testdata/queue-progress-screen.json is checked by
# both sides (Go TestQueueProgressScreenFixtureMatchesTheDeployRule, Python test_planner_queue_progress) so they cannot drift.
KAFKA_PROGRESS_WINDOW_S = 600                 # kafkaTrafficProgressWindow (10m0s)
KAFKA_MIN_EXPECTED_PROGRESS_RECORDS = 7.0     # kafkaMinExpectedProgressRecords
KAFKA_PROGRESS_MODEL_MARGIN = 4.0             # kafkaProgressModelMargin
KAFKA_QUALIFICATION_REFUSAL = 'Kafka traffic qualification cannot complete within its declared budget'
# Redis Streams (legacy queues): redis_traffic_qualification_window.go verifyRedisTraffic takes a baseline, then
# defaultTrafficQualificationSampleCount samples defaultTrafficQualificationPollInterval apart, each after one semantic /work
# probe per traffic ingress, and refuses a queue whose stream did not grow ("queue %s produced no progress: stream length
# %d -> %d"; DC-2v2 ep-c5f7f5d8db892afa41ba queue-002, smoke ep-1075d3a9e52721b10001 queue-003). It has no progress window and
# no feasibility rule of its own, so the planner predicts it: records = rate x (samples - 1) x poll + samples x ingresses x
# multiplicity, Poisson; a queue expected to carry fewer than REDIS_MIN_EXPECTED_PROGRESS_RECORDS (P(no record) above 1 %)
# would be refused at deploy too often and the world is skipped.
REDIS_QUALIFICATION_SAMPLES = 6               # defaultTrafficQualificationSampleCount
REDIS_QUALIFICATION_POLL_S = 2                # defaultTrafficQualificationPollInterval
REDIS_MIN_EXPECTED_PROGRESS_RECORDS = 4.605   # ln(100): a healthy queue shows no record with probability <= 1 %
DEPLOY_LOAD_PROFILE, DEPLOY_STEADY = 'load_profile', 'steady'


def _go_duration(s):
    """Go's time.Duration String() of whole seconds (600 -> 10m0s)."""
    h, rest = divmod(int(s), 3600)
    m, sec = divmod(rest, 60)
    return ('%dh%dm%ds' % (h, m, sec)) if h else ('%dm%ds' % (m, sec)) if m else '%ds' % sec


def qualification_traffic(rec, deploy=DEPLOY_LOAD_PROFILE):
    """(effective milli-rps, effective burst multiplier) the deploy's qualification traffic decision uses, or None: a factory
    E2 episode deploys its world's load profile (arena-gate episodeSpec: LoadProfileSpec; the decision is the profile's target
    and burst, applyLoadProfileTrafficPolicyToManifest), a bare-E4 compound the steady plan clamped to the world's capacity
    (episode_traffic, burst 1)."""
    if deploy == DEPLOY_STEADY:
        et = rec.get('episode_traffic') or {}
        return (et['effective_milli_rps'], 1.0) if not et.get('error') and et.get('effective_milli_rps') else None
    lp = rec.get('load_profile') or {}
    if not lp.get('target_milli_rps'):
        return None
    return lp['target_milli_rps'], max(1.0, float(lp.get('burst_multiplier') or 1))


def queue_progress_problem(rec, deploy=DEPLOY_LOAD_PROFILE):
    """None when every queue of the world can show progress in the deploy's post-activation traffic qualification, else why
    (the Kafka refusal in the executor's own words, or the predicted Redis Streams no-progress risk)."""
    comp, a = rec.get('composition') or {}, rec.get('amplification') or {}
    queues = a.get('queues') or {}
    provider = comp.get('async_provider') or ''
    if not queues or provider not in ('kafka', '', 'redis_streams'):
        return None
    traffic = qualification_traffic(rec, deploy)
    if traffic is None:
        return 'the qualification traffic of its queues is unknown'
    milli, burst = traffic
    ingresses = max(1, len(comp.get('entry_services') or []))
    for q in sorted(queues):
        mult = float(queues[q].get('records_per_request') or 0)
        rate = float(milli) / 1000 * burst * mult
        if rate <= 0:
            continue
        if provider == 'kafka':
            needed = KAFKA_PROGRESS_MODEL_MARGIN * KAFKA_MIN_EXPECTED_PROGRESS_RECORDS
            expected = rate * KAFKA_PROGRESS_WINDOW_S
            if expected < needed:
                return ('%s: queue %s is predicted to receive %.4f records/s, %.1f records in the %s progress window; %.0f '
                        '(%.0f x %.0f model margin) are needed to demonstrate progress' % (
                            KAFKA_QUALIFICATION_REFUSAL, q, rate, expected, _go_duration(KAFKA_PROGRESS_WINDOW_S), needed,
                            KAFKA_MIN_EXPECTED_PROGRESS_RECORDS, KAFKA_PROGRESS_MODEL_MARGIN))
        else:
            window = (REDIS_QUALIFICATION_SAMPLES - 1) * REDIS_QUALIFICATION_POLL_S
            expected = rate * window + REDIS_QUALIFICATION_SAMPLES * ingresses * mult
            if expected < REDIS_MIN_EXPECTED_PROGRESS_RECORDS:
                return ('Redis Streams traffic qualification would likely see no progress: queue %s is predicted to receive '
                        '%.4f records/s, %.2f records in its %d s sample window with %d probes (at least %.1f needed)' % (
                            q, rate, expected, window, REDIS_QUALIFICATION_SAMPLES * ingresses, REDIS_MIN_EXPECTED_PROGRESS_RECORDS))
    return None


def episode_http_seconds(scenario='E2'):
    """Seconds of executed traffic one episode of `scenario` carries (the calibrated margin plus its timeline growth; an
    unlisted scenario takes the longest timeline, so the projection never under-counts)."""
    t = EPISODE_TIMELINE_S.get(scenario, max(EPISODE_TIMELINE_S.values()))
    return CALIBRATED_HTTP_SECONDS + t - CALIBRATION_TIMELINE_S


def traffic_projection(rec, rps, scenario='E2'):
    """Projected guard-visible load of one episode of this world at the executed front-door rate (None: no model). The peak
    is a rate (independent of the window); the cumulative HTTP and the trace spans grow with the scenario's timeline."""
    a = rec.get('amplification') or {}
    if a.get('error') or not isinstance(a.get('http_per_request'), (int, float)):
        return None
    internal = rps * a['http_per_request']
    cumulative = internal * episode_http_seconds(scenario)
    return {'internal_peak_rps': round(internal * INTERNAL_PEAK_FACTOR, 2), 'cumulative_http': round(cumulative),
            'trace_spans': round(cumulative * SPANS_PER_HTTP)}


def _queue_bound(rec, svc, rps, ceiling):
    """None when every queue consumed by svc stays bounded with its consumption fully stopped for the fault window, else
    the reason: backlog lambda x FAULT_WINDOW_S <= TRAFFIC_SHARE x the guard queue ceiling, and it drains within
    RECOVERY_GRACE_S at the consumer's spare rate (1000 / service_ms - lambda)."""
    for q, v in sorted(((rec.get('amplification') or {}).get('queues') or {}).items()):
        if v.get('consumer') != svc:
            continue
        lam = rps * float(v.get('records_per_request') or 0)
        mu = 1000.0 / float(v['service_ms']) if v.get('service_ms') else 0.0
        backlog = lam * FAULT_WINDOW_S
        if backlog > ceiling * TRAFFIC_SHARE:
            return 'its queue %s could hold %.0f records if consumption stopped (limit %.0f of the %.0f guard ceiling)' % (
                q, backlog, ceiling * TRAFFIC_SHARE, ceiling)
        if backlog and (mu <= lam or backlog / (mu - lam) > RECOVERY_GRACE_S):
            return 'its queue %s would not drain within the %d s recovery grace (%.0f records at %.2f/s spare)' % (
                q, RECOVERY_GRACE_S, backlog, max(0.0, mu - lam))
    return None


def _fact_problem(family, f, rec, rps, scale, lim):
    """None when this target fact satisfies the family's safety and observability rule, else the reason."""
    spec = FAMILIES[family]
    lp = spec.get('latency_param')
    if lp:
        lat, worst, tmo = spec['params'][lp], float(f.get('worst_call_latency_ms') or 0), int(f.get('min_caller_timeout_ms') or 0)
        if not tmo or lat + worst >= tmo:
            return '%s %s: %d ms + worst healthy call %.0f ms is not below its callers\' %d ms timeout' % (
                f['service'], f.get('slot') or '', lat, worst, tmo)
    if family in ('F07', 'F08'):
        q = (((rec.get('amplification') or {}).get('slot_queues') or {}).get(f['service']) or {}).get(f.get('slot') or '')
        v = ((rec.get('amplification') or {}).get('queues') or {}).get(q or '') or {}
        msgs = rps * float(v.get('records_per_request') or 0) * EFFECT_WINDOW_S
        if not q:
            return '%s %s: no world queue is bound to the slot' % (f['service'], f.get('slot'))
        if msgs < MIN_TARGET_OPS:
            return '%s %s: only %.0f messages on %s in the fault window (an effect needs %d)' % (f['service'], f['slot'], msgs, q, MIN_TARGET_OPS)
    else:
        ops = float(f.get('expected_rps') or 0) * scale * EFFECT_WINDOW_S
        if ops < MIN_TARGET_OPS:
            return '%s: only %.0f requests in the fault window at the executed rate (an effect needs %d)' % (f['service'], ops, MIN_TARGET_OPS)
        target_rps = float(f.get('expected_rps') or 0) * scale
        if target_rps < MIN_TARGET_RPS:
            return ('%s: carries %.3f rps at the executed rate, %s: the recovery evaluator needs %.2f rps (5 requests per '
                    '15 s bucket)' % (f['service'], target_rps, FLOOR_REASON, MIN_TARGET_RPS))
    if family == 'F02':
        # the executor's gate (B x A x stress < internal ceiling) evaluated on the predicted baseline with the rule's
        # raise-only floors: a world that cannot pass it even at the floor is never offered
        a, st = f02_screen.A_FLOOR, f02_screen.STRESS
        b = rps * float((rec.get('amplification') or {}).get('http_per_request') or 0)
        cap = float(lim.get('guard.ceilings.internal', 300))
        if b * a * st >= cap:
            return 'F02 L2 at the floor: baseline %.1f rps x A %.2f x stress %.2f = %.1f >= %.0f rps' % (b, a, st, b * a * st, cap)
    if family == 'F04':
        _, probs = f04_bounded_lock.derive(f, rec, rps, scale)
        if probs:
            return '%s: %s' % (f['service'], '; '.join(probs))
    why = _queue_bound(rec, f['service'], rps, float(lim.get('guard.ceilings.queue', 500)))
    if why and family not in ('F01', 'F03'):
        return '%s: %s' % (f['service'], why)
    return None


def f04_postgres_binding_problem(rec):
    """None when the world has exactly one PostgreSQL datastore, else why F04 is refused. The connector's
    terminate_db_connections (HIGH) runs only on the world's one PostgreSQL: local_env.world_rbac binds none when the world
    runs several PostgreSQL pods (several_postgres='no_exec') and the Engine then BLOCKs WORLD_POSTGRES_BOUND
    (connector/engine.py _assess_postgres). worldgen renders one pod per postgres datastore (replicas: 1), so the
    record's datastores are the pods the connector would see. Live 2026-12-10 ep-0290455574d5708c11b4: two of them, an
    owner-approved HIGH action blocked."""
    pg = sorted(d.get('name') or '?' for d in (rec.get('amplification') or {}).get('datastores') or [] if d.get('kind') == 'postgres')
    if len(pg) == 1:
        return None
    return ('it has %d PostgreSQL datastores (%s), not exactly one PostgreSQL the connector can bind: its '
            'terminate_db_connections would be blocked (WORLD_POSTGRES_BOUND)' % (len(pg), ', '.join(pg) or 'none'))


def traffic_share(family):
    """Projected-load budget share: 2/3 for live-verified families, UNVERIFIED_TRAFFIC_SHARE for the rest (uncertainty)."""
    return TRAFFIC_SHARE if family in LIVE_VERIFIED_FAMILIES else UNVERIFIED_TRAFFIC_SHARE


def judge_candidate(family, rec, policy, store_root, host, f02_route=None, deploy=DEPLOY_LOAD_PROFILE, scenario=None):
    """(ok, reason, choice): one candidate world under the published rule; reasons are for a human. F02 runs as the
    ordinary E2 behind the executor's pre-injection gate (rules/f02_screen.py; f02_route is accepted and ignored). deploy:
    the traffic the episode deploys its world with (a family's E2 and a COMPOUND-LP compound member: the load profile; a
    bare-E4 compound member: steady), which the deploy's queue qualification is predicted at (queue_progress_problem).
    scenario: the executor token of the compound this family is a member of (None: a single-fault episode); it selects the
    front door the member is judged at (front_door_rps)."""
    spec = FAMILIES[family]
    lim = safety_policy.effective_limits(policy)['limits']
    if rec.get('error'):
        return False, 'the world could not be generated (%s)' % rec['error'][:120], None
    lp = rec.get('load_profile') or {}
    if lp.get('eligibility') != 'ELIGIBLE':
        return False, 'its healthy load profile is not eligible (%s)' % (lp.get('ineligible_reason') or lp.get('eligibility')), None
    if rec.get('static_admission_error'):
        return False, 'the executor would refuse to deploy it (%s)' % rec['static_admission_error'][:140], None
    why = queue_progress_problem(rec, deploy)
    if why:
        return False, 'the deploy\'s traffic qualification would refuse it (%s)' % why, None
    facts =[f for f in rec.get('target_facts') or [] if f.get('fault_family') == spec['fact']]
    if not facts:
        return False, 'it has no %s target for %s' % (spec['fact'].lower().replace('_', ' '), family), None
    if family == 'F04':
        why = f04_postgres_binding_problem(rec)
        if why:
            return False, why, None
    ceiling = float(lim.get('guard.ceilings.ingress', 3.0))
    rps, why = front_door_rps(rec, scenario, load_profile=drives_load_profile(family, scenario))
    if rps is None:
        return False, 'its executed front-door rate is unknown (%s)' % why, None
    if rps > ceiling * INGRESS_SHARE:
        return False, 'its front door would carry %.2f rps (%s), too close to the %.1f rps guard ceiling (limit %.2f)' % (
            rps, why, ceiling, ceiling * INGRESS_SHARE), None
    proj = traffic_projection(rec, rps)
    if proj is None:
        return False, 'its request amplification is unknown (the planner reported none)', None
    for k, key, label in (('internal_peak_rps', 'guard.ceilings.internal', 'internal HTTP peak %.1f rps'),
                          ('cumulative_http', 'guard.ceilings.cumulative', 'cumulative HTTP %.0f requests'),
                          ('trace_spans', 'guard.ceilings.trace', 'trace volume %.0f spans')):
        c = float(lim.get(key) or 0)
        share = traffic_share(family)
        if not c or proj[k] > c * share:
            return False, 'its projected %s exceeds %.0f%% of the guard ceiling %.0f' % (label % proj[k], share * 100, c), None
    lp_rps = (lp.get('target_milli_rps') or 0) / 1000.0
    scale = (rps / lp_rps) if lp_rps else 0.0   # facts' expected_rps are at the load-profile rate
    problems, f = [], None
    for cand in facts:
        p = _fact_problem(family, cand, rec, rps, scale, lim)
        if not p:
            f = cand
            break
        problems.append(p)
    if f is None:
        problems.sort(key=lambda w: FLOOR_REASON not in w)    # a target held only by the floor first: it can be lifted
        return False, 'no %s target passes the family rule (%s)' % (family, '; '.join(problems[:3])), None
    services = (rec.get('composition') or {}).get('services') or 0
    # select with a margin so the chosen world still fits when the preflight re-probes the host minutes later
    margin_host = dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB)
    sa = rec.get('static_admission') or {}
    cap = hc.admit(services, policy, store_root, host=margin_host, requested_memory_mib=sa.get('requested_memory_mib'),
                   requested_cpu_milli=sa.get('requested_cpu_milli'))
    if cap['status'] != hc.VERIFIED:
        return False, 'it does not fit this host (%d services): %s' % (services, cap['reason']), None
    topic = None
    if spec.get('topic'):
        topic = (((rec.get('amplification') or {}).get('slot_queues') or {}).get(f['service']) or {}).get(f.get('slot'))
    return True, 'eligible: %d services, front door %.2f rps, target %s%s, projected %.1f GiB, %.0f HTTP / %.0f spans' % (
        services, rps, f['service'], (' slot ' + f['slot']) if f.get('slot') else '', cap['world_projected_gib'],
        proj['cumulative_http'], proj['trace_spans']), {
        'fact': f, 'actuator': spec['actuator'], 'provider_kind': spec['kind'], 'params': dict(spec['params']), 'services': services,
        'front_door_rps': rps, 'capacity': cap, 'traffic': proj, 'topic': topic,
        'world_overrides': (f04_bounded_lock.derive(f, rec, rps, scale)[0]['world_overrides'] if family == 'F04' else None),
        'executor_contract': f02_screen.projection(rps) if family == 'F02' else None}


def f06_problems(store_root, runtime_image=None, revision=None, nodes=None, nodes_required=False, cluster_uid=None):
    """(binding or None, problems): the DEF-010 bad-image records f06_image_verify.py wrote after `odys up` / `odys run`
    built the bad image and loaded it on every node (local_env.prepare_f06). Every value is re-checked: PASS verdicts, the recipe file's current sha256, the variant, the
    source revision and good image of this release, and every lab node holding both images. An executable admission
    passes nodes_required=True: without the lab's node names and kube-system UID there is nothing to check NODES-VERIFY
    against, so F06 is refused; the records-only precondition (catalogue, preview) keeps the default."""
    p = []
    d = os.path.join(store_root or '', F06_DIR)
    try:
        iv_raw = open(os.path.join(d, 'IMAGE-VERIFY.json'), 'rb').read()
        iv, nv = json.loads(iv_raw), common.read_json(os.path.join(d, 'NODES-VERIFY.json'))
    except (OSError, ValueError) as e:
        p = ['no verified bad-deploy image on this cluster (%s): `odys run F06` builds it from '
             'arena/Dockerfile.bad-deploy, loads it on every node and records IMAGE-VERIFY/NODES-VERIFY under %s'
             % (e.__class__.__name__, d)]
        # the lab identity is judged even without records: a build cannot replace it (f06_image_pending)
        return None, p + ([F06_NO_NODE_IDENTITY] if nodes_required and not nodes else []) + \
            ([F06_NO_CLUSTER_UID] if nodes_required and not cluster_uid else [])
    import hashlib
    if iv.get('verdict') != 'PASS' or nv.get('verdict') != 'PASS':
        p.append('IMAGE-VERIFY %s / NODES-VERIFY %s (both must PASS)' % (iv.get('verdict'), nv.get('verdict')))
    if nv.get('image_verify_sha256') != hashlib.sha256(iv_raw).hexdigest():
        p.append('NODES-VERIFY was made from another IMAGE-VERIFY')
    if iv.get('recipe_sha256') != common.sha256_file(F06_RECIPE):
        p.append('the recipe sha256 %s is not the current arena/Dockerfile.bad-deploy' % str(iv.get('recipe_sha256'))[:12])
    if iv.get('variant') != F06_VARIANT:
        p.append('variant %r is not %s' % (iv.get('variant'), F06_VARIANT))
    if revision and iv.get('source_revision') != revision:
        p.append('source revision %s is not the release revision %s' % (iv.get('source_revision'), revision))
    if runtime_image and iv.get('good_image') != runtime_image:
        p.append('good image %s is not the pinned runtime image %s' % (iv.get('good_image'), runtime_image))
    if nodes_required and not nodes:
        p.append(F06_NO_NODE_IDENTITY)
    elif nodes and sorted(nv.get('nodes') or {}) != sorted(nodes):
        p.append('NODES-VERIFY covers %s, the lab nodes are %s' % (sorted(nv.get('nodes') or {}), sorted(nodes)))
    # node names repeat across clusters (kind names them after the cluster): the record binds the cluster it was made on, and
    # an executable admission without the lab's kube-system UID (absent or unreadable) is refused, never a names-only check
    if nodes_required and not cluster_uid:
        p.append(F06_NO_CLUSTER_UID)
    elif cluster_uid and nv.get('cluster_uid') != cluster_uid:
        p.append('NODES-VERIFY was made on the cluster with kube-system uid %s, this lab is %s' % (nv.get('cluster_uid'), cluster_uid))
    if p:
        return None, p
    bad = iv['bad_image']
    return {'bad_image': bad, 'bad_digest': bad.split('@', 1)[1], 'good_image': iv['good_image'], 'variant': iv['variant'],
            'recipe_sha256': iv['recipe_sha256'], 'source_revision': iv['source_revision']}, []


def f02_route(store_root=None):
    """F02 always runs as the ordinary E2 behind the executor's pre-injection gate (rules/f02_screen.py)."""
    return 'A'


def f02_gate(store_root, cluster_uid, build_id=None):
    """The pre-injection gate document the next F02 / DC-1 v2 episode of this build on this cluster carries. Refused without
    a store: A is read from <store>/f02-screen, never from a directory relative to the working directory."""
    if not store_root:
        raise PlannerRefused('the F02 pre-injection gate needs the operator store (its f02-screen amplification cache)')
    if build_id is None:
        build_id = (installed_build() or {}).get('build_id') or 'unbuilt'
    return f02_screen.gate(store_root, build_id, cluster_uid or 'unknown')


def is_control(family):
    """Whether the scenario code is a healthy control (CONTROLS)."""
    return family in CONTROLS


def control_spec(family, choice):
    """The spec's control block of a control selection (spec.control_problems)."""
    c = CONTROLS[family]
    kind = c['control']
    return {'code': family, 'id': c['id'], 'executor_scenario': c['scenario'], 'kind': kind,
            'service': choice.get('service') if kind == 'HARMLESS_ROLLOUT' else None,
            'offset_s': CONTROL_OFFSET_S if kind != 'NONE' else 0,
            'duration_s': CONTROL_SURGE_S if kind == 'TRAFFIC_SURGE' else 0,
            'multiplier': CONTROL_SURGE_MULTIPLIER if kind == 'TRAFFIC_SURGE' else 1}


def floor_lift(judge_once, rec, seed, block, regen):
    """(ok, why, choice, rec): judge_once(rec, block); when it refuses only because a fault target is below MIN_TARGET_RPS,
    regenerate the seed at each higher LOAD_PROFILE_TIERS tier (regen(block, seed)) and judge that world under every rule
    again. The first tier that passes is selected (choice['load_profile']); a tier that fails for any other reason (a guard
    ceiling, host admission, the load evidence or queue rules) refuses with that reason; a target still below the floor at
    the highest tier refuses."""
    ok, why, choice, out = judge_once(rec, block)
    if ok or FLOOR_REASON not in (why or ''):
        return ok, why, choice, out
    cur = block.get('load_profile') or LOAD_PROFILE_TIERS[0]
    higher = LOAD_PROFILE_TIERS[LOAD_PROFILE_TIERS.index(cur) + 1:] if cur in LOAD_PROFILE_TIERS else ()
    last = why
    for tier in higher:
        b2 = dict(block, load_profile=tier)
        r2 = regen(b2, seed)
        ok2, why2, ch2, out2 = judge_once(r2, b2)
        if ok2:
            return True, 'lifted %s -> %s (a target was %s at %s): %s' % (cur, tier, FLOOR_REASON, cur, why2), \
                dict(ch2, load_profile=tier), out2
        last = '%s: %s' % (tier, why2)
        if FLOOR_REASON not in (why2 or ''):
            break
    return False, 'a target is %s at %s and the lifted plan is refused (%s)' % (FLOOR_REASON, cur, last), None, out


def judge_control(family, rec, policy, store_root, host):
    """(ok, reason, choice): one candidate world for a healthy control, under the family rule's steps that do not need a
    fault: 1 the world generates and its load profile is ELIGIBLE, 2 the executor's static deploy admission and the
    deploy's queue progress, 4 the front door the executor drives -- the world's own load-profile plan at its peak, and for
    the traffic surge CONTROL_SURGE_MULTIPLIER x that peak -- is at most INGRESS_SHARE of the guard ingress ceiling (the
    kept ceilings are never raised), 5 the projected internal peak, cumulative HTTP and trace spans (at that front door)
    stay within the unverified share of the guard ceilings, the harmless rollout has a world entry service to roll, and
    7 the host admits the world. There is no target fact and no family rule: nothing is injected."""
    kind = CONTROLS[family]['control']
    lim = safety_policy.effective_limits(policy)['limits']
    if rec.get('error'):
        return False, 'the world could not be generated (%s)' % rec['error'][:120], None
    lp = rec.get('load_profile') or {}
    if lp.get('eligibility') != 'ELIGIBLE':
        return False, 'its healthy load profile is not eligible (%s)' % (lp.get('ineligible_reason') or lp.get('eligibility')), None
    if rec.get('static_admission_error'):
        return False, 'the executor would refuse to deploy it (%s)' % rec['static_admission_error'][:140], None
    why = queue_progress_problem(rec, DEPLOY_LOAD_PROFILE)
    if why:
        return False, "the deploy's traffic qualification would refuse it (%s)" % why, None
    lt = rec.get('load_profile_traffic') or {}
    if lt.get('error') or not lt.get('effective_milli_rps'):
        return False, 'its load-profile plan is unknown (%s)' % (lt.get('error') or 'the planner reported none'), None
    plan_rps = lt['effective_milli_rps'] / 1000.0
    mult = CONTROL_SURGE_MULTIPLIER if kind == 'TRAFFIC_SURGE' else 1
    rps = plan_rps * mult
    ceiling = float(lim.get('guard.ceilings.ingress', 3.0))
    if rps > ceiling * INGRESS_SHARE:
        return False, ('its front door would carry %.2f rps (%s plan peak %.3f rps x %d), too close to the %.1f rps guard '
                       'ceiling (limit %.2f)' % (rps, lt.get('kind'), plan_rps, mult, ceiling, ceiling * INGRESS_SHARE)), None
    proj = traffic_projection(rec, rps)
    if proj is None:
        return False, 'its request amplification is unknown (the planner reported none)', None
    share = traffic_share(family)
    for k, key, label in (('internal_peak_rps', 'guard.ceilings.internal', 'internal HTTP peak %.1f rps'),
                          ('cumulative_http', 'guard.ceilings.cumulative', 'cumulative HTTP %.0f requests'),
                          ('trace_spans', 'guard.ceilings.trace', 'trace volume %.0f spans')):
        c = float(lim.get(key) or 0)
        if not c or proj[k] > c * share:
            return False, 'its projected %s exceeds %.0f%% of the guard ceiling %.0f' % (label % proj[k], share * 100, c), None
    service = None
    if kind == 'HARMLESS_ROLLOUT':
        entries = (rec.get('composition') or {}).get('entry_services') or []
        if not entries or not re.match(r'^svc-[0-9]{3}$', str(entries[0])):
            return False, 'it has no entry service to roll out (%r)' % (entries,), None
        service = entries[0]
    services = (rec.get('composition') or {}).get('services') or 0
    margin_host = dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB)
    sa = rec.get('static_admission') or {}
    cap = hc.admit(services, policy, store_root, host=margin_host, requested_memory_mib=sa.get('requested_memory_mib'),
                   requested_cpu_milli=sa.get('requested_cpu_milli'))
    if cap['status'] != hc.VERIFIED:
        return False, 'it does not fit this host (%d services): %s' % (services, cap['reason']), None
    what = {'NONE': 'no action', 'HARMLESS_ROLLOUT': 'harmless rollout of %s' % service,
            'TRAFFIC_SURGE': 'front door %.2f -> %.2f rps for %d s' % (plan_rps, rps, CONTROL_SURGE_S)}[kind]
    return True, 'eligible: %d services, front door %.2f rps (plan %.3f rps), %s, projected %.1f GiB, %.0f HTTP / %.0f spans' % (
        services, rps, plan_rps, what, cap['world_projected_gib'], proj['cumulative_http'], proj['trace_spans']), {
        'control': kind, 'service': service, 'fact': {'service': service or '', 'slot': ''}, 'actuator': None,
        'provider_kind': None, 'params': {}, 'services': services, 'front_door_rps': rps, 'plan_front_door_rps': plan_rps,
        'surge_multiplier': mult, 'capacity': cap, 'traffic': proj, 'topic': None, 'world_overrides': None,
        'executor_contract': None}


def offer_problem(family, store_root=None, lab_identity=None, _member=False, bad_image_pending=False):
    """None when the scenario is offered, else the precise refusal. Only a scenario's own safety or contract rule refuses
    it: a compound contract hold, F06 without its verified bad image on every node. Members of a compound are judged by
    their own rules (_member). bad_image_pending (a plan, `odys run --plan`): F06 problems that the executed run's image
    build removes (f06_image_pending) are not a refusal; a missing node or cluster identity still is."""
    if family in OFFERED_CONTROLS:
        return None          # a healthy control injects nothing: no contract hold or image applies
    if not _member and family not in OFFERED:
        if family in COMPOUNDS or family in FAMILIES:
            return '%s is not offered (superseded; offered: %s)' % (family, ', '.join(OFFERED))
        return 'unknown scenario %r (offered: %s)' % (family, ', '.join(OFFERED))
    if family in COMPOUNDS:
        if COMPOUNDS[family].get('contract_hold'):
            return '%s %s is held: %s' % (family, COMPOUNDS[family]['id'], COMPOUNDS[family]['contract_hold'])
        why = [m + ': ' + w for m in COMPOUNDS[family]['members']
               for w in [offer_problem(m, store_root, lab_identity, _member=True, bad_image_pending=bad_image_pending)] if w]
        return ('%s %s needs every member offered: %s' % (family, COMPOUNDS[family]['id'], '; '.join(why))) if why else None
    if family not in FAMILIES:
        return 'unknown family %r (offered: %s)' % (family, ', '.join(OFFERED))
    spec = FAMILIES[family]
    if spec.get('needs_bad_image'):
        ident = dict(lab_identity or {})
        if lab_identity is not None:
            ident['nodes'] = ident.get('nodes')     # a live identity without node names is a missing identity, never a skip
        _, fp = f06_problems(store_root, nodes_required=lab_identity is not None, **ident)
        if fp and not (bad_image_pending and f06_image_pending(fp)):
            return 'F06 bad deploy (DEF-010): %s' % '; '.join(fp)
    return None


# ---------------------------------------------------------------- a pinned world (`odys run S --world CAMPAIGN_ID:KEY`)
# The owner may name one world for one single-fault episode (a demonstration world found by a dry run): a key of a family
# seed stream. Its seed is that stream's own derivation (campaign.entry_seed), never a number typed in; a seed any record
# ever consumed is refused (seeds are never reused); the world is generated with this run's block and judged under the
# whole rule, the target floor's lift included; a refused pin refuses the run and never falls back to another world. The
# stream is not advanced or reserved (the key belongs to another cluster's campaign); the runner GO consumes the seed in the
# ledger, under the same seed lock and checks as every seed (record_go_consumption: "a plan made outside the stream").
PIN_RE = re.compile(r'(odys-factory/[0-9a-f]{8}/[A-Z][A-Z0-9-]{1,15}):([a-z][a-z0-9-]{1,15}\.[1-9][0-9]{0,6})')


def parse_pin(text):
    """{'campaign_id', 'key'} of CAMPAIGN_ID:KEY (odys-factory/41fff1b3/F09:f09.10), else PlannerRefused."""
    m = PIN_RE.fullmatch(text or '')
    if not m:
        raise PlannerRefused('--world %r is not CAMPAIGN_ID:KEY (for example odys-factory/41fff1b3/F09:f09.10)' % (text,))
    return {'campaign_id': m.group(1), 'key': m.group(2)}


def _select_pinned(family, pin, judge, planner_fn, exe, block, workdir, store_root, host, route, held):
    cid, key = pin['campaign_id'], pin['key']
    kf = key_family(family, route)
    if cid.rsplit('/', 1)[1] != kf or key.split('.')[0] != kf.lower():
        raise PlannerRefused('--world %s:%s is not a %s world (its campaign family and key must be %s)' % (cid, key, family, kf))
    seed = cm.entry_seed(cid, key)
    with seed_lock(store_root):
        if seed in consumed_seeds(store_root):
            raise PlannerRefused('--world %s:%s: its seed %d was already consumed; a seed is never reused' % (cid, key, seed))
    rec = planner_fn(exe, block, [seed], workdir).get(seed, {'error': 'no planner output'})
    ok, why, choice, rec = judge(rec, seed, None)
    if not ok:
        raise PlannerRefused('--world %s:%s (seed %d) is refused by the rule, and no other world is taken: %s' % (cid, key, seed, why))
    return {'schema': SCHEMA, 'rule': SELECTION_RULE, 'family': family, 'campaign_id': cid, 'key': key, 'seed': seed,
            'world_bundle_sha256': rec['world_bundle_sha256'], 'service_count': choice['services'], 'choice': choice,
            'explanation': why, 'rejected': [], 'rejected_total': 0, 'host': host, 'preview_only': bool(held), 'held_by': held,
            'stream': {'version': STREAM_VERSION, 'persisted': False, 'pinned': True},
            'pinned': {'campaign_id': cid, 'key': key, 'by': 'odys run --world'}, **scenario_identity(family, route)}


def select(family, exe, block, policy, store_root, cluster_uid, workdir, host=None, n=CANDIDATES,
           planner_fn=run_planner, preview=False, lab_identity=None, reserve=None, max_batches=None, bad_image_pending=False,
           pin=None):
    """The published rule for one family or compound, over the family's seed stream. preview=True evaluates a refused family
    read-only (readiness): the selection is marked preview_only with the refusal it is held by, write_inputs never accepts it,
    and only one batch is judged. reserve=<holder> (the one-command path) persists the stream: every judgment is recorded,
    the cursor advances, and the selected key is RESERVED for the holder before any input is written. Without it the stream
    is read, never written (offline tools on a read-only store). bad_image_pending: a plan (offer_problem)."""
    why = offer_problem(family, store_root, lab_identity, bad_image_pending=bad_image_pending)
    if why and not preview:
        raise PlannerRefused(why)
    if not preview and lab_identity is None and any(FAMILIES.get(m, {}).get('needs_bad_image') for m in
                                                    (COMPOUNDS[family]['members'] if family in COMPOUNDS else (family,))):
        # an executable selection of F06 (or a compound with it) is judged against the lab's nodes and kube-system UID;
        # without a lab identity offer_problem judged the records only (the preview rule), so it is refused here
        raise PlannerRefused('%s: %s' % (family, F06_NO_NODE_IDENTITY))
    persist = bool(reserve) and not preview
    mb = 1 if preview else (max_batches or MAX_BATCHES)
    if pin and (family in COMPOUNDS or family in CONTROLS):
        raise PlannerRefused('--world pins the world of a single-fault scenario; %s is a %s' % (
            family, 'compound' if family in COMPOUNDS else 'healthy control'))
    if family in COMPOUNDS:
        sel = select_compound(family, exe, block, policy, store_root, cluster_uid, workdir, host, n, planner_fn,
                              reserve=reserve if persist else None, max_batches=mb)
        return dict(sel, preview_only=bool(why), held_by=why)
    host = host or hc.probe()
    route = f02_route(store_root) if family == 'F02' else None
    cid = campaign_id(cluster_uid, key_family(family, route))

    def judge(rec, seed, r):
        if family in CONTROLS:
            return judge_control(family, rec, policy, store_root, host) + (rec,)
        return floor_lift(lambda rc, blk: judge_once(rc, seed, blk), rec, seed, block,
                          lambda blk, sd: planner_fn(exe, blk, [sd], workdir).get(sd, {'error': 'no planner output'}))

    def judge_once(rec, seed, block):
        ok, why2, choice = judge_candidate(family, rec, policy, store_root, host, f02_route=route)
        if ok and choice.get('world_overrides'):
            # F04: the world lock_timeout is a generation input; regenerate with it and re-judge the overridden world
            ob = dict(block, world_overrides=choice['world_overrides'])
            r2 = planner_fn(exe, ob, [seed], workdir).get(seed, {'error': 'no planner output'})
            ok2, why3, ch2 = judge_candidate(family, r2, policy, store_root, host)
            # the regenerated world must realize the emitted edge policy, and re-derive the same overrides (idempotent)
            unreal = f04_bounded_lock.realized(r2, choice['world_overrides']) if ok2 else []
            if ok2 and not unreal and ch2.get('world_overrides') != choice['world_overrides']:
                unreal = ['its re-derived overrides differ from the ones it was generated with']
            if not ok2 or ch2['fact']['service'] != choice['fact']['service'] or unreal:
                return False, 'with its lock_timeout override the world no longer qualifies (%s)' % (
                    why3 if not ok2 else ('; '.join(unreal) if unreal else 'target moved')), None, rec
            return True, why3, dict(ch2, world_overrides=choice['world_overrides']), r2
        return ok, why2, choice, rec
    if pin:
        return _select_pinned(family, pin, judge, planner_fn, exe, block, workdir, store_root, host, route, why)
    regimes = [{'regime': rg, 'start': st, 'ceiling': ce, 'block': block, 'wd': workdir}
               for rg, st, ce in _ceilings([(block.get('regime'), 1)])]
    rejected, basis = [], stream_basis(block, policy)
    with _select_lock(store_root, cid, persist):
        r, idx, key, seed, rec, why2, choice = _stream_pick(family, cid, regimes, judge, planner_fn, exe, store_root, n, persist,
                                                            reserve, basis, mb, rejected)
        if r is None:
            biggest = hc.max_services(policy, store_root, host=dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB))
            _stream_refusal(family, regimes, store_root, persist, basis, rejected,
                            extra=' on this host (it admits at most %d services now)' % biggest)
    return {'schema': SCHEMA, 'rule': SELECTION_RULE, 'family': family, 'campaign_id': cid, 'key': key, 'seed': seed,
            'world_bundle_sha256': rec['world_bundle_sha256'], 'service_count': choice['services'], 'choice': choice,
            'explanation': why2, 'rejected': rejected[:REJECTED_KEEP], 'rejected_total': len(rejected), 'host': host,
            'preview_only': bool(why), 'held_by': why, 'stream': _stream_record(r, idx, persist, reserve, basis),
            **scenario_identity(family, route)}


def _stream_record(r, idx, persist, holder, basis):
    """selection['stream']: where the selected key sits in its stream (and whether the stream recorded it)."""
    res = r['state']['reserved'].get(str(idx)) or {}
    return {'version': STREAM_VERSION, 'stream_id': r['sid'], 'regime': r['regime'], 'index': idx, 'persisted': persist,
            'holder': holder if persist else None, 'next_index_before': r['before'], 'next_index_after': r['state']['next_index'],
            'ceiling': r['ceiling'], 'head': r['state']['head'], 'basis': basis,
            'world_identity': res.get('world_identity'), 'experiment_identity': res.get('experiment_identity')}


# ---------------------------------------------------------------- compounds
def _reach(rec):
    """service -> every service it can affect: runtime sync calls (incl. front-door routes) and queue producer -> consumer."""
    a = rec.get('amplification') or {}
    adj = {}
    for c in a.get('calls') or []:
        adj.setdefault(c['caller'], set()).add(c['target'])
    for q in a.get('queue_links') or []:
        adj.setdefault(q['producer'], set()).add(q['consumer'])
    out = {}
    for src in set(adj) | {t for v in adj.values() for t in v}:
        seen, todo = set(), [src]
        while todo:
            for t in adj.get(todo.pop(), ()):
                if t not in seen:
                    seen.add(t)
                    todo.append(t)
        out[src] = seen
    return out, adj


def _closure(rec, svc):
    """Every node a fault on svc can reach, as the executor's independence proof builds it (episodeharness/independence.go
    newDependencyGraph + reach): sync calls (incl. routes), the datastores a service uses, and queues (producer -> queue ->
    consumer). Nodes are 'service:<s>', 'datastore:<d>', 'queue:<q>'."""
    a = rec.get('amplification') or {}
    g = {}
    for c in a.get('calls') or []:
        g.setdefault('service:' + c['caller'], set()).add('service:' + c['target'])
    for d in a.get('datastores') or []:
        for s in d.get('services') or []:
            g.setdefault('service:' + s, set()).add('datastore:' + d['name'])
    for q in a.get('queue_links') or []:
        g.setdefault('service:' + q['producer'], set()).add('queue:' + q['queue'])
        g.setdefault('queue:' + q['queue'], set()).add('service:' + q['consumer'])
    seen, todo = set(), ['service:' + svc]
    while todo:
        n = todo.pop()
        if n not in seen:
            seen.add(n)
            todo.extend(g.get(n, ()))
    return seen


# Cause families whose actuation STOPS a consumer's consumption of its slot's queue for the whole cause interval (F07: the
# Kafka fetch pause, partition -1 = the whole topic; F08 only delays each record, so its consumer keeps calling).
CONSUMPTION_STOPPING_CAUSES = ('F07',)


def _live_with_consumption_stopped(rec, consumer, queue):
    """The services that still receive traffic while `consumer` consumes nothing from `queue`: reachable from the traffic
    entries through runtime sync calls (incl. front-door routes) and queue producer -> consumer links, the stopped link
    excepted. None when the record has no call graph or no entry."""
    a = rec.get('amplification') or {}
    entries = list(a.get('traffic_entries') or [])
    if a.get('error') or not isinstance(a.get('calls'), list) or not entries:
        return None
    adj = {}
    for c in a['calls']:
        adj.setdefault(c['caller'], set()).add(c['target'])
    for q in a.get('queue_links') or []:
        if not (q['queue'] == queue and q['consumer'] == consumer):
            adj.setdefault(q['producer'], set()).add(q['consumer'])
    live, todo = set(), entries
    while todo:
        s = todo.pop()
        if s not in live:
            live.add(s)
            todo.extend(adj.get(s, ()))
    return live


def effect_observability_problem(compound, fa, fb, rec):
    """None when the F01 effect member of a causal chain can be observed while its cause is active, else why. The harness
    establishes a pod crash only from a failed in-world call to the crashed service (its callers' call slots and routes) in
    the outage of a few seconds before the replacement is Ready; a cause that stops the only traffic reaching every caller
    of the effect makes that impossible (QW-1v2 ep-a6883ba4197e73e4e148: F07 paused svc-018's consumption of queue-001,
    svc-018 is svc-024's only caller and is reached only through that queue; no call to svc-024 from 45 s before the crash
    to 4 min after it -> F-POD-CRASH NOT_OBSERVED, INVALID)."""
    c = COMPOUNDS[compound]
    if c['relationship'] != 'causal_chain' or c['members'][-1] != 'F01' or c['members'][0] not in CONSUMPTION_STOPPING_CAUSES:
        return None
    a, b = fa['service'], fb['service']
    queue = (((rec.get('amplification') or {}).get('slot_queues') or {}).get(a) or {}).get(fa.get('slot') or '')
    live = _live_with_consumption_stopped(rec, a, queue) if queue else None
    if live is None:
        return 'the traffic that reaches the effect %s while the cause stops %s\'s consumption is unknown' % (b, a)
    callers = sorted({x['caller'] for x in (rec.get('amplification') or {}).get('calls') or [] if x['target'] == b})
    if not any(s in live for s in callers):
        return ('with %s\'s consumption of %s stopped by the cause, no in-world caller of the effect %s (%s) receives traffic: '
                'the crash could never be observed' % (a, queue, b, ', '.join(callers) or 'none'))
    return None


def relation_problem(compound, fa, fb, rec):
    """None when the two member targets satisfy the compound's contract, else why. independent (E3): distinct services, neither
    a traffic entry, and neither can reach the other through the runtime call graph or a queue (structural independence;
    stronger than the executor's distinct-services check). causal_chain (E4): the effect is the cause's service or a direct
    callee of it (the executor's own rule)."""
    c = COMPOUNDS[compound]
    a, b = fa['service'], fb['service']
    reach, adj = _reach(rec)
    entries = set((rec.get('amplification') or {}).get('traffic_entries') or [])
    if c['relationship'] == 'independent':
        if a == b:
            return 'one service %s for both members' % a
        if a in entries or b in entries:
            return 'a traffic entry (%s) reaches every service, so it is never independent' % ', '.join(sorted({a, b} & entries))
        if b in reach.get(a, ()) or a in reach.get(b, ()):
            return '%s and %s are connected through the call graph or a queue' % (a, b)
        # the executor's proof (proveIndependent) needs DISJOINT reach closures, a shared datastore included
        # (IC-2 ep-5e0001325e5e5e5e5e5e: F-ERROR-RATE and F-POD-CRASH both reach datastore:ds-003 -> INVALID before injection)
        shared = sorted(_closure(rec, a) & _closure(rec, b))
        if shared:
            return '%s and %s both reach %s (the executor\'s independence proof needs disjoint dependency closures)' % (
                a, b, ', '.join(shared[:3]))
        return None
    if c.get('distinct') and (a in entries or b in entries):
        return ('a traffic entry (%s) as a member would mask the other member at the front door (attribution needs a clean '
                'entry)' % ', '.join(sorted({a, b} & entries)))
    if c.get('distinct') and a == b:
        return 'one service %s for cause and effect (this compound needs a distinct direct callee)' % a
    if a == b and c['members'][-1] == 'F01':
        # an F01 effect crashes the pods of its service: on the cause's own service it replaces the pod that carries the
        # cause's actuation, so the cause's effect turns UNVERIFIABLE (TARGET_REPLACED) and its removal is never recorded
        # (QW-1v2 ep-5e0000875e5e5e5e5e5e, 2026-11-12: INVALID_EPISODE, F07 and F01 both on svc-009)
        return ('one service %s for cause and an F01 effect: the crash would replace the pod that carries the cause\'s '
                'actuation (TARGET_REPLACED)' % a)
    if a != b and b not in adj.get(a, ()):
        return 'effect %s is neither the cause %s nor a direct callee of it' % (b, a)
    we = {(e['from'], e['to']) for e in (rec.get('amplification') or {}).get('world_edges') or []}
    if a != b and (a, b) not in we:
        # the executor's own E4 rule (factoryRelationProblems) reads WorldSpec.Edges: without the edge there it would refuse
        return 'effect %s is a runtime callee of %s but not a WorldSpec edge, which the executor\'s E4 check requires' % (b, a)
    return effect_observability_problem(compound, fa, fb, rec)


# ---------------------------------------------------------------- DC-1 v2: the release's failure-retry bound K, mirrored
# arena/internal/worldgen/failure_retry_bound.go at af2ad14 (release candidate Path A): constants and rules.
MAX_FAILURE_RETRY_BOUND = 1 << 20   # failure_retry_bound.go:50 MaxFailureRetryBound
MAX_RETRY_COUNT = 100               # internal/config/validate.go:14 config.MaxRetryCount (runtimeRetries, :77-83)
CONSUMER_REDELIVERIES = 1           # worldgen generator.go:1711-1714 buildServiceConfig OnError{Retry: 1}


class RetryBoundError(ValueError):
    pass


def _runtime_retries(n):
    """failure_retry_bound.go:77-83 runtimeRetries: a count outside [0, config.MaxRetryCount] runs once (0 retries)."""
    return n if isinstance(n, int) and not isinstance(n, bool) and 0 <= n <= MAX_RETRY_COUNT else 0


def failure_retry_bound(rec, *failing):
    """The release's DC-1 compound factor K = worldgen.FailureRetryBound(world, failing...) (failure_retry_bound.go:87-186 at
    af2ad14), computed from this planner record (factory-plan amplification: world_edges = WorldSpec.Edges, the route calls of
    the rendered configs, queue_links = WorldSpec.Queues, traffic_entries = Traffic.EntryServices). Same formula:
      callers   sync world edges (retries runtimeRetries(retry_count)) and front-door routes (0 retries)       :101-113
      queues    an async edge publishes to its queue; the queue's consumer redelivers CONSUMER_REDELIVERIES       :114-121
      best(s, sum) = max of: 1 + sum when s is a traffic entry or has neither callers nor consumed queues;
                     best(caller, sum + caller retries) over callers; over consumed queues seg = 1 + redeliveries + sum,
                     seg alone when the queue has no publisher, else seg x best(publisher, 0)                      :143-186
      K = max over the failing services of best(s, 0); a cycle, an unknown service, an unmodelled edge kind or K above
      MAX_FAILURE_RETRY_BOUND raises RetryBoundError (the release refuses the run).
    The record omits route calls of a front door with no executed traffic; such a door has no caller, so it contributes
    exactly 1 + sum, which the callee's other paths (or its own root term) already reach: the result is unchanged."""
    a = rec.get('amplification') or {}
    if a.get('error') or not isinstance(a.get('world_edges'), list):
        raise RetryBoundError('the planner record carries no world edges (%s)' % a.get('error'))
    if not failing:
        raise RetryBoundError('no failing service')
    callers, publishers, consumes = {}, {}, {}
    entry = set(a.get('traffic_entries') or [])
    known = set(a.get('http_multiplicity') or {}) | entry
    async_edges = []
    for e in a['world_edges']:
        known |= {e.get('from'), e.get('to')}
        if e.get('kind') == 'sync':
            callers.setdefault(e['to'], []).append((e['from'], _runtime_retries(e.get('retry_count'))))
        elif e.get('kind') == 'async':
            async_edges.append((e['from'], e['to']))
        else:
            raise RetryBoundError('edge %s -> %s kind %r is not modelled' % (e.get('from'), e.get('to'), e.get('kind')))
    for c in a.get('calls') or []:
        if c.get('route'):
            callers.setdefault(c['target'], []).append((c['caller'], 0))
    links = a.get('queue_links') or []
    if sorted((q.get('producer'), q.get('consumer')) for q in links) != sorted(async_edges):
        raise RetryBoundError('the async edges %s are not the queue links %s' % (sorted(async_edges), sorted(
            (q.get('producer'), q.get('consumer')) for q in links)))
    for q in links:
        known |= {q['producer'], q['consumer']}
        publishers.setdefault(q['queue'], []).append(q['producer'])
        consumes.setdefault(q['consumer'], []).append((q['queue'], _runtime_retries(CONSUMER_REDELIVERIES)))
    memo, on_path = {}, set()

    def best(s, total):
        if s in on_path:
            raise RetryBoundError('the call graph has a cycle through %r' % s)
        if (s, total) in memo:
            return memo[(s, total)]
        on_path.add(s)
        try:
            m = 1 + total if (s in entry or (not callers.get(s) and not consumes.get(s))) else 0
            for frm, r in callers.get(s, ()):
                m = max(m, best(frm, total + r))
            for q, red in consumes.get(s, ()):
                seg = 1 + red + total
                if not publishers.get(q):
                    m = max(m, seg)
                for p in publishers.get(q, ()):
                    v = best(p, 0)
                    if v > MAX_FAILURE_RETRY_BOUND // seg:
                        raise RetryBoundError('failure retry bound above %d' % MAX_FAILURE_RETRY_BOUND)
                    m = max(m, seg * v)
        finally:
            on_path.discard(s)
        if m > MAX_FAILURE_RETRY_BOUND:
            raise RetryBoundError('failure retry bound above %d' % MAX_FAILURE_RETRY_BOUND)
        memo[(s, total)] = m
        return m
    k = 0
    for s in sorted(failing):
        if s not in known:
            raise RetryBoundError('%r is not a service of the world' % s)
        k = max(k, best(s, 0))
    return k


def cache_bounded_http_per_request(amp, margin=DC1_CACHE_MISS_MARGIN):
    """HTTP executions per entry request with every cache-aside target's sync inflow raised by `margin` x its callers'
    executions (capped at all-miss): worldgen.RequestAmplification's forward multiplicity pass (entries 1/N, routes 1/N of the
    caller's HTTP, sync calls per caller EXECUTION = HTTP + consumed queue records, publishes per execution) mirrored over the
    planner record. A target is cached when its recorded sync inflow is below its callers' executions; its configured share is
    recorded inflow / callers' executions. margin 0 reproduces the record's http_multiplicity exactly (tested). Raises
    ValueError on a cyclic or malformed record (the caller refuses the pre-sign)."""
    m = amp.get('http_multiplicity') or {}
    entries = list(amp.get('traffic_entries') or [])
    if not m or not entries:
        raise ValueError('the planner record has no HTTP multiplicity or traffic entries')
    routes, sync, pubs, consumes, qcons = {}, {}, {}, {}, {}
    for c in amp.get('calls') or []:
        (routes if c['route'] else sync).setdefault(c['caller'], []).append(c['target'])
    for q in amp.get('queue_links') or []:
        pubs.setdefault(q['producer'], []).append(q['queue'])
        consumes.setdefault(q['consumer'], []).append(q['queue'])
        qcons[q['queue']] = q['consumer']
    names = sorted(set(m) | set(entries) | set(qcons.values()) | set(pubs) | {t for v in list(sync.values()) + list(routes.values()) for t in v})
    succ = {n: set(routes.get(n, [])) | set(sync.get(n, [])) | {qcons[q] for q in pubs.get(n, []) if q in qcons} for n in names}
    indeg = {n: 0 for n in names}
    for n in names:
        for t in succ[n]:
            indeg[t] += 1
    order, ready = [], sorted(n for n in names if indeg[n] == 0)
    while ready:
        n = ready.pop(0)
        order.append(n)
        for t in sorted(succ[n]):
            indeg[t] -= 1
            if indeg[t] == 0:
                ready.append(t)
                ready.sort()
    if len(order) != len(names):
        raise ValueError('the request graph of the planner record contains a cycle')
    route_in, qm, exec_rec, callers = {}, {}, {}, {}
    for n in order:   # the record's own executions and route inflow
        exec_rec[n] = m.get(n, 0.0) + sum(qm.get(q, 0.0) for q in consumes.get(n, []))
        for t in routes.get(n, []):
            route_in[t] = route_in.get(t, 0.0) + m.get(n, 0.0) / len(routes[n])
        for t in sync.get(n, []):
            callers.setdefault(t, []).append(n)
        for q in pubs.get(n, []):
            qm[q] = qm.get(q, 0.0) + exec_rec[n]
    share = {}
    for t, cs in callers.items():
        tot = sum(exec_rec[c] for c in cs)
        share[t] = 1.0 if tot <= 0 else min(1.0, max(0.0, (m.get(t, 0.0) - route_in.get(t, 0.0)) / tot))
    cached = sorted(t for t, s_ in share.items() if s_ < 0.999)
    if len(cached) > 1:
        # review 1 MINOR-1: with several cache-aside targets the per-target share no longer isolates each caller's miss fraction,
        # so the bound is not guaranteed; such a world is refused (fail closed; factory-plan worlds have at most one today)
        raise ValueError('%d cache-aside targets %s: the cache-miss bound covers at most one' % (len(cached), cached))
    http, qm = {e: 1.0 / len(entries) for e in entries}, {}
    for n in order:
        e = http.get(n, 0.0) + sum(qm.get(q, 0.0) for q in consumes.get(n, []))
        for t in routes.get(n, []):
            http[t] = http.get(t, 0.0) + http.get(n, 0.0) / len(routes[n])
        for t in sync.get(n, []):
            s_ = share.get(t, 1.0)
            http[t] = http.get(t, 0.0) + e * (1.0 if s_ >= 0.999 else min(1.0, s_ + margin))
        for q in pubs.get(n, []):
            qm[q] = qm.get(q, 0.0) + e
    return sum(http.values())


def dc1_presign(rec, rps, cause, effect, store_root, screen=None):
    """(pre-sign, None) when B_pred x A x K x stress < ceiling holds for this DC-1 v2 member pair, else (None, why).
    B_pred = the executed front door x the world's HTTP amplification (the F02 gate-at-the-floor baseline, _fact_problem); A,
    stress and the ceiling are those of the gate the episode will carry (`screen`, f02_gate; the floors when not given).
    The executor's gate re-checks on the measured B."""
    # D-2 / release review 1 MAJOR-1: K is a steady per-request multiplier; it does not bound a consumer backlog drained after
    # the F01 pod returns, nor a one-time broker redelivery at the crash. An effect service that consumes any queue is
    # therefore never selected (fail closed).
    consumed = sorted(q.get('queue') for q in (rec.get('amplification') or {}).get('queue_links') or [] if q.get('consumer') == effect)
    if consumed:
        return None, ('DC-1 v2 D-2: effect %s consumes queue(s) %s; B x A x K x stress does not bound the backlog drained after '
                      'the crash (release review 1 MAJOR-1): refused' % (effect, ', '.join(consumed)))
    try:
        k = failure_retry_bound(rec, cause, effect)
    except RetryBoundError as e:
        return None, 'DC-1 v2 K: %s' % e
    if k < 1:
        return None, 'DC-1 v2 K %d < 1' % k
    s = screen or {'amplification': f02_screen.A_FLOOR, 'stress': f02_screen.STRESS, 'ceiling_rps': f02_screen.CEILING_RPS}
    hpr = float((rec.get('amplification') or {}).get('http_per_request') or 0)
    try:
        bounded = cache_bounded_http_per_request(rec.get('amplification') or {})
    except (ValueError, KeyError, TypeError) as e:
        return None, 'DC-1 v2 D-2: no cache-bounded baseline: %s' % e
    b = rps * max(hpr, bounded)   # the cache-miss bound, never below the expected rate
    ps, why = f02_screen.dc1_presign(b, k, s)
    if why:
        return None, '; '.join(why)
    wr = f02_screen.dc1_world_record(rec)   # review r1 MINOR-1: admission re-derives K and the exclusion from these bytes
    return dict(ps, cause=cause, effect=effect, world_record=wr, world_record_sha256=common.sha256_obj(wr),
                world_bundle_sha256=rec.get('world_bundle_sha256'),
                expected_internal_rps=round(rps * hpr, 6), cache_miss_margin=DC1_CACHE_MISS_MARGIN,
                source='planner.dc1_presign: K = failure_retry_bound(%s, %s) (worldgen.FailureRetryBound mirror), B_pred = '
                       '%.3f rps x %.3f HTTP/request (cache-bounded: every cache-aside miss fraction + %.2f; expected %.3f)'
                       % (cause, effect, rps, b / rps if rps else 0, DC1_CACHE_MISS_MARGIN, hpr)), None


def _independent_pairs_exist(rec):
    """Does the world have ANY two non-entry services with no path between them? (small_sparse funnels into a chain.)"""
    reach, _ = _reach(rec)
    entries = set((rec.get('amplification') or {}).get('traffic_entries') or [])
    svcs = sorted(x for x in reach if x not in entries)
    cl = {x: _closure(rec, x) for x in svcs}
    return any(not (cl[a] & cl[b]) for i, a in enumerate(svcs) for b in svcs[i + 1:])


def judge_compound(compound, rec, policy, store_root, host, screen=None):
    """(ok, reason, choice) for one world: every member passes its own rule on the same world and a member pair satisfies the
    relationship (first pair in service order); the tighter member traffic budget applies to the world."""
    c = COMPOUNDS[compound]
    choices = []
    for m in c['members']:
        ok, why, ch = judge_candidate(m, rec, policy, store_root, host, f02_route='A' if c.get('gate') else None,
                                      deploy=DEPLOY_LOAD_PROFILE if c['scenario'] in LOAD_PROFILE_SCENARIOS else DEPLOY_STEADY,
                                      scenario=c['scenario'])
        if not ok:
            return False, '%s member: %s' % (m, why), None
        choices.append(ch)
    lim = safety_policy.effective_limits(policy)['limits']
    rps = choices[0]['front_door_rps']
    proj = traffic_projection(rec, rps, c['scenario'])   # the compound's own timeline (E4/v11 runs 120 s longer than E2)
    for k, key in (('internal_peak_rps', 'guard.ceilings.internal'), ('cumulative_http', 'guard.ceilings.cumulative'),
                   ('trace_spans', 'guard.ceilings.trace')):
        cap = float(lim.get(key) or 0) * UNVERIFIED_TRAFFIC_SHARE   # a compound is never live-verified before its first run
        if not cap or proj[k] > cap:
            return False, 'the compound world projects %s %.0f, above %.0f (%.0f%% of the guard ceiling)' % (
                k, proj[k], cap, UNVERIFIED_TRAFFIC_SHARE * 100), None
    lp_rps = ((rec.get('load_profile') or {}).get('target_milli_rps') or 0) / 1000.0
    scale = (rps / lp_rps) if lp_rps else 0.0
    pools = [[f for f in rec.get('target_facts') or [] if f.get('fault_family') == FAMILIES[m]['fact']
              and not _fact_problem(m, f, rec, rps, scale, lim)] for m in c['members']]
    if c['relationship'] == 'independent' and not _independent_pairs_exist(rec):
        return False, ('no two services of this world are structurally independent: its call graph and queues connect every '
                       'pair (a %d-service chain)' % len(_reach(rec)[0])), None
    seen = {}
    for fa in pools[0]:
        for fb in pools[1]:
            why = relation_problem(compound, fa, fb, rec)
            presign = None
            if not why and c.get('gate'):
                presign, why = dc1_presign(rec, rps, fa['service'], fb['service'], store_root, screen)
            if why:
                seen[why.split(' ')[0]] = why
            if not why:
                members = [dict(choices[0], fact=fa), dict(choices[1], fact=fb)]
                if presign:
                    members[0]['dc1_presign'] = presign
                return True, 'eligible: %s %s on %s, %s on %s (%s), %d services, front door %.2f rps' % (
                    c['id'], c['members'][0], fa['service'], c['members'][1], fb['service'], c['relationship'],
                    choices[0]['services'], rps), {'members': members, 'services': choices[0]['services'],
                                                   'front_door_rps': rps, 'capacity': choices[0]['capacity'],
                                                   'traffic': proj, 'compound': dict(c, key=compound),
                                                   'fact': fa, 'actuator': '+'.join(x['actuator'] for x in members),
                                                   'params': {x['actuator']: x['params'] for x in members}}
    return False, 'no %s member pair satisfies the %s contract (%d eligible %s and %d eligible %s targets; e.g. %s)' % (
        compound, c['relationship'], len(pools[0]), c['members'][0], len(pools[1]), c['members'][1],
        '; '.join(list(seen.values())[:2]) or 'no eligible targets'), None


def select_compound(compound, exe, block, policy, store_root, cluster_uid, workdir, host=None,
                    n=CANDIDATES, planner_fn=run_planner, reserve=None, max_batches=MAX_BATCHES):
    """A compound over its stream(s): one stream per regime (independent compounds: small_sparse keys 1..100000 and
    small_dense keys from 100001, judged round-robin), the same reserve / forward-only / explicit-refusal rule as select."""
    host = host or hc.probe()
    cid = campaign_id(cluster_uid, compound)
    regimes = []
    # independent compounds search small_sparse and small_dense under the default profile; any other profile's regime is
    # used as it is
    own = COMPOUNDS[compound].get('regimes') if block.get('regime') in (None, 'small_sparse') else None
    for rg, start, ceiling in _ceilings(list(own or ((block.get('regime'), 1),))):
        wd = workdir if start == 1 else os.path.join(workdir, rg)
        os.makedirs(wd, exist_ok=True)
        regimes.append({'regime': rg, 'start': start, 'ceiling': ceiling, 'block': dict(block, regime=rg), 'wd': wd})

    screen = f02_gate(store_root, cluster_uid) if COMPOUNDS[compound].get('gate') else None

    def judge(rec, seed, r):
        return floor_lift(lambda rc, blk: judge_compound(compound, rc, policy, store_root, host, screen) + (rc,), rec, seed,
                          r['block'], lambda blk, sd: planner_fn(exe, blk, [sd], r['wd']).get(sd, {'error': 'no planner output'}))
    rejected, basis = [], stream_basis(block, policy)
    with _select_lock(store_root, cid, bool(reserve)):
        r, idx, key, seed, rec, why, choice = _stream_pick(compound, cid, regimes, judge, planner_fn, exe, store_root, n, bool(reserve),
                                                           reserve, basis, max_batches, rejected, tag=True)
        if r is None:
            _stream_refusal(compound, regimes, store_root, bool(reserve), basis, rejected)
    return {'schema': SCHEMA, 'rule': SELECTION_RULE, 'family': compound, 'campaign_id': cid, 'key': key, 'seed': seed,
            'world_bundle_sha256': rec['world_bundle_sha256'], 'service_count': choice['services'],
            'choice': choice, 'explanation': '%s (regime %s)' % (why, r['regime']), 'rejected': rejected[:REJECTED_KEEP],
            'rejected_total': len(rejected), 'host': host, 'world_regime': r['regime'],
            'stream': _stream_record(r, idx, bool(reserve), reserve, basis), **scenario_identity(compound)}


# ---------------------------------------------------------------- scale ladder (read-only)
REGIME_LADDER = ('small_sparse', 'small_dense', 'medium_mixed', 'large_sparse', 'large_dense')   # worldgen regimes, by size
LADDER_SEEDS = 16


def world_dimensions(rec, policy, store_root, host):
    """Every family-independent dimension of one world against this lab, in rule order. Returns (dims, binding): dims maps
    dimension -> {'ok', 'value', 'limit'}; binding is the first failing dimension (None when the world fits)."""
    lim = safety_policy.effective_limits(policy)['limits']
    d, order = {}, []

    def put(k, ok, value, limit):
        d[k] = {'ok': bool(ok), 'value': value, 'limit': limit}
        order.append(k)
    put('generates', not rec.get('error'), (rec.get('error') or '')[:120] or 'yes', 'worldgen executable')
    if rec.get('error'):
        return d, 'generates'
    lp = rec.get('load_profile') or {}
    put('load_profile', lp.get('eligibility') == 'ELIGIBLE', lp.get('eligibility'), 'ELIGIBLE')
    put('executor_static_admission', not rec.get('static_admission_error'), (rec.get('static_admission_error') or 'admits')[:160],
        'liveworld StaticAdmission (declared kind cluster)')
    rps, _ = front_door_rps(rec)
    ing = float(lim.get('guard.ceilings.ingress', 3.0))
    put('front_door_rps', rps is not None and rps <= ing * INGRESS_SHARE, rps, round(ing * INGRESS_SHARE, 2))
    proj = traffic_projection(rec, rps or 0.0) or {}
    for k, key in (('internal_peak_rps', 'guard.ceilings.internal'), ('cumulative_http', 'guard.ceilings.cumulative'),
                   ('trace_spans', 'guard.ceilings.trace')):
        c = float(lim.get(key) or 0)
        put(k, k in proj and c and proj[k] <= c * TRAFFIC_SHARE, proj.get(k), round(c * TRAFFIC_SHARE))
    sa = rec.get('static_admission') or {}
    services = (rec.get('composition') or {}).get('services') or 0
    cap = hc.admit(services, policy, store_root, host=dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB),
                   requested_memory_mib=sa.get('requested_memory_mib'),
                   requested_cpu_milli=sa.get('requested_cpu_milli'))
    put('host_capacity', cap['status'] == hc.VERIFIED, {'projected_gib': cap.get('world_projected_gib'), 'risk': cap.get('risk'),
        'reason': cap.get('reason'), 'balloon': cap.get('balloon')}, 'OOM budget, guard floor (+balloon reserve), balloon not inflated, physical CPU')
    binding = next((k for k in order if not d[k]['ok']), None)
    return d, binding


def scale_ladder(exe, block, policy, store_root, cluster_uid, workdir, host=None, n=LADDER_SEEDS,
                 planner_fn=run_planner):
    """The deterministic scale ladder: for each regime (in size order) LADDER_SEEDS outcome-blind seeds under the campaign id
    odys-factory/<uid8>/scale-<regime>, each world judged on world_dimensions. Read-only: generates worlds in memory only."""
    host = host or hc.probe()
    rungs = []
    for regime in REGIME_LADDER:
        cid, cands = candidate_seeds(cluster_uid, 'scale-' + regime, set(), n=n)
        os.makedirs(os.path.join(workdir, regime), exist_ok=True)
        recs = planner_fn(exe, dict(block, regime=regime), [x for _, x in cands], os.path.join(workdir, regime))
        worlds = []
        for key, seed in cands:
            r = recs.get(seed, {'error': 'no planner output'})
            dims, binding = world_dimensions(r, policy, store_root, host)
            sa = r.get('static_admission') or {}
            worlds.append({'key': key, 'seed': seed, 'services': (r.get('composition') or {}).get('services'), 'binding': binding,
                           'fits': binding is None, 'requested_cpu_milli': sa.get('requested_cpu_milli'),
                           'requested_memory_mib': sa.get('requested_memory_mib'), 'requested_pods': sa.get('requested_pods'),
                           'http_per_request': (r.get('amplification') or {}).get('http_per_request'), 'dimensions': dims})
        fit = [w for w in worlds if w['fits']]
        counts = {}
        for w in worlds:
            counts[w['binding'] or 'FITS'] = counts.get(w['binding'] or 'FITS', 0) + 1
        rungs.append({'regime': regime, 'campaign_id': cid, 'worlds': worlds, 'fits': len(fit),
                      'largest_fitting_services': max([w['services'] for w in fit] or [0]), 'binding_counts': counts})
    return {'schema': SCHEMA + '.scale-ladder', 'host': host, 'rungs': rungs,
            'largest_fitting_services': max([r['largest_fitting_services'] for r in rungs] or [0]),
            'model': {'traffic_share': TRAFFIC_SHARE, 'episode_http_seconds': EPISODE_HTTP_SECONDS,
                      'episode_timeline_s': dict(EPISODE_TIMELINE_S), 'fault_window_s': FAULT_WINDOW_S, 'spans_per_http': SPANS_PER_HTTP,
                      'internal_peak_factor': INTERNAL_PEAK_FACTOR, 'calibration_evidence': list(CALIBRATION_EVIDENCE),
                      'host_idle_cpu_milli': hc.HOST_IDLE_CPU_MILLI, 'extrapolation_factor': hc.EXTRAPOLATION_FACTOR}}


# ---------------------------------------------------------------- inputs
def experiment_id(cid, key):
    """A spec experiment id (common.ID_RE: lowercase) derived from the campaign id and candidate key."""
    v = re.sub(r'[^a-z0-9]+', '-', ('%s-%s' % (cid, key)).lower()).strip('-')
    return v[:63].rstrip('-')


def _member_inputs(family, c, step_id, world_bundle_sha256, bad_image=None):
    """(target ref, targets entry, episode fault entry, spec step) for one family member of a selection."""
    f = c['fact']
    svc, slot = f['service'], f.get('slot') or ''
    ref = 'target/%s' % svc
    tgt = {'container': 'arena-node', 'deployment': svc, 'kind': c['provider_kind'], 'scope': 'episode'}
    if slot:
        # the executor binds the episode fault's slot to the target's slot exactly (fault/live episode.go validate:
        # "binding slot differs from target slot"), so every slotted target carries it: dN for F04/F05/F09, qN for F08,
        # and qN for F07 too (production plan.go sets slot AND, via episodeTargetFields, the Kafka topic)
        tgt['slot'] = slot
    if c.get('topic'):
        tgt['topic'] = c['topic']   # F07: the consumer slot's world queue is its Kafka topic (production.EpisodeKafkaTopic)
    if FAMILIES[family].get('needs_bad_image'):
        if not bad_image:
            raise PlannerRefused('F06 needs the verified bad-image binding (f06_problems)')
        n = str(c['params']['bad_variant'])
        tgt['bad_images'] = {n: bad_image['bad_image']}
        tgt['bad_deploy'] = {'schema': 'arena.f6.bad-deploy.v1', 'good_image': bad_image['good_image'], 'min_replicas': 1,
                             'variants': {n: {'image': bad_image['bad_image'], 'variant': bad_image['variant'],
                                              'recipe_sha256': bad_image['recipe_sha256'],
                                              'source_revision': bad_image['source_revision']}}}
    fault = {'params': c['params'], 'ref': ref, 'service': svc, 'slot': slot}
    step = {'cleanup': {'mandatory': True}, 'duration_s': STEP_DURATION_S, 'family': family, 'params': c['params'],
            'start': {'at_s': 0}, 'step_id': step_id, 'target': {'selector': {'name': svc}}}
    tech = FAMILIES[family].get('technology')
    if tech:
        # the dependency is a fact of the selected generated world (factory-plan target fact), not of the pre-world cluster
        step['target']['technology_evidence'] = {
            'technology': tech, 'source': 'factory-plan target fact %s (production.NineFamilyTargetFacts)' % FAMILIES[family]['fact'],
            'service': svc, 'slot': slot, 'world_bundle_sha256': world_bundle_sha256}
    if 'traces' in fam.FAMILIES[family]['telemetry']:
        # the trace plane is part of every arena episode world (live.EpisodeWorld.Spec: TraceSink is always on), not of the
        # pre-world cluster; the sealed observation/traces.json of every VALID episode is the evidence it is observed
        step['target']['telemetry_evidence'] = {'traces': {
            'source': 'arena episode world trace sink (fault/live EpisodeWorld.Spec TraceSink=true); sealed observation/traces.json',
            'episodes': list(CALIBRATION_EVIDENCE)}}
    if fam.FAMILIES[family]['requires'].get('runtime_control'):
        # the target is a service of the generated world, and every generated service runs the pinned arena-runtime image's
        # arena-node container (targets.json above); the executor's actuator still fails closed if its control endpoint
        # does not answer. Without this declaration admission refuses F03/F05 as CAPABILITY_MISSING a.runtime_control.
        step['target']['runtime_control'] = True
    return ref, tgt, fault, step


def bad_deploy_allow(selection, bad_image):
    """The guard v4 DEF-010 allowance for an F06 selection (factory_episode._bad_deploy_allow re-checks its shape)."""
    fam, c = selection['family'], selection['choice']
    if fam in COMPOUNDS:
        # a compound with an F06 member (IC-1): the allowance names that member's target deployment
        tgt = [ch['fact']['service'] for m, ch in zip(COMPOUNDS[fam]['members'], c.get('members') or []) if m == 'F06']
    else:
        tgt = [c['fact']['service']] if fam == 'F06' else []
    if not tgt or not bad_image:
        return None
    return {'deployment': tgt[0], 'container': 'arena-node',
            'image_reference': bad_image['bad_image'], 'image_digest': bad_image['bad_digest']}


def key_family(family, route=None):
    """The candidate-key family: F02 is planned under its own contract key (f02a.N, f02_screen.KEY_FAMILY), so its seeds,
    campaign id and experiment ids never coincide with an ordinary E2 family's."""
    if family == 'F02':
        return f02_screen.KEY_FAMILY
    return family


def scenario_identity(family, route=None):
    """The explicit scenario identity a selection / spec carries when it is not the ordinary one ({} otherwise)."""
    if family == 'F02':
        return {'scenario_identity': f02_screen.SCENARIO_IDENTITY, 'non_comparable_with': list(f02_screen.NON_COMPARABLE_WITH)}
    if family in CONTROLS:
        # a healthy control: its exact id and executor token are part of the admitted spec (factory_episode.spec_route)
        return {'scenario_identity': CONTROLS[family]['id'], 'executor_scenario': CONTROLS[family]['scenario']}
    c = COMPOUNDS.get(family) or {}
    if c.get('scenario') in fi.VERSIONED_SCENARIOS:
        # a versioned compound: its exact id and executor token are part of the admitted spec (factory_episode.spec_route
        # binds the token); it is never comparable with, or credited as, the version it supersedes
        return {'scenario_identity': c['id'], 'executor_scenario': c['scenario'], 'non_comparable_with': [c['supersedes']]}
    return {}


def write_inputs(selection, block, environment, out_dir, bad_image=None, store_root=None, profile_id='small-sparse',
                 build_id=None):
    """spec.json, targets.json and world.json for the selected world or compound, plus the pre-injection gate for F02 and
    DC-1 v2. A preview selection (a refused scenario evaluated for readiness) is never turned into inputs."""
    if selection.get('preview_only'):
        raise PlannerRefused('a readiness preview is not executable: %s' % selection.get('held_by'))
    family, c = selection['family'], selection['choice']
    if family in CONTROLS:
        return _write_control_inputs(selection, block, environment, out_dir, profile_id)
    route = 'A' if family == 'F02' else None
    gated = family == 'F02' or bool(family in COMPOUNDS and COMPOUNDS[family].get('gate'))
    gate_screen = None
    if gated:
        gate_screen = f02_gate(store_root, environment['cluster']['uid'], build_id)
    world = dict(copy.deepcopy(block), seed=selection['seed'])
    if selection.get('world_regime'):
        world['regime'] = selection['world_regime']    # the regime the selection judged (independent compounds)
    if c.get('world_overrides'):
        world['world_overrides'] = c['world_overrides']   # F04 bounded-lock lane: part of the generation input and bundle sha
    if c.get('load_profile'):
        world['load_profile'] = c['load_profile']         # the floor lift's tier: part of the generation input and bundle sha
    members = [(m, ch) for m, ch in zip(c['compound']['members'], c['members'])] if family in COMPOUNDS else [(family, c)]
    faults, tgts, steps = {}, {}, []
    for sid, (m, ch) in zip(('a', 'b'), members):
        ref, tgt, fault, step = _member_inputs(m, ch, sid, selection['world_bundle_sha256'], bad_image)
        if ref in tgts:
            # a causal chain with both members on ONE service (QW-1: F07 consumer slot and F01 crash on svc-009) needs one
            # target per member: a shared ref let the second member's target replace the first's, and the executor refused
            # the Kafka binding ("binding slot q0 differs from target slot ''", compounds-v2 handoff, 2026-11-12)
            ref = fault['ref'] = '%s/%s' % (ref, sid)
        faults[ch['actuator']], tgts[ref], _ = fault, tgt, steps.append(step)
    if gated:
        # the traffic projection this selection was judged on, bound into the spec; DC-1 v2 carries it on its F02 cause step,
        # with the pre-sign (B_pred, K, the gate's A / stress / ceiling)
        if isinstance(c.get('traffic'), dict) and all(k in c['traffic'] for k in ('internal_peak_rps', 'cumulative_http', 'trace_spans')):
            steps[0]['target']['traffic_prediction'] = dict(
                {k: c['traffic'][k] for k in ('internal_peak_rps', 'cumulative_http', 'trace_spans')}, provenance='ESTIMATE',
                source='planner.traffic_projection at the judged front door %s rps' % c.get('front_door_rps'))
        if family in COMPOUNDS:
            ps = (c.get('members') or [{}])[0].get('dc1_presign') or {}
            rec_, why_ = f02_screen.dc1_presign(ps.get('baseline_internal_rps'), ps.get('retry_bound'), gate_screen)
            if why_:
                raise PlannerRefused('DC-1 v2 pre-sign refused: %s' % '; '.join(why_))
            steps[0]['target']['dc1_presign'] = dict(rec_, provenance='ESTIMATE', source=ps.get('source'),
                                                     **{k: ps.get(k) for k in ('cause', 'effect', 'world_record',
                                                                                'world_record_sha256', 'world_bundle_sha256',
                                                                                'expected_internal_rps', 'cache_miss_margin')})
    if family in COMPOUNDS and scenario_shape(family) == 'E4':
        # causal chain, as episodeharness.NewE4 schedules it: cause [2m, 8m), effect [4m, 7m) (spec_route -> E4)
        steps[0]['duration_s'] = 360
        steps[1]['start'] = {'after': {'step': 'a', 'edge': 'start', 'delay_s': 120}}
        steps[1]['duration_s'] = 180
    elif family in COMPOUNDS:
        # independent, as episodeharness.NewE3 schedules it: a [2m, 6m), b [4m, 8m) -> both relative starts (spec_route -> E3)
        steps[1]['start'] = {'at_s': 120}
    else:
        # single fault: arena-gate factory-run runs E2 as the FactoryFaultVersion overlay, held to its 600 s backstop
        steps[0]['duration_s'] = E2_BACKSTOP_S
    targets = {'episode': {'faults': faults, 'world': world}, 'targets': tgts}
    p = prof.builtin_profiles()[profile_id]
    spec = {'budget': {'grant_id': 'odys-factory-lab', 'max_wallclock_s': 3599},
            'environment': {'cluster_uid': environment['cluster']['uid'], 'context': environment['context'],
                            'environment_sha256': environment['content_sha256']},
            'experiment_id': experiment_id(selection['campaign_id'], selection['key']), 'factory_auto_remediation': False,
            'profile': {'profile_id': profile_id, 'sha256': prof.profile_sha256(p), 'version': p.get('version')},
            'schema': specmod.SCHEMA,
            'seed': selection['seed'],
            'steps': steps}
    spec.update(scenario_identity(family, route))
    why = specmod.validate(spec)
    if why:
        raise PlannerRefused('the generated spec does not validate: %s' % why)
    os.makedirs(out_dir, mode=0o700, exist_ok=False)
    gate = None
    if gated:
        try:
            gate = f02_screen.write_gate(out_dir, gate_screen)
        except (ValueError, OSError) as e:
            raise PlannerRefused('pre-injection gate refused: %s' % e)
    for n, o in (('targets.json', targets), ('spec.json', spec),
                 ('world.json', {'seed': selection['seed'], 'regime': world.get('regime'), 'service_count': selection['service_count'],
                                 'world_bundle_sha256': selection['world_bundle_sha256'], 'selection': selection})):
        common.write_once(os.path.join(out_dir, n), o, mode=0o444)
    return {'spec': os.path.join(out_dir, 'spec.json'), 'targets': os.path.join(out_dir, 'targets.json'),
            'world': os.path.join(out_dir, 'world.json'), 'spec_sha256': specmod.spec_sha256(spec),
            'min_running_containers': selection['service_count'] + 2,
            'scenario': COMPOUNDS[family]['scenario'] if family in COMPOUNDS else 'E2',
            'experiment_options': None, 'experiment_options_sha256': None,
            'screen_basis': ({'rule_id': f02_screen.RULE_ID, 'gate': gate['gate']} if gate else None), **scenario_identity(family, route),
            **({'pre_injection_gate': gate['path'], 'pre_injection_gate_sha256': gate['sha256']} if gate else {})}


def _write_control_inputs(selection, block, environment, out_dir, profile_id):
    """spec.json, targets.json and world.json of a healthy control: a spec with NO step and its control block, a targets
    document whose episode binds no fault (only the world), and the world record. Nothing here is a fault."""
    family, c = selection['family'], selection['choice']
    world = dict(copy.deepcopy(block), seed=selection['seed'])
    if selection.get('world_regime'):
        world['regime'] = selection['world_regime']
    targets = {'episode': {'faults': {}, 'world': world}, 'targets': {}}
    p = prof.builtin_profiles()[profile_id]
    spec = {'budget': {'grant_id': 'odys-factory-lab', 'max_wallclock_s': 3599},
            'environment': {'cluster_uid': environment['cluster']['uid'], 'context': environment['context'],
                            'environment_sha256': environment['content_sha256']},
            'experiment_id': experiment_id(selection['campaign_id'], selection['key']), 'factory_auto_remediation': False,
            'profile': {'profile_id': profile_id, 'sha256': prof.profile_sha256(p), 'version': p.get('version')},
            'schema': specmod.SCHEMA, 'seed': selection['seed'], 'steps': [], 'control': control_spec(family, c)}
    spec.update(scenario_identity(family))
    why = specmod.validate(spec)
    if why:
        raise PlannerRefused('the generated control spec does not validate: %s' % why)
    os.makedirs(out_dir, mode=0o700, exist_ok=False)
    for n, o in (('targets.json', targets), ('spec.json', spec),
                 ('world.json', {'seed': selection['seed'], 'regime': world.get('regime'), 'service_count': selection['service_count'],
                                 'world_bundle_sha256': selection['world_bundle_sha256'], 'selection': selection})):
        common.write_once(os.path.join(out_dir, n), o, mode=0o444)
    return {'spec': os.path.join(out_dir, 'spec.json'), 'targets': os.path.join(out_dir, 'targets.json'),
            'world': os.path.join(out_dir, 'world.json'), 'spec_sha256': specmod.spec_sha256(spec),
            'min_running_containers': selection['service_count'] + 2, 'scenario': CONTROLS[family]['scenario'],
            'experiment_options': None, 'experiment_options_sha256': None, 'screen_basis': None, **scenario_identity(family)}
