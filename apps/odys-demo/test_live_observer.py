"""live_observer: the real Brain and governance on live lane views, verified views only, never an execution (stdlib)."""
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-brain', 'tests'))
import synth  # noqa: E402

OBS = os.path.join(HERE, 'live_observer.py')


def put_view(live, seq, view_bytes, sha=None, window=None):
    name = 'live-%04d.brainview.json' % seq
    with open(os.path.join(live, name), 'wb') as f:
        f.write(view_bytes)
    line = {'seq': seq, 'file': name, 'sha256': sha or hashlib.sha256(view_bytes).hexdigest(),
            'window': window or {'start': '2026-01-01T00:00:00Z', 'end': '2026-01-01T00:12:00Z'}}
    with open(os.path.join(live, 'LIVE-INDEX.jsonl'), 'a') as f:
        f.write(json.dumps(line) + '\n')


class LiveObserverTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='odys-live-obs-')
        self.live = os.path.join(self.tmp.name, 'lane', 'ep-live-test-0001')
        os.makedirs(self.live)

    def tearDown(self):
        self.tmp.cleanup()

    def observe(self, out, *extra):
        return subprocess.run([sys.executable, '-I', '-B', OBS, '--live-dir', self.live, '--out', out, '--no-models'] + list(extra),
                              cwd=REPO, capture_output=True, text=True, timeout=600)

    def test_decides_on_verified_views_and_refuses_the_rest(self):
        good = synth.dumps(synth.build('deploy'))
        put_view(self.live, 1, good)
        put_view(self.live, 2, good, sha='0' * 64)                                    # does not hash to its line
        put_view(self.live, 3, good, window={'start': '2026-01-01T00:00:00.250Z', 'end': '2026-01-01T00:12:00.250Z'})
        out = os.path.join(self.tmp.name, 'obs')
        p = self.observe(out)
        self.assertEqual(p.returncode, 1, p.stdout + p.stderr)
        with open(os.path.join(out, 'LIVE-OBSERVER.jsonl')) as f:
            log = [json.loads(x) for x in f]
        self.assertEqual([x['status'] for x in log], ['OK', 'REFUSED', 'REFUSED'])

        with open(os.path.join(out, '0001', 'OBSERVATION.json')) as f:
            r = json.load(f)
        self.assertEqual((r['data_state'], r['brain']['data_state'], r['brain']['mode']), ('LIVE', 'LIVE', 'OBSERVE'))
        self.assertTrue(r['brain']['decision_id'])
        self.assertFalse(r['governance']['executed'])
        self.assertIn(r['governance']['result'], ('ALLOWED', 'REFUSED', 'NO_ACTION'))
        self.assertNotEqual(r['governance'].get('effective_mode'), 'AUTO_RECOVER')
        with open(os.path.join(out, '0001', 'brain', 'run.json')) as f:
            opened = [x[0] if isinstance(x, list) else x for x in json.load(f).get('inputs_opened', [])]
        authority = os.path.realpath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'odys-models',
                                                  'MODEL-AUTHORITY.json'))     # the earned model authority levels (Brain input)
        self.assertTrue(all(os.path.realpath(o).startswith(os.path.realpath(self.live)) or 'contracts' in o
                            or os.path.realpath(o) == authority for o in opened
                            if isinstance(o, str) and o.startswith('/')), opened)

        for seq, why in ((2, 'VIEW_SHA256_MISMATCH'), (3, 'WINDOW_NOT_WHOLE_SECONDS')):
            with open(os.path.join(out, '%04d' % seq, 'OBSERVATION.json')) as f:
                r = json.load(f)
            self.assertEqual(r['refusal'], why)
            self.assertFalse(os.path.exists(os.path.join(out, '%04d' % seq, 'brain')))

        # the governance ledger verifies (hash chain) and nothing was executed
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
        from v2.connector import engine
        self.assertTrue(engine.verify_audit(os.path.join(out, '_governance', 'GOVERNANCE-LEDGER.jsonl'))['ok']
                        if os.path.exists(os.path.join(out, '_governance', 'GOVERNANCE-LEDGER.jsonl')) else True)

    def test_uses_the_verified_5s_view_and_records_every_other_case(self):
        v15, v5 = synth.dumps(synth.build('deploy')), synth.dumps(synth.build('healthy'))
        s5 = hashlib.sha256(v5).hexdigest()
        cases = [({'brain_5s': {'file': 'live-0001.brainview-5s.json', 'sha256': s5}}, True),
                 ({'brain_5s_status': 'THIN_MISMATCH'}, False),
                 ({'brain_5s': {'file': 'live-0003.brainview-5s.json', 'sha256': '0' * 64}}, True),
                 ({}, False)]
        for seq, (extra, write5) in enumerate(cases, 1):
            if write5:
                with open(os.path.join(self.live, 'live-%04d.brainview-5s.json' % seq), 'wb') as f:
                    f.write(v5)
            name = 'live-%04d.brainview.json' % seq
            with open(os.path.join(self.live, name), 'wb') as f:
                f.write(v15)
            line = dict({'seq': seq, 'file': name, 'sha256': hashlib.sha256(v15).hexdigest(),
                         'window': {'start': '2026-01-01T00:00:00Z', 'end': '2026-01-01T00:12:00Z'}}, **extra)
            with open(os.path.join(self.live, 'LIVE-INDEX.jsonl'), 'a') as f:
                f.write(json.dumps(line) + '\n')
        out = os.path.join(self.tmp.name, 'obs5')
        p = self.observe(out)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        got, cad = [], []
        for seq in range(1, 5):
            with open(os.path.join(out, '%04d' % seq, 'OBSERVATION.json')) as f:
                r = json.load(f)
            with open(os.path.join(out, '%04d' % seq, 'brain', 'decision.json')) as f:
                d = json.load(f)
            got.append((r['view_used'], r['view_5s']['status'], r['view_5s'].get('reason'), d['inputs']['brainview_sha256']))
            c = r['models']['cadence']   # under models: Mission Control decodes the record's top level strictly
            cad.append((c['status'], c['required_interval_s'], c['view_used'], c.get('reason')))
        h15 = hashlib.sha256(v15).hexdigest()
        self.assertEqual(got, [('5s', 'USED', None, s5), ('15s', 'ABSENT', 'THIN_MISMATCH', h15),
                               ('15s', 'REFUSED', 'BRAIN_5S_SHA256_MISMATCH', h15), ('15s', 'OFF', None, h15)])
        # the 15 s fallback is never silent: the window is recorded CADENCE_MISMATCH with why the 5 s view is not used
        self.assertEqual(cad, [('NOT_ASSESSED', 5, '5s', 'the models did not run: the observer runs with --no-models'),
                               ('CADENCE_MISMATCH', 5, '15s', 'BRAIN_5S ABSENT: THIN_MISMATCH'),
                               ('CADENCE_MISMATCH', 5, '15s', 'BRAIN_5S REFUSED: BRAIN_5S_SHA256_MISMATCH'),
                               ('CADENCE_MISMATCH', 5, '15s', 'BRAIN_5S OFF: the lane wrote no 5 s view')])
        with open(os.path.join(out, 'LIVE-OBSERVER.jsonl')) as f:
            self.assertEqual([json.loads(x)['cadence'] for x in f], ['NOT_ASSESSED', 'CADENCE_MISMATCH', 'CADENCE_MISMATCH', 'CADENCE_MISMATCH'])
        self.assertIn('3 on the 15 s fallback (CADENCE_MISMATCH)', p.stdout)

    def test_refuses_an_output_inside_the_lane_or_existing(self):
        put_view(self.live, 1, synth.dumps(synth.build('healthy')))
        self.assertEqual(self.observe(os.path.join(self.live, 'obs')).returncode, 2)
        os.makedirs(os.path.join(self.tmp.name, 'exists'))
        self.assertEqual(self.observe(os.path.join(self.tmp.name, 'exists')).returncode, 2)

    def test_follows_one_launch_lane_until_the_launch_ended(self):
        lane = os.path.dirname(self.live)
        put_view(self.live, 1, synth.dumps(synth.build('crash')))
        until = os.path.join(self.tmp.name, 'LAUNCH-ENDED')
        open(until, 'w').close()
        out = os.path.join(self.tmp.name, 'obs')
        p = subprocess.run([sys.executable, '-I', '-B', OBS, '--lane-root', lane, '--out', out, '--no-models', '--follow',
                            '--until-file', until, '--poll-s', '0.1'], cwd=REPO, capture_output=True, text=True, timeout=600)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertIn('1 views, 0 not OK', p.stdout)
        os.makedirs(os.path.join(lane, 'ep-second'))
        p = subprocess.run([sys.executable, '-I', '-B', OBS, '--lane-root', lane, '--out', out + '2', '--no-models'],
                           cwd=REPO, capture_output=True, text=True, timeout=60)
        self.assertEqual(p.returncode, 2)                       # one lane root per launch
        empty = os.path.join(self.tmp.name, 'empty')
        os.makedirs(empty)
        p = subprocess.run([sys.executable, '-I', '-B', OBS, '--lane-root', empty, '--out', out + '3', '--no-models', '--follow',
                            '--until-file', until, '--poll-s', '0.1'], cwd=REPO, capture_output=True, text=True, timeout=60)
        self.assertEqual(p.returncode, 0)
        self.assertIn('no live episode appeared', p.stdout)



    def test_never_processes_a_stale_view_as_current(self):
        for seq in (1, 2, 3):
            put_view(self.live, seq, synth.dumps(synth.build('crash')))
        until = os.path.join(self.tmp.name, 'LAUNCH-ENDED')
        open(until, 'w').close()
        out = os.path.join(self.tmp.name, 'obs-follow')
        p = subprocess.run([sys.executable, '-I', '-B', OBS, '--live-dir', self.live, '--out', out, '--no-models', '--follow',
                            '--until-file', until, '--poll-s', '0.1'], cwd=REPO, capture_output=True, text=True, timeout=600)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertIn('2 skipped as stale, 1 processed LATE', p.stdout)
        recs = []
        for seq in (1, 2, 3):
            with open(os.path.join(out, '%04d' % seq, 'OBSERVATION.json')) as f:
                recs.append(json.load(f))
        self.assertEqual([r['status'] for r in recs], ['SKIPPED_STALE', 'SKIPPED_STALE', 'OK'])
        self.assertIn('superseded by view 3', recs[0]['refusal'])
        self.assertFalse(os.path.exists(os.path.join(out, '0001', 'brain')))
        # the 2026-01-01 windows are long past: the one processed view says so, with its lag
        self.assertEqual(recs[2]['timing']['freshness'], 'LATE')
        self.assertGreater(recs[2]['timing']['lag_s'], 120)
        self.assertIn('finished_at', recs[2]['timing'])
        # without --follow (a post-hoc pass) every view is processed, each still marked LATE
        out2 = os.path.join(self.tmp.name, 'obs-post')
        p = self.observe(out2)
        self.assertIn('3 views, 0 not OK, 0 skipped as stale, 3 processed LATE', p.stdout)


class CadenceVerdictTest(unittest.TestCase):
    """models.cadence is the models' own verdict on the view they read, never only whether the 5 s view verified."""

    @classmethod
    def setUpClass(cls):
        sys.path.insert(0, HERE)
        import live_observer
        cls.lo = live_observer

    USED = {'status': 'USED', 'file': 'live-0001.brainview-5s.json', 'sha256': 'a' * 64, 'cadence': '5s', 'profile': 'BRAIN_5S'}

    @staticmethod
    def summary(*gates, cadence_ok=True, records=()):
        return {'streams': {'M1': {'view_gates': [{'reason': r, 'detail': d} for r, d in gates], 'view_records': list(records),
                                   'cadence': {'required_interval_s': 5, 'source_interval_s': 5.0 if cadence_ok else 15.0,
                                               'cadence_ok': cadence_ok}},
                            'M2': {'view_gates': [], 'view_records': [],
                                   'cadence': {'required_interval_s': 5, 'source_interval_s': 5.0, 'cadence_ok': True}}}}

    def test_ok_only_when_the_models_accept_the_5s_view(self):
        c = self.lo.cadence(self.USED, self.summary())
        self.assertEqual((c['status'], c['view_used'], c.get('reason')), ('OK', '5s', None))

    def test_the_models_cadence_mismatch_on_the_5s_view_is_reported_with_their_reason(self):
        d = '3 of 40 features are within-window statistics of 5 s scrapes; source interval 10.0s at window 2: inflight_max'
        c = self.lo.cadence(self.USED, self.summary(('FEATURE_CADENCE_MISMATCH', d)))
        self.assertEqual((c['status'], c['view_used']), ('CADENCE_MISMATCH', '5s'))
        self.assertEqual(c['reason'], 'models M1 FEATURE_CADENCE_MISMATCH: ' + d)
        self.assertEqual(c['models'], [{'stream': 'M1', 'reason': 'FEATURE_CADENCE_MISMATCH', 'detail': d}])
        c = self.lo.cadence(self.USED, self.summary(cadence_ok=False))
        self.assertEqual(c['status'], 'CADENCE_MISMATCH')
        self.assertEqual(c['reason'], 'models M1 SOURCE_INTERVAL_ABOVE_REQUIRED: source interval 15.0 s above the required 5 s')

    def test_a_models_freshness_refusal_on_the_5s_view_is_reported(self):
        d = 'a 5.0 s view without scrape_timestamp_seconds by window 3: the freshness of every sample is unverifiable'
        c = self.lo.cadence(self.USED, self.summary(records=[{'window': 3, 'reason': 'STALE_SOURCE', 'score_id': 'x'}],
                                                    *[('STALE_SOURCE', d)]))
        self.assertEqual((c['status'], c['reason']), ('STALE_SOURCE', 'models M1 STALE_SOURCE: ' + d))

    def test_without_a_models_verdict_the_5s_view_is_not_assessed(self):
        c = self.lo.cadence(self.USED, None, 'the observer runs with --no-models')
        self.assertEqual((c['status'], c['reason']), ('NOT_ASSESSED', 'the models did not run: the observer runs with --no-models'))

    def test_a_view_the_models_refused_as_a_whole_is_not_ok(self):
        c = self.lo.cadence(self.USED, {'refused': 'INPUT_SCAN_FAILED: off-catalogue series', 'streams': {}})
        self.assertEqual((c['status'], c['reason']), ('NOT_ASSESSED', 'the models refused the view: INPUT_SCAN_FAILED: off-catalogue series'))

    def test_the_15s_fallback_stays_a_cadence_mismatch(self):
        c = self.lo.cadence({'status': 'ABSENT', 'reason': 'READ_TIMEOUT'}, self.summary())
        self.assertEqual((c['status'], c['view_used'], c['reason']), ('CADENCE_MISMATCH', '15s', 'BRAIN_5S ABSENT: READ_TIMEOUT'))


class NoHandoffTest(unittest.TestCase):
    """The observer never asks for an action: in-episode remediation runs only through the connector Engine (governance.py
    govern with a connector binding: approvals, the one-action cap, the executor's own service account). The handoff to
    the Arena gate is gone, with its grant files."""

    def test_the_observer_has_no_handoff_path(self):
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
        sys.path.insert(0, HERE)
        import live_observer
        self.assertFalse([n for n in dir(live_observer) if 'handoff' in n.lower() or 'grant' in n.lower()])
        with tempfile.TemporaryDirectory(prefix='odys-no-handoff-') as d:
            p = subprocess.run([sys.executable, '-I', '-B', OBS, '--live-dir', d, '--out', os.path.join(d, 'o'),
                                '--handoff-dir', d], capture_output=True, text=True, cwd=REPO)
        self.assertEqual(p.returncode, 2)
        self.assertIn('unrecognized arguments: --handoff-dir', p.stderr)



class CampaignAuthorityTest(unittest.TestCase):
    """The observer's governor never takes a campaign record from the shell: with ODYS_CAMPAIGN_RECORD naming a valid-looking
    PINNED campaign record whose pin is a hand-written ACT_LOW file, a decision resting on that file's MODEL_AUTHORITY is
    still refused (only pipeline run-seq hands governance a campaign record, by argument)."""

    def test_the_shell_campaign_record_never_lets_a_model_act(self):
        from unittest import mock
        for p in (os.path.join(REPO, 'ops', 'factory'), os.path.join(REPO, 'ops', 'factory', 'v2', 'tests'), HERE):
            if p not in sys.path:
                sys.path.insert(0, p)
        import live_observer
        import test_governance as tg
        from v2 import governance as gv
        with tempfile.TemporaryDirectory(prefix='odys-live-campaign-') as d:
            rec, pin, sha = tg.make_campaign(os.path.join(d, 'camp'))
            dec = tg.on_model_authority(tg.mk(kind='restart'), sha)
            live = os.path.join(d, 'lane', 'ep-live-test-0003')
            os.makedirs(live)
            put_view(live, 1, synth.dumps(synth.build('deploy')))
            seen, real = [], live_observer.observe_one

            def observe_one(live_dir, line, out, ep, gov, **kw):
                v = gov.evaluate(dec)
                seen.append(next(r for r in v['rules'] if r['rule'] == 'ACTION_BASIS'))
                return real(live_dir, line, out, ep, gov, **kw)
            with mock.patch.dict(os.environ, {'ODYS_CAMPAIGN_RECORD': rec}), \
                    mock.patch.object(live_observer, 'observe_one', observe_one):
                live_observer.main(['--live-dir', live, '--out', os.path.join(d, 'obs'), '--no-models'])
            self.assertEqual(len(seen), 1)
            self.assertEqual((seen[0]['result'], seen[0]['values']['basis']), ('FAIL', 'MODEL_AUTHORITY'), seen[0])
            self.assertIn('no campaign record', seen[0]['detail'])
            # the same record, handed by argument with its own pin, does count: the shell's copy was the only difference
            cfg = dict(gv.DEFAULT_CONFIG)
            with gv.Governor(os.path.join(d, 'gov'), cfg, clock=lambda: gv.ts(dec['decided_at']) + 5,
                             campaign_record=rec, authority_file=pin) as g:
                self.assertEqual(next(r for r in g.evaluate(dec)['rules'] if r['rule'] == 'ACTION_BASIS')['result'], 'PASS')


class ModelWindowsTest(unittest.TestCase):
    """The model part: per-window state in OBSERVATION.json and the Prometheus export, with a clean abstention when no
    score record exists (never a score without a sealed record)."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='odys-live-models-')
        self.live = os.path.join(self.tmp.name, 'lane', 'ep-live-test-0002')
        os.makedirs(self.live)
        put_view(self.live, 1, synth.dumps(synth.build('deploy')))

    def tearDown(self):
        self.tmp.cleanup()

    def run_obs(self, out, *extra, env=None):
        return subprocess.run([sys.executable, '-I', '-B', OBS, '--live-dir', self.live, '--out', out] + list(extra),
                              cwd=REPO, capture_output=True, text=True, timeout=600, env=env)

    def read(self, out):
        with open(os.path.join(out, '0001', 'OBSERVATION.json')) as f:
            obs = json.load(f)
        with open(os.path.join(out, 'odys-models.prom')) as f:
            return obs, f.read()

    def assert_abstains(self, obs, prom, reason):
        m = obs['models']
        self.assertEqual((m['mode'], m['windows'], m['abstain_all']['reason']), ('SHADOW', [], reason))
        self.assertNotRegex(prom, r'(?m)^odys_anomaly_score\{')
        self.assertIn('odys_model_abstain{stream="*",service="*",reason="%s"} 1' % reason, prom)
        self.assertEqual(obs['status'], 'OK')                     # the Brain still decides; the models never gate it

    def test_models_off_is_an_explained_abstention(self):
        out = os.path.join(self.tmp.name, 'obs-off')
        p = self.run_obs(out, '--no-models')
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assert_abstains(*self.read(out), 'MODELS_OFF')

    def test_artifacts_not_installed_abstain_as_unavailable(self):
        env = dict(os.environ, ODYS_MODEL_ROOT=os.path.join(self.tmp.name, 'no-models-installed'))
        out = os.path.join(self.tmp.name, 'obs-unavailable')
        p = self.run_obs(out, env=env)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        obs, prom = self.read(out)
        self.assertEqual(obs['models']['rc'], 3)
        self.assert_abstains(obs, prom, 'MODELS_UNAVAILABLE')
        self.assertIn('odys setup --models', obs['models']['abstain_all']['detail'])

    def test_the_metrics_endpoint_serves_the_textfile_on_loopback(self):
        import urllib.request
        sys.path.insert(0, HERE)
        import live_observer
        with open(os.path.join(self.tmp.name, 'odys-models.prom'), 'w') as f:
            f.write('odys_anomaly_score{stream="M1",service="svc-a"} 0.5\n')
        srv = live_observer.serve_metrics(self.tmp.name, 0)
        try:
            host, port = srv.server_address[:2]
            self.assertEqual(host, '127.0.0.1')
            with urllib.request.urlopen('http://127.0.0.1:%d/metrics' % port, timeout=10) as r:
                self.assertIn(b'odys_anomaly_score{stream="M1",service="svc-a"} 0.5', r.read())
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == '__main__':
    unittest.main()
