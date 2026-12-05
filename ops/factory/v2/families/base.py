"""FACTORY-V2 family base (families/base.py, owned by the Family Lead, Workstream C): the common FamilyAdapter, the shared
helpers (guard_floor, wall_clock, requirement_problems, the per-family instance of the reviewed f06_smoke bytes, the template
and eligibility walk, the plan builder) and the I2 hook FamilyAdapter.requirements(world_profile) -> fault-requirements.

C0 split (from smoke/adapters.py at factory-v2-adapters 27b09e8 (catalogue v2, B-1 review c7e5c0e fixes), merged by C2): every function and class body below is moved verbatim. The family
classes live in families/fNN.py (one per family workstream), the table in families/registry.py; smoke/adapters.py is a thin
re-export shim so fo_case.py, f06_smoke-based tooling and the smoke tests keep working. HERE is still the smoke directory: every
path a plan, a conformance row or an authorization pin names is unchanged. Two additions, both inert for today's adapters:
  - the authorization also pins families_sha256 (families_digest(): the executing family code moved out of adapters.py, so the
    adapters_sha256 pin alone would bind only the shim);
  - FamilyAdapter.holds: operator holds / standards enforced at AUTHORIZATION (AUTHORIZATION_REQUIRED), never at planning; no
    adapter declares one yet.

The smoke/adapters.py description it was moved from:

FACTORY-V2 fault-only family adapters: ONE driver (fo_case.py) over the reviewed f06_smoke executor for every admitted family.

f06_smoke.py is never edited (it stays the reviewed bytes, sha256 REVIEWED_CORE_SHA, which the F06 authorization pins). F06 runs
through that module unchanged. Every other family runs through its own instance of the SAME reviewed bytes (family_core(): the
file is re-hashed against REVIEWED_CORE_SHA, compiled and executed as a private module), in which only
  - the family constants are rebound (ACTUATOR, SCENARIO, FAMILY, AUTHORITY(_SHA), Q01_TOLERANCES(_SHA), SEED_GRANT, CLASSIFICATION,
    PLAN_TOOLS, AUTH_SCHEMA, PLAN_SCHEMA, TOOLCHAIN, CHECK_TOOLS, CHECK_TOOL_PINS), and
  - the stage-step builders whose F06 specifics are literals are wrapped (the reviewed function runs; the wrapper changes only the
    family literal): gate_a_go, launch_config, episode_runner_config, q01_argv, steps, conformance, preflight_checks, print_steps,
    verify_authorization; episode_result_problems is replaced (the reviewed one hard-codes rollout_undo); experiment_id, smoke_ids.
The executor's control flow (lock, hash-chained ledger, STOP, timeouts, guard waits, seals, cleanup, SMOKE-RESULT) is the reviewed
LiveRun; fo_case.FoLiveRun adds the queue-admission handler and overrides only h_gate_result / h_episode_config / h_q01, whose F06
literals ('kubernetes', the BAD-DEPLOY allowance, 'V2-F06', 'C12 v2') are not reachable through a constant.

A FamilyAdapter names
  - the actuator and the arena family (production.PilotAuthority family name) it injects;
  - its release binding: the V1 release (C12 / C13) whose sealed slot is the configuration template and whose Q01 record binds the
    family (V2-SC-1 r3 section 1); every binary, the runtime image and the generator are the ONE V2 release (out-a/bin);
  - target eligibility: the release factory-target with the family's V1 pilot authority (-family <name>) (no Go change); the Kafka
    topic of the target slot comes from the release world-judge judge of the same world (bundle sha cross-checked);
  - the targets.json + Gate-A QUAL-DRIVER / RUNNER builders from the sealed V1 slot (each template file verified against the slot's
    sealed SHA256SUMS, pinned here); every changed field is listed;
  - the guard running-container floor DERIVED for the plan's world (GUARD_FLOOR_RULE); a plan whose RUNNER.json differs is refused;
  - the provider opt-in (Kafka, RabbitMQ, MinIO: IMPLEMENTED_UNVERIFIED); the queue-admission evidence step (F07 K0-K7, F08 R0-R5);
  - the remediation expectation (F06 rollout_undo; F05/F09 NOT_SUPPORTED; F07/F08 restart_workload, refused in mode true until the
    restart review record exists) and the family's added conformance rows.
F01-F04 adapters refuse with the exact authority / contract reason.
"""
import copy
import importlib.util
import io
import json
import os
import re
import subprocess
import sys

PKG = os.path.dirname(os.path.abspath(__file__))
HERE = os.path.join(os.path.dirname(PKG), 'smoke')  # the reviewed driver directory (f06_smoke.py, fo_case.py, the adapters.py shim)
if HERE not in sys.path:
    sys.path.insert(0, HERE)
import f06_smoke as core  # noqa: E402
from v2 import seeds  # noqa: E402

REVIEWED_CORE_SHA = '6f2caea6b65ca1a83abca04c39806e07ad865ead036590bb3c194a23edbefef1'  # f06_smoke.py with no executor remediation
H = core.H
LR = os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1')
APPROVED = os.path.join(LR, 'approved')
ROOTS = os.path.join(H, 'day9-live-roots', 'LOCAL-RESEARCH-V1')
SC1 = 'V2-SC-1 r3 (5f8fbe73, adopted GO-ADOPT-V2-SC-1-r3)'

BINDINGS = {
    'C12': {'v1_release': 'C12', 'v1_revision': '970428482ea627741b65b9580209f74c3f7f5b51',
            'q01': {'path': os.path.join(APPROVED, 'C12', 'Q01-V2-TOLERANCES.json'),
                    'sha256': 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b', 'contract': 'arena.d9.q01.v2', 'short': 'C12 v2'}},
    'C13': {'v1_release': 'C13', 'v1_revision': '54093e77443e215721fbcd473af2ca41f6f51cff',
            'q01': {'path': os.path.join(APPROVED, 'C13', 'Q01-V3-TOLERANCES.json'),
                    'sha256': '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5', 'contract': 'arena.d9.q01.v3', 'short': 'C13 v3'}},
}
# The V1 queue-effect tool (lr_queue_effect_evidence.py, 50958d7a; K0-K7 / R0-R5 incl. K6) reads its growth threshold, recovery
# ceiling and drain window from the V1 Q01 v3 record: a hidden V1 veto. V2 never runs it: queue admission is F's contract-driven
# entry point, every threshold and window from the frozen I4 contract (exit 0 PASS, 1 FAIL, 2 MISSING, 3 REFUSED, 4 error).
QUEUE_EFFECT_TOOL = 'ops/factory/admission/lr_queue_effect_evidence.py'      # V1 / Cycle-1 only; never invoked by V2 (kept for the record)
QUEUE_EFFECT_SHA = '50958d7aba086e36e03ad79d4a08e0626590a7f427835305c6458aab66de1264'
QUEUE_ADMISSION_ENTRY = 'ops/factory/v2/evaluator/run_evaluator.py'
QUEUE_ADMISSION_EXIT = {0: 'PASS', 1: 'FAIL', 2: 'MISSING', 3: 'REFUSED'}   # anything else: ERROR
QUEUE_HALT = ('MISSING', 'REFUSED', 'ERROR')
GATE_A_DRIVERS = {
    'driver_bad': ('day8eng/def010/qual_driver_v6_def010.py', '0472992b3118bc521f6e09176a0bf47629c62a769945b35b2a0cfd7d9e1755b9'),
    'driver_v5': ('day8eng/def026/qual_driver_v5.py', '5a835b82552433b8a3b23de91acdbd05842fcb2d69b7620adec5af15e142cc64'),
    'driver_kafka': ('day8eng/kafka/qual_driver_v6_kafka.py', '3c142f3a1419e36dea3b12e3c3e67498bc5111bcaa640bb79404b5a43b47bcf4'),
}
# ---------------------------------------------------------------- remediation catalogues (release review 938618dea665 r1 B-1)
ENV_CATALOGUE = 'ARENA_FACTORY_REMEDIATION_CATALOGUE'   # remediation.EnvCatalogue (arena-gate refuses it without a mode)
CATALOGUES = {
    'v1': {'version': 'arena.remediation-catalogue.v1', 'digest': 'fe5f7fc3602a47288f9b302806550ced88cc6c000ba7a1b2eafcb85f38102aba',
           'checker': ('remediation_check', 'ops/factory/v2/remediation_check.py', '05030e7f95a4598c304c0308b8efba03402627cdc6763358c6afaabe95a908a4')},
    'v2': {'version': 'arena.remediation-catalogue.v2', 'digest': 'e263f81465ef20cb2b2c71294983cee9d5d2db62ba457995a84534c4a97f68c8',
           'checker': ('remediation_check_v2', 'ops/factory/v2/remediation_check_v2.py', 'c89469a1097565f567941ef4d4b42948840fcca9c21c18f9d55030bb3efbdd5c')},
}
OBSERVE_ONLY_REASON = 'OBSERVE_ONLY_EVIDENCE_PRESERVING'
# The basis on which mode true is admitted for the restart_workload families F07/F08 -- under catalogue v2 ONLY (observe-only:
# Decide returns execute=false and Execute refuses any observe-only action). B-1 delta review c7e5c0e MAJOR-1 / C-1: BOTH
#   (a) the independent delta review of this driver delta, pinned by sha256, whose first line is exactly VERDICT: NO BLOCKER, and
#   (b) the catalogue-v2 adoption record: the operator-approved V2-SC-1 r4 A3 GO, approved/GO-ADOPT-V2-SC-1-r4.json (schema
#       odys.factory.v2.go-record.v1, go ADOPT-V2-SC-1-r4, 0444) naming the adopted approved/V2-SC-1-r4.md by sha256 (0444, re-hashed),
#       decisions.A3.remediation_catalogue = {version v2, digest e263f814...}, and the review (a) among its reviews;
# are required at plan (blockers: the plan is not writable) and at the live gate (refused). (c) The M-3 review and the r2 release
# review are recorded as CONTEXT only (both begin VERDICT: BLOCKER: they name the problem, not its reviewed fix).
REVIEW_FIRST_LINE = 'VERDICT: NO BLOCKER'
MODE_TRUE_REVIEW = (os.path.join(core.V2_ROOT, 'reports', 'REVIEW-FO-CASE-B1-CATALOGUE-V2-c7e5c0e.md'),
                    '7bf4cc60a4695fd0ca7e19f1ed43f72b49ec105c4fa4399204ad51945a8e1dfb', 'B-1 catalogue-v2 driver delta review (c7e5c0e)')
ADOPTION_GO = os.path.join(core.V2_ROOT, 'approved', 'GO-ADOPT-V2-SC-1-r4.json')
ADOPTION_RECORD = os.path.join(core.V2_ROOT, 'approved', 'V2-SC-1-r4.md')
ADOPTION_SCHEMA, ADOPTION_GO_ID = 'odys.factory.v2.go-record.v1', 'ADOPT-V2-SC-1-r4'
MODE_TRUE_CONTEXT = (
    (os.path.join(core.V2_ROOT, 'reports', 'REVIEW-RESTART-WORKLOAD-REMEDIATION-M3-r1.md'), 'f6d3953eeb95d2963501cab5a5b7e241a3e61f6564ff45e229bdd236b0e9d2bd',
     'M-3 restart_workload review, option 1 (observe-only catalogue) -- context'),
    (os.path.join(core.V2_ROOT, 'reports', 'REVIEW-RELEASE-V2-938618dea665-r1.md'), '86342c35f4ca0eae4993ffe840c8234f49ab857895c4ae7a608f9e2c92d19adb',
     'r2 release review r1, B-1 -- context'),
)


def _frozen(path):
    return not (os.stat(path).st_mode & 0o222)


def mode_basis_problems():
    """[] only when (a) the pinned NO-BLOCKER delta review and (b) the catalogue-v2 adoption GO hold (MODE_TRUE_* above)."""
    out = []
    path, sha, what = MODE_TRUE_REVIEW
    got = core.sha_file(path) if os.path.isfile(path) else None
    if got != sha:
        out.append('mode-true basis (a) %s (%s) is %s, pinned %s' % (path, what, got or 'MISSING', sha))
    else:
        first = core.read_bytes(path).decode(errors='replace').splitlines()[0].strip()
        if first != REVIEW_FIRST_LINE:
            out.append('mode-true basis (a) %s first line %r is not %r' % (path, first, REVIEW_FIRST_LINE))
    if not os.path.isfile(ADOPTION_GO):
        return out + ['mode-true basis (b) catalogue v2 is not adopted: %s (the operator-approved V2-SC-1 r4 A3 GO) does not exist '
                      '(B-1 delta review C-1: no F07/F08 live run until catalogue v2 is adopted into the contract)' % ADOPTION_GO]
    try:
        g = core.load(ADOPTION_GO)
    except (OSError, ValueError) as e:
        return out + ['mode-true basis (b) %s unreadable: %r' % (ADOPTION_GO, e)]
    a3 = ((g.get('decisions') or {}).get('A3') or {}) if isinstance(g, dict) else {}
    rec = a3.get('record') or {}
    why = []
    if not _frozen(ADOPTION_GO):
        why.append('%s is writable (an adoption record is frozen 0444)' % ADOPTION_GO)
    if g.get('schema') != ADOPTION_SCHEMA or g.get('go') != ADOPTION_GO_ID or not str(g.get('approved_by', '')).strip():
        why.append('schema %r / go %r / approved_by %r is not %s / %s / a named operator' % (g.get('schema'), g.get('go'), g.get('approved_by'), ADOPTION_SCHEMA, ADOPTION_GO_ID))
    if rec.get('path') != ADOPTION_RECORD:
        why.append('decisions.A3.record.path %r is not %s' % (rec.get('path'), ADOPTION_RECORD))
    elif not os.path.isfile(ADOPTION_RECORD) or core.sha_file(ADOPTION_RECORD) != rec.get('sha256') or not _frozen(ADOPTION_RECORD):
        why.append('the adopted record %s is missing, writable or not the named sha256 %r' % (ADOPTION_RECORD, rec.get('sha256')))
    if a3.get('remediation_catalogue') != {'version': CATALOGUES['v2']['version'], 'digest': CATALOGUES['v2']['digest']}:
        why.append('decisions.A3.remediation_catalogue %r is not {version %s, digest %s}' % (a3.get('remediation_catalogue'), CATALOGUES['v2']['version'], CATALOGUES['v2']['digest']))
    if {'path': MODE_TRUE_REVIEW[0], 'sha256': MODE_TRUE_REVIEW[1]} not in (g.get('reviews') or []):
        why.append('the GO does not name the delta review %s %s among its reviews' % (MODE_TRUE_REVIEW[0], MODE_TRUE_REVIEW[1]))
    return out + ['mode-true basis (b) %s: %s' % (ADOPTION_GO, x) for x in why]


def mode_basis_record():
    ctx = [{'path': p, 'pinned_sha256': h, 'observed_sha256': core.sha_file(p) if os.path.isfile(p) else None, 'what': w} for p, h, w in MODE_TRUE_CONTEXT]
    return {'required_review': {'path': MODE_TRUE_REVIEW[0], 'sha256': MODE_TRUE_REVIEW[1], 'first_line': REVIEW_FIRST_LINE},
            'adoption_go': {'path': ADOPTION_GO, 'schema': ADOPTION_SCHEMA, 'go': ADOPTION_GO_ID, 'record': ADOPTION_RECORD,
                            'present': os.path.isfile(ADOPTION_GO), 'sha256': core.sha_file(ADOPTION_GO) if os.path.isfile(ADOPTION_GO) else None},
            'context': ctx, 'problems': mode_basis_problems()}


# The arena-gate of a release supports catalogue v2 only if its (release-verified) bytes carry the env name, the version and the
# observe-only reason (2244f550623d carries none of them; 938618dea665 carries all three).
CATALOGUE_V2_MARKERS = (ENV_CATALOGUE.encode(), b'arena.remediation-catalogue.v2', OBSERVE_ONLY_REASON.encode())


def release_supports_catalogue_v2(arena_gate_path):
    raw = core.read_bytes(arena_gate_path)
    return all(m in raw for m in CATALOGUE_V2_MARKERS)




CLASSIFICATION = 'FACTORY-V2 FAULT-ONLY CASE (outside the V1 production supervisor; not an H27 approval)'
PLAN_SCHEMA = 'arena.v2.fo-case.plan.v1'
AUTH_SCHEMA = 'arena.v2.fo-case.authorization.v1'
TEMPLATE_FILES = ('plan/targets.json', 'gate-a/config/QUAL-DRIVER.json', 'gate-a/config/RUNNER.json', 'gate-a/config/OPERATOR-GO.json',
                  'config/RUNNER.json')

# ---------------------------------------------------------------- the guard running-container floor (an (S) floor describing the world)
RUNTIME_CONTAINERS = ('arena-node', 'arena-traffic', 'arena-trace-sink')  # every template's stage.runtime_containers
GUARD_FLOOR_EVIDENCE = ('~/day9-ops/factory-v2/proposals/GUARD-FLOOR-RULE-2244f550623d: V1-TEMPLATE-REPRODUCTION.jsonl 18f7e167 (the rule '
                        'reproduces the 5 V1 template values exactly from the sealed bundles), V2-WORLDS-EXACT-COUNT.txt a1310db3 (lr-plan\'s count '
                        'over 32 release-generator worlds == service_count + 2); V2-WORLDS-EXACT-COUNT-938618dea665.txt 05b48212 (the same over 32 '
                        'r2 worlds)')
GUARD_FLOOR_RULE = (
    'V1 rule (the planner that wrote every template value): stage.min_running_containers = min over the stage\'s planned worlds of '
    'runtime_containers_planned (arena/cmd/lr-plan runtimeContainers: sum over the bundle\'s Deployment manifests of replicas x main '
    'containers named in stage.runtime_containers; ops/factory/preflight/lr_image_preflight_c12/c13 min_running_required refuse any '
    'other value). A V2 case stage plans ONE world (the Gate-A world is the same bundle under another episode id), so the floor is that '
    'world\'s count. The release generator (2244f550623d arena/internal/worldgen/kubernetes.go) renders every Deployment with '
    'replicas: 1 and runtime-named containers only in the per-service Deployment (arena-node, one per service config), arena-traffic '
    '(always) and arena-trace-sink (production.GenerationInput TraceSink: true), so the count is service_count + 2, service_count '
    'MEASURED by the release factory-target for the plan world. Unchanged at 938618dea665 without world_overrides (release review r1 (b), '
    '(e)); this driver never sets a world override.')


def runtime_containers(files, runtime=RUNTIME_CONTAINERS):
    """Port of arena/cmd/lr-plan runtimeContainers over a bundle's files {name: text}: Deployments x replicas x main containers named
    in runtime (replicas default 1). Re-proves the rule on the sealed V1 bundles (tests, evidence)."""
    n = 0
    for name in sorted(files):
        if not name.endswith(('.yaml', '.yml')):
            continue
        for doc in re.split(r'(?m)^---\s*$', files[name]):
            if not re.search(r'(?m)^kind: Deployment\s*$', doc):
                continue
            m = re.search(r'(?m)^  replicas: (\d+)\s*$', doc)
            cs = re.search(r'(?m)^      containers:\n((?:      .*(?:\n|$))*)', doc)
            names = re.findall(r'(?m)^      - name: (\S+)', cs.group(1)) if cs else []
            n += (int(m.group(1)) if m else 1) * sum(1 for c in names if c in runtime)
    return n


def runtime_floor(service_count, replicas=None):
    """The lr-plan runtimeContainers count of a release-generator world: one arena-node per service Deployment x its replicas
    (the generator renders replicas 1; a world override raises a service to 2..3) + arena-traffic + arena-trace-sink."""
    extra = sum(max(0, int(r['replicas']) - 1) for r in (replicas or []))
    return service_count + extra + 2


def world_runtime_floor(world_profile):
    """The same rule on an I1 world-profile.v2: sum of replicas over the Deployment services (runtime-named containers live only
    in Deployments; a StatefulSet application workload carries none) + arena-traffic + arena-trace-sink (= C-F06: small 7,
    large 91, unseen 12; the 19-service p00 world 21)."""
    return sum(int(s['replicas']) for s in world_profile['services'] if s['kind'] == 'deployment') + 2


def guard_floor(service_count, template_value, replicas=None):
    rec = {'value': runtime_floor(service_count, replicas), 'provenance': 'DERIVED', 'rule': GUARD_FLOOR_RULE,
           'inputs': {'service_count': {'value': service_count, 'provenance': 'MEASURED', 'source': 'release factory-target service_count of the plan world'},
                      'runtime_containers': list(RUNTIME_CONTAINERS)},
           'v1_template_value': template_value, 'evidence': GUARD_FLOOR_EVIDENCE,
           'class': 'SAFETY (guard v4 running-container floor; describes the world, never relaxed)'}
    if replicas:
        rec['inputs']['replicas'] = {'value': [dict(r) for r in replicas], 'provenance': 'DECLARED', 'source': 'world_overrides.replicas'}
    return rec


def guard_floor_problems(plan, runners):
    """[] when every RUNNER.json min_running_containers equals the plan world's derived floor (service_count plus the replicas a
    world override adds, + arena-traffic + arena-trace-sink); otherwise the refusal reasons."""
    sc = plan['v2_target']['service_count']
    reps = (plan.get('world_overrides') or {}).get('replicas') or []
    want = runtime_floor(sc, reps)
    out = []
    for name, r in runners:
        if r.get('min_running_containers') != want:
            if reps:
                out.append('GUARD_FLOOR: %s min_running_containers %r is not the derived %d (service_count %d + %d override replicas + '
                           'arena-traffic + arena-trace-sink; GUARD_FLOOR_RULE)' % (name, r.get('min_running_containers'), want, sc, want - sc - 2))
            else:
                out.append('GUARD_FLOOR: %s min_running_containers %r is not the derived %d (service_count %d + arena-traffic + arena-trace-sink; '
                           'GUARD_FLOOR_RULE)' % (name, r.get('min_running_containers'), sc + 2, sc))
    return out


# V2-SC-1 r3 section 0 (S) per-step wall-clock bounds (guard thresholds.wall_clock_s): tighten-only. The planned value is
# min(template, bound) (listed as a changed field); a RUNNER.json above the bound is refused at plan and live gate (review r1 MINOR-1).
WALL_CLOCK_BOUNDS = {'gate-a': 4196, 'episode': 3599}


def wall_clock(template_value, stage):
    bound = WALL_CLOCK_BOUNDS[stage]
    return {'value': min(template_value, bound), 'v1_template_value': template_value, 'bound': bound, 'provenance': 'DERIVED',
            'rule': 'min(V1 template thresholds.wall_clock_s, %s (S) bound %d s; V2-SC-1 r3 section 0)' % (stage, bound)}


def wall_clock_problems(runners):
    out = []
    for stage, name, r in runners:
        v = (r.get('thresholds') or {}).get('wall_clock_s')
        if not isinstance(v, int) or v > WALL_CLOCK_BOUNDS[stage]:
            out.append('WALL_CLOCK: %s thresholds.wall_clock_s %r exceeds the V2-SC-1 r3 (S) %s bound %d s' % (name, v, stage, WALL_CLOCK_BOUNDS[stage]))
    return out


# The executor's class-S window floors (B's Go harness). Families read them here, never as remembered numbers: executor_floors()
# parses the Go source (the executor_config test_constants approach) and falls back to the cited values only when the source is
# absent; tests/families/test_base asserts cited == source, so a Go change breaks a test instead of drifting.
EXECUTOR_FLOORS_CITED = {
    'min_baseline_s': ('MinBaselineBeforeOnset', 'internal/episodeharness/onset.go', 120.0),
    'max_window_s': ('MaxExperimentWindow', 'internal/episodeharness/experiment_v2.go', 3599.0),
    'min_onset_after_baseline_s': ('MinOnsetAfterBaseline', 'internal/episodeharness/experiment_v2.go', 60.0)}
_GO_UNITS = {'Nanosecond': 1e-9, 'Microsecond': 1e-6, 'Millisecond': 1e-3, 'Second': 1.0, 'Minute': 60.0, 'Hour': 3600.0}


def go_duration_s(expr):
    """Seconds of a Go constant expression 'N * time.Unit' / 'time.Unit' (None when it is not of that form)."""
    m = re.fullmatch(r'\s*(?:(\d+(?:\.\d+)?)\s*\*\s*)?time\.(\w+)\s*', expr)
    if not m or m.group(2) not in _GO_UNITS:
        return None
    return float(m.group(1) or 1) * _GO_UNITS[m.group(2)]


RELEASE_ENV = 'FACTORY_V2_RELEASE'   # set by release builds: executor_floors() then refuses the CITED fallback


def executor_floors(arena_root=None, release=None):
    """{'min_baseline_s', 'max_window_s', 'min_onset_after_baseline_s', 'source': {key: 'file:Name = expr'}, 'provenance'}: read from
    the Go source (provenance GO_SOURCE), else the cited values (CITED)."""
    root = arena_root or os.path.join(core.REPO, 'arena')
    out, src, prov = {}, {}, 'GO_SOURCE'
    for key, (name, rel, cited) in EXECUTOR_FLOORS_CITED.items():
        v = None
        try:
            text = core.read_bytes(os.path.join(root, rel)).decode()
            m = re.search(r'(?m)^\s*%s\s*=\s*([^\n/]+)' % name, text)
            v = go_duration_s(m.group(1)) if m else None
        except OSError:
            pass
        if v is None:
            if release if release is not None else bool(os.environ.get(RELEASE_ENV)):
                raise core.Refused('EXECUTOR_FLOORS_SOURCE: arena/%s %s is unreadable under a release build: the cited %g s is never '
                                   'used silently (NIT, review gen-c ea36232)' % (rel, name, cited))
            v, prov = cited, 'CITED'
            src[key] = 'arena/%s %s (cited %g s; source unreadable)' % (rel, name, cited)
        else:
            src[key] = 'arena/%s %s = %s s' % (rel, name, ('%g' % v))
        out[key] = v
    out['source'], out['provenance'] = src, prov
    return out


Q01_CONTRACT_MARKER = b'contract-sha256'   # cmd/quiescence-eval -contract-sha256 (F, factory-v2-gen 0cab68f): a release binary without it is refused


def release_supports_q01_contract(v2q01_path):
    """True when the release quiescence-eval binary carries the -contract / -contract-sha256 flags (2244f550623d / 938618dea665 do not)."""
    try:
        return Q01_CONTRACT_MARKER in core.read_bytes(v2q01_path)
    except OSError:
        return False


def bind_plan_q01(mod, plan):
    """Bind the module instance's Q01 pin to the plan's contract-compiled record (the reviewed tools / preflight checks read it)."""
    q = plan.get('q01_tolerances') or {}
    mod.Q01_TOLERANCES, mod.Q01_TOLERANCES_SHA = q.get('path'), q.get('sha256')
    return mod


def contract_q01_argv(plan, gate_a_end, queues):
    """fo_case's Q01: cmd/quiescence-eval -contract <frozen I4> -contract-sha256 <scientific sha> -tolerances <the contract's compiled record>."""
    e, c, q = plan['episode'], plan.get('contract') or {}, plan.get('q01_tolerances') or {}
    argv = [plan['binaries']['quiescence-eval']['path'], '-stage-dir', e['stage_dir'], '-gate-a-end', gate_a_end, '-episode-id', e['episode_id'],
            '-seed', str(plan['seed']), '-actuator', plan['actuator'], '-target-service', plan['target']['service'],
            '-target-slot', plan['target']['slot'], '-campaign-id', c.get('campaign_id') or '<the contract campaign>',
            '-cluster-uid', plan['cluster']['cluster_uid'], '-contract', c.get('path') or '<NO CONTRACT: plan blocker>',
            '-contract-sha256', c.get('scientific_sha256') or '<NO CONTRACT>', '-tolerances', q.get('path') or '<NO CONTRACT>']
    if queues is True:
        argv.append('-queues-declared')
    elif queues is not False:
        argv.append('[-queues-declared iff the materialized world.json declares queues: %s]' % queues)
    return argv


def contract_q01_problems(plan):
    """[] when the plan's Q01 is the frozen contract's compiled record, re-verified on disk; otherwise the reasons (fail closed)."""
    from v2.iface import contract as ic
    c, q, why = plan.get('contract'), plan.get('q01_tolerances') or {}, []
    if not c or not c.get('path'):
        return ['Q01_CONTRACT_MISSING: the plan names no frozen I4 contract; no V1 record is ever used in its place']
    try:
        doc = core.load(c['path'])
    except (OSError, ValueError) as e:
        return ['Q01_CONTRACT_UNREADABLE: %s: %s' % (c['path'], e)]
    if core.sha_file(c['path']) != c.get('sha256'):
        why.append('Q01_CONTRACT_PIN: %s is not the planned sha256 %s' % (c['path'], c.get('sha256')))
    if ic.scientific_sha256(doc) != c.get('scientific_sha256') or doc.get('scientific_sha256') != c.get('scientific_sha256'):
        why.append('Q01_CONTRACT_SCIENTIFIC: scientific_sha256 %s is not the planned %s' % (ic.scientific_sha256(doc), c.get('scientific_sha256')))
    tol = (doc.get('acceptance') or {}).get('tolerances') or {}
    if tol.get('sha256') != q.get('sha256') or not q.get('path') or not os.path.isfile(q['path']) or core.sha_file(q['path']) != tol.get('sha256'):
        why.append('Q01_RECORD: %s is not the contract tolerances record %s' % (q.get('path'), tol.get('sha256')))
    if q.get('sha256') in ic.V1_RECORD_SHAS or any(q.get('sha256') == b['q01']['sha256'] for b in BINDINGS.values()):
        why.append('Q01_V1_RECORD_GOVERNING: %s is a V1 record (never governing in V2)' % q.get('sha256'))
    if not release_supports_q01_contract(plan['binaries']['quiescence-eval']['path']):
        why.append('Q01_CONTRACT_UNSUPPORTED_BY_RELEASE: release quiescence-eval %s has no -contract (2244f550623d / 938618dea665): no V1 fallback'
                   % plan['binaries']['quiescence-eval']['path'])
    return why


def contract_ref(contract):
    """{'path', 'sha256'} (+ world_profile_path / executor_config_path / tolerances_path) of the frozen I4 contract a plan binds."""
    from v2.iface import contract as ic
    c = dict(contract) if isinstance(contract, dict) else {'path': contract}
    c['sha256'] = core.sha_file(c['path'])
    doc = core.load(c['path'])
    c['scientific_sha256'] = ic.scientific_sha256(doc)
    c['contract_id'] = doc.get('contract_id')
    c.setdefault('campaign_id', (doc.get('scope') or {}).get('campaign_id') or doc.get('contract_id'))
    tol = (doc.get('acceptance') or {}).get('tolerances') or {}
    tp = c.get('tolerances_path') or tol.get('path')
    if tp and not os.path.isabs(tp):
        tp = os.path.join(os.path.dirname(os.path.abspath(c['path'])), tp)
    c['tolerances'] = {'path': tp, 'sha256': tol.get('sha256'), 'schema': tol.get('schema')}
    return c


def evaluator_digest(repo=None):
    """sha256 over the V2 evaluator package code (ops/factory/v2/evaluator/*.py, tests excluded; '<sha256>  <name>' lines): the pin
    of the contract-driven queue-admission entry point and everything it imports."""
    d = os.path.join(repo or core.REPO, 'ops', 'factory', 'v2', 'evaluator')
    rows = ['%s  %s\n' % (core.sha_file(os.path.join(d, n)), n) for n in sorted(os.listdir(d)) if n.endswith('.py')]
    return core.sha_bytes(''.join(rows).encode())


def queue_admission_out(plan):
    return os.path.join(plan['episode']['evaluator_private'], 'checks', 'QUEUE-ADMISSION-V2.json')


def queue_admission_argv(plan, seal_pin):
    """F's contract-driven queue admission on the sealed E2 stage: thresholds / windows from the frozen I4 contract only."""
    c = plan['contract']
    argv = [core.PYTHON, '-I', '-B', os.path.join(core.REPO, QUEUE_ADMISSION_ENTRY), 'queue-admission', '--contract', c['path'],
            '--stage', plan['episode']['stage_dir'], '--seal-pin', seal_pin, '--out', queue_admission_out(plan)]
    for k, opt in (('world_profile_path', '--world-profile'), ('executor_config_path', '--executor-config'), ('tolerances_path', '--tolerances')):
        if c.get(k):
            argv += [opt, c[k]]
    return argv


# ---------------------------------------------------------------- the per-family instance of the reviewed module

def _wrap_module(mod, ad):
    """Rebind the family constants and wrap the family-literal builders in a fresh instance of the reviewed f06_smoke bytes."""
    o = {n: getattr(mod, n) for n in ('gate_a_go', 'launch_config', 'episode_runner_config', 'q01_argv', 'steps', 'conformance', 'preflight_checks',
                                      'print_steps', 'verify_authorization')}
    q = ad.q01()
    mod.ACTUATOR, mod.SCENARIO, mod.FAMILY, mod.AUTHORITY, mod.AUTHORITY_SHA = ad.actuator, ad.scenario, ad.family, ad.authority, ad.authority_sha256
    mod.Q01_TOLERANCES, mod.Q01_TOLERANCES_SHA, mod.SEED_GRANT, mod.CLASSIFICATION = None, None, ad.seed_grant, CLASSIFICATION  # bound per plan
    mod.PLAN_TOOLS = core.PLAN_TOOLS + (('world-judge',) if ad.needs_topic else ())
    mod.AUTH_SCHEMA, mod.PLAN_SCHEMA = AUTH_SCHEMA, PLAN_SCHEMA
    mod.TOOLCHAIN = {n: v for n, v in core.TOOLCHAIN.items() if n != 'driver_bad'}
    mod.TOOLCHAIN[ad.driver_key] = GATE_A_DRIVERS[ad.driver_key]
    mod.CHECK_TOOLS, mod.CHECK_TOOL_PINS = dict(core.CHECK_TOOLS), dict(core.CHECK_TOOL_PINS)
    # The family cases still expect the in-episode executor remediation and its R-REM-1 check (F06 no longer does: the Python
    # connector is the only executor). Their expectations were written for the removed arena-gate executor.
    mod.EXECUTOR_REMEDIATION = True
    cat = CATALOGUES[ad.catalogue]
    mod.REMEDIATION_CATALOGUE_DIGEST = cat['digest']
    ck, ck_rel, ck_sha = cat['checker']
    if ck != 'remediation_check':  # the v1 checker stays (the reviewed authorization pins its plan copy); v2 adds its own, pinned
        mod.CHECK_TOOLS[ck], mod.CHECK_TOOL_PINS[ck] = ck_rel, ck_sha
    o['remediation_argv'] = mod.remediation_argv
    pre = 'V2-FO-%s' % ad.code

    def gate_a_go(plan, auth_sha, operator, rc_sha):
        go = o['gate_a_go'](plan, auth_sha, operator, rc_sha)
        go['step'] = go['step'].replace('V2-F06', pre)
        go['scope'] = go['scope'].replace('V2-F06', pre)
        if ad.provider_opt_in:
            go.update(provider_actuator=ad.provider_opt_in['actuator'], provider_qualify_operator=ad.provider_opt_in['qualify_operator'])
        return go

    def launch_config(plan, *a, **kw):
        L = o['launch_config'](plan, *a, **kw)
        L['roots'][0].update(kind=ad.target_kind, slot=plan['target']['slot'])
        L['receipts'][0]['gate_slot'] = plan['target']['slot']
        return L

    def episode_runner_config(plan, launch_sha, receipt_sha):
        rc = o['episode_runner_config'](plan, launch_sha, receipt_sha)
        rc.pop('bad_deploy_allow', None)  # F06 only (the template of a non-F06 slot has none)
        rc['step'] = rc['step'].replace('V2-F06', pre)
        rc['min_running_containers'] = plan['guard_floor']['value']
        if ad.catalogue == 'v2':  # the E2 stage only (Gate-A clears it, as it clears the mode)
            rc['experiment_env'] = dict(rc['experiment_env'], **{ENV_CATALOGUE: cat['version']})
        rc['thresholds'] = dict(rc['thresholds'], wall_clock_s=min(rc['thresholds']['wall_clock_s'], WALL_CLOCK_BOUNDS['episode']))
        return rc

    def q01_argv(plan, gate_a_end='<GATE_A_VERDICT time from SMOKE-LEDGER.jsonl>', queues='<from the world artifact>'):
        return contract_q01_argv(plan, gate_a_end, queues)

    def steps(plan):
        out = []
        rem = ad.remediation
        for sid, kind, title, payload in o['steps'](plan):
            if sid == 'gate-a.runner':
                title = title.replace('qual_driver_v6_def010.py', os.path.basename(plan['toolchain'][ad.driver_key]['path']))
            elif sid == 'credentials':
                title = title.replace('F-BAD-DEPLOY', ad.actuator)
            elif sid == 'episode.config':
                title = title.replace('BAD-DEPLOY-ALLOWANCE.json + ', '')
            elif sid == 'episode.result':
                title = title.replace('rollout_undo SUCCEEDED rc 0, STARTED < FINISHED < RECOVERY_REQUESTED',
                                      ('%s SUCCEEDED rc 0, STARTED < FINISHED < RECOVERY_REQUESTED' % rem['action']) if rem['execute'] else
                                      'decision %s %s not executed, outcome NO_ACTION, no record, no events' % (rem['action'], rem['reason']))
            elif sid == 'q01':
                title = title.replace('C12 v2', q['short'])
            out.append((sid, kind, title, payload))
            if sid == 'episode.seal' and ad.catalogue == 'v2':  # B-1 delta review MINOR-1: on sealed evidence
                out.append(('target-identity', 'check', 'first-case acceptance on the SEALED stage: inputs verified against SHA256SUMS (shas '
                            'recorded); journal target_identity known, no TARGET_REPLACED in the journal / manifest / evaluator view (required), '
                            'exactly one target pod series in the exported up{} over [applied, cleared]; missing evidence FAILS the case, a '
                            'replaced target is INVALID (integrity, observe-only) and writes the V2 STOP',
                            [os.path.join(plan['episode']['stage_dir'], 'run', 'journal', plan['episode']['episode_id'], ad.actuator + '.json'),
                             mod.manifest_path(plan), os.path.join(plan['episode']['stage_dir'], 'prometheus-export', 'up.json'),
                             os.path.join(plan['episode']['evaluator_private'], 'EVALUATOR-VIEW.json')]))
            if sid == 'q01' and ad.queue_admission:
                out.append(('queue-admission', 'run', 'queue admission %s: the contract-driven V2 entry point (run_evaluator.py queue-admission, '
                            'every threshold and window from the frozen I4 contract %s, the sealed E2 stage pinned by its episode.seal sum): '
                            'PASS continues, FAIL is recorded (the case FAILED, not imported), MISSING / REFUSED / error HALT (V2 STOP '
                            'written); the V1 lr_queue_effect_evidence.py never runs' % (
                                ad.queue_admission['rules'], (plan.get('contract') or {}).get('sha256', '<NONE: plan blocker>')),
                            {'argv': queue_admission_argv(plan, '<the episode.seal STAGE-SEAL.sha256>') if plan.get('contract') else None,
                             'stdout': queue_admission_out(plan) + '.stdout', 'timeout_s': 900}))
        return out

    def conformance(plan):
        rows = o['conformance'](plan)
        rem = ad.remediation
        for r in rows:
            if r['check'] == 'Q01 (C12 v2 record, F06 binding)':
                r['check'] = 'Q01 (%s record, %s binding)' % (q['short'], ad.code)
            elif r['check'] == 'remediation evidence (M3 acceptance)':
                r['binding'] = (('review M3: REMEDIATION_FINISHED SUCCEEDED, %s, RECOVERY_VERIFIED' % rem['action']) if rem['execute'] else
                                'R-REM-1 1c: decision %s %s, outcome NO_ACTION, no record, no events; RECOVERY_VERIFIED by restoration' % (rem['action'], rem['reason']))
            elif r['check'] == 'R-REM-1 (1a/1b/1f + mode)' and ad.catalogue == 'v2':
                r.update(check='R-REM-1 v2 (1a/1b/1f + observe-only + mode)', binding='remediation_check_v2.py c89469a1; catalogue v2 digest e263f814',
                         record_sha256='catalogue %s; tool %s' % (plan['remediation_catalogue_digest'], plan['checks_toolchain'][ck]['sha256']))
            elif r['check'] == 'FO-ADMIT-0 export separation':
                r['command'] = r['command'].replace(os.path.join(HERE, 'f06_smoke.py'), os.path.join(HERE, 'fo_case.py'))
            elif r['check'] == 'F07/F08 queue admission':
                if ad.queue_admission:
                    qa = plan.get('queue_admission') or {}
                    r.update(binding='%s contract-driven (frozen I4 contract %s; MISSING / REFUSED / error -> HALT, FAIL -> record; no V1 '
                                     'record or V1 tool)' % (ad.queue_admission['rules'], (plan.get('contract') or {}).get('sha256')),
                             command=' '.join(queue_admission_argv(plan, '<STAGE-SEAL.sha256>')) if plan.get('contract') else
                             'BLOCKED: no frozen I4 contract in the plan',
                             record=queue_admission_out(plan),
                             record_sha256='evaluator %s' % (qa.get('entry') or {}).get('evaluator_sha256'),
                             status='RUN' if plan.get('contract') else 'BLOCKED')
                else:
                    r['status'] = 'NOT_APPLICABLE (%s)' % ad.code
        return rows + ad.conformance_rows(plan)

    def preflight_checks(plan, *a, **kw):
        return [(n.replace('Q01 RECORD PIN (C12 v2)', 'Q01 RECORD PIN (%s)' % q['short']), ok, d) for n, ok, d in o['preflight_checks'](plan, *a, **kw)]

    def print_steps(plan, plan_sha, out=sys.stdout, written=False):
        buf = io.StringIO()
        o['print_steps'](plan, plan_sha, buf, written)
        out.write(buf.getvalue().replace('# FACTORY-V2 F06 SMOKE DRY RUN', '# FACTORY-V2 %s FAULT-ONLY CASE DRY RUN' % ad.code, 1))

    def verify_authorization(path, plan, plan_sha):
        """The reviewed check (schema = fo-case; driver_sha256 = f06_smoke.py and the R-REM-1 checker pins) plus the fo-case pins."""
        a, sha = o['verify_authorization'](path, plan, plan_sha)
        return ad.verify_authorization_extra(a, plan), sha

    def remediation_argv(plan):
        """R-REM-1 through the family catalogue's checker (v1: the reviewed call; v2: remediation_check_v2.py c89469a1 with
        --catalogue-version v2 and the v2 digest)."""
        if ad.catalogue == 'v1':
            return o['remediation_argv'](plan)
        return mod.check_argv(plan, ck, mod.manifest_path(plan), '--mode', 'true', '--episode-id', plan['episode']['episode_id'],
                              '--catalogue-digest', plan['remediation_catalogue_digest'], '--catalogue-version', cat['version'])

    def experiment_id(plan):
        return 'v2-fo-%s-%s' % (ad.code.lower(), plan['seed_record']['case_id'])

    def episode_result_problems(plan):
        return generic_result_problems(mod, ad, plan)

    for name, fn in (('gate_a_go', gate_a_go), ('launch_config', launch_config), ('episode_runner_config', episode_runner_config),
                     ('q01_argv', q01_argv), ('steps', steps), ('conformance', conformance), ('preflight_checks', preflight_checks),
                     ('print_steps', print_steps), ('verify_authorization', verify_authorization), ('experiment_id', experiment_id),
                     ('episode_result_problems', episode_result_problems), ('smoke_ids', ad.case_ids), ('remediation_argv', remediation_argv)):
        setattr(mod, name, fn)
    return mod


def family_core(ad):
    """A private instance of the reviewed f06_smoke bytes for one family (refused unless the file is the reviewed sha). It shares the
    exception classes, StopWatch and every path constant of the loaded f06_smoke (so a patched V2 root is the same in both)."""
    raw = core.read_bytes(core.__file__)
    if core.sha_bytes(raw) != REVIEWED_CORE_SHA:
        raise core.Refused('%s is not the reviewed f06_smoke.py %s' % (core.__file__, REVIEWED_CORE_SHA))
    spec = importlib.util.spec_from_loader('fo_core_' + ad.code.lower(), loader=None)
    mod = importlib.util.module_from_spec(spec)
    mod.__file__ = core.__file__
    exec(compile(raw, core.__file__, 'exec'), mod.__dict__)
    for n in ('Refused', 'StepFailed', 'StopWatch', 'V2_ROOT', 'SMOKE_ROOT', 'V2_STOP', 'V2_LOCK', 'V1_STOP_PATHS', 'V1_STOP_GLOB', 'RELEASE_ROOT'):
        setattr(mod, n, getattr(core, n))
    return _wrap_module(mod, ad)


def generic_result_problems(mod, ad, plan):
    """f06_smoke.episode_result_problems with the family's remediation expectation (the reviewed one hard-codes rollout_undo).
    Accepted strictness (review r1 NIT-6): a mode-true F05/F09 case whose decision reason is EFFECT_NOT_OBSERVED (not NOT_SUPPORTED) is
    FAILED (disposition INCONCLUSIVE), as the F06 result check is strict; R-REM-1 1c itself treats the outcome as a label."""
    st, ep, act, exp = plan['episode']['stage_dir'], plan['episode']['episode_id'], plan['actuator'], ad.remediation
    why = []

    def jload(p):
        try:
            return mod.load(p)
        except (OSError, ValueError) as e:
            why.append('%s: %s' % (p, e))
            return None
    res = jload(os.path.join(st, 'state', 'RESULT.json'))
    if res is not None and not mod.stage_complete(res):
        why.append('RESULT.json is not complete: result %r guard %r namespace_present_after %r aborted %r' % (
            res.get('result'), res.get('guard'), res.get('namespace_present_after'), res.get('aborted')))
    m = jload(mod.manifest_path(plan))
    if m is not None:
        rem = m.get('remediation') or {}
        if rem.get('factory_auto_remediation') is not True:
            why.append('manifest remediation mode %r is not true' % rem.get('factory_auto_remediation'))
        if rem.get('catalogue_digest') != plan['remediation_catalogue_digest']:
            why.append('remediation catalogue digest %r is not the release %s' % (rem.get('catalogue_digest'), plan['remediation_catalogue_digest']))
        fs = [f for f in rem.get('faults') or [] if f.get('fault_id') == act]
        if len(fs) != 1:
            why.append('manifest remediation has %d %s records' % (len(fs), act))
        elif exp['execute']:
            f = fs[0]
            d, r = f.get('decision') or {}, f.get('record') or {}
            if d.get('action') != exp['action'] or not d.get('execute'):
                why.append('remediation decision %r is not an executed %s' % (d, exp['action']))
            if f.get('outcome') != 'SUCCEEDED' or r.get('rc') != 0:
                why.append('remediation outcome %r rc %r (REMEDIATION_FINISHED SUCCEEDED required)' % (f.get('outcome'), r.get('rc')))
            if r.get('namespace') != plan['episode']['namespace'] or r.get('target') != plan['target']['service']:
                why.append('remediation acted on %s/%s, not %s/%s' % (r.get('namespace'), r.get('target'), plan['episode']['namespace'], plan['target']['service']))
            names = [x.get('name') for x in f.get('events') or []]
            if names != ['REMEDIATION_STARTED', 'REMEDIATION_FINISHED', 'RECOVERY_REQUESTED']:
                why.append('remediation events %r are not STARTED, FINISHED, RECOVERY_REQUESTED' % names)
        else:
            f = fs[0]
            d = f.get('decision') or {}
            if d.get('action') != exp['action'] or d.get('execute') or d.get('reason') != exp['reason']:
                why.append('remediation decision %r is not the catalogued %s / %s (no action)' % (d, exp['action'], exp['reason']))
            if f.get('outcome') != 'NO_ACTION' or f.get('record') is not None or f.get('events'):
                why.append('remediation outcome %r record %r events %r (NO_ACTION, no record, no events required)' % (
                    f.get('outcome'), f.get('record'), [x.get('name') for x in f.get('events') or []]))
        if (m.get('decision') or {}).get('recovery_class') != 'RECOVERED':
            why.append('manifest recovery class %r' % (m.get('decision') or {}).get('recovery_class'))
        faults = (m.get('phases') or {}).get('faults') or []
        if not faults or (faults[0].get('recovery') or {}).get('criterion') != 'RECOVERED':
            why.append('manifest fault recovery criterion is not RECOVERED')
    j = jload(os.path.join(st, 'run', 'journal', ep, act + '.json'))
    if j is not None and (j.get('state') != 'RECOVERY_VERIFIED' or j.get('recovery') != 'RECOVERED'):
        why.append('journal state %r recovery %r (RECOVERY_VERIFIED / RECOVERED required)' % (j.get('state'), j.get('recovery')))
    why += mod.guard_problems(st)
    return why


def _ts(v):
    """RFC 3339 (manifest) -> epoch seconds."""
    import datetime
    t = str(v).rstrip('Z')
    frac = 0.0
    if '.' in t:
        t, f = t.split('.', 1)
        frac = float('0.' + ''.join(ch for ch in f if ch.isdigit())) if any(ch.isdigit() for ch in f) else 0.0
    return datetime.datetime.strptime(t, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp() + frac


def _walk(o):
    if isinstance(o, dict):
        for k, v in o.items():
            yield k, v
            yield from _walk(v)
    elif isinstance(o, list):
        for v in o:
            yield from _walk(v)


def target_identity_problems(plan, actuator):
    """First-case acceptance for catalogue v2 (release review 938618dea665 r1 B-1): the target pod is the same instance across the
    effect window. Runs after episode.seal (B-1 delta review MINOR-1): the stage inputs (journal record, dataset manifest, exported
    up{}) must each be listed in the sealed stage SHA256SUMS with their current sha256, and SHA256SUMS must be the stage seal pin;
    the evaluator view (outside the stage, written before the seal) is hashed and recorded. Requires: a known journal target_identity
    (the pod UID the fault was applied to) and no TARGET_REPLACED recovery failure; no manifest fault phase stopped TARGET_REPLACED;
    the evaluator view present (MINOR-2), with no TARGET_REPLACED and no other target_identity; exactly ONE target-deployment pod in
    up{} over [applied_at, cleared_at] (a restart / replacement creates a new pod name).
    Returns (problems, record, replaced): replaced is True when the evidence shows a replaced target (an integrity event under
    observe-only: INVALID + V2 STOP), False for missing or unreadable evidence (the case FAILS)."""
    st, ep, svc = plan['episode']['stage_dir'], plan['episode']['episode_id'], plan['target']['service']
    jp = os.path.join(st, 'run', 'journal', ep, actuator + '.json')
    mp = core.manifest_path(plan)
    up_p = os.path.join(st, 'prometheus-export', 'up.json')
    view = os.path.join(plan['episode']['evaluator_private'], 'EVALUATOR-VIEW.json')
    why, rep, rec = [], [], {'inputs': {}}
    # -- sealed inputs
    try:
        sums_raw = core.read_bytes(os.path.join(st, 'SHA256SUMS'))
        pin = core.read_bytes(st + '.SEAL.sha256').decode().strip()
        sums = dict(reversed(ln.split('  ', 1)) for ln in sums_raw.decode().splitlines() if ln.strip())
        rec['seal_sha256'] = core.sha_bytes(sums_raw)
        if core.sha_bytes(sums_raw) != pin:
            why.append('stage SHA256SUMS %s is not the seal pin %s' % (core.sha_bytes(sums_raw), pin))
    except (OSError, ValueError) as e:
        return ['the stage seal is unreadable (target identity runs after episode.seal): %r' % e], rec, False
    for p in (jp, mp, up_p):
        rel = os.path.relpath(p, st)
        got = core.sha_file(p) if os.path.isfile(p) else None
        rec['inputs'][rel] = got
        if got is None or sums.get(rel) != got:
            why.append('input %s (%s) is not its sealed SHA256SUMS entry %s' % (rel, got, sums.get(rel)))
    rec['inputs']['evaluator-private/EVALUATOR-VIEW.json'] = core.sha_file(view) if os.path.isfile(view) else None
    if why:
        return why, rec, False
    # -- the evidence
    j, m = core.load(jp), core.load(mp)
    uid = j.get('target_identity') or ''
    rec['target_identity'] = uid
    if not uid or j.get('target_identity_known') is not True:
        why.append('journal target identity %r known %r: the target instance is not established' % (uid, j.get('target_identity_known')))
    if j.get('recovery_failure') == 'TARGET_REPLACED':
        rep.append('journal recovery_failure TARGET_REPLACED')
    fs = [f for f in (m.get('phases') or {}).get('faults') or [] if f.get('fault_id') == actuator]  # NIT-1: the exact actuator
    if len(fs) != 1:
        return why + rep + ['manifest has %d fault phase records for %s' % (len(fs), actuator)], rec, bool(rep)
    f = fs[0]
    for ph in ('effect', 'recovery'):
        if (f.get(ph) or {}).get('stop_reason') == 'TARGET_REPLACED':
            rep.append('manifest %s phase stopped TARGET_REPLACED' % ph)
    if not os.path.isfile(view):
        why.append('the evaluator view %s is missing (required for a catalogue-v2 family: MINOR-2)' % view)
    else:
        try:
            v = core.load(view)
            ids = {x for k, x in _walk(v) if k == 'target_identity' and x}
            if any(x == 'TARGET_REPLACED' for _, x in _walk(v)):
                rep.append('evaluator view records TARGET_REPLACED')
            if uid and ids - {uid}:
                rep.append('evaluator view names other target identities %s (journal %s)' % (sorted(ids - {uid}), uid))
            rec['evaluator_view_identities'] = sorted(ids)
        except (OSError, ValueError) as e:
            why.append('evaluator view unreadable: %r' % e)
    try:
        a0, a1 = _ts(f['applied_at']), _ts(f['cleared_at'])
        up = core.load(up_p)
        pat = re.compile(r'^%s-[a-z0-9]+-[a-z0-9]+$' % re.escape(svc))
        pods = sorted({x['metric'].get('pod') for x in up['data']['result'] if pat.match(x['metric'].get('pod') or '')
                       and any(a0 <= float(t) <= a1 for t, _ in x['values'])})
    except (OSError, ValueError, KeyError, TypeError) as e:
        return why + rep + ['effect window / up{} export unreadable: %r' % e], rec, bool(rep)
    rec.update(window=[f['applied_at'], f['cleared_at']], target_pods=pods)
    if len(pods) > 1:
        rep.append('target %s has %d pod series over the effect window [%s, %s]: %s (a replacement)' % (svc, len(pods), f['applied_at'], f['cleared_at'], pods))
    elif not pods:
        why.append('target %s has no pod series over the effect window [%s, %s]' % (svc, f['applied_at'], f['cleared_at']))
    return why + rep, rec, bool(rep)


# ---------------------------------------------------------------- adapters

class FamilyAdapter:
    """The interface. Subclasses set the data; build() returns {'plan', 'files', 'copies'} (nothing written); core() the module
    that plans, prints and executes the family's plans."""
    code = family = actuator = None
    refusal = None              # an exact authority / contract reason: the adapter refuses every plan
    binding = None              # BINDINGS key: the V1 release whose template and Q01 record bind the family
    template = None             # the sealed V1 slot read (only) as the configuration template
    template_sums_sha256 = None
    authority = authority_sha256 = None
    driver_key = None
    target_kind = None
    provider_opt_in = None      # {'actuator', 'qualify_operator'} for an IMPLEMENTED_UNVERIFIED provider actuator
    remediation = None          # the expected R-REM-1 decision under mode true
    catalogue = 'v1'            # CATALOGUES key; restart_workload families run mode true only under 'v2' (observe-only)
    restart_workload = False    # F07/F08: mode true admitted only under catalogue v2 (mode_basis_problems); refused under v1
    queue_admission = None      # {'rules': 'K0-K7' | 'R0-R5'}
    needs_topic = False
    seed_grant = None
    scenario = 'E2'
    holds = ()                  # [{'id', 'kind', 'ref'(, 'record')}]: enforced at authorization (AUTHORIZATION_REQUIRED), never at planning

    def refuse_if_unsupported(self):
        if self.refusal:
            raise core.Refused('%s (%s) is not runnable by the V2 fault-only driver: %s' % (self.code, self.actuator, self.refusal))

    def module(self):
        self.refuse_if_unsupported()
        return family_core(self)

    def q01(self):
        """The GOVERNING Q01 record of a fo-case plan: always the frozen I4 contract's compiled tolerances record (bound per plan,
        plan['q01_tolerances']); never a V1 record. The V1 C12 v2 / C13 v3 records are v1_q01_reference() labels only."""
        return {'path': None, 'sha256': None, 'contract': 'the frozen I4 contract acceptance.tolerances (compiled)', 'short': 'contract-compiled'}

    def v1_q01_reference(self):
        """The V1 Q01 record this family's V1 template slot was judged under: a V1_REFERENCE label, never governing."""
        if not self.binding:
            return None
        return dict(BINDINGS[self.binding]['q01'], provenance='V1_REFERENCE', governing=False)

    def release_binding(self, rev):
        b = BINDINGS[self.binding]
        return {'v1_release': b['v1_release'], 'v1_revision': b['v1_revision'], 'q01_v1_reference': self.v1_q01_reference(),
                'v2_runtime_and_generator': rev,
                'note': 'the V1 release binds the configuration template slot only (its Q01 record is a V1_REFERENCE label); the '
                        'governing Q01 record is the frozen I4 contract\'s compiled record; every binary, the runtime image and the world '
                        'generator are the V2 release %s, and the world is re-judged by its factory-target' % rev[:12]}

    def case_ids(self, case, seed, generator_sha):
        def h(kind):
            return 'ep-' + core.sha_bytes(('arena.v2.fo.%s|%s|%s|%d|%s' % (self.code.lower(), kind, case, seed, generator_sha)).encode())[:20]
        return case, h('episode'), h('gate-a')

    def catalogue_problems(self, rel_bin_dir, catalogue=None):
        """The mode-true rule (release review r1 B-1): a restart_workload family (F07/F08) runs mode true only under catalogue v2 and is
        refused under v1; catalogue v2 needs a release whose arena-gate carries it (never 2244f550623d) and the pinned basis reviews."""
        cat = catalogue or self.catalogue
        why = []
        if cat not in CATALOGUES:
            return ['unknown remediation catalogue %r' % cat]
        if (self.restart_workload or (self.remediation or {}).get('action') == 'restart_workload') and cat != 'v2':  # C2: fail closed on the
            # remediation action itself, so a family module still declaring an executed restart_workload under v1 is refused, never run
            why.append('%s mode true under remediation catalogue %s is refused: a restart_workload family runs mode true only under the '
                       'observe-only catalogue v2 (M-3 review option 1; release review 938618dea665 r1 B-1)' % (self.code, CATALOGUES[cat]['version']))
        if cat == 'v2':
            if not release_supports_catalogue_v2(os.path.join(rel_bin_dir, 'arena-gate')):
                why.append('remediation catalogue v2 is refused on this release: its arena-gate %s does not carry %s / %s (2244f550623d has no '
                           'catalogue v2; use --release 938618dea665)' % (os.path.join(rel_bin_dir, 'arena-gate'), ENV_CATALOGUE, CATALOGUES['v2']['version']))
        return why

    def requirement_problems(self, plan):
        """Review r1 MINOR-3: the adapter's own requirements, never the plan's say-so: a provider opt-in, the restart review and the
        queue admission the family needs must be present in the plan exactly as the adapter declares them."""
        if self.code == 'F06':
            return []
        why = []
        if (self.provider_opt_in or None) != plan.get('provider_opt_in'):
            why.append('%s provider opt-in %r is not the adapter\'s %r' % (self.code, plan.get('provider_opt_in'), self.provider_opt_in))
        rc = plan.get('remediation_catalogue') or {}
        cat = CATALOGUES[self.catalogue]
        if rc.get('version') != cat['version'] or rc.get('digest') != cat['digest'] or plan.get('remediation_catalogue_digest') != cat['digest']:
            why.append('%s remediation catalogue %r / digest %r is not the adapter\'s %s %s' % (self.code, rc, plan.get('remediation_catalogue_digest'),
                                                                                             cat['version'], cat['digest']))
        if bool(self.queue_admission) != bool(plan.get('queue_admission')) or (self.queue_admission and plan['queue_admission'].get('rules') != self.queue_admission['rules']):
            why.append('%s queue admission %r is not the adapter\'s %r' % (self.code, plan.get('queue_admission'), self.queue_admission))
        if plan.get('remediation_expectation') != self.remediation:
            why.append('%s remediation expectation %r is not the adapter\'s %r' % (self.code, plan.get('remediation_expectation'), self.remediation))
        return why

    def verify_authorization_extra(self, a, plan):
        why = self.requirement_problems(plan)
        if a.get('family') != self.code or a.get('actuator') != plan['actuator']:
            why.append('family/actuator %r/%r is not the plan %s/%s' % (a.get('family'), a.get('actuator'), self.code, plan['actuator']))
        for key, path in (('fo_case_sha256', os.path.join(HERE, 'fo_case.py')), ('adapters_sha256', os.path.join(HERE, 'adapters.py'))):
            if a.get(key) != core.sha_file(path):
                why.append('%s %r is not the running %s' % (key, a.get(key), os.path.basename(path)))
        if a.get('families_sha256') != families_digest():
            why.append('families_sha256 %r is not the running families/ code %s (families_digest)' % (a.get('families_sha256'), families_digest()))
        why += self.hold_problems(a)
        po = plan.get('provider_opt_in')
        if po and a.get('provider_qualify_operator') != po['qualify_operator']:
            why.append('provider_qualify_operator %r is not the plan opt-in %r (IMPLEMENTED_UNVERIFIED %s)' % (a.get('provider_qualify_operator'), po['qualify_operator'], po['actuator']))
        if self.catalogue == 'v2':
            ck = CATALOGUES['v2']['checker']
            if a.get('remediation_catalogue') != CATALOGUES['v2']['version']:
                why.append('remediation_catalogue %r is not %s (the authorization must name catalogue v2)' % (a.get('remediation_catalogue'), CATALOGUES['v2']['version']))
            if a.get('remediation_check_v2_sha256') != ck[2] or ((plan.get('checks_toolchain') or {}).get(ck[0]) or {}).get('sha256') != ck[2]:
                why.append('remediation_check_v2_sha256 %r / plan copy is not the pinned %s' % (a.get('remediation_check_v2_sha256'), ck[2]))
        if why:
            raise core.Refused('authorization refused: ' + '; '.join(why))
        return a

    def conformance_rows(self, plan):
        rows = [{'check': 'guard running-container floor (derived)', 'binding': 'GUARD_FLOOR_RULE (lr-plan runtimeContainers; lr_image_preflight min_running_required)',
                 'command': 'fo_case plan / live gate: every RUNNER.json min_running_containers == service_count + 2 (refused otherwise)',
                 'record': 'plan.guard_floor', 'record_sha256': 'value %d DERIVED (V1 template %r)' % (plan['guard_floor']['value'], plan['guard_floor']['v1_template_value']),
                 'status': 'RUN'}]
        po = plan.get('provider_opt_in')
        if po:
            rows.append({'check': 'provider opt-in (IMPLEMENTED_UNVERIFIED actuator)', 'binding': 'arena-gate qualify ARENA_PROVIDER_QUALIFY_OPERATOR via '
                         'the Gate-A OPERATOR-GO provider_actuator / provider_qualify_operator (qual driver PROVIDER_OPT_IN step)',
                         'command': 'gate-a.go writes provider_actuator=%s provider_qualify_operator=%s; the authorization must name the same operator id'
                         % (po['actuator'], po['qualify_operator']), 'record': os.path.join(plan['episode']['gate_a_dir'], 'config', 'OPERATOR-GO.json'),
                         'record_sha256': '<produced>', 'status': 'RUN'})
        if not self.remediation['execute'] and self.catalogue == 'v1':
            rows.append({'check': 'remediation NOT_SUPPORTED (catalogue none)', 'binding': 'arena.remediation-catalogue.v1 %s -> none; R-REM-1 1c label' % self.actuator,
                         'command': 'episode.result + remediation-check', 'record': core.manifest_path(plan),
                         'record_sha256': 'catalogue %s' % plan['remediation_catalogue_digest'], 'status': 'RUN (NOT_SUPPORTED record expected)'})
        if self.catalogue == 'v2':
            rows.append({'check': 'remediation observe-only (catalogue v2)', 'binding': 'arena.remediation-catalogue.v2 %s -> restart_workload observe_only; '
                         'basis: %s %s (NO BLOCKER) + %s (adoption GO)' % (self.actuator, os.path.basename(MODE_TRUE_REVIEW[0]), MODE_TRUE_REVIEW[1][:8],
                                                                             os.path.basename(ADOPTION_GO)),
                         'command': 'E2 env %s=%s (Gate-A cleared); episode.result: decision restart_workload execute=false %s, NO_ACTION, no record, no '
                         'events' % (ENV_CATALOGUE, CATALOGUES['v2']['version'], OBSERVE_ONLY_REASON), 'record': core.manifest_path(plan),
                         'record_sha256': 'catalogue %s' % plan['remediation_catalogue_digest'], 'status': 'RUN'})
            rows.append({'check': 'target identity across the effect window (no TARGET_REPLACED)', 'binding': 'release review 938618dea665 r1 B-1 '
                         'first-case acceptance', 'command': 'fo_case FoLiveRun.h_target_identity (adapters.target_identity_problems)',
                         'record': os.path.join(plan['episode']['stage_dir'], 'run', 'journal'), 'record_sha256': '<produced>', 'status': 'RUN'})
        return rows

    # ------------------------------------------------------------------ template + eligibility

    def load_template(self, template, sums_sha256=None):
        """The template files, each verified against the sealed slot SHA256SUMS (pinned by sha256). Read-only."""
        sums_path = os.path.join(template, 'SHA256SUMS')
        raw = core.read_bytes(sums_path)
        want = sums_sha256 or self.template_sums_sha256
        if core.sha_bytes(raw) != want:
            raise core.Refused('%s template %s is not the pinned sealed slot (sha256 %s, pinned %s)' % (self.code, sums_path, core.sha_bytes(raw), want))
        sums = {}
        for ln in raw.decode().splitlines():
            if ln.strip():
                h, name = ln.split(None, 1)
                sums[name.strip()] = h
        out = {}
        for rel in TEMPLATE_FILES:
            p = os.path.join(template, rel)
            got = core.sha_file(p)
            if sums.get(rel) != got:
                raise core.Refused('%s template file %s (%s) is not its sealed SHA256SUMS entry %s' % (self.code, p, got, sums.get(rel)))
            out[rel] = core.load(p)
        return out, core.sha_bytes(raw)

    def diagplan(self, rel, world, diag_runner=None):
        """The release world-judge judge of the same world (the slot -> queue topic map); refused unless its world bundle is factory-target's."""
        rt = rel['runtime']
        argv = [os.path.join(rel['bin_dir'], 'world-judge'), 'judge', world['regime'], world['load_profile'], str(world['seed']), rt['generator_sha'],
                rt['image_repository'], rt['good_digest']]
        env = {'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2', 'PATH': '/usr/bin:/bin'}
        if diag_runner is None:
            p = subprocess.run(argv, capture_output=True, timeout=120, env=env)
            code, out, err = p.returncode, p.stdout.decode(), p.stderr.decode()
        else:
            code, out, err = diag_runner(argv, env)
        if code != 0:
            raise core.Refused('world-judge refused: %s' % err.strip()[:400])
        return argv, json.loads(out)

    @staticmethod
    def select_candidate(mod, domain, ledger, k, case, judge, generator_sha, max_candidates, ids, label):
        """f06_smoke.build_plan's outcome-blind candidate walk (same rules, same skip records)."""
        skipped = []
        for c in range(max_candidates):
            cand = seeds.derive_seed(domain, k, c)
            mod.check_seed(cand)
            why = seeds.forbidden_reason(domain, ledger.forbidden, cand)
            if why:
                skipped.append({'c': c, 'seed': cand, 'reason': 'FORBIDDEN: ' + why})
                continue
            _, ep, ga = ids(case, cand, generator_sha)
            world, argv, env_note, tgt = judge(cand, ep, ga)
            if tgt['verdict'] != 'ELIGIBLE' or not tgt['eligible_targets']:
                skipped.append({'c': c, 'seed': cand, 'reason': 'NOT_ELIGIBLE: %s %s (%d eligible %s targets)' % (
                    tgt['verdict'], tgt.get('detail', ''), len(tgt.get('eligible_targets') or []), label)})
                continue
            peak = max(tgt.get('target_milli_rps') or 0, tgt.get('target_peak_milli_rps') or 0)
            if peak > mod.GUARD_INGRESS_MAX_MILLI:
                skipped.append({'c': c, 'seed': cand, 'reason': 'GUARD_CEILING: planned front-door rate %d milli-rps > guard v4 ingress_rps_max '
                                '%d milli-rps (DAY9-M1-TRAFFIC-CEILING-BLOCKER: a slot above the frozen guard ceiling is not runnable)' % (peak, mod.GUARD_INGRESS_MAX_MILLI)})
                continue
            return (c, cand, world, argv, env_note, tgt), skipped
        raise core.Refused('partition %d (%s): no eligible candidate in c < %d: %s' % (k, case, max_candidates, skipped))

    @staticmethod
    def stage_toolchain(mod, tc_dir):
        """f06_smoke.build_plan's toolchain staging over the family's TOOLCHAIN / CHECK_TOOLS (pins refused on mismatch)."""
        toolchain, copies, checks_toolchain = {}, {}, {}
        for name, (tool_rel, pin) in mod.TOOLCHAIN.items():
            src = os.path.join(mod.REPO, tool_rel)
            if mod.sha_file(src) != pin:
                raise core.Refused('toolchain %s at %s is not the pinned %s' % (name, src, pin))
            dst = os.path.join(tc_dir, os.path.basename(tool_rel))
            copies[dst] = src
            toolchain[name] = {'path': dst, 'sha256': pin, 'source': src}
        for name, rel_path in mod.CHECK_TOOLS.items():
            src = os.path.join(mod.REPO, rel_path)
            dst = os.path.join(tc_dir, os.path.basename(rel_path))
            copies[dst] = src
            got = mod.sha_file(src)
            if name in mod.CHECK_TOOL_PINS and got != mod.CHECK_TOOL_PINS[name]:
                raise core.Refused('check tool %s at %s is %s, not the reviewed %s' % (name, src, got, mod.CHECK_TOOL_PINS[name]))
            checks_toolchain[name] = {'path': dst, 'sha256': got, 'source': src}
        if checks_toolchain['freshness_policy']['sha256'] != mod.FRESHNESS_POLICY_SHA:
            raise core.Refused('FRESHNESS-POLICY-V1 record is not %s' % mod.FRESHNESS_POLICY_SHA)
        return toolchain, checks_toolchain, copies

    # ------------------------------------------------------------------ the plan

    def build(self, release_root=None, domain_path=None, now=None, template=None, target_runner=None, diag_runner=None, ledger=None,
              max_candidates=core.MAX_CANDIDATES, sums_sha256=None, catalogue=None, contract=None):
        mod = self.module()
        template = template or self.template
        rel = mod.release_inputs(release_root or os.path.join(core.RELEASE_ROOT, core.DEFAULT_RELEASE))
        tpl, sums_sha = self.load_template(template, sums_sha256)
        tg, tq, tgr, tgo, tep = (tpl[x] for x in TEMPLATE_FILES)
        tw = tg['episode']['world']
        b = BINDINGS[self.binding]
        why = []
        if tw.get('generator_sha') != b['v1_revision'] or tq.get('candidate_revision') != b['v1_revision']:
            why.append('the template world/qual revision %s/%s is not the %s release %s' % (tw.get('generator_sha'), tq.get('candidate_revision'), self.binding, b['v1_revision']))
        if tq.get('actuator') != self.actuator or tq.get('family') != self.family or sorted(tg['episode']['faults']) != [self.actuator]:
            why.append('the template is not one %s / %s slot' % (self.actuator, self.family))
        if tq.get('gatea_authority_sha256') != self.authority_sha256 or core.sha_file(self.authority) != self.authority_sha256:
            why.append('the judge authority %s is not the pinned %s (template gatea_authority_sha256 %s)' % (self.authority, self.authority_sha256, tq.get('gatea_authority_sha256')))
        if bool(tq.get('provider_opt_in')) != bool(self.provider_opt_in) or tq.get('target_kind') != self.target_kind:
            why.append('the template provider opt-in %r / kind %r is not the adapter\'s %r / %r' % (tq.get('provider_opt_in'), tq.get('target_kind'), bool(self.provider_opt_in), self.target_kind))
        if self.provider_opt_in and (tgo.get('provider_actuator') != self.actuator or tgo.get('provider_qualify_operator') != self.provider_opt_in['qualify_operator']):
            why.append('the template Gate-A OPERATOR-GO provider opt-in %r / %r is not %s / %s' % (tgo.get('provider_actuator'), tgo.get('provider_qualify_operator'),
                                                                                                 self.actuator, self.provider_opt_in['qualify_operator']))
        if tuple(tep.get('runtime_containers') or ()) != RUNTIME_CONTAINERS or tuple(tgr.get('runtime_containers') or ()) != RUNTIME_CONTAINERS:
            why.append('the template runtime_containers are not %s (the guard floor rule counts exactly these)' % (RUNTIME_CONTAINERS,))
        if why:
            raise core.Refused('%s template %s: %s' % (self.code, template, '; '.join(why)))
        binaries = {x: mod.binary_ref(os.path.join(rel['bin_dir'], x)) for x in mod.V2_BINARIES}
        for name, ref in sorted(binaries.items()):
            if ref['vcs_revision'] != rel['rev'] or ref['vcs_modified'] != 'false':
                raise core.Refused('release binary %s is not a clean build of %s (vcs %s modified %s)' % (ref['path'], rel['rev'], ref['vcs_revision'], ref['vcs_modified']))
        revision = rel['rev']
        rt = rel['runtime']
        good_digest, repo, bad_ref = rt['good_digest'], rt['image_repository'], rt['bad_reference']
        generator_sha, iv, nv = rt['generator_sha'], rt['image_verify'], rt['nodes_verify']
        blockers = []
        if not os.path.isfile(nv):
            blockers.append('NODES-VERIFY %s is missing: kind-load.sh -> verify-nodes.sh has not run (after the V1 freeze); re-plan after it' % nv)
        domain = mod.load_seed_domain(domain_path, revision)
        if domain.get('status') != 'ADOPTED':
            blockers.append('seed domain %s is %s, not ADOPTED: the seed can be derived but not claimed (C-A3-1)' % (domain['domain_id'], domain['status']))
        if catalogue not in (None, self.catalogue):  # B-1 delta review MINOR-4: --catalogue may only name the adapter's own
            raise core.Refused('; '.join(['--catalogue %s is not the %s adapter\'s own catalogue %s' % (catalogue, self.code, self.catalogue)]
                                         + self.catalogue_problems(rel['bin_dir'], catalogue)))
        why = self.catalogue_problems(rel['bin_dir'])
        if why:
            raise core.Refused('; '.join(why))
        if self.catalogue == 'v2':
            # MINOR-13 (lead ruling): mode_basis_problems is a LIVE-MODE AUTHORIZATION check (the B-1 review + the catalogue-v2
            # adoption GO for mode true): it may block a fo-case plan for live mode. It is never an I2 refusal: requirements() records
            # never refuse because of a hold or this basis (holds are AUTHORIZATION_REQUIRED at the live gate).
            blockers += mode_basis_problems()
        cref = contract_ref(contract) if contract else None
        if not cref:
            blockers.append('Q01_CONTRACT_MISSING: %s needs a frozen I4 contract (--contract): the governing Q01 record is its compiled record '
                            '(no V1 record is ever used)' % self.code)
        if not release_supports_q01_contract(os.path.join(rel['bin_dir'], 'quiescence-eval')):
            blockers.append('Q01_CONTRACT_UNSUPPORTED_BY_RELEASE: release %s quiescence-eval has no -contract (2244f550623d / 938618dea665): '
                            'no V1 fallback' % rel['short'])
        if self.queue_admission and not contract:   # the contract-driven queue admission needs the frozen I4 contract
            blockers.append('QUEUE_ADMISSION_CONTRACT: %s needs a frozen I4 contract (--contract) for the contract-driven queue admission; '
                            'the V1 queue tool is never used in V2' % self.code)
        if ledger is None:
            ledger = mod.seed_ledger(domain)
        k = mod.next_partition(domain, ledger.states() if os.path.exists(ledger.path) else {})
        case = seeds.case_id(domain, k)
        tool = os.path.join(rel['bin_dir'], 'factory-target')

        def judge(cand, ep, ga):
            world = dict(tw, seed=cand, generator_sha=generator_sha, arena_image_digest=good_digest, arena_image_repository=repo)
            argv, env_note, out = mod.run_v2_target(tool, cand, generator_sha, good_digest, ep, ga, mod.enc({'episode': {'world': world}}), runner=target_runner)
            return world, argv, env_note, json.loads(out)
        (c_sel, seed, world, argv, env_note, tgt), skipped = self.select_candidate(mod, domain, ledger, k, case, judge, generator_sha, max_candidates,
                                                                                  self.case_ids, self.code)
        tfault = tg['episode']['faults'][self.actuator]
        if tgt.get('actuator_id') != self.actuator or tgt.get('fault_family') != self.family:
            raise core.Refused('factory-target judged %r / %r, not %s / %s' % (tgt.get('actuator_id'), tgt.get('fault_family'), self.actuator, self.family))
        if tgt.get('rung') != tfault['params']:
            raise core.Refused('the template parameters %r are not the authority\'s most severe rung %r (factory-target)' % (tfault['params'], tgt.get('rung')))
        first = tgt['first_eligible_target']
        svc, slot = first['service'], first['slot']
        diag = topic = None
        if self.needs_topic:
            dargv, d = self.diagplan(rel, world, diag_runner)
            if d['judgment']['world_bundle_sha256'] != tgt['world_bundle_sha256']:
                raise core.Refused('world-judge world bundle %s is not the factory-target world %s' % (d['judgment']['world_bundle_sha256'], tgt['world_bundle_sha256']))
            topic = ((d.get('slots') or {}).get(svc) or {}).get('queues', {}).get(slot)
            if not topic:
                raise core.Refused('world-judge names no queue topic for %s slot %s' % (svc, slot))
            diag = {'argv': [os.path.basename(dargv[0])] + dargv[1:], 'world_bundle_sha256': d['judgment']['world_bundle_sha256'], 'topic': topic,
                    'output_sha256': core.sha_bytes(core.enc(d))}
        floor = guard_floor(tgt['service_count'], tep.get('min_running_containers'))
        smoke_id, episode_id, gate_a_id = self.case_ids(case, seed, generator_sha)
        sdir = os.path.join(core.SMOKE_ROOT, smoke_id)
        stage = os.path.join(sdir, 'episodes', core.SLOT)
        gdir = os.path.join(stage, 'gate-a')
        if blockers:
            tgt['note'] = 'judged under generator %s; a plan with blockers is illustrative only' % generator_sha
        toolchain, checks_toolchain, copies = self.stage_toolchain(mod, os.path.join(sdir, 'toolchain'))
        plan_tools = {t: mod.binary_ref(os.path.join(rel['bin_dir'], t)) for t in mod.PLAN_TOOLS}
        for t, ref in plan_tools.items():
            if ref['sha256'] != rel['bin_sha256'][t]:
                raise core.Refused('planning tool %s is not the released %s' % (ref['path'], rel['bin_sha256'][t]))
        cluster_uid = tq['cluster_uid']
        gate_ns = 'arena-' + gate_a_id
        ref = 'target/' + core.SLOT.lower()

        # ---- targets.json
        targets = copy.deepcopy(tg)
        targets['episode']['world'] = world
        targets['episode']['faults'][self.actuator].update(service=svc, slot=slot, ref=ref)
        (tref,) = tg['targets']
        t = copy.deepcopy(tg['targets'][tref])
        t.update(deployment=svc, slot=slot)
        if topic:
            t['topic'] = topic
        targets['targets'] = {ref: t}

        # ---- Gate-A QUAL-DRIVER.json
        bins = binaries
        q = copy.deepcopy(tq)
        q.update(arena_ctl=bins['arena-ctl']['path'], arena_ctl_sha256=bins['arena-ctl']['sha256'], arena_gate=bins['arena-gate']['path'],
                 arena_gate_sha256=bins['arena-gate']['sha256'], d8lv3_tool=bins['admit-tool']['path'], d8lv3_tool_sha256=bins['admit-tool']['sha256'],
                 gatea_tool=bins['gatea-tool']['path'], gatea_tool_sha256=bins['gatea-tool']['sha256'], candidate_revision=generator_sha,
                 deploy_args=tgt['gate_a_deploy_args'], evidence_root=gdir, expected_world_bundle_sha256=tgt['world_bundle_sha256'],
                 image_digest=good_digest, image_repository=repo, namespace=gate_ns, operator_go=os.path.join(gdir, 'config', 'OPERATOR-GO.json'),
                 out_dir=os.path.join(gdir, 'qual'), receipt_dir=os.path.join(gdir, 'receipts'), seed=seed, target_deployment=svc,
                 target_ref='target/' + gate_a_id, target_slot=slot,
                 target_fact={'fault_family': self.family, 'service': svc, 'slot': slot, 'expected_rps': first['expected_rps'],
                              'min_caller_timeout_ms': first['min_caller_timeout_ms'], 'worst_call_latency_ms': first['worst_call_latency_ms']},
                 note='deploy_args = production.EpisodeSpec(...).Args() of the case world under the Gate-A world episode id %s (cmd/factory-target)' % gate_a_id)
        if topic:
            q['target_topic'] = topic
        q['expected_build_provenance'] = dict(tq['expected_build_provenance'], generator_revision=generator_sha, runtime_revision=generator_sha,
                                              runtime_image_digest=good_digest, runtime_image_reference=repo + '@' + good_digest)
        qual_bytes = core.enc(q)
        qual_path = os.path.join(gdir, 'config', 'QUAL-DRIVER.json')

        # ---- Gate-A RUNNER.json (the template's thresholds unchanged; the guard floor is the world's derived count)
        gr = copy.deepcopy(tgr)
        gpins = {qual_path: core.sha_bytes(qual_bytes)}
        for x in ('arena-ctl', 'arena-gate', 'gatea-tool', 'admit-tool'):
            gpins[bins[x]['path']] = bins[x]['sha256']
        for n in ('guard', self.driver_key, 'runner'):
            gpins[toolchain[n]['path']] = toolchain[n]['sha256']
        gr.update(classification=CLASSIFICATION, guard=toolchain['guard']['path'], experiment_argv=[core.PYTHON, '-I', toolchain[self.driver_key]['path'], qual_path],
                  image_digest=good_digest, image_reference=repo + '@' + good_digest, namespace=gate_ns,
                  operator_go=os.path.join(gdir, 'config', 'OPERATOR-GO.json'), state_dir=os.path.join(gdir, 'state'),
                  step='V2-FO-%s-%s-GATE-A' % (self.code, core.SLOT), min_running_containers=floor['value'])
        gr['thresholds'] = dict(tgr['thresholds'], wall_clock_s=wall_clock(tgr['thresholds']['wall_clock_s'], 'gate-a')['value'])
        gr['experiment_env'] = dict(tgr['experiment_env'], ARENA_FACTORY_V4_CONTEXT='', **{core.REMEDIATION_ENV: '', ENV_CATALOGUE: ''})
        gr['preflight'] = dict(tgr['preflight'], cluster_uid=cluster_uid, file_sha256=gpins)

        files = {os.path.join(stage, 'plan', 'targets.json'): core.enc(targets), qual_path: qual_bytes,
                 os.path.join(gdir, 'config', 'RUNNER.json'): core.enc(gr), os.path.join(sdir, 'V2-TARGET.json'): core.enc(tgt)}
        changes = (core.changed_fields('plan/targets.json', tg, targets) + core.changed_fields('gate-a/config/QUAL-DRIVER.json', tq, q)
                   + core.changed_fields('gate-a/config/RUNNER.json', tgr, gr))
        plan = {
            'schema': PLAN_SCHEMA, 'classification': CLASSIFICATION, 'created_at': now or core.now_iso(), 'smoke_id': smoke_id, 'slot': core.SLOT,
            'seed': seed, 'seed_domain': list(core.SEED_DOMAIN),
            'seed_record': {'domain_id': domain['domain_id'], 'domain_status': domain['status'], 'domain_path': domain_path,
                            'domain_sha256': seeds.common.sha256_obj(domain), 'partition': k, 'case_id': case, 'c': c_sel,
                            'grant_id': self.seed_grant, 'skipped_candidates': skipped, 'ledger': ledger.path,
                            'derivation': 'seeds.derive_seed(v2-fo1, k=%d, c=%d) (template.go seedAt revision 3)' % (k, c_sel)},
            'family_code': self.code, 'family': self.family, 'actuator': self.actuator, 'scenario': self.scenario, 'params': tfault['params'],
            'factory_auto_remediation': 'true', 'revision': generator_sha,
            'cluster': {'kube_context': core.KUBE_CONTEXT, 'cluster_uid': cluster_uid, 'nodes': core.NODES},
            'runtime': {'generator_sha': generator_sha, 'image_repository': repo, 'good_digest': good_digest, 'bad_digest': bad_ref.split('@', 1)[1],
                        'bad_reference': bad_ref, 'recipe_sha256': rt['recipe_sha256'], 'runtime_label': rt['runtime_label'],
                        'image_verify': {'path': iv, 'sha256': core.sha_file(iv) if os.path.isfile(iv) else '<MISSING>'},
                        'nodes_verify': {'path': nv, 'sha256': core.sha_file(nv) if os.path.isfile(nv) else '<MISSING>'}},
            'binaries': binaries, 'plan_tools': plan_tools, 'toolchain': toolchain, 'checks_toolchain': checks_toolchain,
            'remediation_catalogue_digest': CATALOGUES[self.catalogue]['digest'], 'fo_labels': core.FO_LABELS,
            'remediation_catalogue': {'version': CATALOGUES[self.catalogue]['version'], 'digest': CATALOGUES[self.catalogue]['digest'],
                                      'checker': {'path': CATALOGUES[self.catalogue]['checker'][1], 'sha256': CATALOGUES[self.catalogue]['checker'][2]},
                                      'e2_env': ({ENV_CATALOGUE: CATALOGUES['v2']['version']} if self.catalogue == 'v2' else {}),
                                      'gate_a_env': {ENV_CATALOGUE: '', core.REMEDIATION_ENV: ''},
                                      'mode_true_basis': (mode_basis_record() if self.catalogue == 'v2' else None)},
            'release': {x: rel[x] for x in ('short', 'root', 'rev', 'manifest_sha256', 'bin_sha256')},
            'release_binding': self.release_binding(revision),
            'judge_authority': {'path': self.authority, 'sha256': self.authority_sha256, 'use': 'contracts, deployment and the %s family rule for '
                                'production.WorldJudge / EligibleTargets; Gate-A attempt-id authority digest (read-only V1 file)' % self.family},
            'q01_tolerances': ({'path': cref['tolerances']['path'], 'sha256': cref['tolerances']['sha256'], 'schema': cref['tolerances']['schema'],
                                'contract': 'frozen I4 contract %s acceptance.tolerances' % cref['contract_id']} if cref else
                               {'path': None, 'sha256': None, 'contract': None}),
            'v1_reference': {'q01': self.v1_q01_reference(), 'governing': False},
            'provider_opt_in': dict(self.provider_opt_in) if self.provider_opt_in else None,
            'remediation_expectation': dict(self.remediation), 'guard_floor': floor,
            'wall_clock': {'gate-a': wall_clock(tgr['thresholds']['wall_clock_s'], 'gate-a'), 'episode': wall_clock(tep['thresholds']['wall_clock_s'], 'episode')},
            'contract': cref,
            'queue_admission': ({'entry': {'path': os.path.join(core.REPO, QUEUE_ADMISSION_ENTRY), 'evaluator_sha256': evaluator_digest()},
                                 'rules': self.queue_admission['rules'], 'halt_on': list(QUEUE_HALT), 'exit': dict(QUEUE_ADMISSION_EXIT),
                                 'fail': 'recorded: the case FAILED, never imported',
                                 'source': 'the frozen I4 contract (no V1 record, no V1 tool)'} if self.queue_admission else None),
            'core': {'path': core.__file__, 'sha256': REVIEWED_CORE_SHA, 'use': 'the reviewed f06_smoke bytes, a private module instance per family'},
            'v2_target': {'argv': argv, 'env': env_note, 'output_sha256': core.sha_bytes(files[os.path.join(sdir, 'V2-TARGET.json')]),
                          'verdict': tgt['verdict'], 'world_bundle_sha256': tgt['world_bundle_sha256'],
                          'materialized_bundle_sha256': tgt['materialized_bundle_sha256'], 'service_count': tgt['service_count'],
                          'target_milli_rps': tgt['target_milli_rps'], 'async_provider': tgt.get('async_provider', ''),
                          'eligible_targets': len(tgt['eligible_targets']), 'order': tgt['order'], 'target_rule': tgt.get('target_rule'), 'rung': tgt.get('rung')},
            'nf_diagplan': diag,
            'target': dict(first, kind=self.target_kind, topic=topic, selection='FIRST of factory-target eligible_targets (outcome-blind: fixed before any deploy)'),
            'episode': {'episode_id': episode_id, 'namespace': 'arena-' + episode_id, 'gate_a_episode_id': gate_a_id, 'gate_a_namespace': gate_ns,
                        'smoke_dir': sdir, 'stage_dir': stage, 'gate_a_dir': gdir, 'evaluator_private': os.path.join(sdir, 'evaluator-private', core.SLOT)},
            'template': {'path': template, 'sums_sha256': sums_sha, 'v1_release': self.binding,
                         'note': 'sealed V1 slot read as the configuration template only (each file verified against its SHA256SUMS)'},
            'files': {p: core.sha_bytes(x) for p, x in sorted(files.items())},
            'toolchain_copies': {d: s for d, s in sorted(copies.items())},
            'changed_fields': changes, 'blockers': blockers,
        }
        plan['changed_fields'] += core.changed_fields('gate-a/config/OPERATOR-GO.json (written at Gate-A start)', tgo,
                                                      mod.gate_a_go(plan, '<sha256 of the authorization file>', '<authorization operator>',
                                                                    plan['files'][os.path.join(gdir, 'config', 'RUNNER.json')]))
        erc = mod.episode_runner_config(plan, '<sha256 of LAUNCH.json>', '<receipt sha>')
        plan['changed_fields'] += core.changed_fields('config/RUNNER.json (episode; written at E2 start)', tep, erc)
        bad = guard_floor_problems(plan, (('gate-a/config/RUNNER.json', gr), ('episode config/RUNNER.json', erc)))
        bad += wall_clock_problems((('gate-a', 'gate-a/config/RUNNER.json', gr), ('episode', 'episode config/RUNNER.json', erc)))
        if bad:
            raise core.Refused('; '.join(bad))
        plan['conformance'] = mod.conformance(plan)
        return {'plan': plan, 'files': files, 'copies': copies}

    def queue_admission_problems(self, plan):
        """A queue family runs only the contract-driven admission: a frozen I4 contract bound by sha256 and the evaluator code the
        plan pinned (the V1 lr_queue_effect_evidence.py never runs for V2)."""
        if not self.queue_admission:
            return []
        why = []
        c = plan.get('contract')
        if not c or not c.get('path'):
            why.append('QUEUE_ADMISSION_CONTRACT: %s needs a frozen I4 contract for the contract-driven queue admission; the plan names '
                       'none (the V1 queue tool is never used in V2)' % self.code)
        elif not os.path.isfile(c['path']) or core.sha_file(c['path']) != c.get('sha256'):
            why.append('QUEUE_ADMISSION_CONTRACT: %s is not the planned contract sha256 %s' % (c['path'], c.get('sha256')))
        qa = plan.get('queue_admission') or {}
        if (qa.get('entry') or {}).get('evaluator_sha256') != evaluator_digest():
            why.append('QUEUE_ADMISSION_EVALUATOR: the evaluator code %s is not the planned %s' % (evaluator_digest(), (qa.get('entry') or {}).get('evaluator_sha256')))
        return why

    def live_problems(self, plan, built=None):
        """Re-checked at plan (F06) and at the live gate: the guard floor of every RUNNER.json; the restart review (F07/F08)."""
        mod = self.module()
        g = os.path.join(plan['episode']['gate_a_dir'], 'config', 'RUNNER.json')
        gr = json.loads(built['files'][g]) if built else core.load(g)
        erc = mod.episode_runner_config(plan, '<launch>', '<receipt>')
        why = guard_floor_problems(plan, (('gate-a/config/RUNNER.json', gr), ('episode config/RUNNER.json', erc)))
        why += wall_clock_problems((('gate-a', 'gate-a/config/RUNNER.json', gr), ('episode', 'episode config/RUNNER.json', erc)))
        why += self.requirement_problems(plan)
        if self.code != 'F06':
            why += self.catalogue_problems(os.path.dirname(plan['binaries']['arena-gate']['path']))
            if self.catalogue == 'v2':
                why += mode_basis_problems()
            why += self.queue_admission_problems(plan)
            why += contract_q01_problems(plan)
            env = erc.get('experiment_env') or {}
            want = CATALOGUES['v2']['version'] if self.catalogue == 'v2' else None
            if env.get(ENV_CATALOGUE) != want or (gr.get('experiment_env') or {}).get(ENV_CATALOGUE) != '':
                why.append('%s catalogue env: E2 %r (want %r), Gate-A %r (want cleared)' % (self.code, env.get(ENV_CATALOGUE), want,
                                                                                      (gr.get('experiment_env') or {}).get(ENV_CATALOGUE)))
        return why

    # ------------------------------------------------------------------ I2 (plan section B): fault-requirements from the world profile

    def requirements(self, world_profile, measurement=None, overrides=None, *, policy=None):
        """I2 hook: the family's fault-requirements dict (fault-requirements.v1) for one I1 world profile, or a quantified refusal.

        world_profile is an I1 world-profile.v2 (iface.world); measurement, when given, the I1 world-measurement.v1 of that world
        (its world_profile ref must be this profile); overrides the arena.worldgen.world-overrides.v1 the world was planned under
        (world_planner; lock_timeout_ms lives only there); policy the I3 science-policy record (science_policy.default_policy() when
        None): a family never hardcodes alpha, power or rho. A family that needs a measurement and gets none refuses (TELEMETRY)
        with its numbers; it never reads files or a clock. Use self.i2_record / self.i2_refusal to build the record.

        Implemented by each families/fNN.py (its family workstream). It is pure and deterministic: no cluster, no process, no clock.
        It names target eligibility, the observable signals and their metric names, the mechanism parameters, the remediation class
        and catalogue entry, the queue / datastore quiescence needs and the holds / authority references (holds are reported here and
        enforced at authorization, never by refusing the plan). The schema and validator are the lead's iface module; this base does
        not redefine them (i2_problems defers to it)."""
        raise NotImplementedError('%s (%s): requirements(world_profile, measurement, overrides) is not implemented yet (families/%s.py, family workstream C-%s)'
                                  % (self.code, self.actuator, (self.code or '').lower(), self.code))

    def i2_identity(self):
        """The adapter-declared I2 (fault-requirements.v1) fields of this family: family / name / actuator (families.FAMILIES),
        remediation (class from the legacy table; action / execute / reason the adapter's expectation; catalogue entry), the provider
        opt-in, queue quiescence (the queue-admission rules), holds (enforced_at AUTHORIZATION) and the authority reference."""
        from v2 import families as table
        fam = table.FAMILIES[self.code]
        rem = dict(self.remediation or {'action': 'none', 'execute': False, 'reason': 'NOT_SUPPORTED'})
        cat = CATALOGUES.get(getattr(self, 'catalogue', 'v1'), CATALOGUES['v1'])
        remediation = {'class': fam['remediation'], 'action': rem['action'], 'execute': bool(rem['execute']),
                       'catalogue_entry': '%s %s -> %s' % (cat['version'], self.actuator, rem['action'])}
        if rem.get('reason'):
            remediation['reason'] = rem['reason']
        holds = []
        for h in self.holds:
            x = {'id': h['id'], 'kind': h.get('kind', 'operator_hold'), 'ref': h.get('ref') or h.get('reason', ''), 'enforced_at': 'AUTHORIZATION'}
            if h.get('record') and os.path.isfile(h['record']):
                x['sha256'] = core.sha_file(h['record'])
            holds.append(x)
        refs = [{'path': self.authority, 'sha256': self.authority_sha256}] if self.authority and self.authority_sha256 else []
        return {'family': self.code, 'name': fam['name'], 'actuator': self.actuator, 'remediation': remediation,
                'provider_opt_in': dict(self.provider_opt_in) if self.provider_opt_in else None, 'restart_review': False,
                'quiescence': {'queue': bool(self.queue_admission), 'datastore': False,
                               'rules': self.queue_admission['rules'] if self.queue_admission else None},
                'holds': holds, 'authority_refs': refs}

    def i2_record(self, world_profile, **fields):
        """A stamped I2 record for one I1 world profile: the adapter identity (i2_identity), the world and metric-catalogue refs, the
        requirements_id '<world_id>.<code>', produced_at = the profile's produced_at (pure: no clock), then `fields` (status,
        refusal, requires, target_eligibility, signals, observable_signals, mechanism, ... as the family derives them) override."""
        from v2 import common
        from v2.iface import _v, metrics
        rec = {'schema': common.schema('fault-requirements'), 'requirements_id': '%s.%s' % (world_profile['world']['world_id'], self.code),
               'status': 'REQUIREMENTS', 'world_profile': _v.ref(world_profile), 'metric_catalogue': _v.ref(metrics.example()), 'refusal': None,
               'produced_at': world_profile['produced_at'], 'producer': 'ops/factory/v2/families/%s.py' % self.code.lower()}
        rec.update(self.i2_identity())
        rec.update(fields)
        rec.pop('content_sha256', None)
        ref = rec.get('refusal')
        if rec.get('status') == 'REFUSED' and not ((ref or {}).get('numbers')):
            # base guarantee (lead, after the C-F03 generalization finding): a refusal always quantifies its binding constraint
            raise ValueError('UNQUANTIFIED_REFUSAL: %s (%s) refusal %r carries no numbers; every refusal states its required / present '
                             'quantities (families/%s.py)' % (self.code, self.actuator, (ref or {}).get('class'), (self.code or '').lower()))
        return common.stamp(rec)

    def i2_refusal(self, world_profile, refusal_class, reason, numbers, **fields):
        """A quantified I2 refusal (status REFUSED; refusal {class, reason, numbers}); the other required fields default to empty."""
        base = {'requires': {'workload_kinds': ['deployment'], 'rbac': [], 'technology': []},
                'target_eligibility': {'rule': reason, 'eligible': [], 'excluded': []}, 'signals': [], 'observable_signals': ['metrics'],
                'mechanism': {'description': reason, 'moves': {}, 'params': {}}}
        base.update(fields)
        return self.i2_record(world_profile, status='REFUSED', refusal={'class': refusal_class, 'reason': reason, 'numbers': dict(numbers)}, **base)

    def i2_problems(self, req):
        """[] when req validates against the lead's I2 interface (v2.iface.fault, fault-requirements.v1) and carries this adapter's
        family / actuator and holds (never a refusal for a hold: holds are enforced at authorization); otherwise the reasons."""
        from v2.iface import fault as i2
        why = list(i2.validate(req))
        if isinstance(req, dict) and req.get('status') == 'REFUSED' and not ((req.get('refusal') or {}).get('numbers')):
            why.append('UNQUANTIFIED_REFUSAL: the refusal carries no numbers (required / present quantities of the binding constraint)')
        if isinstance(req, dict):
            if req.get('family') != self.code or req.get('actuator') != self.actuator:
                why.append('I2 family / actuator %r / %r is not the adapter\'s %s / %s' % (req.get('family'), req.get('actuator'), self.code, self.actuator))
            want = sorted(h['id'] for h in self.holds)
            if sorted(h.get('id') for h in req.get('holds') or []) != want:
                why.append('I2 holds %r are not the adapter\'s declared holds %r' % ([h.get('id') for h in req.get('holds') or []], want))
            if req.get('status') == 'REFUSED' and self.holds and any(h['id'] in str((req.get('refusal') or {}).get('reason', '')) for h in self.holds):
                why.append('I2 refusal names a hold: holds are enforced at authorization (AUTHORIZATION_REQUIRED), never by refusing')
        return why

    def hold_problems(self, a):
        """Holds are enforced at AUTHORIZATION: each declared hold must be lifted by the authorization, holds_lifted {hold id:
        {path, sha256}} naming the lifting record (an operator GO / adopted record), which must exist with that sha256 (and be the
        hold's own 'record' path when the hold names one). No adapter declares a hold before its family workstream does."""
        why = []
        lifted = a.get('holds_lifted') or {}
        for h in self.holds:
            x = lifted.get(h['id']) or {}
            path = x.get('path') if isinstance(x, dict) else None
            got = core.sha_file(path) if path and os.path.isfile(path) else None
            if got is None or x.get('sha256') != got or (h.get('record') and path != h['record']):
                why.append('AUTHORIZATION_REQUIRED: %s hold %s (%s): the authorization must lift it with holds_lifted.%s = {path, sha256} of the '
                           'lifting record%s (named %r, on disk %s)' % (self.code, h['id'], h.get('ref') or h.get('reason', ''), h['id'],
                                                                        (' %s' % h['record']) if h.get('record') else '', x or None, got or '<MISSING>'))
        return why

def _lr(*p):
    return os.path.join(ROOTS, *p)


NO_Q01 = 'V2-SC-1 r3 section 1 binds a Q01 record only for F05, F06, F09 (C12 v2 ddf3e512) and F07, F08 (C13 v3 b0a354d3); a live run whose plan cannot fill the Q01 row is refused (section 2)'


def families_digest():
    """sha256 over the families/ package code (each *.py, sorted by name: '<sha256>  <name>' lines): the authorization pin of the
    family code that runs (adapters.py is now a shim)."""
    rows = []
    for name in sorted(os.listdir(PKG)):
        if name.endswith('.py'):
            rows.append('%s  %s\n' % (core.sha_file(os.path.join(PKG, name)), name))
    return core.sha_bytes(''.join(rows).encode())
