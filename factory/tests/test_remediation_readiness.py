"""Governed-remediation readiness (lane I, P2): properties of governance.py + connector that had no focused test.

  python3 -I -B factory/tests/test_remediation_readiness.py
Offline: no cluster, no kubectl, no executor. Every test ends with NoExecutor.calls unchanged (Base.tearDown).
Covered here (the rest is in test_governance*.py / test_connector.py / test_v2_core.py):
  - scale: no approval, its own token bucket, blast-radius budget after refill;
  - escalation: no blast radius required, exempt from COOLDOWN and SERVICE_BUDGET, never resets a target's cooldown;
  - the governance SHADOW replay of a world action without a cluster view is BLOCKED by the connector: would_execute False;
  - a held Factory WRITER.lock never turns governance into a writer (0 executor calls, executed False);
  - approvals: only an OS user, a Mission Control session or "campaign configuration" approves; an edited record never binds;
  - mode can only be lowered by the decision (OBSERVE decision -> OBSERVE); no config mode exists;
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

from factory import governance as gv  # noqa: E402
from factory.connector import approvals as appr, executor as ex, schemas  # noqa: E402
from test_governance import Base, mk  # noqa: E402  (fixtures only; its TestCases are not collected here)

V2 = os.path.dirname(HERE)


def rules(v):
    return {r['rule']: r['result'] for r in v['rules']}


class Scale(Base):
    def test_scale_needs_no_approval_and_has_its_own_bucket_then_blast_radius(self):
        self.edit_policy(cooldown=0)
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
        g = self.gov(config={'service_budget': {'window_s': 3600, 'max_actions': 1}})
        self.assertEqual(g.evaluate(mk(did='dec-r1', incident='inc-1'))['result'], 'ALLOWED')
        v = g.evaluate(mk(kind='escalate', services=0, pods=0, did='dec-e1', incident='inc-2'))
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual(rules(v)['SERVICE_BUDGET'], 'NOT_APPLICABLE')

    def test_remediating_action_must_declare_a_service(self):
        self.refused(self.gov().evaluate(mk(kind='scale', params={'replicas': 2}, services=0, pods=0)), 'BLAST_RADIUS')


class ExperimentWorldReplay(Base):
    def test_shadow_replay_of_a_world_action_never_would_execute_without_a_cluster_view(self):
        """Governance targets arena-<episode_ref>; the connector acts only in a world namespace it reads as owned. The replay
        has no cluster view, so even an ALLOWED verdict is never would_execute."""
        self.edit_policy(cooldown=0)
        g = self.gov()
        for kind, params in (('restart', {}), ('scale', {'replicas': 2})):
            out = g.govern(mk(kind=kind, params=params, did='dec-' + kind, incident='inc-' + kind,
                                       target='deployment/svc-00%d' % (1 if kind == 'restart' else 2)))
            self.assertEqual(out['verdict']['result'], 'ALLOWED', out['verdict']['refusals'])
            self.assertTrue(out['verdict']['connector_request']['target']['namespace'].startswith('arena-'))
            c = out['connector']
            self.assertEqual((c['status'], c['final_outcome'], c['would_execute']), ('BLOCKED', 'SHADOW_WOULD_NOT_EXECUTE', False))
            self.assertIn('NAMESPACE_OWNED', c['reasons'])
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
    def test_an_approval_names_who_approved_and_no_fixed_principal_passes(self):
        g = self.gov()
        v = g.evaluate(mk(kind='rollback'))
        h = v['decision_hash']
        for kind, source in (('brain', None), ('mission_control_session', None), ('campaign_configuration', None),
                             ('local_user', 'policy file')):
            with self.assertRaises(appr.ApprovalRefused):
                g.approvals.decide(h, 'APPROVED', kind, self.clock(), source=source)
        self.refused(g.evaluate(mk(kind='rollback', did='dec-again')), 'APPROVAL_REQUIRED')

    def test_an_edited_approval_record_does_not_bind(self):
        g = self.gov()
        h = g.evaluate(mk(kind='rollback'))['decision_hash']
        g.approvals.approve(h, self.clock())
        p = os.path.join(g.approvals.root, h, 'DECISION-0001.json')
        rec = json.loads(open(p).read())
        os.chmod(p, 0o600)
        with open(p, 'w') as f:
            json.dump(dict(rec, request_sha256='0' * 64), f)
        self.assertIn('does not bind', self.refused(g.evaluate(mk(kind='rollback', did='dec-2')), 'APPROVAL_REQUIRED')['detail'])


class ModeLowering(Base):
    def test_observe_decision_lowers_a_shadow_config(self):
        out = self.gov().govern(mk(mode='OBSERVE'))
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        self.assertEqual((out['connector']['mode'], out['connector']['final_outcome']), ('OBSERVE', 'RECORDED_OBSERVE_ONLY'))

    def test_auto_recover_is_unreachable_without_a_live_binding(self):
        cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), mode='AUTO_RECOVER')
        self.assertIn("unknown key 'mode'", ' '.join(gv.config_problems(cfg)))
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
        self.assertEqual(words, {'rollout', 'restart', 'undo', 'scale', 'annotate', 'exec'})  # exec: pg_terminate only
        for op in ('apply', 'create', 'delete', 'patch', 'exec'):
            with self.assertRaises(ex.ExecutorRefused):
                ex.check_op({'op': op, 'namespace': 'shop', 'name': 'a'})


if __name__ == '__main__':
    unittest.main()
