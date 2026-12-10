"""ODYS governed remediation: odys.decision.v2 -> governance verdict (ALLOWED | REFUSED) -> the one connector Engine.

Every limit comes from the one remediation policy (connector/policy.py, factory/policy/remediation-policy.json); the
governance config only names the Brain principal, the world namespace template and, for live use, the Arena live-lane root.
Governance is the stateful layer between a sealed decision and a brain-request.v1. Its rules:
  CONTRACT_VALID      the decision (and its trace, when given) passes contracts/odys_contracts.py, seal included;
  POLICY_VALID        the remediation policy loads and validates (read on every evaluation: an edit applies at once);
  MODE_ALLOWED        the decision asks for OBSERVE or SHADOW (a Brain never asks for execution: the policy mode decides).
                      Effective mode: OBSERVE when the policy mode is observe or the decision asks for OBSERVE; AUTO_RECOVER
                      for a LIVE decision through a connector binding whose LIVE_AUTHORITY passes; SHADOW otherwise;
  DECISION_TTL        now - decided_at <= global.decision_ttl_s, decided_at not beyond global.clock_skew_s;
  ACTION_ALLOWED      the selected action is in the policy;
  TARGET_RESOLVABLE   the action maps onto a valid brain-request.v1 in the world namespace (connector schemas.validate_request);
  ROLLOUT_EVIDENCE    a rollout-type action (rollback) needs the decision's own rollout evidence for the workload it targets:
                      explanation.bundle deploy risk HIGH or MEDIUM and its ROLLOUT gate PASS (no bundle: refused);
  ACTION_BASIS        a non-escalate action needs the decision's explanation.bundle action basis RULE_EVIDENCE (evidence grade
                      STRONG or MODERATE). Model authority is capped at ADVISE in v1 (MODEL_LEVEL_CAP): a MODEL_AUTHORITY
                      basis (ACT_LOW streams) is refused whatever the pinned file records, after its provenance checks, so a
                      model stream is never the basis of an action on its own; a model never triggers a HIGH action (no
                      bundle: refused);
  ACTION_DEDUP        no ALLOWED action with the same incident, kind and target within the action's (or global) dedup_window_s;
  TOKEN_BUCKET_ACTION one token from the action's token_bucket, refilled deterministically from the injected clock;
  TOKEN_BUCKET_GLOBAL one token from global.token_bucket;
  BLAST_RADIUS        declared services/pods (>= 1 service for a non-escalate action) plus the window's ALLOWED usage within
                      global.blast_radius;
  COOLDOWN            no ALLOWED action on the same target in the same world within the action's cooldown_s (the key is
                      (world namespace, target): every world reuses the workload names; a recorded verdict's world is its own
                      connector request's namespace, and one that names none matches no new world);
  COOLDOWN_GLOBAL     no ALLOWED non-escalate action anywhere within global.cooldown_s;
  APPROVAL_REQUIRED   a HIGH action (policy tier; rollback, terminate_db_connections and load_shed are always HIGH) needs an
                      unexpired, unused APPROVED record bound to its decision hash (connector/approvals.py). When every other
                      rule passes, governance opens the approval request (`pending`; Mission Control shows it); with --approve-high auto
                      (the flag is the only source of that setting) it records "auto-approved by campaign
                      configuration" with the decision hash instead of waiting.
Revision-2 decisions (expires_at / sequence / candidate_actions[].idempotency_key) add DECISION_EXPIRES_AT, SEQUENCE_VALID,
SERVICE_BUDGET (config service_budget) and idempotency (DUPLICATE_OF_ALLOWED: one action, not N; REPEAT_OF_REFUSED).
Every rule is evaluated; a REFUSED verdict lists every failed rule with the values that triggered it. State (tokens, budgets,
cooldowns, dedup, used approvals) changes only on ALLOWED, and back on RELEASED (live, below). A decision with no selected
action is ALLOWED with action null.

State: GOVERNANCE-LEDGER.jsonl, hash-chained (connector engine.AuditLog), rebuilt and verified on open, under an exclusive
flock on GOVERNANCE.lock (single writer). Every decision, verdict, connector action, outcome and evaluation is also appended to
the learning store (learning.Store, LEARNING.jsonl in the state). The clock is injected; nothing here reads the wall clock.

Submission without a connector binding (replay, sequences, observe): the request is assessed by the connector Engine in-process
in OBSERVE/SHADOW with an executor factory that refuses and counts (NoExecutor). A non-zero count or any EXECUTION entry is a
safety violation and raises.

Live (a ConnectorBinding to the connector Engine state and config, plus the config `live` block {lane_root,
max_evidence_age_s}):
  LIVE_AUTHORITY      evaluated only for a LIVE decision in policy mode auto: the connector config loads (owned 0600/0400) and
                      is the bytes the binding read, its executor runs only pinned kubectl/kubeconfig bytes in an explicit
                      context, it names the STOP latch (factory_store), the target is a world namespace (arena-*), and the
                      evidence is the Arena live lane's own sealed BrainView, the sealed LIVE trace and the decision, each within
                      max_evidence_age_s, with the target workload observed in it. Then effective_mode is AUTO_RECOVER.
  EFFECT_OBSERVED     with a connector binding, a cluster action (not escalate) is refused until the incident's opened_at is
                      global.min_effect_observed_s old: the Engine would BLOCK it (spending one of the action's
                      MAX_LIVE_ATTEMPTS); refused here, nothing is consumed and a later decision is governed.
  submit              a live verdict is accepted only exactly as recorded in the ledger, the authority is re-verified and it goes
                      ONCE to the connector Engine (governed=True), whose flock excludes any other writer. The Engine re-runs
                      the policy (one action per episode, effect observed, namespace ownership, params, blast radius, rollout,
                      capacity, writer locks, STOP, approval of the decision hash), writes the intervention audit, executes,
                      never retries, and governance records the bound receipt (CONNECTOR).
  RELEASED            a BLOCKED answer that started no execution (a rollout in progress, capacity, STOP, a writer lock, ...)
                      releases the verdict: its tokens come back, its approval stays unused, and it holds no dedup, cooldown,
                      blast radius or service budget. A later decision of the incident (or the same one governed again) is
                      evaluated afresh and submitted as attempt n (decision_id + ':a<n>', idempotency_key + '-a<n>'; the
                      decision hash, and so the approval, unchanged), so the Engine assesses it instead of returning its
                      stored answer. Never released: an execution, EXECUTION_INDETERMINATE, EXPIRED, REJECTED, or a block
                      the action cannot outlive in its episode (ONE_ACTION_PER_EPISODE, RESTORATION_UNAVAILABLE).
  RESUBMISSION        a released action is submitted at most MAX_LIVE_ATTEMPTS times per decision hash, RESUBMIT_AFTER_S
                      apart, and only before its first request's issued_at + ttl_s (an approval never outlives that TTL).
  record_outcome      a measurement (executed_recovery) finalizes the execution through Engine.record_outcome (OUTCOME).

  python3 -I -B factory/governance.py govern --state DIR --decision D.json [--trace T.json] [--clock EPOCH]
      [--approve-high auto]
      live: --config C.json (live block) --connector-state /abs/DIR --connector-config /abs/connector.json
            --live-dir <live.lane_root>/<episode-id>   (wall clock, no --clock)
  python3 -I -B factory/governance.py pending
  python3 -I -B factory/governance.py approve <decision_hash> [--reason TEXT]
  python3 -I -B factory/governance.py deny <decision_hash> [--reason TEXT]
  python3 -I -B factory/governance.py approvals-root
The approvals live under ONE root for all of these, the connector Engine and Mission Control's brain server:
ODYS_APPROVALS_DIR, else <local home>/connector/approvals (connector/approvals.py default_root; the local home is
ODYS_LOCAL_HOME, else $XDG_STATE_HOME/odys/local, else ~/.local/state/odys/local). odys-brain-server reads
ODYS_APPROVALS_DIR when --approvals is not given; a launcher passes --approvals "$(governance.py approvals-root)".
"""
import argparse
import copy
import fcntl
import hashlib
import importlib.util
import json
import math
import os
import re
import stat
import sys

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from factory import common  # noqa: E402
    from factory.connector import approvals as appr, engine as eng, executor as ex, policy as pol, schemas  # noqa: E402
else:
    from . import common
    from .connector import approvals as appr, engine as eng, executor as ex, policy as pol, schemas

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
VERDICT_SCHEMA = 'odys.governance.verdict.v1'
CONFIG_SCHEMA = 'odys.governance.config.v2'
POLICY_ID = 'odys-remediation-policy'
DECISION_MODES = ('OBSERVE', 'SHADOW')   # what a Brain decision may ask for; execution is the policy's and the binding's
SUBMIT_MODES = ('OBSERVE', 'SHADOW')     # what governance submits without a connector binding
LIVE_MODE = 'AUTO_RECOVER'               # only a verified LIVE_AUTHORITY through a connector binding
NO_BINDING = 'no connector binding: governance submits OBSERVE/SHADOW only'
LIVE_ACTIONS = schemas.ACTIONS           # the live path takes every action the remediation policy allows (tiers decide)
NON_LIVE_EXECUTION = 'NEVER: no connector binding or not a LIVE decision in policy mode auto; OBSERVE/SHADOW only'
LIVE_EXECUTION = ('GOVERNED_LIVE: submitted once to the connector Engine, which re-runs the remediation policy, conflict, '
                  'ownership, approval and TTL checks and executes only if every one passes')
LIVE_KEYS = ('lane_root', 'max_evidence_age_s')
BINDING = 'GOVERNANCE-BINDING.json'      # in the connector state: the one governance ledger that may submit to it
BINDING_SCHEMA = 'odys.governance.connector-binding.v1'
BRAINVIEW_SCHEMA = 'arena.brainview.v1'  # the sealed observation a decision binds (inputs.brainview_sha256)
# The one LIVE observation producer: the Arena live lane (arena/cmd/arena-gate/brain_live.go, ARENA_BRAIN_LIVE_DIR). Per episode
# <lane_root>/<episode-id>/ it writes each view once (O_EXCL, 0444) and appends one LIVE-INDEX.jsonl line {seq, window, file,
# sha256[, brain_5s {file, sha256}]}; apps/odys-cli/live_observer.py (stand-alone, no binding) and apps/odys-cli/live_loop.py (the
# live remediation loop of `odys run`, with the operator binding) run the Brain on exactly those views.
LANE_INDEX = 'LIVE-INDEX.jsonl'
LANE_VIEW_RE = re.compile(r'live-(\d{4})\.brainview(-5s)?\.json')
LANE_EPISODE_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}')
LANE_INSTANT_RE = re.compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ')
LANE_MAX_BYTES = 64 << 20
LEDGER = 'GOVERNANCE-LEDGER.jsonl'
LOCK = 'GOVERNANCE.lock'
SHA_RE = re.compile(r'[0-9a-f]{64}')
TARGET_RE = re.compile(r'(?:(deployment|statefulset)/)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)')
DEP_RE = re.compile(r'dependency/([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)')

DEFAULT_CONFIG = {'schema': CONFIG_SCHEMA, 'principal': 'odys-brain', 'namespace_template': 'arena-{episode_ref}'}
# Sequences (revision 2): a per-service budget on top of the policy. Two remediating actions per service per hour bounds what one
# incident's reassessments can ask for on one workload even when every action is new (a safety bound, not a tuned number).
SEQUENCE_CONFIG = dict(copy.deepcopy(DEFAULT_CONFIG), service_budget={'window_s': 3600, 'max_actions': 2})
CONFIG_KEYS = ('schema', 'principal', 'namespace_template', 'policy_path', 'service_budget', 'live')
DISPOSITIONS = ('NO_ACTION', 'ACTION_ALLOWED', 'ACTION_REFUSED', 'REPEAT_OF_REFUSED', 'DUPLICATE_OF_ALLOWED', 'REFUSED_UNGOVERNABLE')
# Re-submission after a connector BLOCKED answer (RELEASED): one action (decision hash) goes to the connector at most
# MAX_LIVE_ATTEMPTS times, RESUBMIT_AFTER_S apart (two live views at the 15 s cadence), and only before the first request's
# issued_at + ttl_s. A block the action cannot outlive in its episode is never released.
MAX_LIVE_ATTEMPTS = 5
RESUBMIT_AFTER_S = 30
NON_RETRYABLE_BLOCKS = ('ONE_ACTION_PER_EPISODE', 'RESTORATION_UNAVAILABLE')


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


def _abs(x):
    return isinstance(x, str) and os.path.isabs(x) and os.path.normpath(x) == x


def config_problems(c):
    """Every reason a governance config is unusable ([] = usable)."""
    if not isinstance(c, dict) or c.get('schema') != CONFIG_SCHEMA:
        return ['config schema must be %s (every limit now lives in the remediation policy)' % CONFIG_SCHEMA]
    p = ['unknown key %r' % k for k in sorted(set(c) - set(CONFIG_KEYS) - {'approvals_dir'})]
    if 'approvals_dir' in c:
        p.append('approvals_dir is not configurable: the approvals live under the one approvals root (%s, else '
                 '<local home>/connector/approvals)' % appr.ROOT_ENV)
    if not schemas.REF_ID_RE.fullmatch(str(c.get('principal'))):
        p.append('principal must be an id')
    if '{episode_ref}' not in str(c.get('namespace_template')):
        p.append('namespace_template must contain {episode_ref}')
    if c.get('policy_path') is not None and not _abs(c['policy_path']):
        p.append('policy_path must be an absolute path or absent')
    if 'live' in c:
        lv = c['live']
        if not (isinstance(lv, dict) and sorted(lv) == sorted(LIVE_KEYS) and _abs(lv.get('lane_root'))
                and _pint(lv, 'max_evidence_age_s', 1, 3600)):
            p.append('live must be exactly {lane_root: <the absolute Arena live-lane root, ARENA_BRAIN_LIVE_DIR>, '
                     'max_evidence_age_s: <1..3600>}')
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


ROLLOUT_ACTIONS = ('rollback',)   # rollout-type remediation: refused without the decision's deploy-risk evidence


# earned model authority is bound to the campaign: its record (local_env <store>/campaigns/<id>/CAMPAIGN.json) carries the
# authority the campaign pinned at its start (authority {status PINNED, pin, file_sha256} | COMMITTED_DEFAULT | SHADOW). The
# record and the authority file the Brain read reach governance only as explicit arguments (pipeline run-seq
# --campaign-record, handed by local_env): never from the caller's environment.
DEFAULT_AUTHORITY_PATH = os.path.join(REPO, 'apps', 'odys-models', 'MODEL-AUTHORITY.json')
MODEL_LEVEL_CAP = oc.AUTHORITY_CAP     # v1: the highest model level governance honours (ADVISE); contracts holds the one value
CAMPAIGN_RECORD_SCHEMA = 'odys.local.v1.campaign'          # local_env.CAMPAIGN_SCHEMA
CAMPAIGN_RECORD_NAME = 'CAMPAIGN.json'
CAMPAIGN_PIN_NAME = 'MODEL-AUTHORITY.campaign.json'        # local_env.AUTHORITY_PIN, <post-seal root>/<campaign id>/
EVALUATOR_STATE = ('MODEL-AUTHORITY.json', 'MODEL-AUTHORITY-CHANGES.jsonl')    # <post-seal root>/: the evaluator's files
CAMPAIGN_ID_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$')
MAX_CAMPAIGN_RECORD_BYTES = 1 << 24


def _regular_bytes(path, what):
    """The bytes of `path`, a regular file that is not a symlink (opened O_NOFOLLOW, checked on the open descriptor)."""
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise OSError('%s %s is not a regular file' % (what, path))
        chunks, n = [], 0
        while True:
            b = os.read(fd, 1 << 20)
            if not b:
                break
            n += len(b)
            if n > MAX_CAMPAIGN_RECORD_BYTES:
                raise OSError('%s %s is larger than %d bytes' % (what, path, MAX_CAMPAIGN_RECORD_BYTES))
            chunks.append(b)
        return st, b''.join(chunks)
    finally:
        os.close(fd)


def campaign_authority(record=None, authority_file=None):
    """(sha256 the campaign's MODEL_AUTHORITY basis must rest on, or None, why). record: the campaign record path pipeline
    run-seq was handed (--campaign-record); authority_file: the --authority file the Brain read (None: the committed default
    or SHADOW). Counted only when the record is the CAMPAIGN.json of a local_env campaign directory <store>/campaigns/<id>/
    (a regular file, schema odys.local.v1.campaign, its campaign_id that directory's name) and
      PINNED: its authority.pin is that campaign's own pin <post_seal_root>/<id>/MODEL-AUTHORITY.campaign.json, a read-only
              regular file (no symlink) whose bytes have the recorded file_sha256, and authority_file is that very file (same
              real path, regular, same sha256);
      COMMITTED_DEFAULT: no authority_file (the Brain read the committed default) and no evaluator state under the post-seal
              root (with evaluator state, a campaign never runs the more permissive default).
    None (refused) for everything else: no record, SHADOW, an unreadable or inconsistent record, a record or pin outside its
    campaign, a replay or development run on an arbitrary --authority file."""
    if not record:
        return None, 'no campaign record: earned model authority counts only inside a local_env campaign that pinned it ' \
            '(pipeline run-seq --campaign-record)'
    path = os.path.abspath(record)
    try:
        _, raw = _regular_bytes(path, 'the campaign record')
        rec = json.loads(raw)
        if not isinstance(rec, dict):
            raise ValueError('not a JSON object')
    except (OSError, ValueError) as e:
        return None, 'the campaign record %s is unreadable: %s' % (path, e)
    cid, camp_dir = rec.get('campaign_id'), os.path.dirname(path)
    if os.path.basename(path) != CAMPAIGN_RECORD_NAME or os.path.basename(os.path.dirname(camp_dir)) != 'campaigns' or \
            not isinstance(cid, str) or not CAMPAIGN_ID_RE.match(cid) or os.path.basename(camp_dir) != cid:
        return None, 'the campaign record %s is not the %s of its own campaign directory <store>/campaigns/<campaign_id>/ ' \
            '(campaign_id %r)' % (path, CAMPAIGN_RECORD_NAME, cid)
    if rec.get('schema') != CAMPAIGN_RECORD_SCHEMA:
        return None, 'the campaign record %s has schema %r, not %s' % (path, rec.get('schema'), CAMPAIGN_RECORD_SCHEMA)
    au = rec.get('authority')
    if not isinstance(au, dict):
        return None, 'the campaign record %s has no authority record' % path
    psr = rec.get('post_seal_root')
    if not isinstance(psr, str) or not os.path.isabs(psr):
        return None, 'the campaign record %s names no absolute post_seal_root' % path
    if rec.get('post_seal_dir') != os.path.join(psr, cid):
        return None, 'the campaign record %s has post_seal_dir %r, not its post_seal_root/<campaign_id>' % (path, rec.get('post_seal_dir'))
    pin = os.path.join(psr, cid, CAMPAIGN_PIN_NAME)
    if au.get('status') == 'PINNED':
        want = au.get('file_sha256')
        if not isinstance(want, str) or not re.fullmatch(r'[0-9a-f]{64}', want):
            return None, 'the campaign record %s names no pinned file_sha256' % path
        if au.get('pin') != pin:
            return None, 'the campaign record names the pin %r, not its own campaign pin %s' % (au.get('pin'), pin)
        try:
            st, raw = _regular_bytes(pin, 'the campaign pin')
        except OSError as e:
            return None, 'the campaign pin %s is not a readable regular file: %s' % (pin, e)
        if st.st_mode & 0o222:
            return None, 'the campaign pin %s is not read-only (mode %o)' % (pin, stat.S_IMODE(st.st_mode))
        got = hashlib.sha256(raw).hexdigest()
        if got != want:
            return None, 'the campaign pin %s has sha256 %s, not the recorded %s' % (pin, got, want)
        if not authority_file:
            return None, 'the Brain did not read the campaign pin (no --authority): a model never acts on another authority'
        try:
            _, araw = _regular_bytes(authority_file, 'the --authority file')
            same = os.path.realpath(authority_file) == os.path.realpath(pin) and hashlib.sha256(araw).hexdigest() == want
        except OSError as e:
            return None, 'the --authority file %s is not the campaign pin: %s' % (authority_file, e)
        if not same:
            return None, 'the --authority file %s is not the campaign pin %s' % (authority_file, pin)
        return want, ''
    if au.get('status') == 'COMMITTED_DEFAULT':
        if authority_file:
            return None, 'a COMMITTED_DEFAULT campaign reads the committed default, not --authority %s' % authority_file
        state = [n for n in EVALUATOR_STATE if os.path.lexists(os.path.join(psr, n))]
        if state:
            return None, 'evaluator state exists under %s (%s): the committed default is never the authority of a campaign ' \
                'that could not pin it' % (psr, ', '.join(state))
        try:
            return common.sha256_file(DEFAULT_AUTHORITY_PATH), ''
        except OSError as e:
            return None, 'the committed default authority is unreadable: %s' % e
    return None, 'the campaign runs every model stream SHADOW (authority %s: %s)' % (au.get('status'), au.get('reason'))


def action_basis(decision, kind, tier, campaign=(None, 'no campaign record')):
    """(ok, detail, values) of ACTION_BASIS for a selected non-escalate action of policy tier `tier`. campaign: what
    campaign_authority() returned. A MODEL_AUTHORITY basis is checked (never HIGH, the campaign's own pinned authority file)
    and then refused while MODEL_LEVEL_CAP is below ACT_LOW (v1): its values carry each named stream's recorded and
    effective level."""
    b = (decision.get('explanation') or {}).get('bundle')
    if not isinstance(b, dict) or not isinstance(b.get('action_basis'), dict):
        return False, 'no explanation.bundle action basis: an automatic action needs rule evidence (model authority is capped at ADVISE in v1)', \
            {'basis': None, 'tier': tier}
    ab, grade = b['action_basis'], decision['confidence'].get('evidence_grade')
    vals = {'basis': ab.get('basis'), 'stream_ids': ab.get('stream_ids'), 'evidence_grade': grade, 'tier': tier,
            'authority_file_sha256': (b.get('authority') or {}).get('file_sha256'), 'campaign_authority_sha256': campaign[0]}
    if ab.get('basis') == 'RULE_EVIDENCE':
        ok = grade in ('STRONG', 'MODERATE')
        return ok, '' if ok else 'rule evidence needs evidence grade STRONG or MODERATE, not %s' % grade, vals
    if ab.get('basis') == 'MODEL_AUTHORITY':
        rec = {s.get('stream'): s.get('level') for s in (b.get('authority') or {}).get('streams') or [] if isinstance(s, dict)}
        vals.update(level_cap=MODEL_LEVEL_CAP, stream_levels=[
            {'stream': sid, 'recorded_level': rec.get(sid), 'effective_level': oc.capped_level(rec[sid])
             if rec.get(sid) in oc.AUTHORITY_LEVELS else 'SHADOW'} for sid in ab.get('stream_ids') or []])
        if tier != 'LOW' or kind in pol.APPROVAL_FLOOR:
            return False, 'a model never triggers a HIGH action: %s is tier %s and rests on model authority (%s), not rule ' \
                'evidence' % (kind, tier, ', '.join(ab.get('stream_ids') or [])), vals
        if campaign[0] is None:
            return False, 'model authority refused: %s' % campaign[1], vals
        if vals['authority_file_sha256'] != campaign[0]:
            return False, 'model authority refused: the decision used authority file %s, not the campaign\'s pinned %s (only ' \
                'the evaluator\'s file, pinned at campaign start, can let a model act)' % (vals['authority_file_sha256'],
                                                                                        campaign[0]), vals
        if oc.capped_level('ACT_LOW') != 'ACT_LOW':
            return False, 'model authority capped at %s in v1: %s recorded %s, effective %s; a model stream is never the basis ' \
                'of an action on its own (rule evidence STRONG or MODERATE is needed)' % (
                    MODEL_LEVEL_CAP, ', '.join(ab.get('stream_ids') or []) or 'no stream',
                    ', '.join(sorted({str(x['recorded_level']) for x in vals['stream_levels']})) or 'nothing',
                    MODEL_LEVEL_CAP), vals
        return True, '', vals
    return False, 'action basis %s selects no action' % ab.get('basis'), vals


def rollout_evidence(decision, target):
    """(ok, detail, values) of ROLLOUT_EVIDENCE for a rollout-type action on target."""
    b = (decision.get('explanation') or {}).get('bundle')
    if not isinstance(b, dict):
        return False, 'a rollback needs rollout evidence: the decision carries no explanation.bundle deploy risk', \
            {'deploy_risk': None, 'workload': None, 'rollout_gate': None}
    r = b.get('deploy_risk') or {}
    g = next((x for x in b.get('gates') or [] if isinstance(x, dict) and x.get('gate') == 'ROLLOUT'), {})
    vals = {'deploy_risk': r.get('level'), 'workload': r.get('workload'), 'revision': r.get('revision'),
            'image_id': r.get('image_id'), 'rollout_at': r.get('rollout_at'), 'rollout_gate': g.get('result')}
    if r.get('level') not in ('HIGH', 'MEDIUM') or g.get('result') != 'PASS':
        return False, 'a rollback needs rollout evidence: deploy risk %s, rollout gate %s (%s)' % (
            r.get('level'), g.get('result'), r.get('reason')), vals
    rids, gids = list(r.get('evidence_ids') or []), list(g.get('evidence_ids') or [])
    if not rids or not gids:
        return False, 'a rollback needs rollout evidence: deploy risk %s cites no rollout evidence' % r.get('level'), vals
    if r.get('rollout_at') is None:
        return False, 'a rollback needs rollout evidence: deploy risk %s names no rollout_at' % r.get('level'), vals
    have = {e.get('evidence_id') for e in decision.get('evidence') or [] if isinstance(e, dict)}
    unknown = sorted(set(rids + gids) - have)
    if unknown:
        return False, 'the rollout evidence cites evidence the decision does not carry: %s' % ', '.join(unknown), vals
    if r.get('workload') != target_service(target):
        return False, 'the rollout evidence is for workload %s, the rollback targets %s' % (r.get('workload'), target), vals
    return True, '', vals


def target_service(target):
    m = TARGET_RE.fullmatch(str(target)) or DEP_RE.fullmatch(str(target))
    return (m.group(2) if m.re is TARGET_RE else m.group(1)) if m else None


def parse_target(target, episode_ref, template):
    """The brain-request.v1 target of a decision target string: deployment/<name>, statefulset/<name> or <name> (a workload) or
    dependency/<name> (e.g. the world's PostgreSQL for terminate_db_connections), in the episode's world namespace."""
    ns = template.format(episode_ref=str(episode_ref).lower())
    d = DEP_RE.fullmatch(str(target))
    if d:
        return {'namespace': ns, 'dependency': d.group(1)}
    m = TARGET_RE.fullmatch(str(target))
    if not m:
        return None
    return {'namespace': ns, 'workload': {'kind': m.group(1) or 'deployment', 'name': m.group(2)}}


def verdict_namespace(v):
    """The world namespace a recorded verdict acted in: its own connector request's target namespace, or None (a verdict that
    recorded no request names an unknown world, which never matches a new one)."""
    t = (v.get('connector_request') or {}).get('target') if isinstance(v, dict) else None
    ns = t.get('namespace') if isinstance(t, dict) else None
    return ns if isinstance(ns, str) else None


def attempt_request(req, attempt):
    """The brain-request of submission `attempt` of one action: attempt 1 is the request itself; a later attempt (after a
    released BLOCKED answer) carries decision_id + ':a<n>' and idempotency_key + '-a<n>', so the connector assesses it afresh
    instead of returning the stored answer of an earlier key. The decision hash (the approval identity) is unchanged."""
    if attempt <= 1:
        return req
    d, k = ':a%d' % attempt, '-a%d' % attempt
    return dict(req, decision_id=req['decision_id'][:128 - len(d)] + d, idempotency_key=req['idempotency_key'][:128 - len(k)] + k)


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


def brain_request(decision, action, mode, now, cfg, doc, live_authority=None):
    """The brain-request.v1 an ALLOWED action becomes. mode OBSERVE or SHADOW; AUTO_RECOVER only with the live authority
    Governor._live_authority verified for this very decision. ttl_s is the action's policy ttl_s; effect_observed_at is the
    incident's opened_at (the connector checks global.min_effect_observed_s against it)."""
    live_ok = mode == LIVE_MODE and isinstance(live_authority, dict) and live_authority.get('verified') is True \
        and live_authority.get('decision_sha256') == (decision.get('seal') or {}).get('content_sha256')
    if mode not in SUBMIT_MODES and not live_ok:
        raise GovernanceRefused('mode %r is not submittable without a verified live authority' % (mode,))
    ep = str(decision['incident']['episode_ref'])
    did = request_decision_id(decision)
    pa = pol.action(doc, action['kind']) or {}
    req = {'schema': schemas.REQUEST_SCHEMA, 'decision_id': did, 'issued_at': schemas.iso(int(now)),
           'correlation': {'experiment_id': ep.lower(), 'incident_id': re.sub(r'[^A-Za-z0-9._-]', '-', decision['incident']['incident_id'])[:95]},
           'requested_mode': mode, 'action': {'type': action['kind'], 'params': dict(action.get('params') or {})},
           'target': parse_target(action['target'], ep, cfg['namespace_template']),
           'evidence_ref': 'odys.decision.v2:sha256:%s' % decision['seal']['content_sha256'],
           'authorization_context': {'principal': cfg['principal']}, 'ttl_s': pa.get('ttl_s', 300),
           'idempotency_key': ('idem-act-' + action['idempotency_key']) if action.get('idempotency_key')
           else 'idem-gov-' + decision['seal']['content_sha256'][:40]}
    seen = effect_observed_at(decision)
    if seen is not None:
        req['effect_observed_at'] = seen
    return req


def effect_observed_at(decision):
    """The incident's opened_at as the request schema's whole-second instant, rounded UP (never earlier than observed: the
    Brain writes milliseconds, and a request without it is never weighed by the connector), or None."""
    opened = ((decision or {}).get('incident') or {}).get('opened_at')
    try:
        t = ts(opened)
    except (TypeError, ValueError, AttributeError):
        return None
    return schemas.iso(int(math.ceil(t - 1e-6)))


class NoExecutor:
    """The executor factory of every submission without a connector binding: it refuses and counts. calls stays 0."""
    calls = 0

    def __call__(self, cfg, escalation_dir):
        NoExecutor.calls += 1
        raise eng.EngineRefused('governance: no executor exists without a connector binding')


class ConnectorBinding:
    """The connector Engine that executes a governed LIVE action (the only executing writer). executor_factory None means the
    Engine's own least-privilege kubectl executor; conflicts None means its real probes. The config bytes are read once here
    (config_sha256): the Engine refuses to act if they change. The Engine's flock on state_dir/ENGINE.lock makes governance and
    any other holder (e.g. the connector server) mutually exclusive."""

    def __init__(self, state_dir, config_path, cluster, executor_factory=None, measure=None, conflicts=None):
        if not all(isinstance(x, str) and os.path.isabs(x) for x in (state_dir, config_path)):
            raise GovernanceRefused('the connector binding needs absolute state_dir and config_path')
        cfg, p, sha = eng.load_config_bound(config_path)
        if p:
            raise GovernanceRefused('the connector config does not load (%s)' % ', '.join(p))
        self.state_dir, self.config_path, self.cluster = state_dir, config_path, cluster
        self.executor_factory, self.measure, self.conflicts = executor_factory, measure, conflicts
        self.config_sha256 = sha


def operator_binding(state_dir, config_path):
    """The production ConnectorBinding: the connector's own read-only cluster view over the explicit context of its config, the
    Engine's default least-privilege kubectl executor (only the pinned kubectl and kubeconfig bytes) and its real conflict
    probes."""
    if not all(isinstance(x, str) and os.path.isabs(x) for x in (state_dir, config_path)):
        raise GovernanceRefused('the connector binding needs absolute --connector-state and --connector-config')
    cfg, p, _ = eng.load_config_bound(config_path)
    if p:
        raise GovernanceRefused('the connector config does not load (%s)' % ', '.join(p))
    if not (cfg.get('executor') or {}).get('context'):
        raise GovernanceRefused('the connector config names no explicit kube context')
    bp = eng.executor_binding_problems(cfg.get('executor'))
    if bp:
        raise GovernanceRefused('the connector executor does not pin its runtime inputs (%s)' % ', '.join(bp))
    cluster = ex.KubectlClusterView(common.Kubectl(cfg['executor']['context'], kubectl=cfg['executor']['kubectl'],
                                                   kubeconfig=cfg['executor']['kubeconfig']))
    return ConnectorBinding(state_dir, config_path, cluster)


def _connector_record(verdict, resp, new, head):
    """The governance CONNECTOR record of the connector's answer `resp` to a LIVE verdict's request (`new`: the connector audit
    entries of that submission; `head`: the audit head after it)."""
    req, xr = verdict['connector_request'], resp.get('execution_record')
    return {'mode': LIVE_MODE, 'status': resp['status'], 'final_outcome': resp.get('final_outcome'),
            'would_execute': resp.get('would_execute'), 'reasons': [r['code'] for r in resp['reasons']],
            'connector_decision_id': req['decision_id'], 'idempotency_key': req['idempotency_key'],
            'decision_hash': resp.get('decision_hash'),
            'request_sha256': common.sha256_obj(req), 'response_sha256': common.sha256_obj(resp),
            'connector_audit': resp.get('audit'), 'connector_audit_head': head,
            'execution_receipt': {'sha256': common.sha256_obj(xr), 'audit': xr['audit']} if xr else None,
            'executed': bool(xr), 'executed_now': any(x['kind'] == 'EXECUTION_STARTED' for x in new),
            'connector_config_sha256': next((x.get('config_sha256') for x in new if x['kind'] == 'EXECUTION_STARTED'), None),
            'live_authority_sha256': common.sha256_obj(verdict['live_authority'])}


def _learning():
    if __package__ in (None, ''):
        from factory import learning  # noqa: E402
    else:
        from . import learning
    return learning


# ------------------------------------------------------------------------------------------------------------ governor
class Governor:
    def __init__(self, state_dir, config=None, clock=None, connector=None, env=None, approve_high=None, campaign_record=None,
                 authority_file=None):
        """approve_high: the --approve-high option (auto | manual), the only source of that setting (default manual).
        campaign_record, authority_file: the local_env campaign record and the --authority file the Brain read, handed only by
        pipeline run-seq; a MODEL_AUTHORITY basis counts only on them (campaign_authority), never on anything in `env`.
        The approval requests and records live under the one approvals root (approvals.default_root of `env`:
        ODYS_APPROVALS_DIR, else <local home>/connector/approvals), the root pending/approve/deny, the connector Engine and
        Mission Control's brain server use."""
        if clock is None:
            raise GovernanceRefused('an injected clock is required (deterministic refill)')
        self.cfg = load_config(config)
        if ('live' in self.cfg) != (connector is not None) or (connector is not None and not isinstance(connector, ConnectorBinding)):
            raise GovernanceRefused('a live lane (config live) and a ConnectorBinding are given together; with neither, '
                                    'governance stays OBSERVE/SHADOW')
        self.connector, self.env = connector, (os.environ if env is None else env)
        self.campaign_record, self.authority_file = campaign_record, authority_file
        self.approve_high_option = approve_high
        if approve_high is not None and approve_high not in pol.APPROVE_HIGH:
            raise GovernanceRefused('--approve-high must be one of %s' % list(pol.APPROVE_HIGH))
        self.cfg_sha256 = common.sha256_obj(self.cfg)
        self.state_dir, self.clock = state_dir, clock
        self.approvals = appr.Approvals(appr.default_root(self.env))
        os.makedirs(state_dir, mode=0o700, exist_ok=True)
        self._lockf = open(os.path.join(state_dir, LOCK), 'a')
        try:
            fcntl.flock(self._lockf, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            self._lockf.close()
            raise GovernanceRefused('another governance writer holds %s' % os.path.join(state_dir, LOCK))
        try:
            self.ledger = eng.AuditLog(os.path.join(state_dir, LEDGER))
            self.learning = _learning().Store(os.path.join(state_dir, _learning().STORE))
        except (eng.EngineRefused, RuntimeError) as e:
            self._lockf.close()
            raise GovernanceRefused('governance ledger or learning store does not verify: %s' % e)
        self.allowed, self.by_sha, self.buckets, self.used_approvals = [], {}, {}, set()
        self.refused_keys = {}   # revision-2 action identities (idempotency_key)
        self.released = set()    # ledger seqs of ALLOWED verdicts a connector BLOCKED answer released (RELEASED)
        self.attempts = {}       # decision hash -> {released, until_ts, last_ts}: the released submissions of one action
        for e in self.ledger.entries:
            if e['kind'] == 'RELEASED':
                self._forget(e)
                continue
            if e['kind'] != 'VERDICT':
                continue
            v = e['verdict']
            if self._replaceable(self.by_sha.get(v['decision_sha256'])):
                self.by_sha[v['decision_sha256']] = dict(v, ledger={'seq': e['seq'], 'sha256': e['sha256']})
            self._remember(v, e['ts'], {'seq': e['seq'], 'sha256': e['sha256']}, e['buckets_after'])

    def policy(self):
        """(policy document or None, problems): read on every evaluation."""
        try:
            return pol.load(self.cfg.get('policy_path'), self.env), []
        except pol.PolicyRefused as e:
            return None, [str(e)]

    def _remember(self, v, at, ref, buckets_after):
        """Fold one recorded verdict into the in-memory state (shared by ledger rebuild and _record: one code path)."""
        act = v['action'] or {}
        key = act.get('idempotency_key')
        if v['result'] == 'ALLOWED' and v['action'] and v.get('disposition') != 'DUPLICATE_OF_ALLOWED':
            self.allowed.append({'ts': at, 'decision_id': v['decision_id'], 'incident_id': v['incident_id'],
                                 'kind': act['kind'], 'target': act['target'], 'blast_radius': act['blast_radius'],
                                 'seq': ref['seq'], 'key': key, 'service': target_service(act['target']),
                                 'namespace': verdict_namespace(v), 'buckets': sorted(buckets_after)})
            self.buckets.update(buckets_after)
            if v.get('approval_sha256'):
                self.used_approvals.add(v['approval_sha256'])
        elif v['result'] == 'REFUSED' and key and key not in self.refused_keys:
            self.refused_keys[key] = {'ledger_seq': ref['seq'], 'decision_id': v['decision_id']}

    def _forget(self, e):
        """Fold one RELEASED ledger entry into the in-memory state (shared by ledger rebuild and _release: one code path): the
        released verdict no longer counts for dedup, cooldowns, blast radius or the service budget, its tokens are the
        refunded buckets_after, its approval is not used, and its decision hash counts one more released submission."""
        seq = e['verdict_ref']['seq']
        self.released.add(seq)
        self.allowed = [a for a in self.allowed if a['seq'] != seq]
        self.buckets.update(e['buckets_after'])
        if e.get('approval_sha256'):
            self.used_approvals.discard(e['approval_sha256'])
        a = self.attempts.setdefault(e['decision_hash'], {'released': 0, 'until_ts': ts(e['resubmit_until']), 'last_ts': None})
        a.update(released=max(a['released'], e['attempt']), last_ts=e['ts'])

    def _replaceable(self, prior):
        """A recorded verdict a new verdict of the same decision replaces: none, a REFUSED one, or a released ALLOWED one."""
        return prior is None or prior.get('result') != 'ALLOWED' or (prior.get('ledger') or {}).get('seq') in self.released

    def close(self):
        self._lockf.close()

    def __enter__(self):
        return self

    def __exit__(self, *a):
        self.close()

    # ------------------------------------------------------------------ evaluate
    def evaluate(self, decision, trace=None, sequence_problems=None, live_dir=None):
        """The governance verdict for one sealed decision (recorded in the ledger). An ALLOWED decision is idempotent per content;
        a REFUSED one is re-evaluated (e.g. once its approval exists or a cooldown has passed). sequence_problems (a list, from
        govern_sequences) adds SEQUENCE_VALID. live_dir: the Arena live-lane episode directory <live.lane_root>/<episode_ref>."""
        now = self.clock()
        sha = (decision.get('seal') or {}).get('content_sha256') if isinstance(decision, dict) else None
        if sha in self.by_sha and not self._replaceable(self.by_sha[sha]) and oc.content_sha256(decision) == sha:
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
        doc, pp = self.policy()
        pmode = 'observe'
        if doc is not None:
            try:
                pmode = pol.mode(doc, self.env)
            except pol.PolicyRefused as e:
                pp = [str(e)]
        ctx = {'doc': doc, 'mode': pmode}
        cp = oc.problems(decision)
        if not cp and trace is not None:
            cp = ['trace: %s' % x for x in oc.problems(trace)] or oc.decision_trace_problems(decision, trace)
        if not rule('CONTRACT_VALID', not cp, 'the decision does not satisfy odys.decision.v2: %s' % '; '.join(cp[:5]), problems=cp[:20]):
            dm = decision.get('mode') if isinstance(decision, dict) else None
            if dm not in DECISION_MODES:  # the mode refusal is stated on its own, whatever else is wrong
                rule('MODE_ALLOWED', False, 'mode %r: a decision asks for OBSERVE or SHADOW; the remediation policy decides '
                     'execution' % (dm,), decision_mode=dm, policy_mode=pmode, effective_mode=None)
            return self._record(decision, sha, rules, None, None, None, now, {} if rev2 else None, ctx)
        if not rule('POLICY_VALID', not pp, 'the remediation policy is not usable: %s' % '; '.join(pp)[:500], problems=pp[:5]):
            return self._record(decision, sha, rules, None, None, None, now, {} if rev2 else None, ctx)
        g = doc['global']
        dm = decision['mode']
        eff = None if dm not in DECISION_MODES else 'OBSERVE' if (pmode == 'observe' or dm == 'OBSERVE') else 'SHADOW'
        rule('MODE_ALLOWED', dm in DECISION_MODES, 'mode %s: a decision asks for OBSERVE or SHADOW; the remediation policy '
             'decides execution' % dm, decision_mode=dm, policy_mode=pmode, effective_mode=eff)
        decided = ts(decision['decided_at'])
        age = round(now - decided, 3)
        skew, ttl = g['clock_skew_s'], g['decision_ttl_s']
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
        later = ('ACTION_ALLOWED', 'TARGET_RESOLVABLE', 'ROLLOUT_EVIDENCE', 'ACTION_BASIS', 'ACTION_DEDUP', 'TOKEN_BUCKET_ACTION', 'TOKEN_BUCKET_GLOBAL', 'BLAST_RADIUS',
                 'COOLDOWN', 'COOLDOWN_GLOBAL') + (('SERVICE_BUDGET',) if 'service_budget' in self.cfg else ()) + ('APPROVAL_REQUIRED',)
        act = selected_action(decision)
        if act is None:
            for n in later:
                na(n, 'outcome %s selects no action: nothing to govern' % decision['outcome']['kind'])
            return self._record(decision, sha, rules, None, eff, None, now, {'disposition': 'NO_ACTION'} if rev2 else None, ctx)
        kind, target = act['kind'], act['target']
        pa = pol.action(doc, kind)
        key = act.get('idempotency_key')
        win = (pa or {}).get('dedup_window_s', g['dedup_window_s'])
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
                'duplicate_of': {'ledger_seq': first['seq'], 'decision_id': first['decision_id'], 'idempotency_key': key}}, ctx)
        live = None
        if self.connector is not None:  # only a live-bound governor ever evaluates LIVE_AUTHORITY
            if decision.get('data_state') != 'LIVE':
                na('LIVE_AUTHORITY', 'data_state %s never acts on a world: %s only' % (decision.get('data_state'), eff))
            elif eff != 'SHADOW':
                na('LIVE_AUTHORITY', 'effective mode %s (policy mode %s): recorded only, never executed' % (eff, pmode))
            else:
                lp, auth = self._live_authority(decision, trace, live_dir, act, doc)
                if rule('LIVE_AUTHORITY', not lp, 'live execution is not authorized: %s' % '; '.join(lp), problems=lp,
                        connector_config_sha256=auth['connector_config_sha256']):
                    eff, live = LIVE_MODE, auth
        if self.connector is not None:
            # the connector Engine weighs nothing else of a cluster action until its effect was observed for
            # min_effect_observed_s, and answers every later request with the same idempotency key (the incident's action)
            # from its stored answer: an early submission would block that action for the whole incident. Held here instead:
            # refused, nothing consumed, nothing submitted; a later decision of the incident is governed afresh.
            if kind == 'escalate':
                na('EFFECT_OBSERVED', 'escalate is a notification: the connector does not weigh the effect for it')
            else:
                opened, need = effect_observed_at(decision), g['min_effect_observed_s']   # the instant the request names
                age = None if opened is None else round(now - ts(opened), 3)
                rule('EFFECT_OBSERVED', age is not None and age >= need,
                     'the incident effect was observed %s s ago (opened_at %s), less than min_effect_observed_s %d: the '
                     'connector would block it and keep that answer for the incident\'s action; a later decision is '
                     'governed again' % (age, opened, need), opened_at=opened, age_s=age, min_effect_observed_s=need)
        rule('ACTION_ALLOWED', pa is not None, 'the remediation policy does not allow %s (allowed: %s)'
             % (kind, ', '.join(sorted(doc['actions']))), kind=kind)
        req = brain_request(decision, act, eff or 'OBSERVE', now, self.cfg, doc, live_authority=live)
        rp = ['target %r is not deployment/<name>, statefulset/<name>, dependency/<name> or <name>' % target] \
            if req['target'] is None else schemas.validate_request(req)
        rule('TARGET_RESOLVABLE', not rp, 'the action does not map onto a valid brain-request.v1: %s' % '; '.join(rp[:5]),
             target=target, problems=rp[:10])
        if kind in ROLLOUT_ACTIONS:
            ok, detail, vals = rollout_evidence(decision, target)
            rule('ROLLOUT_EVIDENCE', ok, detail, **vals)
        else:
            na('ROLLOUT_EVIDENCE', '%s is not a rollout-type action' % kind)
        if kind == 'escalate':
            na('ACTION_BASIS', 'escalate is not remediating: it needs no action basis')
        else:
            ok, detail, vals = action_basis(decision, kind, (pa or {}).get('tier', 'HIGH'), campaign_authority(self.campaign_record, self.authority_file))
            rule('ACTION_BASIS', ok, detail, **vals)
        dup = [a for a in self.allowed if a['incident_id'] == decision['incident']['incident_id'] and a['kind'] == kind
               and a['target'] == target and now - a['ts'] < win]
        rule('ACTION_DEDUP', not dup, 'duplicate action: %s on %s for incident %s was already allowed by decision %s %.0f s ago '
             '(window %d s)' % (kind, target, decision['incident']['incident_id'], dup[-1]['decision_id'], now - dup[-1]['ts'], win)
             if dup else '', incident_id=decision['incident']['incident_id'], kind=kind, target=target, window_s=win,
             prior_ledger_seq=dup[-1]['seq'] if dup else None)
        after = {}
        for name, bcfg in (('action:' + kind, (pa or {}).get('token_bucket')), ('global', g['token_bucket'])):
            if bcfg is None:
                na('TOKEN_BUCKET_ACTION', 'the policy does not allow %s' % kind)
                continue
            tokens, last = bucket_refill(self.buckets.get(name), bcfg, now)
            nxt = None if tokens >= 1 else schemas.iso(int(last + bcfg['refill_interval_s']))
            rule('TOKEN_BUCKET_ACTION' if name != 'global' else 'TOKEN_BUCKET_GLOBAL', tokens >= 1,
                 'token bucket %s is empty (0/%d; refills %d per %d s; next token at %s)'
                 % (name, bcfg['capacity'], bcfg['refill_tokens'], bcfg['refill_interval_s'], nxt),
                 bucket=name, tokens=tokens, capacity=bcfg['capacity'], next_token_at=nxt)
            after[name] = {'tokens': tokens - 1 if tokens >= 1 else tokens, 'last_ts': last}
        br, bcfg = act['blast_radius'], g['blast_radius']
        inwin = [a for a in self.allowed if now - a['ts'] < bcfg['window_s']]
        us, up = sum(a['blast_radius']['services'] for a in inwin), sum(a['blast_radius']['pods'] for a in inwin)
        declared_ok = kind == 'escalate' or br['services'] >= 1
        ok = declared_ok and us + br['services'] <= bcfg['max_services'] and up + br['pods'] <= bcfg['max_pods']
        rule('BLAST_RADIUS', ok, ('a %s must declare a blast radius of at least 1 service (declared %d)' % (kind, br['services']))
             if not declared_ok else 'blast-radius budget exceeded: services %d+%d > %d or pods %d+%d > %d in %d s'
             % (us, br['services'], bcfg['max_services'], up, br['pods'], bcfg['max_pods'], bcfg['window_s']),
             declared=br, used_services=us, used_pods=up, max_services=bcfg['max_services'], max_pods=bcfg['max_pods'],
             window_s=bcfg['window_s'])
        acting = [a for a in self.allowed if a['kind'] != 'escalate']
        cd = (pa or {}).get('cooldown_s', g['cooldown_s'])
        # the cooldown key is (world namespace, target): every world reuses the same workload names, so a same-named target
        # of another episode's world is another target. A recorded action that names no world (None) matches none.
        ns = (req.get('target') or {}).get('namespace')
        last_t = [a for a in acting if a['target'] == target and a.get('namespace') is not None and a['namespace'] == ns]
        hot = kind != 'escalate' and last_t and now - last_t[-1]['ts'] < cd
        rule('COOLDOWN', not hot, 'target %s in %s is cooling down: last action %s %.0f s ago, %.0f s of %d s remain'
             % (target, ns, last_t[-1]['kind'], now - last_t[-1]['ts'], cd - (now - last_t[-1]['ts']), cd) if hot else '',
             target=target, namespace=ns, cooldown_s=cd, last_action_ledger_seq=last_t[-1]['seq'] if last_t else None)
        gcd = g['cooldown_s']
        ghot = kind != 'escalate' and acting and now - acting[-1]['ts'] < gcd
        rule('COOLDOWN_GLOBAL', not ghot, 'every target is cooling down: the last action (%s on %s) was %.0f s ago, %.0f s of %d s '
             'remain' % (acting[-1]['kind'], acting[-1]['target'], now - acting[-1]['ts'], gcd - (now - acting[-1]['ts']), gcd)
             if ghot else '', cooldown_s=gcd, last_action_ledger_seq=acting[-1]['seq'] if acting else None)
        sb = self.cfg.get('service_budget')
        if sb is not None:
            svc = target_service(target)
            if kind == 'escalate':
                na('SERVICE_BUDGET', 'escalate is not remediating')
            else:
                used = [a for a in acting if a.get('service') == svc and now - a['ts'] < sb['window_s']]
                rule('SERVICE_BUDGET', len(used) < sb['max_actions'], 'per-service budget exhausted: %d ALLOWED actions on service %s '
                     'within %d s (max %d)' % (len(used), svc, sb['window_s'], sb['max_actions']), service=svc, used=len(used),
                     max_actions=sb['max_actions'], window_s=sb['window_s'])
        prev = self.attempts.get(appr.decision_hash(req)) if req['target'] is not None else None
        if prev:  # a connector BLOCKED answer released an earlier submission of this very action (RELEASED)
            attempt = prev['released'] + 1
            wait = prev['last_ts'] + RESUBMIT_AFTER_S
            why = ['%d submissions of this action were blocked, at most %d are made' % (prev['released'], MAX_LIVE_ATTEMPTS)
                   ] if attempt > MAX_LIVE_ATTEMPTS else []
            why += ['the first request\'s TTL ended at %s' % schemas.iso(int(prev['until_ts']))] if now >= prev['until_ts'] else []
            why += ['the last blocked submission was %.0f s ago, a new one waits %d s' % (now - prev['last_ts'], RESUBMIT_AFTER_S)
                    ] if now < wait else []
            rule('RESUBMISSION', not why, 'no resubmission after a connector BLOCKED answer: %s' % '; '.join(why),
                 attempt=attempt, max_attempts=MAX_LIVE_ATTEMPTS, released=prev['released'],
                 until=schemas.iso(int(prev['until_ts'])), not_before=schemas.iso(int(math.ceil(wait))))
            req = attempt_request(req, attempt)
        appr_sha, seqf = None, ({} if rev2 else None)
        if pa is not None and pa['tier'] == 'HIGH':
            appr_sha, request = self._approval(decision, req, pa, rules, rule, now)
            ctx['approval_request'] = request
        else:
            na('APPROVAL_REQUIRED', '%s is %s: automatic' % (kind, (pa or {}).get('tier', 'not in the policy')))
        action = {'kind': kind, 'target': target, 'action_id': act['action_id'], 'blast_radius': br}
        if rev2 and key:
            action['idempotency_key'] = key
        return self._record(decision, sha, rules, action, eff, (req, after, appr_sha, live), now, seqf, ctx)

    def _approval(self, decision, req, pa, rules, rule, now):
        """APPROVAL_REQUIRED for a HIGH action: (approval sha256 or None, approval_request or None). The approval is bound to the
        decision hash of the request (appr.decision_hash) and expires at the action's ttl_s. When every other rule passes and no
        usable approval exists, the request is opened (written once) so a person can answer it (`pending`, `approve <hash>`;
        Mission Control only shows it); with approve_high auto it is approved at once, recorded as campaign configuration with the source of
        that setting (the --approve-high flag, its only source). In observe mode nothing is auto-approved: only
        the request is written."""
        h = appr.decision_hash(req)
        others_ok = not any(r['result'] == 'FAIL' for r in rules)
        p, evid = self.approvals.check(h, now, self.used_approvals)
        request = None
        doc = self.policy()[0]
        try:
            mode, source = pol.approve_high_source(doc or {'approve_high': 'manual'}, self.approve_high_option, self.env)
            observe = doc is None or pol.mode(doc, self.env) == 'observe'
        except pol.PolicyRefused as e:
            mode, source, observe, p = 'manual', None, True, p + [str(e)]
        if p and others_ok:
            proposal = {'decision_id': decision['decision_id'], 'episode': req['correlation']['experiment_id'],
                        'incident': req['correlation']['incident_id'], 'action': req['action'], 'target': req['target'],
                        'tier': 'HIGH', 'evidence_ref': req['evidence_ref'],
                        'summary': '%s on %s' % (req['action']['type'], json.dumps(req['target'], sort_keys=True))}
            try:
                r = self.approvals.request(h, proposal, pa['ttl_s'], now)
                request = {'decision_hash': h, 'round': r['round'], 'new': r['new'], 'expires_at': r['expires_at'],
                           'first_decision_id': r.get('decision_id'),
                           'status': 'DENIED' if r.get('denied') else 'APPROVED' if r.get('approved') else 'PENDING_APPROVAL'}
                if mode == 'auto' and not observe and not r.get('denied') and not r.get('approved'):
                    self.approvals.auto_approve(h, now, source)
                    request.update(status='AUTO_APPROVED', source=source)
                p, evid = self.approvals.check(h, now, self.used_approvals)
            except appr.ApprovalRefused as e:
                p = p + [str(e)]
        why = '; '.join(p) + ('' if not p else ' (answer it: ./odys approve %s | ./odys deny %s)' % (h, h))
        rule('APPROVAL_REQUIRED', not p, why, action=req['action']['type'], tier='HIGH', decision_hash=h, approve_high=mode,
             approve_high_source=source,
             approver=(evid or {}).get('approver') if not p else None, approver_kind=(evid or {}).get('approver_kind') if not p else None)
        return ((evid or {}).get('sha256') if not p else None), request

    def _record(self, decision, sha, rules, action, eff, extra, now, seqf, ctx):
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
        doc = ctx['doc']
        v = {'schema': VERDICT_SCHEMA, 'decision_id': decision.get('decision_id') if ok else None, 'decision_sha256': sha,
             'incident_id': ((decision.get('incident') or {}).get('incident_id')) if ok else None,
             'data_state': decision.get('data_state') if ok else None, 'result': result, 'action': action if not failed else
             (action and dict(action, refused=True)), 'effective_mode': eff,
             'refusals': [{'rule': r['rule'], 'detail': r['detail'], 'values': r['values']} for r in failed], 'rules': rules,
             'evaluated_at': schemas.iso(int(now)), 'evaluated_at_ts': now,
             'policy': {'policy_id': POLICY_ID, 'policy_sha256': pol.sha256(doc) if doc else None, 'mode': ctx['mode'],
                        'config_sha256': self.cfg_sha256},
             'approval_sha256': appr_sha if not failed else None,
             'decision_hash': appr.decision_hash(req) if req else None,
             'execution': LIVE_EXECUTION if (live and not failed) else NON_LIVE_EXECUTION,
             'connector_request': req if (not failed and req) else None}
        if live:
            v['live_authority'] = live
        if seqf is not None:
            v.update(seqf)
        if ctx.get('approval_request'):
            v['approval_request'] = ctx['approval_request']
        v['mission_control'] = mission_control_projection(v, (doc or {}).get('global'), self.allowed, now)
        v = common.stamp(v)
        if failed:
            for r in v['refusals']:
                assert r['detail'] and r['detail'] != 'ok', r  # every refusal is explained
        allowed_act = not failed and action is not None and v.get('disposition') != 'DUPLICATE_OF_ALLOWED'
        ref = self.ledger.append('VERDICT', now, decision_id=v['decision_id'], verdict=v,
                                 buckets_after=after if allowed_act else {})
        self._remember(v, now, ref, after if allowed_act else {})
        self.learning.append('decision', now, {'decision_id': v['decision_id'], 'decision_sha256': sha,
                                               'incident_id': v['incident_id'], 'data_state': v['data_state'],
                                               'action': {k: (action or {}).get(k) for k in ('kind', 'target')} if action else None})
        self.learning.append('verdict', now, {'decision_id': v['decision_id'], 'verdict_sha256': v['content_sha256'], 'ledger': ref,
                                              'result': result, 'effective_mode': eff, 'decision_hash': v['decision_hash'],
                                              'refusals': [r['rule'] for r in v['refusals']]})
        v = dict(v, ledger=ref)
        if sha and self._replaceable(self.by_sha.get(sha)):  # a tampered same-seal copy never displaces a standing ALLOWED
            self.by_sha[sha] = v
        return v

    # ------------------------------------------------------------------ live authority
    def _connector_authority(self):
        """(problems, connector config, its sha256, the kubeconfig sha256): the connector config loads (owned 0600/0400), is the
        bytes the binding read, names the governance principal and the STOP latch (factory_store), and its executor runs only the
        pinned kubectl and kubeconfig bytes in an explicit context. Any change fails closed."""
        b, p = self.connector, []
        ccfg, cp, csha = eng.load_config_bound(b.config_path)  # one read: the checked bytes are the hashed bytes
        if cp:
            p.append('the connector config does not load (%s)' % ', '.join(cp))
        if csha != b.config_sha256:
            p.append('the connector config changed since the binding read it (sha256 %s, bound %s)'
                     % (str(csha)[:16], str(b.config_sha256)[:16]))
        ksha = None
        if ccfg:
            if ccfg['principal'] != self.cfg['principal']:
                p.append('the connector principal is not the governance principal')
            if not ccfg.get('factory_store'):
                p.append('the connector config names no factory_store: the STOP latch cannot be honoured')
            bp = eng.executor_binding_problems(ccfg.get('executor'))  # the executor runs only these pinned bytes
            if bp:
                p.append('the connector executor does not pin its runtime inputs (%s)' % ', '.join(bp))
            else:
                ksha = ccfg['executor']['kubeconfig_sha256']
        return p, ccfg, csha, ksha

    def _live_authority(self, decision, trace, live_dir, act, doc):
        """(problems, authority) for one LIVE decision: the connector authority above, a world-namespace target and fresh
        evidence provenance (the sealed BrainView the decision binds, read from the Arena live lane, and the sealed LIVE trace,
        each within max_evidence_age_s, with the target workload observed). Missing, stale or contradictory evidence fails
        closed. Namespace ownership, the one-action cap and the approval are the connector Engine's, at execution."""
        p, ccfg, csha, ksha = self._connector_authority()
        lv, now, instants = self.cfg['live'], self.clock(), []

        def fresh(what, iso):
            try:
                age = now - ts(iso)
            except (TypeError, ValueError, AttributeError):
                return p.append('%s carries no valid timestamp' % what)
            instants.append(ts(iso))
            if age > lv['max_evidence_age_s']:
                p.append('%s is stale: %s is %.0f s old (max_evidence_age_s %d)' % (what, iso, age, lv['max_evidence_age_s']))
            elif age < -doc['global']['clock_skew_s']:
                p.append('%s is in the future: %s' % (what, iso))
        tgt = parse_target(act['target'], str(decision['incident']['episode_ref']), self.cfg['namespace_template'])
        if tgt is not None and not pol.WORLD_NS_RE.fullmatch(tgt['namespace']):
            p.append('namespace %r is not an ODYS world namespace (arena-*)' % tgt['namespace'])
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
                w = (tgt or {}).get('workload')
                if w:
                    seen = observed_at(view, w.get('name'), w.get('kind', 'deployment'))
                    if seen is None:
                        p.append('the sealed observation never observes the target workload %r' % act['target'])
                    else:
                        fresh('the target workload\'s latest observation', seen)
        auth = {'verified': not p, 'data_state': decision.get('data_state'), 'decision_sha256': decision['seal']['content_sha256'],
                'trace_sha256': tsha, 'observation_sha256': osha, 'observation_source': src, 'evidence_cutoff': cutoff,
                'connector_config_sha256': csha, 'kubeconfig_sha256': ksha, 'policy_sha256': pol.sha256(doc),
                'evidence_valid_until': schemas.iso(int(min(instants) + lv['max_evidence_age_s'])) if instants else None,
                'cluster_context': ((ccfg or {}).get('executor') or {}).get('context'), 'namespace': (tgt or {}).get('namespace')}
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
                          conflicts=b.conflicts, clock=self.clock, config_sha256=b.config_sha256, governed=True, env=self.env)

    def _bind_ledger(self):
        """Problems binding this governance ledger to the connector state: the first governance state that submits live to a
        connector state owns it, so another --state cannot bypass this ledger's dedup, budgets and cooldowns."""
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
        """Submit a verified LIVE verdict ONCE to the connector Engine (governed). The Engine re-runs the remediation policy,
        conflict, ownership, one-action, approval and TTL checks, dedupes by idempotency_key (across restarts) and never retries
        an indeterminate execution; governance records the bound receipt."""
        if self.connector is None:
            raise GovernanceRefused(NO_BINDING)
        p = self._live_verdict_problems(verdict)
        if not p:
            la = verdict['live_authority']
            cp, _, csha, _ = self._connector_authority()
            # the connector authority rechecks the config bytes against the ones the verdict was verified under
            p = cp or ([] if csha == la['connector_config_sha256'] else ['the connector config changed since the verdict'])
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
        ref = self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'],
                                 connector=rec)
        self._learn_action(verdict, rec, ref)
        if rec['executed_now'] and (resp.get('mode') or {}).get('effective') != LIVE_MODE:
            raise GovernanceRefused('SAFETY VIOLATION: executed outside an effective %s: %s' % (LIVE_MODE, rec))
        rel = self._release(verdict, rec, ref)
        return dict(rec, released=rel) if rel else rec

    def _release(self, verdict, rec, ref):
        """A connector BLOCKED answer to a LIVE verdict's request that never started an execution releases the verdict
        (RELEASED, after its CONNECTOR record): the tokens it took come back (refilled to now, plus one, at most the
        capacity), its approval is not used (the Engine consumes one only right before EXECUTION_STARTED), and it holds no
        dedup, cooldown, blast radius or service budget. A later decision of the incident, or this one governed again, is
        evaluated afresh and submitted as the next attempt (attempt_request), within RESUBMISSION's bounds. Never released: an
        answer other than BLOCKED (an execution, EXECUTION_INDETERMINATE, EXPIRED, REJECTED), any trace of an execution, or a
        block the action cannot outlive in its episode (NON_RETRYABLE_BLOCKS). None when nothing is released."""
        seq = verdict['ledger']['seq']
        audit = rec.get('connector_audit') or {}
        if rec['status'] != 'BLOCKED' or rec['executed'] or rec['executed_now'] or rec.get('execution_receipt') \
                or 'execution_started' in audit or 'execution' in audit or set(rec['reasons']) & set(NON_RETRYABLE_BLOCKS) \
                or seq in self.released or not verdict.get('decision_hash'):
            return None
        held = next((a for a in self.allowed if a['seq'] == seq), None)
        if held is None:
            return None
        h, req, now = verdict['decision_hash'], verdict['connector_request'], self.clock()
        prev = self.attempts.get(h)
        until = prev['until_ts'] if prev else ts(req['issued_at']) + req['ttl_s']
        doc, after = self.policy()[0], {}
        for name in held['buckets'] if doc else ():   # no usable policy now: the tokens stay spent (never more than held)
            bcfg = doc['global']['token_bucket'] if name == 'global' else \
                (pol.action(doc, name.split(':', 1)[1]) or {}).get('token_bucket')
            if bcfg and name in self.buckets:
                tokens, last = bucket_refill(self.buckets[name], bcfg, now)
                after[name] = {'tokens': min(bcfg['capacity'], tokens + 1), 'last_ts': last}
        attempt = (prev['released'] if prev else 0) + 1
        rref = self.ledger.append('RELEASED', now, decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'],
                                  connector_ref=ref, decision_hash=h, attempt=attempt, reasons=list(rec['reasons']),
                                  connector_decision_id=req['decision_id'], idempotency_key=req['idempotency_key'],
                                  buckets_after=after, approval_sha256=verdict.get('approval_sha256'),
                                  resubmit_until=schemas.iso(int(until)), max_attempts=MAX_LIVE_ATTEMPTS)
        self._forget(self.ledger.entries[-1])
        return {'attempt': attempt, 'ledger': rref, 'max_attempts': MAX_LIVE_ATTEMPTS, 'resubmit_until': schemas.iso(int(until)),
                'resubmit_after_s': RESUBMIT_AFTER_S}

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
        cref = self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=ref, connector=rec,
                           reconciled_from_connector_audit=True)
        eff = [x.get('mode') for x in new if x['kind'] == 'DECISION']  # a recovered answer carries no mode: the journal does
        if rec['executed_now'] and eff != [LIVE_MODE]:
            raise GovernanceRefused('SAFETY VIOLATION: executed outside an effective %s: %s' % (LIVE_MODE, rec))
        rel = self._release(verdict, rec, cref)
        return dict(rec, released=rel) if rel else rec

    def record_outcome(self, verdict, measurement):
        """Finalize an executed LIVE verdict through the connector's own record_outcome (ACCEPTED/PENDING_MEASUREMENT -> COMPLETED).
        The measurement must come from a real measurement source; governance never manufactures one."""
        if self.connector is None:
            raise GovernanceRefused(NO_BINDING)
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
        ref = self.ledger.append('OUTCOME', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'],
                                 outcome=rec)
        self.learning.append('outcome', self.clock(), {
            'decision_id': verdict['decision_id'], 'verdict_ledger': verdict['ledger'], 'outcome_ledger': ref,
            'final_outcome': rec['final_outcome'], 'measurement': rec['measurement'],
            'time_to_recovery_s': (rec.get('outcome_evaluation') or {}).get('time_to_recovery_s')})
        return rec

    # ------------------------------------------------------------------ submit
    def submit(self, verdict):
        """An ALLOWED verdict's request to the connector Engine: a verified LIVE verdict goes to the bound connector
        (_submit_live); anything else is assessed in-process in OBSERVE/SHADOW with no executor (NoExecutor)."""
        if verdict['result'] != 'ALLOWED' or not verdict.get('connector_request'):
            return None
        req = verdict['connector_request']
        if verdict.get('effective_mode') == LIVE_MODE or req.get('requested_mode') == LIVE_MODE:
            return self._submit_live(verdict)
        mode = req['requested_mode']
        if mode not in SUBMIT_MODES or verdict['effective_mode'] not in SUBMIT_MODES:
            raise GovernanceRefused(NO_BINDING)
        d = os.path.join(self.state_dir, 'connector', mode.lower())
        os.makedirs(d, mode=0o700, exist_ok=True)
        cfgp = os.path.join(d, 'connector.json')
        conf = {'schema': eng.CONFIG_SCHEMA, 'principal': self.cfg['principal'], 'executor': {'kind': 'kubectl'}}
        if self.cfg.get('policy_path'):
            conf['policy_path'] = self.cfg['policy_path']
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
                       clock=self.clock, governed=False, env=self.env)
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
               'decision_hash': resp.get('decision_hash'), 'policy': resp.get('policy'),
               'checks': [{k: c.get(k) for k in ('check', 'ok', 'class')} for c in resp.get('checks') or []],
               'response_sha256': common.sha256_obj(resp), 'connector_audit_head': audit_head,
               'executor_factory_calls': calls, 'executed': executed}
        ref = self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'],
                                 connector=rec)
        self._learn_action(verdict, rec, ref)
        if calls or executed or (resp.get('mode') or {}).get('effective') not in SUBMIT_MODES:
            raise GovernanceRefused('SAFETY VIOLATION: the connector executed or built an executor: %s' % rec)
        return rec

    def _learn_action(self, verdict, rec, ref):
        self.learning.append('action', self.clock(), {
            'decision_id': verdict['decision_id'], 'verdict_ledger': verdict['ledger'], 'connector_ledger': ref,
            'mode': rec['mode'], 'status': rec['status'], 'final_outcome': rec.get('final_outcome'), 'executed': rec['executed'],
            'decision_hash': rec.get('decision_hash'), 'reasons': rec['reasons'],
            'execution_receipt_sha256': (rec.get('execution_receipt') or {}).get('sha256')})

    def govern(self, decision, trace=None, live_dir=None):
        v = self.evaluate(decision, trace, live_dir=live_dir)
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


def govern_sequences(state_dir, items, config=None, write_root=None, approve_high=None, env=None, campaign_record=None,
                     authority_file=None):
    """Govern every decision of every sequence with ONE Governor ledger, in global decided_at order (one ledger, one clock that
    never runs backwards across episodes), the injected replay clock = each decision's decided_at + 1 s.

    items      [{'sequence': seq, 'decisions': [d0, d1, ...], 'traces': [t0, t1, ...] or None}]  (load_sequence_dir order)
    config     governance config (default SEQUENCE_CONFIG); every limit comes from the remediation policy
    approve_high  --approve-high (auto | manual); a replay never executes, so its approval requests stay with the replay
               state (<state_dir>/approvals), never in the operator's approvals root
    write_root when given, <write_root>/<episode_ref>/governance-seq/dNNN/VERDICT.json (+ CONNECTOR.json) and
               <write_root>/<episode_ref>/governance-seq/SEQUENCE-GOVERNANCE.json are written once
    campaign_record, authority_file  the campaign record and the Brain's --authority file (pipeline run-seq only): a
               MODEL_AUTHORITY basis counts only on them (campaign_authority)
    Returns {'episodes': {episode_ref: SEQUENCE-GOVERNANCE record}, 'executor_factory_calls': n}."""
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
    env = dict(os.environ if env is None else env, **{appr.ROOT_ENV: os.path.join(os.path.abspath(state_dir), 'approvals')})
    with Governor(state_dir, SEQUENCE_CONFIG if config is None else config, clock=lambda: clock[0], approve_high=approve_high,
                  env=env, campaign_record=campaign_record, authority_file=authority_file) as g:
        for t0, ep, i, d, t, sp, seq in flat:
            clock[0] = max(clock[0], t0 + 1)
            v = g.evaluate(d, t, sequence_problems=sp)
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
            'execution': 'NEVER: a sequence replay has no connector binding; OBSERVE/SHADOW only'})
        out[ep] = rec
        if write_root:
            common.write_once(os.path.join(write_root, ep, 'governance-seq', 'SEQUENCE-GOVERNANCE.json'), rec)
    if calls:
        raise GovernanceRefused('SAFETY VIOLATION: %d executor factory calls while governing sequences' % calls)
    return {'episodes': out, 'executor_factory_calls': calls}


def mission_control_projection(v, g, allowed, now):
    """Mission Control odys.policy.evaluation.v1 + odys.safety.budget.v1 views of a verdict (their schemas, no extra fields).
    g: the remediation policy global block (None when the policy is unusable: no budget to show)."""
    if not g:
        return {'odys.policy.evaluation.v1': {'decision_id': str(v['decision_id']), 'policy_id': POLICY_ID,
                                              'rules': [{'rule_id': r['rule'], 'result': r['result']} for r in v['rules']]},
                'odys.safety.budget.v1': []}
    br = g['blast_radius']
    inwin = [a for a in allowed if now - a['ts'] < br['window_s']]
    used = sum(a['blast_radius']['services'] for a in inwin)
    pods = sum(a['blast_radius']['pods'] for a in inwin)
    pe = {'decision_id': str(v['decision_id']), 'policy_id': POLICY_ID,
          'rules': [{'rule_id': r['rule'], 'result': r['result']} for r in v['rules']],
          'blast_radius_budget': {'limit': br['max_services'], 'used': used}}
    w = {'from_s': now - br['window_s'], 'to_s': now}
    budgets = [{'budget_id': '%s:services' % POLICY_ID, 'scope': 'blast_radius.services', 'limit': br['max_services'],
                'consumed': used, 'window': w},
               {'budget_id': '%s:pods' % POLICY_ID, 'scope': 'blast_radius.pods', 'limit': br['max_pods'], 'consumed': pods,
                'window': w}]
    return {'odys.policy.evaluation.v1': pe, 'odys.safety.budget.v1': budgets}


OPERATION_SCHEMA = 'odys.live-operation.v1'
OPERATIONS_LOG = 'LIVE-OPERATIONS.jsonl'
OPERATION_STATEMENT = ('Operational record of one governed LIVE decision, projected read-only from the governance state: what was '
                       'observed, decided, authorized, submitted and measured. A recovery measured after an action is not proof '
                       'that the action caused it. This is not an evaluator truth record, and it authorizes nothing.')


def _executed_modules():
    if __package__ in (None, ''):
        from factory import decision_eval_executed as dx, executed_recovery as er  # noqa: E402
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


def _authorized_by(v):
    """Who authorized a live verdict's action: the approver of a HIGH action's approval (the OS user who ran `./odys approve`
    or "campaign configuration"), or the remediation policy for an automatic LOW action."""
    r = next((r for r in v['rules'] if r['rule'] == 'APPROVAL_REQUIRED'), None)
    if r and r['result'] == 'PASS':
        return '%s (%s)' % (r['values'].get('approver'), r['values'].get('approver_kind'))
    return 'remediation policy (LOW tier, automatic)'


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
                       'authorized_by': _authorized_by(v), 'cluster_context': la.get('cluster_context'),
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


EXECUTED_EVAL_DIR = os.path.join('eval-seq', 'executed')   # under <root>/<episode_ref>/, beside SEQUENCE-EVALUATION.json


def executed_eval_dir(root, decision):
    """<root>/<episode_ref>/eval-seq/executed: where `outcome` writes an executed-action evaluation by default."""
    ep = (decision.get('incident') or {}).get('episode_ref') if isinstance(decision, dict) else None
    if not isinstance(ep, str) or not LANE_EPISODE_RE.fullmatch(ep):
        raise GovernanceRefused('the decision names no usable episode_ref for its evaluation directory')
    return os.path.join(root, ep, EXECUTED_EVAL_DIR)


def _outcome(a):
    """`outcome` (live only): measure the one executed action of a governed LIVE decision on its sealed-stage telemetry,
    record the outcome once (executed_recovery.measure_and_record -> record_outcome) and write its executed-action evaluation
    (decision_eval_executed) on the evaluator plane: <--write-root>/<episode_ref>/eval-seq/executed/EXECUTED-EVAL-*.json, beside
    the episode's sequence evaluation, or into --eval-dir when given instead. Nothing is retried or executed; a pending
    measurement records nothing."""
    if __package__ in (None, ''):
        from factory import decision_eval as de, decision_eval_executed as dx, executed_recovery as er  # noqa: E402
    else:
        from . import decision_eval as de, decision_eval_executed as dx, executed_recovery as er
    G = er.gv  # one module identity for Governor, binding and refusals, however this file was started
    try:
        dec, cfg = common.read_json(a.decision), common.read_json(a.config)
        eval_dir = a.eval_dir or G.executed_eval_dir(a.write_root, dec)
        de._assert_evaluator_path(eval_dir)
        if not (G.load_config(cfg) or {}).get('live'):
            raise G.GovernanceRefused('an outcome needs the live lane (the --config live block)')
        binding = G.operator_binding(a.connector_state, a.connector_config)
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
                ev = dx.evaluate_executed(gov, dec, v, rec)
                path = dx.write(eval_dir, ev)
                gov.learning.append('evaluation', gov.clock(), {'decision_id': v['decision_id'], 'verdict_ledger': v['ledger'],
                                                                'evaluation_sha256': common.sha256_file(path),
                                                                'measurement_sha256': rec['content_sha256']})
    except (G.GovernanceRefused, er.MeasurementRefused, de.Refused, OSError, ValueError, KeyError, TypeError,
            AttributeError) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    print(json.dumps({'status': rec['status'], 'outcome': rec['outcome'], 'reasons': rec['reasons'],
                      'measurement_sha256': rec['content_sha256'] if path else None, 'evaluation': path,
                      'connector_final_outcome': (out['outcome'] or {}).get('final_outcome')}, indent=1, sort_keys=True))
    return 0 if path else 5


def _approvals_cmd(a):
    """`pending`, `approve <decision_hash>`, `deny <decision_hash>`: the approvals of HIGH actions, as files bound to the decision
    hash (connector/approvals.py; Mission Control only reads them) under the one approvals root (ODYS_APPROVALS_DIR, absolute,
    else <local home>/connector/approvals). The approver is the OS user running this command; nobody else's name is recorded.
    An approvals root that is not this user's own, or cannot be read or written, is refused (APPROVALS_UNAVAILABLE)."""
    now = eng.now()
    try:
        box = appr.Approvals(appr.default_root())
        if a.cmd == 'approvals-root':
            print(box.root)
            return 0
        if a.cmd == 'pending':
            print(json.dumps({'approvals_dir': box.root, 'pending': box.pending(now)}, indent=1, sort_keys=True))
            return 0
        if not appr.HASH_RE.fullmatch(a.decision_hash):
            raise appr.ApprovalRefused('a decision hash is 64 lowercase hex characters')
        rec = (box.approve if a.cmd == 'approve' else box.deny)(a.decision_hash, now, reason=a.reason, channel=a.channel)
    except appr.ApprovalRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    print(json.dumps(rec, indent=1, sort_keys=True))
    return 0


def main(argv=None):
    ap = argparse.ArgumentParser(description='ODYS governance: decision.v2 -> verdict -> the connector Engine')
    sub = ap.add_subparsers(dest='cmd', required=True)
    g = sub.add_parser('govern', allow_abbrev=False)
    g.add_argument('--state', required=True)
    g.add_argument('--decision', required=True)
    g.add_argument('--trace')
    g.add_argument('--config')
    g.add_argument('--clock', type=float, help='injected epoch seconds (default: the decision decided_at + 1 s, replay)')
    g.add_argument('--approve-high', choices=pol.APPROVE_HIGH, help='auto: approve HIGH actions at once, recorded as '
                                                                   '"auto-approved by campaign configuration" (the only source of this setting)')
    g.add_argument('--connector-state', help='live only: the connector Engine state directory (absolute)')
    g.add_argument('--connector-config', help='live only: the connector config (absolute, owner 0600)')
    g.add_argument('--live-dir', help='live only: the Arena live-lane episode directory <live.lane_root>/<episode-id> holding '
                                      'the sealed BrainView the decision binds (inputs.brainview_sha256)')
    q = sub.add_parser('govern-sequences', help='one ledger over every decision of the given sequence directories')
    q.add_argument('--state', required=True)
    q.add_argument('--sequence-dir', action='append', required=True, help='sequence.json + d000/, d001/, ... (repeatable)')
    q.add_argument('--write-root', help='write <root>/<episode_ref>/governance-seq/...')
    q.add_argument('--config')
    q.add_argument('--approve-high', choices=pol.APPROVE_HIGH)
    o = sub.add_parser('outcome', allow_abbrev=False, help='live only: measure, record once and evaluate the executed action '
                                                         'of one governed LIVE decision')
    for opt in ('--state', '--decision', '--config', '--connector-state', '--connector-config'):
        o.add_argument(opt, required=True)
    o.add_argument('--stage-dir', required=True, help='the sealed stage (prometheus-export/) of the action target namespace')
    w = o.add_mutually_exclusive_group(required=True)
    w.add_argument('--write-root', help='evaluator-plane run root: the odys.decision-eval.executed.v1 record goes to '
                                        '<root>/<episode_ref>/eval-seq/executed/EXECUTED-EVAL-*.json')
    w.add_argument('--eval-dir', help='instead of --write-root: the exact evaluator-plane directory for the record')
    p = sub.add_parser('operations', allow_abbrev=False, help='read-only: write the odys.live-operation.v1 records of a '
                                                               'governance state for Mission Control --live-operations')
    p.add_argument('--state', required=True)
    p.add_argument('--out', required=True, help='a new (or empty) directory')
    sub.add_parser('pending', allow_abbrev=False, help='the open approval requests of HIGH actions')
    sub.add_parser('approvals-root', allow_abbrev=False, help='print the one approvals root (ODYS_APPROVALS_DIR, else '
                                                              '<local home>/connector/approvals), e.g. for odys-brain-server --approvals')
    for name in ('approve', 'deny'):
        x = sub.add_parser(name, allow_abbrev=False, help='%s the HIGH action with this decision hash (approver: this OS user)' % name)
        x.add_argument('decision_hash')
        x.add_argument('--reason')
        x.add_argument('--channel', choices=appr.CHANNELS, default='cli',
                       help='where the person decides, recorded as the decision channel (Mission Control passes mission-control)')
    a = ap.parse_args(argv)
    if a.cmd in ('pending', 'approve', 'deny', 'approvals-root'):
        return _approvals_cmd(a)
    if a.cmd == 'outcome':
        return _outcome(a)
    if a.cmd == 'operations':
        return _operations(a)
    if a.cmd == 'govern-sequences':
        items = []
        for d in a.sequence_dir:
            seq, decs, trs = load_sequence_dir(d)
            items.append({'sequence': seq, 'decisions': decs, 'traces': trs})
        try:
            res = govern_sequences(a.state, items, common.read_json(a.config) if a.config else None, a.write_root,
                                   approve_high=a.approve_high)
        except GovernanceRefused as e:
            print('REFUSED: %s' % e, file=sys.stderr)
            return 3
        print(json.dumps({ep: r['counts'] for ep, r in res['episodes'].items()}, indent=1, sort_keys=True))
        print('executor_factory_calls %d' % res['executor_factory_calls'])
        return 0
    dec = common.read_json(a.decision)
    tr = common.read_json(a.trace) if a.trace else None
    cfg = common.read_json(a.config) if a.config else None
    binding = None
    try:
        if a.connector_state or a.connector_config or a.live_dir:
            if not (a.connector_state and a.connector_config and a.live_dir):
                raise GovernanceRefused('a live submission needs --connector-state, --connector-config and --live-dir together')
            if a.clock is not None:
                raise GovernanceRefused('a live submission runs on the wall clock: an injected (replay) --clock is refused')
            if not (load_config(cfg) or {}).get('live'):
                raise GovernanceRefused('the connector options need the live lane (the --config live block)')
            binding = operator_binding(a.connector_state, a.connector_config)
            clock = eng.now  # a live submission never runs on an injected (replay) time
        else:
            t = a.clock if a.clock is not None else ts(dec['decided_at']) + 1
            clock = lambda: t  # noqa: E731
        with Governor(a.state, cfg, clock=clock, connector=binding, approve_high=a.approve_high) as gov:
            out = gov.govern(dec, tr, live_dir=a.live_dir)
    except GovernanceRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    v = out['verdict']
    print(json.dumps({'result': v['result'], 'refusals': [(r['rule'], r['detail']) for r in v['refusals']], 'action': v['action'],
                      'effective_mode': v['effective_mode'], 'decision_hash': v.get('decision_hash'),
                      'approval_request': v.get('approval_request'), 'connector': out['connector']}, indent=1, sort_keys=True))
    return 0 if v['result'] == 'ALLOWED' else 4


if __name__ == '__main__':
    sys.exit(main())
