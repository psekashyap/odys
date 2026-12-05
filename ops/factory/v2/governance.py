"""ODYS governed remediation: odys.decision.v2 -> governance verdict (ALLOWED | REFUSED) -> connector. OBSERVE/SHADOW by default;
AUTO_RECOVER only through the C0 governed handoff below (a verified live authority bound to the decision, never a mode string).

Governance EXTENDS the connector (connector/engine.py, connector/policy.py); it does not replace it. It is the stateful layer that
odys.decision.v2 needs before a decision becomes a brain-request.v1:
  CONTRACT_VALID      the decision (and its trace, when given) passes contracts/odys_contracts.py, seal included;
  MODE_ALLOWED        decision mode OBSERVE or SHADOW and not above the operator's governance mode. A decision or config mode
                      AUTO_RECOVER is always refused (C0_REFUSAL): a mode string never authorizes live execution;
  DECISION_TTL        now - decided_at <= decision_ttl_s, and decided_at not beyond the clock skew (expiry);
  TARGET_RESOLVABLE   the selected action maps onto a valid brain-request.v1 (connector schemas.validate_request);
  ACTION_DEDUP        no ALLOWED action with the same incident, action kind and target within dedup_window_s;
  TOKEN_BUCKET_<kind> one token per action kind, refilled deterministically (integer tokens per interval) from the injected clock;
  TOKEN_BUCKET_GLOBAL one token from the global bucket;
  BLAST_RADIUS        declared services/pods (>= 1 service for any non-escalate action) plus the window's ALLOWED usage
                      within max_services / max_pods;
  COOLDOWN            no ALLOWED action on the same target within cooldown_s;
  APPROVAL_REQUIRED   rollback / load_shed (connector policy.APPROVAL_FLOOR, never weakened) need a human approval record that
                      the connector's own policy.verify_approval accepts (unexpired, bound to this decision), used at most once.
Revision-2 decisions (odys.decision.v2 with expires_at / sequence / candidate_actions[].idempotency_key) add, only when present:
  DECISION_EXPIRES_AT now <= the decision's own expires_at (TTL), in addition to decision_ttl_s;
  SEQUENCE_VALID      (govern_sequences) the decision's sequence passes contracts sequence_rules + sequence_problems;
  SERVICE_BUDGET      (config service_budget, set in SEQUENCE_CONFIG) at most max_actions ALLOWED non-escalate actions per
                      service within window_s;
  idempotency         an action whose idempotency_key (= contracts.action_key(incident, kind, target)) was already ALLOWED within
                      dedup_window_s is disposition DUPLICATE_OF_ALLOWED: one action, not N. It is recorded (result ALLOWED,
                      duplicate_of = the first verdict) but consumes no token, budget or cooldown and is never submitted again.
                      A key that was REFUSED is re-evaluated in full at every reassessment (REPEAT_OF_REFUSED while it stays
                      refused); an approval-required key without an approval opens ONE approval_request, later reassessments
                      reference it (new false). The connector idempotency_key is derived from the action key (stable identity).
Every rule is evaluated; a REFUSED verdict lists every failed rule with the values that triggered it. State (tokens, budgets,
cooldowns, dedup, used approvals) changes only on ALLOWED. A decision with no selected action has nothing to govern: it is
ALLOWED with action null and never submitted.

State: GOVERNANCE-LEDGER.jsonl, hash-chained (connector engine.AuditLog: seq, prev, sha256), rebuilt and verified on open, under an
exclusive non-blocking flock on GOVERNANCE.lock (single writer). The clock is injected; nothing here reads the wall clock.

Submission: an ALLOWED decision with an action is replayed through the existing connector Engine in-process, with an operator
config whose mode is the effective OBSERVE/SHADOW mode and whose executor is DISABLED, and an executor factory that refuses and
counts. No executor is ever constructed; a non-zero count or any EXECUTION entry in the connector audit is a safety violation and
raises.

C0 governed handoff (live execution; the connector Engine is the ONLY executing writer). Off unless BOTH are given: a config
`live` block {connector_config_sha256, authorized_by} (the operator pins the exact bytes of their own connector config) AND a
ConnectorBinding to that connector (its state_dir, config, cluster view, executor factory, measurement hook, conflict probes).
  LIVE_AUTHORITY      evaluated only by a live-bound governor, only for a decision whose data_state is LIVE (SYNTHETIC/REPLAY:
                      NOT_APPLICABLE, they stay SHADOW) and whose effective mode is SHADOW (OBSERVE never executes). It passes only
                      if the connector config loads (operator-owned 0600/0400), is the pinned bytes, is AUTO_RECOVER with its
                      executor enabled, names the governance principal and pins a policy or grants, and the decision binds a
                      sealed LIVE investigation trace. Then effective_mode is AUTO_RECOVER and the verdict carries live_authority.
  submit              a live verdict is accepted only exactly as recorded in the ledger (stamp + ledger ref; no edited or
                      elevated verdict), the connector authority is re-verified (an operator who lowers the mode or disables the
                      executor stops it), and it goes ONCE to the operator Engine, whose flock excludes any other writer. The
                      Engine re-runs its policy or grant checks (namespace, rule, params, blast radius, rollout, budgets,
                      cooldowns, capacity, writer locks, in-episode arbitration, human approval) and TTL, dedupes by
                      idempotency_key across restarts and never retries an indeterminate execution. CONNECTOR_SUBMITTING,
                      CONNECTOR (with the request sha256, connector audit refs and execution receipt) or CONNECTOR_REFUSED entries
                      bind it to the verdict.
  record_outcome      a measurement from a real measurement source finalizes the execution through Engine.record_outcome; the
                      OUTCOME entry binds it to the verdict, the request and the execution receipt. Nothing here produces one.
A verified human approval_ref is carried in the request's authorization_context so the connector verifies it again.

  python3 -I -B ops/factory/v2/governance.py govern --state DIR --decision D.json [--trace T.json] [--clock EPOCH] [--approval REF]
  C0 live (operator only, never through `odys govern`; wall clock, no --clock): add --config C.json with the live block and
      --connector-state /abs/DIR --connector-config /abs/connector.json --live-dir <live.lane_root>/<episode-id>
"""
import argparse
import copy
import fcntl
import hashlib
import importlib.util
import json
import os
import re
import stat
import sys

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common  # noqa: E402
    from v2.connector import engine as eng, executor as ex, policy as pol, schemas  # noqa: E402
else:
    from . import common
    from .connector import engine as eng, executor as ex, policy as pol, schemas

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
VERDICT_SCHEMA = 'odys.governance.verdict.v1'
CONFIG_SCHEMA = 'odys.governance.config.v1'
SUBMIT_MODES = ('OBSERVE', 'SHADOW')     # the only modes governance ever submits; AUTO_RECOVER needs C0 (not implemented)
C0_REFUSAL = 'LIVE_EXECUTION_BLOCKED: AUTO_RECOVER needs C0, which is not implemented'
LIVE_MODE = 'AUTO_RECOVER'               # reachable only through a verified live authority (C0 governed handoff), never a mode string
NON_LIVE_EXECUTION = 'NEVER: C0 is not implemented; OBSERVE/SHADOW only'
LIVE_EXECUTION = ('GOVERNED_LIVE: submitted once to the operator connector Engine, which re-runs its own policy, conflict, approval, '
                  'budget, cooldown and TTL checks and executes only if every one passes')
LIVE_KEYS = ('connector_config_sha256', 'authorized_by', 'cluster_context', 'namespaces', 'max_evidence_age_s',
             'kubeconfig_sha256', 'lane_root')
LIVE_CLOSED = ('LIVE_EXECUTION_CLOSED: the real executor stays closed until live validation verifies the applied executor '
               'permissions on the cluster (doctor executor permissions); provenance, runtime inputs and actions are bound '
               'offline only')
# Live actions, in order of adoption: bounded restart first (where the adopted policy permits it) and the notification-only
# escalation (no cluster call). Protected rollback, scale and load shedding stay SHADOW on the live path for now.
LIVE_ACTIONS = ('restart', 'escalate')
BINDING = 'GOVERNANCE-BINDING.json'      # in the connector state: the one governance ledger that may submit to it
BINDING_SCHEMA = 'odys.governance.connector-binding.v1'
BRAINVIEW_SCHEMA = 'arena.brainview.v1'  # the sealed observation a decision binds (inputs.brainview_sha256)
# The one LIVE observation producer: the Arena live lane (arena/cmd/arena-gate/brain_live.go, ARENA_BRAIN_LIVE_DIR). Per episode
# <lane_root>/<episode-id>/ it writes each view once (O_EXCL, 0444) and appends one LIVE-INDEX.jsonl line {seq, window, file,
# sha256[, brain_5s {file, sha256}]}; apps/odys-demo/live_observer.py runs the Brain on exactly those views.
LANE_INDEX = 'LIVE-INDEX.jsonl'
LANE_VIEW_RE = re.compile(r'live-(\d{4})\.brainview(-5s)?\.json')
LANE_EPISODE_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}')
LANE_INSTANT_RE = re.compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ')
LANE_MAX_BYTES = 64 << 20
CONTEXT_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._:/@-]{0,252}')
LEDGER = 'GOVERNANCE-LEDGER.jsonl'
LOCK = 'GOVERNANCE.lock'
SHA_RE = re.compile(r'[0-9a-f]{64}')
TARGET_RE = re.compile(r'(?:(deployment|statefulset)/)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)')

# Demonstration defaults (rule P): each limit is a safety bound, not a tuned number. One rollback per 30 min and one approval-floor
# action per target per 10 min keep a mistaken Brain from flapping a workload; 3 services / 6 pods per hour bounds the blast radius
# to a small part of a small world; escalation is cheap (a record, no cluster call) and gets the widest bucket. Operators override.
DEFAULT_CONFIG = {
    'schema': CONFIG_SCHEMA, 'policy_id': 'odys-governance-demo', 'version': 1, 'mode': 'SHADOW',
    'principal': 'odys-brain', 'decision_ttl_s': 600, 'clock_skew_s': 60, 'dedup_window_s': 1800, 'request_ttl_s': 300,
    'namespace_template': 'arena-{episode_ref}',
    'token_buckets': {
        'global': {'capacity': 6, 'refill_tokens': 1, 'refill_interval_s': 600},
        'per_action': {'restart': {'capacity': 2, 'refill_tokens': 1, 'refill_interval_s': 900},
                       'scale': {'capacity': 2, 'refill_tokens': 1, 'refill_interval_s': 900},
                       'rollback': {'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 1800},
                       'load_shed': {'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 1800},
                       'escalate': {'capacity': 10, 'refill_tokens': 1, 'refill_interval_s': 60}}},
    'blast_radius': {'window_s': 3600, 'max_services': 3, 'max_pods': 6},
    'cooldown_s': 600,
    'approval': {'required': list(pol.APPROVAL_FLOOR), 'approvers': [], 'approvals_dir': None},
}
# Sequences (revision 2): the same limits plus a per-service budget. Two remediating actions per service per hour bounds what one
# incident's reassessments can ask for on one workload even when every action is new (rule P: a safety bound, not a tuned number).
SEQUENCE_CONFIG = dict(copy.deepcopy(DEFAULT_CONFIG), policy_id='odys-governance-seq-demo',
                       service_budget={'window_s': 3600, 'max_actions': 2})
DISPOSITIONS = ('NO_ACTION', 'ACTION_ALLOWED', 'ACTION_REFUSED', 'REPEAT_OF_REFUSED', 'DUPLICATE_OF_ALLOWED', 'REFUSED_UNGOVERNABLE')


class GovernanceRefused(RuntimeError):
    pass


def _contracts():
    spec = importlib.util.spec_from_file_location('odys_contracts', os.path.join(REPO, 'contracts', 'odys_contracts.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


oc = _contracts()


def _pint(d, k, lo=1, hi=10 ** 9):
    v = (d or {}).get(k)
    return isinstance(v, int) and not isinstance(v, bool) and lo <= v <= hi


def config_problems(c):
    """Every reason a governance config is unusable ([] = usable). AUTO_RECOVER is refused here first."""
    if not isinstance(c, dict) or c.get('schema') != CONFIG_SCHEMA:
        return ['config schema must be %s' % CONFIG_SCHEMA]
    p = []
    if c.get('mode') == 'AUTO_RECOVER':
        p.append('mode: ' + C0_REFUSAL)
    elif c.get('mode') not in SUBMIT_MODES:
        p.append('mode must be one of %s' % list(SUBMIT_MODES))
    if not schemas.REF_ID_RE.fullmatch(str(c.get('principal'))) or not schemas.REF_ID_RE.fullmatch(str(c.get('policy_id'))):
        p.append('principal and policy_id must be ids')
    for k, hi in (('decision_ttl_s', 86400), ('clock_skew_s', 3600), ('dedup_window_s', 7 * 86400), ('cooldown_s', 7 * 86400),
                  ('request_ttl_s', schemas.MAX_TTL_S), ('version', 10 ** 6)):
        if not _pint(c, k, 0 if k in ('clock_skew_s', 'cooldown_s') else 1, hi):
            p.append('%s must be an integer in range' % k)
    tb = c.get('token_buckets') or {}
    buckets = [('global', tb.get('global'))] + [(k, (tb.get('per_action') or {}).get(k)) for k in schemas.ACTIONS]
    for name, b in buckets:
        if not (_pint(b, 'capacity', 1, 1000) and _pint(b, 'refill_tokens', 1, 1000) and _pint(b, 'refill_interval_s', 1, 86400)):
            p.append('token_buckets.%s needs capacity, refill_tokens, refill_interval_s (positive integers)' % name)
    br = c.get('blast_radius') or {}
    if not (_pint(br, 'window_s', 60, 7 * 86400) and _pint(br, 'max_services', 1, 1000) and _pint(br, 'max_pods', 1, 10000)):
        p.append('blast_radius needs window_s, max_services, max_pods')
    ap = c.get('approval') or {}
    if not isinstance(ap.get('required'), list) or not set(pol.APPROVAL_FLOOR) <= set(ap['required']) \
            or not set(ap['required']) <= set(schemas.ACTIONS):
        p.append('approval.required must include the connector APPROVAL_FLOOR %s' % list(pol.APPROVAL_FLOOR))
    if not isinstance(ap.get('approvers'), list) or c.get('principal') in (ap.get('approvers') or []):
        p.append('approval.approvers must be a list disjoint from the Brain principal (a Brain cannot approve itself)')
    if ap.get('approvals_dir') is not None and not os.path.isabs(str(ap['approvals_dir'])):
        p.append('approval.approvals_dir must be absolute or null')
    if '{episode_ref}' not in str(c.get('namespace_template')):
        p.append('namespace_template must contain {episode_ref}')
    if 'live' in c:
        lv = c['live']
        ns = lv.get('namespaces') if isinstance(lv, dict) else None
        if not isinstance(lv, dict) or sorted(lv) != sorted(LIVE_KEYS) \
                or not SHA_RE.fullmatch(str(lv.get('connector_config_sha256'))) \
                or not SHA_RE.fullmatch(str(lv.get('kubeconfig_sha256'))) \
                or not schemas.REF_ID_RE.fullmatch(str(lv.get('authorized_by'))) \
                or not CONTEXT_RE.fullmatch(str(lv.get('cluster_context'))) \
                or not (isinstance(ns, list) and 1 <= len(ns) <= 100 and all(isinstance(x, str) and schemas.DNS_RE.fullmatch(x) for x in ns)) \
                or not _pint(lv, 'max_evidence_age_s', 1, 3600) \
                or not (isinstance(lv.get('lane_root'), str) and os.path.isabs(lv['lane_root'])
                        and os.path.normpath(lv['lane_root']) == lv['lane_root']):
            p.append('live must be exactly {connector_config_sha256: <sha256 of the operator connector config>, authorized_by: <id>, '
                     'cluster_context: <the kube context the connector executes in>, namespaces: [<authorized namespace>, ...], '
                     'max_evidence_age_s: <1..3600>, kubeconfig_sha256: <sha256 of the connector executor kubeconfig>, '
                     'lane_root: <the absolute Arena live-lane root, ARENA_BRAIN_LIVE_DIR>}')
    if 'shadow_policy' in c:
        sp = c['shadow_policy']
        if not (isinstance(sp, dict) and sorted(sp) == ['path', 'sha256'] and isinstance(sp['path'], str) and os.path.isabs(sp['path'])
                and SHA_RE.fullmatch(str(sp['sha256']))):
            p.append('shadow_policy must be exactly {path: <absolute path of the ADOPTED remediation policy>, sha256: <its content_sha256>}')
    if 'service_budget' in c and not (_pint(c['service_budget'], 'window_s', 60, 7 * 86400)
                                      and _pint(c['service_budget'], 'max_actions', 1, 1000)):
        p.append('service_budget needs window_s and max_actions (positive integers)')
    return p


def load_config(c=None):
    c = copy.deepcopy(DEFAULT_CONFIG if c is None else c)
    p = config_problems(c)
    if p:
        raise GovernanceRefused('governance config refused: %s' % '; '.join(p))
    return c


# ------------------------------------------------------------------------------------------------------------ helpers
def ts(s):
    return oc.ts_epoch(s)


def bucket_refill(state, cfg, now):
    """(tokens, last_ts) after deterministic integer refill: refill_tokens per whole refill_interval_s since last_ts. A clock that
    moved backwards refills nothing (fail closed)."""
    if state is None:
        return cfg['capacity'], now
    tokens, last = state['tokens'], state['last_ts']
    if now <= last:
        return tokens, last
    k = int((now - last) // cfg['refill_interval_s'])
    if k <= 0:
        return tokens, last
    tokens = min(cfg['capacity'], tokens + k * cfg['refill_tokens'])
    return tokens, (now if tokens == cfg['capacity'] else last + k * cfg['refill_interval_s'])


def selected_action(decision):
    if decision.get('outcome', {}).get('kind') != 'RECOMMEND':
        return None
    sid = decision['outcome'].get('selected_action_id')
    return next((a for a in decision.get('candidate_actions', []) if a.get('action_id') == sid), None)


def request_decision_id(decision):
    """The connector decision_id for an odys.decision.v2 (connector ID_RE: 8..128 chars of [A-Za-z0-9_.:-])."""
    s = re.sub(r'[^A-Za-z0-9_.:-]', '-', 'gov:' + str(decision.get('decision_id')))[:128]
    return s if len(s) >= 8 else s + '-' * (8 - len(s))


def target_service(target):
    m = TARGET_RE.fullmatch(str(target))
    return m.group(2) if m else None


def parse_target(target, episode_ref, template):
    m = TARGET_RE.fullmatch(str(target))
    if not m:
        return None
    return {'namespace': template.format(episode_ref=episode_ref), 'workload': {'kind': m.group(1) or 'deployment', 'name': m.group(2)}}


def observed_at(view, workload, kind='deployment'):
    """The latest instant a BrainView observes the `kind` workload `workload`, or None. A deployment is observed by its
    deployment or pod status or a Deployment event; a statefulset only by a StatefulSet event (the view's status lists name no
    StatefulSet, and a pod does not name its owner's kind). The view is namespace-free by construction (Brain-safe); the
    namespace is the operator's authorization."""
    k8s, out = view.get('kubernetes') or {}, []
    if kind == 'deployment':
        for name, at in (('deployments', 'observed_at'), ('pods', 'observed_at')):
            out += [x.get(at) for x in k8s.get(name) or [] if isinstance(x, dict) and workload and x.get('workload') == workload]
    obj = {'deployment': 'Deployment', 'statefulset': 'StatefulSet'}.get(kind)
    out += [x.get('at') for x in k8s.get('events') or [] if isinstance(x, dict) and workload and obj
            and x.get('object_kind') == obj and x.get('object_name') == workload]
    ok = []
    for x in out:
        try:
            ok.append((ts(x), x))
        except (TypeError, ValueError, AttributeError):
            continue
    return max(ok)[1] if ok else None


def file_sha256_nofollow(path, limit=1 << 20):
    """sha256 of the bytes of a regular, non-symlink file of at most `limit` bytes, or None."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except (OSError, TypeError, ValueError):
        return None
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            return None
        raw = os.read(fd, limit + 1)
    except OSError:
        return None
    finally:
        os.close(fd)
    return None if len(raw) > limit else hashlib.sha256(raw).hexdigest()


def _read_owned_nofollow(path, limit, read_only):
    """(bytes, None) of a regular, non-symlink file owned by this user and not group/world writable (read_only: no write bit
    at all, as the lane writes its views 0444), or (None, why)."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as e:
        return None, 'cannot be opened as a regular non-symlink file (%s)' % type(e).__name__
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            return None, 'is not a regular file'
        if st.st_uid != os.getuid() or st.st_mode & (0o222 if read_only else 0o022):
            return None, 'is not owned by this user and %s' % ('read-only' if read_only else 'free of group/world write')
        chunks, n = [], 0
        while n <= limit:
            b = os.read(fd, 1 << 20)
            if not b:
                break
            chunks.append(b)
            n += len(b)
    except OSError as e:
        return None, 'cannot be read (%s)' % type(e).__name__
    finally:
        os.close(fd)
    return (None, 'is larger than %d bytes' % limit) if n > limit else (b''.join(chunks), None)


def lane_observation(live_dir, lane_root, episode_ref, sha256):
    """(problems, view bytes, {file, window}) of the sealed BrainView `sha256` as the Arena live lane recorded it for this
    episode: live_dir must be <lane_root>/<episode_ref> exactly; the root and the episode directory real (no symlink),
    owned by this user and not group/world writable (the producer's own ARENA_BRAIN_LIVE_DIR rule); exactly one well-formed
    LIVE-INDEX.jsonl line names the sha256 (its view or its BRAIN_5S view); the named file is the lane's write-once view
    (regular, no symlink, read-only) whose bytes hash to it. Caller-supplied bytes never stand in for the lane."""
    w = 'the live-lane observation'
    if not (isinstance(live_dir, str) and os.path.isabs(live_dir) and os.path.normpath(live_dir) == live_dir):
        return ['no live-lane observation: a live action needs the operator lane episode directory (--live-dir)'], None, None
    if os.path.dirname(live_dir) != lane_root:
        return ['%s directory %s is not in the operator-pinned lane root %s' % (w, live_dir, lane_root)], None, None
    ep = os.path.basename(live_dir)
    if ep != episode_ref or not LANE_EPISODE_RE.fullmatch(ep):
        return ['%s episode %r is not the decision episode %r' % (w, ep, episode_ref)], None, None
    for d in (lane_root, live_dir):
        try:
            st = os.lstat(d)
        except OSError:
            return ['%s directory %s does not exist' % (w, d)], None, None
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o022:
            return ['%s directory %s is not a real directory owned by this user without group/world write (lane rule)'
                    % (w, d)], None, None
    raw, why = _read_owned_nofollow(os.path.join(live_dir, LANE_INDEX), LANE_MAX_BYTES, read_only=False)
    if raw is None:
        return ['%s index %s %s' % (w, LANE_INDEX, why)], None, None
    found = []
    for text in raw.split(b'\n')[:-1]:  # complete lines only: the producer appends one line per view
        try:
            ln = json.loads(text.decode('utf-8'))
        except ValueError:
            continue
        if not isinstance(ln, dict):
            continue
        win = ln.get('window') if isinstance(ln.get('window'), dict) else {}
        named = [(ln.get('file'), ln.get('sha256'))]
        if isinstance(ln.get('brain_5s'), dict):
            named.append((ln['brain_5s'].get('file'), ln['brain_5s'].get('sha256')))
        for name, sha in named:
            if sha == sha256:
                m = LANE_VIEW_RE.fullmatch(str(name))
                ok = m and isinstance(ln.get('seq'), int) and not isinstance(ln['seq'], bool) and int(m.group(1)) == ln['seq'] \
                    and all(isinstance(win.get(k), str) and LANE_INSTANT_RE.fullmatch(win[k]) for k in ('start', 'end')) \
                    and win['end'] > win['start']
                found.append({'file': name, 'window': {'start': win.get('start'), 'end': win.get('end')}} if ok else None)
    if len(found) != 1 or found[0] is None:
        return ['%s index names the sealed view %s %s' % (w, sha256[:16] if isinstance(sha256, str) else sha256,
                                                          'in no well-formed lane line' if not found or found[0] is None
                                                          else '%d times (contradictory lane)' % len(found))], None, None
    data, why = _read_owned_nofollow(os.path.join(live_dir, found[0]['file']), LANE_MAX_BYTES, read_only=True)
    if data is None:
        return ['%s view %s %s (the lane writes each view once, 0444)' % (w, found[0]['file'], why)], None, None
    if hashlib.sha256(data).hexdigest() != sha256:
        return ['%s view %s is not the bytes its lane line and the decision name' % (w, found[0]['file'])], None, None
    return [], data, found[0]


def brain_request(decision, action, mode, now, cfg, approval_ref=None, live_authority=None):
    """The brain-request.v1 an ALLOWED action becomes. mode is OBSERVE or SHADOW; AUTO_RECOVER only with the live authority that
    Governor._live_authority verified for this very decision (C0); anything else is refused. approval_ref (a human approval that
    governance verified) is carried in authorization_context so the connector verifies it again under its own policy."""
    live_ok = mode == LIVE_MODE and isinstance(live_authority, dict) and live_authority.get('verified') is True \
        and live_authority.get('decision_sha256') == (decision.get('seal') or {}).get('content_sha256')
    if mode not in SUBMIT_MODES and not live_ok:
        raise GovernanceRefused(C0_REFUSAL if mode == 'AUTO_RECOVER' else 'mode %r is not submittable' % (mode,))
    ep = str(decision['incident']['episode_ref'])
    did = request_decision_id(decision)
    params = {k: v for k, v in action.get('params', {}).items()}
    req = {'schema': schemas.REQUEST_SCHEMA, 'decision_id': did, 'issued_at': schemas.iso(int(now)),
           'correlation': {'experiment_id': ep.lower(), 'incident_id': re.sub(r'[^A-Za-z0-9._-]', '-', decision['incident']['incident_id'])[:95]},
           'requested_mode': mode, 'action': {'type': action['kind'], 'params': params},
           'target': parse_target(action['target'], ep, cfg['namespace_template']),
           'evidence_ref': 'odys.decision.v2:sha256:%s' % decision['seal']['content_sha256'],
           'authorization_context': dict({'principal': cfg['principal']}, **({'approval_ref': approval_ref} if approval_ref else {})),
           'ttl_s': cfg['request_ttl_s'],
           'idempotency_key': ('idem-act-' + action['idempotency_key']) if action.get('idempotency_key')
           else 'idem-gov-' + decision['seal']['content_sha256'][:40]}
    return req


class NoExecutor:
    """The only executor factory governance ever hands the connector: it refuses and counts. calls stays 0 by construction."""
    calls = 0

    def __call__(self, cfg, escalation_dir):
        NoExecutor.calls += 1
        raise eng.EngineRefused('governance: no executor exists (C0 not implemented)')


class ConnectorBinding:
    """C0: the operator's own connector Engine, the only writer that may execute a governed LIVE action. Governance never builds an
    executor: executor_factory None means the connector Engine's own default factory (the least-privilege kubectl executor with an
    explicit context); conflicts None means the connector's real Conflicts probes (writer locks, in-episode remediation). The
    Engine's flock on state_dir/ENGINE.lock makes governance and any other holder (e.g. the connector server) mutually exclusive."""

    def __init__(self, state_dir, config_path, cluster, executor_factory=None, measure=None, conflicts=None, experiments=None):
        if not all(isinstance(x, str) and os.path.isabs(x) for x in (state_dir, config_path)):
            raise GovernanceRefused('the connector binding needs absolute state_dir and config_path')
        self.state_dir, self.config_path, self.cluster = state_dir, config_path, cluster
        self.executor_factory, self.measure, self.conflicts, self.experiments = executor_factory, measure, conflicts, experiments


def operator_binding(state_dir, config_path, pinned_sha256):
    """The operator's production ConnectorBinding (the C0 entry point): the connector server's own cluster view
    (KubectlClusterView over the explicit context of the operator connector config, read-only verbs), the Engine's default
    least-privilege kubectl executor and its real conflict probes. The config bytes it reads must be the pinned bytes, so the
    cluster view and the executor are built from the configuration the operator authorized."""
    if not all(isinstance(x, str) and os.path.isabs(x) for x in (state_dir, config_path)):
        raise GovernanceRefused('the connector binding needs absolute --connector-state and --connector-config')
    cfg, p, sha = eng.load_config_bound(config_path)
    if p or sha != pinned_sha256:
        raise GovernanceRefused('the operator connector config is not the pinned, operator-owned config (%s)'
                                % (', '.join(p) or 'sha256 %s, pinned %s' % (str(sha)[:16], str(pinned_sha256)[:16])))
    context = (cfg.get('executor') or {}).get('context')
    if not context:
        raise GovernanceRefused('the operator connector config names no explicit kube context')
    bp = eng.executor_binding_problems(cfg.get('executor'))
    if bp:
        raise GovernanceRefused('the operator connector executor does not pin its runtime inputs (%s)' % ', '.join(bp))
    cluster = ex.KubectlClusterView(common.Kubectl(context, kubectl=cfg['executor']['kubectl'],
                                                   kubeconfig=cfg['executor']['kubeconfig']))
    return ConnectorBinding(state_dir, config_path, cluster)


def _connector_record(verdict, resp, new, head):
    """The governance CONNECTOR record of the connector's answer `resp` to a LIVE verdict's request (`new`: the connector audit
    entries of that submission; `head`: the audit head after it)."""
    req, xr = verdict['connector_request'], resp.get('execution_record')
    return {'mode': LIVE_MODE, 'status': resp['status'], 'final_outcome': resp.get('final_outcome'),
            'would_execute': resp.get('would_execute'), 'reasons': [r['code'] for r in resp['reasons']],
            'connector_decision_id': req['decision_id'], 'idempotency_key': req['idempotency_key'],
            'request_sha256': common.sha256_obj(req), 'response_sha256': common.sha256_obj(resp),
            'connector_audit': resp.get('audit'), 'connector_audit_head': head,
            'execution_receipt': {'sha256': common.sha256_obj(xr), 'audit': xr['audit']} if xr else None,
            'executed': bool(xr), 'executed_now': any(x['kind'] == 'EXECUTION_STARTED' for x in new),
            'connector_config_sha256': next((x.get('config_sha256') for x in new if x['kind'] == 'EXECUTION_STARTED'), None),
            'live_authority_sha256': common.sha256_obj(verdict['live_authority'])}


# ------------------------------------------------------------------------------------------------------------ governor
class Governor:
    def __init__(self, state_dir, config=None, clock=None, connector=None):
        if clock is None:
            raise GovernanceRefused('an injected clock is required (deterministic refill)')
        self.cfg = load_config(config)
        if ('live' in self.cfg) != (connector is not None) or (connector is not None and not isinstance(connector, ConnectorBinding)):
            raise GovernanceRefused('C0: a live authorization (config live) and a ConnectorBinding must be given together; '
                                    'with neither, governance stays OBSERVE/SHADOW')
        self.connector = connector
        self.cfg_sha256 = common.sha256_obj(self.cfg)
        self.state_dir, self.clock = state_dir, clock
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        self._lockf = open(os.path.join(state_dir, LOCK), 'a')
        try:
            fcntl.flock(self._lockf, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            self._lockf.close()
            raise GovernanceRefused('another governance writer holds %s' % os.path.join(state_dir, LOCK))
        try:
            self.ledger = eng.AuditLog(os.path.join(state_dir, LEDGER))
        except eng.EngineRefused as e:
            self._lockf.close()
            raise GovernanceRefused('governance ledger does not verify: %s' % e)
        self.allowed, self.by_sha, self.buckets, self.used_approvals = [], {}, {}, set()
        self.refused_keys, self.approval_requests = {}, {}   # revision-2 action identities (idempotency_key)
        for e in self.ledger.entries:
            if e['kind'] != 'VERDICT':
                continue
            v = e['verdict']
            if (self.by_sha.get(v['decision_sha256']) or {}).get('result') != 'ALLOWED':
                self.by_sha[v['decision_sha256']] = dict(v, ledger={'seq': e['seq'], 'sha256': e['sha256']})
            self._remember(v, e['ts'], {'seq': e['seq'], 'sha256': e['sha256']}, e['buckets_after'])

    def _remember(self, v, at, ref, buckets_after):
        """Fold one recorded verdict into the in-memory state (shared by ledger rebuild and _record: one code path)."""
        act = v['action'] or {}
        key = act.get('idempotency_key')
        ar = v.get('approval_request')
        if ar and ar.get('new'):
            self.approval_requests[ar['idempotency_key']] = {k: x for k, x in ar.items() if k != 'new'}
        if v['result'] == 'ALLOWED' and v['action'] and v.get('disposition') != 'DUPLICATE_OF_ALLOWED':
            self.allowed.append({'ts': at, 'decision_id': v['decision_id'], 'incident_id': v['incident_id'],
                                 'kind': act['kind'], 'target': act['target'], 'blast_radius': act['blast_radius'],
                                 'seq': ref['seq'], 'key': key, 'service': target_service(act['target'])})
            self.buckets.update(buckets_after)
            if v.get('approval_sha256'):
                self.used_approvals.add(v['approval_sha256'])
        elif v['result'] == 'REFUSED' and key and key not in self.refused_keys:
            self.refused_keys[key] = {'ledger_seq': ref['seq'], 'decision_id': v['decision_id']}

    def close(self):
        self._lockf.close()

    def __enter__(self):
        return self

    def __exit__(self, *a):
        self.close()

    # ------------------------------------------------------------------ evaluate
    def evaluate(self, decision, trace=None, approval_ref=None, sequence_problems=None, live_dir=None):
        """The governance verdict for one sealed decision (recorded in the ledger). An ALLOWED decision is idempotent per content;
        a REFUSED one is re-evaluated (e.g. once a human approval exists or a cooldown has passed). sequence_problems (a list, from
        govern_sequences) adds the SEQUENCE_VALID rule. live_dir: the Arena live-lane episode directory
        <live.lane_root>/<episode_ref>; only a live-bound governor reads the sealed BrainView the decision binds
        (inputs.brainview_sha256) from that lane's own index (lane_observation: provenance, freshness, target identity)."""
        now = self.clock()
        sha = (decision.get('seal') or {}).get('content_sha256') if isinstance(decision, dict) else None
        if sha in self.by_sha and self.by_sha[sha]['result'] == 'ALLOWED' and oc.content_sha256(decision) == sha:
            prior = self.by_sha[sha]
            self.ledger.append('REPLAY', now, decision_sha256=sha, verdict_ref=prior['ledger'])
            return dict(prior, idempotent_replay=True)
        rules = []

        def rule(name, ok, detail, **values):
            rules.append({'rule': name, 'result': 'PASS' if ok else 'FAIL', 'detail': 'ok' if ok else detail, 'values': values})
            return ok

        def na(name, why):
            rules.append({'rule': name, 'result': 'NOT_APPLICABLE', 'detail': why, 'values': {}})
        rev2 = sequence_problems is not None or (isinstance(decision, dict) and (
            'expires_at' in decision or 'sequence' in decision
            or any(isinstance(a, dict) and 'idempotency_key' in a for a in decision.get('candidate_actions') or [])))
        cp = oc.problems(decision)
        if not cp and trace is not None:
            cp = ['trace: %s' % x for x in oc.problems(trace)] or oc.decision_trace_problems(decision, trace)
        if not rule('CONTRACT_VALID', not cp, 'the decision does not satisfy odys.decision.v2: %s' % '; '.join(cp[:5]), problems=cp[:20]):
            dm = decision.get('mode') if isinstance(decision, dict) else None
            if dm not in SUBMIT_MODES:  # the mode refusal is stated on its own, whatever else is wrong
                rule('MODE_ALLOWED', False, C0_REFUSAL if dm == 'AUTO_RECOVER' else 'mode %r is not OBSERVE or SHADOW' % (dm,),
                     decision_mode=dm, configured_mode=self.cfg['mode'], effective_mode=None)
            return self._record(decision, sha, rules, None, None, None, now, {} if rev2 else None)
        dm, cm = decision['mode'], self.cfg['mode']
        eff = SUBMIT_MODES[min(SUBMIT_MODES.index(dm), SUBMIT_MODES.index(cm))] if dm in SUBMIT_MODES else None
        rule('MODE_ALLOWED', dm in SUBMIT_MODES,
             C0_REFUSAL if dm == 'AUTO_RECOVER' else 'mode %s is not OBSERVE or SHADOW' % dm, decision_mode=dm,
             configured_mode=cm, effective_mode=eff)
        decided = ts(decision['decided_at'])
        age = round(now - decided, 3)
        skew, ttl = self.cfg['clock_skew_s'], self.cfg['decision_ttl_s']
        rule('DECISION_TTL', -skew <= age <= ttl,
             ('decision expired: age %.3f s > decision_ttl_s %d (decided_at %s, now %s)' % (age, ttl, decision['decided_at'], schemas.iso(int(now))))
             if age > ttl else 'decided_at %s is %.3f s in the future (> skew %d s)' % (decision['decided_at'], -age, skew),
             decided_at=decision['decided_at'], now=schemas.iso(int(now)), age_s=age, decision_ttl_s=ttl, expires_at=schemas.iso(int(decided + ttl)))
        if decision.get('expires_at') is not None:
            rule('DECISION_EXPIRES_AT', now <= ts(decision['expires_at']) + 1e-6,
                 'recommendation expired: now %s is after the decision\'s own expires_at %s' % (schemas.iso(int(now)), decision['expires_at']),
                 expires_at=decision['expires_at'], now=schemas.iso(int(now)))
        if sequence_problems is not None:
            rule('SEQUENCE_VALID', not sequence_problems, 'the decision sequence does not verify (chain, seals, cutoffs): %s'
                 % '; '.join(sequence_problems[:5]), problems=list(sequence_problems)[:20])
        later = ('TARGET_RESOLVABLE', 'ACTION_DEDUP', 'TOKEN_BUCKET_ACTION', 'TOKEN_BUCKET_GLOBAL', 'BLAST_RADIUS', 'COOLDOWN') + \
            (('SERVICE_BUDGET',) if 'service_budget' in self.cfg else ()) + ('APPROVAL_REQUIRED',)
        act = selected_action(decision)
        if act is None:
            for n in later:
                na(n, 'outcome %s selects no action: nothing to govern' % decision['outcome']['kind'])
            return self._record(decision, sha, rules, None, eff, None, now, {'disposition': 'NO_ACTION'} if rev2 else None)
        kind, target = act['kind'], act['target']
        key = act.get('idempotency_key')
        win = self.cfg['dedup_window_s']
        live = [a for a in self.allowed if key and a.get('key') == key and now - a['ts'] < win]
        if live and not any(r['result'] == 'FAIL' for r in rules):
            first = live[0]
            for n in later:
                na(n, 'deduplicated: %s on %s (idempotency_key %s) was already ALLOWED by decision %s (ledger seq %d, %.0f s ago): '
                      'one action, not N; no token, budget, cooldown, approval or request is consumed'
                   % (kind, target, key[:16], first['decision_id'], first['seq'], now - first['ts']))
            action = {'kind': kind, 'target': target, 'action_id': act['action_id'], 'blast_radius': act['blast_radius'],
                      'idempotency_key': key}
            return self._record(decision, sha, rules, action, eff, None, now, {
                'disposition': 'DUPLICATE_OF_ALLOWED',
                'duplicate_of': {'ledger_seq': first['seq'], 'decision_id': first['decision_id'], 'idempotency_key': key}})
        live = None
        if self.connector is not None:  # C0: only a live-bound governor ever evaluates LIVE_AUTHORITY
            if decision.get('data_state') != 'LIVE':
                na('LIVE_AUTHORITY', 'data_state %s never authorizes a live action: %s only' % (decision.get('data_state'), eff))
            elif eff != 'SHADOW':
                na('LIVE_AUTHORITY', 'effective mode %s: recorded only, never executed' % eff)
            else:
                lp, auth = self._live_authority(decision, trace, live_dir, act)
                if rule('LIVE_AUTHORITY', not lp, 'live execution is not authorized: %s' % '; '.join(lp), problems=lp,
                        connector_config_sha256=auth['connector_config_sha256'], authorized_by=auth['authorized_by']):
                    eff, live = LIVE_MODE, auth
        req = brain_request(decision, act, eff or 'OBSERVE', now, self.cfg, live_authority=live)
        rp = ['target %r is not deployment/<name>, statefulset/<name> or <name>' % target] if req['target'] is None else \
            schemas.validate_request(req)
        rule('TARGET_RESOLVABLE', not rp, 'the action does not map onto a valid brain-request.v1: %s' % '; '.join(rp[:5]),
             target=target, problems=rp[:10])
        dup = [a for a in self.allowed if a['incident_id'] == decision['incident']['incident_id'] and a['kind'] == kind
               and a['target'] == target and now - a['ts'] < win]
        rule('ACTION_DEDUP', not dup, 'duplicate action: %s on %s for incident %s was already allowed by decision %s %.0f s ago '
             '(window %d s)' % (kind, target, decision['incident']['incident_id'], dup[-1]['decision_id'], now - dup[-1]['ts'], win)
             if dup else '', incident_id=decision['incident']['incident_id'], kind=kind, target=target, window_s=win,
             prior_ledger_seq=dup[-1]['seq'] if dup else None)
        after = {}
        for name, bcfg in (('action:' + kind, self.cfg['token_buckets']['per_action'][kind]), ('global', self.cfg['token_buckets']['global'])):
            tokens, last = bucket_refill(self.buckets.get(name), bcfg, now)
            nxt = None if tokens >= 1 else schemas.iso(int(last + bcfg['refill_interval_s']))
            rule('TOKEN_BUCKET_ACTION' if name != 'global' else 'TOKEN_BUCKET_GLOBAL', tokens >= 1,
                 'token bucket %s is empty (0/%d; refills %d per %d s; next token at %s)'
                 % (name, bcfg['capacity'], bcfg['refill_tokens'], bcfg['refill_interval_s'], nxt),
                 bucket=name, tokens=tokens, capacity=bcfg['capacity'], next_token_at=nxt)
            after[name] = {'tokens': tokens - 1 if tokens >= 1 else tokens, 'last_ts': last}
        br, bcfg = act['blast_radius'], self.cfg['blast_radius']
        inwin = [a for a in self.allowed if now - a['ts'] < bcfg['window_s']]
        us, up = sum(a['blast_radius']['services'] for a in inwin), sum(a['blast_radius']['pods'] for a in inwin)
        declared_ok = kind == 'escalate' or br['services'] >= 1
        ok = declared_ok and us + br['services'] <= bcfg['max_services'] and up + br['pods'] <= bcfg['max_pods']
        rule('BLAST_RADIUS', ok, ('a %s must declare a blast radius of at least 1 service (declared %d)' % (kind, br['services']))
             if not declared_ok else 'blast-radius budget exceeded: services %d+%d > %d or pods %d+%d > %d in %d s'
             % (us, br['services'], bcfg['max_services'], up, br['pods'], bcfg['max_pods'], bcfg['window_s']),
             declared=br, used_services=us, used_pods=up, max_services=bcfg['max_services'], max_pods=bcfg['max_pods'],
             window_s=bcfg['window_s'])
        cd = self.cfg['cooldown_s']
        last_t = [a for a in self.allowed if a['target'] == target and a['kind'] != 'escalate']
        hot = kind != 'escalate' and last_t and now - last_t[-1]['ts'] < cd
        rule('COOLDOWN', not hot, 'target %s is cooling down: last action %s %.0f s ago, %.0f s of %d s remain'
             % (target, last_t[-1]['kind'], now - last_t[-1]['ts'], cd - (now - last_t[-1]['ts']), cd) if hot else '',
             target=target, cooldown_s=cd, last_action_ledger_seq=last_t[-1]['seq'] if last_t else None)
        sb = self.cfg.get('service_budget')
        if sb is not None:
            svc = target_service(target)
            if kind == 'escalate':
                na('SERVICE_BUDGET', 'escalate is not remediating')
            else:
                used = [a for a in self.allowed if a['kind'] != 'escalate' and a.get('service') == svc and now - a['ts'] < sb['window_s']]
                rule('SERVICE_BUDGET', len(used) < sb['max_actions'], 'per-service budget exhausted: %d ALLOWED actions on service %s '
                     'within %d s (max %d)' % (len(used), svc, sb['window_s'], sb['max_actions']), service=svc, used=len(used),
                     max_actions=sb['max_actions'], window_s=sb['window_s'])
        appr_sha = None
        if kind in self.cfg['approval']['required']:
            ap = self.cfg['approval']
            if not approval_ref:
                why = ['%s is approval-required (connector APPROVAL_FLOOR %s): no human approval was supplied'
                       % (kind, list(pol.APPROVAL_FLOOR))]
            elif not ap['approvals_dir'] or not schemas.REF_ID_RE.fullmatch(str(approval_ref)):
                why = ['no approvals_dir is configured or the approval_ref is not an id']
            else:
                why, ev = pol.verify_approval({'approvals_dir': ap['approvals_dir'], 'approvers': ap['approvers']}, approval_ref,
                                              req, now, self.used_approvals)
                appr_sha = (ev or {}).get('sha256')
            if rule('APPROVAL_REQUIRED', not why, '; '.join(why), action=kind, approval_ref=approval_ref,
                    approval_floor=list(pol.APPROVAL_FLOOR)):
                req = dict(req, authorization_context=dict(req['authorization_context'], approval_ref=approval_ref))
        else:
            na('APPROVAL_REQUIRED', '%s is not approval-required' % kind)
        action = {'kind': kind, 'target': target, 'action_id': act['action_id'], 'blast_radius': br}
        seqf = None
        if rev2:
            seqf = {}
            if key:
                action['idempotency_key'] = key
            appr_rule = rules[-1]
            if key and appr_rule['rule'] == 'APPROVAL_REQUIRED' and appr_rule['result'] == 'FAIL':
                prior = self.approval_requests.get(key)
                seqf['approval_request'] = dict(prior, new=False) if prior else {
                    'idempotency_key': key, 'incident_id': decision['incident']['incident_id'], 'kind': kind, 'target': target,
                    'first_decision_id': decision['decision_id'], 'opened_at': schemas.iso(int(now)),
                    'status': 'PENDING_HUMAN_APPROVAL', 'new': True}
        return self._record(decision, sha, rules, action, eff, (req, after, appr_sha, live), now, seqf)

    def _record(self, decision, sha, rules, action, eff, extra, now, seqf=None):
        failed = [r for r in rules if r['result'] == 'FAIL']
        result = 'REFUSED' if failed else 'ALLOWED'
        if seqf is not None and 'disposition' not in seqf:
            key = (action or {}).get('idempotency_key')
            if action is None:
                seqf['disposition'] = 'REFUSED_UNGOVERNABLE' if failed else 'NO_ACTION'
            elif failed:
                seqf['disposition'] = 'REPEAT_OF_REFUSED' if key in self.refused_keys else 'ACTION_REFUSED'
                if key in self.refused_keys:
                    seqf['first_refused'] = self.refused_keys[key]
            else:
                seqf['disposition'] = 'ACTION_ALLOWED'
                if key in self.refused_keys:
                    seqf['previously_refused'] = self.refused_keys[key]
        ok = isinstance(decision, dict)
        req, after, appr_sha, live = extra or (None, {}, None, None)
        if failed and live:  # a REFUSED verdict is never live: nothing is submitted (LIVE_AUTHORITY stays in rules for the audit)
            eff, live = 'SHADOW', None
        v = {'schema': VERDICT_SCHEMA, 'decision_id': decision.get('decision_id') if ok else None, 'decision_sha256': sha,
             'incident_id': ((decision.get('incident') or {}).get('incident_id')) if ok else None,
             'data_state': decision.get('data_state') if ok else None, 'result': result, 'action': action if not failed else
             (action and dict(action, refused=True)), 'effective_mode': eff,
             'refusals': [{'rule': r['rule'], 'detail': r['detail'], 'values': r['values']} for r in failed], 'rules': rules,
             'evaluated_at': schemas.iso(int(now)), 'evaluated_at_ts': now,
             'policy': {'policy_id': self.cfg['policy_id'], 'version': self.cfg['version'], 'config_sha256': self.cfg_sha256},
             'approval_sha256': appr_sha if not failed else None,
             'execution': LIVE_EXECUTION if (live and not failed) else NON_LIVE_EXECUTION,
             'connector_request': req if (not failed and req) else None}
        if live:
            v['live_authority'] = live
        if seqf is not None:
            v.update(seqf)
        v['mission_control'] = mission_control_projection(v, self.cfg, self.allowed, now)
        v = common.stamp(v)
        if failed:
            for r in v['refusals']:
                assert r['detail'] and r['detail'] != 'ok', r  # every refusal is explained
        allowed_act = not failed and action is not None and v.get('disposition') != 'DUPLICATE_OF_ALLOWED'
        ref = self.ledger.append('VERDICT', now, decision_id=v['decision_id'], verdict=v,
                                 buckets_after=after if allowed_act else {})
        self._remember(v, now, ref, after if allowed_act else {})
        v = dict(v, ledger=ref)
        if sha and (self.by_sha.get(sha) or {}).get('result') != 'ALLOWED':  # a tampered same-seal copy never displaces it
            self.by_sha[sha] = v
        return v

    # ------------------------------------------------------------------ C0 live authority
    def _connector_authority(self):
        """(problems, connector config, its sha256): the operator connector config must load (operator-owned 0600/0400), be the
        exact bytes the live authorization pins, be AUTO_RECOVER with its executor enabled, name the governance principal and pin
        a policy or grants, name the STOP latch (factory_store) and execute with the pinned cluster credentials (an explicit
        kubeconfig whose bytes are kubeconfig_sha256). Any change by the operator (lowering the mode, disabling the executor)
        breaks the pin: fail closed. Returns (problems, connector config, its sha256, the kubeconfig sha256)."""
        b, p = self.connector, []
        ccfg, cp, csha = eng.load_config_bound(b.config_path)  # one read: the checked bytes are the hashed bytes
        ksha = None
        if cp:
            p.append('the operator connector config does not load (%s)' % ', '.join(cp))
        if csha != self.cfg['live']['connector_config_sha256']:
            p.append('the operator connector config is not the one the live authorization pins (sha256 %s, pinned %s)'
                     % (str(csha)[:16], self.cfg['live']['connector_config_sha256'][:16]))
        if ccfg:
            if ccfg['mode'] != LIVE_MODE:
                p.append('the operator connector mode is %s, not %s' % (ccfg['mode'], LIVE_MODE))
            if not ccfg['executor']['enabled']:
                p.append('the operator connector executor is disabled')
            if ccfg['principal'] != self.cfg['principal']:
                p.append('the operator connector principal is not the governance principal')
            if not ccfg.get('policy_sha256') and not ccfg.get('grant_sha256s'):
                p.append('the operator connector pins neither a policy (policy_sha256) nor grants (grant_sha256s)')
            if not ccfg.get('factory_store'):
                p.append('the operator connector config names no factory_store: the STOP latch cannot be honoured')
            kc = (ccfg.get('executor') or {}).get('kubeconfig')
            ksha = file_sha256_nofollow(kc) if isinstance(kc, str) and os.path.isabs(kc) else None
            if ksha is None:
                p.append('the operator connector executor names no explicit, readable kubeconfig (absolute path, no symlink)')
            elif ksha != self.cfg['live']['kubeconfig_sha256']:
                p.append('the connector executor kubeconfig is not the one the live authorization pins (sha256 %s, pinned %s)'
                         % (ksha[:16], self.cfg['live']['kubeconfig_sha256'][:16]))
            bp = eng.executor_binding_problems(ccfg.get('executor'))  # the executor runs only these pinned bytes
            if bp:
                p.append('the operator connector executor does not pin its runtime inputs (%s)' % ', '.join(bp))
            elif ccfg['executor']['kubeconfig_sha256'] != self.cfg['live']['kubeconfig_sha256']:
                p.append('the connector executor kubeconfig pin is not the one the live authorization pins')
        return p, ccfg, csha, ksha

    def _live_authority(self, decision, trace, live_dir, act):
        """(problems, authority) for one LIVE decision: the operator authority above, the authorized target (the connector's
        cluster context and the request namespace must be the ones the operator authorized; the workload must be observed in
        the sealed observation) and fresh evidence provenance (the sealed BrainView the decision binds and the sealed,
        contract-valid LIVE trace, each within max_evidence_age_s). Neither episode_ref nor a LIVE label alone authorizes
        anything; missing, stale or contradictory evidence fails closed."""
        p, ccfg, csha, ksha = self._connector_authority()
        lv, now, instants = self.cfg['live'], self.clock(), []
        if act['kind'] not in LIVE_ACTIONS:
            p.append('%s is not a live action: the live path executes %s only (protected and capacity actions stay SHADOW)'
                     % (act['kind'], ' and '.join(LIVE_ACTIONS)))

        def fresh(what, iso):
            try:
                age = now - ts(iso)
            except (TypeError, ValueError, AttributeError):
                return p.append('%s carries no valid timestamp' % what)
            instants.append(ts(iso))
            if age > lv['max_evidence_age_s']:
                p.append('%s is stale: %s is %.0f s old (max_evidence_age_s %d)' % (what, iso, age, lv['max_evidence_age_s']))
            elif age < -self.cfg['clock_skew_s']:
                p.append('%s is in the future: %s' % (what, iso))
        if ccfg and (ccfg.get('executor') or {}).get('context') != lv['cluster_context']:
            p.append('the connector executes in cluster context %r, not the authorized %r'
                     % ((ccfg.get('executor') or {}).get('context'), lv['cluster_context']))
        tgt = parse_target(act['target'], str(decision['incident']['episode_ref']), self.cfg['namespace_template'])
        if tgt is not None and tgt['namespace'] not in lv['namespaces']:
            p.append('namespace %r is not an operator-authorized live namespace' % tgt['namespace'])
        if tgt is not None and ccfg:  # the target's own scope must be pinned: a policy target the policy, a world target grants
            if pol.WORLD_NS_RE.fullmatch(tgt['namespace']):
                if not ccfg.get('grant_sha256s'):
                    p.append('an experiment-world target needs operator-pinned experiment grants (grant_sha256s)')
            elif not (ccfg.get('policy_path') and ccfg.get('policy_sha256')):
                p.append('a product target needs the operator-pinned adopted policy (policy_path and policy_sha256)')
        tsha = None
        if trace is None:
            p.append('no investigation trace: a live action needs the decision\'s evidence provenance')
        else:
            tsha = (trace.get('seal') or {}).get('content_sha256')
            if trace.get('data_state') != 'LIVE':
                p.append('the investigation trace data_state %r is not LIVE (contradictory provenance)' % (trace.get('data_state'),))
            fresh('the investigation trace', trace.get('ended_at'))
        fresh('the decision', decision.get('decided_at'))
        osha, cutoff, src = None, None, None
        want = (decision.get('inputs') or {}).get('brainview_sha256')
        lp, observation, line = lane_observation(live_dir, lv['lane_root'], str(decision['incident']['episode_ref']), want)
        p.extend(lp)
        if observation is not None:
            osha = want
            src = {'lane_root': lv['lane_root'], 'episode_ref': os.path.basename(live_dir), 'file': line['file'],
                   'window': line['window']}
            try:
                view = json.loads(observation.decode('utf-8'))
            except ValueError:
                view = None
            if not isinstance(view, dict) or view.get('schema_version') != BRAINVIEW_SCHEMA:
                p.append('the sealed observation is not a %s view' % BRAINVIEW_SCHEMA)
            else:
                cutoff = (view.get('window') or {}).get('end')
                if cutoff != line['window']['end']:
                    p.append('the live-lane index window ends %s, the sealed view %s (contradictory lane)'
                             % (line['window']['end'], cutoff))
                fresh('the sealed observation', cutoff)
                w = (tgt or {}).get('workload', {})
                seen = observed_at(view, w.get('name'), w.get('kind', 'deployment'))
                if seen is None:
                    p.append('the sealed observation never observes the target workload %r' % act['target'])
                else:
                    fresh('the target workload\'s latest observation', seen)
        rbac = None  # the generated least-privilege executor permission set of the pinned policy (applied out of band)
        if ccfg and ccfg.get('policy_path'):
            rec, pp = pol.load(ccfg['policy_path'], ccfg.get('policy_sha256'))
            rbac = None if pp else hashlib.sha256(pol.rbac_manifest(rec).encode()).hexdigest()
        auth = {'verified': not p, 'data_state': decision.get('data_state'), 'decision_sha256': decision['seal']['content_sha256'],
                'trace_sha256': tsha, 'observation_sha256': osha, 'observation_source': src, 'evidence_cutoff': cutoff,
                'executor_rbac_sha256': rbac,
                'connector_config_sha256': csha, 'kubeconfig_sha256': ksha, 'policy_sha256': (ccfg or {}).get('policy_sha256'),
                'evidence_valid_until': schemas.iso(int(min(instants) + lv['max_evidence_age_s'])) if instants else None,
                'grant_sha256s': sorted((ccfg or {}).get('grant_sha256s', [])), 'authorized_by': lv['authorized_by'],
                'cluster_context': lv['cluster_context'], 'namespace': (tgt or {}).get('namespace')}
        return p, auth

    def _live_verdict_problems(self, verdict):
        """A live verdict is submitted only exactly as governance recorded it (no forged, edited or elevated verdict)."""
        body = {k: x for k, x in verdict.items() if k not in ('ledger', 'idempotent_replay')}
        recorded = self.by_sha.get(verdict.get('decision_sha256'))
        p = []
        if recorded is None or {k: x for k, x in recorded.items() if k not in ('ledger', 'idempotent_replay')} != body \
                or recorded.get('ledger') != verdict.get('ledger') or not common.verify_stamp(body):
            p.append('the verdict is not the one recorded in the governance ledger (forged, edited or elevated)')
        la = verdict.get('live_authority') or {}
        rmode = (verdict.get('connector_request') or {}).get('requested_mode')
        if verdict.get('result') != 'ALLOWED' or verdict.get('data_state') != 'LIVE' or la.get('verified') is not True \
                or verdict.get('effective_mode') != LIVE_MODE or rmode != LIVE_MODE:
            p.append('the verdict does not carry a verified LIVE authority')
        return p

    def _engine(self):
        b = self.connector
        return eng.Engine(b.state_dir, b.config_path, cluster=b.cluster, executor_factory=b.executor_factory, measure=b.measure,
                          conflicts=b.conflicts, clock=self.clock, experiments=b.experiments,
                          config_sha256=self.cfg['live']['connector_config_sha256'])

    def _bind_ledger(self):
        """Problems binding this governance ledger to the operator connector state: the first governance state that submits
        live to a connector state owns it, so another --state cannot bypass this ledger's dedup, budgets and cooldowns."""
        path = os.path.join(self.connector.state_dir, BINDING)
        me = {'schema': BINDING_SCHEMA, 'governance_state': os.path.realpath(self.state_dir)}
        try:
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        except FileExistsError:
            try:
                bound = common.read_json(path)
            except (OSError, ValueError):
                bound = None
            return [] if bound == me else ['single writer: this connector state answers to another governance ledger (%s)'
                                           % ((bound or {}).get('governance_state') if isinstance(bound, dict) else 'unreadable')]
        with os.fdopen(fd, 'w') as f:
            json.dump(me, f, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        return []

    def _refuse_live(self, verdict, problems):
        self.ledger.append('CONNECTOR_REFUSED', self.clock(), decision_id=verdict.get('decision_id'),
                           verdict_ref=verdict.get('ledger'), problems=problems[:10])
        raise GovernanceRefused('live submission refused: %s' % '; '.join(problems[:3]))

    def _submit_live(self, verdict):
        """C0: submit a verified LIVE verdict ONCE to the operator connector Engine. The Engine re-runs every policy/grant, conflict,
        approval, budget, cooldown, rollout and TTL check, dedupes by idempotency_key (across restarts) and never retries an
        indeterminate execution; governance records the bound receipt."""
        if self.connector is None:
            raise GovernanceRefused(C0_REFUSAL)
        p = self._live_verdict_problems(verdict)
        if not p and eng.is_default_executor(self.connector.executor_factory):
            p.append(LIVE_CLOSED)
        if not p:
            la = verdict['live_authority']
            cp, _, csha, _ = self._connector_authority()
            # the connector authority rechecks the config and kubeconfig bytes against the pins the verdict was verified under
            p = cp or ([] if csha == la['connector_config_sha256'] else ['the operator connector config changed since the verdict'])
            try:  # the evidence is still within max_evidence_age_s now, at submission (not only when it was evaluated)
                stale = self.clock() > ts(la.get('evidence_valid_until'))
            except (TypeError, ValueError, AttributeError):
                stale = True
            if stale:
                p.append('the live evidence is stale at submission (valid until %s)' % la.get('evidence_valid_until'))
        if p:
            self._refuse_live(verdict, p)
        req = verdict['connector_request']
        try:
            e = self._engine()
        except eng.EngineRefused as x:  # single writer: another connector engine holds the operator state
            self._refuse_live(verdict, ['single writer: %s' % x])
        try:
            bp = self._bind_ledger()  # under the engine lock: one governance ledger per connector state
        except BaseException:
            e.close()
            raise
        if bp:
            e.close()
            self._refuse_live(verdict, bp)
        try:  # never-retry is the connector Engine's own guarantee (every started execution is answered and indexed)
            self.ledger.append('CONNECTOR_SUBMITTING', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'],
                               request_sha256=common.sha256_obj(req))
            n0 = len(e.audit.entries)
            try:
                resp = e.handle(req, self.cfg['principal'])
            except Exception as x:  # noqa: BLE001 - anything raised mid-submission leaves the execution state unknown
                self.ledger.append('CONNECTOR_INDETERMINATE', self.clock(), decision_id=verdict['decision_id'],
                                   verdict_ref=verdict['ledger'], why='%s: %s' % (type(x).__name__, str(x)[:200]))
                raise GovernanceRefused('indeterminate: the connector raised %s during submission; never resubmitted'
                                        % type(x).__name__) from x
            new = e.audit.entries[n0:]
            head = e.audit.head
        finally:
            e.close()
        rec = _connector_record(verdict, resp, new, head)
        self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'], connector=rec)
        if rec['executed_now'] and (resp.get('mode') or {}).get('effective') != LIVE_MODE:
            raise GovernanceRefused('SAFETY VIOLATION: executed outside an effective %s: %s' % (LIVE_MODE, rec))
        return rec

    def reconcile(self, verdict):
        """After an interruption between CONNECTOR_SUBMITTING and the CONNECTOR record (a killed process): that record rebuilt
        from the operator connector's own answer in its verified audit (an Engine opened on it answers every started execution,
        never retried). Nothing is submitted or executed. A submission the connector holds no answer for is recorded
        CONNECTOR_INDETERMINATE once and never resubmitted. None when there is nothing to reconcile."""
        ref = verdict.get('ledger')
        mine = [e for e in self.ledger.entries if e['kind'].startswith('CONNECTOR') and e.get('verdict_ref') == ref]
        kinds = [e['kind'] for e in mine]
        if self.connector is None or 'CONNECTOR_SUBMITTING' not in kinds or 'CONNECTOR' in kinds \
                or any(e['kind'] == 'CONNECTOR_INDETERMINATE' and e.get('reconciled_from_connector_audit') for e in mine):
            return None  # nothing to reconcile, or settled (a reconciled "no answer" never gets one: nothing was resubmitted)
        p = self._live_verdict_problems(verdict)
        try:  # read-only: the connector state this ledger submitted to (bound before CONNECTOR_SUBMITTING), never another
            bound = common.read_json(os.path.join(self.connector.state_dir, BINDING))
        except (OSError, ValueError):
            bound = None
        if bound != {'schema': BINDING_SCHEMA, 'governance_state': os.path.realpath(self.state_dir)}:
            p.append('the connector state %s is not the one this governance ledger submitted to' % self.connector.state_dir)
        if p:
            raise GovernanceRefused('reconcile refused: %s' % '; '.join(p[:3]))
        req = verdict['connector_request']
        try:
            e = self._engine()
        except eng.EngineRefused as x:
            raise GovernanceRefused('reconcile refused (single writer): %s' % x)
        try:
            resp = e.by_decision.get(req['decision_id'])
            since = next(x['ts'] for x in mine if x['kind'] == 'CONNECTOR_SUBMITTING')
            new = [x for x in e.audit.entries if x.get('decision_id') == req['decision_id'] and x['ts'] >= since]  # this submission's
            head = e.audit.head
        finally:
            e.close()
        if resp is None:  # recorded once: this reconciled entry settles the verdict (above), it is never resubmitted
            self.ledger.append('CONNECTOR_INDETERMINATE', self.clock(), decision_id=verdict['decision_id'], verdict_ref=ref,
                               why='interrupted after submission; the connector holds no answer to it; never resubmitted',
                               reconciled_from_connector_audit=True)
            return None
        if resp.get('request_sha256') != common.sha256_obj(req):
            raise GovernanceRefused('reconcile refused: the connector answer is not of this verdict\'s request')
        rec = _connector_record(verdict, resp, new, head)
        self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=ref, connector=rec,
                           reconciled_from_connector_audit=True)
        eff = [x.get('mode') for x in new if x['kind'] == 'DECISION']  # a recovered answer carries no mode: the journal does
        if rec['executed_now'] and eff != [LIVE_MODE]:
            raise GovernanceRefused('SAFETY VIOLATION: executed outside an effective %s: %s' % (LIVE_MODE, rec))
        return rec

    def record_outcome(self, verdict, measurement):
        """Finalize an executed LIVE verdict through the connector's own record_outcome (ACCEPTED/PENDING_MEASUREMENT -> COMPLETED).
        The measurement must come from a real measurement source; governance never manufactures one."""
        if self.connector is None:
            raise GovernanceRefused(C0_REFUSAL)
        p = self._live_verdict_problems(verdict) + ['measurement: %s' % x for x in schemas.validate_measurement(measurement)]
        if p:
            raise GovernanceRefused('outcome refused: %s' % '; '.join(p[:3]))
        cdid = verdict['connector_request']['decision_id']
        try:
            e = self._engine()
        except eng.EngineRefused as x:
            raise GovernanceRefused('outcome refused (single writer): %s' % x)
        try:
            resp = e.record_outcome(cdid, measurement)
        except eng.EngineRefused as x:
            raise GovernanceRefused('outcome refused: %s' % x)
        finally:
            e.close()
        xr = resp.get('execution_record')
        rec = {'connector_decision_id': cdid, 'status': resp['status'], 'final_outcome': resp.get('final_outcome'),
               'request_sha256': common.sha256_obj(verdict['connector_request']), 'response_sha256': common.sha256_obj(resp),
               'measurement': resp.get('recovery_measurement_ref'), 'outcome_evaluation': resp.get('outcome_evaluation'),
               'connector_audit': resp.get('audit'),
               'execution_receipt': {'sha256': common.sha256_obj(xr), 'audit': xr['audit']} if xr else None}
        self.ledger.append('OUTCOME', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'], outcome=rec)
        return rec

    # ------------------------------------------------------------------ submit
    def submit(self, verdict):
        """Replay an ALLOWED verdict's request through the connector Engine: OBSERVE/SHADOW with the executor disabled and never
        built; a verified LIVE verdict (C0) goes to the operator connector instead (_submit_live)."""
        if verdict['result'] != 'ALLOWED' or not verdict.get('connector_request'):
            return None
        req = verdict['connector_request']
        if verdict.get('effective_mode') == LIVE_MODE or req.get('requested_mode') == LIVE_MODE:
            return self._submit_live(verdict)
        mode = req['requested_mode']
        if mode not in SUBMIT_MODES or verdict['effective_mode'] not in SUBMIT_MODES:
            raise GovernanceRefused(C0_REFUSAL)
        d = os.path.join(self.state_dir, 'connector', mode.lower())
        os.makedirs(d, mode=0o700, exist_ok=True)
        cfgp = os.path.join(d, 'connector.json')
        conf = {'schema': eng.CONFIG_SCHEMA, 'mode': mode, 'principal': self.cfg['principal'],
                'executor': {'enabled': False, 'kind': 'kubectl'}}
        # A product target (never an experiment world: those stay grant-only in the Engine) is assessed by the Engine's own checks
        # of the operator-pinned adopted policy, when the config names one. Without shadow_policy nothing changes.
        sp = self.cfg.get('shadow_policy')
        assessed = bool(sp) and not pol.WORLD_NS_RE.fullmatch(str((req.get('target') or {}).get('namespace')))
        if assessed:
            conf.update(policy_path=sp['path'], policy_sha256=sp['sha256'])
        if os.path.exists(cfgp):
            os.chmod(cfgp, 0o600)
            os.unlink(cfgp)
        fd = os.open(cfgp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, 'w') as f:
            json.dump(conf, f)
        conflicts = eng.Conflicts(v1_lock=os.path.join(d, 'none-v1.lock'), v2_lock=os.path.join(d, 'none-v2.lock'),
                                  v2_store=os.path.join(d, 'none-v2store'), lock_holders=lambda p: [])
        before = NoExecutor.calls
        e = eng.Engine(os.path.join(d, 'state'), cfgp, cluster=None, executor_factory=NoExecutor(), conflicts=conflicts,
                       clock=self.clock)
        try:
            resp = e.handle(req, self.cfg['principal'])
            kinds = [x['kind'] for x in e.audit.entries]
            audit_head = e.audit.head
        finally:
            e.close()
        calls = NoExecutor.calls - before
        executed = bool(resp.get('execution_record')) or any(k in kinds for k in ('EXECUTION_STARTED', 'EXECUTION'))
        rec = {'mode': mode, 'status': resp['status'], 'final_outcome': resp['final_outcome'],
               'would_execute': resp.get('would_execute'), 'reasons': [r['code'] for r in resp['reasons']],
               'response_sha256': common.sha256_obj(resp), 'connector_audit_head': audit_head,
               'executor_factory_calls': calls, 'executed': executed}
        if assessed:
            rec.update(policy=resp.get('policy'),
                       checks=[{k: c.get(k) for k in ('check', 'ok', 'class')} for c in resp.get('checks') or []])
        self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'], connector=rec)
        if calls or executed or (resp.get('mode') or {}).get('effective') not in SUBMIT_MODES:
            raise GovernanceRefused('SAFETY VIOLATION: the connector executed or built an executor: %s' % rec)
        return rec

    def govern(self, decision, trace=None, approval_ref=None, live_dir=None):
        v = self.evaluate(decision, trace, approval_ref, live_dir=live_dir)
        if v.get('idempotent_replay'):  # never resubmitted; an interrupted live submission is reconciled from the connector
            return {'verdict': v, 'connector': self.reconcile(v)}
        c = None if v.get('disposition') == 'DUPLICATE_OF_ALLOWED' else self.submit(v)
        return {'verdict': v, 'connector': c}


SEQ_GOV_SCHEMA = 'odys.governance.sequence.v1'
_DEC_RE = re.compile(r'^decision (\d+)[ :]')


def load_sequence_dir(d):
    """(sequence, [decision], [trace]) from a lane-A sequence directory: sequence.json + d000/, d001/, ... each holding
    decision.json and trace.json. The decision order is the sequence's own index order."""
    seq = common.read_json(os.path.join(d, 'sequence.json'))
    n = len(seq.get('decisions') or []) if isinstance(seq, dict) else 0
    decs, trs = [], []
    for i in range(n):
        sub = os.path.join(d, 'd%03d' % i)
        decs.append(common.read_json(os.path.join(sub, 'decision.json')))
        trs.append(common.read_json(os.path.join(sub, 'trace.json')) if os.path.isfile(os.path.join(sub, 'trace.json')) else None)
    return seq, decs, trs


def sequence_problems_by_decision(seq, decisions):
    """{index: [problems]} from contracts sequence_rules (problems(seq)) and sequence_problems(seq, decisions). A problem that names
    no decision (the sequence record itself, a count mismatch) applies to every decision: the chain is not trustworthy."""
    p = ['sequence: %s' % x for x in oc.problems(seq)] if isinstance(seq, dict) else ['sequence: not a record']
    try:
        p += oc.sequence_problems(seq, decisions)
    except (KeyError, TypeError, ValueError, AttributeError) as e:
        p.append('sequence: cannot be cross-checked with its decisions (%s: %s)' % (type(e).__name__, e))
    out = {i: [] for i in range(len(decisions))}
    for x in p:
        m = _DEC_RE.match(x)
        targets = [int(m.group(1))] if m and int(m.group(1)) in out else list(out)
        for i in targets:
            out[i].append(x)
    return out


def govern_sequences(state_dir, items, config=None, approvals=None, write_root=None):
    """Govern every decision of every sequence with ONE Governor ledger, in global decided_at order (one ledger, one clock that
    never runs backwards across episodes), the injected replay clock = each decision's decided_at + 1 s.

    items      [{'sequence': seq, 'decisions': [d0, d1, ...], 'traces': [t0, t1, ...] or None}]  (load_sequence_dir order)
    config     governance config (default SEQUENCE_CONFIG); AUTO_RECOVER is refused by load_config
    approvals  {decision_id or idempotency_key: approval_ref} human approvals (verified by connector policy.verify_approval:
               approver, binding to this decision, expiry, one use)
    write_root when given, <write_root>/<episode_ref>/governance-seq/dNNN/VERDICT.json (+ CONNECTOR.json) and
               <write_root>/<episode_ref>/governance-seq/SEQUENCE-GOVERNANCE.json are written once
    Returns {'episodes': {episode_ref: SEQUENCE-GOVERNANCE record}, 'executor_factory_calls': n}."""
    approvals = approvals or {}
    flat = []
    for it in items:
        seq, decs = it['sequence'], it['decisions']
        trs = it.get('traces') or [None] * len(decs)
        sp = sequence_problems_by_decision(seq, decs)
        ep = seq.get('episode_ref') if isinstance(seq, dict) else None
        for i, d in enumerate(decs):
            try:
                t0 = ts(d['decided_at'])
            except (KeyError, TypeError, ValueError, AttributeError):
                t0 = None   # contract-invalid: governed (and refused) right after its predecessor
            flat.append((t0, str(ep), i, d, trs[i], sp[i], seq))
    last = {}
    for k, x in enumerate(flat):    # an unreadable decided_at inherits its predecessor's, so the order stays total
        if x[0] is None:
            flat[k] = (last.get(x[1], 0.0),) + x[1:]
        last[x[1]] = flat[k][0]
    flat.sort(key=lambda x: (x[0], x[1], x[2]))
    clock = [0.0]
    before = NoExecutor.calls
    per = {}
    with Governor(state_dir, SEQUENCE_CONFIG if config is None else config, clock=lambda: clock[0]) as g:
        for t0, ep, i, d, t, sp, seq in flat:
            clock[0] = max(clock[0], t0 + 1)
            act = selected_action(d) if isinstance(d, dict) else None
            ref = (approvals.get(d.get('decision_id')) if isinstance(d, dict) else None) or \
                (act and approvals.get(act.get('idempotency_key')))
            v = g.evaluate(d, t, ref, sequence_problems=sp)
            c = None if v.get('idempotent_replay') or v.get('disposition') == 'DUPLICATE_OF_ALLOWED' else g.submit(v)
            per.setdefault(ep, {'seq': seq, 'rows': []})['rows'].append((i, v, c))
            if write_root:
                dd = os.path.join(write_root, ep, 'governance-seq', 'd%03d' % i)
                os.makedirs(dd, exist_ok=True)
                common.write_once(os.path.join(dd, 'VERDICT.json'), v)
                if c is not None:
                    common.write_once(os.path.join(dd, 'CONNECTOR.json'), c)
        head = g.ledger.head
    calls = NoExecutor.calls - before
    out = {}
    for ep, x in per.items():
        rows = sorted(x['rows'], key=lambda r: r[0])
        decs = [{'index': i, 'decision_id': v['decision_id'], 'decision_sha256': v['decision_sha256'], 'result': v['result'],
                 'disposition': v.get('disposition'), 'action': v['action'], 'refusals': [r['rule'] for r in v['refusals']],
                 'refusal_details': [r['detail'] for r in v['refusals']], 'duplicate_of': v.get('duplicate_of'),
                 'approval_request': v.get('approval_request'), 'verdict_sha256': v['content_sha256'], 'ledger': v['ledger'],
                 'connector': c and {k: c[k] for k in ('mode', 'status', 'final_outcome', 'executor_factory_calls', 'executed')}}
                for i, v, c in rows]
        keys = {}
        for r in decs:
            k = (r['action'] or {}).get('idempotency_key')
            if k:
                e = keys.setdefault(k, {'idempotency_key': k, 'kind': r['action']['kind'], 'target': r['action']['target'],
                                        'recommended_by': [], 'allowed_by': None, 'final_result': None, 'refusal_rules': []})
                e['recommended_by'].append(r['index'])
                if r['disposition'] == 'ACTION_ALLOWED' and e['allowed_by'] is None:
                    e['allowed_by'] = r['index']
                e['final_result'] = 'ALLOWED' if e['allowed_by'] is not None else 'REFUSED'
                e['refusal_rules'] = sorted(set(e['refusal_rules']) | set(r['refusals']))
        disp = {}
        for r in decs:
            disp[r['disposition']] = disp.get(r['disposition'], 0) + 1
        seq = x['seq']
        rec = common.stamp({
            'schema': SEQ_GOV_SCHEMA, 'episode_ref': ep, 'sequence_id': seq.get('sequence_id') if isinstance(seq, dict) else None,
            'sequence_sha256': (seq.get('seal') or {}).get('content_sha256') if isinstance(seq, dict) else None,
            'data_state': seq.get('data_state') if isinstance(seq, dict) else None, 'decisions': decs,
            'actions': sorted(keys.values(), key=lambda e: e['recommended_by'][0]),
            'counts': {'decisions': len(decs), 'recommendations': sum(1 for r in decs if r['action']),
                       'distinct_actions': len(keys), 'tokens_consumed': disp.get('ACTION_ALLOWED', 0),
                       'connector_submissions': sum(1 for r in decs if r['connector']),
                       'duplicates_collapsed': disp.get('DUPLICATE_OF_ALLOWED', 0),
                       'approval_requests_opened': sum(1 for r in decs if (r['approval_request'] or {}).get('new')),
                       'dispositions': disp},
            'policy': rows[0][1]['policy'], 'ledger_head': head, 'executor_factory_calls_run': calls,
            'execution': 'NEVER: C0 is not implemented; OBSERVE/SHADOW only; every Brain action is hypothetical'})
        out[ep] = rec
        if write_root:
            common.write_once(os.path.join(write_root, ep, 'governance-seq', 'SEQUENCE-GOVERNANCE.json'), rec)
    if calls:
        raise GovernanceRefused('SAFETY VIOLATION: %d executor factory calls while governing sequences' % calls)
    return {'episodes': out, 'executor_factory_calls': calls}


def mission_control_projection(v, cfg, allowed, now):
    """Mission Control odys.policy.evaluation.v1 + odys.safety.budget.v1 views of a verdict (their schemas, no extra fields)."""
    br = cfg['blast_radius']
    inwin = [a for a in allowed if now - a['ts'] < br['window_s']]
    used = sum(a['blast_radius']['services'] for a in inwin)
    pods = sum(a['blast_radius']['pods'] for a in inwin)
    pe = {'decision_id': str(v['decision_id']), 'policy_id': cfg['policy_id'],
          'rules': [{'rule_id': r['rule'], 'result': r['result']} for r in v['rules']],
          'blast_radius_budget': {'limit': br['max_services'], 'used': used}}
    w = {'from_s': now - br['window_s'], 'to_s': now}
    budgets = [{'budget_id': '%s:services' % cfg['policy_id'], 'scope': 'blast_radius.services', 'limit': br['max_services'],
                'consumed': used, 'window': w},
               {'budget_id': '%s:pods' % cfg['policy_id'], 'scope': 'blast_radius.pods', 'limit': br['max_pods'], 'consumed': pods,
                'window': w}]
    return {'odys.policy.evaluation.v1': pe, 'odys.safety.budget.v1': budgets}


OPERATION_SCHEMA = 'odys.live-operation.v1'
OPERATIONS_LOG = 'LIVE-OPERATIONS.jsonl'
OPERATION_STATEMENT = ('Operational record of one governed LIVE decision, projected read-only from the governance state: what was '
                       'observed, decided, authorized, submitted and measured. A recovery measured after an action is not proof '
                       'that the action caused it. This is not an evaluator truth record, and it authorizes nothing.')


def _executed_modules():
    if __package__ in (None, ''):
        from v2 import decision_eval_executed as dx, executed_recovery as er  # noqa: E402
    else:
        from . import decision_eval_executed as dx, executed_recovery as er
    return dx, er


def verified_ledger(state_dir):
    """The entries of a governance state's ledger, read without a lock, the chain checked on exactly the entries read."""
    p = os.path.join(state_dir, LEDGER)
    if not os.path.isfile(p) or os.path.islink(p):
        raise GovernanceRefused('no governance ledger at %s' % p)
    try:
        led = eng.AuditLog(p)
    except eng.EngineRefused as e:
        raise GovernanceRefused('governance ledger does not verify: %s' % e)
    # No lock is held, so a writer may append between AuditLog's chain check and its read: the chain is checked again on
    # exactly the entries read, and nothing outside it is projected.
    prev = eng.GENESIS
    for n, e in enumerate(led.entries, 1):
        if not isinstance(e, dict) or e.get('seq') != n or e.get('prev') != prev or \
                common.sha256_obj({k: x for k, x in e.items() if k != 'sha256'}) != e.get('sha256'):
            raise GovernanceRefused('governance ledger entry %d does not chain (changed while it was read)' % n)
        prev = e['sha256']
    return led.entries


def live_operations(state_dir):
    """The odys.live-operation.v1 records of every LIVE-authorized verdict of a governance state, in ledger order. Read-only:
    no lock, no write; the ledger chain, every verdict stamp and every recorded measurement must verify (GovernanceRefused)."""
    dx, er = _executed_modules()
    entries = verified_ledger(state_dir)
    later = {}
    for e in entries:
        ref = e.get('verdict_ref')
        if e['kind'] != 'VERDICT' and isinstance(ref, dict):
            later.setdefault((ref.get('seq'), ref.get('sha256')), []).append(e)
    out = []
    for e in entries:
        if e['kind'] != 'VERDICT' or 'live_authority' not in e['verdict']:
            continue
        if not common.verify_stamp(e['verdict']):
            raise GovernanceRefused('the verdict at ledger seq %d does not verify' % e['seq'])
        out.append(_operation(len(out) + 1, e['verdict'], {'seq': e['seq'], 'sha256': e['sha256']},
                              later.get((e['seq'], e['sha256']), []), state_dir, dx, er))
    return out


def _operation(seq, v, ref, entries, state_dir, dx, er):
    la, act = v['live_authority'], v.get('action') or {}
    src = la.get('observation_source') or {}
    by = {k: [x for x in entries if x['kind'] == k] for k in ('CONNECTOR_SUBMITTING', 'CONNECTOR', 'CONNECTOR_REFUSED',
                                                              'CONNECTOR_INDETERMINATE', 'OUTCOME')}
    conn, outs = by['CONNECTOR'], by['OUTCOME']
    if len(conn) > 1 or len(outs) > 1 or (outs and not conn):
        raise GovernanceRefused('ledger seq %d: not one connector answer and at most one outcome' % ref['seq'])
    x = {'state': 'NOT_SUBMITTED', 'status': None, 'final_outcome': None, 'executed': False, 'execution_receipt_sha256': None,
         'connector_rule_codes': [], 'problems': [], 'reconciled': False}
    if conn:
        c = conn[0]['connector']
        x.update(state='ANSWERED', status=c['status'], final_outcome=c.get('final_outcome'), executed=bool(c.get('executed')),
                 execution_receipt_sha256=(c.get('execution_receipt') or {}).get('sha256'),
                 connector_rule_codes=[str(r) for r in c.get('reasons') or []], reconciled=bool(conn[0].get('reconciled_from_connector_audit')))
    elif by['CONNECTOR_REFUSED']:
        x.update(state='REFUSED', problems=[str(r) for r in by['CONNECTOR_REFUSED'][-1].get('problems') or []])
    elif by['CONNECTOR_INDETERMINATE']:
        x.update(state='INDETERMINATE', executed=None, problems=[str(by['CONNECTOR_INDETERMINATE'][-1].get('why'))])
    elif by['CONNECTOR_SUBMITTING']:
        x.update(state='SUBMITTED_UNANSWERED', executed=None)
    o = {'state': 'NOT_APPLICABLE', 'outcome': None, 'recovery_s': None, 'measurement_sha256': None, 'evidence': None, 'reasons': []}
    att = {'status': 'NOT_APPLICABLE_NOT_EXECUTED', 'recovery_followed_action': False, 'brain_credited_for_recovery': False}
    if x['executed']:
        o['state'], att['status'] = 'PENDING', 'PENDING_MEASUREMENT'
    if outs:
        sha = str((outs[0]['outcome'].get('measurement') or {}).get('sha256'))
        rp = os.path.join(state_dir, er.RECORDS, sha + '.json')
        rec = common.read_json(rp) if SHA_RE.fullmatch(sha) and os.path.isfile(rp) and not os.path.islink(rp) else None
        idn = (rec or {}).get('identity') or {}
        if (not isinstance(rec, dict) or not common.verify_stamp(rec) or rec.get('content_sha256') != sha
                or idn.get('decision_sha256') != v['decision_sha256'] or idn.get('verdict_ledger') != ref
                or (idn.get('execution_receipt') or {}).get('sha256') != x['execution_receipt_sha256']):
            raise GovernanceRefused('ledger seq %d: the recorded measurement %s does not verify or is not this execution\'s'
                                    % (ref['seq'], sha[:12]))
        ev = rec.get('evidence') or {}
        rv = (rec.get('recovery') or {}).get('value') if rec['outcome'] == 'RECOVERED' else None
        o.update(state=rec['status'], outcome=rec['outcome'], recovery_s=rv, measurement_sha256=sha, reasons=list(rec['reasons']),
                 evidence={k: ev.get(k) for k in ('stage_sums_sha256', 'export_sha256', 'summary_sha256')})
        x['final_outcome'] = outs[0]['outcome'].get('final_outcome')
        a = dx.score_attribution(rec)  # no evaluator truth: the operational attribution status only
        att.update(status=a['verdict'], recovery_followed_action=a['recovery_followed_action'])
    return common.stamp({
        'schema': OPERATION_SCHEMA, 'seq': seq, 'operation_ref': v['decision_id'], 'data_state': v['data_state'],
        'statement': OPERATION_STATEMENT,
        'observation': {'sha256': la.get('observation_sha256'), 'episode_ref': src.get('episode_ref'), 'file': src.get('file'),
                        'window': src.get('window'), 'evidence_cutoff': la.get('evidence_cutoff'),
                        'trace_sha256': la.get('trace_sha256')},
        'decision': {'decision_id': v['decision_id'], 'decision_sha256': v['decision_sha256'], 'incident_id': v.get('incident_id'),
                     'action': {'kind': act.get('kind'), 'target': act.get('target')} if act else None},
        'governance': {'verdict_sha256': v['content_sha256'], 'ledger': ref, 'result': v['result'],
                       'effective_mode': v['effective_mode'], 'evaluated_at': v['evaluated_at'],
                       'authorized_by': la.get('authorized_by'), 'cluster_context': la.get('cluster_context'),
                       'namespace': la.get('namespace'), 'approval_supplied': v.get('approval_sha256') is not None,
                       'live_authority_sha256': common.sha256_obj(la)},
        'execution': x, 'outcome': o, 'attribution': att})


def _operations(a):
    """`operations`: write the odys.live-operation.v1 records of a governance state to a new directory (NNNN/OPERATION.json, each
    bound by sha256 to a LIVE-OPERATIONS.jsonl line) for Mission Control --live-operations. Never overwrites; reads no lock."""
    try:
        recs = live_operations(a.state)
        state, out = os.path.realpath(a.state), os.path.realpath(a.out)
        if out == state or out.startswith(state + os.sep):
            raise GovernanceRefused('%s lies inside the governance state %s: the projection never writes there' % (a.out, a.state))
        if os.path.islink(a.out):
            raise GovernanceRefused('%s is a link: a projection is written to a new directory, never through a link' % a.out)
        if os.path.lexists(a.out) and (not os.path.isdir(a.out) or os.listdir(a.out)):
            raise GovernanceRefused('%s exists and is not empty: a projection is written once, to a new directory' % a.out)
        os.makedirs(a.out, mode=0o700, exist_ok=True)
        lines = []
        for r in recs:
            rel = '%04d/OPERATION.json' % r['seq']
            os.makedirs(os.path.join(a.out, '%04d' % r['seq']), mode=0o700)
            common.write_once(os.path.join(a.out, rel), r)
            lines.append({'seq': r['seq'], 'operation': rel, 'sha256': common.sha256_file(os.path.join(a.out, rel))})
        with open(os.path.join(a.out, OPERATIONS_LOG), 'x') as f:
            f.writelines(json.dumps(x, sort_keys=True) + '\n' for x in lines)
    except (GovernanceRefused, OSError, ValueError, KeyError, TypeError) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    print(json.dumps({'operations': len(lines), 'out': a.out}, sort_keys=True))
    return 0


def _outcome(a):
    """`outcome` (C1 live only): measure the one executed action of a governed LIVE decision on its sealed-stage telemetry,
    record the outcome once (executed_recovery.measure_and_record -> record_outcome) and write its executed-action evaluation
    (decision_eval_executed) on the evaluator plane. Nothing is retried or executed; a pending measurement records nothing."""
    if __package__ in (None, ''):
        from v2 import decision_eval as de, decision_eval_executed as dx, executed_recovery as er  # noqa: E402
    else:
        from . import decision_eval as de, decision_eval_executed as dx, executed_recovery as er
    G = er.gv  # one module identity for Governor, binding and refusals, however this file was started
    try:
        de._assert_evaluator_path(a.eval_dir)
        dec, cfg = common.read_json(a.decision), common.read_json(a.config)
        live = (G.load_config(cfg) or {}).get('live')
        if not live:
            raise G.GovernanceRefused('an outcome needs the operator live authorization (the --config live block)')
        binding = G.operator_binding(a.connector_state, a.connector_config, live['connector_config_sha256'])
        with G.Governor(a.state, cfg, clock=eng.now, connector=binding) as gov:
            if not isinstance(dec, dict):
                raise G.GovernanceRefused('the decision is not a sealed decision record')
            v = gov.by_sha.get((dec.get('seal') or {}).get('content_sha256'))
            conn = [e for e in gov.ledger.entries if e['kind'] == 'CONNECTOR' and v and e.get('verdict_ref') == v['ledger']]
            if len(conn) != 1:
                raise G.GovernanceRefused('the governance ledger holds no single connector record of this decision\'s verdict')
            done = [e['outcome'] for e in gov.ledger.entries if e['kind'] == 'OUTCOME' and e.get('verdict_ref') == v['ledger']]
            if done:  # recorded once already: evaluate the persisted measurement it names, never measure or record again
                sha = str((done[0].get('measurement') or {}).get('sha256'))
                if not SHA_RE.fullmatch(sha):
                    raise G.GovernanceRefused('the recorded outcome names no executed-recovery measurement')
                out = {'record': common.read_json(os.path.join(gov.state_dir, er.RECORDS, sha + '.json')), 'outcome': done[0]}
            else:
                out = er.measure_and_record(gov, dec, v, conn[0]['connector'], a.stage_dir)
            rec, path = out['record'], None
            if out['outcome'] is not None:
                path = dx.write(a.eval_dir, dx.evaluate_executed(gov, dec, v, rec))
    except (G.GovernanceRefused, er.MeasurementRefused, de.Refused, OSError, ValueError, KeyError, TypeError,
            AttributeError) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    print(json.dumps({'status': rec['status'], 'outcome': rec['outcome'], 'reasons': rec['reasons'],
                      'measurement_sha256': rec['content_sha256'] if path else None, 'evaluation': path,
                      'connector_final_outcome': (out['outcome'] or {}).get('final_outcome')}, indent=1, sort_keys=True))
    return 0 if path else 5


def _policy(a):
    """The existing connector policy lifecycle as commands: nothing is applied and no cluster is read."""
    try:
        if a.cmd == 'policy-draft':
            if os.path.lexists(a.out):
                raise pol.PolicyRefused('%s exists: a draft is written once' % a.out)
            with open(a.decision_text) as f:
                text = f.read()
            rec = pol.draft(os.path.abspath(a.delegation), {'ref': a.decision_ref, 'text': text}, common.read_json(a.body))
            common.write_once(a.out, rec)
            print(json.dumps({'draft': a.out, 'content_sha256': rec['content_sha256'],
                              'next': 'an independent review whose first line is VERDICT: NO BLOCKER and which names this '
                                      'content_sha256, then policy-adopt'}, indent=1, sort_keys=True))
            return 0
        if a.cmd == 'policy-adopt':
            path = pol.adopt(common.read_json(a.draft), os.path.abspath(a.review), a.out_dir)
            print(json.dumps({'policy': path, 'content_sha256': common.read_json(path)['content_sha256']}, indent=1, sort_keys=True))
            return 0
        path = os.path.abspath(a.policy)
        if a.rbac_out and os.path.lexists(a.rbac_out):
            raise pol.PolicyRefused('%s exists: the RBAC manifest is written once' % a.rbac_out)
        rec, problems = pol.load(path, a.sha256)
        rbac = None if problems else pol.rbac_manifest(rec)
        doc = {'adopted': not problems, 'problems': problems, 'policy': pol.sanitized(rec, problems),
               'executor_rbac_sha256': None if problems else hashlib.sha256(rbac.encode()).hexdigest(),
               'governance_config': None if problems else {'shadow_policy': {'path': path, 'sha256': rec['content_sha256']}}}
        if a.rbac_out and rbac is not None:   # GENERATED ONLY: reviewed and applied out of band by a cluster admin, never here
            fd = os.open(a.rbac_out, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, 'O_NOFOLLOW', 0), 0o444)
            with os.fdopen(fd, 'w') as f:
                f.write(rbac)
            doc['rbac_manifest'] = a.rbac_out
        print(json.dumps(doc, indent=1, sort_keys=True))
        return 0 if not problems else 3
    except (pol.PolicyRefused, OSError, ValueError) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


def main(argv=None):
    ap = argparse.ArgumentParser(description='ODYS governance: decision.v2 -> verdict -> connector (OBSERVE/SHADOW only)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    g = sub.add_parser('govern', allow_abbrev=False)
    g.add_argument('--state', required=True)
    g.add_argument('--decision', required=True)
    g.add_argument('--trace')
    g.add_argument('--config')
    g.add_argument('--clock', type=float, help='injected epoch seconds (default: the decision decided_at + 1 s, replay)')
    g.add_argument('--approval')
    g.add_argument('--connector-state', help='C0 live only: the operator connector Engine state directory (absolute)')
    g.add_argument('--connector-config', help='C0 live only: the operator connector config (absolute, operator 0600), the '
                                              'exact bytes the --config live block pins')
    g.add_argument('--live-dir', help='C0 live only: the Arena live-lane episode directory <live.lane_root>/<episode-id> holding '
                                      'the sealed BrainView the decision binds (inputs.brainview_sha256)')
    q = sub.add_parser('govern-sequences', help='one ledger over every decision of the given sequence directories')
    q.add_argument('--state', required=True)
    q.add_argument('--sequence-dir', action='append', required=True, help='sequence.json + d000/, d001/, ... (repeatable)')
    q.add_argument('--write-root', help='write <root>/<episode_ref>/governance-seq/...')
    q.add_argument('--config')
    q.add_argument('--approvals', help='JSON {decision_id or idempotency_key: approval_ref}')
    o = sub.add_parser('outcome', allow_abbrev=False, help='C1 live only: measure, record once and evaluate the executed action '
                                                         'of one governed LIVE decision')
    for opt in ('--state', '--decision', '--config', '--connector-state', '--connector-config'):
        o.add_argument(opt, required=True)
    o.add_argument('--stage-dir', required=True, help='the sealed stage (prometheus-export/) of the action target namespace')
    o.add_argument('--eval-dir', required=True, help='evaluator-plane directory for the odys.decision-eval.executed.v1 record')
    p = sub.add_parser('operations', allow_abbrev=False, help='read-only: write the odys.live-operation.v1 records of a '
                                                               'governance state for Mission Control --live-operations')
    p.add_argument('--state', required=True)
    p.add_argument('--out', required=True, help='a new (or empty) directory')
    # the connector's remediation-policy lifecycle (connector/policy.py): draft, adopt with an independent review, check
    pd = sub.add_parser('policy-draft', allow_abbrev=False, help='a DRAFT remediation policy from a body, written once')
    for opt, h in (('--delegation', 'the operator delegation message (hashed into the draft)'),
                   ('--decision-ref', 'the reference of the operator decision'),
                   ('--decision-text', 'a file holding the operator decision, quoted verbatim'),
                   ('--body', 'the policy body (JSON)'), ('--out', 'the draft record to write (must not exist)')):
        pd.add_argument(opt, required=True, help=h)
    pa = sub.add_parser('policy-adopt', allow_abbrev=False, help='ADOPT a draft: needs the independent review naming it')
    for opt in ('--draft', '--review', '--out-dir'):
        pa.add_argument(opt, required=True)
    pc = sub.add_parser('policy-check', allow_abbrev=False, help='does an adopted policy bind, and how governance pins it')
    pc.add_argument('--policy', required=True)
    pc.add_argument('--sha256', help='the content_sha256 the operator pins')
    pc.add_argument('--rbac-out', help='a new file: the generated least-privilege executor RBAC manifest (never applied here)')
    a = ap.parse_args(argv)
    if a.cmd in ('policy-draft', 'policy-adopt', 'policy-check'):
        return _policy(a)
    if a.cmd == 'outcome':
        return _outcome(a)
    if a.cmd == 'operations':
        return _operations(a)
    if a.cmd == 'govern-sequences':
        items = []
        for d in a.sequence_dir:
            seq, decs, trs = load_sequence_dir(d)
            items.append({'sequence': seq, 'decisions': decs, 'traces': trs})
        res = govern_sequences(a.state, items, common.read_json(a.config) if a.config else None,
                               common.read_json(a.approvals) if a.approvals else None, a.write_root)
        print(json.dumps({ep: r['counts'] for ep, r in res['episodes'].items()}, indent=1, sort_keys=True))
        print('executor_factory_calls %d' % res['executor_factory_calls'])
        return 0
    dec = common.read_json(a.decision)
    tr = common.read_json(a.trace) if a.trace else None
    cfg = common.read_json(a.config) if a.config else None
    binding = None
    try:
        if a.connector_state or a.connector_config or a.live_dir:  # C0: only explicit operator options and authorization
            if not (a.connector_state and a.connector_config and a.live_dir):
                raise GovernanceRefused('a live submission needs --connector-state, --connector-config and --live-dir together')
            if a.clock is not None:
                raise GovernanceRefused('a live submission runs on the wall clock: an injected (replay) --clock is refused')
            live = (load_config(cfg) or {}).get('live')
            if not live:
                raise GovernanceRefused('the connector options need the operator live authorization (the --config live block)')
            binding = operator_binding(a.connector_state, a.connector_config, live['connector_config_sha256'])
            clock = eng.now  # the connector's clock: a live submission never runs on an injected (replay) time
        else:
            t = a.clock if a.clock is not None else ts(dec['decided_at']) + 1
            clock = lambda: t  # noqa: E731
        with Governor(a.state, cfg, clock=clock, connector=binding) as gov:
            out = gov.govern(dec, tr, a.approval, live_dir=a.live_dir)
    except GovernanceRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    v = out['verdict']
    print(json.dumps({'result': v['result'], 'refusals': [(r['rule'], r['detail']) for r in v['refusals']], 'action': v['action'],
                      'effective_mode': v['effective_mode'], 'connector': out['connector']}, indent=1, sort_keys=True))
    return 0 if v['result'] == 'ALLOWED' else 4


if __name__ == '__main__':
    sys.exit(main())
