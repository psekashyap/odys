"""DECISION-EVAL-SEQ-5S-1 (SI3 S3; gates G3, G6): offline unit tests on synthetic and fixture data only.

    python3 -I -B -m unittest discover -s ops/factory/v2/tests -p 'test_v2_decision_eval_seq_5s.py'

  - faithfulness: bound to the 15 s view, every verdict is v1's (same inputs, both evaluators);
  - (a) binding: a sequence on the sealed 5 s view evaluates (v1 refuses it); on neither sealed view, on a 5 s digest
    the record does not seal as ARCHIVED, or with other view bytes than the bound view: refused;
  - (b) grid step: 15 s step == v1 exactly; 5 s step exempts only 5 s grid instants of the view (never decision hits);
  - the v1 files are pinned; summarize accepts only this version's records.
No test here reads a genuine 5 s Factory view.
"""
import copy
import hashlib
import json
import os
import random
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv  # noqa: E402
from v2 import decision_eval_seq as v1, decision_eval_seq_5s as s5  # noqa: E402
import test_v2_decision_eval as tde  # noqa: E402
import test_v2_decision_eval_sequence as tds  # noqa: E402
import test_v2_governance_sequence as tgs  # noqa: E402

oc = gv.oc
REPO = gv.REPO
START = tds.START
V2DIR = os.path.dirname(HERE)
# fields that legitimately differ between a v1 record and a 5 s-version record on identical inputs
VERSION_FIELDS = ('schema', 'evaluator_version', 'view_binding', 'evaluator_v1_pins', 'preregistration', 'evaluator_tool_sha256',
                  'content_sha256')


def view_5s():
    """The synthetic timed view at a 5 s step (same items, three times the metric samples)."""
    v = tds.timed_view()
    for m in v['metrics']:
        m['samples'] = [{'at': tds.iso(START + 5 * k), 'value': k} for k in range(144)]
    v['window']['metrics_from'] = tds.iso(START - 15)
    return v


def sealed(truth, s15, s5_=None, status=None):
    """truth as ViewBoundTruth returns it, for synthetic tests."""
    views = [{'profile': 'FACTORY_72427B7', 'cadence': '15s', 'sha256': s15, 'record_field': 'brainview_sha256'}]
    if s5_ and status == 'ARCHIVED':
        views.append({'profile': 'BRAIN_5S', 'cadence': '5s', 'sha256': s5_, 'record_field': 'brainview_5s_sha256'})
    return dict(truth, brainview_sha256=s15, sealed_views=views,
                dataset_record={'path': '/x/dataset/example-episode.json', 'sha256': '7' * 64,
                                'brainview_5s_status': status or 'UNRECORDED', 'brainview_5s_sha256': s5_, 'note': None})


def strip(rec):
    """A record without the version fields, its truth-access times and its MC tool digests (verdict fields kept)."""
    r = {k: v for k, v in rec.items() if k not in VERSION_FIELDS}
    r = json.loads(json.dumps(r))
    r['truth_access'] = {k: v for k, v in r['truth_access'].items() if k not in ('reader',)}
    r['leakage_post_seal'] = {k: v for k, v in r['leakage_post_seal'].items() if k != 'method'}
    for m in [r['mission_control']] + [x['mission_control'] for x in r['decisions']]:
        m.pop('evaluator_tool_sha256')
    return r


class Base(tds.Base):
    def setUp(self):
        super().setUp()
        self.v5 = view_5s()
        self.v5sha = tds.view_sha(self.v5)
        self.vp5 = os.path.join(self.d, 'x.brainview-5s.json')
        with open(self.vp5, 'wb') as f:
            f.write(bo.canonical_view_bytes(self.v5))

    def both(self, specs, truth, name, view_sha=None, vp=None):
        """(v1 record or Refused, 5 s record or Refused) on the same sequence, view and clock."""
        out = []
        seq = tgs.build_sequence(specs, view_sha=view_sha or self.vsha)
        for mod, tr in ((v1, dict(truth, brainview_sha256=self.vsha)), (s5, truth)):
            w = os.path.join(self.d, '%s-%s' % (name, mod.__name__.rsplit('.', 1)[-1]))
            v1.register_sequence(w, *seq, clock=tde.Clock(1_800_000_000))
            try:
                out.append(mod.evaluate_sequence(w, lambda ep, tr=tr: tr, vp or self.vp, clock=tde.Clock(1_800_000_100)))
            except bs.Refused as e:
                out.append(e)
        return out


class Faithfulness(Base):
    SPECS = [
        [dict(dt=0, leading='h-db', action=('escalate', 'svc-001'), evidence=tds.evidence(tds.PRECISE)),
         dict(dt=30, action=('rollback', 'deployment/svc-001'), evidence=tds.evidence(tds.PRECISE)),
         dict(dt=200, action=None, evidence=tds.evidence(tds.PRECISE))],
        [dict(dt=0, action=None)],
        [dict(dt=0, action=('rollback', 'deployment/svc-001')), dict(dt=60, leading='h-db', action=None)],
        [dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=tds.evidence(['/metrics/4/samples/47'] * 4))],
    ]

    def test_bound_to_15s_every_field_but_the_version_fields_is_v1s(self):
        for i, specs in enumerate(self.SPECS):
            truth = sealed(dict(tde.synthetic_truth(), recovery_verified_at='2026-11-14T10:14:30Z'), self.vsha)
            a, b = self.both(specs, truth, 'f%d' % i)
            self.assertIsInstance(a, dict, a)
            self.assertIsInstance(b, dict, b)
            self.assertEqual(strip(a), strip(b), i)
            self.assertEqual(a['overall'], b['overall'])
            self.assertEqual(b['schema'], s5.SEQ_EVAL_SCHEMA)
            self.assertEqual(b['view_binding']['bound_cadence'], '15s')
            self.assertEqual(b['view_binding']['grid_step_s'], 15.0)
            self.assertEqual(b['view_binding']['sealed_views']['5s']['sha256'], None)
            self.assertTrue(common.verify_stamp(b))
            for m in [b['mission_control']] + [x['mission_control'] for x in b['decisions']]:
                self.assertEqual(de.mc_problems(m), [])
                self.assertEqual(m['evaluator_tool_sha256'], s5.TOOL_SHA256)

    def test_leak_hit_case_is_v1s_too(self):
        """A planted decision-plane leak: both FAIL the leak check identically."""
        truth = sealed(tde.synthetic_truth(), self.vsha)
        specs = [dict(dt=0, action=None, hyps={'h-deploy': {'statement': 'fault applied 2026-11-14T10:10:44Z'}})]
        a, b = self.both(specs, truth, 'leak')
        self.assertIsInstance(a, dict, a)
        self.assertEqual(strip(a), strip(b))
        self.assertIn('2026-11-14T10:10:44Z', a['leakage_post_seal']['decision_hits'])
        self.assertFalse(b['leakage_post_seal']['ok'])
        self.assertEqual((a['overall'], b['overall']), ('FAIL', 'FAIL'))


class Binding(Base):
    def test_5s_bound_sequence_evaluates_and_v1_refuses_it(self):
        truth = sealed(tde.synthetic_truth(), self.vsha, self.v5sha, 'ARCHIVED')
        a, b = self.both([dict(dt=0, action=('rollback', 'deployment/svc-001'))], truth, 'b5', view_sha=self.v5sha, vp=self.vp5)
        self.assertIsInstance(a, bs.Refused)
        self.assertEqual(a.code, 'TRUTH_MISMATCH')
        self.assertIsInstance(b, dict, b)
        vb = b['view_binding']
        self.assertEqual((vb['bound_profile'], vb['bound_cadence'], vb['grid_step_s']), ('BRAIN_5S', '5s', 5.0))
        self.assertEqual(vb['bound_sha256'], self.v5sha)
        self.assertEqual(vb['scanned_view_sha256'], self.v5sha)
        self.assertEqual(vb['sealed_views']['15s']['sha256'], self.vsha)
        self.assertEqual(vb['sealed_views']['5s']['sha256'], self.v5sha)
        self.assertEqual(vb['sealed_views']['5s']['record_status'], 'ARCHIVED')
        self.assertTrue(b['leakage_post_seal']['ok'])
        self.assertIn('5 s scrape grid', b['leakage_post_seal']['method'])

    def test_refusals(self):
        t = tde.synthetic_truth()
        cases = [  # (truth, sequence view sha, supplied view, expected code)
            (sealed(t, self.vsha), self.v5sha, self.vp5, 'TRUTH_MISMATCH'),                        # no 5 s view sealed
            (sealed(t, self.vsha, self.v5sha, 'WITHHELD'), self.v5sha, self.vp5, 'TRUTH_MISMATCH'),  # named, not ARCHIVED
            (sealed(t, self.vsha, '1' * 64, 'ARCHIVED'), self.v5sha, self.vp5, 'TRUTH_MISMATCH'),   # another 5 s digest
            (sealed(t, self.vsha, self.v5sha, 'ARCHIVED'), self.v5sha, self.vp, 'BRAINVIEW_MISMATCH'),  # 15 s bytes scanned
            (sealed(t, self.vsha, self.v5sha, 'ARCHIVED'), self.vsha, self.vp5, 'BRAINVIEW_MISMATCH'),  # 5 s bytes, 15 s seq
        ]
        for i, (truth, vs, vp, code) in enumerate(cases):
            seq = tgs.build_sequence([dict(dt=0, action=None)], view_sha=vs)
            w = os.path.join(self.d, 'r%d' % i)
            v1.register_sequence(w, *seq, clock=self.clock)
            with self.assertRaises(bs.Refused, msg=i) as cm:
                s5.evaluate_sequence(w, lambda ep, truth=truth: truth, vp, clock=self.clock)
            self.assertEqual(cm.exception.code, code, i)
        seq = tgs.build_sequence([dict(dt=0, action=None)], view_sha=self.vsha)
        w = os.path.join(self.d, 'noview')
        v1.register_sequence(w, *seq, clock=self.clock)
        with self.assertRaises(bs.Refused) as cm:
            s5.evaluate_sequence(w, lambda ep: sealed(t, self.vsha), None, clock=self.clock)
        self.assertEqual(cm.exception.code, 'BRAINVIEW_REQUIRED')

    def test_truth_is_read_after_the_gate_only(self):
        seq = tgs.build_sequence([dict(dt=0, action=None)], view_sha=self.v5sha)
        w = os.path.join(self.d, 'g')
        it = v1.register_sequence(w, *seq, clock=self.clock)
        with open(os.path.join(w, 'TRUTH-ACCESS.jsonl'), 'w') as f:
            f.write(json.dumps({'episode_id': it['episode_id'], 'at': 'x', 'at_ts': it['sealed_at_ts'] - 5}) + '\n')

        def loader(ep):
            raise AssertionError('truth loaded')
        with self.assertRaises(bs.Refused) as cm:
            s5.evaluate_sequence(w, loader, self.vp5, clock=self.clock)
        self.assertEqual(cm.exception.code, 'TRUTH_READ_BEFORE_SEAL')


class GridStep(unittest.TestCase):
    WS = '2026-11-14T22:07:39.382846455Z'

    def test_15s_step_is_v1_exactly(self):
        rnd = random.Random(20261115)
        base = bo.ts(self.WS)
        for _ in range(20000):
            off = rnd.choice([rnd.uniform(-60, 900), 15 * rnd.randrange(-4, 60) + rnd.choice([0, 0.0004, -0.0004, 0.0009, 0.0011,
                                                                                               -0.0011, 5, 10])])
            p = bo.iso(base + off)[:23]
            self.assertEqual(s5.grid_aligned(p, self.WS, 15.0), bs._grid_aligned(p, self.WS), p)

    def test_5s_step_exempts_exactly_the_5s_grid(self):
        base = bo.ts(self.WS)
        for k in range(-3, 150):
            p = bo.iso(base + 5 * k)[:23]                    # ms-truncated, as the views store samples
            self.assertTrue(s5.grid_aligned(p, self.WS, 5.0), p)
            self.assertEqual(s5.grid_aligned(p, self.WS, 15.0), k % 3 == 0, p)
            for d in (0.0015, 0.25, 1.0, 2.5, 4.9):
                q = bo.iso(base + 5 * k + d)[:23]
                self.assertFalse(s5.grid_aligned(q, self.WS, 5.0), q)

    def test_leakage_scan_at_15s_equals_v1_and_5s_differs_only_by_grid_points(self):
        base = bo.ts(self.WS)
        insts = {'g15': bo.iso(base + 45), 'g5': bo.iso(base + 50), 'off': bo.iso(base + 52.317)}
        tokens = [('instant_ms', v[:23]) for v in insts.values()] + [('instant', insts['off']), ('id', 'secret-fault-id')]
        view = {'window': {'start': self.WS}, 'logs': [{'at': v[:23] + 'Z'} for v in insts.values()] + [{'msg': insts['off']}]}
        raw = bo.canonical_view_bytes(view)
        sha = hashlib.sha256(raw).hexdigest()
        doc = {'decisions': [{'claim': 'x %s' % insts['g5'][:23]}]}
        ref = bs.leakage_scan(tokens, doc, None, sha, window_start=self.WS, brainview_bytes=raw)
        a = s5.leakage_scan(tokens, doc, sha, self.WS, raw, 15.0)
        self.assertEqual({k: v for k, v in a.items() if k != 'method'}, {k: v for k, v in ref.items() if k != 'method'})
        b = s5.leakage_scan(tokens, doc, sha, self.WS, raw, 5.0)
        self.assertEqual(b['decision_hits'], ref['decision_hits'])           # the decision plane is never exempt
        self.assertEqual(set(b['brainview_grid_aligned']) - set(ref['brainview_grid_aligned']), {insts['g5'][:23]})
        self.assertEqual(set(ref['brainview_hits']) - set(b['brainview_hits']), {insts['g5'][:23]})
        self.assertIn(insts['off'], b['brainview_hits'])
        self.assertIn(insts['off'][:23], b['brainview_hits'])
        with self.assertRaises(bs.Refused):
            s5.leakage_scan(tokens, doc, '0' * 64, self.WS, raw, 5.0)


class GridStepWholeSecond(unittest.TestCase):
    """Whole-second and short-fraction journal instants (instant[:23] keeps the Z). Regression (synthetic times):
    removed_at 2000-01-01T00:46:42Z on the grid of a view starting 00:38:57Z made SEQ-2 NOT_EVALUABLE (SUBSTRATE_ERROR)."""
    WS = '2000-01-01T00:38:57Z'

    def test_every_precision_parses_and_classifies(self):
        cases = [('2000-01-01T00:46:42Z', True, True),           # 31 x 15 s: on both grids
                 ('2000-01-01T00:46:47Z', True, False),          # 5 s grid only
                 ('2000-01-01T00:46:43Z', False, False),         # whole second, off grid
                 ('2000-01-01T00:46:42.5Z', False, False),       # 1 fractional digit
                 ('2000-01-01T00:46:42.67Z', False, False),      # 2 fractional digits
                 ('2000-01-01T00:46:42.000Z', True, True),       # millisecond zeros
                 ('2000-01-01T00:46:42.000315029Z', True, True),  # nanoseconds, millisecond on the grid
                 ('2000-01-01T00:42:42.677315029Z', False, False)]  # nanoseconds (an executor applied_at)
        for inst, on5, on15 in cases:
            p = inst[:23]
            self.assertEqual(s5.grid_aligned(p, self.WS, 5.0), on5, inst)
            self.assertEqual(s5.grid_aligned(p, self.WS, 15.0), on15, inst)
            self.assertEqual(s5.grid_aligned(p, self.WS, 15.0), bs._grid_aligned(p, self.WS), inst)

    def test_scan_whole_second_instant_on_and_off_the_grid(self):
        on, off = '2000-01-01T00:46:42Z', '2000-01-01T00:46:43Z'
        for inst, grid in ((on, True), (off, False)):
            tokens = [('instant', inst), ('instant_ms', inst[:23])]
            raw = bo.canonical_view_bytes({'window': {'start': self.WS}, 'metrics': [{'samples': [{'at': inst, 'value': 1}]}]})
            r = s5.leakage_scan(tokens, {'decisions': []}, hashlib.sha256(raw).hexdigest(), self.WS, raw, 5.0)
            self.assertFalse(r['ok'], inst)                                  # the full-precision instant always counts
            self.assertIn(inst, r['brainview_hits'], inst)
            self.assertEqual(r['brainview_grid_aligned'], [inst] if grid else [], inst)
            r = s5.leakage_scan(tokens[1:], {'decisions': []}, hashlib.sha256(raw).hexdigest(), self.WS, raw, 5.0)
            self.assertEqual(r['ok'], grid, inst)                            # the millisecond token alone: classified
        raw = bo.canonical_view_bytes({'window': {'start': self.WS}, 'logs': [{'msg': 'removed at %s' % on}]})
        r = s5.leakage_scan([('instant', on), ('instant_ms', on[:23])], {'decisions': []}, hashlib.sha256(raw).hexdigest(),
                            self.WS, raw, 5.0)
        self.assertFalse(r['ok'])                                            # review r1 finding 1: a log line counts


class TruthLoader(tde.Base):
    make_store = tde.BaselineAdapter.make_store

    def store(self, **fields):
        sp = self.make_store('f06')
        sc = common.read_json(sp)
        run = os.path.join(sc['store'], sc['scenarios'][0]['run_dir'])
        dp = os.path.join(run, 'dataset', tde.EP['f06'] + '.json')
        d = common.read_json(dp)
        d.update(fields)
        with open(dp, 'w') as f:
            json.dump(d, f)
        return sp, dp, d['brainview_sha256']

    def test_sealed_views_from_the_dataset_record(self):
        sp, dp, s15 = self.store(brainview_5s_sha256='a' * 64, brainview_5s_status='ARCHIVED')
        t = s5.ViewBoundTruth(sp)(tde.EP['f06'])
        self.assertEqual([(v['cadence'], v['sha256']) for v in t['sealed_views']], [('15s', s15), ('5s', 'a' * 64)])
        self.assertEqual(t['dataset_record']['brainview_5s_status'], 'ARCHIVED')

    def test_unarchived_or_inconsistent_5s_fields_seal_no_5s_view(self):
        for f in ({'brainview_5s_status': 'WITHHELD'}, {}, {'brainview_5s_sha256': 'a' * 64, 'brainview_5s_status': 'WITHHELD'},
                  {'brainview_5s_sha256': 'a' * 64}, {'brainview_5s_status': 'ARCHIVED'},
                  {'brainview_5s_sha256': 'not-a-sha', 'brainview_5s_status': 'ARCHIVED'}):
            self.tearDown()
            self.setUp()
            sp, dp, s15 = self.store(**f)
            t = s5.ViewBoundTruth(sp)(tde.EP['f06'])
            self.assertEqual([v['cadence'] for v in t['sealed_views']], ['15s'], f)
            self.assertTrue(t['dataset_record']['note'], f)

    def test_cli_on_the_f06_fixture_bound_to_15s_and_5s(self):
        vp = os.path.join(tde.FX, 'f06', 'brainview.json')
        v15 = common.read_json(vp)
        v5 = copy.deepcopy(v15)
        v5['window']['metrics_from'] = v5['window']['start']               # another view: a different sealed digest
        raw5 = bo.canonical_view_bytes(v5)
        vp5 = os.path.join(self.d, tde.EP['f06'] + '.brainview-5s.json')
        with open(vp5, 'wb') as f:
            f.write(raw5)
        sp, dp, s15 = self.store(brainview_5s_sha256=hashlib.sha256(raw5).hexdigest(), brainview_5s_status='ARCHIVED')
        tool = os.path.join(V2DIR, 'decision_eval_seq_5s.py')
        t0 = oc.ts_epoch('2026-01-01T00:05:20Z')
        recs = []
        for cad, view_sha, view_path in (('15s', s15, vp), ('5s', hashlib.sha256(raw5).hexdigest(), vp5)):
            seq = tgs.build_sequence([dict(dt=0, action=('rollback', 'deployment/svc-001'),
                                           evidence=tds.evidence(['/metrics/0/samples/19'] * 4))],
                                     episode=tde.EP['f06'], view_sha=view_sha, t0=t0)
            root = os.path.join(self.d, 'run-' + cad)
            sd = tgs.write_sequence_dir(os.path.join(root, tde.EP['f06'], 'brain'), *seq)
            gv.govern_sequences(os.path.join(self.d, 'gov-' + cad), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}],
                                write_root=root)
            w = os.path.join(self.d, 'eval-' + cad)
            p = subprocess.run([sys.executable, '-I', '-B', tool, 'evaluate-sequence', '--work', w, '--sequence-dir', sd,
                                '--brainview', view_path, '--scenarios', sp,
                                '--governance-dir', os.path.join(root, tde.EP['f06'], 'governance-seq')], capture_output=True, text=True)
            self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
            row = json.loads(p.stdout)
            self.assertEqual(row['view_binding']['bound_cadence'], cad)
            self.assertEqual(row['first_decision']['diagnosis'], 'MATCH')
            recs.append(os.path.join(w, 'SEQUENCE-EVALUATION.json'))
            # v1 refuses the 5 s-bound sequence by binding, and accepts the 15 s one
            p1 = subprocess.run([sys.executable, '-I', '-B', os.path.join(V2DIR, 'decision_eval_seq.py'), 'evaluate-sequence', '--work',
                                 w + '-v1', '--sequence-dir', sd, '--brainview', view_path, '--scenarios', sp],
                                capture_output=True, text=True)
            self.assertEqual(p1.returncode, 3 if cad == '5s' else 0, p1.stdout + p1.stderr)
        out = os.path.join(self.d, 'SUMMARY.json')
        p = subprocess.run([sys.executable, '-I', '-B', tool, 'summarize', '--out', out] + recs, capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        sm = common.read_json(out)
        self.assertTrue(common.verify_stamp(sm))
        self.assertEqual(sm['schema'], s5.SEQ_SUMMARY_SCHEMA)
        self.assertEqual(sm['bound_views'], {'15s': 1, '5s': 1})
        self.assertEqual([r['view_binding']['bound_cadence'] for r in sm['episodes_detail']], ['15s', '5s'])
        # summarize refuses a v1 record, and v1 summarize refuses a 5 s-version record
        p = subprocess.run([sys.executable, '-I', '-B', tool, 'summarize', '--out', out + '2', os.path.join(self.d, 'eval-15s-v1',
                                                                                                         'SEQUENCE-EVALUATION.json')],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, 3, p.stdout)
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(V2DIR, 'decision_eval_seq.py'), 'summarize', '--out', out + '3',
                            recs[1]], capture_output=True, text=True)
        self.assertEqual(p.returncode, 3, p.stdout)


class Pins(unittest.TestCase):
    def test_v1_pins_are_the_frozen_files(self):
        for n, h in s5.FROZEN_V1.items():
            self.assertEqual(common.sha256_file(os.path.join(V2DIR, n)), h, n)

    def test_an_edited_v1_file_is_refused_at_import(self):
        d = tempfile.mkdtemp(prefix='s5pin-')
        try:
            dst = os.path.join(d, 'v2')
            shutil.copytree(V2DIR, dst, ignore=shutil.ignore_patterns('tests', '__pycache__', 'qualify_calibrations', 'derive_out'))
            with open(os.path.join(dst, 'brain_scorecard.py'), 'a') as f:
                f.write('\n# edited\n')
            p = subprocess.run([sys.executable, '-I', '-B', os.path.join(dst, 'decision_eval_seq_5s.py'), '--help'],
                               capture_output=True, text=True)
            self.assertNotEqual(p.returncode, 0)
            self.assertIn('REFUSED: brain_scorecard.py is not the frozen evaluator v1', p.stdout + p.stderr)
        finally:
            shutil.rmtree(d)

    def test_no_evaluator_v2_import(self):
        with open(os.path.join(V2DIR, 'decision_eval_seq_5s.py')) as f:
            src = f.read()
        self.assertNotIn('decision_eval_seq_v2', src)
        self.assertNotIn('evaluator_v2', src)


if __name__ == '__main__':
    unittest.main()
