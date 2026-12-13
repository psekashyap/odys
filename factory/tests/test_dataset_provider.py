"""Tests for the dataset provider (tools/dataset_provider.py), the feature schema (episode_features.py), the plan-bound episode
release (tools/evidence_regression.episode_release) and the store-relative attempt-ledger root (attempts.py). Synthetic inputs plus
one read-only real-episode smoke (skipped when the lab store is absent).

  nice -n 19 python3 -I -B factory/tests/test_dataset_provider.py
"""
import copy
import json
import os
import random
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import attempts as at, common, episode_features as ef  # noqa: E402
from factory.tools import dataset_provider as dp, evidence_regression as er, qualify_readiness as qr  # noqa: E402
sys.path.append(os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))), 'tools', 'check'))
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

STORE = os.path.expanduser('~/factory-store')
REAL = os.path.join(STORE, 'factory', '20261113T220558Z', 'campaign', 'episodes', 'f02', 'a1')


def wj(obj, path):
    with open(path, 'w') as f:
        json.dump(obj, f)


def world(names, seed=1):
    """A synthetic world with arbitrary service names (no fixed names or counts)."""
    rnd = random.Random(seed)
    svcs = [{'name': n, 'slots': {'routes': []}} for n in names]
    edges = [{'from': names[i], 'to': names[i + 1], 'kind': 'sync'} for i in range(len(names) - 1)]
    edges.append({'from': names[0], 'to': names[-1], 'kind': 'async', 'queue': 'q-x'})
    return {'services': svcs, 'edges': edges, 'queues': [{'name': 'q-x', 'producer': names[0], 'consumer': names[-1]}],
            'datastores': [{'name': 'db-' + str(rnd.randint(0, 9)), 'kind': 'redis', 'services': [names[1]]}],
            'traffic': {'entry_services': [names[0]]}, 'regime': 'synthetic', 'load_profile': {'load_profile': 'L'}}


def counter(t0, n, step, rate, reset_at=None):
    out, v = [], 0.0
    for i in range(n):
        t = t0 + i * step
        if reset_at is not None and i == reset_at:
            v = 0.0
        out.append((t, v))
        v += rate * step
    return out


class TestSeries(unittest.TestCase):
    def test_increase_reset_gap_missing_vs_zero(self):
        s = counter(0, 11, 15, 2.0)
        self.assertEqual(ef.increase(s, 0, 150, 30)[0], 300.0)
        r = counter(0, 11, 15, 2.0, reset_at=5)
        inc, cov, resets = ef.increase(r, 0, 150, 30)
        self.assertEqual(resets, 1)
        self.assertEqual(inc, 270.0)            # the reset interval contributes the new value (0), never a negative
        gap = [x for x in s if not 30 < x[0] < 120]
        self.assertEqual(ef.increase(gap, 0, 150, 30)[1], 60.0)   # the 90 s gap is skipped, not bridged
        self.assertEqual(ef.increase(s, 1000, 2000, 30), (None, 0.0, 0))           # missing
        flat = [(t, 5.0) for t, _ in s]
        self.assertEqual(ef.increase(flat, 0, 150, 30)[0], 0.0)                    # measured zero

    def test_hist_quantile(self):
        self.assertIsNone(ef.hist_quantile({'0.1': 0, '+Inf': 0}, 0.95))
        self.assertAlmostEqual(ef.hist_quantile({'0.1': 50, '0.2': 100, '+Inf': 100}, 0.5), 0.1)

    def test_windows_never_guessed(self):
        man = {'phases': {'baseline': {'start': '2026-01-01T00:00:00Z'}, 'observation': {'end': '2026-01-01T00:10:00Z'},
                          'faults': [{'recovery': {'end': '2026-01-01T00:08:00Z'}}]}}
        w = ef.windows(man, [{'fault_id': 'F-X', 'applied_at': '2026-01-01T00:03:00Z'}])
        self.assertIsNotNone(w['windows']['healthy'])
        self.assertIsNone(w['windows']['fault'])
        self.assertTrue(any('removed_at' in x for x in w['reasons']))
        self.assertIsNone(ef.windows(man, [])['windows']['healthy'])


class TestFeatures(unittest.TestCase):
    def _series(self, names, slow):
        out = []
        for n in names:
            rate = 1.0
            out.append(({'__name__': 'http_requests_total', 'service': n, 'status': '200'}, counter(0, 41, 15, rate)))
            err = counter(0, 41, 15, 0.0)
            if n == slow:
                err = [(t, 0.0 if t < 300 else (t - 300) * 0.5 if t <= 450 else 75.0) for t, _ in err]
            out.append(({'__name__': 'http_requests_total', 'service': n, 'status': '500'}, err))
            for le, frac in (('0.01', 0.9), ('0.1', 1.0), ('+Inf', 1.0)):
                b = [(t, t * (frac if not (n == slow and 300 <= t <= 450 and le == '0.01') else 0.1)) for t, _ in counter(0, 41, 15, 1)]
                out.append(({'__name__': 'http_request_duration_seconds_bucket', 'service': n, 'le': le}, b))
        return out

    def test_topology_scale_and_label_conditioned(self):
        for k in (3, 7, 12):
            names = ['n%02d-%d' % (i, k) for i in range(k)]
            wd = world(names, k)
            wins = {'windows': {'healthy': [0, 300], 'fault': [300, 450], 'recovery': [450, 500], 'post': [500, 600]},
                    'reasons': [], 'per_fault': []}
            f = ef.extract(wd, wins, self._series(names, names[1]), 30.0, [(10.0, False), (None, False)], None, [], [names[1]])
            self.assertEqual(f['schema'], 'odys.factory.v2.features.v1')
            self.assertEqual(f['topology']['service_count'], k)
            self.assertEqual(sorted(f['per_service']), sorted(names))
            self.assertEqual(f['topology']['edge_counts']['async'], 1)
            fr = f['per_service'][names[1]]['fault']
            self.assertGreater(fr['error_rate'], 0)
            self.assertIn(names[1], f['recovery_structure']['affected_services'])
            self.assertEqual(f['label_conditioned']['distance'][names[1]], 0)
            self.assertIsNone(f['observations']['traces'])                       # absent source = None, never zero
            self.assertEqual(f['observations']['logs']['bad_timestamps'], 1)
            self.assertAlmostEqual(f['aggregate']['healthy']['all']['workload_normalized_throughput'], 1.0)
            self.assertIn('LABEL-CONDITIONED', f['label_conditioned']['note'])

    def test_parse_series_counts_bad_timestamps(self):
        docs = [{'series': [{'labels': {'__name__': 'x'}, 'samples': [{'timestamp': '10', 'value': '1'}, {'timestamp': 'bad', 'value': '1'},
                                                                     {'timestamp': '99999', 'value': '1'}, {'timestamp': '20', 'value': 'nan'}]}]}]
        s, bad = dp.parse_series(docs, [0, 100], 30)
        self.assertEqual(s[0][1], [(10.0, 1.0)])
        self.assertEqual(bad, {'unparseable': 2, 'out_of_span': 1})


class TestSplit(unittest.TestCase):
    def recs(self, n_worlds, per=3):
        return [('ep-%02d-%d' % (w, e), ('%02x' % w) * 32) for w in range(n_worlds) for e in range(per)]

    def test_no_world_in_two_partitions_and_calibration_disjoint(self):
        m = dp.build_split(self.recs(9))
        self.assertTrue(m['ok'], m.get('leaks'))
        parts = {}
        for g in m['groups']:
            parts.setdefault(g['world_bundle_sha256'], set()).add(g['split'])
        self.assertTrue(all(len(v) == 1 for v in parts.values()))
        self.assertTrue(all(m['group_counts'][n] >= 1 for n, _ in dp.DEFAULT_SPLITS))
        r = list(reversed(self.recs(9)))
        self.assertEqual(dp.build_split(r)['groups'], m['groups'])       # input order never matters
        bad = copy.deepcopy(m)
        bad['groups'].append(dict(bad['groups'][0], split='test' if bad['groups'][0]['split'] != 'test' else 'train'))
        self.assertTrue(any('GROUP_IN_MORE_THAN_ONE_SPLIT' in x for x in dp.check_split(bad)))

    def test_partition_is_stable_when_worlds_are_added(self):
        # adding a world never moves an existing world to another partition (no cross-snapshot leak)
        a = {g['world_bundle_sha256']: g['split'] for g in dp.build_split(self.recs(12))['groups']}
        b = {g['world_bundle_sha256']: g['split'] for g in dp.build_split(self.recs(40))['groups']}
        self.assertTrue(all(b[w] == p for w, p in a.items()), 'an existing world changed partition')

    def test_refusals(self):
        self.assertFalse(dp.build_split(self.recs(3))['ok'])
        self.assertIn('never defaulted', dp.build_split([('ep-a', None)])['refusal'])
        self.assertIn('two worlds', dp.build_split([('ep-a', 'a' * 64), ('ep-a', 'b' * 64)])['refusal'])


def record(**kw):
    v = {'sealed': True, 'seal_ok': True, 'archive_present': True, 'archive_ok': True, 'archive_entries_ok': True, 'archive_problems': [],
         'release_bound': True, 'release_problems': [], 'provenance_matches_release': True, 'identity_problems': [],
         'journals_sealed': True, 'world_sealed': True, 'telemetry_sealed': ['x']}
    v.update(kw.pop('verification', {}))
    fac = {'execution': 'VALID_EPISODE', 'effect': 'OBSERVED', 'recovery': 'RECOVERED', 'cleanup': 'CLEAN', 'guard': 'X'}
    fac.update(kw.pop('factory', {}))
    feats = {'windows': {'healthy': [0, 300], 'fault': [300, 400], 'recovery': [400, 450], 'post': [450, 500]}, 'window_reasons': [],
             'aggregate': {'healthy': {'all': {'requests': 100}}}, 'per_fault_windows': [{'fault_id': 'F-X', 'window': [300, 400],
                                                                                         'applied_at': 'a', 'removed_at': 'b'}],
             'label_conditioned': None, 'recovery_structure': {}, 'quality': {}}
    r = {'verification': v, 'labels': {'factory': fac, 'scenario': kw.pop('scenario', 'F99'), 'actuators': ['F-X'],
                                        'evaluator_outcome': {'faults': [{'actuation': 'APPLIED'}]}},
         'quality': {'telemetry_quality': kw.pop('tq', 'CLEAN'), 'qualify_axes': {}, 'baseline_noise': {}, 'not_assessed_windows': 0,
                     'release_assurance': kw.pop('ra', 'INDEPENDENT_REBUILD')},
         'features': feats, 'identity': {'world_bundle_sha256': 'a' * 64, 'release': {'revision': 'r', 'release_id': 'x'},
                                         'source_revision': 'r', 'episode_seed': 1, 'generator_sha': 'g'}}
    r['admission'] = dp.admit(r)
    return r


def gov(contracts=None, cal=1):
    return {'science_policy': {'policy_id': 'p', 'status': 'PROPOSED'},
            'frozen_qualify_contracts': contracts or {}, 'calibration_registry': {'calibrations': cal}}


class TestAdmissionAndQualify(unittest.TestCase):
    def test_admission_classes(self):
        self.assertEqual(record()['admission']['structural'], 'ADMITTED')
        self.assertEqual(record(factory={'execution': 'INVALID_EPISODE'})['admission']['structural'], 'REJECTED')
        inc = record(factory={'execution': 'INCONCLUSIVE_EPISODE'})
        self.assertEqual(inc['admission']['structural'], 'INSUFFICIENT_EVIDENCE')       # inconclusive is never upgraded or failed
        self.assertNotEqual(dp.qualify(inc, gov(), {'ok': False}, {})['verdict'], 'QUALIFIED')
        self.assertEqual(record(verification={'archive_entries_ok': False})['admission']['structural'], 'REJECTED')
        self.assertEqual(record(verification={'release_bound': False})['admission']['structural'], 'REJECTED')
        self.assertEqual(record(verification={'archive_present': False})['admission']['structural'], 'INSUFFICIENT_EVIDENCE')
        self.assertEqual(record(tq='UNCERTAIN')['admission']['structural'], 'INSUFFICIENT_EVIDENCE')
        self.assertEqual(record(factory={'cleanup': 'CLEANUP_UNKNOWN'})['admission']['structural'], 'INSUFFICIENT_EVIDENCE')
        r = record(factory={'recovery': 'NOT_RECOVERED'})
        self.assertEqual(r['admission']['structural'], 'ADMITTED')       # a genuine failed recovery is a label, not a defect

    def split_for(self, r, part='test'):
        return {'ok': True, 'partition_of': {r['identity']['world_bundle_sha256']: part}, 'leaks': []}

    def test_qualify_needs_evidence_not_an_adoption_record(self):
        # Rule 4: no approval chain. The science policy's status is recorded, never required; QUALIFIED still needs the data
        # and evidence (a frozen QUALIFY contract, calibrations, release assurance, an authoritative Gate-A guard).
        r = record()
        q = dp.qualify(r, gov(contracts={'F99': 'x'}), self.split_for(r), {})
        self.assertFalse([m for m in q['missing_requirements'] if 'adopt' in m or 'PROPOSED' in m], q['missing_requirements'])
        self.assertNotEqual(q['verdict'], 'QUALIFIED')
        q = dp.qualify(r, gov(), self.split_for(r), {})
        self.assertNotEqual(q['verdict'], 'QUALIFIED')
        self.assertTrue(any('no frozen' in m for m in q['missing_requirements']))
        from factory import science_policy as sp
        self.assertNotIn('adopted', dp.governance(sp.default_policy())['science_policy'])

    def test_rejections_and_criteria_ids(self):
        r = record(factory={'recovery': 'NOT_RECOVERED'})
        q = dp.qualify(r, gov(), self.split_for(r), {})
        self.assertEqual(q['verdict'], 'REJECTED')
        self.assertIn('recovery', q['failed'])
        ids = [c['id'] for c in q['criteria']]
        for k in ('provenance', 'healthy_reference_validity', 'fault_application', 'observable_manifestation', 'causal_attribution',
                  'recovery', 'telemetry_completeness', 'statistical_uncertainty', 'split_independence', 'unseen_world_evaluation',
                  'reproducibility', 'governance'):
            self.assertIn(k, ids)
        self.assertTrue(all(c['explanation'] and c['evidence_refs'] for c in q['criteria']))
        q = dp.qualify(record(), gov(), {'ok': False, 'refusal': 'few worlds'}, {})
        self.assertEqual({c['id']: c['status'] for c in q['criteria']}['split_independence'], 'INSUFFICIENT_EVIDENCE')
        st = lambda **kw: {c['id']: c['status'] for c in dp.qualify(record(verification=kw), gov(), {'ok': False}, {})['criteria']}
        self.assertEqual(st(archive_present=False, archive_ok=False)['provenance'], 'INSUFFICIENT_EVIDENCE')   # absent != mismatch
        self.assertEqual(st(archive_ok=False)['provenance'], 'FAIL')


class TestEpisodeRelease(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='rel-')
        self.store = os.path.join(self.d, 'store')
        os.makedirs(os.path.join(self.store, 'releases'))
        wj({}, os.path.join(self.store, 'STORE.json'))
        rev = 'ab' * 20
        cand = os.path.join(self.store, 'releases', 'CANDIDATE.json')
        wj({'source': {'revision': rev}}, cand)
        self.rd = os.path.join(self.store, 'runs', 'ep-x')
        os.makedirs(os.path.join(self.rd, 'config'))
        plan = common.stamp({'release': {'revision': rev, 'release_id': 'R', 'candidate_sha256': common.sha256_file(cand)}})
        p = os.path.join(self.rd, 'PLAN.json')
        wj(plan, p)
        wj({'plan_sha256': common.sha256_file(p)}, os.path.join(self.rd, 'OPERATOR-GO.json'))
        wj({'experiment_env': {'ARENA_FACTORY_EXPECT_VCS_REVISION': rev}}, os.path.join(self.rd, 'config', 'RUNNER.json'))
        self.rev = rev

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_bound_and_tampered(self):
        self.assertEqual(er.episode_release(self.rd)['revision'], self.rev)
        wj({'experiment_env': {'ARENA_FACTORY_EXPECT_VCS_REVISION': 'cd' * 20}}, os.path.join(self.rd, 'config', 'RUNNER.json'))
        self.assertIsNone(er.episode_release(self.rd)['revision'])
        os.remove(os.path.join(self.rd, 'config', 'RUNNER.json'))
        self.assertEqual(er.episode_release(self.rd)['revision'], self.rev)
        with open(os.path.join(self.rd, 'PLAN.json'), 'a') as f:
            f.write(' ')                                   # bytes are no longer the authorized plan
        self.assertIsNone(er.episode_release(self.rd)['revision'])
        self.assertIn('no readable', er.episode_release(self.d)['problems'][0])


class TestAttemptsRoot(unittest.TestCase):
    def test_store_relative_and_legacy_refusal(self):
        self.assertTrue(at.DEFAULT_ROOT.startswith(at.DEFAULT_STORE + os.sep))
        self.assertNotIn('day9-ops', at.DEFAULT_ROOT)
        d = tempfile.mkdtemp(prefix='legacy-')
        old = at.LEGACY_ROOT
        try:
            at.LEGACY_ROOT = d
            self.assertIsNone(at._legacy_problem())
            wj({}, os.path.join(d, 'x.jsonl'))
            with self.assertRaises(at.LedgerError):
                at.AttemptLedger().entries(at.subject_id('ab' * 32, 'F06'))
            led = at.AttemptLedger(test_root=os.path.join(d + '-t', 'ledger'))   # test ledgers are unaffected
            self.assertEqual(led.entries(at.subject_id('ab' * 32, 'F06')), [])
        finally:
            at.LEGACY_ROOT = old
            shutil.rmtree(d)


class TestTrainingDecision(unittest.TestCase):
    def rec(self, reasons=(), disposition='TRAINABLE'):
        return {'readiness': {'reasons': [], 'training_eligibility': 'ELIGIBLE'}, 'qualify': {'verdict': 'QUALIFIED'},
                'admission': {'structural': 'ADMITTED'},
                'factory_dataset_decision': {'disposition': disposition, 'reasons': list(reasons)}}

    def test_an_intervened_episode_is_never_trainable(self):
        self.assertEqual(dp.training_decision(self.rec()), ('ELIGIBLE', []))
        # even with everything else ELIGIBLE (an adopted policy, QUALIFIED): INTERVENED is never trainable
        self.assertEqual(dp.training_decision(self.rec(['INTERVENED'], 'TRAINABLE')), ('NOT_TRAINABLE', ['INTERVENED']))
        e, why = dp.training_decision(self.rec(['INTERVENED'], 'REJECT'))
        self.assertEqual((e, 'INTERVENED' in why, 'FACTORY_DATASET_INTERVENED' in why), ('NOT_TRAINABLE', True, True))

    def test_a_journal_attribution_alone_is_never_trainable(self):
        """Item 8: the fault journal's replaced_by_remediation / cleared_by_remediation record is enough, whatever the Go
        dataset record says (an older or missing one)."""
        r = self.rec()
        r['intervention'] = qr.intervention([JOURNAL_REPLACED], r['factory_dataset_decision'])
        self.assertEqual(dp.training_decision(r), ('NOT_TRAINABLE', ['INTERVENED']))
        r['intervention'] = qr.intervention([{'fault_id': 'http-error'}], r['factory_dataset_decision'])
        self.assertEqual(dp.training_decision(r), ('ELIGIBLE', []))                     # the twin without the record


JOURNAL_REPLACED = {'fault_id': 'http-error', 'replaced_by_remediation': {'decision_id': 'gov:dec-1', 'pre_intervention_sha256': 'a' * 64,
                                                                         'at': '2026-01-01T00:04:17Z'}}


class TestIntervenedEpisodes(unittest.TestCase):
    """Item 8: an episode an ODYS remediation intervened in stays VALID (admitted, its verdict untouched) but never enters
    detector training: the readiness record (the JSONL the world-group splitter reads; only ELIGIBLE enters a split) and the
    provider's training decision both say NOT trainable, with the reason INTERVENED and where it was read."""

    def test_intervention_sources(self):
        none = qr.intervention([{'fault_id': 'http-error'}], {'disposition': 'TRAINABLE', 'reasons': []})
        self.assertEqual((none['intervened'], none['sources'], none['records']), (False, [], []))
        j = qr.intervention([JOURNAL_REPLACED], None)
        self.assertEqual((j['intervened'], j['sources']), (True, ['FAULT_JOURNAL']))
        self.assertEqual(j['records'], [{'kind': 'REPLACED_BY_REMEDIATION', 'fault_id': 'http-error', 'decision_id': 'gov:dec-1',
                                         'pre_intervention_sha256': 'a' * 64, 'at': '2026-01-01T00:04:17Z'}])
        g = qr.intervention([], {'disposition': 'REJECT', 'reasons': ['INTERVENED']})
        self.assertEqual((g['intervened'], g['sources']), (True, ['GO_DATASET_DECISION']))
        c = qr.intervention([dict(JOURNAL_REPLACED, replaced_by_remediation=None, cleared_by_remediation={'decision_id': 'd'})],
                            {'reasons': ['INTERVENED']})
        self.assertEqual((c['sources'], c['records'][0]['kind']), (['FAULT_JOURNAL', 'GO_DATASET_DECISION'], 'CLEARED_BY_REMEDIATION'))

    def run_dir(self, journal):
        d = tempfile.mkdtemp(prefix='intervened-')
        self.addCleanup(shutil.rmtree, d, ignore_errors=True)
        os.makedirs(os.path.join(d, 'run', 'state', 'run', 'journal', 'ep-x'), mode=0o700)
        wj({'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED'},
            'verdict': {'episode_id': 'ep-x', 'execution_validity': 'VALID', 'recovery': 'RECOVERED'},
            'steps': [{'family': 'F03'}]}, os.path.join(d, 'EPISODE.json'))
        wj(journal, os.path.join(d, 'run', 'state', 'run', 'journal', 'ep-x', 'http-error.json'))
        return os.path.join(d, 'EPISODE.json'), os.path.join(d, 'run')

    def test_readiness_records_the_reason_and_keeps_the_episode_valid(self):
        a = qr.assess(*self.run_dir(JOURNAL_REPLACED))
        self.assertIn('INTERVENED', a['reasons'])
        self.assertEqual(a['training_eligibility'], 'NOT_ELIGIBLE')
        self.assertEqual((a['intervention']['intervened'], a['intervention']['sources']), (True, ['FAULT_JOURNAL']))
        self.assertIs(a['checks']['execution'], True)                       # VALID stays VALID
        twin = qr.assess(*self.run_dir({'fault_id': 'http-error'}))
        self.assertNotIn('INTERVENED', twin['reasons'])
        self.assertIs(twin['intervention']['intervened'], False)

    def test_provider_admission_stays_admitted_and_notes_it(self):
        r = record()
        r['intervention'] = qr.intervention([JOURNAL_REPLACED], None)
        adm = dp.admit(r)
        self.assertEqual(adm['structural'], 'ADMITTED')                   # a VALID episode, admitted (a world is still placed)
        self.assertTrue(any(n.startswith('INTERVENED') for n in adm['notes']), adm['notes'])
        self.assertEqual(dp.admit(record())['notes'], [])


@lab(os.path.isdir(REAL))
class TestRealEpisodeSmoke(unittest.TestCase):
    def test_one_sealed_episode(self):
        from factory import qualify_transfer as qt, science_policy as sp
        from factory.tools import qualify_replay as rp
        rp._RA['store'] = STORE
        r = dp.process(os.path.join(REAL, 'lifecycle', 'EPISODE.json'), os.path.join(REAL, 'run'), STORE,
                       qt.load_registry(qt.REGISTRY_PATH), sp.default_policy())
        self.assertTrue(r['verification']['archive_entries_ok'])
        self.assertTrue(r['verification']['release_bound'])
        self.assertEqual(r['identity']['release']['revision'], r['identity']['source_revision'])
        self.assertEqual(r['features']['topology']['service_count'], r['workload_audit']['world_service_count'])
        self.assertIsNotNone(r['workload_audit']['measured_baseline_median_rps'])
        self.assertEqual(r['admission']['structural'], 'ADMITTED')
        r['record_key'] = r['identity']['episode_id']
        g = dp.governance(sp.default_policy())
        r['partition'] = None
        r['qualify'] = dp.qualify(r, g, {'ok': False, 'refusal': 'single record'}, {})
        self.assertEqual(r['qualify']['verdict'], 'INSUFFICIENT_EVIDENCE')      # PROPOSED policy: never QUALIFIED
        r['training_eligibility'], r['training_reasons'] = 'NOT_TRAINABLE', ['FACTORY_NOT_QUALIFIED']
        out = tempfile.mkdtemp(prefix='snap-')
        try:
            path, sha = dp.write_snapshot(out, [r], {'ok': False}, g, STORE)
            m = common.read_json(os.path.join(path, 'MANIFEST.json'))
            self.assertTrue(common.verify_stamp(m))
            self.assertEqual(m['content_sha256'], sha)
            with self.assertRaises(SystemExit):
                dp.write_snapshot(out, [r], {'ok': False}, g, STORE)            # write-once
        finally:
            for dp_, dn, fn in os.walk(out):
                os.chmod(dp_, 0o755)
            shutil.rmtree(out)


if __name__ == '__main__':
    unittest.main()
