"""Learning loop, offline: content-addressed learning episodes from governance, execution, measurement and executed-action
evaluation records (each joined record verified against the identity the governance ledger recorded), and a deterministic
SHADOW-only tally recommender with sample counts, provenance and an insufficient-evidence answer.
  python3 -I -B ops/factory/v2/tests/test_v2_learning.py
"""
import copy
import importlib.util
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, decision_eval as de, decision_eval_executed as dx, executed_recovery as er, governance as gv  # noqa: E402
from v2 import learning as ln  # noqa: E402


def _load(name):
    spec = importlib.util.spec_from_file_location('odys_test_v2_learning_' + name, os.path.join(HERE, name + '.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tr = _load('test_v2_executed_recovery')   # the governed execution, sealed stage and measurement fixtures (reused, not copied)
tg = tr.tg                                # the governance suite (mk, Base, LiveBase)


def tree(root):
    out = {}
    for d, _, fs in os.walk(root):
        for f in fs:
            with open(os.path.join(d, f), 'rb') as fh:
                out[os.path.relpath(os.path.join(d, f), root)] = fh.read()
    return out


class ShadowEpisodes(tg.Base):
    """Governed SHADOW decisions: every verdict is an episode; none executed (inaction), none measured."""

    def setUp(self):
        super().setUp()
        self.decisions = os.path.join(self.d, 'decisions')
        os.makedirs(self.decisions)
        g = self.gov()
        self.ds = [tg.mk(did='dec-0001', incident='inc-1'), tg.mk(kind='escalate', target='svc-002', did='dec-0002', incident='inc-2'),
                   tg.mk(outcome='NO_ACTION_NEEDED', did='dec-0003', incident='inc-3')]
        for i, d in enumerate(self.ds):
            g.govern(d)
            with open(os.path.join(self.decisions, 'd%d.json' % i), 'w') as f:
                json.dump(d, f)
        g.close()
        self.govs.remove(g)
        self.state = os.path.join(self.d, 'state')

    def export(self, name='episodes', **kw):
        return ln.export(self.state, kw.get('decisions', self.decisions), kw.get('evaluations'), os.path.join(self.d, name))

    def test_one_content_addressed_episode_per_governed_decision_in_ledger_order(self):
        m = self.export()
        self.assertEqual(m['schema'], ln.MANIFEST_SCHEMA)
        eps = ln.load_bundle(os.path.join(self.d, 'episodes'))
        self.assertEqual([e['decision']['decision_id'] for e in eps], ['dec-0001', 'dec-0002', 'dec-0003'])
        for e, sha in zip(eps, m['episodes']):
            self.assertEqual(e['content_sha256'], sha)
            self.assertTrue(common.verify_stamp(e))
            self.assertTrue(os.path.isfile(os.path.join(self.d, 'episodes', 'EP-%s.json' % sha)))
        self.assertEqual(eps[0]['decision']['brain_leading_mechanism'], 'BAD_DEPLOY')
        self.assertEqual(eps[0]['decision']['decision_sha256'], self.ds[0]['seal']['content_sha256'])

    def test_every_episode_without_an_execution_is_inaction_and_carries_no_outcome(self):
        self.export()
        for e in ln.load_bundle(os.path.join(self.d, 'episodes')):
            self.assertEqual(e['execution']['state'], 'NOT_EXECUTED')
            self.assertIsNone(e['evaluation'])
        no_action = ln.load_bundle(os.path.join(self.d, 'episodes'))[2]
        self.assertIsNone(no_action['action'])

    def test_the_same_inputs_give_the_same_bytes(self):
        a, b = self.export('a'), self.export('b')
        self.assertEqual(a, b)
        self.assertEqual(tree(os.path.join(self.d, 'a')), tree(os.path.join(self.d, 'b')))

    def test_a_decision_that_is_not_the_one_governance_judged_is_refused(self):
        d = copy.deepcopy(self.ds[0])
        d['explanation']['summary'] = 'edited after the verdict'
        d = gv.oc.seal({k: v for k, v in d.items() if k != 'seal'})
        with open(os.path.join(self.decisions, 'd0.json'), 'w') as f:
            json.dump(d, f)
        with self.assertRaisesRegex(ln.LearningRefused, 'no sealed decision'):
            self.export()
        self.assertFalse(os.path.exists(os.path.join(self.d, 'episodes')))

    def test_a_decision_whose_seal_does_not_verify_is_refused(self):
        d = copy.deepcopy(self.ds[1])
        d['explanation']['summary'] = 'edited, seal kept'
        with open(os.path.join(self.decisions, 'd1.json'), 'w') as f:
            json.dump(d, f)
        with self.assertRaisesRegex(ln.LearningRefused, 'does not verify'):
            self.export()

    def test_an_edited_ledger_is_refused(self):
        p = os.path.join(self.state, gv.LEDGER)
        with open(p) as f:
            lines = f.readlines()
        lines[0] = lines[0].replace('dec-0001', 'dec-9999')
        os.chmod(p, 0o600)
        with open(p, 'w') as f:
            f.writelines(lines)
        with self.assertRaises(ln.LearningRefused):
            self.export()

    def test_episodes_are_never_written_where_the_brain_reads_or_into_the_governance_state(self):
        for out in (os.path.join(de.FORBIDDEN_WRITE_ROOTS[1], 'learning-test'), os.path.join(self.state, 'episodes')):
            with self.subTest(out), self.assertRaises((ln.LearningRefused, de.Refused)):
                ln.export(self.state, self.decisions, None, out)
            self.assertFalse(os.path.exists(out))

    def test_an_existing_output_is_never_overwritten(self):
        self.export()
        with self.assertRaisesRegex(ln.LearningRefused, 'exists'):
            self.export()

    def test_a_shadow_connector_record_that_claims_an_execution_is_refused(self):
        led = gv.eng.AuditLog(os.path.join(self.state, gv.LEDGER))
        v = next(e for e in led.entries if e['kind'] == 'VERDICT')
        led.append('CONNECTOR', 0, decision_id=v['verdict']['decision_id'], verdict_ref={'seq': v['seq'], 'sha256': v['sha256']},
                   connector={'mode': 'SHADOW', 'executed': True})
        with self.assertRaisesRegex(ln.LearningRefused, 'outside a governed LIVE authority'):
            self.export()

    def test_an_evaluation_of_a_verdict_that_never_executed_is_refused(self):
        led = gv.eng.AuditLog(os.path.join(self.state, gv.LEDGER))
        v = next(e for e in led.entries if e['kind'] == 'VERDICT')
        evals = os.path.join(self.d, 'evaluator')
        dx.write(evals, common.stamp({'schema': dx.SCHEMA, 'outcome': {'status': 'MEASURED'},
                                      'bindings': {'decision_sha256': v['verdict']['decision_sha256'],
                                                   'verdict_ledger': {'seq': v['seq'], 'sha256': v['sha256']}}}))
        with self.assertRaisesRegex(ln.LearningRefused, 'not of the execution'):
            self.export(evaluations=evals)

    def test_an_episode_file_holding_another_episode_fails_the_bundle(self):
        self.export()
        out = os.path.join(self.d, 'episodes')
        a, b = ['EP-%s.json' % s for s in common.read_json(os.path.join(out, 'EPISODES.json'))['episodes'][:2]]
        for n in (a, b):
            os.chmod(os.path.join(out, n), 0o644)
        os.rename(os.path.join(out, a), os.path.join(out, 'swap'))
        os.rename(os.path.join(out, b), os.path.join(out, a))
        os.rename(os.path.join(out, 'swap'), os.path.join(out, b))
        with self.assertRaisesRegex(ln.LearningRefused, 'content address'):
            ln.load_bundle(out)

    def test_an_edited_episode_file_fails_the_bundle(self):
        m = self.export()
        p = os.path.join(self.d, 'episodes', 'EP-%s.json' % m['episodes'][0])
        rec = common.read_json(p)
        rec['decision']['brain_leading_mechanism'] = 'DB_LOCK_CONTENTION'
        os.chmod(p, 0o600)
        with open(p, 'w') as f:
            json.dump(rec, f)
        with self.assertRaises(ln.LearningRefused):
            ln.load_bundle(os.path.join(self.d, 'episodes'))


class ExecutedEpisodes(tg.LiveBase):
    """A governed LIVE execution, its measurement and its evaluator-plane evaluation joined into one episode."""
    executed = tr.ExecutedRecovery.executed

    def setUp(self):
        super().setUp()
        g, d, v, c = self.executed()
        self.clock.t = tr.O + 700
        rec = er.measure_and_record(g, d, v, c, tr.stage(self.d, tr.incident_until(tr.O + 105)))['record']
        self.eval_rec = dx.evaluate_executed(g, d, v, rec)
        self.evals = os.path.join(self.d, 'evaluator')
        dx.write(self.evals, self.eval_rec)
        self.decisions = os.path.join(self.d, 'decisions')
        os.makedirs(self.decisions)
        with open(os.path.join(self.decisions, 'live.json'), 'w') as f:
            json.dump(d, f)
        self.state, self.v, self.rec = g.state_dir, v, rec

    def test_the_execution_measurement_and_evaluation_are_joined_by_their_identities(self):
        ln.export(self.state, self.decisions, self.evals, os.path.join(self.d, 'episodes'))
        [e] = ln.load_bundle(os.path.join(self.d, 'episodes'))
        self.assertEqual(e['execution']['state'], 'EXECUTED')
        ev = e['evaluation']
        self.assertEqual((ev['eval_sha256'], ev['measurement_sha256']), (self.eval_rec['content_sha256'], self.rec['content_sha256']))
        self.assertEqual((ev['outcome'], ev['attribution']), ('RECOVERED', 'NOT_ESTABLISHED_NO_COUNTERFACTUAL'))
        self.assertIs(ev['brain_credited_for_recovery'], False)

    def test_an_evaluation_that_is_not_of_this_execution_is_refused(self):
        body = {k: x for k, x in self.eval_rec.items() if k != 'content_sha256'}
        forged = common.stamp(dict(body, bindings=dict(body['bindings'], measurement_sha256='0' * 64)))
        dx.write(self.evals, forged)
        with self.assertRaisesRegex(ln.LearningRefused, 'not of the execution'):
            ln.export(self.state, self.decisions, self.evals, os.path.join(self.d, 'episodes'))

    def forge(self, **bindings):
        body = {k: x for k, x in self.eval_rec.items() if k != 'content_sha256'}
        dx.write(self.evals, common.stamp(dict(body, bindings=dict(body['bindings'], **bindings))))

    def test_an_evaluation_of_another_execution_receipt_is_refused(self):
        self.forge(execution_receipt_sha256='0' * 64)
        with self.assertRaisesRegex(ln.LearningRefused, 'not of the execution'):
            ln.export(self.state, self.decisions, self.evals, os.path.join(self.d, 'episodes'))

    def test_an_evaluation_of_another_decision_is_refused(self):
        self.forge(decision_sha256='0' * 64)
        with self.assertRaisesRegex(ln.LearningRefused, 'not of the execution'):
            ln.export(self.state, self.decisions, self.evals, os.path.join(self.d, 'episodes'))

    def test_two_evaluations_of_one_execution_are_refused(self):
        body = {k: x for k, x in self.eval_rec.items() if k != 'content_sha256'}
        dx.write(self.evals, common.stamp(dict(body, statement=body.get('statement', '') + ' (again)')))
        with self.assertRaisesRegex(ln.LearningRefused, '2 evaluations'):
            ln.export(self.state, self.decisions, self.evals, os.path.join(self.d, 'episodes'))

    def test_an_evaluation_that_names_no_verdict_of_this_state_is_refused(self):
        self.forge(verdict_ledger={'seq': 999, 'sha256': '0' * 64})
        with self.assertRaisesRegex(ln.LearningRefused, 'name no verdict of this governance state'):
            ln.export(self.state, self.decisions, self.evals, os.path.join(self.d, 'episodes'))
        self.assertFalse(os.path.exists(os.path.join(self.d, 'episodes')))

    def test_without_its_evaluation_an_executed_episode_says_so(self):
        ln.export(self.state, self.decisions, None, os.path.join(self.d, 'episodes'))
        [e] = ln.load_bundle(os.path.join(self.d, 'episodes'))
        self.assertEqual(e['execution']['state'], 'EXECUTED')
        self.assertIsNone(e['evaluation'])


def ep(mech, action, outcome=None, attribution=None, n=0):
    """A synthetic episode in the export's shape, as far as the recommender reads it."""
    e = {'decision': {'brain_leading_mechanism': mech, 'decision_id': 'd-%s-%s-%d' % (mech, action, n)},
         'action': {'kind': action, 'target': 'deployment/x'} if action else None,
         'execution': {'state': 'EXECUTED' if outcome else 'NOT_EXECUTED'},
         'evaluation': {'outcome_status': 'MEASURED', 'outcome': outcome, 'attribution': attribution} if outcome else None}
    return common.stamp(e)


class Recommender(unittest.TestCase):
    def recovered(self, mech, action, k, start=0, attribution='NOT_ESTABLISHED_NO_COUNTERFACTUAL'):
        return [ep(mech, action, 'RECOVERED', attribution, start + i) for i in range(k)]

    def failed(self, mech, action, k, start=100):
        return [ep(mech, action, 'NOT_RECOVERED', 'NOT_APPLICABLE_NOT_RECOVERED', start + i) for i in range(k)]

    def cls(self, rec, mech):
        return next(c for c in rec['classes'] if c['incident_class'] == mech)

    def test_below_the_minimum_sample_there_is_no_suggestion(self):
        rec = ln.recommend(self.recovered('BAD_DEPLOY', 'rollback', 4), 'b' * 64, min_samples=5)
        c = self.cls(rec, 'BAD_DEPLOY')
        self.assertEqual((c['recommendation']['status'], c['recommendation']['action']), ('INSUFFICIENT_EVIDENCE', None))
        self.assertEqual(c['actions'][0]['n_measured'], 4)

    def test_a_suggestion_is_shadow_only_with_counts_and_provenance(self):
        eps = self.recovered('BAD_DEPLOY', 'rollback', 5) + self.recovered('BAD_DEPLOY', 'restart', 2) + \
            self.failed('BAD_DEPLOY', 'restart', 4)
        rec = ln.recommend(eps, 'b' * 64, min_samples=5)
        self.assertEqual((rec['schema'], rec['mode']), (ln.RECOMMENDATION_SCHEMA, 'SHADOW'))
        self.assertIsNone(rec['live_authority'])
        self.assertIn('never adopted automatically', rec['adoption'])
        self.assertIn('not', rec['statement'])
        self.assertEqual(rec['source'], {'bundle_sha256': 'b' * 64, 'episodes': 11})
        c = self.cls(rec, 'BAD_DEPLOY')
        self.assertEqual((c['recommendation']['status'], c['recommendation']['action']), ('SHADOW_SUGGESTION', 'rollback'))
        by = {a['action']: a for a in c['actions']}
        self.assertEqual((by['restart']['n_measured'], by['restart']['outcomes']['RECOVERED'],
                          by['restart']['outcomes']['NOT_RECOVERED']), (6, 2, 4))
        self.assertEqual(by['rollback']['episodes'], sorted(e['content_sha256'] for e in eps[:5]))
        self.assertTrue(common.verify_stamp(rec))

    def test_recoveries_that_cannot_be_attributed_are_not_favourable(self):
        eps = self.recovered('BAD_DEPLOY', 'restart', 5, attribution='EXCLUDED_RECOVERED_BEFORE_ACTION') + \
            self.recovered('BAD_DEPLOY', 'rollback', 5, start=50, attribution='EXCLUDED_EXPERIMENT_CLEANUP')
        c = self.cls(ln.recommend(eps, 'b' * 64, min_samples=5), 'BAD_DEPLOY')
        self.assertEqual((c['recommendation']['status'], c['recommendation']['action']), ('NO_SUGGESTION', None))
        self.assertEqual({a['action']: a['followed_by_recovery'] for a in c['actions']}, {'restart': 0, 'rollback': 0})

    def test_inaction_and_unmeasured_episodes_are_counted_but_never_scored(self):
        eps = [ep('BAD_DEPLOY', 'restart', n=i) for i in range(3)] + [ep('BAD_DEPLOY', None, n=9)]
        c = self.cls(ln.recommend(eps, 'b' * 64, min_samples=1), 'BAD_DEPLOY')
        self.assertEqual((c['n_episodes'], c['n_not_executed']), (4, 4))
        self.assertEqual(c['recommendation']['status'], 'INSUFFICIENT_EVIDENCE')

    def test_the_answer_does_not_depend_on_input_order_and_ties_break_by_name(self):
        eps = self.recovered('X', 'scale', 5) + self.recovered('X', 'restart', 5, start=10)
        a = ln.recommend(eps, 'b' * 64, min_samples=5)
        b = ln.recommend(list(reversed(eps)), 'b' * 64, min_samples=5)
        self.assertEqual(a, b)
        self.assertEqual(self.cls(a, 'X')['recommendation']['action'], 'restart')

    def test_an_outcome_on_an_episode_that_was_not_executed_is_never_scored(self):
        eps = []
        for i in range(5):
            e = {k: x for k, x in ep('X', 'restart', 'RECOVERED', 'NOT_ESTABLISHED_NO_COUNTERFACTUAL', i).items() if k != 'content_sha256'}
            e['execution'] = {'state': 'NOT_EXECUTED'}
            eps.append(common.stamp(e))
        [a] = self.cls(ln.recommend(eps, 'b' * 64), 'X')['actions']
        self.assertEqual((a['n_measured'], a['followed_by_recovery']), (0, 0))

    def test_an_episode_that_is_not_intact_is_refused(self):
        e = ep('X', 'restart', 'RECOVERED', 'NOT_ESTABLISHED_NO_COUNTERFACTUAL')
        e['decision']['brain_leading_mechanism'] = 'Y'
        with self.assertRaises(ln.LearningRefused):
            ln.recommend([e], 'b' * 64)


class Commands(ShadowEpisodes):
    def test_export_then_recommend_from_the_bundle(self):
        out = os.path.join(self.d, 'episodes')
        self.assertEqual(ln.main(['export', '--state', self.state, '--decisions', self.decisions, '--out', out]), 0)
        rec_path = os.path.join(self.d, 'RECOMMENDATION.json')
        self.assertEqual(ln.main(['recommend', '--episodes', out, '--out', rec_path]), 0)
        rec = common.read_json(rec_path)
        self.assertEqual(rec['source']['bundle_sha256'], common.read_json(os.path.join(out, 'EPISODES.json'))['content_sha256'])
        self.assertTrue(all(c['recommendation']['status'] == 'INSUFFICIENT_EVIDENCE' for c in rec['classes']))
        self.assertEqual(ln.main(['recommend', '--episodes', out, '--out', rec_path]), 3, 'written once')
        shutil.rmtree(os.path.join(self.d, 'episodes'))


if __name__ == '__main__':
    unittest.main()
