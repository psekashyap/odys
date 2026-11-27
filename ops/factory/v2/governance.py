"""ODYS governed remediation: odys.decision.v2 -> governance verdict (ALLOWED | REFUSED) -> connector in OBSERVE or SHADOW only.

Governance EXTENDS the connector (connector/engine.py, connector/policy.py); it does not replace it. It is the stateful layer that
odys.decision.v2 needs before a decision becomes a brain-request.v1:
  CONTRACT_VALID      the decision (and its trace, when given) passes contracts/odys_contracts.py, seal included;
  MODE_ALLOWED        decision mode OBSERVE or SHADOW and not above the operator's governance mode. AUTO_RECOVER is refused:
                      C0 (live application remediation) is not implemented, so nothing in this module can request it;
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

  python3 -I -B ops/factory/v2/governance.py govern --state DIR --decision D.json [--trace T.json] [--clock EPOCH] [--approval REF]
"""
import argparse
import copy
import fcntl
import importlib.util
import json
import os
import re
import sys

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common  # noqa: E402
    from v2.connector import engine as eng, policy as pol, schemas  # noqa: E402
else:
    from . import common
    from .connector import engine as eng, policy as pol, schemas

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
VERDICT_SCHEMA = 'odys.governance.verdict.v1'
CONFIG_SCHEMA = 'odys.governance.config.v1'
SUBMIT_MODES = ('OBSERVE', 'SHADOW')     # the only modes governance ever submits; AUTO_RECOVER needs C0 (not implemented)
C0_REFUSAL = 'LIVE_EXECUTION_BLOCKED: AUTO_RECOVER needs C0, which is not implemented'
LEDGER = 'GOVERNANCE-LEDGER.jsonl'
LOCK = 'GOVERNANCE.lock'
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


def brain_request(decision, action, mode, now, cfg):
    """The brain-request.v1 an ALLOWED action becomes. mode is OBSERVE or SHADOW; anything else is refused."""
    if mode not in SUBMIT_MODES:
        raise GovernanceRefused(C0_REFUSAL if mode == 'AUTO_RECOVER' else 'mode %r is not submittable' % (mode,))
    ep = str(decision['incident']['episode_ref'])
    did = request_decision_id(decision)
    params = {k: v for k, v in action.get('params', {}).items()}
    req = {'schema': schemas.REQUEST_SCHEMA, 'decision_id': did, 'issued_at': schemas.iso(int(now)),
           'correlation': {'experiment_id': ep.lower(), 'incident_id': re.sub(r'[^A-Za-z0-9._-]', '-', decision['incident']['incident_id'])[:95]},
           'requested_mode': mode, 'action': {'type': action['kind'], 'params': params},
           'target': parse_target(action['target'], ep, cfg['namespace_template']),
           'evidence_ref': 'odys.decision.v2:sha256:%s' % decision['seal']['content_sha256'],
           'authorization_context': {'principal': cfg['principal']}, 'ttl_s': cfg['request_ttl_s'],
           'idempotency_key': ('idem-act-' + action['idempotency_key']) if action.get('idempotency_key')
           else 'idem-gov-' + decision['seal']['content_sha256'][:40]}
    return req


class NoExecutor:
    """The only executor factory governance ever hands the connector: it refuses and counts. calls stays 0 by construction."""
    calls = 0

    def __call__(self, cfg, escalation_dir):
        NoExecutor.calls += 1
        raise eng.EngineRefused('governance: no executor exists (C0 not implemented)')


# ------------------------------------------------------------------------------------------------------------ governor
class Governor:
    def __init__(self, state_dir, config=None, clock=None):
        if clock is None:
            raise GovernanceRefused('an injected clock is required (deterministic refill)')
        self.cfg = load_config(config)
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
    def evaluate(self, decision, trace=None, approval_ref=None, sequence_problems=None):
        """The governance verdict for one sealed decision (recorded in the ledger). An ALLOWED decision is idempotent per content;
        a REFUSED one is re-evaluated (e.g. once a human approval exists or a cooldown has passed). sequence_problems (a list, from
        govern_sequences) adds the SEQUENCE_VALID rule."""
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
        req = brain_request(decision, act, eff or 'OBSERVE', now, self.cfg)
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
            rule('APPROVAL_REQUIRED', not why, '; '.join(why), action=kind, approval_ref=approval_ref,
                 approval_floor=list(pol.APPROVAL_FLOOR))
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
        return self._record(decision, sha, rules, action, eff, (req, after, appr_sha), now, seqf)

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
        req, after, appr_sha = extra or (None, {}, None)
        v = {'schema': VERDICT_SCHEMA, 'decision_id': decision.get('decision_id') if ok else None, 'decision_sha256': sha,
             'incident_id': ((decision.get('incident') or {}).get('incident_id')) if ok else None,
             'data_state': decision.get('data_state') if ok else None, 'result': result, 'action': action if not failed else
             (action and dict(action, refused=True)), 'effective_mode': eff,
             'refusals': [{'rule': r['rule'], 'detail': r['detail'], 'values': r['values']} for r in failed], 'rules': rules,
             'evaluated_at': schemas.iso(int(now)), 'evaluated_at_ts': now,
             'policy': {'policy_id': self.cfg['policy_id'], 'version': self.cfg['version'], 'config_sha256': self.cfg_sha256},
             'approval_sha256': appr_sha if not failed else None, 'execution': 'NEVER: C0 is not implemented; OBSERVE/SHADOW only',
             'connector_request': req if (not failed and req) else None}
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
        if sha:
            self.by_sha[sha] = v
        return v

    # ------------------------------------------------------------------ submit
    def submit(self, verdict):
        """Replay an ALLOWED verdict's request through the connector Engine (OBSERVE/SHADOW; executor disabled and never built)."""
        if verdict['result'] != 'ALLOWED' or not verdict.get('connector_request'):
            return None
        req = verdict['connector_request']
        mode = req['requested_mode']
        if mode not in SUBMIT_MODES or verdict['effective_mode'] not in SUBMIT_MODES:
            raise GovernanceRefused(C0_REFUSAL)
        d = os.path.join(self.state_dir, 'connector', mode.lower())
        os.makedirs(d, mode=0o700, exist_ok=True)
        cfgp = os.path.join(d, 'connector.json')
        conf = {'schema': eng.CONFIG_SCHEMA, 'mode': mode, 'principal': self.cfg['principal'],
                'executor': {'enabled': False, 'kind': 'kubectl'}}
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
        self.ledger.append('CONNECTOR', self.clock(), decision_id=verdict['decision_id'], verdict_ref=verdict['ledger'], connector=rec)
        if calls or executed or (resp.get('mode') or {}).get('effective') not in SUBMIT_MODES:
            raise GovernanceRefused('SAFETY VIOLATION: the connector executed or built an executor: %s' % rec)
        return rec

    def govern(self, decision, trace=None, approval_ref=None):
        v = self.evaluate(decision, trace, approval_ref)
        c = None if v.get('idempotent_replay') or v.get('disposition') == 'DUPLICATE_OF_ALLOWED' else self.submit(v)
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


def main(argv=None):
    ap = argparse.ArgumentParser(description='ODYS governance: decision.v2 -> verdict -> connector (OBSERVE/SHADOW only)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    g = sub.add_parser('govern')
    g.add_argument('--state', required=True)
    g.add_argument('--decision', required=True)
    g.add_argument('--trace')
    g.add_argument('--config')
    g.add_argument('--clock', type=float, help='injected epoch seconds (default: the decision decided_at + 1 s, replay)')
    g.add_argument('--approval')
    q = sub.add_parser('govern-sequences', help='one ledger over every decision of the given sequence directories')
    q.add_argument('--state', required=True)
    q.add_argument('--sequence-dir', action='append', required=True, help='sequence.json + d000/, d001/, ... (repeatable)')
    q.add_argument('--write-root', help='write <root>/<episode_ref>/governance-seq/...')
    q.add_argument('--config')
    q.add_argument('--approvals', help='JSON {decision_id or idempotency_key: approval_ref}')
    a = ap.parse_args(argv)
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
    t = a.clock if a.clock is not None else ts(dec['decided_at']) + 1
    with Governor(a.state, cfg, clock=lambda: t) as gov:
        out = gov.govern(dec, tr, a.approval)
    v = out['verdict']
    print(json.dumps({'result': v['result'], 'refusals': [(r['rule'], r['detail']) for r in v['refusals']], 'action': v['action'],
                      'effective_mode': v['effective_mode'], 'connector': out['connector']}, indent=1, sort_keys=True))
    return 0 if v['result'] == 'ALLOWED' else 4


if __name__ == '__main__':
    sys.exit(main())
