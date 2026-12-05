"""Minimal sequential FACTORY campaign runner (odys.factory.v2.campaign.v1).

A campaign is a finite, ordered list of episodes, each one a signed spec plus its targets, world identity and an explicit
seed, run strictly one after another through the existing single-episode route:
    factory_episode.prepare (spec-bound FACTORY plan) -> factory_episode.run (FACTORY admission -> lifecycle ->
    GuardedArenaBackend -> runner -> guard -> `arena-gate factory-run`) -> sealed independent verdict.
Nothing here touches Kubernetes except one read-only namespace lookup per boundary. There is no second executor, no
parallelism and no new orchestration framework.

Authority. The operator approves ONE campaign plan: a 0444 human record (CAMPAIGN-APPROVAL schema) under <store>/approved/
binding the plan file's sha256, the exact cluster (context + kube-system UID), the families, a ceiling for every fault
parameter, the maximum episode duration, every provider opt-in (actuator -> operator), an expiry, and the retry rules.
Before every episode the runner re-checks that the generated episode stays inside that approval; nothing is ever
escalated (parameters, ceilings, opt-ins, durations) and an expired approval stops the campaign.

Safety rules (each one enforced in code below):
- one campaign supervisor (CAMPAIGN.lock flock); one Kubernetes writer (the store WRITER.lock the backend takes; a held lock
  stops the campaign as COMPETING_WRITER);
- episodes never overlap: the next one starts only after the previous lifecycle returned AND its boundary verified clean:
  cleanup CLEAN (or NOT_STARTED when nothing ran) and the episode namespace absent (read-only lookup);
- unsafe or unknown cleanup, a namespace left behind, loss of supervision (an exception or interruption inside an episode)
  or an expired approval STOPS the whole campaign; the remaining episodes are NOT_ATTEMPTED;
- campaign STOP: `touch <campaign dir>/STOP` (or the store STOP) is checked before every episode and is passed to every
  episode's lifecycle and backend as a STOP latch (one SIGINT to the runner; the guard aborts and cleans up);
- retries are bounded by approval.max_attempts (default 1). A BLOCKED attempt (nothing started) may be retried only if
  approval.retry_blocked; an attempt that reached injection is never retried unless approval.retry_failed_injection, and
  never after an unclean boundary. A guard safety abort (guard_safety_abort) stops the whole campaign, even when cleanup
  is CLEAN, and so does an executor configuration refusal after the runner GO (executor_refusal). Every attempt gets a fresh episode id (fresh world namespace);
- CAMPAIGN.json is rewritten atomically after every transition, so an interrupted supervisor leaves a durable record. On
  resume an episode left RUNNING is accepted only if its own EPISODE.json shows a clean cleanup and its namespace is
  absent; otherwise the campaign refuses to continue (BOUNDARY_UNVERIFIED) until the operator investigates.

Results per episode: PASS (valid episode, fault manifested, cleanup CLEAN), FAIL (invalid episode, or valid execution
whose fault did not manifest; a missing effect is not a cleanup failure), BLOCKED (refused before anything started),
INCONCLUSIVE (missing or unknown evidence), NOT_ATTEMPTED. FACTORY data is NOT_TRAINABLE (FACTORY_NOT_QUALIFIED).
"""
import argparse
import fcntl
import hashlib
import json
import os
import re
import stat
import sys
import time

from . import common, factory_episode as fe, families, family_inputs as fi, lifecycle, safety_policy, store as store_mod
from .release_proof import ASSURANCE_INDEPENDENT, ASSURANCE_PROFILES
from .rules import f02_lane

PLAN_SCHEMA = 'odys.factory.v2.campaign-plan.v1'
APPROVAL_SCHEMA = 'odys.factory.v2.campaign-approval.v1'
SCHEMA = 'odys.factory.v2.campaign.v1'
RESULTS = ('PASS', 'FAIL', 'BLOCKED', 'INCONCLUSIVE', 'NOT_ATTEMPTED')
CLEAN_CLEANUP = ('CLEAN', 'NOT_STARTED')
# Offline readiness per family (docs/factory-v2/OFFLINE-READINESS-FAMILIES-COMPOUNDS.md); a campaign never runs a
# SAFETY_BLOCKED family even if a plan lists it (it is BLOCKED at the scope check).
READINESS = {'F01': 'READY_FOR_LOCAL_TRIAL', 'F02': 'SAFETY_BLOCKED', 'F03': 'READY_FOR_LOCAL_TRIAL', 'F04': 'SAFETY_BLOCKED',
             'F05': 'READY_FOR_LOCAL_TRIAL', 'F06': 'READY_FOR_LOCAL_TRIAL', 'F07': 'READY_FOR_LOCAL_TRIAL',
             'F08': 'READY_FOR_LOCAL_TRIAL', 'F09': 'READY_FOR_LOCAL_TRIAL'}
SAFETY_BLOCK_REASON = {'F02': 'F02 traffic-risk hold (F02-MTA-1 inert without the operator lift; no in-episode screen in '
                              'factory-run)',
                       'F04': 'F04 drain unbounded under the fixed hold; the bounded-lock lane (world lock_timeout + operator '
                              'approval) exists in arena-gate factory-run but FACTORY admission keeps F04 refused until the '
                              'operator adopts it'}


def readiness(store_root=None):
    """READINESS for this lab store: F04 leaves SAFETY_BLOCKED only while family_inputs.f04_activation verifies the
    F04-BOUNDED-LOCK lift under <store_root>/approved (re-read on every call; no store or any problem: SAFETY_BLOCKED)."""
    r = dict(READINESS)
    if store_root and not fi.f04_activation(os.path.join(store_root, 'approved'))[1]:
        r['F04'] = 'READY_FOR_LOCAL_TRIAL'
    return r


def safety_block_reason(store_root=None):
    """SAFETY_BLOCK_REASON for the families readiness(store_root) still blocks."""
    r = readiness(store_root)
    return {f: v for f, v in SAFETY_BLOCK_REASON.items() if r.get(f) == 'SAFETY_BLOCKED'}


# The adopted F02 bootstrap lane (rules/f02_lane.py) is the only F02 that a campaign may run; it never changes READINESS itself
F02_LANE_READINESS = 'BOOTSTRAP_LANE'
# DC-1 v2 (V2-DC-1:F02>F01/v2) behind the release gate: only while rules/f02_path_a.dc1_activation verifies and the Path A lane is
# CLOSED (rules/f02_lane.dc1_effective); inert until then
F02_DC1_READINESS = 'DC1_GATE'


class CampaignRefused(RuntimeError):
    pass


def _sha_file(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def _iso_to_epoch(s):
    return time.mktime(time.strptime(s, '%Y-%m-%dT%H:%M:%SZ')) - time.timezone


def _write_atomic(path, obj):
    tmp = path + '.tmp'
    with open(tmp, 'w') as f:
        json.dump(obj, f, indent=1, sort_keys=True, default=str)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def episode_id(campaign_id, key, attempt):
    """Fresh, opaque, deterministic per (campaign, episode key, attempt): a new world namespace for every attempt."""
    return 'ep-' + hashlib.sha256(('%s|%s|%d' % (campaign_id, key, attempt)).encode()).hexdigest()[:20]


# ---------------------------------------------------------------- plan and approval
def load_plan(path):
    plan = common.read_json(path)
    why = []
    if plan.get('schema') != PLAN_SCHEMA:
        why.append('not a %s document' % PLAN_SCHEMA)
    if not (isinstance(plan.get('campaign_id'), str) and fi.ID_RE.match(plan['campaign_id'])):
        why.append('campaign_id %r' % plan.get('campaign_id'))
    eps = plan.get('episodes')
    if not isinstance(eps, list) or not eps:
        why.append('episodes must be a non-empty finite list')
    else:
        keys = [e.get('key') for e in eps if isinstance(e, dict)]
        if len(keys) != len(eps) or len(set(keys)) != len(keys) or not all(isinstance(k, str) and fi.ID_RE.match(k) for k in keys):
            why.append('every episode needs a unique key')
        for e in eps:
            if not isinstance(e, dict):
                continue
            if not isinstance(e.get('seed'), int) or isinstance(e.get('seed'), bool) or e['seed'] < 0:
                why.append('%s: an explicit non-negative integer seed is required' % e.get('key'))
            for k in ('spec', 'targets', 'authorization', 'world_bundle_sha256', 'min_running_containers'):
                if e.get(k) in (None, ''):
                    why.append('%s: %s is required' % (e.get('key'), k))
    for k in ('store', 'environment', 'profile', 'policy', 'kubectl', 'prometheus_url'):
        if not plan.get(k):
            why.append('%s is required' % k)
    rel = plan.get('release') or {}
    for k in ('candidate', 'approval_rel', 'bin_dir'):
        if not rel.get(k):
            why.append('release.%s is required' % k)
    if rel.get('assurance') not in (None,) + ASSURANCE_PROFILES:
        why.append('release.assurance %r is not one of %s' % (rel.get('assurance'), list(ASSURANCE_PROFILES)))
    from .release_proof import _unfilled
    unf = _unfilled()(plan)
    if unf:
        why.append('the plan still carries placeholders: %s' % ', '.join(unf))
    if why:
        raise CampaignRefused('campaign plan: %s' % '; '.join(why))
    return plan


LAB_INVOCATION_KIND = 'LAB_COMMAND_INVOCATION'


def lab_invocation_problems(a):
    """[] when the approval is an honest LAB command-invocation record (odys factory campaign --authorize on a Factory-owned
    lab): approver_is_human false (the record proves the account, command and process lineage, not which person typed
    it), no separate human review claimed, and the invocation evidence present. Its scope is the lab only; QUALIFY and any
    other cluster still require a human-filled approval."""
    p = []
    if a.get('approval_kind') != LAB_INVOCATION_KIND:
        p.append('approval_kind is not %s' % LAB_INVOCATION_KIND)
    if a.get('approver_is_human') is not False:
        p.append('a LAB invocation approval records approver_is_human false')
    inv = a.get('invocation') or {}
    if not (inv.get('command') and inv.get('lineage') and inv.get('os_user')) or inv.get('separate_human_review') is not False:
        p.append('the invocation evidence (os_user, command, lineage, separate_human_review false) is incomplete')
    return p


def approval_problems(approval_path, plan_path, store_root, now):
    """Is this a verifiable human approval of exactly this plan? (empty = yes)"""
    why = []
    ap = os.path.realpath(approval_path)
    root = os.path.realpath(os.path.join(store_root, 'approved'))
    if not ap.startswith(root + os.sep):
        why.append('the approval must be under %s' % root)
    try:
        st = os.lstat(approval_path)
    except OSError as e:
        return ['approval unreadable: %s' % e]
    if not stat.S_ISREG(st.st_mode) or stat.S_IMODE(st.st_mode) != 0o444:
        why.append('the approval must be a read-only (0444) regular file')
    a = common.read_json(approval_path)
    lab_invocation = lab_invocation_problems(a)
    if a.get('schema') != APPROVAL_SCHEMA or a.get('decision') != 'APPROVE_CAMPAIGN':
        why.append('not an APPROVE_CAMPAIGN %s record' % APPROVAL_SCHEMA)
    elif a.get('approver_is_human') is not True and lab_invocation:
        why.append('neither a human-filled approval (approver_is_human true) nor a complete LAB command-invocation approval (%s)'
                   % '; '.join(lab_invocation))
    if not a.get('approver'):
        why.append('approver missing')
    from .release_proof import _unfilled
    unf = _unfilled()(a)
    if unf:
        why.append('the approval still carries draft placeholders: %s' % ', '.join(unf))
    if a.get('campaign_plan_sha256') != _sha_file(plan_path):
        why.append('the approval binds plan %s, this plan is %s' % (a.get('campaign_plan_sha256'), _sha_file(plan_path)))
    try:
        if _iso_to_epoch(a['expires_at']) <= now:
            why.append('the approval expired at %s' % a['expires_at'])
    except (KeyError, ValueError, TypeError):
        why.append('expires_at must be YYYY-MM-DDTHH:MM:SSZ')
    c = a.get('cluster') or {}
    if not (c.get('context') and c.get('uid')):
        why.append('the approval must name the cluster context and uid')
    if not isinstance(a.get('families'), list) or not isinstance(a.get('param_ceilings'), dict):
        why.append('families and param_ceilings are required')
    if not isinstance(a.get('max_episode_s'), (int, float)) or a['max_episode_s'] <= 0:
        why.append('max_episode_s is required')
    return why


def gate_kwargs(item):
    """The run-level pre-injection gate of a plan item (Path A / DC-1 v2, rules/f02_path_a.py) as prepare() keyword arguments;
    {} for every other item, so every other prepare call is unchanged."""
    if not (item.get('pre_injection_gate') or item.get('pre_injection_gate_sha256')):
        return {}
    return {'pre_injection_gate': item.get('pre_injection_gate'), 'pre_injection_gate_sha256': item.get('pre_injection_gate_sha256')}


def episode_readiness(fid, spec=None, store=None, environment=None):
    """readiness(store)[fid] for one episode, except BOOTSTRAP_LANE for an F02 spec that the adopted F02 bootstrap lane would
    launch now (rules/f02_lane.py: a single-step V2-F02:E2v8/v1 spec, Path B + amendment + lane control adopted, the
    operator's separate campaign authorization, launch bound and sequence). Inert until adopted; every other family and
    compound is unchanged (F04 only through readiness(): its verified lift), and a compound with an F02 member stays
    SAFETY_BLOCKED."""
    r = readiness(store).get(fid)
    try:
        path = f02_lane.path_of(spec)
        approved = os.path.join(store, 'approved') if store else None
        if fid == 'F02' and r == 'SAFETY_BLOCKED' and store and path in f02_lane.LANES and not f02_lane.spec_problems(spec, path):
            if not f02_lane.launch_problems(store, approved, ((environment or {}).get('cluster') or {}).get('uid'), path)[1]:
                return F02_LANE_READINESS
        if fid == 'F02' and r == 'SAFETY_BLOCKED' and store and path == f02_lane.PATH_DC1 and not f02_lane.dc1_spec_problems(spec):
            # DC-1 v2 behind the release gate (never a lane episode): adopted (D-2) and the Path A lane CLOSED
            if not f02_lane.dc1_effective(store, approved)[2]:
                return F02_DC1_READINESS
    except Exception:   # noqa: BLE001 - an unreadable lane state never unblocks (review-1 finding 9)
        return r
    return r


def brain_plane_5s_kwargs(item):
    """The dual-cadence BRAIN_5S prepare kwarg of one plan item: {'brain_plane_5s': True} only for the literal plan field
    brain_plane_5s: true (scope_problems requires the matching approval field), else nothing. Campaign._attempt and
    handoff_check pass exactly this, so the handoff check stages the same invocation the run does."""
    return {'brain_plane_5s': True} if item.get('brain_plane_5s') is True else {}


def scope_problems(item, spec, targets, approval, environment, policy, now, store_root=None, store=None):
    """Does this one generated episode stay inside the approval? (empty = yes). Nothing is ever raised or defaulted.
    store_root (or store): the lab store whose approved root readiness()/episode_readiness() consult (None: F04 and F02 stay
    SAFETY_BLOCKED)."""
    store_root = store_root or store
    why = []
    c = approval.get('cluster') or {}
    if (environment.get('context'), (environment.get('cluster') or {}).get('uid')) != (c.get('context'), c.get('uid')):
        why.append('the environment is %s/%s, the approval names %s/%s' % (
            environment.get('context'), (environment.get('cluster') or {}).get('uid'), c.get('context'), c.get('uid')))
    try:
        scenario, acts = fe.spec_route(spec, targets, item.get('scenario'))
    except fe.FactoryEpisodeRefused as e:
        return why + [str(e)]
    fams = [s.get('family') for s in spec.get('steps') or []]
    for f in fams:
        if f not in (approval.get('families') or []):
            why.append('family %s is not approved' % f)
        if episode_readiness(f, spec, store_root, environment) == 'SAFETY_BLOCKED':
            why.append('%s is SAFETY_BLOCKED: %s' % (f, SAFETY_BLOCK_REASON.get(f)))
    faults = (targets.get('episode') or {}).get('faults') or {}
    ceil = approval.get('param_ceilings') or {}
    for a in acts:
        for k, v in ((faults.get(a) or {}).get('params') or {}).items():
            cap = (ceil.get(a) or {}).get(k)
            if not isinstance(cap, (int, float)) or isinstance(cap, bool):
                why.append('%s.%s has no approved ceiling' % (a, k))
            elif v > cap:
                why.append('%s.%s = %s exceeds the approved ceiling %s' % (a, k, v, cap))
        opt = (approval.get('provider_opt_ins') or {}).get(a)
        if a in fi.PROVIDER_ACTUATORS:
            if not opt or item.get('provider_opt_in') != opt:
                why.append('%s needs the approved provider opt-in (approval %r, episode %r)' % (a, opt, item.get('provider_opt_in')))
    if item.get('provider_opt_in') and not any(a in fi.PROVIDER_ACTUATORS for a in acts):
        why.append('a provider opt-in on an episode without a provider actuator')
    # Dual-cadence BRAIN_5S plane: an episode asks for it only with the literal plan field brain_plane_5s: true, and only when the
    # approval (which pins this plan's sha256) also says brain_plane_5s: true; family_inputs then seals it into experiment_env.
    if 'brain_plane_5s' in item and item['brain_plane_5s'] is not True:
        why.append('brain_plane_5s, when present, must be true (got %r)' % (item['brain_plane_5s'],))
    elif item.get('brain_plane_5s') is True and approval.get('brain_plane_5s') is not True:
        why.append('brain_plane_5s needs the approval field brain_plane_5s: true (approval %r)' % (approval.get('brain_plane_5s'),))
    if 'brain_plane_5s' in approval and approval['brain_plane_5s'] is not True:
        why.append('the approval field brain_plane_5s, when present, must be true (got %r)' % (approval['brain_plane_5s'],))
    try:
        ep_max = safety_policy.effective_limits(policy)['limits']['wallclock.episode_max_s']
    except Exception as e:   # noqa: BLE001
        return why + ['the policy gives no episode bound: %s' % e]
    if ep_max > approval.get('max_episode_s', 0):
        why.append('the policy episode bound %ss exceeds the approved max_episode_s %ss' % (ep_max, approval.get('max_episode_s')))
    try:
        if now + ep_max >= _iso_to_epoch(approval['expires_at']):
            why.append('the episode (up to %ss) would outlive the approval (expires %s)' % (ep_max, approval['expires_at']))
    except (KeyError, ValueError, TypeError):
        why.append('approval expires_at unreadable')
    return why


# ---------------------------------------------------------------- classification
def _v2_compound_key(record):
    """The v2 compound key (IC-2v2, DC-2v2, QW-1v2) a record's experiment id names, else None."""
    from .evaluator import compound_recovery as cr
    from .factory_cli import scenario_identity   # lazy: factory_cli imports this module
    k = scenario_identity(record)
    return k if k in cr.KEYS else None


def _uncovered_recovery_key(record):
    """The gated compound key (DC-1v2) a record's experiment id names when no adopted evaluator covers its recovery, else None."""
    from .evaluator import compound_recovery as cr
    from .factory_cli import scenario_identity   # lazy: factory_cli imports this module
    from .rules import f02_path_a
    k = scenario_identity(record)
    return k if k == f02_path_a.DC1_KEY and k not in cr.KEYS else None


def classify(record, store=None):
    """(result, reasons, unsafe_boundary) for one lifecycle record (EPISODE.json). A v2 compound (IC-2v2, DC-2v2, QW-1v2) is a
    full PASS only on the compound-recovery v1 evaluator's PASS and the operator's adoption of that contract (store/approved),
    never on the bare executor recovery criterion; every other scenario is classified exactly as before."""
    cleanup = (record.get('cleanup') or {}).get('status')
    er = record.get('episode_result') or {}
    v = record.get('verdict') or {}
    outcome = record.get('outcome')
    if outcome == 'REFUSED':
        return 'BLOCKED', ['admission refused: %s' % (record.get('admission_gate') or {}).get('reasons')], False
    unsafe = cleanup not in CLEAN_CLEANUP
    reasons = list(er.get('reasons') or [])
    if er.get('result') == 'VALID_EPISODE':
        if er.get('fault_manifestation') == 'OBSERVED' and _uncovered_recovery_key(record):
            # DC-1 v2: compound-recovery v1 r2 does not list it; its recovery is credited only by the DC-1 v2 extension
            # (evaluator/compound_recovery_dc1.py) PASS AND that contract's own operator adoption, on top of the aggregate
            from .rules import f02_path_a
            from .evaluator import compound_recovery_dc1 as crd
            c = crd.credit_record(f02_path_a.DC1_KEY, record, store) if v.get('recovery') == 'RECOVERED' else None
            if c is not None and c['recovery_credited'] is True:
                return 'PASS', reasons + ['%s recovery %s' % (f02_path_a.DC1_KEY, c['reason'])], unsafe
            adopted = (c['adoption'] if c is not None else crd.adoption_status(store))['adopted'] is True
            why = c['reason'] if c is not None else 'the aggregate recovery is %s' % v.get('recovery')
            if adopted:
                # review 1 NIT-7: the extension is adopted, so the Path A "no evaluator" note no longer applies
                return 'INCONCLUSIVE', reasons + ['valid execution and every fault manifested, but the %s recovery is not credited '
                                                  'by %s %s: %s' % (f02_path_a.DC1_KEY, crd.CONTRACT['contract_id'],
                                                                    crd.CONTRACT['contract_revision'], why)], unsafe
            return 'INCONCLUSIVE', reasons + ['valid execution and every fault manifested, but the %s recovery is not credited: '
                                              '%s' % (f02_path_a.DC1_KEY, f02_path_a.DC1_CONTRACT['recovery_credit']),
                                              '%s: %s' % (crd.CONTRACT['contract_id'], why)], unsafe
        if er.get('fault_manifestation') == 'OBSERVED':
            # a full PASS also needs the independent aggregate recovery (2026-11-11 DC-2: VALID + OBSERVED, evaluator
            # RECOVERY_NOT_OBSERVED for F01, lifecycle recovery NOT_RECOVERED, wrongly classified PASS)
            if v.get('recovery') == 'RECOVERED':
                key = _v2_compound_key(record)
                if key:
                    from .evaluator import compound_recovery as cr
                    c = cr.credit_record(key, record, store)
                    if not c['recovery_credited']:
                        return 'INCONCLUSIVE', reasons + ['valid execution and every fault manifested, but the %s recovery is not '
                                                          'credited: %s' % (key, c['reason'])], unsafe
                return 'PASS', reasons, unsafe
            return 'INCONCLUSIVE', reasons + ['valid execution and every fault manifested, but recovery is %s (not a full PASS)'
                                              % v.get('recovery')], unsafe
        return 'FAIL', reasons + ['valid execution; fault effect %s (not a cleanup failure)' % er.get('fault_manifestation')], unsafe
    if er.get('result') == 'INVALID_EPISODE':
        return 'FAIL', reasons + list(v.get('failures') or []), unsafe
    return 'INCONCLUSIVE', reasons + list(v.get('missing') or []), unsafe


def guard_safety_abort(rec):
    """The guard's own abort reason when it aborted the episode on a safety limit (a ceiling breach, memory or disk floor,
    wall clock), else None. Such an abort is terminal for the whole invocation, whatever the cleanup: retrying would start
    another bounded fault experiment automatically right after a safety stop (ep-5e00006a5e5e5e5e5e5e). An operator STOP
    is reported separately (outcome STOPPED) and is terminal as well."""
    v = (rec or {}).get('verdict') or {}
    if v.get('guard_outcome') == 'ABORTED':
        return 'the guard aborted the episode on a safety limit (%s)' % ', '.join(v.get('failures') or ['guard ABORTED'])
    return None


EXECUTOR_REFUSAL_PREFIX = 'arena-gate: factory-run refused:'   # arena/cmd/arena-gate factoryrun.go refuse(): pre-execution only


def executor_refusal(run_dir):
    """The executor's own pre-execution refusal line (factory-run admission, before any deploy or fault) from the attempt's
    stage experiment.log, else None. Such a refusal after a runner GO is a suite-to-executor handoff defect (the control
    plane generated inputs the executor rejects: 2026-11-11 F07 'binding slot \"q0\" differs from target slot \"\"'): the next
    episodes come from the same generator, so it is terminal for the campaign even with CLEAN cleanup. A completed episode
    whose effect was NOT_OBSERVED never carries this line and is unaffected."""
    try:
        with open(os.path.join(run_dir, 'state', 'experiment.log')) as f:
            for ln in f:
                if ln.startswith(EXECUTOR_REFUSAL_PREFIX):
                    return ln.strip()
    except OSError:
        return None
    return None


def _episode_summary(rec):
    v, c = rec.get('verdict') or {}, rec.get('cleanup') or {}
    return {'outcome': rec.get('outcome'), 'episode_result': rec.get('episode_result'), 'verdict': v.get('verdict'),
            'failures': v.get('failures'), 'missing': v.get('missing'), 'manifestation': v.get('fault_manifestation'),
            'recovery': v.get('recovery'), 'fault_removed': v.get('fault_removed'), 'guard_outcome': v.get('guard_outcome'),
            'barrier_states': v.get('barrier_states'), 'seal_sha256': v.get('seal_sha256'), 'cleanup': c.get('status'),
            'escalation': c.get('escalation'), 'stopped_descendants': c.get('stopped_descendants'),
            'surviving_descendants': c.get('surviving_descendants'),
            'stopped': rec.get('outcome') == 'STOPPED', 'interrupted': rec.get('outcome') == 'INTERRUPTED',
            'training_eligibility': 'NOT_TRAINABLE (FACTORY_NOT_QUALIFIED)',
            'scientific_qualification': v.get('scientific_qualification', 'NOT_CLAIMED')}


# ---------------------------------------------------------------- runner
class Campaign:
    def __init__(self, plan_path, approval_path, campaign_dir, prepare_fn=fe.prepare, run_fn=fe.run, kubectl=None,
                 clock=time.time):
        self.plan_path, self.approval_path = os.path.abspath(plan_path), os.path.abspath(approval_path)
        self.dir = os.path.abspath(campaign_dir)
        self.plan = load_plan(self.plan_path)
        self.store = self.plan['store']
        self.paths = store_mod.paths(self.store)
        self.prepare_fn, self.run_fn, self.clock = prepare_fn, run_fn, clock
        self.environment = common.read_json(self.plan['environment'])
        self.kubectl = kubectl
        self.status_path = os.path.join(self.dir, 'CAMPAIGN.json')
        self.stop_path = os.path.join(self.dir, 'STOP')
        self._lock = None

    # ---- inputs
    def _release(self):
        r = self.plan['release']
        return {'candidate_path': os.path.abspath(r['candidate']), 'approved_root': os.path.abspath(self.store),
                'approval_rel': r['approval_rel'], 'bin_dir': os.path.abspath(r['bin_dir']),
                'assurance': r.get('assurance') or ASSURANCE_INDEPENDENT}

    def _kube(self):
        if self.kubectl is None:
            self.kubectl = common.Kubectl(self.environment.get('context'), kubectl=self.plan['kubectl'])
        return self.kubectl

    def _namespace_present(self, ns):
        try:
            return bool(self._kube().run('get', 'namespace', ns, '--ignore-not-found', '-o', 'name').strip())
        except common.KubectlError:
            return None

    def _stopped(self):
        return [p for p in (self.stop_path, self.paths['stop']) if os.path.lexists(p)]

    def _writer_held(self):
        fd = os.open(self.paths['writer_lock'], os.O_RDWR | os.O_CREAT, 0o600)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fcntl.flock(fd, fcntl.LOCK_UN)
            return False
        except OSError:
            return True
        finally:
            os.close(fd)

    # ---- durable state
    def _new_state(self):
        cand = common.read_json(self._release()['candidate_path'])
        return {'schema': SCHEMA, 'campaign_id': self.plan['campaign_id'], 'status': 'NOT_STARTED',
                'plan': {'path': self.plan_path, 'sha256': _sha_file(self.plan_path)},
                'approval': {'path': self.approval_path, 'sha256': _sha_file(self.approval_path)},
                'source': {'revision': cand['source']['revision'], 'release_id': cand.get('release_id'),
                           'candidate_sha256': _sha_file(self._release()['candidate_path']),
                           'release_assurance': self._release()['assurance']},
                'cluster': {'context': self.environment.get('context'), 'uid': (self.environment.get('cluster') or {}).get('uid')},
                'episodes': [{'key': e['key'], 'state': 'PENDING', 'result': None, 'attempts': []} for e in self.plan['episodes']],
                'events': [], 'stop_reason': None}

    def _save(self, st):
        st['updated_at'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(self.clock()))
        _write_atomic(self.status_path, st)
        _write_atomic(os.path.join(self.dir, 'SUMMARY.json'), summary(st, store_root=self.store))

    def _event(self, st, kind, **data):
        st['events'].append(dict(data, kind=kind, at=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(self.clock()))))
        self._save(st)

    def _stop_campaign(self, st, status, reason):
        st['status'], st['stop_reason'] = status, reason
        for e in st['episodes']:
            if e['state'] == 'PENDING':
                e['state'], e['result'] = 'DONE', 'NOT_ATTEMPTED'
        self._event(st, 'CAMPAIGN_STOPPED', status=status, reason=reason)
        return st

    # ---- dry-run
    def dry_run(self):
        """Offline: approval, scope, spec route and FACTORY launch inputs per episode. Touches no cluster, starts nothing,
        writes nothing outside a returned report."""
        now = self.clock()
        out = {'schema': SCHEMA + '.dry-run', 'campaign_id': self.plan['campaign_id'], 'plan_sha256': _sha_file(self.plan_path),
               'approval_problems': approval_problems(self.approval_path, self.plan_path, self.store, now), 'episodes': []}
        approval = common.read_json(self.approval_path)
        policy = common.read_json(self.plan['policy'])
        cand = common.read_json(self._release()['candidate_path'])
        for i, item in enumerate(self.plan['episodes']):
            spec, targets = common.read_json(item['spec']), common.read_json(item['targets'])
            row = {'key': item['key'], 'seed': item['seed'], 'families': [s.get('family') for s in spec.get('steps') or []],
                   'episode_id': episode_id(self.plan['campaign_id'], item['key'], 1)}
            why = scope_problems(item, spec, targets, approval, self.environment, policy, now, store_root=self.store)
            if not why:
                try:
                    sc, acts = fe.spec_route(spec, targets, item.get('scenario'))
                    inp = fi.factory_episode_launch(os.path.join(self.dir, '.dry-run-never-created', item['key']), cand, policy,
                                                    acts, sc, row['episode_id'], item['seed'], item['targets'],
                                                    item['world_bundle_sha256'], (self.environment.get('cluster') or {}).get('uid'),
                                                    self.environment.get('context'), self.plan['prometheus_url'],
                                                    provider_opt_in=item.get('provider_opt_in'),
                                                    approved_root=os.path.join(self.store, 'approved'),
                                                    brain_plane_5s=item.get('brain_plane_5s') is True)
                    row.update(scenario=sc, actuators=acts, argv=inp['experiment']['argv'], namespace=inp['namespace'],
                               compound=_compound_id(spec))
                except (fe.FactoryEpisodeRefused, fi.FamilyInputsRefused) as e:
                    why.append(str(e))
            row['would_run'] = not why and not out['approval_problems']
            row['problems'] = why
            out['episodes'].append(row)
        out['would_run'] = sum(1 for r in out['episodes'] if r['would_run'])
        return out

    # ---- run
    def run(self):
        os.makedirs(self.dir, exist_ok=True)
        self._lock = open(os.path.join(self.dir, 'CAMPAIGN.lock'), 'a')
        try:
            fcntl.flock(self._lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            self._lock.close()
            raise CampaignRefused('another campaign supervisor holds %s/CAMPAIGN.lock' % self.dir)
        try:
            return self._run()
        finally:
            fcntl.flock(self._lock, fcntl.LOCK_UN)
            self._lock.close()

    def _resume_problems(self, st):
        if st.get('plan', {}).get('sha256') != _sha_file(self.plan_path):
            return ['CAMPAIGN.json belongs to another plan']
        if st['status'] in ('STOPPED_UNSAFE', 'BOUNDARY_UNVERIFIED'):
            return ['the campaign stopped %s (%s); it never resumes automatically' % (st['status'], st.get('stop_reason'))]
        why = []
        for e in st['episodes']:
            if e['state'] != 'RUNNING':
                continue
            last = e['attempts'][-1]
            rec_path = os.path.join(last['lifecycle_dir'], 'EPISODE.json')
            rec = common.read_json(rec_path) if os.path.isfile(rec_path) else None
            cleanup = ((rec or {}).get('cleanup') or {}).get('status')
            present = self._namespace_present(last['namespace'])
            if rec is None or cleanup not in CLEAN_CLEANUP or present is not False:
                why.append('%s attempt %d: boundary unverified (record %s, cleanup %r, namespace present %r)' % (
                    e['key'], last['attempt'], 'present' if rec else 'missing', cleanup, present))
            else:
                result, reasons, _ = classify(rec, self.store)
                last.update(result=result, reasons=reasons + ['recorded after a supervisor interruption'],
                            evidence=_episode_summary(rec))
                e['state'], e['result'] = 'DONE', result
        return why

    def _run(self):
        if os.path.isfile(self.status_path):
            st = common.read_json(self.status_path)
            why = self._resume_problems(st)
            if why:
                if st['status'] not in ('STOPPED_UNSAFE', 'BOUNDARY_UNVERIFIED'):
                    self._stop_campaign(st, 'BOUNDARY_UNVERIFIED', '; '.join(why))
                raise CampaignRefused('resume refused: %s' % '; '.join(why))
            self._event(st, 'CAMPAIGN_RESUMED')
        else:
            st = self._new_state()
        st['status'] = 'RUNNING'
        self._save(st)
        approval = common.read_json(self.approval_path)
        policy = common.read_json(self.plan['policy'])
        profile = self.plan['profile']
        from . import profile as prof
        b = prof.builtin_profiles()
        profile_doc = b[profile] if profile in b else prof.load(profile)
        for idx, item in enumerate(self.plan['episodes']):
            e = st['episodes'][idx]
            if e['state'] == 'DONE':
                continue
            while True:
                now = self.clock()
                stop = self._stopped()
                if stop:
                    return self._stop_campaign(st, 'STOPPED', 'STOP latch %s' % stop)
                why = approval_problems(self.approval_path, self.plan_path, self.store, now)
                if why:
                    return self._stop_campaign(st, 'STOPPED', 'approval no longer valid: %s' % '; '.join(why))
                if self._writer_held():
                    return self._stop_campaign(st, 'STOPPED', 'COMPETING_WRITER: %s is held' % self.paths['writer_lock'])
                attempt = len(e['attempts']) + 1
                rec, result, reasons, unsafe, started = self._attempt(st, e, item, attempt, approval, policy, profile_doc, now)
                if unsafe:
                    # record the episode's own result before stopping (it was left None: SUITE-SCORECARD showed F08 'None')
                    e['state'], e['result'] = 'DONE', result
                    return self._stop_campaign(st, 'STOPPED_UNSAFE', '%s attempt %d: %s' % (item['key'], attempt, unsafe))
                if rec is not None and rec.get('outcome') in ('STOPPED', 'INTERRUPTED'):
                    e['state'], e['result'] = 'DONE', result
                    return self._stop_campaign(st, 'STOPPED', '%s ended %s' % (item['key'], rec['outcome']))
                abort = guard_safety_abort(rec)
                if abort:
                    e['state'], e['result'] = 'DONE', result
                    return self._stop_campaign(st, 'STOPPED', '%s attempt %d: %s; terminal for this campaign' % (
                        item['key'], attempt, abort))
                refusal = executor_refusal(e['attempts'][-1]['run_dir']) if e.get('attempts') else None
                if refusal:
                    e['state'], e['result'] = 'DONE', result
                    return self._stop_campaign(st, 'STOPPED', '%s attempt %d: the executor refused its configuration before any '
                                               'fault (%s); a suite-to-executor handoff defect is terminal for this campaign'
                                               % (item['key'], attempt, refusal[:300]))
                retry = attempt < int(approval.get('max_attempts', 1)) and (
                    (result == 'BLOCKED' and not started and approval.get('retry_blocked') is True) or
                    (result in ('FAIL', 'INCONCLUSIVE') and started and approval.get('retry_failed_injection') is True))
                if retry:
                    self._event(st, 'RETRY', key=item['key'], attempt=attempt, result=result)
                    continue
                e['state'], e['result'] = 'DONE', result
                self._save(st)
                break
        st['status'] = 'COMPLETE'
        self._event(st, 'CAMPAIGN_COMPLETE')
        return st

    def _attempt(self, st, e, item, attempt, approval, policy, profile_doc, now):
        """One attempt. Returns (record, result, reasons, unsafe_reason_or_None, runner_may_have_started)."""
        ep = episode_id(self.plan['campaign_id'], item['key'], attempt)
        base = os.path.join(self.dir, 'episodes', item['key'], 'a%d' % attempt)
        a = {'attempt': attempt, 'episode_id': ep, 'seed': item['seed'], 'namespace': fi.episode_namespace(ep),
             'run_dir': os.path.join(base, 'run'), 'lifecycle_dir': os.path.join(base, 'lifecycle'),
             'world_bundle_sha256': item['world_bundle_sha256'], 'started_at': now, 'result': None}
        e['attempts'].append(a)
        e['state'] = 'RUNNING'
        self._save(st)
        spec, targets = common.read_json(item['spec']), common.read_json(item['targets'])
        why = scope_problems(item, spec, targets, approval, self.environment, policy, now, store_root=self.store)
        if not why:
            try:
                sc, acts = fe.spec_route(spec, targets, item.get('scenario'))
                a.update(scenario=sc, actuators=acts, families=[s.get('family') for s in spec['steps']], compound=_compound_id(spec))
            except fe.FactoryEpisodeRefused as ex:
                why = [str(ex)]
        if why:
            a.update(result='BLOCKED', reasons=['outside the approval: %s' % w for w in why])
            self._save(st)
            return None, 'BLOCKED', a['reasons'], None, False
        os.makedirs(base, exist_ok=True)
        try:
            inputs, plan = self.prepare_fn(
                self.store, self.environment, spec, self._release(), policy, item['targets'], ep, item['seed'],
                item['world_bundle_sha256'], self.plan['prometheus_url'], a['run_dir'], self.plan['kubectl'],
                item['min_running_containers'], scenario=item.get('scenario'),
                prometheus_portforward=fe._portforward(self.plan['prometheus_url']) if self.plan.get('prometheus_portforward') else None,
                bad_deploy_allow=common.read_json(item['bad_deploy_allow']) if item.get('bad_deploy_allow') else None,
                provider_opt_in=item.get('provider_opt_in'), experiment_options=item.get('experiment_options'),
                experiment_options_sha256=item.get('experiment_options_sha256'), **gate_kwargs(item),
                **brain_plane_5s_kwargs(item))
        except (fe.FactoryEpisodeRefused, fi.FamilyInputsRefused) as ex:
            a.update(result='BLOCKED', reasons=['prepare refused: %s' % ex])
            self._save(st)
            return None, 'BLOCKED', a['reasons'], None, False
        if plan.get('status') != 'PREPARED':
            a.update(result='BLOCKED', reasons=['plan %s: %s' % (plan.get('status'), plan.get('reasons'))])
            self._save(st)
            return None, 'BLOCKED', a['reasons'], None, False
        a['plan_sha256'] = _sha_file(os.path.join(plan['run_dir'], 'PLAN.json'))
        self._save(st)
        try:
            rec = self.run_fn(self.store, self.environment, profile_doc, spec, common.read_json(item['authorization']),
                              self._release(), policy, os.path.join(plan['run_dir'], 'PLAN.json'), a['lifecycle_dir'],
                              kubectl=self._kube(),
                              go_basis={'kind': 'CAMPAIGN_APPROVAL', 'approval_path': self.approval_path,
                                        'campaign_plan_path': self.plan_path})
        except fe.FactoryEpisodeRefused as ex:   # refused before anything started (e.g. S10 node images)
            a.update(result='BLOCKED', reasons=['run refused: %s' % ex])
            self._save(st)
            return None, 'BLOCKED', a['reasons'], None, False
        except (KeyboardInterrupt, lifecycle.Terminated):
            self._record_after_failure(st, a, 'supervisor interrupted')
            raise
        except Exception as ex:   # noqa: BLE001 - loss of supervision: never continue
            self._record_after_failure(st, a, 'supervision lost: %s: %s' % (type(ex).__name__, ex))
            return None, 'INCONCLUSIVE', a['reasons'], a['reasons'][0], True
        result, reasons, unsafe = classify(rec, self.store)
        a.update(result=result, reasons=reasons, evidence=_episode_summary(rec))
        present = self._namespace_present(a['namespace'])
        a['namespace_present_after'] = present
        bad = None
        if unsafe:
            bad = 'cleanup %s (escalation %s)' % ((rec.get('cleanup') or {}).get('status'), (rec.get('cleanup') or {}).get('escalation'))
        elif present is not False:
            bad = 'namespace %s %s after the episode' % (a['namespace'], 'still present' if present else 'undeterminable')
        self._save(st)
        return rec, result, reasons, bad, rec.get('outcome') != 'REFUSED'

    def _record_after_failure(self, st, a, why):
        rec_path = os.path.join(a['lifecycle_dir'], 'EPISODE.json')
        rec = common.read_json(rec_path) if os.path.isfile(rec_path) else None
        a.update(result='INCONCLUSIVE', reasons=[why], evidence=_episode_summary(rec) if rec else None)
        self._stop_campaign(st, 'STOPPED_UNSAFE', '%s; boundary not verified' % why)


# ---------------------------------------------------------------- preparation (offline; writes only under --out)
SEED_VERSION = 'odys.factory.v2.campaign-seed.v1'
CATALOGUE_SCHEMA = 'odys.factory.v2.campaign-catalogue.v1'
ENTRY_INPUTS = ('spec.json', 'targets.json', 'authorization.json', 'world.json')   # world.json: factory-target world_bundle, service_count
CONDITIONS = {'F-BAD-DEPLOY': 'F06 needs the bad-image recipe build, IMAGE-VERIFY / NODES-VERIFY, the strict DEF-010 bad_deploy '
                              'binding in targets.json and a bad_deploy_allow.json in the entry directory'}


def entry_seed(campaign_id, key):
    """Deterministic, outcome-blind seed per (campaign, entry): fixed before any world exists; run factory-target with it."""
    return int.from_bytes(hashlib.sha256(('%s|%s|%s' % (SEED_VERSION, campaign_id, key)).encode()).digest()[:8], 'big') >> 1


def _family_entry(fid, environment, store_root=None):
    from . import admission
    f = families.FAMILIES[fid]
    act = f['actuator']
    blocked, findings, world_req, conditions = [], [], [], []
    lanes = [p for p in f02_lane.LANES if store_root and not f02_lane.activation(os.path.join(store_root, 'approved'), path=p)] \
        if fid == 'F02' else []
    if readiness(store_root).get(fid) == 'SAFETY_BLOCKED' and not lanes:
        blocked.append('%s SAFETY_BLOCKED: %s' % (fid, SAFETY_BLOCK_REASON.get(fid)))
    elif lanes:
        # review-1 finding 2: an ADOPTED F02 lane is planned; each episode is still admitted only by episode_readiness /
        # scope_problems (the lane spec, launch bound, sequence and the operator's separate campaign authorization)
        conditions.append('F02 runs only as the adopted bootstrap lane %s (episode_readiness %s per episode)' % (
            ', '.join(f02_lane.LANES[p]['lane_id'] for p in lanes), F02_LANE_READINESS))
    if act in fi.REFUSED_ACTUATORS and not (act == fi.F04_ACTUATOR and store_root
                                            and not fi.f04_activation(os.path.join(store_root, 'approved'))[1]):
        blocked.append('%s actuator refused: %s' % (act, fi.REFUSED_ACTUATORS[act]))
    if act in fi.PROVIDER_ACTUATORS:
        conditions.append('provider opt-in: the episode provider_opt_in and the approval provider_opt_ins[%s] must name the '
                          'same operator' % act)
    if act in CONDITIONS:
        conditions.append(CONDITIONS[act])
    if environment is not None:
        try:
            causes = admission.check_family({'step_id': fid.lower(), 'family': fid, 'target': {}}, environment,
                                            admission.telemetry_capabilities(environment))
        except (KeyError, TypeError) as e:
            causes = [{'class': 'CAPABILITY_MISSING', 'check': 'environment', 'detail': 'environment record unusable: %s' % e}]
        for c in causes:
            if c['check'].endswith(('.technology', '.runtime_control')):
                world_req.append(c['detail'])        # a property of the generated world, checked at prepare/factory-run
            elif c['class'] == 'SCIENTIFICALLY_UNSUPPORTED':
                findings.append('research hold (a FACTORY finding, never a pass): %s' % c['detail'])
            else:
                findings.append('%s: %s' % (c['class'], c['detail']))
    if fid in ('F01', 'F02', 'F03'):
        findings.append('V2 research visibility/statistics rule for %s is inert without its operator adoption record; FACTORY '
                        'records it, QUALIFY blocks on it' % fid)
    return {'members': [fid], 'actuators': [act], 'scenario': 'E2', 'blocked': blocked, 'findings': findings,
            'world_requirements': world_req, 'conditions': conditions}


def catalogue(campaign_id, environment=None, store_root=None):
    """All nine families and the three registered compounds, each with its deterministic seed and exact status inputs."""
    out = {}
    fam_entries = {fid: _family_entry(fid, environment, store_root) for fid in sorted(families.FAMILIES)}
    for fid, e in fam_entries.items():
        out[fid.lower()] = dict(e, kind='family', id=fid)
    for name, c in sorted(families.COMPOUND_CLASSES.items()):
        mem = [f for f, _ in c['steps']]
        sub = [fam_entries[f] for f in mem]
        out[name.lower()] = {'kind': 'compound', 'id': families.compound_qualified_id(name), 'compound': name, 'members': mem,
                             'actuators': [families.FAMILIES[f]['actuator'] for f in mem],
                             'scenario': 'E4' if c['relationship'] == 'causal_chain' else 'E3',
                             'relationship': c['relationship'], 'roles': [r for _, r in c['steps']],
                             'blocked': ['member %s' % b for s in sub for b in s['blocked']],
                             'findings': sorted({x for s in sub for x in s['findings']}),
                             'world_requirements': sorted({x for s in sub for x in s['world_requirements']}),
                             'conditions': sorted({x for s in sub for x in s['conditions']}),
                             'harness': c['harness'], 'v2_status': c['status']}
    for key, e in out.items():
        e['key'] = key
        e['seed'] = entry_seed(campaign_id, key)
    return out


def prepare(base, inputs_dir, out_dir, now=None):
    """Offline campaign preparation. `base` = the plan fields shared by every episode (store, environment, profile, policy,
    release{candidate, approval_rel, bin_dir, assurance}, kubectl, prometheus_url[, prometheus_portforward], campaign_id).
    Writes, under a NEW out_dir: CATALOGUE.json (every family and compound, its seed and status), CAMPAIGN-PLAN.json (only
    entries that are not BLOCKED and whose operator inputs <inputs_dir>/<key>/{spec,targets,authorization,world}.json exist and
    bind that entry), and CAMPAIGN-APPROVAL.draft.json (facts filled, every operator decision a '<...>' placeholder: it never
    verifies as is). Nothing is executed; no cluster is contacted; no input is generated on the operator's behalf."""
    if os.path.exists(out_dir):
        raise CampaignRefused('%s exists: preparation writes a new directory' % out_dir)
    cid = base.get('campaign_id')
    if not (isinstance(cid, str) and fi.ID_RE.match(cid)):
        raise CampaignRefused('base.campaign_id %r' % cid)
    env = common.read_json(base['environment']) if base.get('environment') else None
    cat = catalogue(cid, env, base.get('store'))
    episodes = []
    for key, e in cat.items():
        d = os.path.join(inputs_dir, key) if inputs_dir else None
        missing = [n for n in ENTRY_INPUTS if not (d and os.path.isfile(os.path.join(d, n)))]
        if 'F-BAD-DEPLOY' in e['actuators']:
            if not (d and os.path.isfile(os.path.join(d, 'bad_deploy_allow.json'))):
                missing.append('bad_deploy_allow.json')
        if e['blocked']:
            e['status'] = 'BLOCKED'
            continue
        problems = []
        if missing:
            e.update(status='NEEDS_INPUTS', missing_inputs=missing,
                     how='run the release factory-target with seed %d for %s; write the signed spec, its authorization record and '
                         'world.json {world_bundle_sha256, service_count} into %s' % (e['seed'], '+'.join(e['members']),
                                                                                       d or '<inputs>/%s' % key))
            continue
        spec, targets, world = (common.read_json(os.path.join(d, n)) for n in ('spec.json', 'targets.json', 'world.json'))
        fams = [s.get('family') for s in spec.get('steps') or []]
        if fams != e['members']:
            problems.append('spec families %s are not this entry\'s %s' % (fams, e['members']))
        try:
            sc, acts = fe.spec_route(spec, targets)
            if sc != e['scenario'] or acts != e['actuators']:
                problems.append('spec route %s %s, entry %s %s' % (sc, acts, e['scenario'], e['actuators']))
        except fe.FactoryEpisodeRefused as ex:
            problems.append(str(ex))
        if not (isinstance(world.get('world_bundle_sha256'), str) and re.match(r'^[0-9a-f]{64}$', world['world_bundle_sha256'])):
            problems.append('world.json world_bundle_sha256 must be the factory-target world_bundle (64 hex)')
        if not isinstance(world.get('service_count'), int) or isinstance(world.get('service_count'), bool) or world['service_count'] < 1:
            problems.append('world.json service_count must be the factory-target service_count')
        if world.get('seed') not in (None, e['seed']):
            problems.append('world.json was generated for seed %s, the entry seed is %s' % (world.get('seed'), e['seed']))
        if problems:
            e.update(status='INPUT_MISMATCH', problems=problems)
            continue
        ep = {'key': key, 'seed': e['seed'], 'spec': os.path.abspath(os.path.join(d, 'spec.json')),
              'targets': os.path.abspath(os.path.join(d, 'targets.json')),
              'authorization': os.path.abspath(os.path.join(d, 'authorization.json')),
              'world_bundle_sha256': world['world_bundle_sha256'], 'min_running_containers': world['service_count'] + 2}
        if len(e['members']) == 1 and e['scenario'] != 'E2':
            ep['scenario'] = e['scenario']
        if any(a in fi.PROVIDER_ACTUATORS for a in e['actuators']):
            ep['provider_opt_in'] = '<operator name opting in to %s>' % '+'.join(a for a in e['actuators'] if a in fi.PROVIDER_ACTUATORS)
        if 'F-BAD-DEPLOY' in e['actuators']:
            ep['bad_deploy_allow'] = os.path.abspath(os.path.join(d, 'bad_deploy_allow.json'))
        episodes.append(ep)
        e['status'] = 'IN_PLAN'
    os.makedirs(out_dir)
    rec = {'schema': CATALOGUE_SCHEMA, 'campaign_id': cid, 'generated_at': common.utcnow(), 'seed_rule': SEED_VERSION +
           ': int(sha256("<version>|<campaign_id>|<key>")[0:8]) >> 1', 'registry_sha256': families.registry_sha256(),
           'environment_sha256': (env or {}).get('content_sha256'), 'entries': cat,
           'counts': {s: sum(1 for e in cat.values() if e['status'] == s) for s in ('IN_PLAN', 'NEEDS_INPUTS', 'INPUT_MISMATCH', 'BLOCKED')}}
    _write_atomic(os.path.join(out_dir, 'CATALOGUE.json'), rec)
    result = {'catalogue': os.path.join(out_dir, 'CATALOGUE.json'), 'counts': rec['counts'], 'plan': None, 'approval_draft': None}
    if not episodes:
        return result
    plan = {k: base[k] for k in ('store', 'environment', 'profile', 'policy', 'kubectl', 'prometheus_url', 'release', 'campaign_id')
            if k in base}
    plan.update(schema=PLAN_SCHEMA, prometheus_portforward=bool(base.get('prometheus_portforward')), episodes=episodes)
    pp = os.path.join(out_dir, 'CAMPAIGN-PLAN.json')
    _write_atomic(pp, plan)
    ceil = {}
    for ep in episodes:
        targets = common.read_json(ep['targets'])
        for a, f in ((targets.get('episode') or {}).get('faults') or {}).items():
            for k, v in (f.get('params') or {}).items():
                ceil.setdefault(a, {})[k] = '<your ceiling for %s.%s (this plan uses %s)>' % (a, k, v)
    fams = sorted({f for ep in episodes for f in cat[ep['key']]['members']})
    draft = {'schema': APPROVAL_SCHEMA, 'decision': 'APPROVE_CAMPAIGN', 'approver': '<your name>',
             'approver_is_human': '<replace with JSON true>', 'campaign_plan_sha256': _sha_file(pp),
             'cluster': {'context': (env or {}).get('context'), 'uid': ((env or {}).get('cluster') or {}).get('uid')},
             'expires_at': '<YYYY-MM-DDTHH:MM:SSZ, UTC>', 'families': fams, 'param_ceilings': ceil,
             'max_episode_s': '<at least the policy wallclock.episode_max_s>',
             'provider_opt_ins': {a: '<operator name>' for ep in episodes for a in cat[ep['key']]['actuators'] if a in fi.PROVIDER_ACTUATORS},
             'max_attempts': 1, 'retry_blocked': False, 'retry_failed_injection': False,
             'note': 'DRAFT: review every field; families lists what the plan contains, not an approval. Re-hash the plan if you '
                     'edit it (a provider_opt_in placeholder in the plan must be replaced first), then install -m 0444 under '
                     '<store>/approved/.'}
    _write_atomic(os.path.join(out_dir, 'CAMPAIGN-APPROVAL.draft.json'), draft)
    result.update(plan=pp, approval_draft=os.path.join(out_dir, 'CAMPAIGN-APPROVAL.draft.json'), episodes=len(episodes))
    return result


def coverage(st, store_root=None):
    """Every family F01-F09 and every registered compound, with this campaign's result or why it did not run."""
    ready, reason = readiness(store_root), safety_block_reason(store_root)
    by_key = {}
    for e in st['episodes']:
        last = e['attempts'][-1] if e['attempts'] else {}
        by_key[e['key']] = {'result': e['result'], 'state': e['state'], 'families': last.get('families'), 'compound': last.get('compound')}
    fam = {}
    for fid in sorted(families.FAMILIES):
        runs = [dict(k=k, **v) for k, v in by_key.items() if (v['families'] or []) == [fid]]
        fam[fid] = {'readiness': ready.get(fid), 'blocked_reason': reason.get(fid),
                    'episodes': [{'key': r['k'], 'result': r['result']} for r in runs],
                    'status': 'BLOCKED' if ready.get(fid) == 'SAFETY_BLOCKED' else ('IN_CAMPAIGN' if runs else 'NOT_IN_PLAN')}
    comp = {}
    for name, c in sorted(families.COMPOUND_CLASSES.items()):
        qid = families.compound_qualified_id(name)
        mem = [f for f, _ in c['steps']]
        blk = [f for f in mem if ready.get(f) == 'SAFETY_BLOCKED']
        runs = [k for k, v in by_key.items() if v['compound'] == qid]
        comp[name] = {'id': qid, 'members': mem, 'blocked_members': blk,
                      'episodes': [{'key': k, 'result': by_key[k]['result']} for k in runs],
                      'status': 'BLOCKED' if blk else ('IN_CAMPAIGN' if runs else 'NOT_IN_PLAN')}
    return {'families': fam, 'compounds': comp}


def _compound_id(spec):
    fams = [s.get('family') for s in spec.get('steps') or []]
    if spec.get('executor_scenario') is not None:
        # a versioned compound (planner IC-2v2 / DC-2v2 / QW-1v2) is recorded and summarized under its exact versioned id,
        # never under the unversioned class id its members also match
        return spec.get('scenario_identity')
    for name, c in families.COMPOUND_CLASSES.items():
        if [f for f, _ in c['steps']] == fams:
            return families.compound_qualified_id(name)
    return None


def summary(st, store_root=None):
    """Machine-readable readiness + execution summary (readiness as readiness(store_root) gives it)."""
    counts = {r: 0 for r in RESULTS}
    per_family = {}
    for e in st['episodes']:
        if e['result'] in counts:
            counts[e['result']] += 1
        last = e['attempts'][-1] if e['attempts'] else {}
        for f in last.get('families') or []:
            per_family.setdefault(f, []).append({'key': e['key'], 'result': e['result'], 'attempts': len(e['attempts'])})
    return {'schema': SCHEMA + '.summary', 'campaign_id': st['campaign_id'], 'status': st['status'],
            'stop_reason': st.get('stop_reason'), 'counts': counts, 'per_family': per_family,
            'readiness': readiness(store_root), 'safety_blocked': safety_block_reason(store_root),
            'coverage': coverage(st, store_root),
            'source': st.get('source'),
            'cluster': st.get('cluster'), 'training_eligibility': 'NOT_TRAINABLE (FACTORY_NOT_QUALIFIED)',
            'episodes_passed_live': sum(1 for e in st['episodes'] if e['result'] == 'PASS'),
            'note': 'PASS counts come from this campaign\'s own records; LIVE_VERIFIED is an operator acceptance decision'}


def main(argv=None):
    ap = argparse.ArgumentParser(prog='odys-factory campaign')
    sub = ap.add_subparsers(dest='cmd', required=True)
    for n in ('dry-run', 'run'):
        p = sub.add_parser(n)
        p.add_argument('--plan', required=True)
        p.add_argument('--approval', required=True, help='<store>/approved/<CAMPAIGN-APPROVAL>.json (0444, human)')
        p.add_argument('--dir', required=True, help='campaign directory (CAMPAIGN.json, SUMMARY.json, STOP, episodes/)')
    for n in ('status', 'stop'):
        sub.add_parser(n).add_argument('--dir', required=True)
    pr = sub.add_parser('prepare', help='offline: catalogue F01-F09 + compounds, seeds, plan and an UNFILLED approval draft')
    pr.add_argument('--base', required=True, help='JSON: campaign_id, store, environment, profile, policy, release, kubectl, '
                                                  'prometheus_url[, prometheus_portforward]')
    pr.add_argument('--inputs', help='directory of <key>/{spec,targets,authorization,world}.json operator inputs')
    pr.add_argument('--out', required=True, help='a NEW directory')
    a = ap.parse_args(argv)
    if a.cmd == 'prepare':
        try:
            r = prepare(common.read_json(a.base), a.inputs, a.out)
        except CampaignRefused as e:
            print('REFUSED: %s' % e, file=sys.stderr)
            return 3
        print(json.dumps(r, indent=1, sort_keys=True))
        return 0
    if a.cmd == 'stop':
        os.makedirs(a.dir, exist_ok=True)
        open(os.path.join(a.dir, 'STOP'), 'a').close()
        print('STOP written: %s (checked before every episode; the running episode receives one SIGINT)' % os.path.join(a.dir, 'STOP'))
        return 0
    if a.cmd == 'status':
        st = common.read_json(os.path.join(a.dir, 'CAMPAIGN.json'))
        print(json.dumps(summary(st), indent=1, sort_keys=True))
        return 0
    try:
        c = Campaign(a.plan, a.approval, a.dir)
        if a.cmd == 'dry-run':
            r = c.dry_run()
            print(json.dumps(r, indent=1, sort_keys=True))
            return 0 if r['would_run'] and not r['approval_problems'] else 3
        st = c.run()
        print(json.dumps(summary(st), indent=1, sort_keys=True))
        return 0 if st['status'] == 'COMPLETE' else 4
    except CampaignRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
