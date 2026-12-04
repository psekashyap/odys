"""C1-D: the separately versioned executed-action evaluation (odys.decision-eval.executed.v1), offline.

It binds the sealed decision, its governed LIVE authorization, the verified execution receipt and the measured outcome. It never
credits the Brain for a recovery merely because recovery followed the action, nor for experiment cleanup or a recovery that
preceded the action. The historical evaluator (decision_eval, odys.decision-eval.v1) and its non-execution contract are unchanged.
  python3 -I -B ops/factory/v2/tests/test_v2_decision_eval_executed.py
"""
import copy
import importlib.util
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, decision_eval as de, decision_eval_executed as dx, executed_recovery as er, governance as gv  # noqa: E402
from v2.connector import schemas  # noqa: E402


def _recovery_tests():
    spec = importlib.util.spec_from_file_location('odys_test_v2_executed_recovery_fixtures', os.path.join(HERE, 'test_v2_executed_recovery.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tr = _recovery_tests()  # the C1-C suite's governed execution and sealed-stage fixtures (reused, not copied)
O = tr.O


def truth(removed_at=None, expected='restart', target='checkout', episode='shop'):
    """A synthetic evaluator truth (test fixture) in decision_eval.truth_from_records' shape, as far as scoring reads it."""
    return {'steps': [{'step_id': 's0', 'catalogued_remediation': 'ROLLOUT_RESTART', 'expected_action': expected, 'target': target}],
            'catalogue': 'test-catalogue', 'manifested': True, 'removed_at': removed_at, 'recovery': 'RECOVERED',
            'cleanup': 'VERIFIED', 'episode_id': episode}


class ExecutedEvaluation(tr.tg.LiveBase):
    executed = tr.ExecutedRecovery.executed

    def run_case(self, err, now=O + 700, **kw):
        g, d, v, c = self.executed()
        self.clock.t = now
        out = er.measure_and_record(g, d, v, c, tr.stage(self.d, err))
        self.g = g
        return d, v, out['record']

    def ev(self, *args, **kw):
        return dx.evaluate_executed(self.g, *args, **kw)

    def test_a_governed_recovery_is_scored_without_causal_credit(self):
        d, v, r = self.run_case(tr.incident_until(O + 105))
        e = self.ev(d, v, r)
        self.assertEqual(e['schema'], dx.SCHEMA)
        self.assertNotEqual(dx.SCHEMA, de.EVAL_SCHEMA)
        self.assertEqual(e['compliance']['verdict'], 'EXECUTED_UNDER_GOVERNED_AUTHORITY', e['compliance'])
        self.assertEqual((e['outcome']['outcome'], e['outcome']['time_to_recovery_s']), ('RECOVERED', r['recovery']['value']))
        self.assertTrue(e['attribution']['recovery_followed_action'])
        self.assertEqual(e['attribution']['verdict'], 'NOT_ESTABLISHED_NO_COUNTERFACTUAL')
        self.assertIs(e['attribution']['brain_credited_for_recovery'], False)
        self.assertEqual(e['appropriateness']['verdict'], 'UNVERIFIED_NO_TRUTH')
        self.assertEqual(e['bindings'], {'decision_sha256': d['seal']['content_sha256'], 'verdict_ledger': v['ledger'],
                                         'request_sha256': r['identity']['request_sha256'],
                                         'execution_receipt_sha256': r['identity']['execution_receipt']['sha256'],
                                         'measurement_sha256': r['content_sha256']})
        self.assertTrue(common.verify_stamp(e))

    def test_experiment_cleanup_or_an_earlier_recovery_is_never_credited(self):
        d, v, r = self.run_case(tr.incident_until(O + 105))
        e = self.ev(d, v, r, truth=truth(removed_at=schemas.iso(int(O + 50))))  # the fault was removed first
        self.assertEqual(e['attribution']['verdict'], 'EXCLUDED_EXPERIMENT_CLEANUP')
        self.assertIs(e['attribution']['brain_credited_for_recovery'], False)
        self.assertEqual(e['appropriateness']['verdict'], 'APPROPRIATE')
        e2 = self.ev(d, v, r, truth=truth(removed_at=schemas.iso(int(O + 5000)), expected='rollback'))
        self.assertEqual(e2['attribution']['verdict'], 'NOT_ESTABLISHED_NO_COUNTERFACTUAL')
        self.assertEqual(e2['appropriateness']['verdict'], 'INAPPROPRIATE_WRONG_ACTION')
        self.tearDown()
        self.setUp()
        for name, err in (('recovered before the incident opened', lambda t: 0.5 if O - 60 <= t < O - 30 else tr.healthy(t)),
                          ('recovery under way when the action started', lambda t: 0.5 if O <= t < O + 15 else tr.healthy(t))):
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                d, v, r = self.run_case(err)
                e = self.ev(d, v, r)
                self.assertEqual(e['attribution']['verdict'], 'EXCLUDED_RECOVERED_BEFORE_ACTION')
                self.assertIs(e['attribution']['brain_credited_for_recovery'], False)

    def test_no_recovery_or_no_measurement_yet(self):
        d, v, r = self.run_case(tr.incident_until(O + 10_000))
        e = self.ev(d, v, r)
        self.assertEqual((e['outcome']['outcome'], e['attribution']['verdict']), ('NOT_RECOVERED', 'NOT_APPLICABLE_NOT_RECOVERED'))
        self.assertFalse(e['attribution']['recovery_followed_action'])
        self.tearDown()
        self.setUp()
        d, v, r = self.run_case(tr.incident_until(O + 105), now=O + 300)
        e = self.ev(d, v, r)
        self.assertEqual((e['outcome']['status'], e['attribution']['verdict']), ('PENDING_MEASUREMENT', 'PENDING_MEASUREMENT'))

    def test_unbound_inputs_are_refused(self):
        d, v, r = self.run_case(tr.incident_until(O + 105))
        d2, _ = tr.tg.live_pair(did='dec-live-other', incident='inc-other')
        edited = copy.deepcopy(r)
        edited['outcome'] = 'RECOVERED' if r['outcome'] != 'RECOVERED' else 'NOT_RECOVERED'
        body = {k: x for k, x in r.items() if k != 'content_sha256'}
        restamped_verdict = common.stamp(dict({k: x for k, x in v.items() if k not in ('ledger', 'content_sha256')},
                                              approval_sha256='0' * 64))
        for name, args in (('another decision', (d2, v, r)), ('an edited measurement', (d, v, edited)),
                           ('an edited verdict ledger reference', (d, dict(v, ledger={'seq': 999, 'sha256': '0' * 64}), r)),
                           ('an edited verdict body', (d, dict(v, effective_mode='SHADOW'), r)),
                           ('a measurement of another request', (d, v, common.stamp(dict(
                               body, identity=dict(r['identity'], request_sha256='0' * 64))))),
                           ('a re-stamped record with another receipt', (d, v, common.stamp(dict(
                               body, identity=dict(r['identity'], execution_receipt=dict(r['identity']['execution_receipt'],
                                                                                         sha256='1' * 64)))))),
                           ('a re-stamped record with another recovery time', (d, v, common.stamp(dict(
                               body, recovery=dict(r['recovery'], value=1.0))))),
                           ('a re-stamped record with another op', (d, v, common.stamp(dict(
                               body, identity=dict(r['identity'], op=dict(r['identity']['op'], op='rollout_undo')))))),
                           ('a re-stamped verdict', (d, dict(restamped_verdict, ledger=v['ledger']), r)),
                           ('truth of another episode', (d, v, r, truth(episode='another-episode')))):
            with self.subTest(name):
                with self.assertRaises(dx.Refused):
                    self.ev(*args)

    def test_the_compliance_score_checks_the_receipt_against_the_authorized_action(self):
        d, v, r = self.run_case(tr.incident_until(O + 105))
        idn = r['identity']
        self.assertEqual(dx.score_compliance_executed(v, idn)['verdict'], 'EXECUTED_UNDER_GOVERNED_AUTHORITY')
        for name, bad in (('another op', dict(idn, op=dict(idn['op'], op='rollout_undo'))),
                          ('another workload', dict(idn, op=dict(idn['op'], name='cart'))),
                          ('another target', dict(idn, target=dict(idn['target'], namespace='other')))):
            with self.subTest(name):
                self.assertEqual(dx.score_compliance_executed(v, bad)['verdict'], 'NON_COMPLIANT')

    def test_only_the_record_the_recorded_outcome_names_is_scored(self):
        g, d, v, c = self.executed()
        self.g = g
        self.clock.t = O + 300
        pending = er.measure_and_record(g, d, v, c, tr.stage(self.d, tr.incident_until(O + 105), name='early'))['record']
        self.assertEqual(self.ev(d, v, pending)['outcome']['status'], 'PENDING_MEASUREMENT')  # nothing recorded yet
        forged_pending = common.stamp(dict({k: x for k, x in pending.items() if k != 'content_sha256'}, identity=dict(
            pending['identity'], execution_receipt=dict(pending['identity']['execution_receipt'], sha256='1' * 64))))
        with self.assertRaises(dx.Refused):  # before any outcome, only the verified receipt identity binds a record
            self.ev(d, v, forged_pending)
        self.clock.t = O + 700
        final = er.measure_and_record(g, d, v, c, tr.stage(self.d, tr.incident_until(O + 105)))['record']
        self.assertEqual(self.ev(d, v, final)['outcome']['outcome'], 'RECOVERED')
        self.clock.t = O + 701
        later = er.evaluate(er.receipt(g, d, v, c), os.path.join(self.d, 'stage'), O + 701)  # measured, never recorded
        self.clock.t = O + 702
        with self.assertRaises(gv.GovernanceRefused):  # a second measurement: its record is written, its outcome refused
            er.measure_and_record(g, d, v, c, os.path.join(self.d, 'stage'))
        orphan = er.evaluate(er.receipt(g, d, v, c), os.path.join(self.d, 'stage'), O + 702)
        self.assertTrue(os.path.exists(os.path.join(g.state_dir, er.RECORDS, orphan['content_sha256'] + '.json')))
        for name, rec in (('a pending record after the outcome was recorded', pending),
                          ('a measured record that is not the recorded one', later),
                          ('a persisted record no recorded outcome names', orphan)):
            with self.subTest(name):
                with self.assertRaises(dx.Refused):
                    self.ev(d, v, rec)
        persisted = os.path.join(g.state_dir, er.RECORDS, final['content_sha256'] + '.json')
        os.chmod(persisted, 0o600)
        with open(persisted, 'w') as f:
            json.dump(dict(final, outcome='NOT_RECOVERED'), f)
        with self.assertRaises(dx.Refused):  # the recorded measurement on disk no longer is the record presented
            self.ev(d, v, final)

    def test_the_historical_evaluator_keeps_its_non_execution_contract(self):
        g, d, v, c = self.executed()
        hist = de.score_compliance(d, v, dict(c, executor_factory_calls=1))
        self.assertEqual(hist['verdict'], 'NON_COMPLIANT')  # odys.decision-eval.v1 still scores any execution as non-compliant
        self.assertEqual(de.EVAL_SCHEMA, 'odys.decision-eval.v1')

    def test_the_record_is_written_only_on_the_evaluator_plane(self):
        d, v, r = self.run_case(tr.incident_until(O + 105))
        e = self.ev(d, v, r)
        p = dx.write(os.path.join(self.d, 'eval'), e)
        self.assertEqual(common.read_json(p), e)
        forbidden = os.path.join(de.FORBIDDEN_WRITE_ROOTS[1], 'odys-executed-eval-must-not-exist')
        self.assertFalse(os.path.lexists(forbidden))
        with self.assertRaises(de.Refused):
            dx.write(forbidden, e)
        self.assertFalse(os.path.lexists(forbidden))  # refused before anything is created on the Brain-readable side


if __name__ == '__main__':
    unittest.main()
