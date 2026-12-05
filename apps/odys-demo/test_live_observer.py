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
        self.assertTrue(all(os.path.realpath(o).startswith(os.path.realpath(self.live)) or 'contracts' in o for o in opened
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
        got = []
        for seq in range(1, 5):
            with open(os.path.join(out, '%04d' % seq, 'OBSERVATION.json')) as f:
                r = json.load(f)
            with open(os.path.join(out, '%04d' % seq, 'brain', 'decision.json')) as f:
                d = json.load(f)
            got.append((r['view_used'], r['view_5s']['status'], r['view_5s'].get('reason'), d['inputs']['brainview_sha256']))
        h15 = hashlib.sha256(v15).hexdigest()
        self.assertEqual(got, [('5s', 'USED', None, s5), ('15s', 'ABSENT', 'THIN_MISMATCH', h15),
                               ('15s', 'REFUSED', 'BRAIN_5S_SHA256_MISMATCH', h15), ('15s', 'OFF', None, h15)])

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


class HandoffRequestTest(unittest.TestCase):
    """The ODYS side of the recovery handoff: a request only for an ALLOWED verdict under a verifying adopted grant that
    authorizes in-episode remediation of exactly that verb on exactly that deployment, in force now."""

    @classmethod
    def setUpClass(cls):
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory', 'v2', 'tests'))
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
        sys.path.insert(0, HERE)
        import live_observer
        import test_v2_connector_grant as tg
        cls.lo, cls.tg = live_observer, tg

    @classmethod
    def tearDownClass(cls):
        cls.tg.tearDownModule()      # removes the grant fixtures' temporary directories

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='odys-handoff-')
        self.root = os.path.join(self.tmp.name, 'handoff')
        os.mkdir(self.root, 0o750)
        self.now = self.tg.T0 + 10

    def tearDown(self):
        self.tmp.cleanup()

    def fixture(self, **body):
        return self.tg.Fixture(mode='OBSERVE', body_over=dict({'in_episode_auto_remediation': True, 'max_mode': 'SHADOW'}, **body))

    def verdict(self, kind='restart', target='deployment/checkout', result='ALLOWED', data_state='LIVE'):
        v = {'decision_id': 'dec-live-0003', 'result': result, 'content_sha256': 'c' * 64,
             'action': {'kind': kind, 'target': target, 'action_id': 'a1', 'blast_radius': 1}}
        if data_state is not None:   # None: a verdict that names no data_state
            v['data_state'] = data_state
        return v

    def test_allowed_granted_action_writes_one_write_once_request(self):
        f = self.fixture()
        req, why = self.lo.handoff(self.verdict(), 'ep-0001', self.root, f.grants_dir, self.now, 300)
        self.assertIsNone(why)
        p = os.path.join(self.root, 'ep-0001', req['file'])
        self.assertEqual(os.stat(p).st_mode & 0o777, 0o444)
        with open(p) as fh:
            body = json.load(fh)
        self.assertEqual(set(body), {'schema', 'episode_id', 'decision_id', 'verdict_sha256', 'grant_sha256', 'action', 'target',
                                     'issued_at', 'expires_at'})
        self.assertEqual((body['schema'], body['action'], body['target'], body['verdict_sha256']),
                         ('odys.recovery-request.v1', 'restart_workload', 'checkout', 'c' * 64))
        self.assertEqual(self.lo._epoch(body['expires_at']) - self.lo._epoch(body['issued_at']), 300)
        # an unexpired request for the same action and target is never renewed; a duplicate verdict writes nothing
        req2, why2 = self.lo.handoff(self.verdict(), 'ep-0001', self.root, f.grants_dir, self.now + 60, 300)
        self.assertIsNone(req2)
        self.assertIn('already exists', why2)
        dup = dict(self.verdict(), disposition='DUPLICATE_OF_ALLOWED')
        self.assertIsNone(self.lo.handoff(dup, 'ep-0001', self.root, f.grants_dir, self.now + 400, 300)[0])
        # once it expired, a fresh ALLOWED verdict may request again
        req3, _ = self.lo.handoff(self.verdict(), 'ep-0001', self.root, f.grants_dir, self.now + 400, 300)
        self.assertEqual(req3['file'], 'request-0002.json')

    def test_every_missing_authority_writes_nothing(self):
        f = self.fixture()
        cases = [
            (self.verdict(result='REFUSED'), f.grants_dir, self.now, 'did not allow'),
            (self.verdict(kind='scale'), f.grants_dir, self.now, 'not an executor catalogue verb'),
            (self.verdict(target='deployment/other'), f.grants_dir, self.now, 'does not grant'),
            (self.verdict(), f.grants_dir, self.tg.T0 + 7200, 'not in force'),
            (self.verdict(), os.path.join(self.tmp.name, 'no-grants'), self.now, 'no single verifying adopted grant'),
        ]
        for v, gd, now, want in cases:
            req, why = self.lo.handoff(v, 'ep-0001', self.root, gd, now, 300)
            self.assertIsNone(req)
            self.assertIn(want, why)
        plain = self.tg.Fixture(mode='OBSERVE')     # a grant without in_episode_auto_remediation
        req, why = self.lo.handoff(self.verdict(), 'ep-0001', self.root, plain.grants_dir, self.now, 300)
        self.assertIsNone(req)
        self.assertIn('does not authorize in-episode remediation', why)
        self.assertFalse(os.path.exists(os.path.join(self.root, 'ep-0001')))

    def test_only_a_live_verdict_may_request_a_live_action(self):
        # a SYNTHETIC or REPLAY record never authorizes a live mutation, even under a verifying grant; nor does a verdict that
        # names no data_state or names one that is not exactly LIVE
        f = self.fixture()
        for state in ('SYNTHETIC', 'REPLAY', None, '', 'live'):
            req, why = self.lo.handoff(self.verdict(data_state=state), 'ep-0001', self.root, f.grants_dir, self.now, 300)
            self.assertIsNone(req, state)
            self.assertIn('is not LIVE', why)
        self.assertFalse(os.path.exists(os.path.join(self.root, 'ep-0001')))
        req, why = self.lo.handoff(self.verdict(), 'ep-0001', self.root, f.grants_dir, self.now, 300)
        self.assertIsNone(why)
        self.assertEqual(req['file'], 'request-0001.json')

    def test_a_connector_owned_live_verdict_is_never_also_handed_to_the_arena_gate(self):
        # C0: an AUTO_RECOVER verdict is executed only by the operator connector Engine; the experiment-owned Arena handoff must
        # never become a second, competing writer for it
        f = self.fixture()
        v = dict(self.verdict(), effective_mode='AUTO_RECOVER', connector_request={'requested_mode': 'AUTO_RECOVER'})
        req, why = self.lo.handoff(v, 'ep-0001', self.root, f.grants_dir, self.now, 300)
        self.assertIsNone(req)
        self.assertIn('connector', why)
        self.assertFalse(os.path.exists(os.path.join(self.root, 'ep-0001')))

    def test_handoff_flags_go_together(self):
        p = subprocess.run([sys.executable, '-I', '-B', OBS, '--live-dir', self.tmp.name, '--out', os.path.join(self.tmp.name, 'o'),
                            '--handoff-dir', self.root], capture_output=True, text=True, cwd=REPO)
        self.assertEqual(p.returncode, 2)
        self.assertIn('go together', p.stderr)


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
