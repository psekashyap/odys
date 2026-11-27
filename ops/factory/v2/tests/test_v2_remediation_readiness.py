"""Governed-remediation readiness (lane I, P2): properties of governance.py + connector that had no focused test.

  python3 -I -B ops/factory/v2/tests/test_v2_remediation_readiness.py
Offline: no cluster, no kubectl, no executor. Every test ends with NoExecutor.calls unchanged (Base.tearDown).
Covered here (the rest is in test_v2_governance*.py / test_v2_connector*.py / test_v2_core.py):
  - scale: no approval, its own token bucket, blast-radius budget after refill;
  - escalation: no blast radius required, exempt from COOLDOWN and SERVICE_BUDGET, never resets a target's cooldown;
  - the governance SHADOW replay of any experiment-world action is REJECTED by the connector (no grant): would_execute False;
  - a held Factory WRITER.lock never turns governance into a writer (0 executor calls, executed False);
  - human approval: the Brain principal can never be an approver; unlisted approver and group-writable records refused;
  - mode can only be lowered by the decision too (SHADOW config + OBSERVE decision -> OBSERVE);
  - RBAC is generated only: no code path of governance/connector applies manifests; executor verbs are an allowlist.
"""
import copy
import fcntl
import json
import os
import re
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import governance as gv  # noqa: E402
from v2.connector import executor as ex, policy as pol, schemas  # noqa: E402
from test_v2_governance import Base, mk  # noqa: E402  (fixtures only; its TestCases are not collected here)

V2 = os.path.dirname(HERE)


def rules(v):
    return {r['rule']: r['result'] for r in v['rules']}


class Scale(Base):
    def test_scale_needs_no_approval_and_has_its_own_bucket_then_blast_radius(self):
        g = self.gov()
        vs = [g.evaluate(mk(kind='scale', params={'replicas': 3}, did='dec-s%d' % i, incident='inc-s%d' % i,
                            target='deployment/svc-00%d' % i)) for i in (1, 2, 3)]
        for v in vs[:2]:
            self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
            self.assertEqual(rules(v)['APPROVAL_REQUIRED'], 'NOT_APPLICABLE')
            self.assertEqual(v['connector_request']['action'], {'type': 'scale', 'params': {'replicas': 3}})
        r = self.refused(vs[2], 'TOKEN_BUCKET_ACTION')            # action:scale capacity 2
        self.assertEqual(r['values']['bucket'], 'action:scale')
        self.assertEqual([x['rule'] for x in vs[2]['refusals']], ['TOKEN_BUCKET_ACTION'])
        self.clock.t += 900                                          # one scale token refilled; blast window (3600 s) still open
        v = g.evaluate(mk(kind='scale', params={'replicas': 3}, did='dec-s4', incident='inc-s4', target='deployment/svc-004',
                          services=2, decided_at=schemas.iso(int(self.clock.t) - 5)))
        self.assertEqual([x['rule'] for x in v['refusals']], ['BLAST_RADIUS'])  # 2 used + 2 declared > max_services 3

    def test_scale_is_replayed_in_shadow_without_execution(self):
        out = self.gov().govern(mk(kind='scale', params={'replicas': 2}))
        self.assertEqual(out['verdict']['result'], 'ALLOWED')
        self.assertEqual((out['connector']['executor_factory_calls'], out['connector']['executed']), (0, False))


class Escalation(Base):
    def test_escalate_needs_no_blast_radius_and_ignores_cooldown(self):
        g = self.gov()
        self.assertEqual(g.evaluate(mk(did='dec-r1', incident='inc-1'))['result'], 'ALLOWED')     # restart svc-001
        self.clock.t += 5
        v = g.evaluate(mk(kind='escalate', services=0, pods=0, did='dec-e1', incident='inc-2'))  # same target, cooling down
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual((rules(v)['COOLDOWN'], rules(v)['BLAST_RADIUS']), ('PASS', 'PASS'))
        self.clock.t += 5
        r = self.refused(g.evaluate(mk(did='dec-r2', incident='inc-3')), 'COOLDOWN')
        self.assertEqual(r['values']['last_action_ledger_seq'], 1)   # the cooldown still counts from the restart, not the escalate

    def test_escalate_is_not_service_budgeted(self):
        g = self.gov(service_budget={'window_s': 3600, 'max_actions': 1})
        self.assertEqual(g.evaluate(mk(did='dec-r1', incident='inc-1'))['result'], 'ALLOWED')
        v = g.evaluate(mk(kind='escalate', services=0, pods=0, did='dec-e1', incident='inc-2'))
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual(rules(v)['SERVICE_BUDGET'], 'NOT_APPLICABLE')

    def test_remediating_action_must_declare_a_service(self):
        self.refused(self.gov().evaluate(mk(kind='scale', params={'replicas': 2}, services=0, pods=0)), 'BLAST_RADIUS')


class ExperimentWorldReplay(Base):
    def test_shadow_replay_of_a_world_action_is_rejected_without_a_grant(self):
        """Governance targets arena-<episode_ref>; the connector admits an experiment world only under an adopted, pinned grant.
        Governance's replay config has none, so even an ALLOWED verdict is never would_execute (C0 gap, pinned)."""
        g = self.gov()
        for kind, params in (('restart', {}), ('scale', {'replicas': 2})):
            out = g.govern(mk(kind=kind, params=params, did='dec-' + kind, incident='inc-' + kind,
                                       target='deployment/svc-00%d' % (1 if kind == 'restart' else 2)))
            self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
            self.assertTrue(out['verdict']['connector_request']['target']['namespace'].startswith('arena-'))
            c = out['connector']
            self.assertEqual((c['status'], c['final_outcome'], c['would_execute']), ('REJECTED', 'SHADOW_WOULD_NOT_EXECUTE', False))
            self.assertIn('NOT_AN_EXPERIMENT_NAMESPACE', c['reasons'])
            self.assertEqual((c['executor_factory_calls'], c['executed']), (0, False))


class SingleWriter(Base):
    def test_held_factory_writer_lock_never_makes_governance_a_writer(self):
        store = os.path.join(self.d, 'factory-store')
        os.makedirs(store)
        lf = open(os.path.join(store, 'WRITER.lock'), 'a')
        try:
            fcntl.flock(lf, fcntl.LOCK_EX | fcntl.LOCK_NB)     # a Factory episode is "running"
            g = self.gov()
            out = g.govern(mk())
            self.assertEqual((out['connector']['executor_factory_calls'], out['connector']['executed']), (0, False))
            self.refused(g.govern(mk(kind='rollback', did='dec-rb', incident='inc-rb'))['verdict'], 'APPROVAL_REQUIRED')
            with open(os.path.join(self.d, 'state', 'connector', 'shadow', 'state', 'AUDIT.jsonl')) as f:
                kinds = [json.loads(x)['kind'] for x in f]
            self.assertFalse({'EXECUTION_STARTED', 'EXECUTION', 'CLEANUP_SCHEDULED'} & set(kinds), kinds)
        finally:
            lf.close()


class Approval(Base):
    def _approval(self, ad, ref, d, g, approver='alice', mode=0o600):
        req = gv.brain_request(d, gv.selected_action(d), 'SHADOW', self.clock(), g.cfg)
        p = os.path.join(ad, ref + '.json')
        with open(p, 'w') as f:
            json.dump({'schema': pol.APPROVAL_SCHEMA, 'approval_ref': ref, 'approver': approver, 'decision_id': req['decision_id'],
                       'action_type': 'rollback', 'target': req['target'], 'expires_at': schemas.iso(int(self.clock()) + 600)}, f)
        os.chmod(p, mode)

    def test_brain_principal_can_never_approve(self):
        with self.assertRaises(gv.GovernanceRefused) as cm:
            self.gov(approval={'required': ['rollback', 'load_shed'], 'approvers': ['odys-brain'], 'approvals_dir': self.d})
        self.assertIn('cannot approve itself', str(cm.exception))

    def test_unlisted_approver_and_writable_record_refused(self):
        ad = os.path.join(self.d, 'approvals')
        os.makedirs(ad)
        g = self.gov(approval={'required': ['rollback', 'load_shed'], 'approvers': ['alice'], 'approvals_dir': ad})
        d = mk(kind='rollback')
        self._approval(ad, 'appr-m', d, g, approver='mallory')
        self.assertIn('not a listed human approver', self.refused(g.evaluate(d, approval_ref='appr-m'), 'APPROVAL_REQUIRED')['detail'])
        self._approval(ad, 'appr-w', d, g, mode=0o666)
        self.assertIn('not group/world writable', self.refused(g.evaluate(d, approval_ref='appr-w'), 'APPROVAL_REQUIRED')['detail'])
        self._approval(ad, 'appr-ok', d, g)
        self.assertEqual(g.evaluate(d, approval_ref='appr-ok')['result'], 'ALLOWED')


class ModeLowering(Base):
    def test_observe_decision_lowers_a_shadow_config(self):
        out = self.gov().govern(mk(mode='OBSERVE'))
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        self.assertEqual((out['connector']['mode'], out['connector']['final_outcome']), ('OBSERVE', 'RECORDED_OBSERVE_ONLY'))

    def test_auto_recover_is_unreachable_from_every_entry(self):
        cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), mode='AUTO_RECOVER')
        self.assertIn(gv.C0_REFUSAL, ' '.join(gv.config_problems(cfg)))
        self.assertNotIn('AUTO_RECOVER', gv.SUBMIT_MODES)
        v = self.gov().evaluate(mk())
        with self.assertRaises(gv.GovernanceRefused):
            self.govs[0].submit(dict(v, connector_request=dict(v['connector_request'], requested_mode='AUTO_RECOVER')))


class RbacGeneratedOnly(unittest.TestCase):
    SOURCES = [os.path.join(V2, 'governance.py')] + [os.path.join(V2, 'connector', n) for n in sorted(os.listdir(os.path.join(V2, 'connector')))
                                                      if n.endswith('.py')]

    def test_no_code_path_applies_manifests_or_writes_rbac(self):
        """Only executor.py spawns processes (the allowlisted kubectl verbs); rbac_manifest() returns text and writes nothing."""
        spawners = []
        for p in self.SOURCES:
            with open(p) as f:
                src = f.read()
            if re.search(r'\bsubprocess\b|os\.system|Popen', src):
                spawners.append(os.path.basename(p))
            self.assertNotRegex(src, r"""['"]apply['"]""", p)
        self.assertEqual(spawners, ['executor.py'])

    def test_executor_verbs_are_a_closed_allowlist(self):
        words = {w for v in ex.KUBECTL_VERBS.values() for w in v}
        self.assertEqual(words, {'rollout', 'restart', 'undo', 'scale', 'annotate'})
        for op in ('apply', 'create', 'delete', 'patch', 'exec'):
            with self.assertRaises(ex.ExecutorRefused):
                ex.check_op({'op': op, 'namespace': 'shop', 'name': 'a'})


if __name__ == '__main__':
    unittest.main()
