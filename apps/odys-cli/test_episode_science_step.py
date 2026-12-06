"""Tests of apps/odys-cli/episode_science_step.py (post-seal Q1/Q2 for every campaign episode) on a SYNTHETIC fixture store.

    python3 -I -B apps/odys-cli/test_episode_science_step.py

The fixture campaign holds an INVALID episode (fault not observed) and a VALID-shaped one. The real dataset_provider and
episode_science run over a scoped view of the fixture store; failures are simulated with stub tools. No lab store is read.
"""
import hashlib
import json
import os
import shutil
import stat
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(REPO, 'factory', 'tests'))
sys.path.insert(0, REPO)
import episode_science_step as m  # noqa: E402
import test_episode_science as tes  # noqa: E402


def digest(root):
    h = hashlib.sha256()
    for d, dirs, fs in sorted(os.walk(root)):
        dirs.sort()
        for f in sorted(fs):
            p = os.path.join(d, f)
            with open(p, 'rb') as fh:
                h.update(os.path.relpath(p, root).encode() + b'\0' + fh.read())
    return h.hexdigest()


def lc(valid):
    x = tes.lifecycle()
    if not valid:
        x['verdict'].update(execution_validity='INVALID', fault_manifestation='NOT_OBSERVED', episode_id='ep-' + '1' * 20)
        x['episode_result'] = {'result': 'INVALID_EPISODE', 'fault_manifestation': 'NOT_OBSERVED'}
        x['steps'] = [{'family': 'F01', 'step_id': 'a'}]
    return x


class Step(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='epsci-')
        self.store = os.path.join(self.d, 'store')
        for fam, valid in (('f01', False), ('f05', True)):
            p = os.path.join(self.store, 'factory', 'R', 'campaign', 'episodes', fam, 'a1', 'lifecycle')
            os.makedirs(p)
            with open(os.path.join(p, 'EPISODE.json'), 'w') as f:
                json.dump(lc(valid), f)
        self.campaign = os.path.join(self.store, 'factory', 'R', 'campaign', 'CAMPAIGN.json')
        with open(self.campaign, 'w') as f:
            json.dump({'campaign_id': 'c-synthetic', 'status': 'COMPLETE'}, f)
        os.makedirs(os.path.join(self.store, 'releases'))
        with open(os.path.join(self.store, 'STORE.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC'}, f)
        self.before = digest(self.store)

    def tearDown(self):
        self.assertEqual(digest(self.store), self.before, 'the store must never be written')
        for d, dirs, fs in os.walk(self.d):
            for x in dirs + fs:
                p = os.path.join(d, x)
                if not os.path.islink(p):
                    os.chmod(p, os.stat(p).st_mode | stat.S_IWUSR)
        shutil.rmtree(self.d)

    def step(self, out='out', tools=None):
        o = os.path.join(self.d, out)
        rc = m.main(['--store', self.store, '--campaign', self.campaign, '--out', o, '--timeout-s', '120'], tools=tools)
        self.assertEqual(rc, 0)
        p = os.path.join(o, 'EPISODE-SCIENCE-STEP.json')
        if not os.path.isfile(p):
            return None
        with open(p) as f:
            return json.load(f)

    def stubs(self, provider_body, science_body):
        t = os.path.join(self.d, 'stub-tools')
        os.makedirs(t, exist_ok=True)
        for n, body in (('dataset_provider.py', provider_body), ('episode_science.py', science_body)):
            with open(os.path.join(t, n), 'w') as f:
                f.write(body)
        return t

    def test_invalid_episode_gets_its_record_with_the_real_tools(self):
        r = self.step()
        out = os.path.join(self.d, 'out')
        links = [os.path.join(d, x) for d, ds, fs in os.walk(out) for x in ds + fs if os.path.islink(os.path.join(d, x))]
        self.assertEqual(links, [], 'no symlink (into the store or anywhere) may remain under the output dir')
        self.assertEqual(r['store_view'], 'TEMPORARY_REMOVED')
        self.assertEqual(r['status'], 'OK', r.get('error'))
        by = {e['lifecycle'].split('/')[4]: e for e in r['episodes']}
        self.assertEqual(sorted(by), ['f01', 'f05'])
        self.assertEqual((by['f01']['q1'], by['f01']['q2']), ('INVALID', 'REFUSE'))
        self.assertNotEqual(by['f05']['q1'], 'MISSING')
        self.assertTrue(all(e['q2'] != 'ADMIT' for e in r['episodes']))
        self.assertEqual(len(r['records_sha256']), 64)
        self.assertEqual(r['scope'], 'CAMPAIGN')

    def test_tool_failure_records_missing_and_never_fails(self):
        t = self.stubs('import sys; sys.exit(3)\n', 'import sys; sys.exit(0)\n')
        r = self.step(tools=t)
        self.assertEqual(r['status'], 'MISSING')
        self.assertIn('dataset_provider rc 3', r['error'])
        self.assertEqual([(e['q1'], e['q2']) for e in r['episodes']], [('MISSING', 'MISSING')] * 2)

    def test_episode_without_a_science_record_is_missing(self):
        prov = ('import json, os, sys\nout = sys.argv[sys.argv.index("--out") + 1]\nos.makedirs(os.path.join(out, "snapshot-x"))\n'
                'json.dump({"content_sha256": "0" * 64}, open(os.path.join(out, "snapshot-x", "MANIFEST.json"), "w"))\n')
        sci = ('import json, os, sys\nout = sys.argv[sys.argv.index("--out") + 1]\nos.makedirs(out)\n'
               'r = {"lifecycle": "factory/R/campaign/episodes/f05/a1/lifecycle/EPISODE.json", "episode_id": "ep-x",\n'
               '     "q1": {"verdict": "VALID", "reasons": []}, "q2": {"verdict": "ADMIT", "reasons": []}}\n'
               'open(os.path.join(out, "EPISODE-SCIENCE-RECORDS.jsonl"), "w").write(json.dumps(r) + "\\n")\n')
        r = self.step(tools=self.stubs(prov, sci))
        by = {e['lifecycle'].split('/')[4]: e for e in r['episodes']}
        self.assertEqual((by['f01']['q1'], by['f01']['q2']), ('MISSING', 'MISSING'))
        self.assertEqual(r['status'], 'MISSING')

    def test_two_records_for_one_lifecycle_are_conflicting_not_last_wins(self):
        prov = ('import json, os, sys\nout = sys.argv[sys.argv.index("--out") + 1]\nos.makedirs(os.path.join(out, "snapshot-x"))\n'
                'json.dump({"content_sha256": "0" * 64}, open(os.path.join(out, "snapshot-x", "MANIFEST.json"), "w"))\n')
        sci = ('import json, os, sys\nout = sys.argv[sys.argv.index("--out") + 1]\nos.makedirs(out)\n'
               'lc = "factory/R/campaign/episodes/f%s/a1/lifecycle/EPISODE.json"\n'
               'rs = [{"lifecycle": lc % "05", "episode_id": "ep-x", "q1": {"verdict": "INVALID"}, "q2": {"verdict": "REFUSE"}},\n'
               '      {"lifecycle": lc % "05", "episode_id": "ep-x", "q1": {"verdict": "VALID"}, "q2": {"verdict": "ADMIT"}},\n'
               '      {"lifecycle": lc % "01", "episode_id": "ep-y", "q1": {"verdict": "INVALID"}, "q2": {"verdict": "REFUSE"}}]\n'
               'open(os.path.join(out, "EPISODE-SCIENCE-RECORDS.jsonl"), "w").write("".join(json.dumps(r) + "\\n" for r in rs))\n')
        r = self.step(tools=self.stubs(prov, sci))
        by = {e['lifecycle'].split('/')[4]: e for e in r['episodes']}
        self.assertEqual((by['f05']['q1'], by['f05']['q2'], by['f05'].get('conflict')), ('MISSING', 'MISSING', 'CONFLICTING_RECORDS'))
        self.assertEqual((by['f01']['q1'], by['f01']['q2']), ('INVALID', 'REFUSE'))
        self.assertEqual(r['status'], 'MISSING')

    def test_out_inside_store_refused_and_write_once(self):
        self.assertIsNone(self.step(out=os.path.join('store', 'x')))
        self.assertFalse(os.path.exists(os.path.join(self.store, 'x')))
        os.makedirs(os.path.join(self.d, 'taken'))
        self.assertIsNone(self.step(out='taken'))

    # ---- D2: a malformed approved/GO-*.json. The base fixture has no plan-bound release, so its episodes never reach the GO scan.
    def bind_release(self, fam='f05', rev='c' * 40):
        """Give one fixture episode a plan-bound release (evidence_regression.episode_release), so that the provider reaches the
        approved/GO-*.json scan with a revision, as it does for every real campaign episode."""
        from factory import common
        cand = os.path.join(self.store, 'releases', 'CANDIDATE.json')
        with open(cand, 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'release_id': 'SYNTHETIC-REL', 'source': {'revision': rev}}, f)
        rd = os.path.join(self.store, 'factory', 'R', 'campaign', 'episodes', fam, 'a1', 'run')
        os.makedirs(rd)
        with open(os.path.join(rd, 'PLAN.json'), 'w') as f:
            json.dump(common.stamp({'fixture': 'SYNTHETIC', 'release': {'revision': rev, 'release_id': 'SYNTHETIC-REL',
                                                                      'candidate_sha256': common.sha256_file(cand)}}), f)
        with open(os.path.join(rd, 'OPERATOR-GO.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'plan_sha256': common.sha256_file(os.path.join(rd, 'PLAN.json'))}, f)
        os.makedirs(os.path.join(self.store, 'approved'))
        self.before = digest(self.store)
        return rev

    def provider_record(self, out='out', eid='ep-' + '0' * 20):
        prov = os.path.join(self.d, out, 'provider')
        snap = [d for d in os.listdir(prov) if d.startswith('snapshot-')][0]
        with open(os.path.join(prov, snap, 'records', eid + '.json')) as f:
            return json.load(f)

    def test_fixture_reaches_the_go_scan(self):
        """Control for the D2 tests below: a readable GO record naming the bound revision is seen."""
        rev = self.bind_release()
        with open(os.path.join(self.store, 'approved', 'GO-SYNTHETIC.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'decisions': {'independent_rebuild': {'source_revision': rev}}}, f)
        self.before = digest(self.store)
        r = self.step()
        self.assertEqual(r['status'], 'OK', r.get('error'))
        self.assertEqual(self.provider_record()['quality']['release_assurance'], 'INDEPENDENT_REBUILD')

    def test_malformed_go_record_does_not_cost_the_episodes_their_science(self):
        """D2, as it happened on 2026-11-20: a superseded GO record that lost its opening brace must not turn every episode's
        Q1/Q2 into MISSING."""
        self.bind_release()
        with open(os.path.join(self.store, 'approved', 'GO-SYNTHETIC-SUPERSEDED.json'), 'w') as f:
            f.write('\n  "approved_at": "2026-11-19T01:04:34Z",\n  "fixture": "SYNTHETIC"\n}\n')
        self.before = digest(self.store)
        r = self.step()
        self.assertEqual(r['status'], 'OK', r.get('error'))
        by = {e['lifecycle'].split('/')[4]: e for e in r['episodes']}
        self.assertEqual((by['f01']['q1'], by['f01']['q2']), ('INVALID', 'REFUSE'))
        self.assertNotEqual(by['f05']['q1'], 'MISSING')
        self.assertTrue(all(e['q2'] != 'ADMIT' for e in r['episodes']))
        self.assertNotEqual(self.provider_record()['quality']['release_assurance'], 'INDEPENDENT_REBUILD')

    def test_unreadable_go_record_is_named_in_the_provider_record(self):
        self.bind_release()
        with open(os.path.join(self.store, 'approved', 'GO-SYNTHETIC-SUPERSEDED.json'), 'w') as f:
            f.write('{"fixture": "SYNTHETIC", "decisions": ')
        self.before = digest(self.store)
        self.assertEqual(self.step()['status'], 'OK')
        q = self.provider_record()['quality']
        self.assertEqual([n['record'] for n in q['release_assurance_notes']['go_records_unreadable']], ['GO-SYNTHETIC-SUPERSEDED.json'])
        self.assertIn(q['release_assurance'], ('UNKNOWN', 'FACTORY_LAB'))

    # ---- the tool logs kept beside the step record
    def test_tool_log_is_private_bounded_and_redacted(self):
        body = ('import sys\n'
                'sys.stderr.write("ROOT-CAUSE-MARKER\\n")\n'
                'sys.stderr.write("password=hunter2 Authorization: Bearer abc.def https://user:pw@host/x\\n")\n'
                'sys.stderr.write("sha256 " + "a" * 64 + " store " + sys.argv[sys.argv.index("--store") + 1] + "\\n")\n'
                'sys.stdout.write("y" * (5 << 20))\n'
                'sys.exit(3)\n')
        r = self.step(tools=self.stubs(body, 'import sys; sys.exit(0)\n'))
        self.assertEqual((r['status'], r['logs']), ('MISSING', ['provider.log']))
        p = os.path.join(self.d, 'out', 'provider.log')
        self.assertEqual(stat.S_IMODE(os.stat(p).st_mode), 0o600)
        self.assertLess(os.path.getsize(p), 2 * (m.LOG_HEAD + m.LOG_TAIL) + 4096)
        with open(p) as f:
            log = f.read()
        self.assertIn('ROOT-CAUSE-MARKER', log)                 # the start of the output is kept
        self.assertIn('bytes not kept', log)
        self.assertIn('a' * 64, log)                            # digests are evidence, kept
        for secret in ('hunter2', 'abc.def', 'user:pw@'):
            self.assertNotIn(secret, log)
            self.assertNotIn(secret, r['error'])
        self.assertNotIn('odys-store-view-', log)               # the temporary view path is a placeholder
        self.assertIn('dataset_provider rc 3', r['error'])

    def test_credential_shapes_are_removed_and_evidence_is_kept(self):
        """The shapes the independent review found surviving, each with a SYNTHETIC value. A list of shapes, not a proof."""
        v = 'S3cr3t-SYNTHETIC-value'
        shapes = ['password=%s', 'password: %s', '"password": "%s"', "'token': '%s'", 'MINIO_ROOT_PASSWORD=%s', 'RABBITMQ_DEFAULT_PASS=%s',
                  'POSTGRES_PASSWORD: %s', 'access_token=%s', 'secret_key=%s', 'api-key: %s', 'apikey=%s', 'client_secret="%s"',
                  'redis://:%s@redis:6379/0', 'amqp://user:%s@mq:5672/', '--password %s', '--password=%s', '--api-key %s', '--token %s',
                  'Authorization: Negotiate %s', 'Authorization: Bearer %s', 'authorization=Basic %s', 'token: Bearer %s',
                  'X-Auth: bearer %s', 'db_pass=%s', 'pass=%s', 'pwd: %s', 'private_key = %s', 'credentials: %s', 'passphrase=%s']
        for shape in shapes:
            with self.subTest(shape):
                line = 'row 7 ' + (shape % v) + ' trailing text'
                self.assertNotIn(v, m.redact(line), shape)
        jwt = 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJTWU5USEVUSUMifQ.c2lnbmF0dXJlLVNZTlRIRVRJQw'
        self.assertNotIn(jwt, m.redact('got ' + jwt + ' back'))
        pem = '-----BEGIN PRIVATE KEY-----\nSYNTHETICKEYMATERIAL\n-----END PRIVATE KEY-----'
        self.assertNotIn('SYNTHETICKEYMATERIAL', m.redact(pem))
        for kept in ('PASS: 9', 'Q1 VALID Q2 REFUSE', 'sha256 ' + 'a' * 64, 'guard breaching ticks dc-2v2 = 1', 'rc: 3', 'bypass: 2',
                     'http://prometheus:9090/api/v1/query'):
            self.assertEqual(m.redact(kept), kept, 'evidence text is not touched: %r' % kept)

    def test_a_name_cut_from_its_value_by_the_bound_does_not_leak_the_value(self):
        value = b'WORD=S3cr3t-SYNTHETIC-value\n'                   # ... of MINIO_ROOT_PASSWORD=<value>, cut after "PASS"
        rest = b'last line\n'
        kept = value + b'z' * (m.LOG_TAIL - len(value) - len(rest) - 1) + b'\n' + rest
        b = m._Bounded()
        b.feed(b'first line\n' + b'x' * m.LOG_HEAD + b'y' * 1000 + b'\nMINIO_ROOT_PASS')
        b.feed(kept)
        self.assertEqual((len(kept), b.tail[:11]), (m.LOG_TAIL, b'WORD=S3cr3t'), 'the fixture cuts the name from its value')
        text = m.redact(b.text())
        self.assertNotIn('S3cr3t-SYNTHETIC-value', text)
        self.assertIn('first line', text)
        self.assertIn('last line', text)
        self.assertIn('bytes not kept', text)

    def test_output_is_kept_when_a_child_of_the_tool_holds_the_pipe_open(self):
        d = os.path.join(self.d, 'pipe')
        os.makedirs(d)
        tool = os.path.join(d, 'tool.py')
        with open(tool, 'w') as f:                                  # the child inherits stdout and stderr and outlives the tool
            f.write('import subprocess, sys\n'
                    'subprocess.Popen([sys.executable, "-I", "-c", "import time; time.sleep(8)"])\n'
                    'sys.stderr.write("SYNTHETIC error line of the tool\\n"); sys.stderr.flush()\n'
                    'sys.exit(4)\n')
        old, m.PUMP_JOIN_S = m.PUMP_JOIN_S, 1
        try:
            rc, tail = m.run_logged([sys.executable, '-I', '-B', tool], os.path.join(d, 'tool.log'), 30, d, dict(os.environ))
        finally:
            m.PUMP_JOIN_S = old
        self.assertEqual(rc, 4)
        self.assertIn('SYNTHETIC error line of the tool', tail)
        with open(os.path.join(d, 'tool.log')) as f:
            self.assertIn('SYNTHETIC error line of the tool', f.read())

    def test_a_log_path_that_is_taken_is_reported_and_does_not_void_the_result(self):
        d = os.path.join(self.d, 'taken')
        os.makedirs(d)
        log = os.path.join(d, 'tool.log')
        with open(log, 'w') as f:
            f.write('SOMEONE ELSE WROTE THIS\n')
        problems = []
        rc, tail = m.run_logged([sys.executable, '-I', '-c', 'print("SYNTHETIC ok")'], log, 30, d, dict(os.environ), problems=problems)
        self.assertEqual((rc, tail.strip()), (0, 'SYNTHETIC ok'))
        self.assertEqual(problems, ['tool.log could not be written: FileExistsError'])
        with open(log) as f:
            self.assertEqual(f.read(), 'SOMEONE ELSE WROTE THIS\n', 'an existing file is never overwritten')
        os.remove(log)
        os.symlink(os.path.join(d, 'elsewhere.log'), log)
        m.run_logged([sys.executable, '-I', '-c', 'print("x")'], log, 30, d, dict(os.environ), problems=problems)
        self.assertFalse(os.path.exists(os.path.join(d, 'elsewhere.log')), 'a link at the log path is never followed')
        self.assertEqual(len(problems), 2)

    def test_a_timed_out_tool_still_leaves_its_log(self):
        o = os.path.join(self.d, 'out')
        t = self.stubs('import sys, time; sys.stderr.write("STARTED\\n"); sys.stderr.flush(); time.sleep(60)\n', 'import sys; sys.exit(0)\n')
        self.assertEqual(m.main(['--store', self.store, '--campaign', self.campaign, '--out', o, '--timeout-s', '2'], tools=t), 0)
        with open(os.path.join(o, 'provider.log')) as f:
            log = f.read()
        self.assertIn('# rc: TIMEOUT', log)
        self.assertIn('STARTED', log)
        with open(os.path.join(o, 'EPISODE-SCIENCE-STEP.json')) as f:
            r = json.load(f)
        self.assertEqual((r['status'], [(e['q1'], e['q2']) for e in r['episodes']]), ('MISSING', [('MISSING', 'MISSING')] * 2))


class RunCampaign(unittest.TestCase):
    """An `odys run` campaign (odys.local.v1.campaign): its lifecycle records lie under the cluster stores' runs/, here an
    INVALID episode on cluster 0 (the base store) and a VALID one on cluster 1 (<store>/clusters/odys-1)."""
    INVALID, VALID = 'ep-' + '1' * 20, tes.EID

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='epsci-run-')
        self.store = os.path.join(self.d, 'store')
        c1 = os.path.join(self.store, 'clusters', 'odys-1')
        eps = []
        for cstore, eid, valid, scen in ((self.store, self.INVALID, False, 'F01'), (c1, self.VALID, True, 'F05')):
            rd = os.path.join(cstore, 'runs', eid)
            os.makedirs(os.path.join(rd, 'state'))
            os.makedirs(rd + '-lifecycle')
            with open(os.path.join(rd + '-lifecycle', 'EPISODE.json'), 'w') as f:
                json.dump(lc(valid), f)
            eps.append({'scenario': scen, 'outcome': 'VALID' if valid else 'REFUSED', 'episode_id': eid, 'run_dir': rd,
                        'result': 'VALID_EPISODE' if valid else 'INVALID_EPISODE', 'cleanup': 'CLEAN'})
        eps.append({'scenario': 'F06', 'outcome': 'REFUSED', 'episode_id': None, 'run_dir': None, 'reason': 'world image preparation'})
        cd = os.path.join(self.store, 'campaigns', 'campaign-20261206T000000Z')
        os.makedirs(cd)
        self.campaign = os.path.join(cd, 'CAMPAIGN.json')
        with open(self.campaign, 'w') as f:
            json.dump({'schema': 'odys.local.v1.campaign', 'campaign_id': 'campaign-20261206T000000Z', 'status': 'COMPLETE',
                       'episodes': eps}, f)
        os.makedirs(os.path.join(self.store, 'releases'))
        with open(os.path.join(self.store, 'STORE.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC'}, f)
        self.before = digest(self.store)

    tearDown = Step.tearDown
    step = Step.step
    stubs = Step.stubs

    def test_every_episode_valid_or_invalid_gets_one_science_record(self):
        r = self.step()
        self.assertEqual(r['status'], 'OK', r.get('error'))
        by = {e['lifecycle']: e for e in r['episodes']}
        self.assertEqual(sorted(by), ['runs/%s-lifecycle/EPISODE.json' % e for e in sorted((self.INVALID, self.VALID))])
        inv, val = by['runs/%s-lifecycle/EPISODE.json' % self.INVALID], by['runs/%s-lifecycle/EPISODE.json' % self.VALID]
        self.assertEqual((inv['episode_id'], inv['q1'], inv['q2']), (self.INVALID, 'INVALID', 'REFUSE'))
        self.assertEqual(val['episode_id'], self.VALID)
        self.assertNotEqual(val['q1'], 'MISSING')
        self.assertEqual(val['store_lifecycle'], 'clusters/odys-1/runs/%s-lifecycle/EPISODE.json' % self.VALID)
        self.assertEqual(r['scope'], 'CAMPAIGN')
        self.assertIsNone(r['store_run'])
        with open(os.path.join(self.d, 'out', 'science', 'EPISODE-SCIENCE-RECORDS.jsonl')) as f:
            self.assertEqual(sorted(json.loads(x)['episode_id'] for x in f if x.strip()), sorted((self.INVALID, self.VALID)))

    def test_tool_failure_records_missing_for_every_episode(self):
        r = self.step(tools=self.stubs('import sys; sys.exit(3)\n', 'import sys; sys.exit(0)\n'))
        self.assertEqual(r['status'], 'MISSING')
        self.assertIn('dataset_provider rc 3', r['error'])
        self.assertEqual([(e['q1'], e['q2']) for e in r['episodes']], [('MISSING', 'MISSING')] * 2)

    def test_a_run_dir_outside_the_store_is_refused_and_missing(self):
        with open(self.campaign) as f:
            c = json.load(f)
        c['episodes'][0]['run_dir'] = os.path.join(self.d, 'elsewhere', 'runs', self.INVALID)
        os.chmod(self.campaign, 0o600)
        with open(self.campaign, 'w') as f:
            json.dump(c, f)
        self.before = digest(self.store)
        r = self.step()
        self.assertEqual(r['status'], 'MISSING')
        self.assertIn('outside the store', r['error'])
        self.assertEqual([(e['q1'], e['q2']) for e in r['episodes']], [('MISSING', 'MISSING')] * 2)


if __name__ == '__main__':
    unittest.main(verbosity=1)
