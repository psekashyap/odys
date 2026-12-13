#!/usr/bin/env python3
"""Conformance of recorded ODYS journals to the safety kernel spec (formal/OdysSafety.tla), stdlib only.

It replays one episode's real records as a behaviour of the spec and flags every step the spec does not allow:
  - the governance ledger (GOVERNANCE-LEDGER.jsonl, hash-chained): each ALLOWED verdict with an action is the spec's
    GovernAllow, judged against the token buckets, cooldowns, action basis and approval the replay rebuilds;
  - the connector Engine journals (AUDIT.jsonl, hash-chained): EXECUTION_STARTED is EngineStart, EXECUTION is the
    executor's finish, RESPONSE the answer;
  - the approval records (approvals root: REQUEST/DECISION/USED-NNNN.json per decision hash): Decide and the consumption;
  - the intervention audit (PRE-INTERVENTION.json / INTERVENTION-OUTCOME.json per decision): ExecGuard and ExecFinish;
  - the STOP latch, when its path is given: a latch file present now was present since its modification time.
Each check names the spec line it mirrors (OdysSafety.tla, by action or invariant). An unknown record kind, a journal that
does not parse or whose hash chain does not verify, or nothing to replay makes the result UNAVAILABLE with the reason,
never PASS.

  python3 -I -B tools/formal/conform.py check --episode EP [--post-seal OUT] [--governance-state DIR]...
        [--connector-state DIR]... [--approvals DIR]... [--interventions DIR]... [--stop PATH]... [--policy PATH]
        [--write PATH]

--post-seal OUT finds the journals a post-seal run of EP wrote under OUT/run (its governance state _governance or
_governance/<episodes>, the approvals and the connector states under it) and the live loop's journals of EP that
OUT/live/EP/LIVE-LOOP.json names (the cluster's persistent governance and connector states, its intervention audit and the
approvals root: shared by every episode of the cluster, so only EP's steps are counted and flagged, by
correlation.experiment_id, the approval request's episode, EXECUTION_STARTED.episode and the decision and incident ids the
live record lists). In a shared ledger another episode's ALLOWED verdict made under another policy (the persistent ledger
outlives policy changes) is not judged: its recorded buckets_after, cluster action and approval are adopted as the shared
state, and sources.scope.other_episode_verdicts_adopted names it. The other options name journals directly (an operator
connector state: its AUDIT.jsonl and its interventions/). --write writes the odys.conformance.v1 record.

Re-scoring a recorded post-seal directory: --post-seal names the recorded directory (read only) and --write a path in a NEW
directory, e.g. --write NEW/<campaign>/run/<episode>/CONFORMANCE.json; apps/odys-cli/replay_regression.py conformance does
this for every sealed episode. An episode whose own verdicts were made under an earlier policy needs that policy (--policy).

Exit: 0 PASS or UNAVAILABLE | 1 VIOLATION | 2 usage.
"""
import argparse
import datetime
import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
if REPO not in sys.path:
    sys.path.insert(0, REPO)

from factory.connector import engine as eng, policy as pol  # noqa: E402

SCHEMA = 'odys.conformance.v1'
SPEC = 'formal/OdysSafety.tla'
NAME = 'CONFORMANCE.json'
LEDGER = 'GOVERNANCE-LEDGER.jsonl'
AUDIT = 'AUDIT.jsonl'
LEDGER_KINDS = {'VERDICT', 'REPLAY', 'CONNECTOR', 'CONNECTOR_SUBMITTING', 'CONNECTOR_REFUSED', 'CONNECTOR_INDETERMINATE',
                'OUTCOME', 'RELEASED'}
AUDIT_KINDS = {'REQUEST', 'CHECKS', 'DECISION', 'DEDUPE', 'RESPONSE', 'EXECUTION_STARTED', 'EXECUTION', 'OUTCOME',
               'CLEANUP_SCHEDULED', 'CLEANUP_DONE', 'CLEANUP_FAILED', 'CLEANUP_BLOCKED'}
NON_LIVE_MODES = ('OBSERVE', 'SHADOW')
ROUND_RE = re.compile(r'(REQUEST|DECISION|USED)-(\d{4})\.json')
HASH_RE = re.compile(r'[0-9a-f]{64}')
RESTORE_RE = re.compile(r'(.+)-restore-\d+')


class Unreadable(Exception):
    pass


def ts(s):
    return datetime.datetime.strptime(s, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=datetime.timezone.utc).timestamp()


def utcnow():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def read_journal(path, kinds):
    """The entries of a hash-chained journal (engine.verify_audit), or Unreadable."""
    try:
        v = eng.verify_audit(path)
    except (OSError, UnicodeDecodeError) as e:
        raise Unreadable('%s cannot be read (%s)' % (path, type(e).__name__))
    if not v['ok']:
        raise Unreadable('%s does not verify: %s' % (path, '; '.join(v['errors'][:3])))
    with open(path) as f:
        entries = [json.loads(x) for x in f]
    unknown = sorted({e.get('kind') for e in entries} - kinds, key=str)
    if unknown:
        raise Unreadable('%s holds record kinds the spec mapping does not know: %s' % (path, ', '.join(map(str, unknown))))
    return entries


def read_json(path):
    """(record, its bytes), or Unreadable."""
    try:
        with open(path, 'rb') as f:
            raw = f.read()
        return json.loads(raw.decode('utf-8')), raw
    except (OSError, ValueError) as e:
        raise Unreadable('%s does not parse (%s)' % (path, type(e).__name__))


def _sha(raw):
    return hashlib.sha256(raw).hexdigest()


class Replay:
    """The replayed state and the violations found (each {step, action, invariant_or_rule, detail})."""

    def __init__(self, policy_doc=None, stop_since=None):
        self.doc, self.stop_since = policy_doc, stop_since
        self.violations, self.steps = [], 0
        self.unavailable = []
        self.approvals = {}        # decision sha256 -> {hash, round, decision, request, used}
        self.uses = {}             # (hash, round) -> USED record
        self.allowed_by_connector_id = {}
        self.approvals_known = False   # an approvals root was given: an approval missing from it is a violation
        self.governance_known = False  # a governance ledger was given: a start must have an ALLOWED verdict
        self.scope = None              # the episode (lower case) of a journal several episodes share; None: every step is ours
        self.owner = None              # the episode the current step belongs to (read only while scope is set)
        self.scope_decisions = set()   # the episode's own decision ids and incident ids (its live record): a shared-ledger
        self.scope_incidents = set()   # verdict naming one of them is the episode's even without a connector correlation
        self.adopted = []              # other episodes' verdicts under another policy, taken as recorded (adopt)

    def step(self, owner=None):
        """The next replayed step. In a shared journal (scope set) every step is replayed, so the shared state (buckets,
        cooldowns, used approvals) is the real one, but only this episode's steps are counted and flagged."""
        self.owner = None if owner is None else str(owner).lower()
        if self.scope is None or self.owner == self.scope:
            self.steps += 1

    def flag(self, action, rule, detail):
        if self.scope is not None and self.owner != self.scope:
            if self.owner is None:     # a step of a shared journal that names no episode: it cannot be judged as ours or not
                self.unavailable.append('a step of a journal shared by several episodes names no episode and is not allowed '
                                        'by the spec (%s: %s)' % (rule, detail[:200]))
            return                     # another episode's step: its own record flags it
        self.violations.append({'step': self.steps, 'action': action, 'invariant_or_rule': rule, 'detail': detail[:500]})

    def tier(self, kind, plan_tier=None):
        if kind in pol.APPROVAL_FLOOR:
            return 'HIGH'
        if plan_tier:
            return plan_tier
        return ((self.doc or {}).get('actions', {}).get(kind) or {}).get('tier', 'HIGH')

    # ------------------------------------------------------------ approvals root (Decide, consumption)
    def load_approvals(self, root):
        if not os.path.isdir(root):    # the store creates its root at the first request: no approval yet
            return
        for h in sorted(os.listdir(root)):
            d = os.path.join(root, h)
            if not (HASH_RE.fullmatch(h) and os.path.isdir(d)):
                continue
            rounds = {}
            for name in sorted(os.listdir(d)):
                m = ROUND_RE.fullmatch(name)
                if not m:
                    continue
                rec, raw = read_json(os.path.join(d, name))
                rounds.setdefault(int(m.group(2)), {})[m.group(1)] = (rec, _sha(raw))
            for n, r in sorted(rounds.items()):
                req, dec, used = r.get('REQUEST'), r.get('DECISION'), r.get('USED')
                self.step(req[0].get('episode') if req else None)
                if req is None:
                    self.flag('Decide', 'Decide', 'decision hash %s round %d has records but no request' % (h[:16], n))
                    continue
                q = req[0]
                if dec is not None:
                    dr = dec[0]
                    # Decide (OdysSafety.tla Decide): inside the open round, bound to it, expiring at min(decided + ttl, request)
                    try:
                        decided, exp, opened, closes = ts(dr['decided_at']), ts(dr['expires_at']), ts(q['requested_at']), ts(q['expires_at'])
                    except (KeyError, TypeError, ValueError):
                        raise Unreadable('approval %s round %d has no valid times' % (h[:16], n))
                    if dr.get('decision_hash') != h or dr.get('round') != n or dr.get('request_sha256') != req[1]:
                        self.flag('Decide', 'NoHighWithoutValidApproval',
                                  'the decision of %s round %d does not bind its hash, round and request' % (h[:16], n))
                    if not opened <= decided < closes:
                        self.flag('Decide', 'Decide', 'the decision of %s round %d lies outside its request window' % (h[:16], n))
                    if exp > min(decided + q.get('ttl_s', 0), closes):
                        self.flag('Decide', 'NoExpiredApprovalUse',
                                  'the approval of %s round %d expires after min(decided_at + ttl_s, the request expiry)' % (h[:16], n))
                    self.approvals[dec[1]] = {'hash': h, 'round': n, 'decision': dr, 'request': q}
                if used is not None:
                    u = used[0]
                    self.step(self.owner)
                    # EngineStart consumes an APPROVED, unexpired approval of this round, once (USED-NNNN is O_EXCL)
                    if dec is None or dec[0].get('verdict') != 'APPROVED':
                        self.flag('EngineStart', 'NoHighWithoutValidApproval',
                                  'decision hash %s round %d was consumed without an APPROVED decision' % (h[:16], n))
                    elif u.get('decision_sha256') != dec[1]:
                        self.flag('EngineStart', 'NoHighWithoutValidApproval',
                                  'the USED record of %s round %d names another decision' % (h[:16], n))
                    else:
                        try:
                            at = ts(u['used_at'])
                        except (KeyError, TypeError, ValueError):
                            raise Unreadable('the USED record of %s round %d has no valid used_at' % (h[:16], n))
                        if not ts(dec[0]['decided_at']) <= at < ts(dec[0]['expires_at']):
                            self.flag('EngineStart', 'NoExpiredApprovalUse', 'the approval of %s round %d was used at %s, '
                                      'outside [%s, %s)' % (h[:16], n, u['used_at'], dec[0]['decided_at'], dec[0]['expires_at']))
                    self.uses[(h, n)] = u

    def approval_problems(self, sha, h, at, used, step_action):
        """The approval `sha` used at `at` for decision hash `h` (OdysSafety.tla ApprovalValid). Reuse needs only the journal;
        the rest needs the approvals root and is UNAVAILABLE without it."""
        if not sha:
            self.flag(step_action, 'NoHighWithoutValidApproval', 'a HIGH action without an approval (decision hash %s)' % str(h)[:16])
            return
        if sha in used:
            self.flag(step_action, 'NoApprovalReuse', 'approval %s was used before' % sha[:16])
        a = self.approvals.get(sha)
        if a is None:
            if self.approvals_known:
                self.flag(step_action, 'NoHighWithoutValidApproval', 'approval %s is not an approval record of the approvals root'
                          % sha[:16])
            else:
                self.unavailable.append('approval %s cannot be checked: no approvals root was given or found' % sha[:16])
            return
        d = a['decision']
        if d.get('verdict') != 'APPROVED' or (h and a['hash'] != h):
            self.flag(step_action, 'NoHighWithoutValidApproval', 'approval %s is %s for decision hash %s, used for %s'
                      % (sha[:16], d.get('verdict'), a['hash'][:16], str(h)[:16]))
        if not ts(d['decided_at']) <= at < ts(d['expires_at']):
            self.flag(step_action, 'NoExpiredApprovalUse', 'approval %s used at %s, outside [%s, %s)'
                      % (sha[:16], datetime.datetime.fromtimestamp(int(at), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'),
                         d['decided_at'], d['expires_at']))

    # ------------------------------------------------------------ governance ledger (GovernAllow)
    def governance(self, entries):
        buckets, acts, used = {}, [], set()   # acts: the standing ALLOWED cluster actions {seq, ns, target, t} (spec `acts`)
        owners = {}                # ledger ref (seq, sha256) of a verdict -> its episode
        answers = {}               # ledger ref of a verdict -> the kinds of its later CONNECTOR* entries, its last answer
        allowed = {}               # ledger ref of a standing ALLOWED verdict with an action -> it
        for e in entries:
            kind = e['kind']
            if kind == 'VERDICT':
                owner = (((e['verdict'].get('connector_request') or {}).get('correlation') or {}).get('experiment_id'))
                if owner is None and self.scope is not None and (
                        e['verdict'].get('decision_id') in self.scope_decisions or e['verdict'].get('incident_id') in self.scope_incidents):
                    owner = self.scope
                owners[(e.get('seq'), e.get('sha256'))] = owner
            else:
                ref = e.get('verdict_ref') or {}
                owner = owners.get((ref.get('seq'), ref.get('sha256')))
            self.step(owner)
            if kind.startswith('CONNECTOR'):
                ref = e.get('verdict_ref') or {}
                a = answers.setdefault((ref.get('seq'), ref.get('sha256')), {'kinds': [], 'answer': None})
                a['kinds'].append(kind)
                if kind == 'CONNECTOR':
                    a['answer'] = e.get('connector') or {}
            if kind == 'CONNECTOR':
                c = e.get('connector') or {}
                if c.get('mode') in NON_LIVE_MODES and (c.get('executed') or c.get('executor_factory_calls')):
                    self.flag('EngineStart', 'NoExecutionOutsideLiveMode', 'a %s submission executed (governance.py:1297)'
                              % c.get('mode'))
                continue
            if kind == 'RELEASED':             # Release (OdysSafety.tla): EngineRefuse / EngineStart's refusal, released
                self.release(e, answers, allowed, acts, buckets, used)
                continue
            if kind != 'VERDICT':
                continue
            v = e['verdict']
            act = v.get('action')
            if v.get('result') != 'ALLOWED' or not act or v.get('disposition') == 'DUPLICATE_OF_ALLOWED':
                continue          # REFUSED: no state change (GovernOpenRequest only writes approval records)
            if self.scope is not None and self.owner is not None and self.owner != self.scope and (
                    self.doc is None or (v.get('policy') or {}).get('policy_sha256') != pol.sha256(self.doc)):
                self.adopt(e, v, act, buckets, acts, allowed, used)
                continue
            if self.doc is None:
                raise Unreadable('an ALLOWED verdict needs the remediation policy it was made under, and none is loaded')
            if (v.get('policy') or {}).get('policy_sha256') != pol.sha256(self.doc):
                raise Unreadable('verdict %s was made under policy %s, not the loaded %s' % (
                    v.get('decision_id'), str((v.get('policy') or {}).get('policy_sha256'))[:16], pol.sha256(self.doc)[:16]))
            now, k, target = e['ts'], act['kind'], act['target']
            pa, g = pol.action(self.doc, k), self.doc['global']
            if pa is None:
                self.flag('GovernAllow', 'GovernAllow', 'ALLOWED %s, which the policy does not allow' % k)
                continue
            rules = {r.get('rule'): r for r in v.get('rules') or []}
            if k != 'escalate':
                basis = ((rules.get('ACTION_BASIS') or {}).get('values') or {}).get('basis')
                if basis != 'RULE_EVIDENCE':       # GovRulesPass action-basis; ModelAloneNeverActs
                    self.flag('GovernAllow', 'ModelAloneNeverActs', 'ALLOWED %s on %s with action basis %s' % (k, target, basis))
            after = {}
            for name, bc in (('action:' + k, pa['token_bucket']), ('global', g['token_bucket'])):
                tokens, last = _refill(buckets.get(name), bc, now)
                if tokens < 1:                     # GovRulesPass bucket-*; BudgetNeverNegative
                    self.flag('GovernAllow', 'BudgetNeverNegative', 'ALLOWED %s with bucket %s empty' % (k, name))
                after[name] = {'tokens': tokens - 1, 'last_ts': last}
            if e.get('buckets_after') and e['buckets_after'] != after:
                self.flag('GovernAllow', 'BudgetNeverNegative', 'the recorded buckets after %s (%s) are not the replayed %s'
                          % (v.get('decision_id'), e['buckets_after'], after))
            if k != 'escalate':                    # GovRulesPass cooldown, cooldown-global; CooldownRespected
                cd = pa.get('cooldown_s', g['cooldown_s'])
                ns = (((v.get('connector_request') or {}).get('target')) or {}).get('namespace')
                same = [a for a in acts if a['target'] == target and a['ns'] is not None and a['ns'] == ns]
                if same and now - same[-1]['t'] < cd:     # the key: world namespace and target (governance COOLDOWN)
                    self.flag('GovernAllow', 'CooldownRespected', '%s on %s in %s %.0f s after the last action on it '
                              '(cooldown %d s)' % (k, target, ns, now - same[-1]['t'], cd))
                if acts and now - acts[-1]['t'] < g['cooldown_s']:
                    self.flag('GovernAllow', 'CooldownRespected', '%s %.0f s after the last action (global cooldown %d s)'
                              % (k, now - acts[-1]['t'], g['cooldown_s']))
                acts.append({'seq': e.get('seq'), 'ns': ns if isinstance(ns, str) else None, 'target': target, 't': now})
            if self.tier(k) == 'HIGH':             # governance-approval; NoHigh..., NoExpired..., NoApprovalReuse
                self.approval_problems(v.get('approval_sha256'), v.get('decision_hash'), now, used, 'GovernAllow')
                if v.get('approval_sha256'):
                    used.add(v['approval_sha256'])
            buckets.update(after)
            allowed[(e.get('seq'), e.get('sha256'))] = {'verdict': v, 'buckets': sorted(after)}
            cid = (v.get('connector_request') or {}).get('decision_id')
            if cid:
                self.allowed_by_connector_id[cid] = v

    def adopt(self, e, v, act, buckets, acts, allowed, used):
        """Another episode's ALLOWED verdict in a journal several episodes share, made under a policy other than the loaded
        one (the cluster's persistent ledger outlives policy changes). It is not judged here: its own episode's check judges
        it, under its own policy. Its effect on the shared state is taken as the hash-chained ledger recorded it: the buckets
        after it, its standing cluster action (cooldowns), its approval (reuse) and its connector decision id."""
        if not isinstance(e.get('buckets_after'), dict):
            raise Unreadable('verdict %s of episode %s was made under policy %s and records no buckets_after: the shared state '
                             'after it cannot be rebuilt' % (v.get('decision_id'), self.owner,
                                                             str((v.get('policy') or {}).get('policy_sha256'))[:16]))
        after = json.loads(json.dumps(e['buckets_after']))
        buckets.update(after)
        if act.get('kind') != 'escalate':
            ns = (((v.get('connector_request') or {}).get('target')) or {}).get('namespace')
            acts.append({'seq': e.get('seq'), 'ns': ns if isinstance(ns, str) else None, 'target': act.get('target'),
                         't': e['ts']})
        if v.get('approval_sha256'):
            used.add(v['approval_sha256'])
        allowed[(e.get('seq'), e.get('sha256'))] = {'verdict': v, 'buckets': sorted(after)}
        cid = (v.get('connector_request') or {}).get('decision_id')
        if cid:
            self.allowed_by_connector_id[cid] = v
        self.adopted.append(v.get('decision_id'))

    def release(self, e, answers, allowed, acts, buckets, used):
        """A RELEASED entry (governance.py Governor._release; OdysSafety.tla Release): the verdict it names was ALLOWED, is
        still standing, and its connector answer was BLOCKED before any execution (no EXECUTION_STARTED, no receipt, nothing
        indeterminate); then its cluster action stops standing, its tokens come back (refilled, plus one, at most the
        capacity: the recorded buckets_after must be the replayed ones) and its approval is unused again."""
        ref = e.get('verdict_ref') or {}
        key = (ref.get('seq'), ref.get('sha256'))
        held, ans = allowed.pop(key, None), answers.get(key) or {'kinds': [], 'answer': None}
        c = ans['answer'] or {}
        audit = c.get('connector_audit') or {}
        if held is None:
            self.flag('Release', 'NoDuplicateExecutionAfterCrash', 'ledger seq %s releases verdict seq %s, which is no standing '
                      'ALLOWED action' % (e.get('seq'), ref.get('seq')))
            return
        if ans['answer'] is None or 'CONNECTOR_INDETERMINATE' in ans['kinds'] or c.get('status') != 'BLOCKED' \
                or c.get('executed') or c.get('executed_now') or c.get('execution_receipt') or 'execution_started' in audit:
            self.flag('Release', 'NoDuplicateExecutionAfterCrash', 'verdict seq %s is released after a %s answer (executed %s): '
                      'only a BLOCKED answer before any execution is' % (ref.get('seq'), c.get('status') or 'missing',
                                                                         c.get('executed')))
        acts[:] = [a for a in acts if a['seq'] != ref.get('seq')]
        k, g = (held['verdict'].get('action') or {}).get('kind'), (self.doc or {}).get('global') or {}
        after = {}
        for name in held['buckets']:
            bc = g.get('token_bucket') if name == 'global' else (pol.action(self.doc, k) or {}).get('token_bucket')
            if bc and name in buckets:
                tokens, last = _refill(buckets[name], bc, e['ts'])
                after[name] = {'tokens': min(bc['capacity'], tokens + 1), 'last_ts': last}
        if e.get('buckets_after') != after:
            self.flag('Release', 'BudgetNeverNegative', 'the recorded buckets after the release of verdict seq %s (%s) are '
                      'not the replayed %s' % (ref.get('seq'), e.get('buckets_after'), after))
        buckets.update(after)
        used.discard(held['verdict'].get('approval_sha256'))

    # ------------------------------------------------------------ connector Engine journal (EngineStart, ExecFinish)
    def engine(self, entries, interventions):
        requests, tiers, started, executed, scheduled = {}, {}, {}, {}, set()
        per_episode, used = {}, set()
        cap = ((self.doc or {}).get('global') or {}).get('max_actions_per_episode', 1)
        owners = {}                # decision id -> its episode (the request's correlation, then the start's episode)
        for e in entries:
            kind, did = e['kind'], e.get('decision_id')
            if kind == 'REQUEST':
                owners.setdefault(did, ((e.get('request') or {}).get('correlation') or {}).get('experiment_id'))
            elif kind == 'EXECUTION_STARTED' and e.get('episode') is not None:
                owners[did] = e['episode']
            self.step(owners.get(did))
            if kind == 'REQUEST' and e.get('valid'):
                requests[did] = e['request']
            elif kind == 'CHECKS':
                tiers[did] = (e.get('plan') or {}).get('tier')
            elif kind == 'CLEANUP_SCHEDULED':
                scheduled.add(did)
            elif kind == 'EXECUTION_STARTED':
                a, ep, req = e.get('action'), e.get('episode'), requests.get(did) or {}
                if did in started:                 # NoDuplicateExecutionAfterCrash
                    self.flag('EngineStart', 'NoDuplicateExecutionAfterCrash', 'decision %s started a second time' % did)
                started[did] = e
                if a == 'escalate':
                    continue
                if per_episode.get(ep, 0) >= cap:  # one-action-*; AtMostOneActionPerEpisode
                    self.flag('EngineStart', 'AtMostOneActionPerEpisode', 'episode %s started a second action (%s)' % (ep, did))
                per_episode[ep] = per_episode.get(ep, 0) + 1
                ns = (req.get('target') or {}).get('namespace')
                if not (pol.WORLD_NS_RE.fullmatch(str(ns)) and ns == 'arena-%s' % ep):    # NoActionOutsideOwnedNamespace
                    self.flag('EngineStart', 'NoActionOutsideOwnedNamespace', '%s in namespace %s, not the world namespace of '
                              'episode %s' % (did, ns, ep))
                if self.stop_since is not None and e['ts'] >= self.stop_since:          # engine-stop; NoActionAfterStop
                    self.flag('EngineStart', 'NoActionAfterStop', '%s began at %s, while the STOP latch was set (since %s)'
                              % (did, e.get('at'), _iso(self.stop_since)))
                if self.tier(a, tiers.get(did)) == 'HIGH':
                    self.approval_problems(e.get('approval_sha256'), e.get('decision_hash'), e['ts'], used, 'EngineStart')
                    if e.get('approval_sha256'):
                        used.add(e['approval_sha256'])
                v = self.allowed_by_connector_id.get(did)
                if self.governance_known and v is None:   # only ALLOWED verdicts reach the Engine (inbox)
                    self.flag('EngineStart', 'EngineAssess', '%s started without an ALLOWED governance verdict' % did)
            elif kind == 'EXECUTION':
                xr = e.get('record') or {}
                if did not in started:             # EveryExecutionAudited: EXECUTION only after EXECUTION_STARTED
                    self.flag('ExecFinish', 'EveryExecutionAudited', 'decision %s has an EXECUTION without EXECUTION_STARTED' % did)
                    continue
                if did in executed:
                    self.flag('ExecFinish', 'NoDuplicateExecutionAfterCrash', 'decision %s has a second EXECUTION' % did)
                executed[did] = xr
                if started[did].get('action') == 'escalate' or xr.get('refused'):
                    continue
                ia = xr.get('intervention_audit') or {}
                if not ia.get('pre_intervention_sha256'):
                    self.flag('ExecFinish', 'EveryExecutionAudited', 'decision %s ran without a pre-intervention record' % did)
                elif interventions is not None:
                    self.intervention_matches(interventions, did, ia)
        if interventions is not None:
            self.intervention_dirs(interventions, started, scheduled, owners)

    def intervention_matches(self, root, did, ia):
        d = os.path.join(root, re.sub(r'[^A-Za-z0-9._-]', '_', str(did)))
        p = os.path.join(d, 'PRE-INTERVENTION.json')
        if not os.path.isfile(p):
            self.flag('ExecFinish', 'EveryExecutionAudited', 'decision %s: its pre-intervention record is missing' % did)
            return
        _, raw = read_json(p)
        if _sha(raw) != ia['pre_intervention_sha256']:
            self.flag('ExecFinish', 'EveryExecutionAudited', 'decision %s: the pre-intervention record is not the one journaled' % did)
        o = os.path.join(d, 'INTERVENTION-OUTCOME.json')
        if ia.get('outcome_sha256') and (not os.path.isfile(o) or _sha(read_json(o)[1]) != ia['outcome_sha256']):
            self.flag('ExecFinish', 'EveryExecutionAudited', 'decision %s: the outcome record is not the one journaled' % did)

    def intervention_dirs(self, root, started, scheduled, owners=None):
        """Every pre record belongs to a started execution (or a journaled restoration); every outcome to its pre record."""
        owners = owners or {}
        if not os.path.isdir(root):     # a named intervention directory that does not exist: each start is checked above
            return
        for name in sorted(os.listdir(root)):
            d = os.path.join(root, name)
            if not os.path.isdir(d):
                continue
            pre, out = os.path.join(d, 'PRE-INTERVENTION.json'), os.path.join(d, 'INTERVENTION-OUTCOME.json')
            prec, praw = read_json(pre) if os.path.isfile(pre) else ({}, None)
            did = prec.get('decision_id')
            m = RESTORE_RE.fullmatch(str(did))
            self.step(owners.get(did, owners.get(m.group(1)) if m else None))
            if os.path.isfile(out) and not os.path.isfile(pre):
                self.flag('ExecFinish', 'EveryExecutionAudited', 'intervention %s has an outcome and no pre record' % name)
                continue
            if not os.path.isfile(pre):
                continue
            if did not in started and not (m and m.group(1) in scheduled):
                self.flag('ExecGuard', 'EveryExecutionAudited', 'intervention %s was not journaled as started by the Engine' % name)
            if os.path.isfile(out) and read_json(out)[0].get('pre_intervention_sha256') != _sha(praw):
                self.flag('ExecFinish', 'EveryExecutionAudited', 'the outcome record of %s is not bound to its pre record' % name)


def _iso(t):
    return datetime.datetime.fromtimestamp(int(t), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def _refill(state, cfg, now):
    """governance.bucket_refill, mirrored (OdysSafety.tla Refill)."""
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


LIVE_RECORD = 'LIVE-LOOP.json'
LIVE_SCHEMA = 'odys.live-loop.v1'


def live_sources(out, episode):
    """The live loop's journals of `episode` (INTERFACES §5), named by <out>/live/<episode>/LIVE-LOOP.json: its persistent
    governance state, connector state, intervention audit and approvals root. None when the episode has no live record;
    {'record', 'problem'} when the record is not this episode's odys.live-loop.v1 record (the check is then UNAVAILABLE)."""
    p = os.path.join(out, 'live', episode, LIVE_RECORD)
    if not os.path.lexists(p):
        return None
    try:
        if os.path.islink(p):
            raise Unreadable('%s is a link' % p)
        rec, _ = read_json(p)
    except Unreadable as e:
        return {'record': p, 'problem': 'the live record cannot be read: %s' % e}
    keys = ('governance_state', 'connector_state', 'intervention_audit_dir', 'approvals_root')
    if not isinstance(rec, dict) or rec.get('schema') != LIVE_SCHEMA or rec.get('episode_id') != episode \
            or not all(isinstance(rec.get(k), str) and os.path.isabs(rec[k]) for k in keys):
        return {'record': p, 'problem': 'the live record %s is not the %s record of episode %s with absolute journal paths'
                % (p, LIVE_SCHEMA, episode)}
    ids = {'decision_ids': sorted({d['decision_id'] for d in rec.get('decisions') or ()
                                   if isinstance(d, dict) and isinstance(d.get('decision_id'), str)}),
           'incident_ids': [rec['incident_id']] if isinstance(rec.get('incident_id'), str) else []}
    return dict({k: rec[k] for k in keys}, record=p, problem=None, scope_ids=ids)


def post_seal_sources(out, episode):
    """The journals a post-seal run of `episode` wrote under <out>/run: governance states, their approvals and connectors;
    and the live loop's journals the episode's live record names (live_sources). 'shared' lists those several episodes write
    (the campaign's top-level run/_governance, a _governance/<a>+<b> state and the approvals and connector states under them,
    and every live journal: the cluster's one governance state, connector state and the host approvals root): check() counts
    and flags only this episode's steps there. 'interventions' is aligned with 'connectors' (None: <state>/interventions)."""
    gov = os.path.join(out, 'run', '_governance')
    states, shared = [], set()
    if os.path.isfile(os.path.join(gov, LEDGER)):
        states.append(gov)
        shared.add(gov)
    if os.path.isdir(gov):
        for name in sorted(os.listdir(gov)):
            if episode in name.split('+') and os.path.isfile(os.path.join(gov, name, LEDGER)):
                states.append(os.path.join(gov, name))
                if name != episode:
                    shared.add(os.path.join(gov, name))
    src = {'governance': states, 'connectors': [], 'approvals': [], 'interventions': []}
    for s in states:
        if os.path.isdir(os.path.join(s, 'approvals')):
            src['approvals'].append(os.path.join(s, 'approvals'))
            if s in shared:
                shared.add(os.path.join(s, 'approvals'))
        for mode in ('observe', 'shadow'):
            st = os.path.join(s, 'connector', mode, 'state')
            if os.path.isfile(os.path.join(st, AUDIT)):
                src['connectors'].append(st)
                if s in shared:
                    shared.add(st)
    src['interventions'] = [None] * len(src['connectors'])
    src['unavailable'], src['live'], src['scope_ids'] = [], None, None
    live = live_sources(out, episode)
    if live is not None:
        src['live'] = live['record']
        src['scope_ids'] = live.get('scope_ids')
        if live['problem']:
            src['unavailable'].append(live['problem'])
        else:
            if os.path.isfile(os.path.join(live['governance_state'], LEDGER)) and live['governance_state'] not in src['governance']:
                src['governance'].append(live['governance_state'])
            if os.path.isfile(os.path.join(live['connector_state'], AUDIT)):
                src['connectors'].append(live['connector_state'])
                src['interventions'].append(live['intervention_audit_dir'])
            src['approvals'].append(live['approvals_root'])
            shared.update((live['governance_state'], live['connector_state'], live['approvals_root']))
    src['shared'] = sorted(shared)
    return src


def check(episode, governance=(), connectors=(), approvals=(), interventions=(), stops=(), policy_path=None, shared=(),
          unavailable=(), scope_ids=None):
    """The odys.conformance.v1 record of one episode's journals. `shared`: the journals among them that several episodes
    write; there every step is replayed and only this episode's are counted and flagged (its steps: by the connector
    correlation's experiment id, the approval request's episode, EXECUTION_STARTED.episode, and the decision and incident ids
    of scope_ids {'decision_ids', 'incident_ids'}, its live record's). Another episode's ALLOWED verdict there that was made
    under another policy is not judged; its recorded effect on the shared state is adopted (Replay.adopt). `interventions`
    is aligned with `connectors` (None: <connector state>/interventions when it exists). `unavailable`: why a source of the
    episode could not be found (post_seal_sources): the result is then never PASS."""
    rec = {'schema': SCHEMA, 'episode_id': episode, 'result': 'UNAVAILABLE', 'steps_checked': 0, 'violations': [],
           'spec': SPEC, 'checked_at': utcnow()}
    since = None
    for p in stops:
        if os.path.lexists(p):
            t = os.lstat(p).st_mtime
            since = t if since is None else min(since, t)
    try:
        doc = pol.load(policy_path)
    except pol.PolicyRefused:
        doc = None
    r = Replay(doc, since)
    r.unavailable.extend(unavailable)
    r.approvals_known = bool(approvals)
    r.scope_decisions = set((scope_ids or {}).get('decision_ids') or ())
    r.scope_incidents = set((scope_ids or {}).get('incident_ids') or ())
    r.governance_known = bool(governance)
    shared = set(shared)

    def scope(path):
        r.scope = str(episode).lower() if path in shared else None
    try:
        for root in approvals:
            scope(root)
            r.load_approvals(root)
        for s in governance:
            scope(s)
            r.governance(read_journal(os.path.join(s, LEDGER), LEDGER_KINDS))
        for i, s in enumerate(connectors):
            inter = (list(interventions)[i] if i < len(interventions) else None)
            if inter is None and os.path.isdir(os.path.join(s, 'interventions')):
                inter = os.path.join(s, 'interventions')
            scope(s)
            r.engine(read_journal(os.path.join(s, AUDIT), AUDIT_KINDS), inter)
    except Unreadable as e:
        r.unavailable.append(str(e))
    except (AttributeError, KeyError, TypeError, ValueError) as e:
        r.unavailable.append('a record does not have the shape the spec mapping reads (%s: %s)' % (type(e).__name__, e))
    rec['steps_checked'], rec['violations'] = r.steps, r.violations
    if r.violations:
        rec['result'] = 'VIOLATION'
    elif r.unavailable or not r.steps:
        rec['reason'] = '; '.join(r.unavailable) or 'no journal of this episode was found: nothing to replay'
    else:
        rec['result'] = 'PASS'
    if r.unavailable and r.violations:
        rec['reason'] = '; '.join(r.unavailable)
    rec['sources'] = {'governance': list(governance), 'connectors': list(connectors), 'approvals': list(approvals),
                      'interventions': list(interventions), 'shared': sorted(shared),
                      'stop_since': _iso(since) if since is not None else None,
                      'scope': {'decision_ids': len(r.scope_decisions), 'incident_ids': sorted(r.scope_incidents),
                                'other_episode_verdicts_adopted': r.adopted}}
    return rec


def write(path, rec):
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    tmp = path + '.tmp'
    with open(tmp, 'w') as f:
        json.dump(rec, f, indent=1, sort_keys=True)
        f.write('\n')
    os.replace(tmp, path)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    c = sub.add_parser('check')
    c.add_argument('--episode', required=True)
    c.add_argument('--post-seal')
    for opt in ('--governance-state', '--connector-state', '--approvals', '--interventions', '--stop'):
        c.add_argument(opt, action='append', default=[])
    c.add_argument('--policy')
    c.add_argument('--write')
    a = ap.parse_args(argv)
    gov, con, apr, shared = list(a.governance_state), list(a.connector_state), list(a.approvals), []
    inter = (list(a.interventions) + [None] * len(con))[:len(con)]
    src = {'unavailable': [], 'live': None, 'scope_ids': None}
    if a.post_seal:
        src = post_seal_sources(a.post_seal, a.episode)
        gov, con, apr, shared = gov + src['governance'], con + src['connectors'], apr + src['approvals'], src['shared']
        inter += src['interventions']
    rec = check(a.episode, gov, con, apr, inter, a.stop, a.policy, shared, src['unavailable'], src['scope_ids'])
    rec['sources']['live'] = src['live']
    if a.write:
        write(a.write, rec)
    print('%s %s: %d steps checked, %d violation(s)%s' % (rec['result'], a.episode, rec['steps_checked'], len(rec['violations']),
                                                         (' (%s)' % rec['reason']) if rec.get('reason') else ''))
    for v in rec['violations']:
        print('  step %d %s [%s] %s' % (v['step'], v['action'], v['invariant_or_rule'], v['detail']))
    return 1 if rec['result'] == 'VIOLATION' else 0


if __name__ == '__main__':
    sys.exit(main())
