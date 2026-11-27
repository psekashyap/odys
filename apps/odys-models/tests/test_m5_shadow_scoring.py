"""M5 shadow scoring through the product path: BrainView -> features.FeatureTable -> runner.score_rows -> models.block
(ArrayBlock) -> FormulaArtifact -> sealed odys.model.score.v1 records. THROWAWAY keys and temporary paths only (the Chain
harness of test_m5_shadow_gate); nothing in the repository is written and no dataset is read.

    ~/odys-venvs/models/bin/python3 -I -B apps/odys-models/tests/test_m5_shadow_scoring.py

Views: deterministic SYNTHETIC 5 s views (tests/synthetic.py) always; and, when present on this host, the sealed Factory
V2 5 s Brain-safe views of the dual-cadence qualification pack (REPLAY, `BRAIN_5S`; each file's sha256 is checked against
the pack's BRAIN-INDEX.json; its evaluator side is never opened). ODYS_M5_REAL_VIEWS=n limits how many (default 3).

Every M5 row the runner scores or abstains on is compared with the INDEPENDENT standard-library reference of the
M5-COMPUTATIONAL-REFERENCE-20261123 package (reference.py, never an ODYS import), fed the very feature values the runner's
own FeatureTable computed: status and score must agree on every row the model decides; every other row must be
abstained by a runner gate. Then: window numbering and order, D01/D02 selection, provenance on the record, no threshold,
and fail-closed behaviour.

What this cannot show: that live feature generation reproduces the training-time feature values, or that these windows
are distributed like the Day 9 training windows. That needs the authentic training outputs, which do not exist.
"""
import json
import math
import os
import sys
import tempfile
import unittest
from fractions import Fraction as F

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import test_m5_parity_gate as G  # noqa: E402  (puts the app on sys.path)
import test_m5_shadow_gate as S  # noqa: E402
import synthetic  # noqa: E402
from odys_models import brainview, common, features, parity, runner  # noqa: E402

REF_DIR = os.path.expanduser('~/odys-inbox/m5-computational-reference/x-20261124/M5-COMPUTATIONAL-REFERENCE-20261123')
PACK = os.path.expanduser('~/odys-work/dual-cadence-qual/c/pack-s4-exact/brain')
REAL_N = int(os.environ.get('ODYS_M5_REAL_VIEWS', '3'))
M5 = ('M5-D01', 'M5-D02')
DET = {'M5-D01': 'D01', 'M5-D02': 'D02'}
# adapter status -> the runner's NOT_SCOREABLE reason (scoring.ODYS_CODE and runner.MODEL_STATUS_REASON)
REF_TO_RUNNER = {'NOT_SCORED_WINDOW_BEFORE_7': 'INSUFFICIENT_HISTORY', 'MISSING_CAUSAL_CONTEXT': 'INSUFFICIENT_HISTORY',
                 'INVALID_SERIES': 'INSUFFICIENT_HISTORY', 'NO_EVIDENCE': 'MISSING_FEATURES'}
WINDOW_NS = 15 * 10 ** 9


def _reference():
    if not os.path.isfile(os.path.join(REF_DIR, 'reference.py')):
        return None
    sys.path.insert(0, REF_DIR)
    try:
        import reference
    finally:
        sys.path.remove(REF_DIR)
    with open(os.path.join(REF_DIR, 'MODEL-SPECS.json')) as fh:
        specs = json.load(fh)
    with open(os.path.join(REF_DIR, 'INPUTS.json')) as fh:
        schema = json.load(fh)['features']
    return reference, specs, schema


REF = _reference()
NEEDS_REF = unittest.skipUnless(REF is not None, 'the extracted reference package is not at %s' % REF_DIR)


def real_views():
    try:
        idx = common.read_json(os.path.join(PACK, 'BRAIN-INDEX.json'))
    except OSError:
        return []
    out = []
    for e in sorted(idx['episodes'], key=lambda e: e['episode_id'])[:REAL_N]:
        b5 = e['brainview_5s']
        out.append((os.path.join(PACK, b5['file']), b5['brainview_5s_sha256'], e['episode_id'], idx['data_state']))
    return out


@S.NEEDS_RUNTIME
class Scoring(S.ChainBase):
    """After a key ceremony (throwaway key), with the shadow computational adoption in place."""

    def setUp(self):
        super().setUp()
        self.adopt()

    def context(self, m5_only=True):
        ctx = runner.Context()
        if m5_only:
            ctx.specs = {k: v for k, v in ctx.specs.items() if k in M5}
        return ctx

    def score_view(self, ctx, path=None, doc=None, ref=None, data_state='SYNTHETIC'):
        if doc is not None:
            path = os.path.join(self.d, 'view.json')
            G.write(path, json.dumps(doc))
        view = brainview.View(path, ref)
        obs = runner.run_view(ctx, path, None, ref, data_state, write=False, view=view)
        return view, obs, [(fr, rec) for fr, rec in obs['_records']]

    def check_records(self, ctx, view, obs, pairs):
        """Numbering, order, provenance, thresholds and the independent reference, for every M5 record of one view."""
        self.assertEqual(obs['mode'], 'SHADOW')
        ft = features.FeatureTable(view, ctx.names)
        ref_ep = runner._ref(None, view) if obs['episode_ref'] is None else obs['episode_ref']
        summary = {}
        for sid in M5:
            spec = ctx.specs[sid]
            self.assertEqual(spec.min_window_index, 7, 'the fitted warm-up: windows 1..6, scoring from window 7')
            recs = [(fr, rec) for fr, rec in pairs if rec['stream']['stream_id'] == sid]
            self.assertTrue(recs, sid)
            got, gated = {}, 0
            for fr, rec in recs:
                self.assertEqual(rec['mode'], 'SHADOW')
                self.assertFalse(rec['threshold']['defined'])
                self.assertEqual(common.check(rec), [], rec['score_id'])
                if fr['subject']['kind'] != 'SERVICE':
                    self.assertEqual(rec['status'], 'NOT_SCOREABLE')
                    continue
                w, svc = fr['window']['index'], fr['subject']['id']
                # 15 s windows from the view start, numbered from 0; the record's window is that window
                self.assertEqual(common.parse_ts_ns(fr['window']['from']), view.start_ns + w * WINDOW_NS)
                self.assertEqual(common.parse_ts_ns(fr['window']['to']), view.start_ns + (w + 1) * WINDOW_NS)
                self.assertEqual([f['name'] for f in fr['features']], list(spec.features), 'the feature record carries exactly this detector\'s features, in order')
                cells = ft.row(svc, spec.features, w)
                for f, c in zip(fr['features'], cells):
                    self.assertEqual(f['value'], c.value, (sid, svc, w, f['name']))
                if rec['status'] == 'SCORED':
                    self.assertGreaterEqual(w, 7, 'no score before window 7')
                    self.assertEqual(rec['verdict'], 'NO_THRESHOLD')
                    pe = rec.get('parity_evidence')
                    self.assertIsNotNone(pe, 'a shadow computational score names its class on the record')
                    self.assertEqual((pe['class'], pe['historical_golden_parity'], pe['scope']), (parity.M5_SC_CLASS, False, 'SHADOW_ONLY'))
                    self.assertTrue(any(x.startswith('TRAINING_WINDOW_ALIGNMENT_UNVERIFIED:') for x in pe['limitations']))
                else:
                    self.assertNotIn('parity_evidence', rec)
                    self.assertIsNone(rec['verdict'])
                got[(svc, w)] = (rec['status'], rec['score'], rec['not_scoreable']['reason'] if rec['not_scoreable'] else None,
                                 any(f['missing_reason'] == 'STALE_SOURCE' for f in fr['features']),
                                 sum(1 for f in fr['features'] if f['missing']))
            # the windows the runner emits for a service are consecutive, from its first sample's window to the last
            for svc in view.services:
                ws = sorted(w for s, w in got if s == svc)
                if ws:
                    self.assertEqual(ws, list(range(ws[0], ws[-1] + 1)), (sid, svc))
            if REF is not None:
                reference, specs, schema = REF
                rows = []
                for svc in view.services:
                    for w in ft.windows:
                        vals = {n: c.value for n, c in zip(spec.features, ft.row(svc, spec.features, w))}
                        rows.append({'episode': ref_ep, 'service': svc, 'window_index': w,
                                     'values': [vals.get(c) if c in vals else None for c in schema]})
                expect = {(r['service'], r['window_index']): r for r in
                          reference.run_case({'id': 'view', 'detector': DET[sid], 'rows': rows}, specs['detectors'][DET[sid]], schema)}
                scored = partial = 0
                for k, (st, score, reason, stale, n_missing) in got.items():
                    e, w = expect[k], k[1]
                    if w < 7:                                         # the warm-up, pinned: never scored, always this reason
                        self.assertEqual((st, reason), ('NOT_SCOREABLE', 'INSUFFICIENT_HISTORY'), (sid, k))
                    if st == 'SCORED':
                        self.assertEqual(e['status'], 'SCORED', (sid, k))
                        self.assertLessEqual(abs(score - float(F(e['score_exact']))), parity.M5_SC_TOL, (sid, k))
                        scored += 1
                        partial += n_missing > 0                      # scored with some features missing (they add 0)
                    elif reason == 'STALE_SOURCE':
                        # the one runner gate allowed to stop a row the model would decide: the freshness rule, and the
                        # feature record must show the stale feature
                        self.assertTrue(stale, (sid, k))
                        gated += 1
                    else:                                             # otherwise the model's own abstention, exactly
                        self.assertNotEqual(e['status'], 'SCORED', 'the runner abstained (%s) where the reference scores: %r' % (reason, (sid, k)))
                        self.assertEqual(reason, REF_TO_RUNNER[e['status']], (sid, k, e['status']))
                summary[sid] = {'rows': len(got), 'scored': scored, 'gated': gated, 'scored_with_missing_features': partial}
        return summary

    def test_synthetic_5s_views_score_exactly_as_the_reference(self):
        ctx = self.context()
        for sid in M5:
            self.assertTrue(ctx.parity[sid][0], ctx.parity[sid][2])
        cases = {'steady': {}, 'a pod restart and a scrape gap': {'reset_s': 200.0, 'gap_s': (400.0, 430.0)},
                 'a late service': {'late_service_s': 100.0}, 'pre-roll (RC-4)': {'preroll_s': 15.0}}
        for name, kw in cases.items():
            with self.subTest(name):
                view, obs, pairs = self.score_view(ctx, doc=synthetic.view(interval_s=5.0, n_services=3, **kw))
                summary = self.check_records(ctx, view, obs, pairs)
                if REF is not None:
                    for sid in M5:
                        self.assertGreater(summary[sid]['scored'], 0, (name, sid, summary))

    @NEEDS_REF
    def test_the_detectors_are_not_interchangeable(self):
        """D01 and D02 select different features and coefficients: the D02 reference does not reproduce the D01 scores."""
        reference, specs, schema = REF
        ctx = self.context()
        view, obs, pairs = self.score_view(ctx, doc=synthetic.view(interval_s=5.0, n_services=3))
        ft = features.FeatureTable(view, ctx.names)
        d01 = {(fr['subject']['id'], fr['window']['index']): rec['score'] for fr, rec in pairs
               if rec['stream']['stream_id'] == 'M5-D01' and rec['status'] == 'SCORED'}
        spec2 = ctx.specs['M5-D02']
        rows = [{'episode': runner._ref(None, view), 'service': svc, 'window_index': w,
                 'values': [dict(zip(spec2.features, [c.value for c in ft.row(svc, spec2.features, w)])).get(c) for c in schema]}
                for svc in view.services for w in ft.windows]
        other = {(r['service'], r['window_index']): r for r in reference.run_case({'id': 'x', 'detector': 'D02', 'rows': rows}, specs['detectors']['D02'], schema)}
        differ = [k for k, s in d01.items() if other[k]['score_exact'] is None or abs(s - float(F(other[k]['score_exact']))) > parity.M5_SC_TOL]
        self.assertTrue(d01)
        self.assertGreater(len(differ), len(d01) // 2)

    def test_other_streams_carry_no_evidence_class(self):
        ctx = self.context(m5_only=False)
        view, obs, pairs = self.score_view(ctx, doc=synthetic.view(interval_s=5.0, n_services=2, duration_s=300))
        for fr, rec in pairs:
            if rec['stream']['stream_id'] not in M5:
                self.assertNotIn('parity_evidence', rec)
        self.assertTrue(any(rec['stream']['stream_id'] == 'M1' and rec['status'] == 'SCORED' for _, rec in pairs))

    def test_a_new_m5_score_requires_its_evidence_class(self):
        """The producer never emits an M5 SCORED record without parity_evidence: under any other gate result (a golden-style
        PASS included) the row abstains with GOLDEN_VECTOR_PARITY_UNVERIFIED. M1-M4 are not affected."""
        ctx = self.context(m5_only=False)
        view, obs, pairs = self.score_view(ctx, doc=synthetic.view(interval_s=5.0, n_services=2, duration_s=300))
        for sid in M5 + ('M1',):
            fr, rec = next((fr, rec) for fr, rec in pairs if rec['stream']['stream_id'] == sid and rec['status'] == 'SCORED')
            spec, w = ctx.specs[sid], fr['window']['index']
            args = (ctx, spec, fr, w, 'SYNTHETIC', 'SCORED', 0.5, None, None, rec['runtime']['started_at'], 1.0, rec['produced_at'])
            saved = ctx.parity[sid]
            for name, gate in (('a golden-style PASS', (True, None, 'PASS n=1 max_abs_diff=0.0 tol=x')), ('the gate result as computed', saved)):
                with self.subTest(sid, gate=name):
                    ctx.parity[sid] = gate
                    out = runner.score_record(*args)
                    self.assertEqual(common.check(out), [])
                    if sid == 'M1' or gate is saved:
                        self.assertEqual(out['status'], 'SCORED')
                        self.assertEqual('parity_evidence' in out, sid in M5)
                    else:
                        self.assertEqual((out['status'], out['score'], out['verdict']), ('NOT_SCOREABLE', None, None))
                        self.assertEqual(out['not_scoreable']['reason'], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')
                        self.assertNotIn('parity_evidence', out)
            ctx.parity[sid] = saved

    def test_fail_closed(self):
        doc = synthetic.view(interval_s=5.0, n_services=2, duration_s=300)
        # 1. no adoption: the shipped state abstains, golden parity unverified, no evidence class anywhere
        os.remove(parity.M5_SC_ADOPTION_FILE)
        ctx = self.context()
        _, obs, pairs = self.score_view(ctx, doc=doc)
        for sid in M5:
            self.assertEqual(obs['streams'][sid]['status_counts']['SCORED'], 0)
        self.assertTrue(all(rec['not_scoreable']['reason'] == 'GOLDEN_VECTOR_PARITY_UNVERIFIED' and 'parity_evidence' not in rec for _, rec in pairs))
        # 2. adopted, then the evidence changes after the start: score() re-checks the chain and every row abstains
        self.adopt()
        ctx = self.context()
        p = os.path.join(parity.M5_SC_DIR, 'wrapper-result.json')
        G.write(p, G.read(p) + b' ')
        _, obs, pairs = self.score_view(ctx, doc=doc)
        for sid in M5:
            self.assertEqual(obs['streams'][sid]['status_counts']['SCORED'], 0, obs['streams'][sid])
        self.assertTrue(all(rec['status'] == 'NOT_SCOREABLE' for _, rec in pairs))
        self.assertIn('INFERENCE_ERROR', {rec['not_scoreable']['reason'] for _, rec in pairs})
        # 3. a 15 s view: the within-window features cannot be computed, the streams abstain for the whole view
        G.write(p, G.read(p)[:-1])
        ctx = self.context()
        _, obs, pairs = self.score_view(ctx, doc=synthetic.view(interval_s=15.0, n_services=2, duration_s=300))
        for sid in M5:
            self.assertEqual(obs['streams'][sid]['status_counts']['SCORED'], 0)
        self.assertIn('FEATURE_CADENCE_MISMATCH', {rec['not_scoreable']['reason'] for _, rec in pairs})

    @unittest.skipUnless(real_views(), 'the sealed Factory 5 s views are not on this host (%s)' % PACK)
    def test_sealed_factory_5s_views(self):
        ctx = self.context()
        report = {}
        for path, want, ep, state in real_views():
            with self.subTest(ep):
                self.assertEqual(common.sha256_file(path), want, 'the sealed view is the indexed one')
                view, obs, pairs = self.score_view(ctx, path=path, ref=ep, data_state=state)
                self.assertEqual(view.sample_interval_s, 5.0)
                report[ep] = self.check_records(ctx, view, obs, pairs)
                for sid in M5:
                    if REF is not None:
                        self.assertGreater(report[ep][sid]['scored'], 0, (ep, sid))
                        self.assertGreater(report[ep][sid]['scored_with_missing_features'], 0, 'partly missing inputs are exercised')
                report[ep]['reasons'] = {sid: obs['streams'][sid]['reasons'] for sid in M5}
        print('\nSEALED-5S %s' % json.dumps(report, sort_keys=True))


    @unittest.skipUnless(os.path.isfile(S.PACKAGE), 'the approved reference archive is not at %s' % S.PACKAGE)
    def test_the_operator_check_names_the_entries_and_refuses_a_wrong_record(self):
        import contextlib
        import io
        import m5_parity
        fake = os.path.join(self.d, 'not-the-package.tar.gz')
        G.write(fake, b'synthetic')
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                m5_parity.main(['shadow-check'])                         # the package must be named and re-hashed
            self.assertEqual(m5_parity.main(['shadow-check', '--package', fake]), 3)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(m5_parity.main(['shadow-check', '--package', S.PACKAGE]), 0)
        for sid in M5:
            self.assertIn('%s: entry_sha256 %s' % (sid, S.h(parity.m5_sc_entry(self.b[sid]))), out.getvalue())
        wrong = os.path.join(self.d, 'draft.json')
        G.write(wrong, self.record(streams={'M5-D01': {'entry_sha256': 'e' * 64}}))
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(m5_parity.main(['shadow-check', '--package', S.PACKAGE, '--adoption', wrong]), 3)
            G.write(wrong, self.record(scope='PRODUCTION'))
            self.assertEqual(m5_parity.main(['shadow-check', '--package', S.PACKAGE, '--adoption', wrong]), 3)
            G.write(wrong, self.record())
            self.assertEqual(m5_parity.main(['shadow-check', '--package', S.PACKAGE, '--adoption', wrong]), 0)


if __name__ == '__main__':
    unittest.main(verbosity=1)
