"""Focused tests: DUAL-CADENCE item 5, the BRAIN_5S view in the evidence pack (synthetic archives; zstd CLI required).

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
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import evidence_pack as ep  # noqa: E402

bo = ep.bo
W = {'start': '2026-11-14T22:07:39.382846455Z', 'end': '2026-11-14T22:19:39.382846455Z'}


def view15():
    c = {'status': 'complete', 'covered': dict(W)}
    return {'schema_version': 'arena.brainview.v1', 'window': dict(W),
            'completeness': {'logs': c, 'metrics': c, 'traces': c, 'kubernetes': c},
            'logs': [], 'metrics': [{'name': 'http_requests_total', 'service': 'svc-000', 'samples': [{'at': W['start'], 'value': '1'}]}],
            'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []}}


def view5(extra_key=None):
    v = view15()
    v['window'] = dict(W, metrics_from='2026-11-14T22:07:24.382846455Z')
    v['completeness'] = json.loads(json.dumps(v['completeness']))
    v['completeness']['metrics']['covered']['metrics_from'] = v['window']['metrics_from']
    v['metrics'].append({'name': 'downstream_attempts_total', 'service': 'svc-000', 'call_slot': 'r0', 'attempt': 'retry',
                         'samples': [{'at': W['start'], 'value': '2'}]})
    if extra_key:
        v['metrics'][0][extra_key] = 'x'
    return v


def canon(v):
    return bo.canonical_view_bytes(v)


class Pack5s(unittest.TestCase):
    def make(self, ep_id='ep-000000000000000000a1', with5=True, name5=True, class5='BRAIN', record_sha=None, v5=None,
             member_bytes=None, status5=None):
        store = tempfile.mkdtemp()
        run = os.path.join(store, 'factory', 'r', 'run')
        adir = os.path.join(run, 'archive', 'episodes', ep_id)
        os.makedirs(adir)
        os.makedirs(os.path.join(run, 'dataset'))
        members = {'brain/brainview.json': canon(view15())}
        if with5:
            members[ep.MEMBER_5S] = canon(v5 or view5())
            members['observation/brain-metrics-5s.json'] = b'{"records":"EVALUATOR ONLY"}'
        manifest = {'schema_version': 'x', 'episode_id': ep_id, 'truth_seal': 's', 'entries': [
            {'path': k, 'class': (class5 if k == ep.MEMBER_5S else 'EVALUATOR' if k.startswith('observation/') else 'BRAIN'),
             'size': len(b), 'sha256': hashlib.sha256(b).hexdigest()} for k, b in sorted(members.items())]}
        if member_bytes is not None:     # the member differs from what the manifest names
            members[ep.MEMBER_5S] = member_bytes
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode='w') as t:
            for k, b in [('manifest.json', json.dumps(manifest).encode())] + sorted(members.items()):
                ti = tarfile.TarInfo(k)
                ti.size = len(b)
                t.addfile(ti, io.BytesIO(b))
        z = subprocess.run(['zstd', '-q', '-c'], input=buf.getvalue(), capture_output=True, check=True).stdout
        with open(os.path.join(adir, 'archive.tar.zst'), 'wb') as fh:
            fh.write(z)
        asha = hashlib.sha256(z).hexdigest()
        with open(os.path.join(adir, 'archive.sha256'), 'w') as fh:
            fh.write(asha + '  archive.tar.zst\n')
        rec = {'episode_id': ep_id, 'brainview_sha256': hashlib.sha256(members['brain/brainview.json']).hexdigest(),
               'archive_sha256': asha}
        if with5 and name5:
            rec['brainview_5s_sha256'] = record_sha or hashlib.sha256(canon(v5 or view5())).hexdigest()
            rec['brainview_5s_status'] = 'ARCHIVED'
        if status5 is not None:
            rec['brainview_5s_status'] = status5
        if status5 == '':
            del rec['brainview_5s_status']
        with open(os.path.join(run, 'dataset', ep_id + '.json'), 'w') as fh:
            json.dump(rec, fh)
        self.orig = ep.credited_entries
        ep.credited_entries = lambda s: ([('F05', ep_id, run, {})], {'kind': 'TEST'})
        self.addCleanup(setattr, ep, 'credited_entries', self.orig)
        out = os.path.join(tempfile.mkdtemp(), 'pack')
        rc = ep.build(store, out)
        with open(os.path.join(out, 'brain', 'BRAIN-INDEX.json')) as fh:
            idx = json.load(fh)
        return rc, out, idx['episodes'][0], members

    def files(self, out):
        return sorted(os.listdir(os.path.join(out, 'brain')))

    def test_no_5s_view_exports_only_the_15s_view(self):
        rc, out, e, members = self.make(with5=False)
        self.assertEqual(rc, 0)
        self.assertEqual(self.files(out), ['BRAIN-INDEX.json', 'ep-000000000000000000a1.brainview.json'])
        with open(os.path.join(out, 'brain', e['file']), 'rb') as fh:
            self.assertEqual(fh.read(), members['brain/brainview.json'])
        self.assertEqual((e['cadence'], e['profile']), ('15s', 'FACTORY_72427B7'))
        self.assertEqual(e['brainview_5s'], {'status': 'NOT_NAMED_BY_RECORD', 'record_status': 'UNRECORDED'})
        self.assertEqual(ep.verify(out), 0)

    def test_named_verified_5s_view_is_exported_byte_identical(self):
        rc, out, e, members = self.make()
        self.assertEqual(rc, 0)
        v5 = e['brainview_5s']
        self.assertEqual((v5['status'], v5['cadence'], v5['profile']), ('EXPORTED', '5s', 'BRAIN_5S'))
        with open(os.path.join(out, 'brain', v5['file']), 'rb') as fh:
            self.assertEqual(fh.read(), members[ep.MEMBER_5S])
        self.assertEqual((e['cadence'], e['profile']), ('15s', 'FACTORY_72427B7'))   # the 15 s view is still the 15 s view
        self.assertNotIn('brain-metrics-5s', ' '.join(self.files(out)))                # EVALUATOR member never exported
        self.assertEqual(ep.verify(out), 0)
        # verify catches a tampered 5 s file
        with open(os.path.join(out, 'brain', v5['file']), 'ab') as fh:
            fh.write(b' ')
        self.assertEqual(ep.verify(out), 1)

    def test_record_sha_mismatch_refuses_fail_closed(self):
        rc, out, e, _ = self.make(record_sha='0' * 64)
        self.assertEqual(rc, 1)
        self.assertEqual(e['brainview_5s']['status'], 'REFUSED')
        self.assertIn('does not match the sealed record', e['brainview_5s']['reason'])
        self.assertNotIn('ep-000000000000000000a1.brainview-5s.json', self.files(out))

    def test_member_not_matching_manifest_is_refused(self):
        rc, out, e, _ = self.make(member_bytes=canon(view5()) + b' ')
        self.assertEqual(rc, 1)
        self.assertIn('do not match the archive manifest', e['brainview_5s']['reason'])

    def test_unnamed_5s_member_is_never_exported(self):
        rc, out, e, _ = self.make(name5=False, status5='WITHHELD')
        self.assertEqual(rc, 0)
        self.assertEqual(e['brainview_5s'], {'status': 'NOT_NAMED_BY_RECORD', 'record_status': 'WITHHELD'})
        self.assertEqual(self.files(out), ['BRAIN-INDEX.json', 'ep-000000000000000000a1.brainview.json'])

    def test_manifest_class_not_brain_is_refused(self):
        rc, out, e, _ = self.make(class5='EVALUATOR')
        self.assertEqual(rc, 1)
        self.assertIn('not BRAIN', e['brainview_5s']['reason'])

    def test_leakage_in_the_5s_view_is_refused(self):
        rc, out, e, _ = self.make(v5=view5(extra_key='fault_id'))
        self.assertEqual(rc, 1)
        self.assertIn('forbidden key fault_id', e['brainview_5s']['reason'])
        self.assertNotIn('ep-000000000000000000a1.brainview-5s.json', self.files(out))

    def test_record_status_is_reported_for_every_absence(self):
        for st in ('NOT_READ', 'READ_FAILED', 'READ_TIMEOUT', 'THIN_MISMATCH', 'BUILD_REFUSED', 'DROPPED_ARCHIVE_CONTRACT',
                   'DROPPED_READER_REFUSED'):
            rc, out, e, _ = self.make(with5=False, status5=st)
            self.assertEqual(rc, 0, st)
            self.assertEqual(e['brainview_5s'], {'status': 'NOT_NAMED_BY_RECORD', 'record_status': st})
            self.assertEqual(self.files(out), ['BRAIN-INDEX.json', 'ep-000000000000000000a1.brainview.json'])
        rc, out, e, _ = self.make()
        self.assertEqual((e['brainview_5s']['status'], e['brainview_5s']['record_status']), ('EXPORTED', 'ARCHIVED'))

    def test_inconsistent_record_status_is_refused(self):
        for kw, why in ((dict(status5='DROPPED_ARCHIVE_CONTRACT'), 'with brainview_5s_sha256 set'),
                        (dict(status5='READ_TIMEOUT'), 'with brainview_5s_sha256 set'),    # r2: never ARCHIVED or exported
                        (dict(status5=''), 'without brainview_5s_status'),
                        (dict(with5=False, status5='ARCHIVED'), 'with brainview_5s_sha256 absent'),
                        (dict(with5=False, status5='SOMETHING'), 'not a known status')):
            rc, out, e, _ = self.make(**kw)
            self.assertEqual(rc, 1, kw)
            self.assertEqual(e['brainview_5s']['status'], 'REFUSED', kw)
            self.assertIn(why, e['brainview_5s']['reason'])
            self.assertNotIn('ep-000000000000000000a1.brainview-5s.json', self.files(out))

    def test_5s_additions_pass_only_the_5s_precheck(self):
        v = view5()
        self.assertEqual(ep.leakage_precheck_5s(v)[0], [])
        p15, _ = bo.leakage_precheck(v)          # the pinned 15 s precheck is unchanged: metrics_from still fails it
        self.assertEqual(sorted(p15), sorted(ep.BRAIN5S_TOLERATED))
        # metrics_from anywhere else is not tolerated
        v['metrics'][0]['metrics_from'] = 'x'
        self.assertEqual(ep.leakage_precheck_5s(v)[0], ['key metrics_from at $.metrics[] is not in the brainview allowlist'])
        self.assertEqual(bo.leakage_precheck(view15())[0], [])



def sealed_episode(run, ep_id):
    """A sealed 15 s episode archive and its dataset record under the run directory <run>/archive, <run>/dataset."""
    adir = os.path.join(run, 'archive', 'episodes', ep_id)
    os.makedirs(adir)
    os.makedirs(os.path.join(run, 'dataset'), exist_ok=True)
    body = canon(view15())
    manifest = {'schema_version': 'x', 'episode_id': ep_id, 'truth_seal': 's', 'entries': [
        {'path': 'brain/brainview.json', 'class': 'BRAIN', 'size': len(body), 'sha256': hashlib.sha256(body).hexdigest()}]}
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode='w') as t:
        for k, b in (('manifest.json', json.dumps(manifest).encode()), ('brain/brainview.json', body)):
            ti = tarfile.TarInfo(k)
            ti.size = len(b)
            t.addfile(ti, io.BytesIO(b))
    z = subprocess.run(['zstd', '-q', '-c'], input=buf.getvalue(), capture_output=True, check=True).stdout
    with open(os.path.join(adir, 'archive.tar.zst'), 'wb') as fh:
        fh.write(z)
    asha = hashlib.sha256(z).hexdigest()
    with open(os.path.join(adir, 'archive.sha256'), 'w') as fh:
        fh.write(asha + '  archive.tar.zst\n')
    with open(os.path.join(run, 'dataset', ep_id + '.json'), 'w') as fh:
        json.dump({'episode_id': ep_id, 'brainview_sha256': hashlib.sha256(body).hexdigest(), 'archive_sha256': asha}, fh)
    return body


class LocalCampaignAppend(unittest.TestCase):
    """`odys run` adds each sealed episode of its campaign record (odys.local.v1.campaign) to one campaign pack (--append)."""

    def test_each_episode_is_added_once_and_earlier_views_stay_as_they_are(self):
        store = tempfile.mkdtemp()
        eps = ['ep-000000000000000000b1', 'ep-000000000000000000b2', 'ep-000000000000000000b3']
        bodies = {}
        for ep_id, cluster in zip(eps, ('', 'clusters/odys-local-2', '')):
            run_dir = os.path.join(store, cluster, 'runs', ep_id)
            bodies[ep_id] = sealed_episode(os.path.join(run_dir, 'state', 'run'), ep_id)
        rec = os.path.join(store, 'campaigns', 'campaign-20270115T080005Z', 'CAMPAIGN.json')
        os.makedirs(os.path.dirname(rec))
        episodes = [{'scenario': s, 'episode_id': e, 'outcome': 'VALID', 'result': 'VALID_EPISODE', 'cleanup': 'CLEAN',
                     'cluster': c, 'run_dir': os.path.join(store, d, 'runs', e)}
                    for s, e, c, d in (('F01', eps[0], 'odys-local', ''), ('F03', eps[1], 'odys-local-2', 'clusters/odys-local-2'))]
        episodes.append({'scenario': 'F05', 'episode_id': eps[2], 'outcome': 'FAILED', 'result': 'INVALID_EPISODE', 'cleanup': 'CLEAN',
                         'cluster': 'odys-local', 'run_dir': os.path.join(store, 'runs', eps[2])})
        with open(rec, 'w') as fh:
            json.dump({'schema': ep.SCHEMA_LOCAL_CAMPAIGN, 'campaign_id': 'campaign-20270115T080005Z', 'status': 'RUNNING',
                       'episodes': episodes}, fh)
        out = os.path.join(tempfile.mkdtemp(), 'campaign', 'evidence')
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0)
        first = os.path.join(out, 'brain', eps[0] + '.brainview.json')
        before = os.stat(first)
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[1]], append=True), 0)
        with open(os.path.join(out, 'brain', 'BRAIN-INDEX.json')) as fh:
            idx = json.load(fh)
        with open(os.path.join(out, 'evaluator', 'SCENARIOS.json')) as fh:
            scen = json.load(fh)
        self.assertEqual([e['episode_id'] for e in idx['episodes']], eps[:2])
        self.assertEqual([(s['scenario'], s['episode_id']) for s in scen['scenarios']], [('F01', eps[0]), ('F03', eps[1])])
        self.assertEqual((os.stat(first).st_mtime_ns, os.stat(first).st_ino), (before.st_mtime_ns, before.st_ino), 'never rewritten')
        for e in eps[:2]:
            with open(os.path.join(out, 'brain', e + '.brainview.json'), 'rb') as fh:
                self.assertEqual(fh.read(), bodies[e])
        self.assertEqual(ep.verify(out), 0)
        with self.assertRaisesRegex(SystemExit, 'in none of the campaign records'):
            ep.build(store, out, [rec], episodes=['ep-00000000000000000099'], append=True)
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[2]], append=True), 1, 'an invalid episode is not exported')
        with open(os.path.join(out, 'brain', 'BRAIN-INDEX.json')) as fh:
            self.assertEqual(len(json.load(fh)['episodes']), 2, 'and the pack stays as it was')
        with self.assertRaisesRegex(SystemExit, 'not empty'):
            ep.build(store, out, [rec], episodes=[eps[1]])
        with self.assertRaisesRegex(SystemExit, '--append adds'):
            ep.build(store, os.path.join(tempfile.mkdtemp(), 'x'), [rec], append=True)

    def campaign(self, n=2):
        """A store with n sealed VALID episodes of one `odys run` campaign record."""
        store = tempfile.mkdtemp()
        eps = ['ep-0000000000000000000%d' % (i + 1) for i in range(n)]
        for e in eps:
            sealed_episode(os.path.join(store, 'runs', e, 'state', 'run'), e)
        rec = os.path.join(store, 'campaigns', 'campaign-20270115T080005Z', 'CAMPAIGN.json')
        os.makedirs(os.path.dirname(rec))
        with open(rec, 'w') as fh:
            json.dump({'schema': ep.SCHEMA_LOCAL_CAMPAIGN, 'campaign_id': 'campaign-20270115T080005Z', 'status': 'RUNNING',
                       'episodes': [{'scenario': 'F0%d' % (i + 1), 'episode_id': e, 'outcome': 'VALID', 'result': 'VALID_EPISODE',
                                     'cleanup': 'CLEAN', 'cluster': 'odys-local', 'run_dir': os.path.join(store, 'runs', e)}
                                    for i, e in enumerate(eps)]}, fh)
        return store, rec, eps, os.path.join(tempfile.mkdtemp(), 'campaign', 'evidence')

    def test_appending_an_episode_again_from_the_same_sealed_input_changes_nothing(self):
        store, rec, eps, out = self.campaign()
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0)
        idx = os.path.join(out, 'brain', 'BRAIN-INDEX.json')
        with open(idx, 'rb') as fh:
            before = fh.read()
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0, 'a retried post-seal: verified, a no-op')
        with open(idx, 'rb') as fh:
            self.assertEqual(fh.read(), before)
        with open(os.path.join(out, 'brain', eps[0] + '.brainview.json'), 'ab') as fh:
            fh.write(b' ')
        with self.assertRaisesRegex(SystemExit, 'already holds %s from another sealed input' % eps[0]):
            ep.build(store, out, [rec], episodes=[eps[0]], append=True)

    def test_a_view_left_by_an_interrupted_append_is_replaced(self):
        store, rec, eps, out = self.campaign()
        os.makedirs(os.path.join(out, 'brain'))
        for e in eps:                                     # cut off after the view, before the index: first and later episode
            with open(os.path.join(out, 'brain', e + '.brainview.json'), 'wb') as fh:
                fh.write(b'partial')
            self.assertEqual(ep.build(store, out, [rec], episodes=[e], append=True), 0, e)
        with open(os.path.join(out, 'brain', 'BRAIN-INDEX.json')) as fh:
            self.assertEqual([x['episode_id'] for x in json.load(fh)['episodes']], eps)
        self.assertEqual(ep.verify(out), 0)
        with open(os.path.join(out, 'brain', 'stray.json'), 'w') as fh:
            fh.write('{}')
        os.remove(os.path.join(out, 'brain', 'BRAIN-INDEX.json'))
        with self.assertRaisesRegex(SystemExit, 'not an evidence pack'):
            ep.build(store, out, [rec], episodes=[eps[0]], append=True)

    def test_a_retried_append_of_an_episode_that_failed_its_checks_fails_them_again(self):
        store, rec, eps, out = self.campaign()
        with mock.patch.object(ep.bo, 'leakage_precheck', lambda v: (['key truth at $.x is not in the brainview allowlist'], {})):
            self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 1)
            self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 1, 'the retry runs the checks again')
        with open(os.path.join(out, 'brain', 'BRAIN-INDEX.json')) as fh:
            self.assertEqual([(e['episode_id'], e['leakage_precheck']) for e in json.load(fh)['episodes']], [(eps[0], 'FAIL')])
        self.assertFalse(os.path.exists(os.path.join(out, 'appended', eps[0] + '.json')), 'no pass is recorded')
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0, 'once the checks pass, it is replaced')
        self.assertEqual(common_read(os.path.join(out, 'appended', eps[0] + '.json'))['checks'], 'PASS')

    def test_a_held_episode_without_its_recorded_pass_is_exported_and_checked_again(self):
        store, rec, eps, out = self.campaign()
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0)
        verdict = os.path.join(out, 'appended', eps[0] + '.json')
        self.assertEqual(common_read(verdict)['brainview_sha256'], common_read(os.path.join(out, 'brain', 'BRAIN-INDEX.json'))['episodes'][0]['brainview_sha256'])
        os.remove(verdict)                                # cut off after the indexes, before the pass was recorded
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0)
        self.assertTrue(os.path.isfile(verdict))
        self.assertEqual([e['episode_id'] for e in common_read(os.path.join(out, 'brain', 'BRAIN-INDEX.json'))['episodes']], [eps[0]])
        self.assertEqual(ep.verify(out), 0)

    def test_a_first_append_cut_off_between_the_two_indexes_is_repaired(self):
        store, rec, eps, out = self.campaign()
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0)
        os.remove(os.path.join(out, 'evaluator', 'SCENARIOS.json'))
        shutil.rmtree(os.path.join(out, 'appended'))
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[1]], append=True), 0, 'a later episode is not refused for good')
        self.assertEqual(ep.build(store, out, [rec], episodes=[eps[0]], append=True), 0)
        self.assertEqual([x['episode_id'] for x in common_read(os.path.join(out, 'evaluator', 'SCENARIOS.json'))['scenarios']], [eps[1], eps[0]])
        os.remove(os.path.join(out, 'evaluator', 'SCENARIOS.json'))
        with self.assertRaisesRegex(SystemExit, 'cut off.*recorded pass'):
            ep.build(store, out, [rec], episodes=[eps[0]], append=True)


def common_read(path):
    with open(path) as fh:
        return json.load(fh)


if __name__ == '__main__':
    unittest.main()
