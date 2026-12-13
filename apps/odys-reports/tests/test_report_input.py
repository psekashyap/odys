"""The Brain-safe input of an incident report: which files are read, how they are verified, and the bundle handed to the
template and the LLM (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_report_input.py
"""
import json
import os
import shutil
import sys
import tempfile
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(TESTS))
sys.path.insert(0, TESTS)
import fixture  # noqa: E402
import report_input as ri  # noqa: E402


class Inputs(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.out = fixture.build(os.path.join(self.d, 'campaign-x'))

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_each_decision_is_read_with_its_sequence_and_verdict(self):
        items = ri.load_episode(self.out, fixture.EP)
        self.assertEqual([i['index'] for i in items], [0, 1, 2])
        for i in items:
            self.assertEqual(i['problems'], [])
            files = [x['file'] for x in i['inputs']]
            self.assertEqual(files, ['run/%s/brain/sequence.json' % fixture.EP, 'run/%s/brain/d%03d/decision.json' % (fixture.EP, i['index']),
                                     'run/%s/governance-seq/d%03d/VERDICT.json' % (fixture.EP, i['index'])])
            self.assertEqual([x['schema'] for x in i['inputs']], ['odys.decision.sequence.v1', 'odys.decision.v2', 'odys.governance.verdict.v1'])
            for f in files:
                self.assertTrue(ri.brain_safe(f), f)

    def test_only_brain_safe_paths_are_admitted(self):
        for rel in ('run/%s/SCORECARD.json' % fixture.EP, 'run/CAMPAIGN-SCORECARD.json', 'run/%s/eval/EVALUATION.json' % fixture.EP,
                    'evidence/evaluator/SCENARIOS.json', 'run/%s/APPENDED.json' % fixture.EP, 'run/%s/brain/../SCORECARD.json' % fixture.EP,
                    '/etc/passwd', 'run/%s/brain/d000/trace.json' % fixture.EP):
            self.assertFalse(ri.brain_safe(rel), rel)
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/SCORECARD.json' % fixture.EP)

    def test_a_tampered_decision_is_refused(self):
        p = os.path.join(self.out, 'run', fixture.EP, 'brain', 'd001', 'decision.json')
        with open(p) as f:
            d = json.load(f)
        d['explanation']['summary'] = 'edited'
        with open(p, 'w') as f:
            json.dump(d, f)
        items = ri.load_episode(self.out, fixture.EP)
        self.assertTrue(any('seal' in x for x in items[1]['problems']), items[1]['problems'])

    def test_a_verdict_of_another_decision_is_not_used(self):
        a = os.path.join(self.out, 'run', fixture.EP, 'governance-seq')
        shutil.copy(os.path.join(a, 'd000', 'VERDICT.json'), os.path.join(a, 'd001', 'VERDICT.json'))
        item = ri.load_episode(self.out, fixture.EP)[1]
        self.assertIsNone(item['verdict'])
        self.assertTrue(any('verdict' in n for n in item['notes']), item['notes'])
        self.assertEqual(item['problems'], [])

    # -- symlinked directories: the walk opens every component with O_NOFOLLOW, so none can lead into evaluator output --
    def _canary_tree(self, root):
        truth = {'schema': 'odys.decision.sequence.v1', 'decisions': [], 'note': fixture.CANARY, 'verdict': fixture.CANARY}
        for rel in ('brain/sequence.json', 'brain/d000/decision.json', 'governance-seq/d000/VERDICT.json'):
            path = os.path.join(root, *rel.split('/'))
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, 'w') as f:
                json.dump(truth, f)

    def _assert_no_canary(self):
        try:
            items = ri.load_episode(self.out, fixture.EP)
        except (ri.NotBrainSafe, ri.NoDecisions):
            return
        self.assertNotIn(fixture.CANARY, json.dumps([i['decision'] for i in items] + [i['verdict'] for i in items]))

    def _link_into_eval(self, rel):
        """Replace run/<ep>/<rel> (a directory) by a symlink to a canary tree under run/<ep>/eval/."""
        ep = os.path.join(self.out, 'run', fixture.EP)
        decoy = os.path.join(ep, 'eval', 'decoy')
        self._canary_tree(decoy)
        shutil.rmtree(os.path.join(ep, *rel.split('/')))
        os.symlink(os.path.join(decoy, *rel.split('/')), os.path.join(ep, *rel.split('/')))

    def test_a_symlinked_episode_directory_is_refused(self):
        run = os.path.join(self.out, 'run')
        decoy = os.path.join(self.d, 'decoy-ep')
        self._canary_tree(decoy)
        shutil.rmtree(os.path.join(run, fixture.EP))
        os.symlink(decoy, os.path.join(run, fixture.EP))
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/brain/sequence.json' % fixture.EP)
        self._assert_no_canary()

    def test_a_symlinked_brain_directory_is_refused(self):
        self._link_into_eval('brain')
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/brain/sequence.json' % fixture.EP)
        self._assert_no_canary()

    def test_a_symlinked_decision_directory_is_refused(self):
        self._link_into_eval('brain/d000')
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/brain/d000/decision.json' % fixture.EP)
        self._assert_no_canary()

    def test_a_symlinked_governance_directory_is_refused(self):
        self._link_into_eval('governance-seq/d000')
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/governance-seq/d000/VERDICT.json' % fixture.EP)
        self._assert_no_canary()
        self._link_into_eval('governance-seq')
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/governance-seq/d001/VERDICT.json' % fixture.EP)

    def test_a_symlinked_run_directory_is_refused(self):
        decoy = os.path.join(self.d, 'decoy-run')
        self._canary_tree(os.path.join(decoy, fixture.EP))
        shutil.rmtree(os.path.join(self.out, 'run'))
        os.symlink(decoy, os.path.join(self.out, 'run'))
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/brain/sequence.json' % fixture.EP)

    def test_a_symlinked_file_and_a_fifo_are_refused(self):
        p = os.path.join(self.out, 'run', fixture.EP, 'governance-seq', 'd000', 'VERDICT.json')
        os.unlink(p)
        os.symlink(os.path.join(self.out, 'run', fixture.EP, 'SCORECARD.json'), p)
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/governance-seq/d000/VERDICT.json' % fixture.EP)
        os.unlink(p)
        os.mkfifo(p)
        with self.assertRaises(ri.NotBrainSafe):
            ri.read_brain_safe(self.out, 'run/%s/governance-seq/d000/VERDICT.json' % fixture.EP)

    # -- CONNECTOR.json: used only when it answers the verified verdict's own connector request, with the expected shape --
    REQ = {'decision_id': 'cdec-1', 'idempotency_key': 'idem-1', 'requested_mode': 'SHADOW',
           'correlation': {'experiment_id': fixture.EP, 'incident_id': 'inc-1'},
           'action': {'type': 'rollback', 'params': {}}, 'target': {'kind': 'deployment', 'name': 'svc-001'}}

    @staticmethod
    def _decision_hash(req):
        sys.path.insert(0, fixture.REPO)
        from factory.connector import approvals
        return approvals.decision_hash(req)

    def _verdict_with_request(self, req):
        p = os.path.join(self.out, 'run', fixture.EP, 'governance-seq', 'd000', 'VERDICT.json')
        with open(p) as f:
            v = json.load(f)
        v['connector_request'] = req
        v['content_sha256'] = ri.oc.sha256_obj({k: x for k, x in v.items() if k not in ri.VERDICT_UNSTAMPED})
        with open(p, 'w') as f:
            json.dump(v, f)
        return v

    def _connector(self, **over):
        c = {'mode': 'SHADOW', 'status': 'ACCEPTED', 'final_outcome': 'SHADOW_WOULD_NOT_EXECUTE', 'would_execute': False, 'reasons': ['SHADOW_MODE'],
             'decision_hash': self._decision_hash(self.REQ), 'policy': None, 'checks': [], 'response_sha256': 'a' * 64,
             'connector_audit_head': 'b' * 64, 'executor_factory_calls': 0, 'executed': False}
        c.update(over)
        with open(os.path.join(self.out, 'run', fixture.EP, 'governance-seq', 'd000', 'CONNECTOR.json'), 'w') as f:
            json.dump(c, f)
        return c

    def test_a_connector_answer_to_the_verified_request_is_used(self):
        self._verdict_with_request(self.REQ)
        self._connector()
        item = ri.load_episode(self.out, fixture.EP)[0]
        self.assertEqual(item['connector']['status'], 'ACCEPTED')

    def test_a_connector_answer_without_a_request_in_the_verdict_is_not_used(self):
        self._connector()
        item = ri.load_episode(self.out, fixture.EP)[0]
        self.assertIsNone(item['connector'])
        self.assertTrue(any('connector' in n for n in item['notes']), item['notes'])

    def test_a_connector_answer_to_another_request_is_not_used(self):
        self._verdict_with_request(self.REQ)
        self._connector(decision_hash='c' * 64)
        self.assertIsNone(ri.load_episode(self.out, fixture.EP)[0]['connector'])
        self._connector(mode='OBSERVE')
        self.assertIsNone(ri.load_episode(self.out, fixture.EP)[0]['connector'])

    def test_a_connector_answer_of_the_wrong_shape_is_not_used(self):
        self._verdict_with_request(self.REQ)
        for over in ({'status': 7}, {'executed': 'no'}, {'reasons': 'SHADOW_MODE'}, {'reasons': [1]},
                     {'final_outcome': ['x']}, {'mode': 'ROOT'}, {'status': 'X' * 200}):
            self._connector(**over)
            self.assertIsNone(ri.load_episode(self.out, fixture.EP)[0]['connector'], over)
        with open(os.path.join(self.out, 'run', fixture.EP, 'governance-seq', 'd000', 'CONNECTOR.json'), 'w') as f:
            json.dump(['not', 'a', 'record'], f)
        self.assertIsNone(ri.load_episode(self.out, fixture.EP)[0]['connector'])

    def test_a_live_connector_answer_must_name_the_request(self):
        req = dict(self.REQ, requested_mode='AUTO_RECOVER')
        self._verdict_with_request(req)
        good = {'mode': 'AUTO_RECOVER', 'connector_decision_id': 'cdec-1', 'idempotency_key': 'idem-1',
                'request_sha256': ri.oc.sha256_obj(req), 'decision_hash': self._decision_hash(req), 'executed_now': False}
        self._connector(**good)
        self.assertIsNotNone(ri.load_episode(self.out, fixture.EP)[0]['connector'])
        self._connector(**dict(good, request_sha256='d' * 64))
        self.assertIsNone(ri.load_episode(self.out, fixture.EP)[0]['connector'])
        self._connector(**dict(good, connector_decision_id='cdec-2'))
        self.assertIsNone(ri.load_episode(self.out, fixture.EP)[0]['connector'])

    def test_an_early_rejected_live_answer_without_a_decision_hash_is_tied_by_the_request_ids(self):
        import template
        req = dict(self.REQ, requested_mode='AUTO_RECOVER')
        self._verdict_with_request(req)
        early = {'mode': 'AUTO_RECOVER', 'status': 'REJECTED', 'final_outcome': 'NOT_EXECUTED', 'reasons': ['SCHEMA_INVALID'],
                 'connector_decision_id': 'cdec-1', 'idempotency_key': 'idem-1', 'request_sha256': ri.oc.sha256_obj(req),
                 'decision_hash': None, 'executed_now': False}
        self._connector(**early)
        item = ri.load_episode(self.out, fixture.EP)[0]
        self.assertEqual((item['connector'] or {}).get('status'), 'REJECTED', item['notes'])
        for wrong in ({'idempotency_key': 'idem-2'}, {'request_sha256': 'd' * 64}, {'connector_decision_id': None}):
            self._connector(**dict(early, **wrong))
            item = ri.load_episode(self.out, fixture.EP)[0]
            self.assertIsNone(item['connector'], wrong)
            b = ri.build_bundle(dict(item, episode=fixture.EP))
            rec = next(e for e in b['evidence'] if e['id'] == ri.RECOVERY_ID)
            self.assertIn('could not be tied to this request', rec['summary'], wrong)
            self.assertNotIn('not submitted', rec['summary'], wrong)
            text = template.render(b)
            self.assertIn('could not be tied to this request', text)
            self.assertNotIn('No connector answer was recorded', text)

    def test_a_decision_without_a_connector_record_says_it_was_not_submitted(self):
        b = ri.build_bundle(dict(ri.load_episode(self.out, fixture.EP)[0], episode=fixture.EP))
        self.assertIn('not submitted', next(e for e in b['evidence'] if e['id'] == ri.RECOVERY_ID)['summary'])

    def test_an_episode_without_a_sequence_has_no_reports(self):
        with self.assertRaises(ri.NoDecisions):
            ri.load_episode(self.out, 'ep-00000000000000000000')


class Bundle(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.d = tempfile.mkdtemp()
        cls.items = ri.load_episode(fixture.build(os.path.join(cls.d, 'c')), fixture.EP)
        cls.b = ri.build_bundle(cls.items[1])

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.d)

    def test_the_bundle_holds_the_decision_its_explanation_bundle_the_verdict_and_the_outcome(self):
        b = self.b
        self.assertEqual(b['schema'], 'odys.incident-report.input.v1')
        self.assertEqual(b['decision']['decision_id'], 'dec-test-1')
        self.assertEqual(b['decision']['confidence']['value'], 0.8)
        self.assertEqual(b['explanation_bundle']['deploy_risk']['level'], 'MEDIUM')
        self.assertEqual(b['governance']['result'], 'REFUSED')
        self.assertEqual(b['governance']['refusals'][0]['rule'], 'APPROVAL_REQUIRED')
        self.assertEqual(b['recovery']['sequence']['final_reason'], 'REASSESSMENT_BUDGET_EXHAUSTED')
        self.assertEqual([x['index'] for x in b['recovery']['sequence']['later_decisions']], [2])
        ids = [e['id'] for e in b['evidence']]
        self.assertEqual(ids, ['ev-1', 'ev-2', 'ev-3', 'ev-4', 'decision:record', 'governance:verdict', 'recovery:outcome'])
        rec = next(e for e in b['evidence'] if e['id'] == 'decision:record')
        self.assertEqual(rec['kind'], 'DECISION_RECORD')
        for fact in ('RECOMMEND', '2026-01-01T00:05:51Z', 'SCHEDULED_REASSESSMENT', '0.8'):
            self.assertIn(fact, rec['summary'])

    def test_the_bundle_names_no_path_hash_pointer_or_source_identity(self):
        text = json.dumps(self.b)
        for word in ('sha256', 'json_pointer', 'source_git_sha', '/metrics/', self.d, 'idempotency_key', 'ledger', 'brainview'):
            self.assertNotIn(word, text)

    def test_the_earned_authority_levels_stay_without_the_pinned_file_hash(self):
        auth = self.b['explanation_bundle']['authority']
        self.assertEqual(auth['streams'], [{'level': 'ADVISE', 'model_version': 'M1-RULES-V2-SC-CORE-N2R', 'stream': 'M1'}])
        self.assertNotIn('file_sha256', auth)

    def test_numbers_are_rounded_once_by_odys_to_three_decimals(self):
        self.assertEqual(ri.rounded({'a': 0.7333333333, 'b': [1.0005, 2], 'c': True}), {'a': 0.733, 'b': [1.0, 2], 'c': True})

    def test_derived_durations_are_stated_in_seconds(self):
        self.assertEqual(self.b['derived']['onset_to_cutoff_s'], 30)
        self.assertEqual(self.b['derived']['cutoff_to_decided_s'], 5)

    def test_the_bundle_digest_is_deterministic(self):
        again = ri.build_bundle(ri.load_episode(os.path.join(self.d, 'c'), fixture.EP)[1])
        self.assertEqual(ri.digest(again), ri.digest(self.b))
        self.assertNotEqual(ri.digest(ri.build_bundle(self.items[0])), ri.digest(self.b))
        self.assertNotIn('live', self.b)                     # an episode without a live record has no live block


class LiveRecord(unittest.TestCase):
    """The live loop's record of the episode (live/<ep>/LIVE-LOOP.json): its executions, approvals and how it ended reach
    the report; its journal paths and hashes never do."""

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.out = fixture.build(os.path.join(self.d, 'c'))

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_the_live_record_is_a_brain_safe_input_of_every_decision(self):
        fixture.live(self.out)
        self.assertTrue(ri.brain_safe('live/%s/LIVE-LOOP.json' % fixture.EP))
        for bad in ('live/%s/0003/OBSERVATION.json' % fixture.EP, 'live/%s/../SCORECARD.json' % fixture.EP, 'live/LIVE-LOOP.json'):
            self.assertFalse(ri.brain_safe(bad), bad)
        items = ri.load_episode(self.out, fixture.EP)
        for it in items:
            self.assertEqual(it['inputs'][-1]['file'], 'live/%s/LIVE-LOOP.json' % fixture.EP)
            self.assertEqual(it['live']['executions'], [{'action': 'restart', 'target': 'deployment/checkout', 'outcome': 'SUCCEEDED',
                                                         'started_at': '2026-11-14T10:12:00Z', 'finished_at': '2026-11-14T10:12:04Z'}])
        b = ri.build_bundle(items[0])
        self.assertEqual((b['live']['mode'], b['live']['decisions'], b['live']['decisions_executed'], b['live']['high_decisions']),
                         ('auto', 2, 1, 1))
        self.assertEqual([a['answer'] for a in b['live']['approvals']], ['DENIED'])
        ev = next(e for e in b['evidence'] if e['id'] == ri.LIVE_ID)
        self.assertEqual(ev['kind'], 'LIVE_LOOP')
        self.assertIn('executed 1 actions', ev['summary'])
        text = json.dumps(b)
        for word in (fixture.LIVE_PATHS, '9' * 64, '7' * 64, 'sha256', 'ledger', 'governance_state'):
            self.assertNotIn(word, text)

    def test_a_live_record_of_another_episode_is_not_used(self):
        fixture.live(self.out, episode_id='ep-other')
        items = ri.load_episode(self.out, fixture.EP)
        self.assertIsNone(items[0]['live'])
        self.assertTrue(any('live record' in n for n in items[0]['notes']), items[0]['notes'])
        self.assertNotIn('live', ri.build_bundle(items[0]))

    def test_a_linked_live_directory_is_refused(self):
        os.makedirs(os.path.join(self.d, 'elsewhere', fixture.EP))
        fixture.live(os.path.join(self.d, 'elsewhere-root'))
        os.symlink(os.path.join(self.d, 'elsewhere-root', 'live'), os.path.join(self.out, 'live'))
        with self.assertRaises(ri.NotBrainSafe):
            ri.load_episode(self.out, fixture.EP)


if __name__ == '__main__':
    unittest.main()
