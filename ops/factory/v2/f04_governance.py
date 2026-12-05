"""F04-BOUNDED-LOCK governance: the lift is scoped and single-use (docs/factory-v2/reviews/LIFT-F04-DRAFT-REVIEW.md MAJOR-1).

Before this module, family_inputs.f04_activation accepted any decision that carried the header, the rule sha256,
`LOCK_TIMEOUT_MS = 400` and the edge-policy id as whole tokens. Any release, any cluster, "UNLIMITED" episodes, other lock
parameters or even "I do NOT adopt" activated F04, and an adopted lift stayed usable for every later authorization. This
module adds four fail-closed checks. It changes no rule, guard, ceiling or release binary, and it does not change the rule
module whose bytes the lift binds.

1. Decision semantics (decision_problems). The decision a lift binds must be EXACTLY the text that
   ops/factory/v2/operator/30-f04-decide-and-draft.sh writes (TEMPLATE, byte for byte: strict UTF-8, no newline
   translation, ASCII digits; review 2 MINOR-1). Only the operator name, which must
   be one the executor accepts, and the UTC timestamp vary. Every other field is fixed:
   - the rule sha256 and LOCK_TIMEOUT_MS of rules/f04_bounded_lock.py, and its edge policy;
   - the INSTALLED release (the short revision and the sha256 of releases/CANDIDATE.json);
   - the cluster: kind-odys-factory, or an ODYS-owned local cluster (kind-odys-local[-<suffix>]) named with its
     kube-system UID; ONE E2 episode, lock_rows 1, hold <= 240 s and one attempt;
   - the package sha256, which must equal the dossier sha256 the lift binds.
   Any other text refuses: a forged, contradictory or edited decision, another release or another cluster.
2. Authority binding (authority_problems). The installed release must have an unexpired human FACTORY_LAB authorization
   of exactly that candidate for kind-odys-factory, and the newest human APPROVE_LAB_INFRA scope must be unexpired for
   kind-odys-factory; both must be the decision operator's own records (review 2 MINOR-2). At the GO (go_problems) the
   authorization must also pass release_proof.lab_authorization_problems for
   the live environment (cluster UID), and the environment must be kind-odys-factory.
   For a decision that names an ODYS-owned local cluster, its context and kube-system UID take the place of
   kind-odys-factory: the human FACTORY_LAB authorization must be for that context AND that UID (what `release
   lab-authorize` binds), no human lab scope is asked for (that cluster has none: factory_cli.local_lab_context verifies it
   by its recorded UID), and the GO must be on the live cluster of that context and UID (go_problems). lab_problems binds
   the lab that local_lab_context verified to the decision; today only `odys local` (local_env) asks it before it offers
   F04: binding the Factory's own plan step to it is a change to the protected factory_cli.plan_episode, proposed and not
   applied. The decision alone names the cluster: no scope can re-target it.
3. Single use (record_use, consumed_problems). At the real launch boundary, factory_episode._authorize_locked, under the
   store-wide seed lock and BEFORE the seed is consumed and the runner GO file exists, one write-once 0444 use record
   <store>/lift-uses/F04-BOUNDED-LOCK.<lift sha256>.json is created with O_EXCL. Once any use record names this lift
   record or this decision, the lift no longer activates. F04 is refused everywhere (readiness, planner, family_inputs,
   admission, GO) with no manual deletion. An attempt counts as soon as its use record exists, whatever happens afterwards:
   seed consumption fails, the GO file cannot be written, the process crashes, or the episode fails. An unreadable use
   directory or record refuses.
4. Prepared inputs (launch_problems). At the GO, the staged RUNNER.json (re-hashed), the guard-first startup barrier's
   config/BARRIER.json (re-hashed against RUNNER.json and the plan's pin; F04 never runs unguarded) and the staged
   targets.json (re-hashed against the plan's pin) must be exactly the bounded lane:
   - one single-step F04 spec, `arena-gate factory-run E2 <episode> <seed> F-PG-LOCK-CONTENTION` for this spec's episode
     and seed, and the approval env equal to the decision's operator;
   - params exactly {hold_ms: HOLD_MS (<= 240000), lock_rows: 1};
   - world overrides of OVERRIDES_SCHEMA with a lock_timeout of exactly LOCK_TIMEOUT_MS on every listed datastore;
   - the bounded-lock edge policy (retry_count 0, 0 < timeout_ms <= MAX_EDGE_POLICY_TIMEOUT_MS);
   - the world seed and generator revision equal to the spec seed and the installed release.

Any exception is a refusal (fail closed). Nothing here writes outside <store>/lift-uses/.
"""
import calendar
import glob
import hashlib
import json
import os
import re
import time

from . import common
from .rules import f04_bounded_lock as F4, lift

CLUSTER_CONTEXT = 'kind-odys-factory'
SCENARIO = 'E2'
MAX_HOLD_MS = 240000
USES_DIR = 'lift-uses'
USE_SCHEMA = common.schema('f04-lift-use')
OPERATOR_RE = re.compile(r'^[a-z][a-z0-9._-]{0,63}$')   # = family_inputs.OPERATOR_RE (fault.NewOperatorOptIn)
# ops/factory/v2/operator/30-f04-decide-and-draft.sh TEMPLATE, byte for byte (the text the operator signs)
TEMPLATE = ('F04-BOUNDED-LOCK DECISION (operator: {who}, {utc})\n'
            'I adopt rule F04-BOUNDED-LOCK, module sha256 {rule}, with\n'
            'LOCK_TIMEOUT_MS = {lt} and the edge policy {edge}, on release {rel} (candidate\n'
            '{cand}), for ONE F04 E2 episode on {cluster}: lock_rows 1,\n'
            'hold <= 240 s, one attempt on a fresh seed, STOP and the guard as today, cleanup verified. Package sha256\n'
            '{pkg}.\n')
_WHO, _UTC = 'QQF04WHOQQ', 'QQF04UTCQQ'
_CLUSTER_RE = re.compile(r'for ONE F04 E2 episode on (\S+?)(?: \(kube-system uid ([^)\s]*)\))?: lock_rows 1,')
UID_RE = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')   # a Kubernetes object UID


def local_context(ctx):
    """True only for the kube context of an ODYS-owned local cluster: kind-<name>, name as local_env.NAME_RE."""
    from . import local_env   # lazy: the one definition of a local cluster name
    return isinstance(ctx, str) and ctx.startswith('kind-') and bool(local_env.NAME_RE.match(ctx[len('kind-'):]))


def cluster_token(ctx, uid=None):
    """How the decision names its cluster: kind-odys-factory as before (byte-identical), a local cluster with its UID."""
    return ctx if uid is None else '%s (kube-system uid %s)' % (ctx, uid)


def decision_cluster(text):
    """(context, uid or None) that the decision text names, or (None, None)."""
    m = _CLUSTER_RE.search(text) if isinstance(text, str) else None
    return (m.group(1), m.group(2)) if m else (None, None)


def bound_context(store_root):
    """(context, uid) of the cluster the adopted lift's decision names, only while that lift itself verifies
    (family_inputs.f04_lift_activation); else (kind-odys-factory, None): without a verifying lift only the catalog F04 route
    can activate F04, and it binds the human-scoped lab, never the cluster of a used, expired or altered lift."""
    from . import family_inputs as fi
    approved = os.path.join(store_root, 'approved')
    lp = lift.path_for(approved, F4.LIFT_ID)
    if not os.path.lexists(lp) or fi.f04_lift_activation(approved)[1]:
        return CLUSTER_CONTEXT, None
    ctx, uid = decision_cluster(read_decision(common.read_json(lp)['decision']['path']))
    return (ctx, uid) if ctx else (CLUSTER_CONTEXT, None)


def lab_problems(store_root, lab):
    """[] when the lab this invocation verified is the cluster the verified F04 lift's decision names: kind-odys-factory
    under its human lab scope (factory_cli.lab_context), or the ODYS-owned local cluster that factory_cli.local_lab_context
    verified (profile LOCAL) with the decision's kube-system UID. Else the reasons (fail closed)."""
    from . import family_inputs as fi
    lab = lab or {}
    try:
        op, why = fi.f04_activation(os.path.join(store_root, 'approved'))
        if why:
            return why
        ctx, uid = bound_context(store_root)
    except Exception as e:   # noqa: BLE001
        return ['the F04 decision cluster could not be read: %s: %s (fail closed)' % (type(e).__name__, e)]
    why = []
    if lab.get('context') != ctx:
        why.append('the F04 decision is for %s, this lab is %s' % (ctx, lab.get('context')))
    if local_context(ctx):
        v = lab.get('lab_verify') or {}
        if lab.get('profile') != 'LOCAL':
            why.append('the F04 decision for %s binds the ODYS-owned local cluster, and this lab was not admitted as it' % ctx)
        elif v.get('status') != 'VERIFIED' or v.get('uid') != uid:
            why.append('the F04 decision binds %s with kube-system uid %s; the verified lab is %s with uid %s' % (
                ctx, uid, v.get('status'), v.get('uid')))
    elif lab.get('profile') == 'LOCAL':
        why.append('the F04 decision for %s binds a human-scoped lab, and this lab is the local cluster' % ctx)
    return why


def _sha_file(path):
    with open(path, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def _epoch(iso):
    return calendar.timegm(time.strptime(iso, '%Y-%m-%dT%H:%M:%SZ'))


def installed_release(store_root):
    """(candidate dict, sha256 of releases/CANDIDATE.json); raises if unreadable."""
    path = os.path.join(store_root, 'releases', 'CANDIDATE.json')
    with open(path, 'rb') as f:
        raw = f.read()
    return json.loads(raw), hashlib.sha256(raw).hexdigest()


def decision_text(who, utc, cand, cand_sha, dossier_sha, ctx=CLUSTER_CONTEXT, uid=None):
    """The exact decision text for these values (what script 30 writes for kind-odys-factory, byte for byte)."""
    return TEMPLATE.format(who=who, utc=utc, rule=F4.RULE_SHA256, lt=F4.LOCK_TIMEOUT_MS, edge=F4.EDGE_POLICY_RULE,
                           rel=str((cand.get('source') or {}).get('revision') or '')[:7], cand=cand_sha,
                           cluster=cluster_token(ctx, uid), pkg=dossier_sha)


def read_decision(path):
    """The decision file's exact text: strict UTF-8, NO newline translation (a CR or CRLF never matches the template)."""
    with open(path, 'rb') as f:
        return f.read().decode('utf-8', errors='strict')


def decision_problems(text, cand, cand_sha, dossier_sha, ctx=CLUSTER_CONTEXT, uid=None):
    """(operator, problems): problems == [] only when text IS the script-30 decision for the installed release and the
    lift's dossier, for the cluster ctx (kind-odys-factory, or an ODYS-owned local cluster with its kube-system uid), signed
    by an operator name the executor accepts, with a well-formed UTC timestamp."""
    if ctx == CLUSTER_CONTEXT:
        if uid is not None:
            return None, ['the decision for %s names a cluster uid: the factory lab is bound by its lab scope' % ctx]
    elif not local_context(ctx):
        return None, ['the decision names the cluster %r: an F04 lift binds only %s or an ODYS-owned local cluster '
                      '(kind-odys-local[-<suffix>])' % (ctx, CLUSTER_CONTEXT)]
    elif not (isinstance(uid, str) and UID_RE.match(uid)):
        return None, ['the decision for the local cluster %s names no kube-system uid: it binds one cluster, not a name' % ctx]
    rev = str((cand.get('source') or {}).get('revision') or '')
    if not re.match(r'^[0-9a-f]{40}$', rev) or not re.match(r'^[0-9a-f]{64}$', str(cand_sha)):
        return None, ['the installed release has no readable source revision / candidate sha256']
    rx = re.escape(decision_text(_WHO, _UTC, cand, cand_sha, dossier_sha, ctx, uid))
    rx = rx.replace(_WHO, r'([a-z][a-z0-9._-]{0,63})').replace(_UTC, r'([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)')
    m = re.fullmatch(rx, text if isinstance(text, str) else '', flags=re.ASCII)
    if not m:
        return None, ['the decision is not exactly the F04-BOUNDED-LOCK decision text for the installed release %s (candidate '
                      '%s) and package %s (ops/factory/v2/operator/30-f04-decide-and-draft.sh): any other wording, release, '
                      'cluster, scope or parameter refuses' % (rev[:7], str(cand_sha)[:12], str(dossier_sha)[:12])]
    try:
        _epoch(m.group(2))
    except (ValueError, OverflowError):
        return None, ['the decision timestamp %r is not a UTC time' % m.group(2)]
    return m.group(1), []


def _release_records(store_root, cand):
    rid = cand.get('release_id')
    if not (isinstance(rid, str) and re.match(r'^[A-Za-z0-9._-]+$', rid)):
        return []
    return sorted(glob.glob(os.path.join(store_root, 'approved', 'LAB-RELEASE-%s-*.json' % rid)))


def authority_problems(store_root, cand, cand_sha, now, environment=None, operator=None, context=CLUSTER_CONTEXT, uid=None):
    """Reasons the installed release and the lab scope do not bind this F04 lift to the decision's cluster now
    (kind-odys-factory, or an ODYS-owned local context with its kube-system uid). With an environment (at the GO): the
    release authorization must also fully verify for that live cluster. With an operator (the decision's): the release
    authorization and the lab scope must be that same human operator's. A local cluster has no human lab scope: the
    authorization of its context AND uid is the human binding."""
    from . import release_proof as rp   # lazy: release_proof is heavy and only needed here
    why, ok = [], False
    for p in _release_records(store_root, cand):
        try:
            rec = common.read_json(p)
            if (rec.get('cluster') or {}).get('context') != context or rec.get('operator_is_human') is not True:
                continue
            if context != CLUSTER_CONTEXT and (uid is None or (rec.get('cluster') or {}).get('kube_system_uid') != uid):
                continue
            if rec.get('decision') != rp.LAB_DECISION or rec.get('assurance_profile') != rp.ASSURANCE_FACTORY_LAB:
                continue
            if (rec.get('release') or {}).get('candidate_sha256') != cand_sha or now >= _epoch(rec.get('expires_at') or ''):
                continue
            if operator is not None and rec.get('operator') != operator:
                continue
            if environment is not None:
                if rp.lab_authorization_problems(rec, cand, cand_sha, environment, now):
                    continue
                if (environment.get('cluster') or {}).get('uid') != (rec.get('cluster') or {}).get('kube_system_uid'):
                    continue
            ok = True
        except (OSError, ValueError, TypeError, AttributeError):
            continue
    if not ok:
        why.append('no unexpired human FACTORY_LAB authorization of the installed release %s (candidate %s) for %s%s%s' % (
            cand.get('release_id'), str(cand_sha)[:12], cluster_token(context, uid),
            ' and this live cluster' if environment is not None else '',
            ' by the decision operator %s' % operator if operator is not None else ''))
    if context != CLUSTER_CONTEXT:
        if environment is not None and (environment.get('context'), (environment.get('cluster') or {}).get('uid')) != (context, uid):
            why.append('the live environment is %r (uid %r), not %s' % (environment.get('context'),
                                                                     (environment.get('cluster') or {}).get('uid'), cluster_token(context, uid)))
        return why
    scopes = sorted(glob.glob(os.path.join(store_root, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime)
    scope = None
    for p in reversed(scopes):   # the scope factory_cli.lab_context uses
        try:
            s = common.read_json(p)
        except (OSError, ValueError):
            continue
        if s.get('decision') == 'APPROVE_LAB_INFRA' and s.get('operator_is_human') is True:
            scope = s
            break
    try:
        if scope is None:
            why.append('no human APPROVE_LAB_INFRA lab scope')
        elif (scope.get('cluster') or {}).get('context') != CLUSTER_CONTEXT or now >= _epoch(scope.get('expires_at') or ''):
            why.append('the current lab scope is not an unexpired scope of %s' % CLUSTER_CONTEXT)
        elif operator is not None and scope.get('operator') != operator:
            why.append('the current lab scope was adopted by %r, not the decision operator %r' % (scope.get('operator'), operator))
    except (ValueError, OverflowError, TypeError):
        why.append('the current lab scope has no readable expires_at')
    if environment is not None and environment.get('context') != CLUSTER_CONTEXT:
        why.append('the live environment is %r, not %s' % (environment.get('context'), CLUSTER_CONTEXT))
    return why


def uses_dir(store_root):
    return os.path.join(store_root, USES_DIR)


def use_path(store_root, lift_sha):
    return os.path.join(uses_dir(store_root), '%s.%s.json' % (F4.LIFT_ID, lift_sha))


def own_use_problem(store_root, path, u, lift_sha, own_run):
    """None when the use record at `path` (parsed `u`) is the use made by the run in `own_run` itself: the same lift record,
    run directory and episode, the plan it hashed is that run's PLAN.json now, and that run's OPERATOR-GO.json names this exact
    use record (path and sha256) and the same plan. Else the reason (fail closed). Lifecycle-only (after the runner GO)."""
    try:
        rd = os.path.realpath(own_run)
        if u.get('lift_sha256') != lift_sha or os.path.realpath(str(u.get('run_dir') or '')) != rd:
            return 'the use record is not this run\'s use of this lift'
        plan = common.read_json(os.path.join(rd, 'PLAN.json'))
        psha = _sha_file(os.path.join(rd, 'PLAN.json'))
        if u.get('plan_sha256') != psha or u.get('episode_id') != (plan.get('expected_episode') or {}).get('episode_id'):
            return 'the use record binds another plan or episode than this run'
        go = common.read_json(os.path.join(rd, 'OPERATOR-GO.json'))
        gu = go.get('f04_lift_use') or {}
        if os.path.realpath(str(gu.get('path') or '')) != os.path.realpath(path) or gu.get('sha256') != _sha_file(path) \
                or go.get('plan_sha256') != psha:
            return 'this run\'s runner GO does not bind this use record (path, sha256 and plan)'
        return None
    except (OSError, ValueError, AttributeError, TypeError) as e:
        return 'the own-use binding could not be verified: %s: %s' % (type(e).__name__, e)


def consumed_problems(store_root, lift_sha, decision_sha, own_run=None):
    """Reasons the lift is used up: a use record names this lift record or this decision. Unreadable state refuses.
    own_run (lifecycle only, after the runner GO): the ONE use record that is this run's own GO-bound use is not a reason;
    any other record, a second record, or a record that does not bind this run exactly still refuses."""
    d = uses_dir(store_root)
    if not os.path.lexists(d):
        return []
    why, own = [], 0
    try:
        names = sorted(os.listdir(d))
    except OSError as e:
        return ['the lift use directory %s is unreadable (%s): fail closed' % (d, e)]
    for n in names:
        if not n.startswith(F4.LIFT_ID + '.'):
            continue
        try:
            u = common.read_json(os.path.join(d, n))
            if u.get('lift_sha256') == lift_sha or u.get('decision_sha256') == decision_sha:
                if own_run and own == 0 and own_use_problem(store_root, os.path.join(d, n), u, lift_sha, own_run) is None:
                    own += 1   # this run's own use (the lifecycle re-check after its GO)
                    continue
                why.append('the F04-BOUNDED-LOCK lift is CONSUMED: its one launch was used by episode %s (run %s) at %s; a '
                           'further F04 episode needs a new operator decision, review and lift' % (
                               u.get('episode_id'), u.get('run_dir'), u.get('used_at')))
        except (OSError, ValueError, AttributeError) as e:
            why.append('the lift use record %s is unreadable (%s): fail closed' % (n, e))
    return why


def static_problems(approved_root, rec, now=None, own_run=None):
    """(operator, problems) for an adopted, lift.verify-ed record: decision semantics, release and scope binding, use.
    own_run: see consumed_problems (the lifecycle re-check of the run that consumed the lift)."""
    now = time.time() if now is None else now
    store_root = os.path.dirname(os.path.abspath(approved_root))
    cand, cand_sha = installed_release(store_root)
    text = read_decision(rec['decision']['path'])
    ctx, uid = decision_cluster(text)
    ctx = ctx or CLUSTER_CONTEXT                 # the ONE cluster, named by the signed decision itself (never by a scope)
    op, why = decision_problems(text, cand, cand_sha, rec['dossier']['sha256'], ctx, uid)
    why = why + authority_problems(store_root, cand, cand_sha, now, operator=op, context=ctx, uid=uid)
    why += consumed_problems(store_root, _sha_file(lift.path_for(approved_root, F4.LIFT_ID)), rec['decision']['sha256'], own_run=own_run)
    return (None, why) if why else (op, [])


def is_f04(spec, run_dir=None):
    """True when this GO concerns F04 in any way: a step of family F04, or a staged invocation / env that names it."""
    if any(isinstance(s, dict) and s.get('family') == 'F04' for s in (spec or {}).get('steps') or []):
        return True
    if run_dir:
        try:
            rc = common.read_json(os.path.join(run_dir, 'config', 'RUNNER.json'))
            from . import family_inputs as fi
            argv = list(rc.get('experiment_argv') or [])
            bp = os.path.join(run_dir, 'config', 'BARRIER.json')
            if os.path.lexists(bp):
                argv += list(common.read_json(bp).get('experiment_argv') or [])
            if F4.ACTUATOR in argv or (rc.get('experiment_env') or {}).get(fi.F04_APPROVAL_ENV):
                return True
        except (OSError, ValueError, AttributeError):
            return True   # unreadable: treat as F04 so its checks (which refuse) apply
    return False


def guarded_argv(run_dir, rc, plan=None):
    """(executor argv, problems) of a GUARDED plan: RUNNER.json starts tools/startup_barrier.py with config/BARRIER.json and
    its sha256 (launch_prep.prepare guarded=True); BARRIER.json must re-hash to that sha256 (and to the plan's staged pin when a
    plan is given) and carries the executor argv. F04 runs only behind the guard-first barrier."""
    ra = list(rc.get('experiment_argv') or [])
    bp = os.path.join(run_dir, 'config', 'BARRIER.json')
    if not (len(ra) == 6 and ra[1:3] == ['-I', '-B'] and os.path.basename(str(ra[3])) == 'startup_barrier.py'
            and os.path.realpath(str(ra[4])) == os.path.realpath(bp)):
        return None, ['the plan does not start the executor through the guard-first startup barrier (config/BARRIER.json)']
    bsha = _sha_file(bp)
    pin = ((plan or {}).get('staged') or {}).get('config/BARRIER.json', {}).get('sha256') if plan is not None else bsha
    if ra[5] != bsha or pin != bsha:
        return None, ['config/BARRIER.json does not re-hash to the sha256 RUNNER.json and the plan bind']
    return list(common.read_json(bp).get('experiment_argv') or []), []


def launch_problems(plan_path, spec, operator, cand):
    """Reasons the prepared inputs are not exactly the bounded F04 E2 lane for this spec (read from the staged, re-hashed
    RUNNER.json and targets.json)."""
    from . import family_inputs as fi
    why = []
    steps = (spec or {}).get('steps') or []
    if len(steps) != 1 or not isinstance(steps[0], dict) or steps[0].get('family') != 'F04' or spec.get('executor_scenario') is not None:
        why.append('F04 runs only as a one-step F04 spec (no compound, no executor scenario token)')
    plan = common.read_json(plan_path)
    run_dir = os.path.dirname(os.path.abspath(plan_path))
    rc_path = os.path.join(run_dir, 'config', 'RUNNER.json')
    if _sha_file(rc_path) != plan.get('runner_config_sha256'):
        return why + ['the staged RUNNER.json is not the one the plan hashed']
    rc = common.read_json(rc_path)
    argv, why_b = guarded_argv(run_dir, rc, plan)
    if why_b:
        return why + why_b
    env = rc.get('experiment_env') or {}
    exp = plan.get('expected_episode') or {}
    if not (len(argv) == 6 and os.path.basename(argv[0]) == 'arena-gate' and argv[1] == 'factory-run' and argv[2] == SCENARIO
            and argv[3] == exp.get('episode_id') and argv[4] == str(spec.get('seed')) and argv[5:] == [F4.ACTUATOR]):
        why.append('the staged invocation %r is not `arena-gate factory-run E2 <episode> <seed> %s` for this spec' % (argv[1:], F4.ACTUATOR))
    if env.get(fi.F04_APPROVAL_ENV) != operator or not OPERATOR_RE.match(str(operator)):
        why.append('the staged %s is %r, not the decision operator %r' % (fi.F04_APPROVAL_ENV, env.get(fi.F04_APPROVAL_ENV), operator))
    if env.get(fi.F04_PG_ROUTE_ENV) != fi.F04_PG_ROUTE:
        why.append('the staged %s is %r, not %r: the empty route dials the datastore ClusterIP from the host and cannot reach the '
                   'episode PostgreSQL (F04-LIVE-2026-11-13-R2-INVALID)' % (fi.F04_PG_ROUTE_ENV, env.get(fi.F04_PG_ROUTE_ENV), fi.F04_PG_ROUTE))
    tp = env.get('ARENA_QUALIFY_TARGETS') or ''
    rel = os.path.relpath(os.path.realpath(tp), os.path.realpath(run_dir)) if tp else ''
    pin = ((plan.get('staged') or {}).get(rel) or {}).get('sha256')
    if not tp or rel.startswith('..') or not pin or _sha_file(tp) != pin:
        return why + ['the staged targets.json %r is not a pinned file of this plan' % tp]
    t = common.read_json(tp)
    faults = ((t.get('episode') or {}).get('faults')) or {}
    if sorted(faults) != [F4.ACTUATOR]:
        why.append('the targets name faults %r, not exactly %s' % (sorted(faults), F4.ACTUATOR))
    prm = (faults.get(F4.ACTUATOR) or {}).get('params')
    if prm != {'hold_ms': F4.HOLD_MS, 'lock_rows': F4.LOCK_ROWS} or not (0 < F4.HOLD_MS <= MAX_HOLD_MS) or F4.LOCK_ROWS != 1:
        why.append('the F04 params %r are not exactly {hold_ms: %d (<= %d), lock_rows: 1}' % (prm, F4.HOLD_MS, MAX_HOLD_MS))
    world = (t.get('episode') or {}).get('world') or {}
    wo = world.get('world_overrides') or {}
    lts = wo.get('lock_timeouts')
    if wo.get('schema') != F4.OVERRIDES_SCHEMA or not isinstance(lts, list) or not lts or any(
            not isinstance(x, dict) or not x.get('datastore') or x.get('lock_timeout_ms') != F4.LOCK_TIMEOUT_MS for x in lts):
        why.append('the world overrides do not set lock_timeout_ms = %d on every listed datastore' % F4.LOCK_TIMEOUT_MS)
    ep_ = wo.get('edge_policies')
    if ep_ is not None:
        edges = ep_.get('edges') if isinstance(ep_, dict) else None
        if not isinstance(ep_, dict) or ep_.get('rule') != F4.EDGE_POLICY_RULE or not isinstance(edges, list) or any(
                not isinstance(e, dict) or e.get('retry_count') != F4.EDGE_POLICY_RETRIES or not isinstance(e.get('timeout_ms'), int)
                or isinstance(e.get('timeout_ms'), bool) or not 0 < e['timeout_ms'] <= F4.MAX_EDGE_POLICY_TIMEOUT_MS for e in edges):
            why.append('the world edge policy is not %s (retry_count %d, 0 < timeout_ms <= %d)' % (
                F4.EDGE_POLICY_RULE, F4.EDGE_POLICY_RETRIES, F4.MAX_EDGE_POLICY_TIMEOUT_MS))
    if world.get('seed') != spec.get('seed') or world.get('generator_sha') != (cand.get('source') or {}).get('revision'):
        why.append('the staged world is not this spec seed on the installed release')
    return why


def go_problems(store_root, plan_path, spec, environment, now=None):
    """Every reason the runner GO of an F04 episode must not be written (caller holds the seed lock)."""
    from . import family_inputs as fi
    now = time.time() if now is None else now
    try:
        approved = os.path.join(store_root, 'approved')
        op, why = fi.f04_activation(approved)   # verified lift + static_problems (decision, authority, not consumed)
        if why:
            return ['F04 GO refused: %s' % w for w in why]
        cand, cand_sha = installed_release(store_root)
        ctx, uid = bound_context(store_root)
        why = authority_problems(store_root, cand, cand_sha, now, environment=environment, operator=op, context=ctx, uid=uid)
        why += launch_problems(plan_path, spec, op, cand)
        return ['F04 GO refused: %s' % w for w in why]
    except Exception as e:   # noqa: BLE001 - an unverifiable F04 GO is refused
        return ['F04 GO refused: the F04 launch checks could not be completed: %s: %s (fail closed)' % (type(e).__name__, e)]


def record_use(store_root, plan_path, spec, now=None):
    """The ONE use of the adopted lift, write-once (O_EXCL, fsync, 0444), before seed consumption and the GO file. Raises
    OSError / ValueError when it cannot be recorded (the caller refuses the GO)."""
    now = time.time() if now is None else now
    approved = os.path.join(store_root, 'approved')
    lp = lift.path_for(approved, F4.LIFT_ID)
    lift_sha = _sha_file(lp)
    rec_ = common.read_json(lp)
    plan = common.read_json(plan_path)
    d = uses_dir(store_root)
    os.makedirs(d, mode=0o700, exist_ok=True)
    path = use_path(store_root, lift_sha)
    doc = {'schema': USE_SCHEMA, 'lift_id': F4.LIFT_ID, 'lift_sha256': lift_sha, 'decision_sha256': rec_['decision']['sha256'],
           'episode_id': (plan.get('expected_episode') or {}).get('episode_id'), 'seed': spec.get('seed'),
           'run_dir': os.path.dirname(os.path.abspath(plan_path)), 'plan_sha256': _sha_file(plan_path),
           'used_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(now)),
           'note': 'written at the runner GO boundary before seed consumption and the GO file: this lift has had its one launch, '
                   'whatever the episode outcome'}
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
    with os.fdopen(fd, 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
        f.flush()
        os.fsync(f.fileno())
    dfd = os.open(d, os.O_RDONLY)
    try:
        os.fsync(dfd)
    finally:
        os.close(dfd)
    return {'path': path, 'sha256': _sha_file(path)}
