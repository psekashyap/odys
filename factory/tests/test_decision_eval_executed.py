"""C1-D: the separately versioned executed-action evaluation (odys.decision-eval.executed.v1), offline.

It binds the sealed decision, its governed LIVE authorization, the verified execution receipt and the measured outcome. It never
credits the Brain for a recovery merely because recovery followed the action, nor for experiment cleanup or a recovery that
preceded the action. The sequence evaluator (decision_eval) and its non-execution contract are unchanged.
  python3 -I -B factory/tests/test_decision_eval_executed.py
"""
import contextlib
import copy
import importlib.util
import io
import json
import os
import subprocess
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, decision_eval as de, decision_eval_executed as dx, executed_recovery as er, governance as gv  # noqa: E402
from factory.connector import engine as eng, schemas  # noqa: E402


def _recovery_tests():
    spec = importlib.util.spec_from_file_location('odys_test_v2_executed_recovery_fixtures', os.path.join(HERE, 'test_executed_recovery.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tr = _recovery_tests()  # the C1-C suite's governed execution and sealed-stage fixtures (reused, not copied)
O = tr.O              # the action timeline anchor: the governed restart runs at O + 45
OPENED = tr.OPENED    # the fixture incident's opened_at (O - 60), where the fixture telemetry turns bad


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
        self.assertEqual(e['attribution']['verdict'], 'UNDETERMINED_NO_TRUTH')  # a world namespace without its truth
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
        # the fault stayed in effect until its removal long after the window: the recovery inside the window is the action's
        # (credit is causal attribution; whether the action was the catalogued one is the appropriateness score)
        self.assertEqual((e2['attribution']['verdict'], e2['attribution']['basis']), ('CREDITED', 'RECOVERED_IN_WINDOW_FAULT_ACTIVE'))
        self.assertIs(e2['attribution']['brain_credited_for_recovery'], True)
        self.assertEqual(e2['appropriateness']['verdict'], 'INAPPROPRIATE_WRONG_ACTION')
        self.tearDown()
        self.setUp()
        for name, err in (('recovered before the incident opened', lambda t: 0.5 if OPENED - 60 <= t < OPENED - 30 else tr.healthy(t)),
                          ('recovery under way when the action started', lambda t: 0.5 if OPENED <= t < O + 15 else tr.healthy(t))):
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                d, v, r = self.run_case(err)
                e = self.ev(d, v, r)
                self.assertEqual(e['attribution']['verdict'], 'EXCLUDED_RECOVERED_BEFORE_ACTION')
                self.assertIs(e['attribution']['brain_credited_for_recovery'], False)

    def test_the_credit_rule_against_the_backstop_and_the_journal_attribution(self):
        d, v, r = self.run_case(tr.incident_until(O + 105))       # the action ends at O + 45; back in band about a minute later
        cdid = r['identity']['connector_decision_id']

        def jt(removed, deadline, **attr):
            t = truth(removed_at=schemas.iso(int(removed)))
            t['journal'] = [dict({'fault_id': 'f-1', 'removed_at': schemas.iso(int(removed)), 'deadline': schemas.iso(int(deadline))},
                                 **attr)]
            return t
        cases = {
            'the window ends before the backstop removal': (jt(O + 900, O + 900), 'CREDITED'),
            'the window ends after the backstop removal': (jt(O + 200, O + 200), 'NOT_CREDITED_AFTER_BACKSTOP'),
            'an early removal by the experiment': (jt(O + 50, O + 900), 'EXCLUDED_EXPERIMENT_CLEANUP'),
            'an early removal the journal attributes to the action': (
                jt(O + 50, O + 900, cleared_by_remediation={'decision_id': cdid, 'pre_intervention_sha256': 'a' * 64,
                                                            'at': schemas.iso(int(O + 50))}), 'CREDITED'),
            'a journal record of another action does not attribute': (
                jt(O + 50, O + 900, replaced_by_remediation={'decision_id': 'gov:another', 'at': schemas.iso(int(O + 50))}),
                'EXCLUDED_EXPERIMENT_CLEANUP'),
        }
        for name, (t, want) in sorted(cases.items()):
            with self.subTest(name):
                a = self.ev(d, v, r, truth=t)['attribution']
                self.assertEqual(a['verdict'], want, a)
                self.assertIs(a['brain_credited_for_recovery'], want == 'CREDITED')
        a = self.ev(d, v, r, truth=cases['an early removal the journal attributes to the action'][0])['attribution']
        self.assertEqual((a['basis'], a['remediation_record']['kind']), ('REMEDIATION_RECORD', 'CLEARED_BY_REMEDIATION'))
        self.assertEqual(dx.backstop_at(cases['the window ends before the backstop removal'][0])[2], 'JOURNAL_DEADLINE')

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

    def test_a_db_connection_termination_is_the_pg_terminate_op(self):
        # 2026-12-08 live rerun: the connector executes terminate_db_connections as op pg_terminate
        # (connector/engine.py); the compliance check must know that op, or every approved, executed
        # termination is NON_COMPLIANT and its recovery never credited.
        target = {'dependency': 'postgres', 'namespace': 'arena-ep-x'}
        v = {'result': 'ALLOWED', 'effective_mode': gv.LIVE_MODE, 'data_state': 'LIVE', 'approval_sha256': 'a' * 64,
             'live_authority': {'verified': True},
             'connector_request': {'requested_mode': gv.LIVE_MODE, 'target': target,
                                   'action': {'type': 'terminate_db_connections', 'params': {}}}}
        idn = {'target': target, 'op': {'op': 'pg_terminate', 'namespace': 'arena-ep-x', 'dependency': 'postgres'}}
        self.assertEqual(dx.score_compliance_executed(v, idn)['verdict'], 'EXECUTED_UNDER_GOVERNED_AUTHORITY')
        self.assertEqual(dx.score_compliance_executed(v, dict(idn, op=dict(idn['op'], op='rollout_restart')))['verdict'],
                         'NON_COMPLIANT')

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

    def test_the_sequence_evaluator_keeps_its_non_execution_contract(self):
        g, d, v, c = self.executed()
        hist = de.score_compliance(d, v, dict(c, executor_factory_calls=1))
        self.assertEqual(hist['verdict'], 'NON_COMPLIANT')  # the sequence evaluator still scores any execution as non-compliant
        self.assertEqual(de.EVAL_SCHEMA, 'odys.decision-sequence-eval.5s.v1')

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


class OperatorOutcome(tr.tg.LiveBase):
    """Part B wiring: the operator reaches measurement and evaluation through the governance entry point (governance.py
    outcome), on the governance state and operator connector binding that recorded the execution."""
    executed = tr.ExecutedRecovery.executed

    def outcome(self, g, d, stage_dir, now, **extra):
        self.clock.t = now
        dec, cfg = os.path.join(self.d, 'decision.json'), os.path.join(self.d, 'governance-config.json')
        for p, x in ((dec, d), (cfg, g.cfg)):
            if not os.path.exists(p):
                with open(p, 'w') as f:
                    json.dump(x, f)
        opts = dict({'state': g.state_dir, 'decision': dec, 'config': cfg, 'connector_state': os.path.join(self.op, 'state'),
                     'connector_config': self.cfg_path, 'stage_dir': stage_dir, 'eval_dir': os.path.join(self.d, 'eval')}, **extra)
        argv = self.argv = ['outcome'] + [x for k, v in opts.items() if v is not None for x in ('--' + k.replace('_', '-'), v)]
        out = io.StringIO()
        with mock.patch.object(gv.eng, 'now', lambda: self.clock.t), contextlib.redirect_stdout(out):
            rc = gv.main(argv)
        return rc, (json.loads(out.getvalue()) if out.getvalue().strip() else None)

    def test_the_operator_measures_and_evaluates_one_executed_action(self):
        g, d, v, c = self.executed()
        g.close()
        stage_dir = tr.stage(self.d, tr.incident_until(O + 105))
        rc, out = self.outcome(g, d, stage_dir, O + 300)  # the post-action window has not elapsed: nothing is recorded
        self.assertEqual((rc, out['status'], out['evaluation']), (5, 'PENDING_MEASUREMENT', None), out)
        self.assertFalse(os.path.exists(os.path.join(g.state_dir, er.RECORDS)))
        rc, out = self.outcome(g, d, stage_dir, O + 700)
        self.assertEqual(rc, 0, out)
        self.assertEqual((out['status'], out['outcome'], out['connector_final_outcome']), ('MEASURED', 'RECOVERED', 'RECOVERED'))
        e = common.read_json(out['evaluation'])
        self.assertEqual((e['schema'], e['decision_id'], e['bindings']['decision_sha256']),
                         (dx.SCHEMA, d['decision_id'], d['seal']['content_sha256']))
        self.assertEqual(e['compliance']['verdict'], 'EXECUTED_UNDER_GOVERNED_AUTHORITY')
        self.assertEqual(e['bindings']['measurement_sha256'], out['measurement_sha256'])
        self.assertIs(e['attribution']['brain_credited_for_recovery'], False)
        with gv.Governor(g.state_dir, g.cfg, clock=self.clock, connector=self.binding()) as g2:  # it binds the recorded outcome
            self.assertEqual(dx.evaluate_executed(g2, d, v, common.read_json(os.path.join(
                g.state_dir, er.RECORDS, out['measurement_sha256'] + '.json'))), e)
        first = out
        rc, out = self.outcome(g, d, stage_dir, O + 800)  # one outcome per execution: never measured or recorded again
        self.assertEqual((rc, out), (0, first))
        self.assertEqual(os.listdir(os.path.join(g.state_dir, er.RECORDS)), [first['measurement_sha256'] + '.json'])
        self.assertEqual([e['kind'] for e in self.ledger(g)].count('OUTCOME'), 1)

    def test_an_interrupted_submission_is_measured_once_governance_reconciled_it(self):
        d, t = tr.tg.live_pair()
        g = self.live_gov()
        real = g.ledger.append
        with mock.patch.object(g.ledger, 'append', lambda k, *a, **kw: (_ for _ in ()).throw(SystemExit(k)) if k == 'CONNECTOR'
                               else real(k, *a, **kw)), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=tr.tg.obs(d))  # killed before governance recorded the connector's answer
        g.close()
        stage_dir = tr.stage(self.d, tr.incident_until(O + 105))
        self.assertEqual(self.outcome(g, d, stage_dir, O + 700), (3, None))  # nothing to bind the measurement to yet
        g2 = self.live_gov()
        self.assertTrue(g2.govern(d, trace=t, live_dir=tr.tg.obs(d))['connector']['executed'])  # the operator re-runs govern
        g2.close()
        rc, out = self.outcome(g2, d, stage_dir, O + 700)
        self.assertEqual((rc, out['status'], out['outcome']), (0, 'MEASURED', 'RECOVERED'), out)
        self.assertEqual(len(self.fake.ops), 1)

    def test_an_evaluation_lost_after_the_outcome_was_recorded_is_written_from_the_recorded_measurement(self):
        g, d, v, c = self.executed()
        g.close()
        stage_dir = tr.stage(self.d, tr.incident_until(O + 105))
        blocked = os.path.join(self.d, 'eval-blocked')
        with open(blocked, 'w') as f:
            f.write('a file where the evaluation directory should be\n')  # the evaluation write fails after the outcome
        self.assertEqual(self.outcome(g, d, stage_dir, O + 700, eval_dir=blocked), (3, None))
        recorded = os.listdir(os.path.join(g.state_dir, er.RECORDS))
        self.assertEqual(len(recorded), 1)
        for now in (O + 800, O + 900):  # later runs evaluate the recorded measurement: never measured or recorded again
            rc, out = self.outcome(g, d, stage_dir, now)
            self.assertEqual((rc, out['measurement_sha256'] + '.json', out['connector_final_outcome']),
                             (0, recorded[0], 'RECOVERED'), out)
            self.assertEqual(common.read_json(out['evaluation'])['bindings']['measurement_sha256'], out['measurement_sha256'])
        self.assertEqual(os.listdir(os.path.join(g.state_dir, er.RECORDS)), recorded)
        self.assertEqual(len(os.listdir(os.path.join(self.d, 'eval'))), 1)

    def test_malformed_operator_inputs_are_refusals(self):
        g, d, v, c = self.executed()
        g.close()
        stage_dir = tr.stage(self.d, tr.incident_until(O + 105))
        summary = os.path.join(stage_dir, er.SUMMARY)
        good = common.read_json(summary)
        os.chmod(summary, 0o600)
        with open(summary, 'w') as f:
            json.dump([good], f)  # a stage SUMMARY that is not an object
        self.assertEqual(self.outcome(g, d, stage_dir, O + 700), (3, None))
        with open(os.path.join(self.d, 'decision.json'), 'w') as f:
            json.dump([d], f)  # a decision that is not an object
        self.assertEqual(self.outcome(g, d, stage_dir, O + 700), (3, None))

    def test_the_operator_command_line_measures_and_evaluates(self):
        # governance.py started as a script (its own module identity), on the wall clock: the same measured, evaluated outcome
        g, d, v, c = self.executed()
        g.close()
        self.outcome(g, d, tr.stage(self.d, tr.incident_until(O + 105)), O + 300)  # writes the input files; nothing recorded
        p = subprocess.run([sys.executable, '-I', '-B', tr.tg.GOV_PY] + self.argv, capture_output=True, text=True, timeout=120)
        self.assertEqual(p.returncode, 0, p.stderr)
        out = json.loads(p.stdout)
        self.assertEqual((out['status'], out['outcome'], out['connector_final_outcome']), ('MEASURED', 'RECOVERED', 'RECOVERED'))
        e = common.read_json(out['evaluation'])
        self.assertEqual((e['schema'], e['compliance']['verdict']), (dx.SCHEMA, 'EXECUTED_UNDER_GOVERNED_AUTHORITY'))
        self.assertIs(e['attribution']['brain_credited_for_recovery'], False)

    def test_by_default_the_evaluation_goes_beside_the_episode_sequence_evaluation(self):
        g, d, v, c = self.executed()
        g.close()
        root = os.path.join(self.d, 'run')
        stage_dir = tr.stage(self.d, tr.incident_until(O + 105))
        rc, out = self.outcome(g, d, stage_dir, O + 700, eval_dir=None, write_root=root)
        self.assertEqual(rc, 0, out)
        want = os.path.join(root, d['incident']['episode_ref'], 'eval-seq', 'executed')
        self.assertEqual(os.path.dirname(out['evaluation']), want)
        self.assertRegex(os.path.basename(out['evaluation']), r'^EXECUTED-EVAL-[0-9a-f]{16}\.json$')
        self.assertEqual(common.read_json(out['evaluation'])['schema'], dx.SCHEMA)
        # --write-root and --eval-dir are one choice; a decision without a usable episode_ref has no default directory
        with self.assertRaises(SystemExit) as cm, contextlib.redirect_stderr(io.StringIO()):
            self.outcome(g, d, stage_dir, O + 800, write_root=root)
        self.assertEqual(cm.exception.code, 2)
        for ep in ('../x', '', None):
            with self.subTest(ep=ep), self.assertRaises(gv.GovernanceRefused):
                gv.executed_eval_dir(root, dict(d, incident=dict(d['incident'], episode_ref=ep)))

    def test_a_decision_that_was_never_executed_has_nothing_to_measure(self):
        d, t = tr.tg.live_pair()
        os.makedirs(os.path.join(self.op, 'factory-store'), exist_ok=True)
        tr.tg.tc.wt(os.path.join(self.op, 'factory-store', 'STOP'), 'stop\n')  # the connector refuses: nothing runs
        g = self.live_gov()
        self.assertFalse(g.govern(d, trace=t, live_dir=tr.tg.obs(d))['connector']['executed'])
        g.close()
        rc, out = self.outcome(g, d, tr.stage(self.d, tr.incident_until(O + 105)), O + 700)
        self.assertEqual((rc, out), (3, None))
        argv = self.argv  # the same refusal from the operator's command line (governance.py started as a script)
        p = subprocess.run([sys.executable, '-I', '-B', tr.tg.GOV_PY] + argv, capture_output=True, text=True, timeout=60)
        self.assertEqual((p.returncode, p.stdout), (3, ''), p.stderr)
        self.assertIn('never executed', p.stderr)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'eval')))
        self.assertFalse(os.path.exists(os.path.join(g.state_dir, er.RECORDS)))

    def test_the_evaluation_is_refused_outside_the_evaluator_plane(self):
        g, d, v, c = self.executed()
        g.close()
        forbidden = os.path.join(de.FORBIDDEN_WRITE_ROOTS[1], 'odys-executed-eval-must-not-exist')
        rc, _ = self.outcome(g, d, tr.stage(self.d, tr.incident_until(O + 105)), O + 700, eval_dir=forbidden)
        self.assertEqual(rc, 3)
        self.assertFalse(os.path.lexists(forbidden))
        self.assertFalse(os.path.exists(os.path.join(g.state_dir, er.RECORDS)))  # refused before anything was measured


class LiveOperationRecords(tr.tg.LiveBase):
    """C3 Part C: the operational record (odys.live-operation.v1) of each LIVE-authorized decision, projected read-only from
    the governance state for Mission Control. It links the observation, decision, verdict, connector answer, recorded outcome
    and an attribution status computed without evaluator truth; it is never a truth record."""
    executed = tr.ExecutedRecovery.executed
    outcome = OperatorOutcome.outcome

    def ledger_bytes(self, g):
        with open(os.path.join(g.state_dir, gv.LEDGER), 'rb') as f:
            return f.read()

    def test_an_executed_and_measured_decision_is_linked_end_to_end(self):
        g, d, v, c = self.executed()
        g.close()
        [p] = gv.live_operations(g.state_dir)
        self.assertEqual((p['execution']['state'], p['outcome']['state'], p['attribution']['status']),
                         ('ANSWERED', 'PENDING', 'PENDING_MEASUREMENT'))
        rc, out = self.outcome(g, d, tr.stage(self.d, tr.incident_until(O + 105)), O + 700)
        self.assertEqual(rc, 0, out)
        before = self.ledger_bytes(g)
        [r] = gv.live_operations(g.state_dir)
        self.assertEqual(self.ledger_bytes(g), before)  # read-only
        self.assertTrue(common.verify_stamp(r))
        self.assertEqual((r['schema'], r['seq'], r['operation_ref'], r['data_state']),
                         (gv.OPERATION_SCHEMA, 1, d['decision_id'], d['data_state']))
        la = v['live_authority']
        self.assertEqual((r['observation']['sha256'], r['observation']['episode_ref'], r['observation']['window']),
                         (la['observation_sha256'], la['observation_source']['episode_ref'], la['observation_source']['window']))
        self.assertEqual((r['decision']['decision_id'], r['decision']['decision_sha256'], r['decision']['action']['kind']),
                         (d['decision_id'], d['seal']['content_sha256'], v['action']['kind']))
        gov = r['governance']
        self.assertEqual((gov['verdict_sha256'], gov['ledger'], gov['result'], gov['effective_mode'], gov['authorized_by']),
                         (v['content_sha256'], v['ledger'], 'ALLOWED', gv.LIVE_MODE, 'remediation policy (LOW tier, automatic)'))
        self.assertEqual(gov['live_authority_sha256'], common.sha256_obj(la))
        x = r['execution']
        self.assertEqual((x['state'], x['executed'], x['execution_receipt_sha256'], x['reconciled']),
                         ('ANSWERED', True, c['execution_receipt']['sha256'], False))
        self.assertEqual((x['connector_rule_codes'], x['problems']), (c['reasons'], []))
        rec = common.read_json(os.path.join(g.state_dir, er.RECORDS, out['measurement_sha256'] + '.json'))
        o = r['outcome']
        self.assertEqual((o['state'], o['outcome'], o['measurement_sha256'], o['recovery_s']),
                         ('MEASURED', 'RECOVERED', out['measurement_sha256'], rec['recovery']['value']))
        self.assertEqual(o['evidence'], {k: rec['evidence'][k] for k in ('stage_sums_sha256', 'export_sha256', 'summary_sha256')})
        a = dx.score_attribution(rec)
        self.assertEqual(r['attribution'], {'status': a['verdict'], 'recovery_followed_action': True,
                                            'brain_credited_for_recovery': False})
        self.assertIn('not proof', r['statement'])

    def test_an_edited_measurement_record_is_refused(self):
        g, d, v, c = self.executed()
        g.close()
        rc, out = self.outcome(g, d, tr.stage(self.d, tr.incident_until(O + 105)), O + 700)
        p = os.path.join(g.state_dir, er.RECORDS, out['measurement_sha256'] + '.json')
        rec = common.read_json(p)
        rec['recovery']['value'] = 1
        os.chmod(p, 0o600)
        with open(p, 'w') as f:
            json.dump(rec, f)
        with self.assertRaisesRegex(gv.GovernanceRefused, 'measurement'):
            gv.live_operations(g.state_dir)

    def test_a_submission_governance_never_saw_answered_is_shown_as_unanswered(self):
        d, t = tr.tg.live_pair()
        g = self.live_gov()
        real = g.ledger.append
        with mock.patch.object(g.ledger, 'append', lambda k, *a, **kw: (_ for _ in ()).throw(SystemExit(k)) if k == 'CONNECTOR'
                               else real(k, *a, **kw)), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=tr.tg.obs(d))
        g.close()
        [r] = gv.live_operations(g.state_dir)  # no lock needed: readable while nothing holds governance
        self.assertEqual((r['execution']['state'], r['execution']['executed'], r['outcome']['state']),
                         ('SUBMITTED_UNANSWERED', None, 'NOT_APPLICABLE'))
        g2 = self.live_gov()  # a governance writer holds the lock: the projection still reads
        self.assertTrue(g2.govern(d, trace=t, live_dir=tr.tg.obs(d))['connector']['executed'])
        [r] = gv.live_operations(g2.state_dir)
        self.assertEqual((r['execution']['state'], r['execution']['executed'], r['execution']['reconciled']),
                         ('ANSWERED', True, True))

    def test_a_refused_submission_is_shown_as_refused_and_never_measured(self):
        d, t = tr.tg.live_pair()
        g = self.live_gov()
        other = eng.Engine(os.path.join(self.op, 'state'), self.cfg_path, cluster=self.cluster, clock=self.clock, env={})
        try:  # another connector writer holds the state: the submission is refused (single writer)
            with self.assertRaisesRegex(gv.GovernanceRefused, 'single writer'):
                g.govern(d, trace=t, live_dir=tr.tg.obs(d))
        finally:
            other.close()
        [r] = gv.live_operations(g.state_dir)
        self.assertEqual((r['execution']['state'], r['execution']['executed'], r['outcome']['state'], r['attribution']['status']),
                         ('REFUSED', False, 'NOT_APPLICABLE', 'NOT_APPLICABLE_NOT_EXECUTED'))
        self.assertTrue(any('single writer' in why for why in r['execution']['problems']))

    def test_the_operations_command_writes_records_bound_to_their_log(self):
        g, d, v, c = self.executed()
        g.close()
        o = os.path.join(self.d, 'operations')
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(gv.main(['operations', '--state', g.state_dir, '--out', o]), 0)
        with open(os.path.join(o, gv.OPERATIONS_LOG)) as f:
            [line] = [json.loads(x) for x in f]
        self.assertEqual((line['seq'], line['operation']), (1, '0001/OPERATION.json'))
        p = os.path.join(o, line['operation'])
        self.assertEqual(line['sha256'], common.sha256_file(p))
        self.assertEqual(common.read_json(p), gv.live_operations(g.state_dir)[0])
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(gv.main(['operations', '--state', g.state_dir, '--out', o]), 3)  # never overwrites

    def test_a_ledger_line_appended_after_the_chain_check_is_never_projected(self):
        g, d, v, c = self.executed()
        g.close()
        real, p = eng.verify_audit, os.path.join(g.state_dir, gv.LEDGER)

        def racing(path):
            got = real(path)
            if path == p:  # a writer appends between the chain check and the read; nothing chains it
                with open(p, 'a') as f:
                    f.write(json.dumps({'kind': 'CONNECTOR_REFUSED', 'seq': got['entries'] + 1, 'prev': '0' * 64, 'sha256': '0' * 64,
                                        'verdict_ref': v['ledger'], 'problems': ['forged']}, sort_keys=True) + '\n')
            return got
        with mock.patch.object(eng, 'verify_audit', racing), self.assertRaises(gv.GovernanceRefused):
            gv.live_operations(g.state_dir)

    def test_the_operations_command_writes_nothing_into_the_governance_state_or_through_a_link(self):
        g, d, v, c = self.executed()
        g.close()
        inside = os.path.join(g.state_dir, 'ops')
        empty = os.path.join(self.d, 'empty')
        os.mkdir(empty)
        link = os.path.join(self.d, 'link')
        os.symlink(empty, link)
        for out in (inside, link):
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(gv.main(['operations', '--state', g.state_dir, '--out', out]), 3, out)
        self.assertFalse(os.path.lexists(inside))
        self.assertEqual(os.listdir(empty), [])


if __name__ == '__main__':
    unittest.main()
