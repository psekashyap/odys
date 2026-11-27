"""SI3 G7: DPRIME-ACCEPT-1 on synthetic sealed episodes (stdlib + the zstd CLI).

    python3 -I -B -m unittest discover -s apps/odys-demo -p 'test_*.py'
"""
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import dprime_acceptance as da  # noqa: E402
import telemetry_acceptance_dprime as dp  # noqa: E402
import test_telemetry_acceptance_dprime as tdp  # noqa: E402


def sha(b):
    return hashlib.sha256(b).hexdigest()


def episode(d, world=None, tamper=None):
    """A sealed-shape episode: archive dir (archive.tar.zst, archive.sha256, COMPLETE), dataset record, capture file."""
    v, rec, sc = (world or tdp.healthy()).build()
    view_b = json.dumps(dict(v, schema_version='arena.brainview.v1', logs=[], traces=[])).encode()
    rec_b = json.dumps(dict(rec, metrics_from=tdp.MF, schema='arena.episodeharness.observation.brain-metrics-5s.v1')).encode()
    man = {'entries': [{'path': da.MEMBER_VIEW, 'class': 'BRAIN', 'size': len(view_b), 'sha256': sha(view_b)},
                       {'path': da.MEMBER_RECORD, 'class': 'EVALUATOR', 'size': len(rec_b),
                        'sha256': sha(rec_b + (b' ' if tamper == 'record' else b''))}]}
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode='w') as tf:
        for name, b in (('manifest.json', json.dumps(man).encode()), (da.MEMBER_VIEW, view_b), (da.MEMBER_RECORD, rec_b)):
            ti = tarfile.TarInfo(name)
            ti.size = len(b)
            tf.addfile(ti, io.BytesIO(b))
    z = subprocess.run(['zstd', '-q', '-c'], input=buf.getvalue(), capture_output=True, check=True).stdout
    ad = os.path.join(d, 'archive')
    os.makedirs(ad)
    with open(os.path.join(ad, 'archive.tar.zst'), 'wb') as fh:
        fh.write(z)
    a = sha(z)
    with open(os.path.join(ad, 'archive.sha256'), 'w') as fh:
        fh.write(('0' * 64 if tamper == 'archive' else a) + '  archive.tar.zst\n')
    with open(os.path.join(ad, 'COMPLETE'), 'w') as fh:
        json.dump({'archive_sha256': a}, fh)
    ds = {'episode_id': 'ep-x', 'archive_sha256': a, 'brainview_5s_status': 'WITHHELD' if tamper == 'status' else 'ARCHIVED',
          'brainview_5s_sha256': '1' * 64 if tamper == 'view' else sha(view_b)}
    dsp = os.path.join(d, 'dataset.json')
    with open(dsp, 'w') as fh:
        json.dump(ds, fh)
    res = [{'metric': dict(x['metric']), 'values': x['values']} for x in sc['result']]
    if tamper == 'capture-drop':
        res = [x for x in res if x['metric'].get('__name__') != 'downstream_calls_total']
    cap = os.path.join(d, 'RUN.raw.json')
    with open(cap, 'w') as fh:
        json.dump({'time': tdp.END_MS / 1000.0, 'query': sc['query'].replace('[75000ms]', '[%dms]' % (tdp.END_MS - tdp.MF_MS)),
                   'resp': {'status': 'success', 'data': {'resultType': 'matrix', 'result': res}}}, fh)
    return ad, dsp, cap


class DPrimeAccept(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='dpacc-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_prospective_episode_without_capture_is_not_evaluable_never_pass(self):
        ad, dsp, _ = episode(self.d)
        r = da.assess(ad, dsp)
        self.assertEqual(r['verdict'], 'NOT_EVALUABLE_DPRIME_1')
        self.assertFalse(r['evaluable'])
        self.assertFalse(r['pass'])
        self.assertIn('not an archive member', r['reason'])
        self.assertIsNone(r['inputs']['scrapes'])
        self.assertEqual(r['frozen_rule_d']['verdict'], 'NOT_VERIFIED')        # frozen D reported beside, unchanged
        self.assertEqual(r['frozen_rule_d']['sha256'], dp.FROZEN_SHA256)
        self.assertTrue(r['inputs']['record_grid']['all_on_grid'])              # the archived record is a range read
        self.assertEqual((r['rule'], r['preregistration']['commit']), ('D-PRIME-1', 'ae3e06ab'))

    def test_with_the_external_capture_the_rule_runs(self):
        ad, dsp, cap = episode(self.d)
        r = da.assess(ad, dsp, cap, controls=True)
        self.assertEqual(r['verdict'], 'GENUINE_5S_VERIFIED_DPRIME_1')
        self.assertTrue(r['pass'])
        self.assertEqual(r['inputs']['scrapes']['origin'], 'EXTERNAL_NOT_ARCHIVED')
        self.assertTrue(r['controls_valid'])
        for k in ('N1', 'N1b', 'N2a', 'N3'):
            self.assertGreater(r['controls'][k]['constructed'], 0, k)
            self.assertEqual(r['controls'][k]['failed'], r['controls'][k]['constructed'], k)
        for k in ('archive_sha256', 'view_sha256', 'record_member_sha256', 'dataset_record_sha256'):
            self.assertEqual(len(r['inputs'][k]), 64)

    def test_capture_without_the_raw_series_is_not_verified(self):
        ad, dsp, cap = episode(self.d, tamper='capture-drop')
        r = da.assess(ad, dsp, cap)
        self.assertEqual(r['verdict'], 'NOT_VERIFIED_DPRIME_1')
        self.assertFalse(r['pass'])
        self.assertIn('D1_RAW_ABSENT', r['failure_codes'])

    def test_integrity_refusals_are_never_verdicts(self):
        for t in ('record', 'archive', 'status', 'view'):
            d = os.path.join(self.d, t)
            os.makedirs(d)
            ad, dsp, cap = episode(d, tamper=t)
            with self.assertRaises(da.Refused, msg=t):
                da.assess(ad, dsp, cap)

    def test_exact_verdict_matching(self):
        self.assertTrue(da.is_pass('GENUINE_5S_VERIFIED_DPRIME_1'))
        for v in ('GENUINE_5S_VERIFIED', 'GENUINE_5S_VERIFIED_DPRIME_1 ', 'GENUINE_5S_VERIFIED_DPRIME_10', 'NOT_EVALUABLE_DPRIME_1',
                  'NOT_VERIFIED_DPRIME_1', 'genuine_5s_verified_dprime_1', None, ''):
            self.assertFalse(da.is_pass(v), v)
        self.assertTrue(da.VERDICT_OK.startswith('GENUINE_5S_VERIFIED'))      # why matching is exact, never by prefix
        for a in da.VERDICTS:
            for b in da.VERDICTS:
                if a != b:
                    self.assertFalse(b.startswith(a), (a, b))

    def test_the_rule_files_are_pinned(self):
        tmp = os.path.join(self.d, 'demo')
        os.makedirs(tmp)
        for n in ('dprime_acceptance.py', 'telemetry_acceptance.py', 'telemetry_acceptance_dprime.py', 'dprime_retro.py'):
            shutil.copy(os.path.join(HERE, n), tmp)
        with open(os.path.join(tmp, 'telemetry_acceptance_dprime.py'), 'a') as fh:
            fh.write('\n# edited\n')
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(tmp, 'dprime_acceptance.py'), '--help'], capture_output=True, text=True)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn('REFUSED: telemetry_acceptance_dprime.py is not the pinned rule file', p.stdout + p.stderr)

    def test_batch_prospective_and_retrospective(self):
        store = os.path.join(self.d, 'store')
        caps = {}
        for ep in ('ep-a', 'ep-b'):
            tmp = os.path.join(self.d, 'tmp-' + ep)
            os.makedirs(tmp)
            ad, dsp, cap = episode(tmp)
            run = os.path.join(store, 'runs', ep)
            os.makedirs(os.path.join(run, 'archive', 'episodes'))
            os.makedirs(os.path.join(run, 'dataset'))
            shutil.move(ad, os.path.join(run, 'archive', 'episodes', ep))
            shutil.move(dsp, os.path.join(run, 'dataset', ep + '.json'))
            caps[ep] = cap
        scp = os.path.join(self.d, 'SCENARIOS.json')
        with open(scp, 'w') as fh:
            json.dump({'store': store, 'scenarios': [{'episode_id': e, 'run_dir': 'runs/' + e} for e in ('ep-a', 'ep-b')]}, fh)
        cmap = os.path.join(self.d, 'caps.json')
        with open(cmap, 'w') as fh:
            json.dump({'ep-b': caps['ep-b']}, fh)
        import contextlib
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(da.batch(scp, cmap, True, os.path.join(self.d, 'out')), 0)
        with open(os.path.join(self.d, 'out', 'SUMMARY.json')) as fh:
            s = json.load(fh)
        self.assertEqual(s['episodes']['ep-a']['verdict'], 'NOT_EVALUABLE_DPRIME_1')
        self.assertEqual(s['episodes']['ep-b']['verdict'], 'GENUINE_5S_VERIFIED_DPRIME_1')
        self.assertEqual(s['verdicts'], {'GENUINE_5S_VERIFIED_DPRIME_1': 1, 'NOT_VERIFIED_DPRIME_1': 0, 'NOT_EVALUABLE_DPRIME_1': 1})
        self.assertTrue(s['controls_valid'])

    def test_cli(self):
        ad, dsp, cap = episode(self.d)
        out = os.path.join(self.d, 'v.json')
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(HERE, 'dprime_acceptance.py'), 'assess', '--archive-dir', ad,
                            '--dataset-record', dsp, '--out', out], capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stderr)
        with open(out) as fh:
            self.assertEqual(json.load(fh)['verdict'], 'NOT_EVALUABLE_DPRIME_1')


if __name__ == '__main__':
    unittest.main()
