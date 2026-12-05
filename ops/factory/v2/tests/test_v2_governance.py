"""Governance (ops/factory/v2/governance.py): every rule refuses with an explanation; deterministic token buckets; hash-chained,
flocked ledger; connector submission in OBSERVE/SHADOW with zero executor calls; AUTO_RECOVER unreachable by any mode string;
and the C0 governed handoff (GovernedLive) through the operator connector Engine with a simulated FakeExecutor.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_governance.py
Offline: no cluster, no kubectl; the connector Engine runs in-process with its executor disabled.
"""
import contextlib
import copy
import hashlib
import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import governance as gv  # noqa: E402
from v2 import common  # noqa: E402
from v2.connector import engine as eng, executor as ex, policy as pol, schemas  # noqa: E402

oc = gv.oc
REPO = gv.REPO
with open(os.path.join(REPO, 'contracts', 'examples', 'decision.json')) as _f:
    EXAMPLE = json.load(_f)
with open(os.path.join(REPO, 'contracts', 'examples', 'investigation-trace.json')) as _f:
    TRACE = json.load(_f)
T_DEC = oc.ts_epoch(EXAMPLE['decided_at'])


def rd(path):
    with open(path) as f:
        return f.read()


def mk(kind='restart', target='deployment/svc-001', incident='inc-1', did='dec-0001', decided_at=None, services=1, pods=1,
       mode='SHADOW', outcome='RECOMMEND', params=None):
    """A contract-valid sealed decision derived from the contracts example (no trace binding is checked without a trace)."""
    d = copy.deepcopy(EXAMPLE)
    d.update(decision_id=did, mode=mode, decided_at=decided_at or EXAMPLE['decided_at'])
    d['incident']['incident_id'] = incident
    if outcome == 'RECOMMEND':
        d['candidate_actions'] = [{'action_id': 'a-1', 'kind': kind, 'target': target,
                                   'params': params if params is not None else ({'severity': 'ticket', 'summary': 'look'}
                                                                                if kind == 'escalate' else {}),
                                   'addresses_hypothesis_ids': ['h-deploy'], 'blast_radius': {'services': services, 'pods': pods},
                                   'reversible': True, 'status': 'SELECTED', 'rejection_reason': None}]
        d['outcome'] = {'kind': 'RECOMMEND', 'selected_action_id': 'a-1', 'refusal_reason': None}
    else:
        d['candidate_actions'] = []
        d['outcome'] = {'kind': outcome, 'selected_action_id': None,
                        'refusal_reason': None if outcome == 'NO_ACTION_NEEDED' else 'insufficient'}
    return oc.seal(d)


class Clock:
    def __init__(self, t):
        self.t = t

    def __call__(self):
        return self.t


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='gov-')
        self.clock = Clock(T_DEC + 5)
        self.calls0 = gv.NoExecutor.calls
        self.govs = []

    def tearDown(self):
        for g in self.govs:
            g.close()
        shutil.rmtree(self.d, ignore_errors=True)
        self.assertEqual(gv.NoExecutor.calls, self.calls0, 'an executor factory was invoked')

    def gov(self, **over):
        cfg = copy.deepcopy(gv.DEFAULT_CONFIG)
        for k, v in over.items():
            cfg[k] = v
        g = gv.Governor(os.path.join(self.d, 'state'), cfg, clock=self.clock)
        self.govs.append(g)
        return g

    def refused(self, v, rule):
        self.assertEqual(v['result'], 'REFUSED')
        r = [x for x in v['refusals'] if x['rule'] == rule]
        self.assertTrue(r, 'expected %s in %s' % (rule, [x['rule'] for x in v['refusals']]))
        self.assertTrue(r[0]['detail'] and r[0]['detail'] != 'ok')
        return r[0]


class Rules(Base):
    def test_allowed_restart_is_explained_and_submitted_in_shadow(self):
        g = self.gov()
        out = g.govern(mk())
        v = out['verdict']
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual(v['effective_mode'], 'SHADOW')
        self.assertTrue(all(r['result'] in ('PASS', 'NOT_APPLICABLE') for r in v['rules']))
        c = out['connector']
        self.assertEqual(c['mode'], 'SHADOW')
        self.assertIn(c['final_outcome'], ('SHADOW_WOULD_EXECUTE', 'SHADOW_WOULD_NOT_EXECUTE'))
        self.assertEqual(c['executor_factory_calls'], 0)
        self.assertFalse(c['executed'])

    def test_contract_invalid_is_refused(self):
        d = mk()
        d['confidence']['value'] = 0.1  # seal no longer matches
        r = self.refused(self.gov().evaluate(d), 'CONTRACT_VALID')
        self.assertIn('seal', r['detail'])

    def test_trace_binding_is_checked_when_given(self):
        v = self.gov().evaluate(mk(), trace=TRACE)  # mk() changes the decision_id, so the trace no longer names it
        self.assertIn('do not name each other', self.refused(v, 'CONTRACT_VALID')['detail'])

    def test_example_with_its_trace_is_contract_valid(self):
        v = self.gov().evaluate(EXAMPLE, trace=TRACE)
        self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'CONTRACT_VALID'], ['PASS'])

    def test_ttl_expiry(self):
        g = self.gov(decision_ttl_s=60)
        self.clock.t = T_DEC + 61
        r = self.refused(g.evaluate(mk()), 'DECISION_TTL')
        self.assertIn('expired', r['detail'])
        self.assertEqual(r['values']['decision_ttl_s'], 60)
        self.assertEqual(r['values']['age_s'], 61)

    def test_decision_from_the_future_is_refused(self):
        g = self.gov()
        self.clock.t = T_DEC - 120
        self.assertIn('future', self.refused(g.evaluate(mk()), 'DECISION_TTL')['detail'])

    def test_dedup_same_incident_action_target(self):
        g = self.gov()
        self.assertEqual(g.evaluate(mk(did='dec-a')).get('result'), 'ALLOWED')
        self.clock.t += 1
        r = self.refused(g.evaluate(mk(did='dec-b')), 'ACTION_DEDUP')
        self.assertIn('dec-a', r['detail'])
        # another incident on another target is not a duplicate
        self.assertEqual(g.evaluate(mk(did='dec-c', incident='inc-2', target='deployment/svc-009'))['result'], 'ALLOWED')

    def test_dedup_window_expires(self):
        g = self.gov(dedup_window_s=100, cooldown_s=0, decision_ttl_s=86400)
        g.evaluate(mk(did='dec-a'))
        self.clock.t += 2000  # the restart bucket refills too
        self.assertEqual(g.evaluate(mk(did='dec-b'))['result'], 'ALLOWED')

    def test_same_decision_is_idempotent(self):
        g = self.gov()
        d = mk()
        v1 = g.evaluate(d)
        v2 = g.evaluate(d)
        self.assertTrue(v2['idempotent_replay'])
        self.assertEqual(v1['content_sha256'], v2['content_sha256'])
        self.assertEqual(len(g.allowed), 1)

    def test_cooldown(self):
        g = self.gov(dedup_window_s=1)
        g.evaluate(mk(did='dec-a', incident='inc-1'))
        self.clock.t += 30
        r = self.refused(g.evaluate(mk(did='dec-b', incident='inc-2')), 'COOLDOWN')
        self.assertIn('cooling down', r['detail'])
        self.assertEqual(r['values']['cooldown_s'], 600)

    def test_blast_radius_budget(self):
        g = self.gov(cooldown_s=0)
        self.assertEqual(g.evaluate(mk(did='dec-a', target='deployment/a', pods=4))['result'], 'ALLOWED')
        r = self.refused(g.evaluate(mk(did='dec-b', target='deployment/b', incident='inc-2', pods=3)), 'BLAST_RADIUS')
        self.assertEqual(r['values']['used_pods'], 4)
        self.assertIn('budget exceeded', r['detail'])

    def test_blast_radius_must_be_declared(self):
        r = self.refused(self.gov().evaluate(mk(services=0, pods=0)), 'BLAST_RADIUS')
        self.assertIn('at least 1 service', r['detail'])

    def test_approval_floor_rollback_and_load_shed(self):
        g = self.gov()
        for kind, params in (('rollback', {}), ('load_shed', {'level_pct': 20})):
            r = self.refused(g.evaluate(mk(kind=kind, did='dec-' + kind, params=params)), 'APPROVAL_REQUIRED')
            self.assertIn('APPROVAL_FLOOR', r['detail'])

    def test_approval_floor_cannot_be_weakened(self):
        with self.assertRaises(gv.GovernanceRefused):
            self.gov(approval={'required': ['rollback'], 'approvers': [], 'approvals_dir': None})

    def test_human_approval_admits_rollback_once(self):
        ad = os.path.join(self.d, 'approvals')
        os.makedirs(ad)
        g = self.gov(approval={'required': ['rollback', 'load_shed'], 'approvers': ['alice'], 'approvals_dir': ad}, cooldown_s=0,
                     dedup_window_s=1)
        d = mk(kind='rollback')
        req = gv.brain_request(d, gv.selected_action(d), 'SHADOW', self.clock(), g.cfg)
        p = os.path.join(ad, 'appr-1.json')
        with open(p, 'w') as f:
            json.dump({'schema': pol.APPROVAL_SCHEMA, 'approval_ref': 'appr-1', 'approver': 'alice', 'decision_id': req['decision_id'],
                       'action_type': 'rollback', 'target': req['target'], 'expires_at': schemas.iso(int(self.clock()) + 600)}, f)
        os.chmod(p, 0o600)
        out = g.govern(d, approval_ref='appr-1')
        self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
        self.assertEqual(out['connector']['executor_factory_calls'], 0)
        # the same approval cannot be used twice (one approval, one use) -- and the rollback bucket is empty now
        self.clock.t += 5
        v = g.evaluate(mk(kind='rollback', did='dec-0002', incident='inc-9'), approval_ref='appr-1')
        self.refused(v, 'APPROVAL_REQUIRED')
        self.refused(v, 'TOKEN_BUCKET_ACTION')

    def test_refused_then_approved_is_re_evaluated(self):
        ad = os.path.join(self.d, 'approvals')
        os.makedirs(ad)
        g = self.gov(approval={'required': ['rollback', 'load_shed'], 'approvers': ['alice'], 'approvals_dir': ad})
        d = mk(kind='rollback')
        self.refused(g.evaluate(d), 'APPROVAL_REQUIRED')
        req = gv.brain_request(d, gv.selected_action(d), 'SHADOW', self.clock(), g.cfg)
        p = os.path.join(ad, 'appr-2.json')
        with open(p, 'w') as f:
            json.dump({'schema': pol.APPROVAL_SCHEMA, 'approval_ref': 'appr-2', 'approver': 'alice', 'decision_id': req['decision_id'],
                       'action_type': 'rollback', 'target': req['target'], 'expires_at': schemas.iso(int(self.clock()) + 600)}, f)
        os.chmod(p, 0o600)
        self.clock.t += 10
        out = g.govern(d, approval_ref='appr-2')
        self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
        self.assertNotIn('idempotent_replay', out['verdict'])
        self.assertEqual(out['connector']['executor_factory_calls'], 0)
        self.assertTrue(g.evaluate(d)['idempotent_replay'])  # now ALLOWED: idempotent

    def test_target_unresolvable(self):
        r = self.refused(self.gov().evaluate(mk(target='datastore d0')), 'TARGET_RESOLVABLE')
        self.assertIn('datastore d0', r['detail'])

    def test_no_action_decision_has_nothing_to_govern(self):
        g = self.gov()
        out = g.govern(mk(outcome='NO_ACTION_NEEDED'))
        self.assertEqual(out['verdict']['result'], 'ALLOWED')
        self.assertIsNone(out['verdict']['action'])
        self.assertIsNone(out['connector'])
        self.assertEqual({r['result'] for r in out['verdict']['rules'] if r['rule'] not in ('CONTRACT_VALID', 'MODE_ALLOWED',
                                                                                           'DECISION_TTL')}, {'NOT_APPLICABLE'})

    def test_refusal_lists_every_failed_rule(self):
        g = self.gov(decision_ttl_s=60)
        self.clock.t = T_DEC + 100
        v = g.evaluate(mk(kind='rollback', services=0))
        self.assertEqual({r['rule'] for r in v['refusals']} >= {'DECISION_TTL', 'BLAST_RADIUS', 'APPROVAL_REQUIRED'}, True)
        self.assertIsNone(v['connector_request'])

    def test_mission_control_projection_shapes(self):
        v = self.gov().evaluate(mk())
        pe = v['mission_control']['odys.policy.evaluation.v1']
        self.assertEqual(set(pe), {'decision_id', 'policy_id', 'rules', 'blast_radius_budget'})
        self.assertTrue(all(set(r) == {'rule_id', 'result'} and r['result'] in ('PASS', 'FAIL', 'NOT_APPLICABLE') for r in pe['rules']))
        for b in v['mission_control']['odys.safety.budget.v1']:
            self.assertEqual(set(b), {'budget_id', 'scope', 'limit', 'consumed', 'window'})


class Buckets(Base):
    CFG = {'capacity': 2, 'refill_tokens': 1, 'refill_interval_s': 100}

    def test_refill_is_integer_and_deterministic(self):
        s = {'tokens': 0, 'last_ts': 1000.0}
        self.assertEqual(gv.bucket_refill(s, self.CFG, 1099.999), (0, 1000.0))
        self.assertEqual(gv.bucket_refill(s, self.CFG, 1100.0), (1, 1100.0))
        self.assertEqual(gv.bucket_refill(s, self.CFG, 1250.0), (2, 1250.0))   # capped: no banked time
        self.assertEqual(gv.bucket_refill(s, self.CFG, 900.0), (0, 1000.0))    # clock went backwards: nothing
        self.assertEqual(gv.bucket_refill(None, self.CFG, 5.0), (2, 5.0))

    def test_bucket_empties_and_refills_through_the_governor(self):
        buckets = copy.deepcopy(gv.DEFAULT_CONFIG['token_buckets'])
        buckets['per_action']['restart'] = {'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 300}
        g = self.gov(token_buckets=buckets, cooldown_s=0, dedup_window_s=1, decision_ttl_s=86400)
        self.assertEqual(g.evaluate(mk(did='dec-a', target='deployment/a'))['result'], 'ALLOWED')
        self.clock.t += 299
        r = self.refused(g.evaluate(mk(did='dec-b', target='deployment/b')), 'TOKEN_BUCKET_ACTION')
        self.assertIn('empty', r['detail'])
        self.clock.t += 1
        self.assertEqual(g.evaluate(mk(did='dec-c', target='deployment/c'))['result'], 'ALLOWED')

    def test_global_bucket(self):
        buckets = copy.deepcopy(gv.DEFAULT_CONFIG['token_buckets'])
        buckets['global'] = {'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 3600}
        g = self.gov(token_buckets=buckets)
        g.evaluate(mk(did='dec-a', kind='escalate', target='svc-001'))
        self.refused(g.evaluate(mk(did='dec-b', kind='restart', target='deployment/x', incident='inc-2')), 'TOKEN_BUCKET_GLOBAL')

    def test_state_survives_reopen(self):
        buckets = copy.deepcopy(gv.DEFAULT_CONFIG['token_buckets'])
        buckets['per_action']['restart'] = {'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 300}
        g = self.gov(token_buckets=buckets, cooldown_s=0, dedup_window_s=1)
        g.evaluate(mk(did='dec-a', target='deployment/a'))
        g.close()
        self.govs.remove(g)
        g2 = self.gov(token_buckets=buckets, cooldown_s=0, dedup_window_s=1)
        self.refused(g2.evaluate(mk(did='dec-b', target='deployment/b')), 'TOKEN_BUCKET_ACTION')


class Ledger(Base):
    def test_hash_chain_verifies_and_tamper_is_refused(self):
        g = self.gov()
        g.govern(mk())
        g.evaluate(mk(kind='rollback', did='dec-r'))
        g.close()
        self.govs.remove(g)
        path = os.path.join(self.d, 'state', gv.LEDGER)
        v = eng.verify_audit(path)
        self.assertTrue(v['ok'])
        self.assertGreaterEqual(v['entries'], 3)  # VERDICT, CONNECTOR, VERDICT
        lines = rd(path).splitlines()
        e = json.loads(lines[0])
        e['verdict']['result'] = 'REFUSED'
        lines[0] = json.dumps(e, sort_keys=True)
        with open(path, 'w') as f:
            f.write('\n'.join(lines) + '\n')
        with self.assertRaises(gv.GovernanceRefused):
            self.gov()

    def test_single_writer_flock(self):
        self.gov()
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'state'), None, clock=self.clock)
        # another process cannot take the lock either
        code = ('import fcntl,sys\nf=open(sys.argv[1],"a")\ntry:\n fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)\nexcept OSError:\n'
                ' sys.exit(7)\nsys.exit(0)\n')
        p = subprocess.run([sys.executable, '-I', '-c', code, os.path.join(self.d, 'state', gv.LOCK)])
        self.assertEqual(p.returncode, 7)

    def test_clock_is_required(self):
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'state2'), None)


class NoLiveExecution(Base):
    def test_auto_recover_config_is_refused(self):
        for m in ('AUTO_RECOVER', 'LIVE'):
            with self.assertRaises(gv.GovernanceRefused) as cm:
                self.gov(mode=m)
            if m == 'AUTO_RECOVER':
                self.assertIn('C0', str(cm.exception))

    def test_auto_recover_decision_is_refused(self):
        d = mk()
        d['mode'] = 'AUTO_RECOVER'
        d = oc.seal(d)
        v = self.gov().govern(d)
        self.refused(v['verdict'], 'CONTRACT_VALID')
        self.assertIn('C0', self.refused(v['verdict'], 'MODE_ALLOWED')['detail'])
        self.assertIsNone(v['connector'])

    def test_auto_recover_request_cannot_be_built_or_submitted(self):
        d = mk()
        g = self.gov()
        with self.assertRaises(gv.GovernanceRefused):
            gv.brain_request(d, gv.selected_action(d), 'AUTO_RECOVER', self.clock(), g.cfg)
        v = g.evaluate(d)
        forged = dict(v, connector_request=dict(v['connector_request'], requested_mode='AUTO_RECOVER'))
        with self.assertRaises(gv.GovernanceRefused):
            g.submit(forged)

    def test_zero_executor_calls_across_modes_and_outcomes(self):
        g = self.gov(cooldown_s=0, dedup_window_s=1)
        modes = []
        for i, (kind, mode, tgt) in enumerate((('restart', 'SHADOW', 'deployment/a'), ('restart', 'OBSERVE', 'deployment/b'),
                                               ('escalate', 'SHADOW', 'svc-002'))):
            out = g.govern(mk(kind=kind, mode=mode, target=tgt, did='dec-z%d' % i, incident='inc-z%d' % i))
            self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
            self.assertEqual(out['connector']['executor_factory_calls'], 0)
            self.assertFalse(out['connector']['executed'])
            modes.append(out['connector']['mode'])
        self.assertEqual(modes, ['SHADOW', 'OBSERVE', 'SHADOW'])
        for m in ('observe', 'shadow'):
            ap = os.path.join(self.d, 'state', 'connector', m, 'state', 'AUDIT.jsonl')
            kinds = [json.loads(x)['kind'] for x in rd(ap).splitlines()]
            self.assertFalse({'EXECUTION_STARTED', 'EXECUTION'} & set(kinds))
            self.assertTrue(eng.verify_audit(ap)['ok'])
            cfg = json.loads(rd(os.path.join(self.d, 'state', 'connector', m, 'connector.json')))
            self.assertFalse(cfg['executor']['enabled'])
            self.assertIn(cfg['mode'], gv.SUBMIT_MODES)

    def test_observe_config_caps_shadow_decisions(self):
        out = self.gov(mode='OBSERVE').govern(mk(mode='SHADOW'))
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        self.assertEqual(out['connector']['final_outcome'], 'RECORDED_OBSERVE_ONLY')

    def test_module_never_reads_wall_clock_or_builds_executors(self):
        src = rd(os.path.join(REPO, 'ops', 'factory', 'v2', 'governance.py'))
        self.assertNotIn('time.time', src)
        self.assertNotIn('KubectlRemediationExecutor', src)
        self.assertNotIn('FakeExecutor', src)
        self.assertNotIn('executor_from_config', src)


# ------------------------------------------------------------------------------------------------ C0: governed live handoff
# TEST-FIXTURE AUTHORITY, SIMULATED EXECUTION. Every operator artefact below (adopted policy, connector config, approval
# records, live authorization) is a test fixture written into a temporary directory; every cluster read is FakeClusterView and
# every executor is the connector's FakeExecutor, which records ops and never touches a cluster. No kubectl, no Kubernetes.
def _connector_tests():
    spec = importlib.util.spec_from_file_location('odys_test_v2_connector_fixtures', os.path.join(HERE, 'test_v2_connector.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tc = _connector_tests()  # the connector suite's adopted-policy body, environment and workload builders (reused, not copied)
FIXTURE_OPERATOR = 'test-fixture-operator'


OBS = {}  # decision content sha256 -> the exact bytes of the sealed BrainView it binds (test fixture)


def brainview(end, workload='checkout', observed=None):
    """Minimal arena.brainview.v1 bytes (test fixture): the window ends at `end`; `workload` is observed at `observed` (or end)."""
    at = observed or end
    v = {'schema_version': 'arena.brainview.v1', 'window': {'start': schemas.iso(int(gv.ts(end)) - 600), 'end': end},
         'completeness': {}, 'logs': [], 'metrics': [], 'traces': [],
         'kubernetes': {'pods': [], 'events': [],
                        'deployments': [{'observed_at': at, 'workload': workload, 'ready_replicas': 1, 'available_replicas': 1,
                                         'updated_replicas': 1, 'unavailable_replicas': 0}] if workload else []}}
    return json.dumps(v, sort_keys=True).encode()


LANE = {'root': None}  # the Arena live-lane root of the running test (LiveBase.setUp)
LANE_DEFAULT_WINDOW = {'start': '2026-11-14T09:50:00Z', 'end': '2026-11-14T10:00:00Z'}


def lane_write(root, episode, raw):
    """Append raw as the next view of the episode <root>/<episode> exactly as the Arena live lane does (arena-gate brain_live.go,
    test fixture): the episode directory 0750, the view live-NNNN.brainview.json written once 0444, then one LIVE-INDEX.jsonl
    line {seq, window, file, sha256} (0640). The same bytes are written once. Returns the episode directory."""
    ep = os.path.join(root, episode)
    os.makedirs(ep, mode=0o750, exist_ok=True)
    idx = os.path.join(ep, 'LIVE-INDEX.jsonl')
    lines = [json.loads(x) for x in rd(idx).splitlines()] if os.path.exists(idx) else []
    sha = hashlib.sha256(raw).hexdigest()
    if any(x['sha256'] == sha for x in lines):
        return ep
    seq = len(lines) + 1
    name = 'live-%04d.brainview.json' % seq
    try:
        w = json.loads(raw.decode())['window']
    except (ValueError, KeyError, TypeError):
        w = LANE_DEFAULT_WINDOW
    with open(os.path.join(ep, name), 'xb') as f:
        f.write(raw)
    os.chmod(os.path.join(ep, name), 0o444)
    fd = os.open(idx, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o640)
    with os.fdopen(fd, 'a') as f:
        f.write(json.dumps({'seq': seq, 'window': {'start': w['start'], 'end': w['end']}, 'file': name, 'sha256': sha}) + '\n')
    return ep


def obs(d):
    """The live-lane episode directory holding the sealed BrainView the decision binds (written there first, test fixture)."""
    raw = OBS.get((d.get('seal') or {}).get('content_sha256')) if isinstance(d, dict) else None
    if raw is None or LANE['root'] is None:
        return None
    return lane_write(LANE['root'], str(d['incident']['episode_ref']), raw)


def live_pair(kind='restart', target='deployment/checkout', did='dec-live-0001', incident='inc-live-1', episode='shop',
              data_state='LIVE', trace_state='LIVE', mode='SHADOW', params=None, view=None):
    """A sealed odys.decision.v2, the sealed investigation trace it binds and (in OBS) the sealed BrainView it binds by sha256,
    all with the given data_state (test fixture)."""
    t = copy.deepcopy(TRACE)
    t.update(decision_id=did, incident_id=incident, data_state=trace_state)
    t = oc.seal(t)
    d = mk(kind=kind, target=target, incident=incident, did=did, mode=mode, params=params)
    d['data_state'] = data_state
    d['incident']['episode_ref'] = episode
    d['investigation']['trace_sha256'] = t['seal']['content_sha256']
    raw = brainview(d['decided_at'], workload=target.split('/')[-1]) if view is None else view
    d['inputs']['brainview_sha256'] = hashlib.sha256(raw).hexdigest()
    d = oc.seal(d)
    OBS[d['seal']['content_sha256']] = raw
    return d, t


class CountingFactory:
    """Executor factory test double: counts constructions and hands the connector the FakeExecutor (simulated execution)."""

    def __init__(self, executor):
        self.executor, self.calls = executor, 0

    def __call__(self, cfg, escalation_dir):
        self.calls += 1
        return self.executor


class CrashingExecutor:
    """Simulates a process dying mid-execution: EXECUTION_STARTED is journaled, EXECUTION never is."""
    calls = 0

    def execute(self, op, decision_id, timeout_s, **kw):
        CrashingExecutor.calls += 1
        raise RuntimeError('simulated crash during execution')


class LiveBase(Base):
    def setUp(self):
        super().setUp()
        self.op = os.path.join(self.d, 'operator')
        self.approvals = os.path.join(self.op, 'approvals')
        os.makedirs(self.approvals)
        self.clock.t = T_DEC + 5
        self.fake = ex.FakeExecutor(os.path.join(self.op, 'escalations'), clock=self.clock)
        self.factory = CountingFactory(self.fake)
        self.locks, self.measurement = {}, None
        self.measure_hook = lambda req, plan, xr: self.measurement
        self.v2store = os.path.join(self.op, 'v2store')
        self.cluster = ex.FakeClusterView({'shop': {'exists': True, 'labels': {}, 'deleting': False}},
                                          {'shop/deployment/checkout': tc.wl(), 'shop/deployment/cart': tc.wl(3)})
        self.adopt()
        self.kubeconfig = os.path.join(self.op, 'kubeconfig')
        tc.wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\ncurrent-context: kind-test-fixture\n')  # test fixture, no cluster
        os.chmod(self.kubeconfig, 0o600)
        self.kubectl_bin = os.path.join(self.op, 'kubectl')  # test fixture: pinned by sha256, never run in-process
        tc.wt(self.kubectl_bin, '#!/bin/sh\nexit 99\n')
        os.chmod(self.kubectl_bin, 0o755)
        self.lane = os.path.join(self.d, 'lane')  # the operator's Arena live-lane root (ARENA_BRAIN_LIVE_DIR)
        os.makedirs(self.lane)
        os.chmod(self.lane, 0o750)
        LANE['root'] = self.lane
        self.cfg_path = os.path.join(self.op, 'connector.json')
        self.write_connector_cfg()

    def adopt(self, **body_over):
        deleg = os.path.join(self.op, 'DELEGATION.md')
        tc.wt(deleg, 'test-fixture operator delegation: adopt a test remediation policy\n')
        draft = pol.draft(deleg, {'ref': 'OP-FIXTURE', 'text': 'Test fixture delegation.'}, tc.body(self.approvals, **body_over))
        review = os.path.join(self.op, 'REVIEW.md')
        tc.wt(review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % draft['content_sha256'])
        pdir = os.path.join(self.op, 'policy-%d' % len(os.listdir(self.op)))
        self.policy_path = pol.adopt(draft, review, pdir)
        self.env_path = os.path.join(self.op, 'ENV.json')
        tc.wj(self.env_path, tc.env(now=int(self.clock())))

    def write_connector_cfg(self, mode='AUTO_RECOVER', enabled=True, perm=0o600, principal='odys-brain', **over):
        if os.path.exists(self.cfg_path):
            os.chmod(self.cfg_path, 0o600)
        c = {'schema': eng.CONFIG_SCHEMA, 'mode': mode, 'principal': principal, 'policy_path': self.policy_path,
             'policy_sha256': json.loads(rd(self.policy_path))['content_sha256'], 'environment_path': self.env_path,
             'executor': {'enabled': enabled, 'kind': 'kubectl', 'context': 'kind-test-fixture', 'kubeconfig': self.kubeconfig,
                          'kubeconfig_sha256': common.sha256_file(self.kubeconfig), 'kubectl': self.kubectl_bin,
                          'kubectl_sha256': common.sha256_file(self.kubectl_bin)},
             'factory_store': os.path.join(self.op, 'factory-store')}
        exe_over = over.pop('executor_over', {})
        c['executor'] = {k: x for k, x in dict(c['executor'], **exe_over).items() if x is not None}
        c.update(over)
        c = {k: x for k, x in c.items() if x is not None}  # an override of None leaves the key out
        tc.wj(self.cfg_path, c)
        os.chmod(self.cfg_path, perm)
        return c

    def pin(self, **over):
        return dict({'connector_config_sha256': common.sha256_file(self.cfg_path), 'authorized_by': FIXTURE_OPERATOR,
                     'cluster_context': 'kind-test-fixture', 'namespaces': ['shop'], 'max_evidence_age_s': 300,
                     'kubeconfig_sha256': common.sha256_file(self.kubeconfig), 'lane_root': self.lane}, **over)

    def binding(self, factory=None, cstate='state'):
        conflicts = eng.Conflicts(v1_lock='/fixture/v1/WRITER.lock', v2_lock='/fixture/v2/WRITER.lock', v2_store=self.v2store,
                                  lock_holders=lambda p: self.locks.get(p, []))
        return gv.ConnectorBinding(os.path.join(self.op, cstate), self.cfg_path, cluster=self.cluster,
                                   executor_factory=factory or self.factory,
                                   measure=lambda req, plan, xr: self.measure_hook(req, plan, xr), conflicts=conflicts)

    def live_gov(self, live=None, factory=None, state='state', **over):
        cfg = copy.deepcopy(gv.DEFAULT_CONFIG)
        cfg.update(namespace_template='{episode_ref}', live=live or self.pin(),
                   approval={'required': list(pol.APPROVAL_FLOOR), 'approvers': ['alice'], 'approvals_dir': self.approvals})
        cfg.update(over)
        # one connector state answers to one governance ledger: each governance state here gets its own connector state
        g = gv.Governor(os.path.join(self.d, state), cfg, clock=self.clock,
                        connector=self.binding(factory, cstate='state' if state == 'state' else 'c-' + state))
        self.govs.append(g)
        return g

    def connector_audit(self):
        p = os.path.join(self.op, 'state', 'AUDIT.jsonl')
        self.assertTrue(eng.verify_audit(p)['ok'])
        return [json.loads(x) for x in rd(p).splitlines()]

    def ledger(self, g):
        return [json.loads(x) for x in rd(os.path.join(g.state_dir, gv.LEDGER)).splitlines()]

    def approve(self, ref, verdict_or_req, approver='alice'):
        req = verdict_or_req.get('connector_request') or verdict_or_req
        p = os.path.join(self.approvals, ref + '.json')
        tc.wj(p, {'schema': pol.APPROVAL_SCHEMA, 'approval_ref': ref, 'approver': approver, 'decision_id': req['decision_id'],
                  'action_type': req['action']['type'], 'target': req['target'], 'expires_at': schemas.iso(int(self.clock()) + 600)})
        os.chmod(p, 0o444)

    def no_ops(self):
        self.assertEqual(self.fake.ops, [], 'the simulated executor received an operation')


class GovernedLive(LiveBase):
    def test_live_restart_executes_once_through_the_connector_with_a_bound_receipt(self):
        d, t = live_pair()
        g = self.live_gov()
        out = g.govern(d, trace=t, live_dir=obs(d))
        v, c = out['verdict'], out['connector']
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual(v['effective_mode'], 'AUTO_RECOVER')
        self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'], ['PASS'])
        la = v['live_authority']
        self.assertEqual(la['connector_config_sha256'], common.sha256_file(self.cfg_path))
        self.assertEqual(la['policy_sha256'], json.loads(rd(self.policy_path))['content_sha256'])
        self.assertEqual(la['trace_sha256'], t['seal']['content_sha256'])
        self.assertEqual(la['authorized_by'], FIXTURE_OPERATOR)
        rec = pol.load(self.policy_path)[0]   # the executor permission set the operator applies out of band (generated only)
        self.assertEqual(la['executor_rbac_sha256'], hashlib.sha256(pol.rbac_manifest(rec).encode()).hexdigest())
        self.assertEqual(v['connector_request']['requested_mode'], 'AUTO_RECOVER')
        self.assertTrue(common.verify_stamp({k: x for k, x in v.items() if k != 'ledger'}))
        # the connector ran every policy-path check and executed exactly one bounded op (simulated)
        self.assertEqual(self.fake.ops, [{'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': 'shop'}])
        self.assertEqual(self.factory.calls, 1)
        audit = self.connector_audit()
        checks = next(e for e in audit if e['kind'] == 'CHECKS')['checks']
        names = {x['check'] for x in checks}
        for n in ('POLICY_ADOPTED', 'PRINCIPAL_ALLOWED', 'TTL_WITHIN_POLICY', 'NAMESPACE_ALLOWED', 'ACTION_ALLOWED',
                  'V1_WRITER_LOCK_FREE', 'V2_EXPERIMENT_WRITER_LOCK_FREE', 'FACTORY_WRITER_LOCK_FREE', 'NOT_AN_EXPERIMENT_NAMESPACE',
                  'NO_INEPISODE_FACTORY_REMEDIATION', 'TARGET_STATE_READ', 'PARAMS_WITHIN_RULE', 'BLAST_RADIUS',
                  'NO_ROLLOUT_IN_PROGRESS', 'BUDGET_GLOBAL', 'BUDGET_PER_SERVICE', 'COOLDOWN'):
            self.assertIn(n, names)
        self.assertTrue(all(x['ok'] for x in checks), checks)
        # the receipt is bound: verdict -> request -> connector audit -> execution record
        self.assertEqual(c['mode'], 'AUTO_RECOVER')
        self.assertEqual((c['status'], c['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertTrue(c['executed'] and c['executed_now'])
        self.assertEqual(c['connector_decision_id'], 'gov:' + d['decision_id'])
        self.assertEqual(c['request_sha256'], common.sha256_obj(v['connector_request']))
        started = next(e for e in audit if e['kind'] == 'EXECUTION_STARTED')
        done = next(e for e in audit if e['kind'] == 'EXECUTION')
        self.assertEqual(started['decision_id'], c['connector_decision_id'])
        self.assertEqual(c['connector_audit']['execution_started'], {'seq': started['seq'], 'sha256': started['sha256']})
        self.assertEqual(c['execution_receipt']['audit'], {'seq': done['seq'], 'sha256': done['sha256']})
        receipt = dict(done['record'], audit=c['execution_receipt']['audit'])
        self.assertEqual(c['execution_receipt']['sha256'], common.sha256_obj(receipt))
        req_e = next(e for e in audit if e['kind'] == 'REQUEST' and e['valid'])
        self.assertEqual(req_e['request_sha256'], c['request_sha256'])
        self.assertEqual(req_e['request']['evidence_ref'], 'odys.decision.v2:sha256:' + d['seal']['content_sha256'])
        led = [e for e in self.ledger(g) if e['kind'] == 'CONNECTOR']
        self.assertEqual(len(led), 1)
        self.assertEqual(led[0]['verdict_ref'], v['ledger'])
        self.assertEqual(led[0]['connector'], c)
        self.assertTrue(eng.verify_audit(os.path.join(g.state_dir, gv.LEDGER))['ok'])

    def test_repeated_submission_does_not_execute_twice(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        self.assertEqual(len(self.fake.ops), 1)
        again = g.govern(d, trace=t, live_dir=obs(d))
        self.assertTrue(again['verdict'].get('idempotent_replay'))
        self.assertIsNone(again['connector'])
        c2 = g.submit(v)  # a direct re-submission is deduplicated by the connector (idempotency_key)
        self.assertFalse(c2['executed_now'])
        self.assertEqual(c2['final_outcome'], 'PENDING_MEASUREMENT')
        g.close()
        self.govs.remove(g)
        g2 = self.live_gov()  # across a restart of both governance and the connector
        self.assertTrue(g2.govern(d, trace=t, live_dir=obs(d))['verdict'].get('idempotent_replay'))
        self.assertFalse(g2.submit(g2.by_sha[d['seal']['content_sha256']])['executed_now'])
        self.assertEqual(len(self.fake.ops), 1)
        self.assertIn('DEDUPE', [e['kind'] for e in self.connector_audit()])

    def test_expired_decision_produces_zero_operations(self):
        d, t = live_pair()
        self.clock.t = T_DEC + gv.DEFAULT_CONFIG['decision_ttl_s'] + 1
        out = self.live_gov().govern(d, trace=t, live_dir=obs(d))
        self.refused(out['verdict'], 'DECISION_TTL')
        self.assertIsNone(out['connector'])
        self.no_ops()

    def test_request_that_expires_before_submission_produces_zero_operations(self):
        d, t = live_pair()
        g = self.live_gov(request_ttl_s=60)  # the request expires while the evidence (max_evidence_age_s 300) is still fresh
        v = g.evaluate(d, trace=t, live_dir=obs(d))
        self.clock.t += 61
        c = g.submit(v)
        self.assertEqual((c['status'], c['executed']), ('EXPIRED', False))
        self.no_ops()

    def test_unapproved_rollback_produces_zero_operations_and_protection_is_not_relaxed(self):
        d, t = live_pair(kind='rollback')
        out = self.live_gov().govern(d, trace=t, live_dir=obs(d))
        self.assertIn('approval-required', self.refused(out['verdict'], 'APPROVAL_REQUIRED')['detail'])
        self.assertIsNone(out['connector'])
        self.no_ops()

    def approval_restart_gov(self, state='state'):
        # the operator may require approval for restart too (governance and the adopted policy): the governed live path then
        # needs the human approval_ref, which the connector verifies again
        self.adopt(approval_required=['rollback', 'load_shed', 'restart'])
        self.write_connector_cfg()
        return self.live_gov(state=state, approval={'required': list(pol.APPROVAL_FLOOR) + ['restart'], 'approvers': ['alice'],
                                                    'approvals_dir': self.approvals})

    def test_live_is_bounded_restart_only_and_protected_rollback_stays_shadow(self):
        d, t = live_pair(kind='rollback')
        g = self.live_gov()
        probe = gv.brain_request(d, gv.selected_action(d), 'SHADOW', self.clock(), g.cfg)
        self.approve('appr-fixture-rb', probe)
        v = g.evaluate(d, trace=t, approval_ref='appr-fixture-rb', live_dir=obs(d))
        self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'APPROVAL_REQUIRED'], ['PASS'])
        self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'], ['FAIL'])
        self.assertIn('restart', json.dumps([r for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY']))
        self.assertNotEqual(v['effective_mode'], 'AUTO_RECOVER')
        self.no_ops()

    def test_human_approval_reference_propagates_and_admits_one_restart(self):
        d, t = live_pair()
        g = self.approval_restart_gov()
        probe = gv.brain_request(d, gv.selected_action(d), 'SHADOW', self.clock(), g.cfg)
        self.approve('appr-fixture-1', probe)
        out = g.govern(d, trace=t, approval_ref='appr-fixture-1', live_dir=obs(d))
        v, c = out['verdict'], out['connector']
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual(v['connector_request']['authorization_context'],
                         {'principal': 'odys-brain', 'approval_ref': 'appr-fixture-1'})
        self.assertTrue(c['executed'])
        self.assertEqual([o['op'] for o in self.fake.ops], ['rollout_restart'])
        audit = self.connector_audit()
        checks = next(e for e in audit if e['kind'] == 'CHECKS')['checks']
        self.assertEqual([x['ok'] for x in checks if x['check'] == 'HUMAN_APPROVAL'], [True])
        started = next(e for e in audit if e['kind'] == 'EXECUTION_STARTED')
        self.assertEqual(started['approval_sha256'], v['approval_sha256'])

    def test_unauthorized_live_authority_produces_zero_operations(self):
        cases = (  # (why, change applied after the operator pinned the config, re-pin the changed config?)
            ('config changed after the pin', lambda: self.write_connector_cfg(environment_path=self.env_path + '.other'), False),
            ('operator lowered the connector to SHADOW', lambda: self.write_connector_cfg(mode='SHADOW'), True),
            ('operator disabled the executor', lambda: self.write_connector_cfg(enabled=False), True),
            ('connector config not operator 0600', lambda: os.chmod(self.cfg_path, 0o640), False),
            ('connector principal differs', lambda: self.write_connector_cfg(principal='someone-else'), True))
        for i, (why, change, repin) in enumerate(cases):
            with self.subTest(why):
                self.write_connector_cfg()
                pin = self.pin()
                change()
                if repin:
                    pin = self.pin()  # even a freshly pinned config must itself authorize live execution
                d, t = live_pair(did='dec-live-u%d' % i, incident='inc-u%d' % i)
                out = self.live_gov(live=pin, state='state-u%d' % i).govern(d, trace=t, live_dir=obs(d))
                self.refused(out['verdict'], 'LIVE_AUTHORITY')
                self.assertIsNone(out['connector'])
                self.no_ops()
                self.assertEqual(self.factory.calls, 0)

    def test_budget_blocked_decision_produces_zero_operations(self):
        self.adopt(budgets={'global': {'max': 5, 'window_s': 3600}, 'per_service': {'max': 1, 'window_s': 3600}},
                   cooldowns={'per_target_s': 0, 'global_s': 0})
        self.write_connector_cfg()
        g = self.live_gov(cooldown_s=0)
        d1, t1 = live_pair(did='dec-live-b1', incident='inc-b1')
        c1 = g.govern(d1, trace=t1, live_dir=obs(d1))
        self.assertTrue(c1['connector']['executed'])
        d2, t2 = live_pair(did='dec-live-b2', incident='inc-b2')
        out = g.govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
        c2 = out['connector']
        self.assertEqual((c2['status'], c2['executed']), ('BLOCKED', False))
        self.assertIn('BUDGET_PER_SERVICE', c2['reasons'])
        self.assertEqual(len(self.fake.ops), 1)

    def test_synthetic_and_replay_records_never_authorize_a_live_mutation(self):
        for i, (ds, ts_) in enumerate((('SYNTHETIC', 'SYNTHETIC'), ('REPLAY', 'REPLAY'))):
            with self.subTest(ds):
                d, t = live_pair(did='dec-live-s%d' % i, incident='inc-s%d' % i, data_state=ds, trace_state=ts_)
                out = self.live_gov(state='state-s%d' % i).govern(d, trace=t, live_dir=obs(d))
                v = out['verdict']
                self.assertEqual(v['effective_mode'], 'SHADOW')
                self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'], ['NOT_APPLICABLE'])
                self.assertNotIn('live_authority', v)
                self.assertEqual(out['connector']['mode'], 'SHADOW')
                self.assertEqual(out['connector']['executor_factory_calls'], 0)
        self.no_ops()
        self.assertEqual(self.factory.calls, 0)

    def test_missing_or_contradictory_provenance_fails_closed(self):
        cases = (('no trace', 'LIVE', None), ('a SYNTHETIC trace behind a LIVE decision', 'LIVE', 'SYNTHETIC'))
        for i, (why, ds, tstate) in enumerate(cases):
            with self.subTest(why):
                d, t = live_pair(did='dec-live-p%d' % i, incident='inc-p%d' % i, data_state=ds, trace_state=tstate or 'LIVE')
                out = self.live_gov(state='state-p%d' % i).govern(d, trace=None if tstate is None else t, live_dir=obs(d))
                self.refused(out['verdict'], 'LIVE_AUTHORITY')
                self.assertIsNone(out['connector'])
        self.no_ops()

    def test_observe_and_shadow_construct_no_live_executor(self):
        d, t = live_pair(mode='OBSERVE')
        out = self.live_gov().govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        self.assertEqual(out['connector']['mode'], 'OBSERVE')
        d2, t2 = live_pair(did='dec-live-o2', incident='inc-o2')
        out2 = self.live_gov(state='state-observe-cfg', mode='OBSERVE').govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual(out2['verdict']['effective_mode'], 'OBSERVE')
        d3, t3 = live_pair(did='dec-live-o3', incident='inc-o3')
        plain = gv.Governor(os.path.join(self.d, 'plain'), dict(copy.deepcopy(gv.DEFAULT_CONFIG), namespace_template='{episode_ref}'),
                            clock=self.clock)
        self.govs.append(plain)
        out3 = plain.govern(d3, trace=t3, live_dir=obs(d3))  # no connector binding: SHADOW, exactly as before C0
        self.assertEqual(out3['verdict']['effective_mode'], 'SHADOW')
        self.assertNotIn('LIVE_AUTHORITY', [r['rule'] for r in out3['verdict']['rules']])
        self.assertEqual(out3['verdict']['execution'], 'NEVER: C0 is not implemented; OBSERVE/SHADOW only')
        self.assertEqual(self.factory.calls, 0)
        self.no_ops()
        self.assertFalse(os.path.exists(os.path.join(self.op, 'state')), 'a non-live verdict opened the operator connector')

    def test_forged_or_elevated_verdict_is_refused(self):
        d, t = live_pair(data_state='SYNTHETIC', trace_state='SYNTHETIC')
        g = self.live_gov(cooldown_s=0)  # two decisions on one target here; the governance cooldown is not under test
        v = g.evaluate(d, trace=t, live_dir=obs(d))
        self.assertEqual(v['effective_mode'], 'SHADOW')
        elevated = dict(v, effective_mode='AUTO_RECOVER', connector_request=dict(v['connector_request'], requested_mode='AUTO_RECOVER'))
        with self.assertRaisesRegex(gv.GovernanceRefused, 'forged, edited or elevated'):
            g.submit(elevated)
        restamped = common.stamp({k: x for k, x in elevated.items() if k not in ('ledger', 'content_sha256')})
        with self.assertRaisesRegex(gv.GovernanceRefused, 'forged, edited or elevated'):  # a recomputed stamp does not help
            g.submit(dict(restamped, ledger=v['ledger']))
        d2, t2 = live_pair(did='dec-live-f2', incident='inc-f2')
        v2 = g.evaluate(d2, trace=t2, live_dir=obs(d2))
        moved = dict(v2, connector_request=dict(v2['connector_request'], target={'namespace': 'shop', 'workload': {
            'kind': 'deployment', 'name': 'cart'}}))
        with self.assertRaisesRegex(gv.GovernanceRefused, 'forged, edited or elevated'):
            g.submit(moved)
        plain = gv.Governor(os.path.join(self.d, 'plain'), None, clock=self.clock)
        self.govs.append(plain)
        with self.assertRaises(gv.GovernanceRefused):  # a live verdict cannot be submitted by a governor without the binding
            plain.submit(v2)
        self.no_ops()

    def test_operator_override_between_verdict_and_submission_stops_execution(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.evaluate(d, trace=t, live_dir=obs(d))
        self.assertEqual(v['effective_mode'], 'AUTO_RECOVER')
        self.write_connector_cfg(enabled=False)  # the operator's stop: disable the executor (or lower the mode)
        with self.assertRaises(gv.GovernanceRefused):
            g.submit(v)
        self.no_ops()
        self.assertIn('CONNECTOR_REFUSED', [e['kind'] for e in self.ledger(g)])

    def test_single_writer_is_enforced(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.evaluate(d, trace=t, live_dir=obs(d))
        holder = eng.Engine(os.path.join(self.op, 'state'), self.cfg_path, clock=self.clock)  # e.g. the connector server
        try:
            with self.assertRaises(gv.GovernanceRefused):
                g.submit(v)
        finally:
            holder.close()
        self.no_ops()

    def test_factory_writer_and_inepisode_remediation_block_execution(self):
        for i, setup in enumerate(('factory-writer', 'in-episode')):
            with self.subTest(setup):
                if setup == 'factory-writer':
                    self.locks[os.path.join(self.op, 'factory-store', 'WRITER.lock')] = [4242]
                else:
                    self.locks.clear()
                    exp = os.path.join(self.v2store, 'experiments', 'x-running')
                    os.makedirs(exp)
                    tc.wj(os.path.join(exp, 'PUBLIC.json'), {'lifecycle_state': 'RUNNING', 'factory_auto_remediation': True})
                d, t = live_pair(did='dec-live-w%d' % i, incident='inc-w%d' % i)
                c = self.live_gov(state='state-w%d' % i).govern(d, trace=t, live_dir=obs(d))['connector']
                self.assertEqual((c['status'], c['executed']), ('BLOCKED', False))
                self.assertIn('FACTORY_WRITER_LOCK_FREE' if setup == 'factory-writer' else 'NO_INEPISODE_FACTORY_REMEDIATION',
                              c['reasons'])
                self.clock.t += 1
        self.no_ops()

    def test_rollout_in_progress_and_foreign_namespace_block_execution(self):
        self.cluster.workloads['shop/deployment/checkout'] = tc.wl(moving=True)
        d0, t0 = live_pair()
        c = self.live_gov().govern(d0, trace=t0, live_dir=obs(d0))['connector']
        self.assertEqual((c['status'], c['executed']), ('BLOCKED', False))
        self.assertIn('NO_ROLLOUT_IN_PROGRESS', c['reasons'])
        d, t = live_pair(did='dec-live-n1', incident='inc-n1', episode='payments')  # namespace outside the adopted policy
        # even with the namespace operator-authorized for live actions, the connector's adopted policy still refuses it
        c2 = self.live_gov(live=self.pin(namespaces=['shop', 'payments']), state='state-n').govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c2['status'], c2['executed']), ('REJECTED', False))
        self.assertIn('NAMESPACE_ALLOWED', c2['reasons'])
        self.no_ops()

    def test_experiment_world_is_never_executed_by_the_product_path(self):
        d, t = live_pair(episode='ep-0001')
        out = self.live_gov(live=self.pin(namespaces=['arena-ep-0001']), namespace_template='arena-{episode_ref}').govern(
            d, trace=t, live_dir=obs(d))
        v = out['verdict']  # an experiment-world target needs operator-pinned experiment grants: the product policy never covers it
        self.assertEqual(v['effective_mode'], 'SHADOW')
        self.assertIn('grant_sha256s', json.dumps([r for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY']))
        self.assertFalse((out['connector'] or {}).get('executed'))
        self.no_ops()

    def test_indeterminate_execution_is_never_retried(self):
        # C0 closure B1: the connector Engine itself answers an execution that raised (EXECUTION_INDETERMINATE, indexed), so
        # governance, the connector server and a restarted engine all get the same never-retry answer
        d, t = live_pair()
        CrashingExecutor.calls = 0
        crash = CountingFactory(CrashingExecutor())
        g = self.live_gov(factory=crash)
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['status'], c['final_outcome']), ('COMPLETED', 'EXECUTION_INDETERMINATE'))
        self.assertTrue(c['executed_now'])
        g.close()
        self.govs.remove(g)
        g2 = self.live_gov(factory=crash)
        c2 = g2.submit(g2.by_sha[d['seal']['content_sha256']])
        self.assertEqual(c2['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertFalse(c2['executed_now'])
        self.assertEqual(c2['response_sha256'], c['response_sha256'])
        self.assertEqual(CrashingExecutor.calls, 1)

    def test_a_failure_after_execution_keeps_its_receipt_and_is_never_resubmitted(self):
        # a measurement hook that fails after EXECUTION is journaled: the connector Engine answers PENDING_MEASUREMENT with the
        # bound receipt (MEASUREMENT_FAILED), so a resubmission, with every cooldown at 0 and across a restart of both governance
        # and the connector, returns that answer and never acts again; the outcome can still be recorded later.
        self.adopt(cooldowns={'per_target_s': 0, 'global_s': 0})
        self.write_connector_cfg()

        def broken(req, plan, xr):
            raise RuntimeError('simulated measurement failure after execution')
        self.measure_hook = broken
        d, t = live_pair()
        g = self.live_gov(cooldown_s=0)
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['status'], c['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertIn('MEASUREMENT_FAILED', c['reasons'])
        self.assertTrue(c['executed'] and c['executed_now'])
        self.assertEqual(len(self.fake.ops), 1)
        v = g.by_sha[d['seal']['content_sha256']]
        self.measure_hook = lambda req, plan, xr: None
        again = g.submit(v)
        self.assertEqual((again['execution_receipt'], again['executed_now']), (c['execution_receipt'], False))
        g.close()
        self.govs.remove(g)
        g2 = self.live_gov(cooldown_s=0)
        v2 = g2.by_sha[d['seal']['content_sha256']]
        self.assertEqual(g2.submit(v2)['execution_receipt'], c['execution_receipt'])
        self.assertEqual(len(self.fake.ops), 1, 'an executed action was retried')
        o = g2.record_outcome(v2, {'outcome': 'RECOVERED', 'ref': 'fixture:measurement-1'})
        self.assertEqual((o['final_outcome'], o['execution_receipt']), ('RECOVERED', c['execution_receipt']))
        self.assertEqual(len(self.fake.ops), 1)

    def test_the_connector_engine_is_bound_to_the_operator_pinned_config_bytes(self):
        d, t = live_pair()
        g = self.live_gov()
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        pin = common.sha256_file(self.cfg_path)
        started = next(e for e in self.connector_audit() if e['kind'] == 'EXECUTION_STARTED')
        self.assertEqual((started['config_sha256'], c['connector_config_sha256']), (pin, pin))
        g.close()
        self.govs.remove(g)
        # the operator file changes after governance verified the pin, while the connector is assessing: nothing executes
        cfg_path = self.cfg_path

        def swap(cfg, esc):
            os.chmod(cfg_path, 0o600)
            tc.wt(cfg_path, json.dumps(json.loads(rd(cfg_path)), indent=1))  # same settings, different bytes
            os.chmod(cfg_path, 0o600)
            return self.fake
        d2, t2 = live_pair(did='dec-live-0002', incident='inc-live-2', target='deployment/cart')
        out = self.live_gov(factory=swap, state='state-swap', cooldown_s=0).govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
        self.assertEqual((out['connector']['status'], out['connector']['reasons']), ('BLOCKED', ['CONFIG_CHANGED']))
        self.assertEqual(len(self.fake.ops), 1)

    def test_config_changed_after_the_governance_check_is_refused_by_the_connector_itself(self):
        # the operator file changes between governance's pin check and the connector Engine's own first read: the Engine is
        # bound to the pinned bytes, so it treats the new bytes as no configuration (OBSERVE) and acts on nothing
        d, t = live_pair()
        g = self.live_gov()
        handle, cfg_path = eng.Engine.handle, self.cfg_path

        def swapped(engine, req, principal):
            os.chmod(cfg_path, 0o600)
            tc.wt(cfg_path, json.dumps(json.loads(rd(cfg_path)), indent=2))  # same settings, other bytes
            os.chmod(cfg_path, 0o600)
            return handle(engine, req, principal)
        eng.Engine.handle = swapped
        try:
            c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        finally:
            eng.Engine.handle = handle
        self.assertEqual(c['final_outcome'], 'RECORDED_OBSERVE_ONLY', c)
        self.no_ops()

    def test_the_operator_binding_reads_only_the_pinned_config(self):
        state = os.path.join(self.op, 'state')
        with self.assertRaisesRegex(gv.GovernanceRefused, 'not the pinned'):
            gv.operator_binding(state, self.cfg_path, '0' * 64)
        with self.assertRaisesRegex(gv.GovernanceRefused, 'absolute'):
            gv.operator_binding('state', self.cfg_path, common.sha256_file(self.cfg_path))
        b = gv.operator_binding(state, self.cfg_path, common.sha256_file(self.cfg_path))
        self.assertIsInstance(b.cluster, ex.KubectlClusterView)
        self.assertEqual((b.cluster.k.context, b.executor_factory, b.conflicts), ('kind-test-fixture', None, None))

    def test_operator_stop_refuses_a_new_live_action(self):
        d, t = live_pair()
        os.makedirs(os.path.join(self.op, 'factory-store'), exist_ok=True)
        tc.wt(os.path.join(self.op, 'factory-store', 'STOP'), 'operator stop\n')
        c = self.live_gov().govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['status'], c['reasons']), ('BLOCKED', ['OPERATOR_STOP']))
        self.no_ops()

    def test_stale_or_unsealed_evidence_never_executes(self):
        dec_at = EXAMPLE['decided_at']
        old = '2026-11-14T09:00:00Z'
        cases = {
            'stale observation window': dict(view=brainview(old)),
            'stale target observation': dict(view=brainview(dec_at, observed=old)),
            'unobserved target workload': dict(view=brainview(dec_at, workload='payments')),
            'not a brainview': dict(view=b'{"schema_version": "something-else"}'),
        }
        for i, (name, kw) in enumerate(sorted(cases.items())):
            with self.subTest(name):
                d, t = live_pair(did='dec-live-s%03d' % i, incident='inc-live-s%d' % i, **kw)
                v = self.live_gov(state='state-e%d' % i).govern(d, trace=t, live_dir=obs(d))['verdict']
                self.assertEqual(v['effective_mode'], 'SHADOW', name)
                self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'], ['FAIL'], name)
        d, t = live_pair(did='dec-live-s100', incident='inc-live-s100')
        other = lane_write(self.lane, 'shop', brainview(dec_at) + b' ')
        for i, ld in enumerate((None, other)):  # missing, or a lane episode without the bytes the decision seals
            v = self.live_gov(state='state-m%d' % i).govern(d, trace=t, live_dir=ld)['verdict']
            self.assertEqual(v['effective_mode'], 'SHADOW')
        t2 = oc.seal(dict({k: x for k, x in t.items() if k != 'seal'}, ended_at='2026-11-14T09:00:00Z',
                          started_at='2026-11-14T08:59:00Z'))
        d2 = copy.deepcopy(d)
        d2['investigation']['trace_sha256'] = t2['seal']['content_sha256']
        d2 = oc.seal({k: x for k, x in d2.items() if k != 'seal'})
        OBS[d2['seal']['content_sha256']] = OBS[d['seal']['content_sha256']]
        v = self.live_gov(state='state-st').govern(d2, trace=t2, live_dir=obs(d2))['verdict']
        self.assertIn('stale', json.dumps(v['rules']))
        self.assertEqual(v['effective_mode'], 'SHADOW')
        self.no_ops()

    def test_unauthorized_cluster_or_namespace_never_executes(self):
        d, t = live_pair()
        for i, pin in enumerate((self.pin(cluster_context='kind-other'), self.pin(namespaces=['payments']))):
            with self.subTest(i=i):
                v = self.live_gov(live=pin, state='state-c%d' % i).govern(d, trace=t, live_dir=obs(d))['verdict']
                self.assertEqual(v['effective_mode'], 'SHADOW')
                self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'], ['FAIL'])
        self.no_ops()

    def test_a_tampered_copy_never_displaces_the_executed_verdict(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        bad = copy.deepcopy(d)
        bad['confidence']['value'] = 0.01  # same seal, edited content
        self.refused(g.evaluate(bad, trace=t, live_dir=obs(bad)), 'CONTRACT_VALID')
        self.assertEqual(g.by_sha[d['seal']['content_sha256']]['ledger'], v['ledger'])
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['verdict'].get('idempotent_replay'))
        g.close()
        self.govs.remove(g)
        g2 = self.live_gov()  # the same after the ledger is rebuilt
        self.assertEqual(g2.by_sha[d['seal']['content_sha256']]['ledger'], v['ledger'])
        o = g2.record_outcome(g2.by_sha[d['seal']['content_sha256']], {'outcome': 'INCONCLUSIVE', 'ref': 'test-fixture:recovery/x'})
        self.assertEqual(o['final_outcome'], 'INCONCLUSIVE')

    def test_a_refused_verdict_carries_no_live_markers(self):
        d, t = live_pair()  # LIVE_AUTHORITY passes, APPROVAL_REQUIRED fails
        v = self.approval_restart_gov().evaluate(d, trace=t, live_dir=obs(d))
        self.assertEqual(v['result'], 'REFUSED')
        self.assertEqual([r['result'] for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'], ['PASS'])
        self.assertNotEqual(v['effective_mode'], 'AUTO_RECOVER')
        self.assertNotIn('live_authority', v)
        self.assertEqual(v['execution'], gv.NON_LIVE_EXECUTION)

    def test_outcome_record_is_tied_to_the_decision_and_the_execution_receipt(self):
        d, t = live_pair()
        g = self.live_gov()
        out = g.govern(d, trace=t, live_dir=obs(d))
        v, c = out['verdict'], out['connector']
        with self.assertRaises(gv.GovernanceRefused):
            g.record_outcome(v, {'outcome': 'MAYBE', 'ref': 'x'})  # an invalid measurement is refused, nothing recorded
        m = {'outcome': 'RECOVERED', 'ref': 'test-fixture:recovery/dec-live-0001', 'sha256': 'f' * 64,
             'evaluator': {'id': 'test-fixture-evaluator', 'version': '0'}, 'time_to_recovery_s': 42.0,
             'evaluated_at': schemas.iso(int(self.clock()) + 60)}
        o = g.record_outcome(v, m)
        self.assertEqual((o['status'], o['final_outcome']), ('COMPLETED', 'RECOVERED'))
        self.assertEqual(o['connector_decision_id'], c['connector_decision_id'])
        self.assertEqual(o['execution_receipt'], c['execution_receipt'])
        self.assertEqual(o['request_sha256'], c['request_sha256'])
        self.assertEqual(o['measurement'], {'ref': m['ref'], 'sha256': m['sha256'], 'outcome': 'RECOVERED'})
        audit = self.connector_audit()
        oe = next(e for e in audit if e['kind'] == 'OUTCOME')
        self.assertEqual(oe['decision_id'], c['connector_decision_id'])
        self.assertEqual(o['connector_audit']['outcome'], {'seq': oe['seq'], 'sha256': oe['sha256']})
        led = [e for e in self.ledger(g) if e['kind'] == 'OUTCOME']
        self.assertEqual(len(led), 1)
        self.assertEqual((led[0]['verdict_ref'], led[0]['decision_id']), (v['ledger'], d['decision_id']))
        with self.assertRaises(gv.GovernanceRefused):
            g.record_outcome(v, m)  # one outcome per execution

    def test_config_live_authorization_needs_the_binding(self):
        cfg = copy.deepcopy(gv.DEFAULT_CONFIG)
        cfg['live'] = self.pin()
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'n1'), cfg, clock=self.clock)  # authorization without a connector binding
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'n2'), None, clock=self.clock, connector=self.binding())  # binding without authorization
        self.assertEqual(gv.config_problems(dict(cfg, mode='OBSERVE')), [])  # the operator may lower the ceiling: nothing executes
        for bad in (dict(cfg, live={'connector_config_sha256': 'x', 'authorized_by': FIXTURE_OPERATOR}),
                    dict(cfg, live=dict(self.pin(), extra=1)), dict(cfg, live={'connector_config_sha256': 'a' * 64}),
                    dict(cfg, live=self.pin(lane_root='relative/lane')), dict(cfg, live=self.pin(lane_root='/a/../lane'))):
            self.assertTrue(gv.config_problems(bad), bad)
        self.assertIn('C0', ' '.join(gv.config_problems(dict(cfg, mode='AUTO_RECOVER'))))



class LiveReviewClosure(LiveBase):
    """Review closure: the STOP latch, the scope pin, the cluster credentials, the evidence age at submission, the observed
    workload kind and the governance ledger are each part of the live authority; any gap fails closed (zero operations)."""

    def live_rule(self, v):
        return json.dumps([r for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY'])

    def assert_shadow(self, v, why):
        self.assertEqual(v['effective_mode'], 'SHADOW', why)
        self.assertIn('"FAIL"', self.live_rule(v), why)

    def test_a_connector_executor_without_its_runtime_pins_never_acts_live(self):
        cases = {'no kubectl pin': {'kubectl_sha256': None}, 'a PATH kubectl': {'kubectl': 'kubectl'},
                 'no kubeconfig pin': {'kubeconfig_sha256': None},
                 'a kubeconfig pin that is not the authorized one': {'kubeconfig_sha256': '0' * 64}}
        for i, (name, eo) in enumerate(sorted(cases.items())):
            with self.subTest(name):
                self.write_connector_cfg(executor_over=eo)
                d, t = live_pair(did='dec-pin-%03d' % i, incident='inc-pin-%d' % i)
                v = self.live_gov(state='state-pin-%d' % i).evaluate(d, trace=t, live_dir=obs(d))
                self.assert_shadow(v, name)
                self.assertIn('executor', self.live_rule(v), name)
        self.no_ops()

    def test_a_connector_config_that_names_no_stop_latch_never_acts_live(self):
        self.write_connector_cfg(factory_store=None)
        d, t = live_pair()
        v = self.live_gov().govern(d, trace=t, live_dir=obs(d))['verdict']
        self.assert_shadow(v, 'no factory_store')
        self.assertIn('factory_store', self.live_rule(v))
        self.no_ops()

    def test_a_policy_target_needs_the_pinned_policy(self):
        self.write_connector_cfg(policy_sha256=None, grant_sha256s=['a' * 64])
        d, t = live_pair()
        v = self.live_gov().govern(d, trace=t, live_dir=obs(d))['verdict']
        self.assert_shadow(v, 'unpinned policy')
        self.assertIn('policy_sha256', self.live_rule(v))
        self.no_ops()

    def test_the_cluster_credentials_are_the_pinned_bytes(self):
        d, t = live_pair()
        v = self.live_gov(live=self.pin(kubeconfig_sha256='0' * 64), state='state-k0').govern(d, trace=t, live_dir=obs(d))['verdict']
        self.assert_shadow(v, 'kubeconfig not the pinned bytes')
        exe = {'enabled': True, 'kind': 'kubectl', 'context': 'kind-test-fixture'}
        self.write_connector_cfg(executor=exe)  # no explicit kubeconfig: kubectl would read whatever $KUBECONFIG names
        v = self.live_gov(state='state-k1').govern(d, trace=t, live_dir=obs(d))['verdict']
        self.assert_shadow(v, 'no explicit kubeconfig')
        self.write_connector_cfg()
        g = self.live_gov()
        v = g.evaluate(d, trace=t, live_dir=obs(d))
        self.assertEqual(v['effective_mode'], 'AUTO_RECOVER')
        self.assertEqual(v['live_authority']['kubeconfig_sha256'], common.sha256_file(self.kubeconfig))
        tc.wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\ncurrent-context: another-cluster\n')
        with self.assertRaisesRegex(gv.GovernanceRefused, 'kubeconfig'):
            g.submit(v)
        self.no_ops()

    def test_the_evidence_is_still_fresh_when_it_is_submitted(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.evaluate(d, trace=t, live_dir=obs(d))
        self.assertEqual(v['effective_mode'], 'AUTO_RECOVER')
        self.clock.t += 296  # the decision and evidence were sealed at T_DEC; max_evidence_age_s 300 has now passed
        with self.assertRaisesRegex(gv.GovernanceRefused, 'stale'):
            g.submit(v)
        self.no_ops()

    def test_the_target_workload_kind_is_the_kind_observed(self):
        d, t = live_pair(target='statefulset/checkout')  # the sealed view observes a Deployment named checkout
        v = self.live_gov(state='state-sts').evaluate(d, trace=t, live_dir=obs(d))
        self.assert_shadow(v, 'a Deployment named like the StatefulSet target')
        view = json.loads(brainview(EXAMPLE['decided_at'], workload=None).decode())
        view['kubernetes']['events'] = [{'at': EXAMPLE['decided_at'], 'object_kind': 'StatefulSet', 'object_name': 'checkout',
                                         'reason': 'SuccessfulCreate'}]
        d, t = live_pair(target='statefulset/checkout', did='dec-live-sts2', incident='inc-sts2',
                         view=json.dumps(view, sort_keys=True).encode())
        v = self.live_gov(state='state-sts2').evaluate(d, trace=t, live_dir=obs(d))
        self.assertEqual(v['effective_mode'], 'AUTO_RECOVER', self.live_rule(v))

    def test_one_connector_state_answers_to_one_governance_ledger(self):
        d, t = live_pair()
        self.assertTrue(self.live_gov().govern(d, trace=t, live_dir=obs(d))['connector']['executed'])
        cfg = copy.deepcopy(gv.DEFAULT_CONFIG)
        cfg.update(namespace_template='{episode_ref}', live=self.pin(),
                   approval={'required': list(pol.APPROVAL_FLOOR), 'approvers': ['alice'], 'approvals_dir': self.approvals})
        g2 = gv.Governor(os.path.join(self.d, 'state-other'), cfg, clock=self.clock, connector=self.binding())
        self.govs.append(g2)
        d2, t2 = live_pair(did='dec-live-other', incident='inc-other', target='deployment/cart')
        with self.assertRaisesRegex(gv.GovernanceRefused, 'governance'):
            g2.govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual(len(self.fake.ops), 1)


class LaneProvenance(LiveBase):
    """C1-B1: LIVE provenance is the operator's Arena live lane (arena-gate brain_live.go), never caller-supplied bytes. The
    governed path reads the sealed BrainView the decision binds from the pinned lane root's own episode directory and index:
    the directory is the decision's episode, every element is operator-owned and not group/world writable, the view is
    write-once (read-only) and exactly one index line names its sha256 and window."""

    live_rule, assert_shadow = LiveReviewClosure.live_rule, LiveReviewClosure.assert_shadow

    def lane_case(self, i, mutate):
        self.lane = os.path.join(self.d, 'lane-%d' % i)  # each case its own operator lane root (pinned by self.pin())
        os.makedirs(self.lane)
        os.chmod(self.lane, 0o750)
        LANE['root'] = self.lane
        d, t = live_pair(did='dec-lane-%03d' % i, incident='inc-lane-%d' % i)
        ep = obs(d)
        ld = mutate(ep, d) or ep
        v = self.live_gov(state='state-lane-%d' % i).govern(d, trace=t, live_dir=ld)['verdict']
        return v

    def test_the_lane_episode_view_authorizes_and_is_recorded(self):
        v = self.lane_case(0, lambda ep, d: None)
        self.assertEqual(v['effective_mode'], 'AUTO_RECOVER', self.live_rule(v))
        la = v['live_authority']
        self.assertEqual((la['observation_source']['lane_root'], la['observation_source']['episode_ref']), (self.lane, 'shop'))
        self.assertEqual(la['observation_source']['file'], 'live-0001.brainview.json')
        self.assertEqual(la['observation_sha256'], hashlib.sha256(OBS[live_pair()[0]['seal']['content_sha256']]).hexdigest())

    def test_anything_but_the_operator_lane_episode_never_acts_live(self):
        def elsewhere(ep, d):
            root = os.path.join(self.d, 'other-lane')
            os.makedirs(root, mode=0o750, exist_ok=True)
            return lane_write(root, 'shop', OBS[d['seal']['content_sha256']])

        def other_episode(ep, d):
            return lane_write(self.lane, 'other', OBS[d['seal']['content_sha256']])

        def chmod(rel, mode):
            return lambda ep, d: os.chmod(os.path.join(ep, rel) if rel else self.lane, mode)

        def tampered(ep, d):
            f = os.path.join(ep, 'live-0001.brainview.json')
            os.chmod(f, 0o600)
            with open(f, 'ab') as fh:
                fh.write(b' ')
            os.chmod(f, 0o444)

        def index_edit(fn):
            def m(ep, d):
                idx = os.path.join(ep, 'LIVE-INDEX.jsonl')
                lines = [json.loads(x) for x in rd(idx).splitlines()]
                with open(idx, 'w') as f:
                    f.write(''.join(json.dumps(x) + '\n' for x in fn(lines)))
            return m

        def symlinked(ep, d):
            real = os.path.join(self.d, 'real-episode')
            os.rename(ep, real)
            os.symlink(real, ep)

        def view_symlink(ep, d):
            f = os.path.join(ep, 'live-0001.brainview.json')
            os.rename(f, os.path.join(ep, 'elsewhere.json'))
            os.symlink(os.path.join(ep, 'elsewhere.json'), f)

        cases = {
            'a directory outside the pinned lane root': elsewhere,
            'another episode than the decision': other_episode,
            'a relative path': lambda ep, d: 'shop',
            'a group-writable lane root': chmod(None, 0o770),
            'a world-writable episode directory': chmod('', 0o757),
            'a writable view': chmod('live-0001.brainview.json', 0o644),
            'a group-writable index': chmod('LIVE-INDEX.jsonl', 0o660),
            'a view changed after the lane wrote it': tampered,
            'no index line names the view': index_edit(lambda ls: []),
            'two index lines name the view': index_edit(lambda ls: ls + [dict(ls[0], seq=2)]),
            'an index window that ends before it starts': index_edit(
                lambda ls: [dict(x, window=dict(x['window'], end='2026-11-14T09:00:00Z')) for x in ls]),
            'a well-formed index window that is not the view window': index_edit(
                lambda ls: [dict(x, window=dict(x['window'], end='2099-01-01T00:00:00Z')) for x in ls]),
            'an index line naming a file outside the lane contract': index_edit(
                lambda ls: [dict(x, file='../live-0001.brainview.json') for x in ls]),
            'a symlinked episode directory': symlinked,
            'a symlinked view': view_symlink,
        }
        for i, (name, mutate) in enumerate(sorted(cases.items()), start=1):
            with self.subTest(name):
                v = self.lane_case(i, mutate)
                self.assert_shadow(v, name)
                self.assertIn('lane', self.live_rule(v), name)
        self.no_ops()


class InterruptedSubmission(LiveBase):
    """C2 Part C: a process killed between CONNECTOR_SUBMITTING and the CONNECTOR record leaves governance without the record
    of what the connector did (and the execution unmeasurable). Re-running the same decision reconciles it from the connector's
    own answer in its audit (an Engine opened on it answers every started execution); nothing is submitted or executed again."""

    def dies_before(self, g, kind):
        real = g.ledger.append

        def append(k, *a, **kw):
            if k == kind:
                raise SystemExit('simulated process death before %s' % k)
            return real(k, *a, **kw)
        return mock.patch.object(g.ledger, 'append', append)

    def restart(self, g, factory=None):
        g.close()
        self.govs.remove(g)
        return self.live_gov(factory=factory)

    def kinds(self, g):
        return [e['kind'] for e in self.ledger(g) if e['kind'] != 'REPLAY']

    def test_a_lost_connector_record_is_reconciled_from_the_connector_audit(self):
        d, t = live_pair()
        g = self.live_gov()
        with self.dies_before(g, 'CONNECTOR'), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(len(self.fake.ops), 1)
        answered = self.connector_audit()
        g = self.restart(g)
        out = g.govern(d, trace=t, live_dir=obs(d))
        c = out['connector']
        self.assertTrue(out['verdict']['idempotent_replay'])
        self.assertEqual((c['executed'], c['final_outcome'], c['request_sha256']),
                         (True, 'PENDING_MEASUREMENT', common.sha256_obj(out['verdict']['connector_request'])))
        xe = next(e for e in answered if e['kind'] == 'EXECUTION')
        self.assertEqual(c['execution_receipt']['audit'], {'seq': xe['seq'], 'sha256': xe['sha256']})
        self.assertEqual(len(self.fake.ops), 1)  # never executed again
        self.assertEqual(self.connector_audit(), answered)  # nothing submitted: no REQUEST, no DEDUPE, nothing appended
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING', 'CONNECTOR'])
        self.assertIs(self.ledger(g)[-1]['reconciled_from_connector_audit'], True)
        self.assertIsNone(g.govern(d, trace=t, live_dir=obs(d))['connector'])  # recorded once: nothing more to reconcile
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING', 'CONNECTOR'])

    def test_an_execution_the_connector_answered_before_governance_died_is_reconciled(self):
        # the executor dies (SystemExit): the connector's own except-BaseException answers it in that process, governance does
        # not (it never learns the answer); the restarted governance reconciles that answer
        d, t = live_pair()
        CrashingExecutor.calls = 0

        class Killed(CrashingExecutor):
            def execute(self, *a, **kw):
                CrashingExecutor.calls += 1
                raise SystemExit('simulated process death during execution')
        g = self.live_gov(factory=CountingFactory(Killed()))
        with self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING'])  # governance never learnt the answer
        g = self.restart(g, factory=CountingFactory(Killed()))
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['executed'], c['final_outcome']), (False, 'EXECUTION_INDETERMINATE'))
        self.assertEqual(CrashingExecutor.calls, 1)
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING', 'CONNECTOR'])

    def test_a_submission_the_connector_never_answered_is_recorded_indeterminate_and_never_resubmitted(self):
        d, t = live_pair()
        g = self.live_gov()
        with mock.patch.object(eng.Engine, 'handle', side_effect=SystemExit('simulated death before the connector')), \
                self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        g = self.restart(g)
        self.assertIsNone(g.govern(d, trace=t, live_dir=obs(d))['connector'])
        with mock.patch.object(gv.Governor, '_engine', side_effect=AssertionError('the connector was opened again')):
            self.assertIsNone(g.govern(d, trace=t, live_dir=obs(d))['connector'])  # settled: never reopened on a replay
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING', 'CONNECTOR_INDETERMINATE'])
        audit = os.path.join(self.op, 'state', 'AUDIT.jsonl')
        self.assertEqual([e for e in (self.connector_audit() if os.path.exists(audit) else []) if e['kind'] == 'REQUEST'], [])
        self.no_ops()

    def test_a_hard_kill_between_execution_and_its_answer_is_reconciled_from_the_restarted_connector(self):
        d, t = live_pair()
        g = self.live_gov()
        with mock.patch.object(eng.Engine, '_respond', side_effect=SystemExit('simulated kill before the answer')), \
                self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        audit = self.connector_audit()
        self.assertEqual([e['kind'] for e in audit if e['kind'] in ('EXECUTION_STARTED', 'EXECUTION', 'RESPONSE')],
                         ['EXECUTION_STARTED', 'EXECUTION'])  # executed, never answered
        started = next(e for e in audit if e['kind'] == 'EXECUTION_STARTED')
        g = self.restart(g)
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['executed'], c['executed_now'], c['final_outcome']), (True, True, 'PENDING_MEASUREMENT'))
        self.assertEqual(c['connector_config_sha256'], started['config_sha256'])
        self.assertEqual(len(self.fake.ops), 1)
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING', 'CONNECTOR'])

    def test_an_answer_the_connector_gave_before_this_submission_is_not_counted_as_executed_by_it(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.evaluate(d, t, live_dir=obs(d))
        e = g._engine()
        self.assertTrue(e.handle(v['connector_request'], g.cfg['principal']).get('execution_record'))  # another caller
        e.close()
        self.clock.t += 1
        with mock.patch.object(eng.Engine, 'handle', side_effect=SystemExit('simulated death before the connector')), \
                self.assertRaises(SystemExit):
            g.submit(v)
        g = self.restart(g)
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['executed'], c['executed_now']), (True, False))
        self.assertEqual(len(self.fake.ops), 1)

    def test_an_answer_to_another_request_is_never_reconciled(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.evaluate(d, t, live_dir=obs(d))
        with mock.patch.object(eng.Engine, 'handle', side_effect=SystemExit('simulated death before the connector')), \
                self.assertRaises(SystemExit):
            g.submit(v)
        e = g._engine()  # another writer answers the same connector decision id for a different request
        e.handle(dict(v['connector_request'], idempotency_key=v['connector_request']['idempotency_key'] + '-other'),
                 g.cfg['principal'])
        e.close()
        g = self.restart(g)
        with self.assertRaisesRegex(gv.GovernanceRefused, 'not of this verdict'):
            g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING'])

    def test_reconciliation_needs_the_connector_state_this_ledger_submitted_to(self):
        d, t = live_pair()
        g = self.live_gov()
        with self.dies_before(g, 'CONNECTOR'), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        g = self.restart(g)
        g.connector = self.binding(cstate='c-wrong')  # the operator names another --connector-state
        with self.assertRaisesRegex(gv.GovernanceRefused, 'connector state'):
            g.govern(d, trace=t, live_dir=obs(d))
        self.assertFalse(os.path.exists(os.path.join(self.op, 'c-wrong')))  # never opened there
        self.assertEqual(self.kinds(g), ['VERDICT', 'CONNECTOR_SUBMITTING'])  # and nothing false recorded
        g.connector = self.binding()
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['connector']['executed'])

    def test_an_execution_journaled_outside_an_effective_live_mode_is_a_safety_violation(self):
        d, t = live_pair()
        g = self.live_gov()
        with self.dies_before(g, 'CONNECTOR'), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        real = self.connector_audit()
        g = self.restart(g)

        class Journal:  # the connector's answer, with its journaled decision made in another mode (defence in depth)
            by_decision = {e['decision_id']: e['response'] for e in real if e['kind'] == 'RESPONSE'}
            audit = type('A', (), {'entries': [dict(e, mode='SHADOW') if e['kind'] == 'DECISION' else e for e in real],
                                   'head': real[-1]['sha256']})

            def close(self):
                pass
        with mock.patch.object(gv.Governor, '_engine', return_value=Journal()), \
                self.assertRaisesRegex(gv.GovernanceRefused, 'SAFETY VIOLATION'):
            g.govern(d, trace=t, live_dir=obs(d))

    def test_reconciliation_reads_the_connector_without_a_live_executor(self):
        # the operator's product binding (LIVE_EXECUTION_CLOSED) reconciles too: opening the connector never executes
        d, t = live_pair()
        g = self.live_gov()
        with self.dies_before(g, 'CONNECTOR'), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        answered = self.connector_audit()
        g = self.restart(g, factory=eng.executor_from_config)
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['connector']['executed'])
        self.assertEqual(len(self.fake.ops), 1)
        self.assertEqual(self.connector_audit(), answered)  # no request, decision or execution: the executor was never built


class ExternalCredentialMaterial(LiveBase):
    """C2 Part C: a kubeconfig that references credential material outside its pinned bytes (a file path, a token file, an
    exec or auth-provider plugin) is not a live authority and never binds the operator entry point."""

    def test_an_unverified_credential_reference_fails_closed(self):
        tc.wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\ncurrent-context: kind-test-fixture\nusers:\n- name: u\n  user:\n'
                               '    exec:\n      command: fetch-token\n')
        os.chmod(self.kubeconfig, 0o600)
        self.write_connector_cfg()  # pinned: the bytes are the operator's, yet what they reference is not
        with self.assertRaisesRegex(gv.GovernanceRefused, 'external credential'):
            gv.operator_binding(os.path.join(self.op, 'state'), self.cfg_path, common.sha256_file(self.cfg_path))
        d, t = live_pair()
        v = self.live_gov().govern(d, trace=t, live_dir=obs(d))['verdict']
        self.assertNotEqual(v['effective_mode'], gv.LIVE_MODE)
        self.assertIn('external credential', json.dumps([r for r in v['rules'] if r['rule'] == 'LIVE_AUTHORITY']))
        self.no_ops()


class ProductionExecutorClosed(LiveBase):
    """C0 preservation: while LIVE provenance is not bound to the observation producer, a binding that would reach the real
    executor (the Engine's default kubectl executor) never submits; only an injected executor double runs in tests."""

    def test_the_operator_binding_never_reaches_the_real_executor(self):
        d, t = live_pair()
        for factory in (None, eng.executor_from_config):
            with self.subTest(factory=factory):
                b = gv.operator_binding(os.path.join(self.op, 'state'), self.cfg_path, common.sha256_file(self.cfg_path))
                b.executor_factory = factory
                cfg = copy.deepcopy(gv.DEFAULT_CONFIG)
                cfg.update(namespace_template='{episode_ref}', live=self.pin(),
                           approval={'required': list(pol.APPROVAL_FLOOR), 'approvers': ['alice'], 'approvals_dir': self.approvals})
                g = gv.Governor(os.path.join(self.d, 'state-prod-%s' % bool(factory)), cfg, clock=self.clock, connector=b)
                self.govs.append(g)
                with self.assertRaisesRegex(gv.GovernanceRefused, 'LIVE_EXECUTION_CLOSED'):
                    g.govern(d, trace=t, live_dir=obs(d))
                self.assertFalse(os.path.exists(os.path.join(self.op, 'state', 'AUDIT.jsonl')))
        self.no_ops()


GOV_PY = os.path.join(REPO, 'ops', 'factory', 'v2', 'governance.py')
FAKE_KUBECTL = """#!%s
# Test double for the kubectl binary (no cluster): logs argv, answers the two read verbs, accepts rollout restart.
import json, os, sys
a = sys.argv[1:]
with open(os.environ['FAKE_KUBECTL_LOG'], 'a') as f:
    f.write(json.dumps(a) + '\\n')
r, i = [], 0
while i < len(a):
    if a[i] in ('--context', '--kubeconfig', '-n'):
        i += 2
        continue
    if not a[i].startswith('--'):
        r.append(a[i])
    i += 1
if r[:2] == ['get', 'namespace']:
    print(json.dumps({'metadata': {'name': r[2], 'labels': {}}}))
elif r[:1] == ['get'] and r[1] in ('deployment', 'statefulset'):
    print(json.dumps({'metadata': {'generation': 1, 'annotations': {}}, 'spec': {'replicas': 2},
                      'status': {'observedGeneration': 1, 'updatedReplicas': 2, 'readyReplicas': 2}}))
elif r[:2] != ['rollout', 'restart']:
    sys.exit(1)
"""
TS_ANY = __import__('re').compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z')


def shifted(obj, delta):
    """obj with every RFC 3339 instant moved by delta seconds (test fixture: the same evidence, observed now)."""
    if isinstance(obj, dict):
        return {k: shifted(v, delta) for k, v in obj.items()}
    if isinstance(obj, list):
        return [shifted(v, delta) for v in obj]
    if isinstance(obj, str) and TS_ANY.fullmatch(obj):
        return schemas.iso(int(oc.ts_epoch(obj) + delta))
    return obj


def fresh_live_pair(now, data_state='LIVE', **kw):
    """live_pair() moved to `now` (wall clock): the operator entry point runs on the wall clock, never an injected one."""
    d, t = live_pair(data_state=data_state, **kw)
    delta = int(now) - int(oc.ts_epoch(d['decided_at']))
    t = oc.seal(shifted({k: x for k, x in t.items() if k != 'seal'}, delta))
    d = shifted({k: x for k, x in d.items() if k != 'seal'}, delta)
    d['investigation']['trace_sha256'] = t['seal']['content_sha256']
    raw = brainview(d['decided_at'], workload=kw.get('target', 'deployment/checkout').split('/')[-1])
    d['inputs']['brainview_sha256'] = hashlib.sha256(raw).hexdigest()
    d = oc.seal(d)
    OBS[d['seal']['content_sha256']] = raw
    return d, t


class OperatorEntryPoint(LiveBase):
    """C0 closure B4: the existing operator CLI (governance.py govern) constructs the ConnectorBinding from explicit operator
    options, with the connector server's own cluster view (KubectlClusterView over the config's explicit context) and the
    Engine's own least-privilege kubectl executor. The binding runs only the config's absolute, sha256-pinned kubectl (a test
    double here, no cluster), never a PATH lookup; the kubectl on PATH below is a canary that must never be called."""

    def setUp(self):
        super().setUp()
        self.bindir = os.path.join(self.d, 'bin')
        os.makedirs(self.bindir)
        k = os.path.join(self.bindir, 'kubectl')
        tc.wt(k, FAKE_KUBECTL % sys.executable)
        os.chmod(k, 0o755)
        self.klog = os.path.join(self.d, 'kubectl.log')
        self.n = 0

    def files(self, d, t, live_dir, live=True, **pin_over):
        self.n += 1
        base = os.path.join(self.d, 'in-%d' % self.n)
        os.makedirs(base)
        cfg = copy.deepcopy(gv.DEFAULT_CONFIG)
        cfg.update(namespace_template='{episode_ref}',
                   approval={'required': list(pol.APPROVAL_FLOOR), 'approvers': ['alice'], 'approvals_dir': self.approvals})
        if live:
            cfg['live'] = self.pin(**pin_over)
        out = {}
        for name, obj in (('decision', d), ('trace', t), ('config', cfg)):
            out[name] = os.path.join(base, name + '.json')
            tc.wj(out[name], obj)
        out['live_dir'] = live_dir
        return out

    def cli(self, f, *extra, state='gstate', live=True):
        argv = [sys.executable, '-I', '-B', GOV_PY, 'govern', '--state', os.path.join(self.d, state), '--decision', f['decision'],
                '--trace', f['trace'], '--config', f['config']]
        if live:
            argv += ['--connector-state', os.path.join(self.op, 'state'), '--connector-config', self.cfg_path,
                     '--live-dir', f['live_dir']]
        env = dict(os.environ, PATH=self.bindir + os.pathsep + os.environ.get('PATH', ''), FAKE_KUBECTL_LOG=self.klog)
        p = subprocess.run(argv + list(extra), capture_output=True, text=True, env=env, timeout=120)
        return p.returncode, p.stdout + p.stderr

    def kubectl(self):
        return [json.loads(x) for x in rd(self.klog).splitlines()] if os.path.exists(self.klog) else []

    def mutations(self):
        return [c for c in self.kubectl() if not any(v in c for v in ('get', 'auth'))]

    def test_the_operator_entry_point_is_closed_to_actual_execution(self):
        now = time.time()
        d, t = fresh_live_pair(now)
        f = self.files(d, t, obs(d))
        rc, out = self.cli(f)
        self.assertEqual(rc, 3, out)
        self.assertIn('LIVE_EXECUTION_CLOSED', out)
        self.assertNotIn('Traceback', out)
        self.assertEqual(self.kubectl(), [], 'no cluster read and no action while live execution is closed')
        self.assertFalse(os.path.exists(os.path.join(self.op, 'state', 'AUDIT.jsonl')))
        led = [json.loads(x) for x in rd(os.path.join(self.d, 'gstate', gv.LEDGER)).splitlines()]
        self.assertEqual([e['kind'] for e in led], ['VERDICT', 'CONNECTOR_REFUSED'])

    def test_defaults_stay_observe_and_shadow(self):
        d, t = fresh_live_pair(time.time())
        rc, out = self.cli(self.files(d, t, obs(d), live=False), live=False)
        self.assertEqual(json.loads(out)['effective_mode'], 'SHADOW', out)
        self.assertEqual(self.kubectl(), [])

    def test_live_options_need_explicit_authorization_the_pin_and_the_wall_clock(self):
        d, t = fresh_live_pair(time.time())
        cases = {  # each refused for its own reason, before (and independently of) the closed real executor
            'connector options without a live authorization': (self.files(d, t, obs(d), live=False), (), True, 'live authorization'),
            'a live authorization without connector options': (self.files(d, t, obs(d)), (), False, None),
            'an injected replay clock': (self.files(d, t, obs(d)), ('--clock', str(int(time.time()))), True, 'wall clock'),
            'a connector config that is not the pinned bytes': (self.files(d, t, obs(d), connector_config_sha256='0' * 64), (), True,
                                                                'not the pinned'),
        }
        for i, (name, (f, extra, live, why)) in enumerate(sorted(cases.items())):
            with self.subTest(name):
                rc, out = self.cli(f, *extra, state='g-%d' % i, live=live)
                self.assertNotEqual(rc, 0, out)
                self.assertNotIn('Traceback', out)
                if why:
                    self.assertIn(why, out)
                    self.assertNotIn('LIVE_EXECUTION_CLOSED', out)
                self.assertEqual(self.mutations(), [], name)
        self.assertEqual(self.kubectl(), [], 'no cluster read before the authorization holds')

    def test_stop_stale_and_synthetic_evidence_never_act_through_the_entry_point(self):
        now = time.time()
        os.makedirs(os.path.join(self.op, 'factory-store'))
        tc.wt(os.path.join(self.op, 'factory-store', 'STOP'), 'operator stop\n')
        d, t = fresh_live_pair(now)
        rc, out = self.cli(self.files(d, t, obs(d)), state='g-stop')
        self.assertEqual(rc, 3, out)  # closed before STOP is even reached; the in-process tests prove STOP at the Engine
        os.unlink(os.path.join(self.op, 'factory-store', 'STOP'))
        d, t = live_pair(did='dec-live-old', incident='inc-old')          # recorded weeks ago: stale on the wall clock
        rc, out = self.cli(self.files(d, t, obs(d)), state='g-stale')
        self.assertEqual(json.loads(out)['effective_mode'], 'SHADOW', out)
        for i, ds in enumerate(('SYNTHETIC', 'REPLAY')):
            d, t = fresh_live_pair(now, data_state=ds, trace_state=ds, did='dec-live-%s' % ds.lower(), incident='inc-%d' % i)
            rc, out = self.cli(self.files(d, t, obs(d)), state='g-%s' % ds)
            self.assertNotEqual(json.loads(out)['effective_mode'], 'AUTO_RECOVER', out)
        self.assertEqual(self.mutations(), [])

class ShadowPolicy(Base):
    """Part C: the operator-pinned adopted remediation policy assessed on the product SHADOW path (shadow_policy). The connector
    Engine runs its own policy checks; nothing executes, experiment worlds stay grant-only, and without the key nothing changes."""

    def policy(self):
        sys.path.insert(0, HERE)
        import test_v2_connector as tc
        d = os.path.join(self.d, 'policy-src')
        os.makedirs(os.path.join(d, 'approvals'))
        deleg, review = os.path.join(d, 'DELEGATION.md'), os.path.join(d, 'REVIEW.md')
        tc.wt(deleg, 'operator delegation: adopt a test remediation policy\n')
        draft = pol.draft(deleg, {'ref': 'OP-1', 'text': 'I delegate policy adoption.'}, tc.body(os.path.join(d, 'approvals')))
        tc.wt(review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % draft['content_sha256'])
        path = pol.adopt(draft, review, os.path.join(d, 'policy'))
        return path, common.read_json(path)['content_sha256']

    def product(self, target='deployment/checkout', **over):
        d = mk(target=target)
        d['incident']['episode_ref'] = 'shop'
        d = oc.seal({k: v for k, v in d.items() if k != 'seal'})
        g = self.gov(namespace_template='{episode_ref}', **over)
        return g.govern(d)

    def test_without_shadow_policy_the_connector_record_is_unchanged(self):
        c = self.product()['connector']
        self.assertEqual(sorted(c), ['connector_audit_head', 'executed', 'executor_factory_calls', 'final_outcome', 'mode',
                                     'reasons', 'response_sha256', 'status', 'would_execute'])
        self.assertIn('POLICY_ADOPTED', c['reasons'])

    def test_the_pinned_policy_is_assessed_by_the_connector_on_a_product_target(self):
        path, sha = self.policy()
        out = self.product(shadow_policy={'path': path, 'sha256': sha})
        c = out['connector']
        self.assertEqual(out['verdict']['effective_mode'], 'SHADOW')
        self.assertEqual(c['policy'], {'policy_id': 'test-pol', 'version': 1, 'content_sha256': sha})
        ok = {x['check']: x['ok'] for x in c['checks']}
        for name in ('POLICY_ADOPTED', 'PRINCIPAL_ALLOWED', 'TTL_WITHIN_POLICY', 'NAMESPACE_ALLOWED', 'ACTION_ALLOWED'):
            self.assertTrue(ok[name], name)
        self.assertFalse(ok['TARGET_STATE_READ'], 'SHADOW governance reads no cluster: the target state is never read')
        self.assertEqual((c['final_outcome'], c['executed'], c['executor_factory_calls']), ('SHADOW_WOULD_NOT_EXECUTE', False, 0))

    def test_a_target_the_policy_does_not_allow_is_rejected_by_the_policy(self):
        path, sha = self.policy()
        c = self.product(target='deployment/unlisted', shadow_policy={'path': path, 'sha256': sha})['connector']
        self.assertEqual(c['status'], 'REJECTED')
        self.assertIn('ACTION_ALLOWED', c['reasons'])
        self.assertFalse(c['executed'])

    def test_a_policy_that_is_not_the_pinned_one_binds_nothing(self):
        path, sha = self.policy()
        c = self.product(shadow_policy={'path': path, 'sha256': 'f' * 64})['connector']
        self.assertIn('POLICY_ADOPTED', c['reasons'])
        self.assertIsNone(c['policy'])

    def test_an_experiment_world_is_never_assessed_by_the_policy(self):
        path, sha = self.policy()
        c = self.gov(shadow_policy={'path': path, 'sha256': sha}).govern(mk())['connector']
        self.assertIn('NOT_AN_EXPERIMENT_NAMESPACE', c['reasons'])
        self.assertNotIn('policy', c, 'an arena world is grant-only: the policy is not consulted and not recorded')
        self.assertFalse(c['executed'])

    def test_shadow_policy_is_exactly_an_absolute_path_and_a_sha256(self):
        for bad in ({'path': 'rel/POLICY.json', 'sha256': 'a' * 64}, {'path': '/p/POLICY.json', 'sha256': 'xyz'},
                    {'path': '/p/POLICY.json', 'sha256': 'a' * 64, 'mode': 'AUTO_RECOVER'}, '/p/POLICY.json'):
            cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), shadow_policy=bad)
            with self.subTest(bad):
                self.assertTrue(any('shadow_policy' in x for x in gv.config_problems(cfg)))
        ok = dict(copy.deepcopy(gv.DEFAULT_CONFIG), shadow_policy={'path': '/p/POLICY.json', 'sha256': 'a' * 64})
        self.assertEqual(gv.config_problems(ok), [])


class PolicyCommands(unittest.TestCase):
    """Part C: the connector's existing remediation-policy lifecycle (connector/policy.py draft, adopt, load) as commands."""

    def setUp(self):
        sys.path.insert(0, HERE)
        import test_v2_connector as tc
        self.tc = tc
        self.d = tempfile.mkdtemp(prefix='gov-pol-')
        os.makedirs(os.path.join(self.d, 'approvals'))
        self.deleg, self.text, self.body = (os.path.join(self.d, x) for x in ('DELEGATION.md', 'DECISION.txt', 'BODY.json'))
        tc.wt(self.deleg, 'operator delegation: adopt a test remediation policy\n')
        tc.wt(self.text, 'I delegate policy adoption.\n')
        tc.wj(self.body, tc.body(os.path.join(self.d, 'approvals')))

    def tearDown(self):
        for r, ds, fs in os.walk(self.d):
            for x in ds:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def run_main(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = gv.main(list(argv))
        return rc, out.getvalue() + err.getvalue()

    def draft(self, out=None):
        out = out or os.path.join(self.d, 'DRAFT.json')
        return self.run_main('policy-draft', '--delegation', self.deleg, '--decision-ref', 'OP-1', '--decision-text', self.text,
                             '--body', self.body, '--out', out), out

    def test_draft_adopt_and_check_go_through_the_connector_policy_lifecycle(self):
        (rc, out), draft = self.draft()
        self.assertEqual(rc, 0, out)
        rec = common.read_json(draft)
        self.assertEqual((rec['status'], rec['decision']), ('DRAFT', {'ref': 'OP-1', 'text': 'I delegate policy adoption.\n'}))
        review = os.path.join(self.d, 'REVIEW.md')
        self.tc.wt(review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % rec['content_sha256'])
        rc, out = self.run_main('policy-adopt', '--draft', draft, '--review', review, '--out-dir', os.path.join(self.d, 'policy'))
        self.assertEqual(rc, 0, out)
        path = os.path.join(self.d, 'policy', 'POLICY-test-pol-v1.json')
        self.assertEqual(os.stat(path).st_mode & 0o777, 0o444)
        sha = common.read_json(path)['content_sha256']
        rc, out = self.run_main('policy-check', '--policy', path, '--sha256', sha)
        self.assertEqual(rc, 0, out)
        doc = json.loads(out)
        self.assertEqual((doc['adopted'], doc['policy']['content_sha256'], doc['problems']), (True, sha, []))
        self.assertRegex(doc['executor_rbac_sha256'], '^[0-9a-f]{64}$')
        self.assertIn('shadow_policy', doc['governance_config'])
        rc, out = self.run_main('policy-check', '--policy', path, '--sha256', 'f' * 64)
        self.assertEqual(rc, 3, out)
        self.assertIn('not the operator-pinned', out)

    def test_check_writes_the_generated_rbac_manifest_once_and_never_for_a_policy_that_does_not_bind(self):
        (rc, _), draft = self.draft()
        sha = common.read_json(draft)['content_sha256']
        review = os.path.join(self.d, 'REVIEW.md')
        self.tc.wt(review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % sha)
        self.run_main('policy-adopt', '--draft', draft, '--review', review, '--out-dir', os.path.join(self.d, 'policy'))
        path = os.path.join(self.d, 'policy', 'POLICY-test-pol-v1.json')
        rbac = os.path.join(self.d, 'RBAC.yaml')
        rc, out = self.run_main('policy-check', '--policy', path, '--rbac-out', rbac)
        self.assertEqual(rc, 0, out)
        with open(rbac, 'rb') as f:
            data = f.read()
        self.assertEqual(hashlib.sha256(data).hexdigest(), json.loads(out)['executor_rbac_sha256'])
        self.assertIn(b'never applies it', data)
        self.assertEqual(json.loads(out)['rbac_manifest'], rbac)
        rc, out = self.run_main('policy-check', '--policy', path, '--rbac-out', rbac)
        self.assertEqual(rc, 3, 'written once')
        other = os.path.join(self.d, 'RBAC2.yaml')
        rc, out = self.run_main('policy-check', '--policy', path, '--sha256', 'f' * 64, '--rbac-out', other)
        self.assertEqual(rc, 3, out)
        self.assertFalse(os.path.exists(other))

    def test_a_draft_is_written_once_and_a_body_below_the_floors_is_refused(self):
        (rc, _), draft = self.draft()
        self.assertEqual(rc, 0)
        (rc, out), _ = self.draft(draft)
        self.assertEqual(rc, 3, out)
        self.tc.wj(self.body, self.tc.body(os.path.join(self.d, 'approvals'), approval_required=['rollback']))
        (rc, out), other = self.draft(os.path.join(self.d, 'DRAFT2.json'))
        self.assertEqual(rc, 3, out)
        self.assertFalse(os.path.exists(other))

    def test_adoption_needs_the_independent_review_of_this_draft(self):
        (_, _), draft = self.draft()
        review = os.path.join(self.d, 'REVIEW.md')
        self.tc.wt(review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % ('0' * 64))
        rc, out = self.run_main('policy-adopt', '--draft', draft, '--review', review, '--out-dir', os.path.join(self.d, 'policy'))
        self.assertEqual(rc, 3, out)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'policy', 'POLICY-test-pol-v1.json')))

    def test_the_policy_commands_take_only_their_own_options(self):
        for argv in (['policy-check', '--pol', 'x'], ['policy-adopt', '--draft', 'x', '--review', 'y', '--out-dir', 'z', '--force'],
                     ['policy-draft', '--apply']):
            with self.subTest(argv), self.assertRaises(SystemExit):
                self.run_main(*argv)


if __name__ == '__main__':
    unittest.main()
