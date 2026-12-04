"""SI3 S2: run-seq view selection (stdlib only; synthetic packs, no Brain or model run).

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
                for entry in (lambda o: pipeline.run_seq(p.root, o, set(), 'NON_BLIND'), lambda o: pipeline.run(p.root, o, set())):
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

    def test_legacy_run_refuses_a_non_replay_pack_and_keeps_replay_unchanged(self):
        calls = []
        real = pipeline.heavy
        pipeline.heavy = lambda args, log: calls.append(args) or (1, 0.0)
        try:
            for ds in ('SYNTHETIC', 'LIVE'):
                p = Pack(os.path.join(self.d, 'legacy-' + ds), data_state=ds)
                out = os.path.join(self.d, 'run-legacy-' + ds)
                with self.assertRaises(SystemExit) as cm:
                    pipeline.run(p.root, out, set())
                self.assertIn(ds, str(cm.exception))
                self.assertFalse(os.path.exists(out))
            self.assertEqual(calls, [])
            p = Pack(os.path.join(self.d, 'legacy-REPLAY'))
            out = os.path.join(self.d, 'run-legacy-REPLAY')
            pipeline.run(p.root, out, set())
        finally:
            pipeline.heavy = real
        self.assertEqual([c[3] for c in calls], ['apps/odys-models/score.py', 'apps/odys-brain/brain.py', 'apps/odys-brain/brain.py'])
        self.assertFalse([c for c in calls if '--data-state' in c])     # the run-2 command lines are unchanged
        with open(os.path.join(out, 'SUMMARY.brain.json')) as f:
            self.assertEqual(json.load(f)['data_state'], 'REPLAY')

    def test_refused_5s_runs_nothing(self):
        p = Pack(os.path.join(self.d, 'px'), five={'brainview_5s_sha256': '0' * 64})
        calls, rows, out = self.run_side(p)
        self.assertEqual(calls, [])
        self.assertTrue(rows[0]['contract_problems'])


class LeakV2Wiring(unittest.TestCase):
    """LEAK-VERDICT-V2: after each written sequence evaluation, run-seq runs the V2 verdict on the same view, scenarios and
    governance directory; the evaluator command line is unchanged; a failed evaluation gets no V2 run."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='pipe-leakv2-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def run_eval(self, five, eval_rc=0):
        p = Pack(os.path.join(self.d, 'p'), five={} if five else None)
        os.makedirs(os.path.join(p.root, 'evaluator'))
        scen = os.path.join(p.root, 'evaluator', 'SCENARIOS.json')
        with open(scen, 'w') as f:
            f.write('{}')
        out = os.path.join(self.d, 'run')
        os.makedirs(os.path.join(out, EP, 'eval-seq'))
        view = pipeline.select_view(p.root, p.entry)[1]
        rows = [{'episode_id': EP, 'contract_problems': [], 'n_decisions': 1, 'view': view}]
        calls, real = [], pipeline.heavy

        def fake(args, log):
            calls.append(args)
            if 'evaluate-sequence' in args and eval_rc == 0:
                open(os.path.join(out, EP, 'eval-seq', 'SEQUENCE-EVALUATION.json'), 'w').close()
            if 'verdict' in args:
                open(os.path.join(out, EP, 'eval-seq', 'POST-SEAL-LEAKAGE.v2.json'), 'w').close()
            return (eval_rc if 'evaluate-sequence' in args else 0), 0.0
        pipeline.heavy = fake
        try:
            pipeline.seq_evaluate(p.root, out, rows)
        finally:
            pipeline.heavy = real
        return calls, p, out, scen

    def test_v2_runs_on_the_view_the_evaluation_used(self):
        for five in (False, True):
            calls, p, out, scen = self.run_eval(five)
            view = os.path.join(p.root, 'brain', EP + ('.brainview-5s.json' if five else '.brainview.json'))
            tool = 'ops/factory/v2/decision_eval_seq_5s.py' if five else 'ops/factory/v2/decision_eval_seq.py'
            w, gov = os.path.join(out, EP, 'eval-seq'), os.path.join(out, EP, 'governance-seq')
            self.assertEqual(calls[0], [pipeline.PY, '-I', '-B', tool, 'evaluate-sequence', '--work', w, '--sequence-dir',
                                        os.path.join(out, EP, 'brain'), '--brainview', view, '--scenarios', scen, '--governance-dir', gov])
            self.assertEqual(calls[1], [pipeline.PY, '-I', '-B', 'ops/factory/v2/post_seal_leakage_v2.py', 'verdict', '--work', w,
                                        '--brainview', view, '--scenarios', scen, '--governance-dir', gov,
                                        '--governance-ledger', os.path.join(out, '_governance', 'GOVERNANCE-LEDGER.jsonl')])
            self.assertEqual(calls[-1][3:7], ['ops/factory/v2/post_seal_leakage_v2.py', 'summarize', '--out',
                                              os.path.join(out, 'evaluator', 'POST-SEAL-LEAKAGE-SUMMARY.v2.json')])
            self.assertEqual(calls[-1][7:], [os.path.join(w, 'POST-SEAL-LEAKAGE.v2.json')])
            shutil.rmtree(p.root)
            shutil.rmtree(out)

    def test_no_v2_without_a_written_evaluation(self):
        calls, p, out, scen = self.run_eval(True, eval_rc=3)
        self.assertFalse([c for c in calls if 'post_seal_leakage_v2.py' in ' '.join(c)])


if __name__ == '__main__':
    unittest.main()
