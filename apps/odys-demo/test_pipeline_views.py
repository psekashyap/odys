"""pipeline.py run-seq: view selection and the evaluator wiring (stdlib only; synthetic packs, no Brain or model run).

    python3 -I -B -m unittest discover -s apps/odys-demo -p 'test_*.py'
"""
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest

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

    def run_side(self, pack):
        calls, real = [], pipeline.heavy

        def fake(args, log):
            calls.append(args)
            return 1, 0.0
        pipeline.heavy = fake
        try:
            out = os.path.join(os.path.dirname(pack.root), 'run-' + os.path.basename(pack.root))
            rows = pipeline.seq_brain_side(pack.root, out, set(), '0' * 40)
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

    def run_eval(self, eval_rc=0, scenarios=True, rows=None, blinding='NON_BLIND'):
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
            return (eval_rc if args[4] == 'episode' else 0), 0.0
        pipeline.heavy = fake
        try:
            ev = pipeline.seq_evaluate(p.root, out, rows, blinding)
        finally:
            pipeline.heavy = real
        return calls, p, out, ev

    def test_episode_then_campaign(self):
        calls, p, out, (ev, camp) = self.run_eval()
        self.assertEqual(calls, [[pipeline.PY, '-I', '-B', 'ops/factory/v2/decision_eval.py', 'episode', os.path.join(out, EP),
                                  '--evidence', p.root],
                                 [pipeline.PY, '-I', '-B', 'ops/factory/v2/decision_eval.py', 'campaign', out]])
        self.assertEqual((ev, camp), ({'evaluated': 1}, os.path.join(out, 'CAMPAIGN-SCORECARD.json')))

    def test_a_blind_request_is_the_evaluator_s_to_grant(self):
        calls, p, out, (ev, camp) = self.run_eval(blinding='BLIND_CANDIDATE')
        self.assertEqual(calls[0][-1], '--request-blind')
        self.assertNotIn('--request-blind', calls[-1])

    def test_a_failed_episode_is_not_counted(self):
        calls, p, out, (ev, camp) = self.run_eval(eval_rc=3)
        self.assertEqual(ev, {'evaluated': 0})
        self.assertEqual(calls[-1][4], 'campaign')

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
    """run-seq --append: `odys run` adds each sealed episode to its campaign's run after the episode ends."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-append-')
        self.real = pipeline.heavy
        pipeline.heavy = lambda args, log: (1, 0.0)

    def tearDown(self):
        pipeline.heavy = self.real
        shutil.rmtree(self.d)

    def test_append_adds_each_episode_once_and_keeps_the_earlier_rows(self):
        p = Pack(os.path.join(self.d, 'p'))
        ep2 = 'ep-000000000000000000b2'
        v = b'{"second": 1}'
        with open(os.path.join(p.root, 'brain', ep2 + '.brainview.json'), 'wb') as f:
            f.write(v)
        ix_path = os.path.join(p.root, 'brain', 'BRAIN-INDEX.json')
        with open(ix_path) as f:
            ix = json.load(f)
        ix['episodes'].append({'episode_id': ep2, 'file': ep2 + '.brainview.json', 'brainview_sha256': sha(v), 'bytes': len(v),
                               'leakage_precheck': 'PASS'})
        with open(ix_path, 'w') as f:
            json.dump(ix, f)
        out = os.path.join(self.d, 'run')
        with self.assertRaisesRegex(SystemExit, '--append adds the --only episodes'):
            pipeline.run_seq(p.root, out, set(), 'NON_BLIND', append=True)
        pipeline.run_seq(p.root, out, {EP}, 'NON_BLIND', append=True)
        marker = os.path.join(out, EP, 'models.log.kept')
        open(marker, 'w').close()
        pipeline.run_seq(p.root, out, {ep2}, 'NON_BLIND', append=True)
        with open(os.path.join(out, 'SUMMARY.brain.json')) as f:
            brain = json.load(f)
        self.assertEqual([r['episode_id'] for r in brain['episodes']], [EP, ep2], 'the earlier row is kept')
        self.assertEqual(set(brain['views']), {EP, ep2})
        self.assertTrue(os.path.exists(marker), "the earlier episode's outputs are not touched")
        with self.assertRaisesRegex(SystemExit, 'already holds ' + EP):
            pipeline.run_seq(p.root, out, {EP}, 'NON_BLIND', append=True)
        with self.assertRaisesRegex(SystemExit, 'not empty'):
            pipeline.run_seq(p.root, out, {EP}, 'NON_BLIND')


if __name__ == '__main__':
    unittest.main()
