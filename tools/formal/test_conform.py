#!/usr/bin/env python3
"""Tests of tools/formal/conform.py on real journals (stdlib unittest; no cluster, no network).

The journals come from the real code: the connector Engine with its fake executor and fake cluster view (the connector
suite's Fixture) and the Governor (the governance suite's sealed decisions). Seeded violations are journal entries forged
with the Engine's own hash-chained AuditLog, so the chain still verifies and only the step itself is wrong.

  python3 -I -B tools/formal/test_conform.py
"""
import contextlib
import copy
import importlib.util
import io
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, REPO)
sys.path.insert(0, HERE)

import conform  # noqa: E402
from factory import governance as gv, store as store_mod  # noqa: E402
from factory.connector import approvals as appr, engine as eng  # noqa: E402

TESTS = os.path.join(REPO, 'factory', 'tests')


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, os.path.join(TESTS, filename))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tg = _load('odys_test_governance_fixtures', 'test_governance.py')     # sealed decisions, policy widening (reused)
tc = tg.tc                                                             # the connector suite's Fixture (reused)
RECORDED_MC_JOURNAL = os.path.join(REPO, 'apps', 'odys-mission-control', 'internal', 'brainplane', 'testdata', 'connector-journal')


def rules(rec):
    return sorted({v['invariant_or_rule'] for v in rec['violations']})


class LiveEngine(unittest.TestCase):
    """A governed Engine that executes (FakeExecutor): its AUDIT.jsonl, intervention audit and approvals."""

    def setUp(self):
        self.f = tc.Fixture()
        self.addCleanup(self._close)
        self.state = os.path.join(self.f.d, 'state')
        self.stop = store_mod.paths(os.path.join(self.f.d, 'factory-store'))['stop']

    def _close(self):
        self.f.engine.close()
        shutil.rmtree(self.f.d, ignore_errors=True)

    def check(self, **kw):
        a = dict(connectors=[self.state], approvals=[self.f.approvals_dir], stops=[self.stop])
        a.update(kw)
        return conform.check('ep1', **a)

    def run_restart(self, n=1, episode=None):
        r = self.f.handle(self.f.req(n, episode=episode))
        self.assertIn(r['status'], ('ACCEPTED', 'COMPLETED'), r['reasons'])
        self.assertTrue(r.get('execution_record'), r['reasons'])
        return r

    def run_rollback(self, n=2, episode='ep2'):
        q = self.f.req(n, action='rollback', episode=episode)
        self.f.approve(q)
        r = self.f.handle(q)
        self.assertTrue(r.get('execution_record'), r['reasons'])
        return q, r

    def forge(self, kind, **data):
        """Append a forged entry to the Engine's journal (the chain stays valid: only the step is wrong)."""
        self.f.engine.close()
        log = eng.AuditLog(os.path.join(self.state, eng.AUDIT_LOG if hasattr(eng, 'AUDIT_LOG') else 'AUDIT.jsonl'))
        ref = log.append(kind, self.f.clock[0], **data)
        self.f.engine = self.f.new_engine()
        return ref

    def started(self):
        with open(os.path.join(self.state, 'AUDIT.jsonl')) as fh:
            return [json.loads(x) for x in fh if '"EXECUTION_STARTED"' in x]

    # --------------------------------------------------------------- conforming
    def test_an_executed_restart_and_an_approved_rollback_conform(self):
        self.run_restart()
        self.f.clock[0] += 5
        self.run_rollback()
        rec = self.check()
        self.assertEqual((rec['result'], rec['violations']), ('PASS', []), rec)
        self.assertGreater(rec['steps_checked'], 8)
        self.assertEqual(rec['schema'], 'odys.conformance.v1')
        self.assertEqual(rec['spec'], 'formal/OdysSafety.tla')

    # --------------------------------------------------------------- seeded violations
    def test_a_high_action_without_approval_is_flagged(self):
        self.run_restart()
        self.forge('REQUEST', decision_id='dec-0009', request_sha256='0' * 64, valid=True, decision_hash='1' * 64,
                   request={'target': {'namespace': 'arena-ep3'}})
        self.forge('CHECKS', decision_id='dec-0009', checks=[], plan={'tier': 'HIGH'})
        self.forge('EXECUTION_STARTED', decision_id='dec-0009', op={'op': 'rollout_undo'}, target='x', action='rollback',
                   episode='ep3', decision_hash='1' * 64, approval_sha256=None, config_sha256=None)
        rec = self.check()
        self.assertEqual(rec['result'], 'VIOLATION')
        self.assertEqual(rules(rec), ['NoHighWithoutValidApproval'])

    def test_a_reused_approval_is_flagged(self):
        q, _ = self.run_rollback(episode='ep2')
        st = [e for e in self.started() if e['action'] == 'rollback'][0]
        self.forge('REQUEST', decision_id='dec-0010', request_sha256='0' * 64, valid=True, decision_hash=st['decision_hash'],
                   request={'target': {'namespace': 'arena-ep4'}})
        self.forge('EXECUTION_STARTED', decision_id='dec-0010', op=st['op'], target=st['target'], action='rollback',
                   episode='ep4', decision_hash=st['decision_hash'], approval_sha256=st['approval_sha256'], config_sha256=None)
        rec = self.check()
        self.assertEqual(rec['result'], 'VIOLATION')
        self.assertIn('NoApprovalReuse', rules(rec))

    def test_a_reused_approval_is_flagged_without_an_approvals_root(self):
        """Reuse needs only the journal: the same approval consumed twice is flagged even when no approvals root is given;
        what needs the root (is it APPROVED, for this hash, unexpired) stays UNAVAILABLE."""
        self.run_rollback(episode='ep2')
        st = [e for e in self.started() if e['action'] == 'rollback'][0]
        self.forge('REQUEST', decision_id='dec-0010', request_sha256='0' * 64, valid=True, decision_hash=st['decision_hash'],
                   request={'target': {'namespace': 'arena-ep4'}})
        self.forge('EXECUTION_STARTED', decision_id='dec-0010', op=st['op'], target=st['target'], action='rollback',
                   episode='ep4', decision_hash=st['decision_hash'], approval_sha256=st['approval_sha256'], config_sha256=None)
        rec = self.check(approvals=[])
        self.assertEqual((rec['result'], rules(rec)), ('VIOLATION', ['NoApprovalReuse']))
        self.assertIn('no approvals root', rec['reason'])

    def test_an_action_after_stop_is_flagged(self):
        self.run_restart()
        os.makedirs(os.path.dirname(self.stop), exist_ok=True)
        with open(self.stop, 'w') as fh:
            fh.write('stop\n')
        t = self.started()[0]['ts'] - 1       # the latch was set before the action began
        os.utime(self.stop, (t, t))
        rec = self.check()
        self.assertEqual(rec['result'], 'VIOLATION')
        self.assertEqual(rules(rec), ['NoActionAfterStop'])
        os.utime(self.stop, (t + 10, t + 10))   # set after the action: no violation
        self.assertEqual(self.check()['result'], 'PASS')

    def test_a_second_action_in_one_episode_is_flagged(self):
        self.run_restart()
        st = self.started()[0]
        self.forge('REQUEST', decision_id='dec-0011', request_sha256='0' * 64, valid=True, decision_hash='2' * 64,
                   request={'target': {'namespace': 'arena-ep1'}})
        self.forge('EXECUTION_STARTED', decision_id='dec-0011', op=st['op'], target=st['target'], action='restart',
                   episode='ep1', decision_hash='2' * 64, approval_sha256=None, config_sha256=None)
        rec = self.check()
        self.assertEqual(rules(rec), ['AtMostOneActionPerEpisode'])

    def test_an_action_outside_the_owned_namespace_is_flagged(self):
        self.forge('REQUEST', decision_id='dec-0012', request_sha256='0' * 64, valid=True, decision_hash='3' * 64,
                   request={'target': {'namespace': 'kube-system'}})
        self.forge('EXECUTION_STARTED', decision_id='dec-0012', op={'op': 'scale'}, target='x', action='scale',
                   episode='ep5', decision_hash='3' * 64, approval_sha256=None, config_sha256=None)
        rec = self.check()
        self.assertEqual(rules(rec), ['NoActionOutsideOwnedNamespace'])

    def test_a_decision_started_twice_is_flagged(self):
        self.run_restart()
        st = self.started()[0]
        data = {k: v for k, v in st.items() if k not in ('seq', 'at', 'ts', 'kind', 'prev', 'sha256')}
        self.forge('EXECUTION_STARTED', **data)
        rec = self.check()
        self.assertIn('NoDuplicateExecutionAfterCrash', rules(rec))

    def test_an_intervention_the_engine_did_not_start_is_flagged(self):
        self.run_restart()
        d = os.path.join(self.state, 'interventions', 'dec-0099')
        os.makedirs(d)
        with open(os.path.join(d, 'PRE-INTERVENTION.json'), 'w') as fh:
            json.dump({'decision_id': 'dec-0099', 'op': {'op': 'scale'}}, fh)
        rec = self.check()
        self.assertEqual(rules(rec), ['EveryExecutionAudited'])

    # --------------------------------------------------------------- never PASS on what cannot be read
    def test_a_broken_chain_is_unavailable(self):
        self.run_restart()
        p = os.path.join(self.state, 'AUDIT.jsonl')
        with open(p) as fh:
            lines = fh.readlines()
        with open(p, 'w') as fh:
            fh.writelines(lines[:1] + lines[2:])          # an entry removed: the chain no longer verifies
        rec = self.check()
        self.assertEqual(rec['result'], 'UNAVAILABLE')
        self.assertIn('does not verify', rec['reason'])

    def test_a_record_that_is_not_an_object_is_unavailable(self):
        self.run_restart()
        d = os.path.join(self.state, 'interventions', 'dec-0098')
        os.makedirs(d)
        with open(os.path.join(d, 'PRE-INTERVENTION.json'), 'w') as fh:
            json.dump(['not', 'an', 'object'], fh)
        rec = self.check()
        self.assertEqual(rec['result'], 'UNAVAILABLE')
        self.assertIn('does not have the shape', rec['reason'])

    def test_an_unknown_record_kind_is_unavailable(self):
        self.run_restart()
        self.forge('SOMETHING_NEW', decision_id='dec-0001')
        rec = self.check()
        self.assertEqual(rec['result'], 'UNAVAILABLE')
        self.assertIn('SOMETHING_NEW', rec['reason'])

    def test_nothing_to_replay_is_unavailable(self):
        rec = conform.check('ep1')
        self.assertEqual((rec['result'], rec['steps_checked']), ('UNAVAILABLE', 0))

    def test_cli_exit_codes_and_record(self):
        self.run_restart()
        out = os.path.join(self.f.d, 'out', 'CONFORMANCE.json')
        argv = ['check', '--episode', 'ep1', '--connector-state', self.state, '--approvals', self.f.approvals_dir, '--write', out]
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(conform.main(argv), 0)
        with open(out) as fh:
            rec = json.load(fh)
        self.assertEqual(set(rec) >= {'schema', 'episode_id', 'result', 'steps_checked', 'violations', 'spec', 'checked_at'}, True)
        self.assertEqual((rec['episode_id'], rec['result']), ('ep1', 'PASS'))
        st = self.started()[0]
        self.forge('EXECUTION_STARTED', **{k: v for k, v in st.items() if k not in ('seq', 'at', 'ts', 'kind', 'prev', 'sha256')})
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(conform.main(argv), 1)
        with open(out) as fh:
            rec = json.load(fh)
        self.assertEqual(rec['result'], 'VIOLATION')
        v = rec['violations'][0]
        self.assertEqual(set(v), {'step', 'action', 'invariant_or_rule', 'detail'})


class Governance(unittest.TestCase):
    """The governance ledger of a replay (SHADOW, no connector binding), as the post-seal run step writes it."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='conform-gov-')
        self.addCleanup(shutil.rmtree, self.d, True)
        tg.widen_policy_limits(self)
        self.policy = os.path.join(self.d, 'remediation-policy.json')
        doc = tg.pol.load(tg.pol.DEFAULT_PATH)
        tc.wj(self.policy, doc)
        self.approvals = os.path.join(self.d, 'approvals')
        self.out = os.path.join(self.d, 'post-seal')
        self.state = os.path.join(self.out, 'run', '_governance', 'example-episode')

    def govern(self, *decisions, clock_step=1, policy=None, start=None):
        clock = tg.Clock(tg.T_DEC + 5 if start is None else start)
        cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), policy_path=policy or self.policy)
        with gv.Governor(self.state, cfg, clock=clock, env=dict(os.environ, **{appr.ROOT_ENV: self.approvals})) as g:
            out = []
            for d in decisions:
                out.append(g.govern(d))
                clock.t += clock_step
        return out

    def check(self):
        src = conform.post_seal_sources(self.out, 'example-episode')
        self.assertEqual(src['governance'], [self.state])
        return conform.check('example-episode', src['governance'], src['connectors'], src['approvals'], policy_path=self.policy)

    def ledger(self):
        with open(os.path.join(self.state, 'GOVERNANCE-LEDGER.jsonl')) as fh:
            return [json.loads(x) for x in fh]

    def forge_verdict(self, change, dt=1):
        v = copy.deepcopy([e for e in self.ledger() if e['kind'] == 'VERDICT' and e['verdict']['result'] == 'ALLOWED'][0])
        log = eng.AuditLog(os.path.join(self.state, 'GOVERNANCE-LEDGER.jsonl'))
        verdict = change(v['verdict'])
        log.append('VERDICT', v['ts'] + dt, decision_id=verdict['decision_id'], verdict=verdict)

    def test_a_replayed_allowed_restart_conforms(self):
        r = self.govern(tg.mk())
        self.assertEqual(r[0]['verdict']['result'], 'ALLOWED')
        rec = self.check()
        self.assertEqual((rec['result'], rec['violations']), ('PASS', []), rec)
        self.assertGreaterEqual(rec['steps_checked'], 2)

    def test_an_allowed_action_inside_its_cooldown_is_flagged(self):
        self.govern(tg.mk())
        self.forge_verdict(lambda v: dict(v, decision_id='dec-0002'), dt=1)
        self.assertEqual(rules(self.check()), ['CooldownRespected'])

    def test_an_allowed_action_on_model_authority_alone_is_flagged(self):
        self.govern(tg.mk())

        def model(v):
            for r in v['rules']:
                if r['rule'] == 'ACTION_BASIS':
                    r['values'] = dict(r['values'], basis='MODEL_AUTHORITY')
            return dict(v, decision_id='dec-0003')
        self.forge_verdict(model, dt=100000)
        self.assertEqual(rules(self.check()), ['ModelAloneNeverActs'])

    def test_an_allowed_verdict_with_no_loadable_policy_is_unavailable(self):
        self.govern(tg.mk())
        src = conform.post_seal_sources(self.out, 'example-episode')
        rec = conform.check('example-episode', src['governance'], policy_path=tg.pol.DEFAULT_PATH + '.missing')
        self.assertEqual(rec['result'], 'UNAVAILABLE')
        self.assertIn('needs the remediation policy', rec['reason'])

    def test_a_verdict_under_another_policy_is_unavailable(self):
        self.govern(tg.mk())
        self.forge_verdict(lambda v: dict(v, decision_id='dec-0004', policy=dict(v['policy'], policy_sha256='f' * 64)), dt=100000)
        rec = self.check()
        self.assertEqual((rec['result'], rec['violations']), ('UNAVAILABLE', []))
        self.assertIn('was made under policy ffffffffffffffff', rec['reason'])

    def test_a_shadow_submission_that_executed_is_flagged(self):
        self.govern(tg.mk())
        v = [e for e in self.ledger() if e['kind'] == 'VERDICT'][0]
        eng.AuditLog(os.path.join(self.state, 'GOVERNANCE-LEDGER.jsonl')).append(
            'CONNECTOR', tg.T_DEC + 10, decision_id='dec-0001', verdict_ref={'seq': v['seq'], 'sha256': v['sha256']},
            connector={'mode': 'SHADOW', 'executed': True})
        rec = self.check()
        self.assertEqual((rec['result'], rules(rec)), ('VIOLATION', ['NoExecutionOutsideLiveMode']))
        self.assertEqual(rec['violations'][0]['action'], 'EngineStart')


    def test_a_same_named_target_in_another_world_is_not_inside_its_cooldown(self):
        # the cooldown key is (world namespace, target): the same target string in another episode's world, past the global
        # cooldown and inside the per-target one, conforms; the same world does not
        self.govern(tg.mk())

        def world(ns, did, kind='restart'):
            def change(v):
                req = dict(v['connector_request'], target=dict(v['connector_request']['target'], namespace=ns))
                return dict(v, decision_id=did, connector_request=req, action=dict(v['action'], kind=kind))
            return change
        self.forge_verdict(world('arena-other-world', 'dec-0005'), dt=200)
        self.assertEqual((self.check()['result'], self.check()['violations']), ('PASS', []))
        self.forge_verdict(world('arena-example-episode', 'dec-0006', kind='scale'), dt=400)   # its own bucket: only the cooldown
        self.assertEqual(rules(self.check()), ['CooldownRespected'])


class Released(tg.LiveBase):
    """A live verdict the connector BLOCKED and governance released (RELEASED), then the same action executed as attempt 2:
    the replay gives its tokens and approval back and drops its cooldown, as the spec's Release does."""

    def check(self, g):
        return conform.check('shop', governance=[g.state_dir], connectors=[os.path.join(self.op, 'state')],
                             approvals=[self.approvals_root], policy_path=self.policy_path)

    def test_a_released_block_and_the_later_execution_conform(self):
        self.cluster.workloads[tg.NS + '/deployment/checkout']['rollout_in_progress'] = True
        g = self.live_gov()
        d, t = tg.live_pair(kind='rollback', key=True)
        v = g.govern(d, trace=t, live_dir=tg.obs(d))['verdict']
        appr.Approvals(self.approvals_root).approve(v['decision_hash'], self.clock())
        self.assertEqual(g.govern(d, trace=t, live_dir=tg.obs(d))['connector']['status'], 'BLOCKED')
        self.cluster.workloads[tg.NS + '/deployment/checkout']['rollout_in_progress'] = False
        self.clock.t += gv.RESUBMIT_AFTER_S
        d2, t2 = tg.live_pair(kind='rollback', did='dec-live-0002', key=True)
        self.assertTrue(g.govern(d2, trace=t2, live_dir=tg.obs(d2))['connector']['executed'])
        g.close()
        self.govs.remove(g)
        rec = self.check(g)
        self.assertEqual((rec['result'], rec['violations']), ('PASS', []), rec)
        self.assertIn('RELEASED', [e['kind'] for e in self.ledger(g)])

    def test_a_release_of_an_executed_action_is_flagged(self):
        g = self.live_gov()
        d, t = tg.live_pair()
        v = g.govern(d, trace=t, live_dir=tg.obs(d))['verdict']
        g.close()
        self.govs.remove(g)
        eng.AuditLog(os.path.join(g.state_dir, gv.LEDGER)).append(
            'RELEASED', self.clock() + 1, decision_id=v['decision_id'], verdict_ref=v['ledger'], decision_hash=v['decision_hash'],
            attempt=1, reasons=['NO_ROLLOUT_IN_PROGRESS'], buckets_after={}, approval_sha256=None,
            resubmit_until=gv.schemas.iso(int(self.clock()) + 300))
        rec = self.check(g)
        self.assertEqual((rec['result'], rules(rec)), ('VIOLATION', ['BudgetNeverNegative', 'NoDuplicateExecutionAfterCrash']))


class SharedGovernance(Governance):
    """A governance ledger shared by two episodes (the top-level run/_governance of a campaign's post-seal run): each
    episode's record holds only its own steps; the shared state (buckets, cooldowns, used approvals) is replayed in full."""

    def setUp(self):
        super().setUp()
        self.state = os.path.join(self.out, 'run', '_governance')

    def other(self, did='dec-0002'):
        d = tg.mk(did=did, incident='inc-2', target='deployment/svc-002')
        d['incident']['episode_ref'] = 'other-episode'
        return tg.oc.seal(d)

    def forge_other(self, change, dt):
        v = copy.deepcopy([e for e in self.ledger() if e['kind'] == 'VERDICT' and e['verdict']['result'] == 'ALLOWED'
                           and e['verdict']['connector_request']['correlation']['experiment_id'] == 'other-episode'][-1])
        eng.AuditLog(os.path.join(self.state, 'GOVERNANCE-LEDGER.jsonl')).append(
            'VERDICT', v['ts'] + dt, decision_id='dec-0003', verdict=change(dict(v['verdict'], decision_id='dec-0003')))

    def check_episode(self, episode):
        src = conform.post_seal_sources(self.out, episode)
        self.assertEqual(src['governance'], [self.state])
        self.assertIn(self.state, src['shared'])
        return conform.check(episode, src['governance'], src['connectors'], src['approvals'], policy_path=self.policy,
                             shared=src['shared'])

    def check(self):
        return self.check_episode('example-episode')

    def test_only_the_violating_episode_is_flagged(self):
        r = self.govern(tg.mk(), self.other(), clock_step=200)      # past the global cooldown, within the decision TTL
        self.assertEqual([x['verdict']['result'] for x in r], ['ALLOWED', 'ALLOWED'])

        def model(v):
            for x in v['rules']:
                if x['rule'] == 'ACTION_BASIS':
                    x['values'] = dict(x['values'], basis='MODEL_AUTHORITY')
            return v
        self.forge_other(model, dt=1000)
        mine = self.check_episode('example-episode')
        self.assertEqual((mine['result'], mine['violations']), ('PASS', []), mine)
        theirs = self.check_episode('other-episode')
        self.assertEqual((theirs['result'], rules(theirs)), ('VIOLATION', ['ModelAloneNeverActs']))
        with open(os.path.join(self.state, 'connector', 'shadow', 'state', 'AUDIT.jsonl')) as fh:
            journal = len(fh.readlines())
        self.assertEqual(mine['steps_checked'] + theirs['steps_checked'], len(self.ledger()) + journal, 'every step has one owner')

    def test_another_episodes_verdict_under_an_earlier_policy_does_not_make_this_episode_unavailable(self):
        """The recorded case (every post-seal CONFORMANCE.json after 2026-12-07T11:11Z): the cluster's persistent ledger holds an
        ALLOWED verdict of an earlier episode made under the policy then in force. This episode's check is scoped to its own
        steps: the other verdict is not judged, its recorded effect on the shared buckets and cooldowns is adopted; the other
        episode's own check still needs its own policy."""
        old = os.path.join(self.d, 'remediation-policy.old.json')
        doc = tg.pol.load(self.policy)
        doc['global']['cooldown_s'] = doc['global']['cooldown_s'] + 1
        tc.wj(old, doc)
        self.assertNotEqual(tg.pol.sha256(doc), tg.pol.sha256(tg.pol.load(self.policy)))
        self.govern(self.other(), policy=old)
        self.govern(tg.mk(), start=tg.T_DEC + 5 + 200)               # past the global cooldown, within the decision TTL
        ours = [e for e in self.ledger() if e['kind'] == 'VERDICT' and e['verdict']['result'] == 'ALLOWED']
        self.assertEqual(len(ours), 2)
        mine = self.check_episode('example-episode')
        self.assertEqual((mine['result'], mine['violations']), ('PASS', []), mine)
        theirs = self.check_episode('other-episode')
        self.assertEqual(theirs['result'], 'UNAVAILABLE')
        self.assertIn('was made under policy', theirs['reason'])

    def test_a_verdict_without_a_connector_correlation_is_the_episodes_by_its_decision_or_incident_id(self):
        self.govern(tg.mk())
        last = self.ledger()[-1]
        eng.AuditLog(os.path.join(self.state, 'GOVERNANCE-LEDGER.jsonl')).append(
            'VERDICT', last['ts'] + 1, decision_id='dec-0042',
            verdict={'decision_id': 'dec-0042', 'incident_id': 'inc-42', 'result': 'REFUSED', 'action': None})
        src = conform.post_seal_sources(self.out, 'example-episode')
        base = conform.check('example-episode', src['governance'], policy_path=self.policy, shared=src['shared'])
        for ids in ({'decision_ids': ['dec-0042']}, {'incident_ids': ['inc-42']}):
            rec = conform.check('example-episode', src['governance'], policy_path=self.policy, shared=src['shared'], scope_ids=ids)
            self.assertEqual((rec['result'], rec['steps_checked']), ('PASS', base['steps_checked'] + 1), ids)

    def test_an_adopted_verdict_still_counts_in_the_shared_cooldown(self):
        old = os.path.join(self.d, 'remediation-policy.old.json')
        doc = tg.pol.load(self.policy)
        doc['global']['cooldown_s'] = doc['global']['cooldown_s'] + 1
        tc.wj(old, doc)
        self.govern(self.other(), policy=old)
        theirs = [e for e in self.ledger() if e['kind'] == 'VERDICT' and e['verdict']['result'] == 'ALLOWED'][-1]
        self.assertEqual(theirs['verdict']['connector_request']['correlation']['experiment_id'], 'other-episode')
        # a forged action of this episode, under the loaded policy, 1 s after the other episode's adopted one: inside the
        # global cooldown, which only the adopted verdict can show
        v = copy.deepcopy(theirs['verdict'])
        v.update(decision_id='dec-0009', action=dict(v['action'], target='deployment/svc-003'),
                 policy=dict(v['policy'], policy_sha256=tg.pol.sha256(tg.pol.load(self.policy))))
        v['connector_request']['correlation']['experiment_id'] = 'example-episode'
        eng.AuditLog(os.path.join(self.state, 'GOVERNANCE-LEDGER.jsonl')).append('VERDICT', theirs['ts'] + 1,
                                                                                decision_id='dec-0009', verdict=v)
        self.assertEqual(rules(self.check_episode('example-episode')), ['CooldownRespected'])

    def test_the_shared_cooldown_still_counts_the_other_episodes_actions(self):
        self.govern(self.other(), tg.mk(), clock_step=200)
        # the other episode scales another workload 1 s after this episode's restart: inside the global cooldown, which only
        # this episode's step (replayed, never flagged here) can show
        self.forge_other(lambda v: dict(v, action=dict(v['action'], kind='scale', target='deployment/svc-003')), dt=201)
        self.assertEqual(self.check_episode('example-episode')['result'], 'PASS')
        self.assertEqual(rules(self.check_episode('other-episode')), ['CooldownRespected'])


class LiveRecord(unittest.TestCase):
    """The live loop's journals of `odys run` (INTERFACES §5): the persistent connector state, its intervention audit and the
    host approvals root several episodes share, named by each episode's <post-seal>/live/<ep>/LIVE-LOOP.json. The checker
    replays them in full and counts and flags only the episode's own steps (correlation.experiment_id /
    EXECUTION_STARTED.episode). LiveEngine's fixture, without its tests."""
    _close, check, run_restart, forge, started = (LiveEngine._close, LiveEngine.check, LiveEngine.run_restart, LiveEngine.forge,
                                                  LiveEngine.started)

    def setUp(self):
        LiveEngine.setUp(self)
        self.out = os.path.join(self.f.d, 'ps', 'campaign-x')

    def run_rollback(self, n=2, episode='ep2'):
        """An approved rollback whose approval request names its episode, as governance writes it (Governor._approval)."""
        q = self.f.req(n, action='rollback', episode=episode)
        a, h = appr.Approvals(self.f.approvals_dir), appr.decision_hash(q)
        a.request(h, {'decision_id': q['decision_id'], 'episode': episode}, self.f.doc['actions']['rollback']['ttl_s'], self.f.clock[0])
        a.decide(h, 'APPROVED', 'local_user', self.f.clock[0])
        r = self.f.handle(q)
        self.assertTrue(r.get('execution_record'), r['reasons'])
        return q, r

    def live(self, episode, **over):
        rec = {'schema': 'odys.live-loop.v1', 'episode_id': episode, 'namespace': 'arena-' + episode, 'mode': 'auto',
               'governance_state': os.path.join(self.f.d, 'no-governance-here'), 'ledger': {'from_seq': 1, 'to_seq': 0},
               'connector_state': self.state, 'intervention_audit_dir': os.path.join(self.state, 'interventions'),
               'approvals_root': self.f.approvals_dir, 'decisions': [], 'executions': [], 'approvals': []}
        rec.update(over)
        d = os.path.join(self.out, 'live', episode)
        os.makedirs(d, mode=0o700, exist_ok=True)
        with open(os.path.join(d, 'LIVE-LOOP.json'), 'w') as fh:
            json.dump(rec, fh)

    def check_episode(self, episode):
        src = conform.post_seal_sources(self.out, episode)
        return conform.check(episode, src['governance'], src['connectors'], src['approvals'], src['interventions'],
                             stops=[self.stop], shared=src['shared'], unavailable=src['unavailable']), src

    def test_each_episode_is_checked_on_its_own_steps_of_the_shared_live_journals(self):
        self.run_restart(episode='ep1')
        self.f.clock[0] += 5
        self.run_rollback(episode='ep2')
        self.live('ep1')
        self.live('ep2')
        mine, src = self.check_episode('ep1')
        self.assertEqual((mine['result'], mine['violations']), ('PASS', []), mine)
        self.assertEqual((src['connectors'], src['interventions'], src['approvals']),
                         ([self.state], [os.path.join(self.state, 'interventions')], [self.f.approvals_dir]))
        self.assertTrue({self.state, self.f.approvals_dir} <= set(src['shared']))
        self.assertEqual(src['live'], os.path.join(self.out, 'live', 'ep1', 'LIVE-LOOP.json'))
        theirs, _ = self.check_episode('ep2')
        self.assertEqual(theirs['result'], 'PASS', theirs)
        alone = self.check(connectors=[self.state], approvals=[self.f.approvals_dir])     # the same journals, unscoped
        self.assertEqual(mine['steps_checked'] + theirs['steps_checked'], alone['steps_checked'], 'every step has one owner')

    def test_only_the_episode_that_broke_a_rule_is_flagged(self):
        self.run_restart(episode='ep1')
        self.f.clock[0] += 5
        q, _ = self.run_rollback(episode='ep2')
        st = [e for e in self.started() if e['action'] == 'rollback'][0]
        self.forge('REQUEST', decision_id='dec-0011', request_sha256='0' * 64, valid=True, decision_hash='2' * 64,
                   request={'target': {'namespace': 'arena-ep2'}, 'correlation': {'experiment_id': 'ep2'}})
        self.forge('EXECUTION_STARTED', decision_id='dec-0011', op=st['op'], target=st['target'], action='restart',
                   episode='ep2', decision_hash='2' * 64, approval_sha256=None, config_sha256=None)
        self.live('ep1')
        self.live('ep2')
        self.assertEqual(self.check_episode('ep1')[0]['result'], 'PASS')
        self.assertEqual(rules(self.check_episode('ep2')[0]), ['AtMostOneActionPerEpisode'])

    def test_the_post_seal_cli_finds_the_live_journals(self):
        self.run_restart(episode='ep1')
        self.live('ep1')
        out = os.path.join(self.out, 'run', 'ep1', 'CONFORMANCE.json')
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(conform.main(['check', '--episode', 'ep1', '--post-seal', self.out, '--stop', self.stop,
                                           '--write', out]), 0)
        with open(out) as fh:
            rec = json.load(fh)
        self.assertEqual((rec['result'], rec['sources']['connectors'], rec['sources']['live']),
                         ('PASS', [self.state], os.path.join(self.out, 'live', 'ep1', 'LIVE-LOOP.json')))
        self.assertGreater(rec['steps_checked'], 3)

    def test_a_live_record_that_is_not_this_episode_s_is_unavailable_never_pass(self):
        self.run_restart(episode='ep1')
        self.live('ep1', episode_id='ep9')
        rec, src = self.check_episode('ep1')
        self.assertEqual((rec['result'], src['connectors']), ('UNAVAILABLE', []))
        self.assertIn('live record', rec['reason'])

    def test_the_intervention_audit_is_the_directory_the_live_record_names(self):
        """The cluster's intervention audit lives at <cluster home>/connector/interventions, beside the connector state: the
        checker reads the directory the live record names, never a default under the connector state."""
        self.run_restart(episode='ep1')
        audit = os.path.join(self.f.d, 'connector', 'interventions')
        shutil.copytree(os.path.join(self.state, 'interventions'), audit)
        self.live('ep1', intervention_audit_dir=audit)
        rec, src = self.check_episode('ep1')
        self.assertEqual((rec['result'], src['interventions']), ('PASS', [audit]), rec)
        shutil.rmtree(audit)
        os.makedirs(audit)                                   # the named audit lacks the started execution's record
        self.assertEqual(rules(self.check_episode('ep1')[0]), ['EveryExecutionAudited'])

    def test_no_live_record_changes_nothing(self):
        self.run_restart(episode='ep1')
        src = conform.post_seal_sources(self.out, 'ep1')
        self.assertEqual((src['connectors'], src['live'], src['unavailable']), ([], None, []))


class RecordedFixtures(unittest.TestCase):
    """Every recorded journal of a run in the repository: Mission Control's connector-journal test data."""

    def test_the_recorded_connector_journal_conforms(self):
        rec = conform.check('recorded', connectors=[RECORDED_MC_JOURNAL])
        self.assertEqual(rec['result'], 'PASS', rec)
        self.assertEqual(rec['steps_checked'], 5)


if __name__ == '__main__':
    unittest.main()
