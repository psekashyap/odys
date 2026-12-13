"""pipeline.py run-seq: view selection and the evaluator wiring (stdlib only; synthetic packs, no Brain or model run).

    python3 -I -B -m unittest discover -s apps/odys-cli -p 'test_*.py'
"""
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import pipeline  # noqa: E402

EP = 'ep-000000000000000000a1'


def sha(b):
    return hashlib.sha256(b).hexdigest()


MISSING = object()      # a pack index that names no data_state


class Pack:
    def __init__(self, root, five=None, data_state='REPLAY', v5_bytes=b'{"five": 1}', entry_state=MISSING):
        self.root = root
        os.makedirs(os.path.join(root, 'brain'))
        v15 = b'{"fifteen": 1}'
        with open(os.path.join(root, 'brain', EP + '.brainview.json'), 'wb') as f:
            f.write(v15)
        self.entry = {'episode_id': EP, 'file': EP + '.brainview.json', 'brainview_sha256': sha(v15), 'bytes': len(v15),
                      'leakage_precheck': 'PASS'}
        if entry_state is not MISSING:
            self.entry['data_state'] = entry_state
        if five is not None:
            with open(os.path.join(root, 'brain', EP + '.brainview-5s.json'), 'wb') as f:
                f.write(v5_bytes)
            e5 = {'status': 'EXPORTED', 'record_status': 'ARCHIVED', 'leakage_precheck': 'PASS', 'cadence': '5s', 'profile': 'BRAIN_5S',
                  'file': EP + '.brainview-5s.json', 'brainview_5s_sha256': sha(v5_bytes)}
            e5.update(five)
            self.entry.update(cadence='15s', profile='FACTORY_72427B7', brainview_5s={k: v for k, v in e5.items() if v is not None})
        with open(os.path.join(root, 'brain', 'BRAIN-INDEX.json'), 'w') as f:
            ix = {'schema': 'odys.evidence-pack.brain-index.v1', 'data_state': data_state, 'episodes': [self.entry]}
            if data_state is MISSING:
                del ix['data_state']
            json.dump(ix, f)


class SelectView(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-views-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def pack(self, name, **kw):
        return Pack(os.path.join(self.d, name), **kw)

    def test_no_5s_entry_is_the_15s_view(self):
        p = self.pack('a')
        path, rec, probs = pipeline.select_view(p.root, p.entry)
        self.assertEqual((probs, rec['used'], rec['cadence'], os.path.basename(path)), ([], '15s', '15s', EP + '.brainview.json'))
        self.assertEqual(rec['views']['5s'], {'status': 'NO_5S_ENTRY'})
        self.assertEqual(rec['views']['15s']['profile_source'], 'DEFAULT_PRE_DUAL_CADENCE_PACK')

    def test_5s_entry_not_exported_is_the_15s_view(self):
        for st in ('NOT_NAMED_BY_RECORD', 'REFUSED'):
            p = self.pack(st, five={'status': st})
            path, rec, probs = pipeline.select_view(p.root, p.entry)
            self.assertEqual((probs, rec['used']), ([], '15s'), st)
            self.assertEqual(rec['views']['5s']['status'], st)

    def test_exported_5s_view_is_used_after_its_sha256_is_verified(self):
        p = self.pack('b', five={})
        path, rec, probs = pipeline.select_view(p.root, p.entry)
        self.assertEqual(probs, [])
        self.assertEqual((rec['used'], rec['cadence'], rec['profile'], rec['verified']), ('5s', '5s', 'BRAIN_5S', 'SHA256_BEFORE_USE'))
        self.assertEqual(os.path.basename(path), EP + '.brainview-5s.json')
        self.assertEqual(rec['used_sha256'], sha(b'{"five": 1}'))
        self.assertEqual(rec['views']['15s']['brainview_sha256'], p.entry['brainview_sha256'])    # the 15 s provenance is kept
        s = pipeline.view_summary(rec)
        self.assertEqual((s['brainview_sha256_15s'], s['brainview_5s_sha256']), (p.entry['brainview_sha256'], rec['used_sha256']))

    def test_a_15s_view_whose_leakage_precheck_failed_is_refused(self):
        # defence in depth: run-seq never feeds a leaked 15 s view to the Brain, whatever ran before it
        for leak in ('FAIL', None, 'UNKNOWN'):
            p = self.pack('leak15-%s' % leak)
            p.entry['leakage_precheck'] = leak
            path, rec, probs = pipeline.select_view(p.root, p.entry)
            self.assertIsNone(path, leak)
            self.assertIsNone(rec['used'])
            self.assertEqual(probs, ['15 s view refused: leakage_precheck %r is not PASS' % (leak,)])
        p = self.pack('leak15-pass')
        p.entry['leakage_precheck'] = 'PASS'
        self.assertIsNotNone(pipeline.select_view(p.root, p.entry)[0])

    def test_exported_but_unverifiable_5s_view_refuses_the_episode(self):
        cases = {'sha': {'brainview_5s_sha256': '0' * 64}, 'record': {'record_status': 'WITHHELD'},
                 'leak': {'leakage_precheck': 'FAIL'}, 'cadence': {'cadence': '15s'}, 'profile': {'profile': 'FACTORY_72427B7'},
                 'file': {'file': '../evaluator/SCENARIOS.json'}, 'name': {'file': EP + '.brainview.json'}}
        for k, five in cases.items():
            p = self.pack(k, five=five)
            path, rec, probs = pipeline.select_view(p.root, p.entry)
            self.assertIsNone(path, k)
            self.assertIsNone(rec['used'], k)
            self.assertTrue(probs and probs[0].startswith('5 s view refused'), k)
        p = self.pack('missing', five={})
        os.remove(os.path.join(p.root, 'brain', EP + '.brainview-5s.json'))
        self.assertIsNone(pipeline.select_view(p.root, p.entry)[0])


class CommandLines(unittest.TestCase):
    """The 15 s command lines are byte-identical to the pre-S2 pipeline; the 5 s ones bind by the verified digest."""

    def run_side(self, pack, **kw):
        calls, real = [], pipeline.heavy

        def fake(args, log):
            calls.append(args)
            return 1, 0.0
        pipeline.heavy = fake
        try:
            out = os.path.join(os.path.dirname(pack.root), 'run-' + os.path.basename(pack.root))
            rows = pipeline.seq_brain_side(pack.root, out, set(), '0' * 40, **kw)
        finally:
            pipeline.heavy = real
        return calls, rows, out

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-cmd-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_15s_commands_unchanged(self):
        p = Pack(os.path.join(self.d, 'p15'))
        calls, rows, out = self.run_side(p)
        PY, idx, view, w = pipeline.PY, os.path.join(p.root, 'brain', 'BRAIN-INDEX.json'), os.path.join(p.root, 'brain', EP + '.brainview.json'), os.path.join(out, EP)
        self.assertEqual(calls[0], [PY, '-I', '-B', 'apps/odys-models/score.py', '--brainview', view, '--index', idx,
                                    '--episode-ref', EP, '--out', os.path.join(w, 'models')])
        self.assertEqual(calls[1], [PY, '-I', '-B', 'apps/odys-brain/brain.py', 'investigate', '--brainview', view, '--index', idx,
                                    '--episode-ref', EP, '--out', os.path.join(w, 'brain')])
        self.assertEqual(rows[0]['view']['used'], '15s')

    def test_5s_commands_bind_by_digest(self):
        p = Pack(os.path.join(self.d, 'p5'), five={}, data_state='REPLAY')
        calls, rows, out = self.run_side(p)
        view = os.path.join(p.root, 'brain', EP + '.brainview-5s.json')
        h = sha(b'{"five": 1}')
        self.assertEqual(calls[0][3:7], ['apps/odys-models/score.py', '--brainview', view, '--sha256'])
        self.assertEqual(calls[0][7:10], [h, '--data-state', 'REPLAY'])
        self.assertEqual(calls[1][3:9], ['apps/odys-brain/brain.py', 'investigate', '--brainview', view, '--sha256', h])
        self.assertNotIn('--index', calls[0] + calls[1])
        self.assertEqual(rows[0]['view']['used'], '5s')

    def test_a_non_replay_pack_names_its_data_state_to_the_brain(self):
        # the Brain's default is REPLAY: a SYNTHETIC (or LIVE) pack's decisions must not be sealed as REPLAY
        for ds in ('SYNTHETIC', 'LIVE'):
            for name, five, entry in (('15', None, MISSING), ('5', {}, MISSING), ('15e', None, ds), ('5e', {}, ds)):
                name = ds + name
                p = Pack(os.path.join(self.d, name), five=five, data_state=ds, entry_state=entry)
                calls, _, _ = self.run_side(p)
                b = calls[1]
                self.assertEqual(b[3:5], ['apps/odys-brain/brain.py', 'investigate'], name)
                self.assertIn('--data-state', b, name)
                self.assertEqual(b[b.index('--data-state') + 1], ds, name)
                if five is None:
                    self.assertNotIn('--data-state', calls[0], name)    # score.py --index takes it from the index itself
                else:
                    self.assertEqual(calls[0][calls[0].index('--data-state') + 1], ds, name)

    def test_the_campaign_authority_pin_reaches_the_brain_only(self):
        p = Pack(os.path.join(self.d, 'auth'))
        calls, rows, _ = self.run_side(p, authority='/ps/c/MODEL-AUTHORITY.campaign.json')
        self.assertEqual(calls[1][-2:], ['--authority', '/ps/c/MODEL-AUTHORITY.campaign.json'])
        self.assertNotIn('--authority', calls[0], 'the models score; only the Brain reads authority')
        self.assertEqual(rows[0]['authority'], '/ps/c/MODEL-AUTHORITY.campaign.json')
        calls, rows, _ = self.run_side(Pack(os.path.join(self.d, 'noauth')))
        self.assertNotIn('--authority', calls[1], 'no pin: the Brain reads the committed default')
        self.assertIsNone(rows[0]['authority'])

    def test_a_shadow_campaign_runs_the_brain_with_every_stream_shadow(self):
        calls, rows, _ = self.run_side(Pack(os.path.join(self.d, 'shadow')), authority=pipeline.AUTHORITY_SHADOW)
        self.assertEqual(calls[1][-1], '--authority-shadow')
        self.assertNotIn('--authority', calls[1])
        self.assertEqual(rows[0]['authority'], 'SHADOW')

    def test_governance_reads_only_the_campaign_record_and_authority_it_is_handed(self):
        """run-seq hands governance the campaign record and the very --authority file the Brain read, by argument; the shell's
        ODYS_CAMPAIGN_RECORD never reaches it (governance ignores it anyway, test_governance TheShellNeverNamesTheCampaign)."""
        from factory import governance as gv
        seen = []

        def govern_sequences(state, items, approve_high=None, env=None, campaign_record=None, authority_file=None, **k):
            seen.append((campaign_record, authority_file))
            return {'episodes': {}, 'executor_factory_calls': 0}
        out = os.path.join(self.d, 'g')
        os.makedirs(os.path.join(out, EP))
        rows = [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 1}]
        with mock.patch.dict(os.environ, {'ODYS_CAMPAIGN_RECORD': '/shell/CAMPAIGN.json'}), \
                mock.patch.object(gv, 'load_sequence_dir', lambda d: ({}, [], [])), \
                mock.patch.object(gv, 'govern_sequences', govern_sequences):
            pipeline.seq_govern(out, rows, campaign_record='/store/CAMPAIGN.json', authority='/ps/c/MODEL-AUTHORITY.campaign.json')
            pipeline.seq_govern(out, rows, campaign_record='/store/CAMPAIGN.json', authority=pipeline.AUTHORITY_SHADOW)
            pipeline.seq_govern(out, rows)
        self.assertEqual(seen, [('/store/CAMPAIGN.json', '/ps/c/MODEL-AUTHORITY.campaign.json'), ('/store/CAMPAIGN.json', None),
                                (None, None)], 'never the shell\'s: only run-seq --campaign-record and --authority')

    def test_run_seq_hands_its_authority_to_the_brain_side_and_governance(self):
        seen = []

        def brain(evidence, out, episodes, sha, b1b2=False, authority=None):
            seen.append(authority)
            return []
        p = Pack(os.path.join(self.d, 'rs'))
        records = []
        with mock.patch.object(pipeline, 'seq_brain_side', brain), \
                mock.patch.object(pipeline, 'seq_govern', lambda *a, **k: records.append((k.get('campaign_record'),
                                                                                         k.get('authority'))) or ({}, 0)), \
                mock.patch.object(pipeline, 'seq_evaluate', lambda *a, **k: ({}, None)):
            pipeline.main(['run-seq', '--evidence', p.root, '--out', os.path.join(self.d, 'o1'), '--authority', '/pin.json',
                           '--campaign-record', '/c/CAMPAIGN.json'])
            pipeline.main(['run-seq', '--evidence', p.root, '--out', os.path.join(self.d, 'o2')])
            pipeline.main(['run-seq', '--evidence', p.root, '--out', os.path.join(self.d, 'o3'), '--authority-shadow'])
            with self.assertRaises(SystemExit):
                pipeline.main(['run-seq', '--evidence', p.root, '--out', os.path.join(self.d, 'o4'), '--authority', '/p',
                               '--authority-shadow'])
        self.assertEqual(seen, ['/pin.json', None, 'SHADOW'])
        self.assertEqual(records, [('/c/CAMPAIGN.json', '/pin.json'), (None, None), (None, 'SHADOW')])

    def test_a_pack_without_data_state_runs_as_replay(self):
        # score.py reads a missing index data_state as REPLAY; the pipeline keeps that, with the REPLAY command lines
        p = Pack(os.path.join(self.d, 'nostate'), data_state=MISSING)
        calls, _, _ = self.run_side(p)
        self.assertEqual(len(calls), 2)
        self.assertNotIn('--data-state', calls[0] + calls[1])

    def test_an_invalid_or_inconsistent_data_state_is_refused_before_any_step(self):
        cases = {'unknown': {'data_state': 'REPLAYED'}, 'null': {'data_state': None}, 'empty': {'data_state': ''},
                 'lower': {'data_state': 'synthetic'},
                 'entry-differs': {'data_state': 'REPLAY', 'entry_state': 'SYNTHETIC'},
                 'entry-unknown': {'data_state': 'SYNTHETIC', 'entry_state': 'FIXTURE'}}
        for name, kw in cases.items():
            p = Pack(os.path.join(self.d, 'bad-' + name), **kw)
            with self.assertRaises(SystemExit, msg=name) as cm:
                self.run_side(p)
            self.assertIn('data_state', str(cm.exception), name)
            calls = []
            real = pipeline.heavy
            pipeline.heavy = lambda args, log: calls.append(args) or (1, 0.0)
            try:
                for entry in (lambda o: pipeline.run_seq(p.root, o, set(), 'NON_BLIND'),):
                    out = os.path.join(self.d, 'run-bad-' + name)
                    with self.assertRaises(SystemExit, msg=name):
                        entry(out)
                    self.assertFalse(os.path.exists(out), name)     # refused before the run directory is made
            finally:
                pipeline.heavy = real
            self.assertEqual(calls, [], name)

    def test_run_seq_summary_states_the_pack_data_state(self):
        real = pipeline.heavy
        pipeline.heavy = lambda args, log: (1, 0.0)
        try:
            for ds in ('SYNTHETIC', 'REPLAY'):
                p = Pack(os.path.join(self.d, 'sum-' + ds), data_state=ds)
                out = os.path.join(self.d, 'run-sum-' + ds)
                pipeline.run_seq(p.root, out, set(), 'NON_BLIND')
                with open(os.path.join(out, 'SUMMARY.brain.json')) as f:
                    self.assertEqual(json.load(f)['data_state'], ds)
        finally:
            pipeline.heavy = real

    def test_refused_5s_runs_nothing(self):
        p = Pack(os.path.join(self.d, 'px'), five={'brainview_5s_sha256': '0' * 64})
        calls, rows, out = self.run_side(p)
        self.assertEqual(calls, [])
        self.assertTrue(rows[0]['contract_problems'])


class EvaluatorWiring(unittest.TestCase):
    """Stage 4: decision_eval.py episode on every governed episode with a sequence, then decision_eval.py campaign over the
    run; nothing is evaluated without evaluator truth in the pack."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-eval-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def run_eval(self, eval_rc=0, scenarios=True, rows=None, blinding='NON_BLIND', campaign_rc=0, agreement_rc=0):
        p = Pack(os.path.join(self.d, 'p'), five={})
        if scenarios:
            os.makedirs(os.path.join(p.root, 'evaluator'))
            with open(os.path.join(p.root, 'evaluator', 'SCENARIOS.json'), 'w') as f:
                f.write('{}')
        out = os.path.join(self.d, 'run')
        os.makedirs(os.path.join(out, EP))
        view = pipeline.select_view(p.root, p.entry)[1]
        rows = rows or [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 1, 'view': view},
                        {'episode_id': 'ep-refused', 'contract_problems': ['x'], 'view': view}]
        calls, real = [], pipeline.heavy

        def fake(args, log):
            calls.append(args)
            if args[4] == 'episode' and eval_rc == 0:
                open(os.path.join(args[5], 'SCORECARD.json'), 'w').close()
            if args[4] == 'campaign':
                with open(os.path.join(args[5], 'CAMPAIGN-SCORECARD.json'), 'w') as f:
                    json.dump({'blinding': {'NON_BLIND': 1}}, f)
            return {'episode': eval_rc, '--agreement-episode': agreement_rc}.get(args[4], campaign_rc), 0.0
        pipeline.heavy = fake
        try:
            ev = pipeline.seq_evaluate(p.root, out, rows, blinding)
        finally:
            pipeline.heavy = real
        return calls, p, out, ev

    def test_episode_then_campaign(self):
        calls, p, out, (ev, camp) = self.run_eval()
        self.assertEqual(calls, [[pipeline.PY, '-I', '-B', 'factory/decision_eval.py', 'episode', os.path.join(out, EP),
                                  '--evidence', p.root],
                                 [pipeline.PY, '-I', '-B', 'apps/odys-cli/model_detection.py', '--agreement-episode', os.path.join(out, EP)],
                                 [pipeline.PY, '-I', '-B', 'factory/decision_eval.py', 'campaign', out]])
        self.assertEqual((ev, camp), ({'evaluated': 1}, os.path.join(out, 'CAMPAIGN-SCORECARD.json')))

    def test_a_valid_sequence_with_no_decision_is_scored(self):
        """The recorded F02 (campaign-20261207T134034Z ep-acede9eeeb269797938b): the Brain made no decision (NO_INCIDENT), no
        scorecard was written and post-seal FAILED 'no scorecard'. A VALID sealed sequence is evaluated whatever its length:
        the evaluator scores a fault the Brain never detected as a miss (DETECTION_MISSED)."""
        rows = [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 0, 'final_reason': 'NO_INCIDENT'},
                {'episode_id': 'ep-brain-failed', 'contract_problems': ['brain investigate failed rc=1']}]
        calls, p, out, (ev, camp) = self.run_eval(rows=rows)
        self.assertEqual([c[4:6] for c in calls], [['episode', os.path.join(out, EP)], ['--agreement-episode', os.path.join(out, EP)],
                                                   ['campaign', out]])
        self.assertEqual((ev, camp), ({'evaluated': 1}, os.path.join(out, 'CAMPAIGN-SCORECARD.json')))

    def test_no_model_agreement_without_a_scorecard(self):
        calls, p, out, (ev, camp) = self.run_eval(eval_rc=3)
        self.assertNotIn('--agreement-episode', [c[4] for c in calls], 'no scorecard: the truth was not read, no agreement')

    def test_a_model_agreement_failure_is_recorded_and_never_fails_the_evaluation(self):
        calls, p, out, (ev, camp) = self.run_eval(agreement_rc=2)
        self.assertEqual((ev, camp), ({'evaluated': 1, 'model_agreement_failed': [EP]}, os.path.join(out, 'CAMPAIGN-SCORECARD.json')),
                         'recorded, never an evaluation failure')
        self.assertNotIn('failed', ev)

    def test_a_blind_request_is_the_evaluator_s_to_grant(self):
        calls, p, out, (ev, camp) = self.run_eval(blinding='BLIND_CANDIDATE')
        self.assertEqual(calls[0][-1], '--request-blind')
        self.assertNotIn('--request-blind', calls[-1])

    def test_a_failed_episode_is_not_counted(self):
        calls, p, out, (ev, camp) = self.run_eval(eval_rc=3)
        self.assertEqual(ev, {'evaluated': 0, 'failed': [EP]}, 'named as failed, not counted')
        self.assertEqual(calls[-1][4], 'campaign')

    def test_a_failed_campaign_recompute_gives_no_campaign_scorecard(self):
        calls, p, out, (ev, camp) = self.run_eval(campaign_rc=3)
        self.assertEqual((ev, camp), ({'evaluated': 1, 'campaign_failed': 3}, None), 'the file left by an earlier recompute is not current')

    def test_an_append_run_names_its_governance_ledger_to_the_evaluator(self):
        p = Pack(os.path.join(self.d, 'l'), five={})
        os.makedirs(os.path.join(p.root, 'evaluator'))
        with open(os.path.join(p.root, 'evaluator', 'SCENARIOS.json'), 'w') as f:
            f.write('{}')
        out = os.path.join(self.d, 'run-l')
        os.makedirs(os.path.join(out, EP))
        calls, real = [], pipeline.heavy
        pipeline.heavy = lambda args, log: calls.append(args) or (0, 0.0)
        try:
            rows = [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 1}]
            ev, camp = pipeline.seq_evaluate(p.root, out, rows, 'BLIND_CANDIDATE', ledger='/x/_governance/EP/GOVERNANCE-LEDGER.jsonl')
        finally:
            pipeline.heavy = real
        self.assertEqual(calls[0][-3:], ['--governance-ledger', '/x/_governance/EP/GOVERNANCE-LEDGER.jsonl', '--request-blind'])
        self.assertEqual((ev, camp), ({'evaluated': 0, 'failed': [EP]}, None), 'no scorecard written: failed; no campaign card')

    def test_the_live_record_goes_to_the_evaluator_only_as_a_separate_input(self):
        p = Pack(os.path.join(self.d, 'lv'), five={})
        os.makedirs(os.path.join(p.root, 'evaluator'))
        with open(os.path.join(p.root, 'evaluator', 'SCENARIOS.json'), 'w') as f:
            f.write('{}')
        out = os.path.join(self.d, 'run-lv')
        os.makedirs(os.path.join(out, EP))
        calls, real = [], pipeline.heavy
        pipeline.heavy = lambda args, log: calls.append(args) or (0, 0.0)
        try:
            rows = [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 1}]
            pipeline.seq_evaluate(p.root, out, rows, 'NON_BLIND', live_root='/ps/c/live')
            pipeline.seq_evaluate(p.root, out, rows, 'NON_BLIND')
        finally:
            pipeline.heavy = real
        self.assertEqual(calls[0][-2:], ['--live-record', os.path.join('/ps/c/live', EP, 'LIVE-LOOP.json')])
        self.assertNotIn('--live-record', calls[1] + calls[2] + calls[3], 'no live root: no live input; never to the campaign card')

    def test_run_seq_hands_the_live_root_to_the_evaluator_stage_only(self):
        p = Pack(os.path.join(self.d, 'lr'), five={})
        seen = {}
        with mock.patch.object(pipeline, 'seq_brain_side', lambda *a, **k: seen.setdefault('brain', (a, k)) and []), \
                mock.patch.object(pipeline, 'seq_govern', lambda *a, **k: seen.setdefault('govern', (a, k)) and ({}, 0)), \
                mock.patch.object(pipeline, 'git_sha', lambda: 'a' * 40), \
                mock.patch.object(pipeline, 'seq_evaluate', lambda *a, **k: seen.setdefault('evaluate', (a, k)) and ({}, None)):
            pipeline.main(['run-seq', '--evidence', p.root, '--out', os.path.join(self.d, 'o-lr'), '--live-root', '/ps/c/live'])
        self.assertEqual(seen['evaluate'][1].get('live_root'), '/ps/c/live')
        self.assertNotIn('/ps/c/live', json.dumps(seen['brain'], default=str) + json.dumps(seen['govern'], default=str))

    def test_no_evaluator_truth_evaluates_nothing(self):
        calls, p, out, ev = self.run_eval(scenarios=False)
        self.assertEqual((calls, ev), ([], ({}, None)))

    def test_run_seq_summary_carries_the_evaluator_blinding(self):
        p = Pack(os.path.join(self.d, 'q'))
        os.makedirs(os.path.join(p.root, 'evaluator'))
        with open(os.path.join(p.root, 'evaluator', 'SCENARIOS.json'), 'w') as f:
            f.write('{}')
        out = os.path.join(self.d, 'run-q')
        real = pipeline.heavy

        def fake(args, log):
            if args[4] == 'campaign':
                with open(os.path.join(args[5], 'CAMPAIGN-SCORECARD.json'), 'w') as f:
                    json.dump({'blinding': {'NON_BLIND': 2}}, f)
                return 0, 0.0
            return 1, 0.0
        pipeline.heavy = fake
        try:
            pipeline.run_seq(p.root, out, set(), 'BLIND_CANDIDATE')
        finally:
            pipeline.heavy = real
        with open(os.path.join(out, 'evaluator', 'SUMMARY.json')) as f:
            s = json.load(f)
        self.assertEqual((s['blinding'], s['blinding_requested']), ({'NON_BLIND': 2}, 'BLIND_CANDIDATE'))
        self.assertNotIn('operator', s['blinding_note'])
        self.assertEqual(s['evaluation']['campaign_scorecard'], os.path.join(out, 'CAMPAIGN-SCORECARD.json'))


class Append(unittest.TestCase):
    """run-seq --append: `odys run` adds each sealed episode to its campaign's run after the episode ends; a retried post-seal
    finds the episode finished (a no-op) or half done (set aside, then run again), never a duplicate."""
    EP2 = 'ep-000000000000000000b2'

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-append-')
        self.real, self.calls = pipeline.heavy, []
        pipeline.heavy = lambda args, log: self.calls.append(args) or (1, 0.0)
        self.p = Pack(os.path.join(self.d, 'p'))
        v = b'{"second": 1}'
        with open(os.path.join(self.p.root, 'brain', self.EP2 + '.brainview.json'), 'wb') as f:
            f.write(v)
        ix_path = os.path.join(self.p.root, 'brain', 'BRAIN-INDEX.json')
        with open(ix_path) as f:
            ix = json.load(f)
        ix['episodes'].append({'episode_id': self.EP2, 'file': self.EP2 + '.brainview.json', 'brainview_sha256': sha(v), 'bytes': len(v),
                               'leakage_precheck': 'PASS'})
        with open(ix_path, 'w') as f:
            json.dump(ix, f)
        self.out = os.path.join(self.d, 'run')

    def tearDown(self):
        pipeline.heavy = self.real
        shutil.rmtree(self.d)

    def append(self, *eps):
        return pipeline.run_seq(self.p.root, self.out, set(eps), 'NON_BLIND', append=True)

    def summary(self):
        with open(os.path.join(self.out, 'SUMMARY.brain.json')) as f:
            return json.load(f)

    def finish(self, ep):
        """What the evaluator leaves for an episode it scored."""
        with open(os.path.join(self.out, ep, 'SCORECARD.json'), 'w') as f:
            json.dump({'episode_id': ep}, f)

    def test_append_adds_each_episode_once_and_keeps_the_earlier_rows(self):
        with self.assertRaisesRegex(SystemExit, '--append adds the --only episodes'):
            pipeline.run_seq(self.p.root, self.out, set(), 'NON_BLIND', append=True)
        self.append(EP)
        marker = os.path.join(self.out, EP, 'models.log.kept')
        open(marker, 'w').close()
        self.finish(EP)
        self.append(self.EP2)
        brain = self.summary()
        self.assertEqual([r['episode_id'] for r in brain['episodes']], [EP, self.EP2], 'the earlier row is kept')
        self.assertEqual(set(brain['views']), {EP, self.EP2})
        self.assertTrue(os.path.exists(marker), "the earlier episode's outputs are not touched")
        with self.assertRaisesRegex(SystemExit, 'not empty'):
            pipeline.run_seq(self.p.root, self.out, {EP}, 'NON_BLIND')

    def test_a_half_done_episode_is_set_aside_and_run_again_without_a_duplicate_row(self):
        self.append(EP)
        self.finish(EP)
        self.append(self.EP2)                              # cut off: no scorecard
        self.calls.clear()
        self.append(self.EP2)
        self.assertTrue(self.calls, 'run again')
        self.assertEqual([r['episode_id'] for r in self.summary()['episodes']], [EP, self.EP2])
        self.assertEqual(os.listdir(self.out + '.partial'), [self.EP2 + '-1'], 'the half-done output is kept beside the run, not in it')

    def test_an_unreadable_summary_is_refused_not_reset(self):
        self.append(EP)
        self.finish(EP)
        with open(os.path.join(self.out, 'SUMMARY.brain.json'), 'w') as f:
            f.write('{"episodes": [')
        with self.assertRaisesRegex(SystemExit, 'unreadable'):
            self.append(self.EP2)
        with open(os.path.join(self.out, 'evaluator', 'SUMMARY.json'), 'w') as f:
            f.write('[]')
        os.remove(os.path.join(self.out, 'SUMMARY.brain.json'))
        with self.assertRaisesRegex(SystemExit, 'unreadable'):
            self.append(self.EP2)

    def test_the_summaries_are_replaced_atomically(self):
        written = []
        real = os.replace

        def spy(a, b):
            if os.path.basename(os.path.dirname(b)) != pipeline.self_obs.TELEMETRY_DIR:    # ODYS's own telemetry, not a summary
                written.append((os.path.basename(a), os.path.basename(b)))
            return real(a, b)
        with mock.patch.object(pipeline.os, 'replace', spy):
            self.append(EP)
        self.assertEqual({b for _, b in written}, {'SUMMARY.brain.json', 'SUMMARY.json'})
        self.assertTrue(all(a.startswith(b + '.tmp') for a, b in written))


class AppendRetry(unittest.TestCase):
    """An episode counts as finished only by its success marker (<run>/<ep>/APPENDED.json), written last, after its scorecard,
    the campaign scorecard recompute and the executor-call check all passed. A retry of a finished episode recomputes the
    campaign scorecard and repeats the executor-call check; any executor call fails the run, always."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-retry-')
        self.p = Pack(os.path.join(self.d, 'p'))
        self.out = os.path.join(self.d, 'run')
        self.calls, self.campaign_rc, self.real = [], 0, pipeline.heavy

        def heavy(args, log):
            self.calls.append(args[4] if len(args) > 4 else args)
            if args[4:5] == ['campaign'] and self.campaign_rc == 0:
                with open(os.path.join(args[5], 'CAMPAIGN-SCORECARD.json'), 'w') as f:
                    f.write('{}')
            return (self.campaign_rc if args[4:5] == ['campaign'] else 1), 0.0
        pipeline.heavy = heavy
        self.marker = os.path.join(self.out, EP, 'APPENDED.json')

    def tearDown(self):
        pipeline.heavy = self.real
        shutil.rmtree(self.d)

    def go(self, calls=0, ev=None):
        """One append of EP whose Brain side, governance and evaluator are doubles that succeed (unless told otherwise)."""
        row = {'episode_id': EP, 'brainview_sha256': self.p.entry['brainview_sha256'], 'contract_problems': [], 'n_decisions': 1,
               'view': pipeline.select_view(self.p.root, self.p.entry)[1]}
        self.brain_runs = getattr(self, 'brain_runs', 0)

        def brain(evidence, out, episodes, sha, b1b2=False):
            self.brain_runs += 1
            os.makedirs(os.path.join(out, EP), exist_ok=True)
            return [row]

        def evaluate(evidence, out, rows, blinding, ledger=None):
            with open(os.path.join(out, EP, 'SCORECARD.json'), 'w') as f:
                json.dump({'episode_id': EP}, f)
            camp = os.path.join(out, 'CAMPAIGN-SCORECARD.json')
            with open(camp, 'w') as f:
                f.write('{}')
            return (ev or {'evaluated': 1}), camp
        with mock.patch.object(pipeline, 'seq_brain_side', brain), mock.patch.object(pipeline, 'seq_govern', lambda *a, **k: ({}, calls)), \
                mock.patch.object(pipeline, 'seq_evaluate', evaluate):
            return pipeline.run_seq(self.p.root, self.out, {EP}, 'NON_BLIND', append=True)

    def retry(self):
        return pipeline.run_seq(self.p.root, self.out, {EP}, 'NON_BLIND', append=True)

    def test_a_finished_episode_retried_recomputes_the_campaign_scorecard_and_nothing_else(self):
        self.assertEqual(self.go(), 0)
        self.assertEqual(common_read(self.marker)['episode_id'], EP)
        self.calls.clear()
        self.assertEqual(self.retry(), 0)
        self.assertEqual(self.calls, ['campaign'], 'only the campaign scorecard is recomputed')
        self.campaign_rc = 3
        self.assertEqual(self.retry(), 1, 'a failed recompute fails the retry')

    def test_a_failed_campaign_recompute_leaves_the_episode_unfinished_and_the_retry_runs_it_again(self):
        self.assertEqual(self.go(ev={'evaluated': 1, 'campaign_failed': 3}), 1)
        self.assertFalse(os.path.exists(self.marker))
        self.assertEqual(self.go(), 0)
        self.assertEqual(self.brain_runs, 2, 'run again, not "nothing to do"')
        self.assertTrue(os.path.isfile(self.marker))

    def test_an_executor_call_fails_every_run_and_no_episode_is_finished(self):
        self.assertEqual(self.go(calls=1), 1)
        self.assertFalse(os.path.exists(self.marker))
        self.assertEqual(self.go(), 1, 'the run called an executor: it fails, always')
        self.assertFalse(os.path.exists(self.marker))
        with open(os.path.join(self.out, 'evaluator', 'SUMMARY.json')) as f:
            self.assertEqual(json.load(f)['executor_factory_calls_total'], 1)

    def test_a_marker_whose_scorecard_changed_is_not_finished(self):
        self.assertEqual(self.go(), 0)
        with open(os.path.join(self.out, EP, 'SCORECARD.json'), 'w') as f:
            json.dump({'episode_id': EP, 'other': 1}, f)
        self.assertEqual(self.go(), 0)
        self.assertEqual(self.brain_runs, 2)


def common_read(path):
    with open(path) as f:
        return json.load(f)


class RunExit(unittest.TestCase):
    """run-seq fails when an episode's evaluation or the campaign scorecard fails, and pins governance to the campaign mode."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-exit-')
        self.p = Pack(os.path.join(self.d, 'p'))

    def tearDown(self):
        shutil.rmtree(self.d)

    def run_with(self, ev, mode=None):
        row = {'episode_id': EP, 'contract_problems': [], 'n_decisions': 1, 'view': pipeline.select_view(self.p.root, self.p.entry)[1]}
        got = {}

        def govern(out, rows, state='_governance', approve_high=None, mode=None):
            got['mode'] = mode
            return {}, 0
        with mock.patch.object(pipeline, 'seq_brain_side', lambda *a: [row]), mock.patch.object(pipeline, 'seq_govern', govern), \
                mock.patch.object(pipeline, 'seq_evaluate', lambda *a, **k: (ev, None)):
            rc = pipeline.run_seq(self.p.root, os.path.join(self.d, 'run-%d' % len(os.listdir(self.d))), {EP}, 'NON_BLIND', mode=mode)
        return rc, got

    def test_a_failed_evaluation_or_campaign_scorecard_fails_the_run(self):
        self.assertEqual(self.run_with({'evaluated': 1})[0], 0)
        self.assertEqual(self.run_with({'evaluated': 0, 'failed': [EP]})[0], 1)
        self.assertEqual(self.run_with({'evaluated': 1, 'campaign_failed': 3})[0], 1)

    def test_the_campaign_mode_reaches_governance_by_argument(self):
        self.assertEqual(self.run_with({'evaluated': 1}, mode='observe')[1], {'mode': 'observe'})
        from factory import governance as gv
        seen = {}

        def govern_sequences(state, items, approve_high=None, env=None, **k):
            seen.update(env=env)
            return {'episodes': {}, 'executor_factory_calls': 0}
        out = os.path.join(self.d, 'g')
        os.makedirs(os.path.join(out, EP))
        with mock.patch.dict(os.environ, {'ODYS_REMEDIATION_MODE': 'auto'}), \
                mock.patch.object(gv, 'load_sequence_dir', lambda d: ({}, [], [])), mock.patch.object(gv, 'govern_sequences', govern_sequences):
            pipeline.seq_govern(out, [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 1}], mode='observe')
        self.assertEqual(seen['env']['ODYS_REMEDIATION_MODE'], 'observe', 'the campaign mode, not the shell')


if __name__ == '__main__':
    unittest.main()
