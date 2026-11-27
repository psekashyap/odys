"""Governance (ops/factory/v2/governance.py): every rule refuses with an explanation; deterministic token buckets; hash-chained,
flocked ledger; connector submission in OBSERVE/SHADOW only, with zero executor calls; AUTO_RECOVER unreachable.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_governance.py
Offline: no cluster, no kubectl; the connector Engine runs in-process with its executor disabled.
"""
import copy
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import governance as gv  # noqa: E402
from v2.connector import engine as eng, policy as pol, schemas  # noqa: E402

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


if __name__ == '__main__':
    unittest.main()
