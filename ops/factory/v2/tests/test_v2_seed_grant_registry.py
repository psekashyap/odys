"""Tests for V2 seed ledger, authorization grants and the Qualification Registry (stdlib unittest; temp stores only).

  python3 -I -B ops/factory/v2/tests/test_v2_seed_grant_registry.py
"""
import copy
import datetime
import hashlib
import json
import os
import stat
import sys
import tempfile
import threading
import unittest
import unittest.mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import admission, common, grants, registry, seeds, spec as specmod  # noqa: E402
import test_v2_core as core  # noqa: E402

GEN = '0123456789abcdef0123456789abcdef01234567'
H = lambda s: hashlib.sha256(s.encode()).hexdigest()  # noqa: E731


def rj(p):
    with open(p) as f:
        return json.load(f)


def wj(p, obj):
    with open(p, 'w') as f:
        json.dump(obj, f)


def wt(p, text, mode='w'):
    with open(p, mode) as f:
        f.write(text)


def adopted_domain():
    d = seeds.candidate_domain(generator_sha256=GEN)
    d['status'] = 'ADOPTED'
    return d


def v1_like_forbidden():
    return {'ranges': [{'start': 1200000000, 'end': 1800000000, 'basis': 'D1'},
                       {'start': 1901000000, 'end': 1919000000, 'basis': 'X32 FO1 reservation'},
                       {'start': 1920000000, 'end': 1984000000, 'basis': 'C15'}],
            'seeds': {}, 'sources': []}


class Tmp(unittest.TestCase):
    def setUp(self):
        self.td = tempfile.TemporaryDirectory()
        self.dir = self.td.name
        self.store = os.path.join(self.dir, 'store')
        self.d = adopted_domain()

    def tearDown(self):
        for root, dirs, files in os.walk(self.dir):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o755)
        self.td.cleanup()

    def ledger(self, forbidden=None):
        return seeds.Ledger(self.store, self.d, forbidden or v1_like_forbidden())

    def write(self, name, text):
        p = os.path.join(self.dir, name)
        with open(p, 'w') as f:
            f.write(text)
        return p


class TestDerivation(Tmp):
    def test_v1_golden_hash_core(self):
        # arena/internal/factory/production/d9_rev3_test.go rev2GoldenSeeds128 (embedded pilot authority, 6 slots x c 0..127)
        h = hashlib.sha256()
        for slot in range(6):
            for c in range(128):
                h.update(b'%d,' % seeds.v1_seed_at('arena.factory.production-selector.d9.v1', 'D9_MULTISEED_PILOT_V1', GEN, 1,
                                                   slot, c, 1200000000, 600000000))
        self.assertEqual(h.hexdigest(), '251db1392fed22558371bf06805e64d70c365b2a8e1892b21203d4736c73aa49')

    def test_partition_seeds_in_subdomain_and_deterministic(self):
        self.assertEqual(seeds.n_partitions(self.d), 18)
        for k in range(18):
            s = seeds.derive_seed(self.d, k)
            self.assertEqual(seeds.partition_of(self.d, s), k)
            self.assertEqual(s, seeds.derive_seed(copy.deepcopy(self.d), k))
        self.assertEqual(seeds.case_id(self.d, 7), 'lr-d4-fo-p07')
        self.assertNotEqual(seeds.derive_seed(self.d, 0, 0), seeds.derive_seed(self.d, 0, 1))

    def test_domain_validation(self):
        self.assertEqual(seeds.validate_domain(self.d), [])
        bad = dict(self.d, case_id_format='lr-d4-p%02d')
        self.assertTrue(any('-fo-' in p for p in seeds.validate_domain(bad)))
        self.assertTrue(seeds.validate_domain(dict(self.d, per_partition_limit=2)))
        self.assertTrue(seeds.validate_domain(dict(self.d, end=1919000001)))
        with self.assertRaises(seeds.SeedRefused):
            seeds.derive_seed(seeds.candidate_domain(), 0)


class TestLedger(Tmp):
    def test_claim_consume_and_chain(self):
        L = self.ledger()
        s = seeds.derive_seed(self.d, 0)
        L.claim(s, 'lr-d4-fo-p00', 'G1')
        L.consume(s, 'ep-1', wallclock_s=600)
        self.assertEqual(L.states()[s]['state'], 'CONSUMED')
        self.assertTrue(L.verify()['ok'])
        self.assertEqual(L.usage('G1')['consumed'], [s])
        self.assertEqual(L.usage('G1')['wallclock_s'], 600)

    def test_refusals(self):
        L = self.ledger()
        s0, s1 = seeds.derive_seed(self.d, 0), seeds.derive_seed(self.d, 1)
        cases = [
            (1900000000, 'lr-d4-fo-p00', 'outside'),                          # outside the domain
            (s0, 'lr-d4-fo-p01', 'not partition'),                            # wrong case id
            (s0 + 1 if s0 + 1 < 1902000000 else s0 - 1, 'lr-d4-fo-p00', 'derived'),   # not the derived candidate
            (True, 'lr-d4-fo-p00', 'integer'),
        ]
        for seed, cid, msg in cases:
            with self.assertRaisesRegex(seeds.SeedRefused, msg):
                L.claim(seed, cid, 'G1')
        L.claim(s0, 'lr-d4-fo-p00', 'G1')
        with self.assertRaisesRegex(seeds.SeedRefused, 'already CLAIMED'):
            L.claim(s0, 'lr-d4-fo-p00', 'G1')
        with self.assertRaisesRegex(seeds.SeedRefused, 'limit 1'):    # a second claim in the partition
            L.claim(seeds.derive_seed(self.d, 0, 1), 'lr-d4-fo-p00', 'G1', c=1)
        L.consume(s0, 'ep-1')
        for fn in (lambda: L.consume(s0, 'ep-2'), lambda: L.retire(s0, 'x'), lambda: L.claim(s0, 'lr-d4-fo-p00', 'G2')):
            with self.assertRaises(seeds.SeedRefused):
                fn()
        L.claim(s1, 'lr-d4-fo-p01', 'G1')
        L.retire(s1, 'aborted')
        with self.assertRaisesRegex(seeds.SeedRefused, 'RETIRED'):
            L.consume(s1, 'ep-3')
        with self.assertRaisesRegex(seeds.SeedRefused, 'never claimed'):
            L.consume(seeds.derive_seed(self.d, 2), 'ep')

    def test_forbidden_range_and_seed(self):
        s = seeds.derive_seed(self.d, 3)
        fb = v1_like_forbidden()
        fb['ranges'].append({'start': 1904000000, 'end': 1905000000, 'basis': 'test range'})
        with self.assertRaisesRegex(seeds.SeedRefused, 'test range'):
            self.ledger(fb).claim(s, 'lr-d4-fo-p03', 'G1')
        fb = v1_like_forbidden()
        fb['seeds'][s] = 'V1 claim X'
        with self.assertRaisesRegex(seeds.SeedRefused, 'V1 claim X'):
            self.ledger(fb).claim(s, 'lr-d4-fo-p03', 'G1')

    def test_reservation_waiver_needs_the_domain_record(self):
        s = seeds.derive_seed(self.d, 0)
        self.d['supersedes_reservations'] = []
        with self.assertRaisesRegex(seeds.SeedRefused, 'X32 FO1'):
            self.ledger().claim(s, 'lr-d4-fo-p00', 'G1')

    def test_candidate_domain_admits_no_claim(self):
        self.d['status'] = 'CANDIDATE'
        with self.assertRaisesRegex(seeds.SeedRefused, 'not ADOPTED'):
            self.ledger().claim(seeds.derive_seed(self.d, 0), 'lr-d4-fo-p00', 'G1')

    def test_grant_max_seeds_under_lock(self):
        L = self.ledger()
        L.claim(seeds.derive_seed(self.d, 0), 'lr-d4-fo-p00', 'G1', max_for_grant=1)
        with self.assertRaisesRegex(seeds.SeedRefused, 'max_seeds 1'):
            L.claim(seeds.derive_seed(self.d, 1), 'lr-d4-fo-p01', 'G1', max_for_grant=1)

    def test_tamper_detected(self):
        L = self.ledger()
        L.claim(seeds.derive_seed(self.d, 0), 'lr-d4-fo-p00', 'G1')
        with open(L.path) as f:
            txt = f.read().replace('"G1"', '"G9"')
        wt(L.path, txt)
        with self.assertRaisesRegex(seeds.SeedRefused, 'chain broken'):
            L.states()

    def test_concurrent_claims_one_winner(self):
        L = self.ledger()
        s = seeds.derive_seed(self.d, 4)
        ok, errs = [], []

        def go():
            try:
                ok.append(seeds.Ledger(self.store, self.d, v1_like_forbidden()).claim(s, 'lr-d4-fo-p04', 'G1'))
            except seeds.SeedRefused as e:
                errs.append(e)
        ts = [threading.Thread(target=go) for _ in range(8)]
        [t.start() for t in ts]
        [t.join() for t in ts]
        self.assertEqual((len(ok), len(errs)), (1, 7))
        self.assertTrue(L.verify()['ok'])

    def test_verify_domain_report(self):
        rep = seeds.verify_domain(self.d, v1_like_forbidden())
        self.assertEqual(rep['verdict'], 'DISJOINT')
        self.assertEqual(rep['forbidden_ranges_overlapping'], 1)
        self.assertEqual(len(rep['overlapping_ranges_waived_self_reservation']), 1)
        fb = v1_like_forbidden()
        fb['seeds'][1905000123] = 'V1 claim'
        rep = seeds.verify_domain(self.d, fb)
        self.assertEqual((rep['verdict'], rep['v1_seeds_in_domain']), ('NOT_DISJOINT', [1905000123]))
        rep = seeds.verify_domain(dict(self.d, start=1915000000, end=1925000000, supersedes_reservations=[]), v1_like_forbidden())
        self.assertEqual(rep['verdict'], 'NOT_DISJOINT')

    def test_load_v1_forbidden_shape(self):
        lr = os.path.join(self.dir, 'lr')
        os.makedirs(lr + '/approved/factory')
        os.makedirs(lr + '/factory')
        wj(lr + '/' + seeds.V1_ALLOCATION, {'status': 'ADOPTED', 'forbidden_seed_ranges_added': [{'start': 1, 'end': 5, 'basis': 'b'}]})
        wt(lr + '/' + seeds.V1_CLAIMS, json.dumps({'campaign': 'C', 'seeds': [10, 11]}) + '\n')
        wt(lr + '/' + seeds.V1_RETIRED, json.dumps({'campaign': 'C', 'seed': 11, 'case_id': 'x'}) + '\n')
        fb = seeds.load_v1_forbidden(lr)
        self.assertEqual((len(fb['ranges']), sorted(fb['seeds']), fb['claimed'], fb['retired']), (1, [10, 11], 2, 1))
        self.assertEqual(len(fb['sources']), 3)
        rep = seeds.verify_domain(self.d, seeds.merge_forbidden(fb))
        self.assertEqual((rep['v1_claimed_seed_entries'], rep['v1_claimed_seeds_distinct'], rep['v1_retired_seeds_distinct'],
                          rep['v1_seeds_checked']), (2, 2, 1, 2))
        lst = self.write('fb.json', json.dumps([{'start': 7, 'end': 9, 'basis': 'x'}]))
        self.assertEqual(seeds.load_forbidden(lst)['ranges'][0]['end'], 9)



class TestOrdinals(Tmp):
    def test_store_bound_to_one_domain_record(self):   # delta review D-s2
        self.d = self.od(2)
        L = self.ledger()
        L.claim(seeds.derive_seed(self.d, 0, 0, 0), 'lr-d4-fo-p00', 'G1')
        self.d = adopted_domain()                        # an L = 1 variant of the same domain on the same store
        L1 = self.ledger()
        with self.assertRaisesRegex(seeds.SeedRefused, 'another domain record'):
            L1.claim(seeds.derive_seed(self.d, 9), 'lr-d4-fo-p09', 'G1')

    """WP3: per_partition_limit 1..3 with distinct ordinal case ids; L = 1 stays the reviewed record bit for bit."""
    def od(self, L=3, **kw):
        return dict(self.d, **dict({'per_partition_limit': L, 'ordinal_case_id_format': 'lr-d4-fo-p%02d-r%d',
                                    'claim_order': seeds.CLAIM_ORDER}, **kw))

    def small(self, L=3):
        """K = 2 partitions [1901000000, 1903000000) (claim order (0,0) (1,0) (0,1) (1,1) ...); its ledger has no forbidden set."""
        self.d = self.od(L, end=1903000000, supersedes_reservations=[])
        return self.ledger({'ranges': [], 'seeds': {}, 'sources': []})

    def test_l1_unchanged(self):
        self.assertEqual(seeds.validate_domain(self.d), [])
        self.assertEqual(seeds.case_id(self.d, 3), 'lr-d4-fo-p03')
        with self.assertRaises(seeds.SeedRefused):
            seeds.case_id(self.d, 3, 1)
        d3 = self.od()
        for k in range(18):   # ordinal 0 derives exactly the L = 1 seed
            self.assertEqual(seeds.derive_seed(d3, k, 0, 0), seeds.derive_seed(self.d, k, 0))

    def test_validation(self):
        self.assertEqual(seeds.validate_domain(self.od()), [])
        self.assertTrue(seeds.validate_domain(dict(self.d, per_partition_limit=2)))      # no ordinal format
        self.assertTrue(seeds.validate_domain(dict(self.od(), per_partition_limit=4)))   # above the cap
        self.assertTrue(seeds.validate_domain(dict(self.od(), ordinal_case_id_format='lr-d4-p%02d-r%d')))
        self.assertTrue(seeds.validate_domain(dict(self.od(), ordinal_case_id_format='lr-d4-fo-p%02d')))
        self.assertTrue(seeds.validate_domain(dict(self.d, ordinal_case_id_format='lr-d4-fo-p%02d-r%d')))
        self.assertTrue(seeds.validate_domain(dict(self.od(), per_partition_limit=True)))
        for bad in ({k: v for k, v in self.od().items() if k != 'claim_order'}, dict(self.od(), claim_order='k-major')):
            self.assertTrue(any('claim_order' in x for x in seeds.validate_domain(bad)))
        self.assertTrue(any('claim_order' in x for x in seeds.validate_domain(dict(self.d, claim_order=seeds.CLAIM_ORDER))))

    def test_case_ids_global_distinct_length_pattern(self):
        why = seeds.validate_domain(self.od(2, ordinal_case_id_format='lr-d4-fo-p%d%d'))   # (0,1) == (1,0) == lr-d4-fo-p01
        self.assertTrue(any("'lr-d4-fo-p01' is both (k=1, r=0) and (k=0, r=1)" in x for x in why), why)
        base = 'x' * 52 + '-fo-p%d' + 'y' * 5      # 63 chars at k < 10, 64 at k >= 10
        self.assertEqual(len(base % 0), 63)
        why = seeds.validate_domain(dict(self.d, case_id_format=base))
        self.assertTrue(why and all('k=1' in x and 'caseIDPattern' in x for x in why[:8]), why)
        why = seeds.validate_domain(self.od(2, ordinal_case_id_format='x' * 49 + '-fo-p%02d-r%d' + 'y' * 5))   # 64 at r = 1 only
        self.assertTrue(why and all('r=1' in x for x in why[:8]), why)
        for bad in ('LR-d4-fo-p%02d', 'lr-d4-fo-p%02d-', 'lr_d4-fo-p%02d', '-lr-d4-fo-p%02d'):
            self.assertTrue(any('caseIDPattern' in x for x in seeds.validate_domain(dict(self.d, case_id_format=bad))), bad)
        good = self.od()
        ids = [seeds.case_id(good, k, r) for k in range(18) for r in range(3)]
        self.assertEqual(len(set(ids)), 54)
        self.assertTrue(all(seeds.CASE_ID_RE.match(i) and '-fo-' in i and len(i) <= 15 for i in ids))

    def test_ordinal_seeds_distinct_in_partition(self):
        d3 = self.od()
        allseeds = set()
        for k in range(18):
            for r in range(3):
                s = seeds.derive_seed(d3, k, 0, r)
                self.assertEqual(seeds.partition_of(d3, s), k)
                allseeds.add(s)
        self.assertEqual(len(allseeds), 54)
        self.assertEqual(seeds.case_id(d3, 5, 2), 'lr-d4-fo-p05-r2')
        self.assertEqual(seeds.ordinal_of(d3, 5, 'lr-d4-fo-p05-r2'), 2)
        self.assertIsNone(seeds.ordinal_of(d3, 5, 'lr-d4-fo-p05-r3'))

    def test_ledger_limits(self):
        L = self.small(3)
        D = lambda k, r, c=0: seeds.derive_seed(self.d, k, c, r)  # noqa: E731
        with self.assertRaisesRegex(seeds.SeedRefused, 'derived'):
            L.claim(D(0, 1), 'lr-d4-fo-p00', 'G1')                 # the r = 1 seed under the r = 0 case id
        L.claim(D(0, 0), 'lr-d4-fo-p00', 'G1')
        L.claim(D(1, 0), 'lr-d4-fo-p01', 'G1')
        e = L.claim(D(0, 1), 'lr-d4-fo-p00-r1', 'G1')
        self.assertEqual(e['ordinal'], 1)
        L.retire(D(0, 1), 'preflight refused')
        with self.assertRaisesRegex(seeds.SeedRefused, 'already holds a claim'):
            L.claim(D(0, 1, 1), 'lr-d4-fo-p00-r1', 'G1', c=1, skipped=[{'c': 0, 'reason': 'GUARD_CEILING', 'evidence_sha256': 'a' * 64}])   # same (k, r), other c
        L.claim(D(1, 1), 'lr-d4-fo-p01-r1', 'G1')
        L.claim(D(0, 2), 'lr-d4-fo-p00-r2', 'G1')
        with self.assertRaisesRegex(seeds.SeedRefused, 'limit 3'):            # retired claims count
            L.claim(D(0, 2, 1), 'lr-d4-fo-p00-r2', 'G1', c=1, skipped=[{'c': 0, 'reason': 'GUARD_CEILING', 'evidence_sha256': 'a' * 64}])
        self.assertTrue(L.verify()['ok'])
        self.store = os.path.join(self.dir, 'store2')
        L2 = self.small(2)
        with self.assertRaisesRegex(seeds.SeedRefused, 'not partition'):
            L2.claim(seeds.derive_seed(self.od(3), 0, 0, 2), 'lr-d4-fo-p00-r2', 'G1')   # ordinal beyond L = 2

    def test_claim_order(self):
        L = self.small(2)
        D = lambda k, r, c=0: seeds.derive_seed(self.d, k, c, r)  # noqa: E731
        self.assertEqual(L.next_case(), (0, 0, 'lr-d4-fo-p00'))
        for k, r in ((1, 0), (0, 1)):
            with self.assertRaisesRegex(seeds.SeedRefused, r'claim order .* next claim is \(k=0, r=0\)'):
                L.claim(D(k, r), seeds.case_id(self.d, k, r), 'G1')
        L.claim(D(0, 0), 'lr-d4-fo-p00', 'G1')
        with self.assertRaisesRegex(seeds.SeedRefused, r'next claim is \(k=1, r=0\) lr-d4-fo-p01'):
            L.claim(D(0, 1), 'lr-d4-fo-p00-r1', 'G1')
        L.claim(D(1, 0), 'lr-d4-fo-p01', 'G1')
        L.retire(D(1, 0), 'preflight refused')                          # retired = claimed: the order moves on
        self.assertEqual(L.next_case(), (0, 1, 'lr-d4-fo-p00-r1'))
        L.claim(D(0, 1), 'lr-d4-fo-p00-r1', 'G1')
        L.claim(D(1, 1), 'lr-d4-fo-p01-r1', 'G1')
        with self.assertRaisesRegex(seeds.SeedRefused, 'every'):
            L.next_case()

    def test_skipped_candidates_recorded(self):
        L = self.small(2)
        D = lambda c: seeds.derive_seed(self.d, 0, c, 0)  # noqa: E731
        s2 = D(2)
        G0 = {'c': 0, 'reason': 'NOT_ELIGIBLE', 'evidence_sha256': 'a' * 64}
        bad = [(None, 'must carry the 2 skipped'), ([G0], 'must carry the 2 skipped'),
               ([{'c': 1, 'reason': 'NOT_ELIGIBLE'}, G0], 'skipped candidate 0 must be'),
               ([G0, {'c': 1, 'reason': ' '}], 'not one of'),
               ([G0, {'c': 1, 'reason': 'I prefer c=2'}], 'not one of'),            # D-s1: free text refused
               ([G0, {'c': 1, 'reason': 'GUARD_CEILING'}], 'needs evidence_sha256'),
               ([{'c': 0, 'reason': 'FORBIDDEN'}, dict(G0, c=1)], 'not forbidden'),  # D-s1: FORBIDDEN re-verified
               ([G0, dict(G0, c=1, seed=D(0))], 'not the derived'),
               ([dict(G0, why=1), dict(G0, c=1)], 'skipped candidate 0 must be')]
        for sk, msg in bad:
            with self.assertRaisesRegex(seeds.SeedRefused, msg):
                L.claim(s2, 'lr-d4-fo-p00', 'G1', c=2, skipped=sk)
        e = L.claim(s2, 'lr-d4-fo-p00', 'G1', c=2, skipped=[dict(G0, seed=D(0)), {'c': 1, 'reason': 'GUARD_CEILING', 'evidence_sha256': 'a' * 64}])
        self.assertEqual(e['skipped'], [{'c': 0, 'seed': D(0), 'reason': 'NOT_ELIGIBLE', 'evidence_sha256': 'a' * 64},
                                        {'c': 1, 'seed': D(1), 'reason': 'GUARD_CEILING', 'evidence_sha256': 'a' * 64}])
        e = L.claim(seeds.derive_seed(self.d, 1, 0, 0), 'lr-d4-fo-p01', 'G1')
        self.assertNotIn('skipped', e)
        self.assertEqual(L.states()[s2]['skipped'][1]['c'], 1)

    def test_l1_claim_fields_and_no_skips(self):
        L = self.ledger()
        e = L.claim(seeds.derive_seed(self.d, 0, 1), 'lr-d4-fo-p00', 'G1', c=1)    # L = 1: c > 0 without skips, as at e6e9d8b
        self.assertEqual(sorted(e), ['at', 'c', 'case_id', 'domain_sha256', 'grant_id', 'op', 'partition', 'prev', 'schema', 'seed',
                                     'seq', 'sha256'])
        with self.assertRaisesRegex(seeds.SeedRefused, 'only under an L > 1'):
            L.claim(seeds.derive_seed(self.d, 1), 'lr-d4-fo-p01', 'G1', skipped=[])
        L.claim(seeds.derive_seed(self.d, 5), 'lr-d4-fo-p05', 'G1')                 # L = 1: any partition order, as at e6e9d8b

    def test_case_id_claimed_in_any_partition_refused(self):
        L = self.ledger()
        L.domain = self.od(2)
        for k in range(18):
            L.claim(seeds.derive_seed(L.domain, k), seeds.case_id(L.domain, k), 'G1')
        # defence in depth: an unvalidated format whose (0, 1) id equals (1, 0)'s
        L.domain = dict(L.domain, ordinal_case_id_format='lr-d4-fo-p%d%d')
        with self.assertRaisesRegex(seeds.SeedRefused, 'lr-d4-fo-p01 .partition 0, ordinal 1. already holds a claim'):
            L.claim(seeds.derive_seed(L.domain, 0, 0, 1), 'lr-d4-fo-p01', 'G1')

    def test_load_domain_l2_needs_ordinal_caller(self):
        p = os.path.join(self.dir, 'D2.json')
        wj(p, self.od(2))
        with self.assertRaisesRegex(seeds.SeedRefused, 'ordinal-aware caller'):
            seeds.load_domain(p)
        self.assertEqual(seeds.load_domain(p, ordinals=True)['per_partition_limit'], 2)
        from v2.smoke import f06_smoke   # the smoke driver's partition selection (next_partition) is L = 1 only
        with self.assertRaisesRegex(seeds.SeedRefused, 'ordinal-aware caller'):
            f06_smoke.load_seed_domain(p, GEN)
        p1 = os.path.join(self.dir, 'D1.json')
        wj(p1, self.d)
        self.assertEqual(f06_smoke.load_seed_domain(p1, GEN), self.d)

    def test_verify_reports_capacity(self):
        rep = seeds.verify_domain(self.od(), v1_like_forbidden())
        self.assertEqual((rep['case_capacity'], rep['claim_order']), (54, seeds.CLAIM_ORDER))
        self.assertIn('no V1 allocation may ever cover [1901000000, 1919000000)', rep['note'])
        rep1 = seeds.verify_domain(self.d, v1_like_forbidden())
        for k in ('per_partition_limit', 'case_capacity', 'ordinal_case_id_format', 'claim_order', 'tool'):
            self.assertNotIn(k, rep1)    # the L = 1 report is e6e9d8b's key for key
        self.assertIn('lr-alloc-fo1-v1', rep1['note'])
        self.assertEqual(len(seeds.verify_domain(self.d, v1_like_forbidden(), provenance=True)['tool']['sha256']), 64)


class TestGrantOrdinals(Tmp):
    def test_grant_claim_carries_skips_at_l2(self):
        self.d = dict(self.d, per_partition_limit=2, ordinal_case_id_format='lr-d4-fo-p%02d-r%d', claim_order=seeds.CLAIM_ORDER)
        e, prof = core.env(), core.small_profile()
        s1 = seeds.derive_seed(self.d, 0, 1)
        sp = core.mk_spec(e, prof, seed=s1)
        cases = [{'case_id': 'lr-d4-fo-p00', 'seed': s1, 'c': 1, 'spec_sha256': specmod.spec_sha256(sp), 'families': ['F06'],
                  'skipped': [{'c': 0, 'reason': 'NOT_ELIGIBLE', 'evidence_sha256': 'a' * 64}]}]
        dlg = self.write('DELEGATION.md', 'Operator delegation: one case.\n')
        dr = grants.draft('V2-G2', dlg, {'ref': 'r', 'a5': 'a5', 'a6': 'a6'},
                          {'families': ['F06'], 'max_cases': 1, 'max_seeds': 1, 'max_wallclock_s': 7200, 'remediation_mode': True,
                           'purpose': 'dataset_generation'}, cases, 'uid-1')
        rv = self.write('REVIEW.md', 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % dr['content_sha256'])
        path = grants.adopt(dr, rv, os.path.join(self.store, 'grants'))
        ev = grants.claim(path, self.ledger(), 'lr-d4-fo-p00')
        self.assertEqual(ev['skipped'], [{'c': 0, 'seed': seeds.derive_seed(self.d, 0, 0), 'reason': 'NOT_ELIGIBLE',
                                         'evidence_sha256': 'a' * 64}])


class GrantBase(Tmp):
    def setUp(self):
        super().setUp()
        self.e, self.p = core.env(), core.small_profile()
        self.dlg = self.write('DELEGATION.md', 'Operator delegation: V2 dataset generation, F06 only, 2 cases.\n')
        self.cases = []
        for k in (0, 1):
            sp = core.mk_spec(self.e, self.p, seed=seeds.derive_seed(self.d, k))
            self.cases.append({'case_id': seeds.case_id(self.d, k), 'seed': sp['seed'], 'c': 0,
                               'spec_sha256': specmod.spec_sha256(sp), 'families': ['F06'], '_spec': sp})
        self.scope = {'families': ['F06'], 'max_cases': 2, 'max_seeds': 2, 'max_wallclock_s': 7200, 'remediation_mode': True,
                      'purpose': 'dataset_generation'}
        self.decision = {'ref': 'OPERATOR-DECISIONS.md#A5-A6', 'a5': '"A5: approve the V2 FO1 domain"',
                         'a6': '"A6: one seed per episode, remediation on for datasets"'}

    def mk_draft(self, **kw):
        cases = [{k: v for k, v in c.items() if k != '_spec'} for c in self.cases]
        return grants.draft(kw.get('grant_id', 'V2-G1'), self.dlg, self.decision, kw.get('scope', self.scope), cases, 'uid-1')

    def adopt(self, dr=None):
        dr = dr or self.mk_draft()
        rv = self.write('REVIEW.md', 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % dr['content_sha256'])
        return grants.adopt(dr, rv, os.path.join(self.store, 'grants'))


class TestGrants(GrantBase):
    def test_scope_rules(self):
        for bad, msg in (({'max_seeds': 3}, 'one seed per episode'), ({'remediation_mode': False}, 'remediation_mode true'),
                         ({'max_cases': 1, 'max_seeds': 1}, '> max_seeds'), ({'families': ['F01']}, 'not within scope')):
            with self.assertRaisesRegex(grants.GrantRefused, msg):
                self.mk_draft(scope=dict(self.scope, **bad))
        self.assertEqual(self.mk_draft(scope=dict(self.scope, remediation_mode=False, purpose='brain_validation'))['status'],
                         'DRAFT')

    def test_adopt_requires_review_and_delegation(self):
        dr = self.mk_draft()
        out = os.path.join(self.store, 'grants')
        with self.assertRaisesRegex(grants.GrantRefused, 'independent review'):
            grants.adopt(dr, None, out)
        rv = self.write('R1.md', 'VERDICT: BLOCKER\n%s\n' % dr['content_sha256'])
        with self.assertRaisesRegex(grants.GrantRefused, 'first line'):
            grants.adopt(dr, rv, out)
        rv = self.write('R2.md', 'VERDICT: NO BLOCKER\nsome other draft\n')
        with self.assertRaisesRegex(grants.GrantRefused, 'draft sha256'):
            grants.adopt(dr, rv, out)
        wt(self.dlg, 'edited\n', 'a')
        rv = self.write('R3.md', 'VERDICT: NO BLOCKER\n%s\n' % dr['content_sha256'])
        with self.assertRaisesRegex(grants.GrantRefused, 're-hash'):
            grants.adopt(dr, rv, out)
        forged = dict(dr, status='ADOPTED')
        with self.assertRaisesRegex(grants.GrantRefused, 'DRAFT'):
            grants.adopt(forged, rv, out)

    def test_adopt_write_once_0444_and_admission(self):
        path = self.adopt()
        self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o444)
        with self.assertRaisesRegex(grants.GrantRefused, 'write once'):
            self.adopt()
        L = self.ledger()
        auth = grants.authorization_for(path, 'lr-d4-fo-p00', L)
        self.assertEqual(auth['status'], 'ADOPTED', auth['problems'])
        sp = self.cases[0]['_spec']
        self.assertEqual(admission.check_authorization(sp, self.e, auth), [])
        other = self.cases[1]['_spec']
        self.assertTrue(admission.check_authorization(other, self.e, auth))    # another case's spec/seed
        off = copy.deepcopy(sp)
        off['factory_auto_remediation'] = False
        why = admission.check_authorization(off, self.e, auth)
        self.assertIn('authorization.scope.remediation_mode', [c['check'] for c in why])

    def test_claim_consume_usage_and_refusals(self):
        path = self.adopt()
        L = self.ledger()
        grants.claim(path, L, 'lr-d4-fo-p00')
        s0 = self.cases[0]['seed']
        grants.consume(path, L, s0, 'ep-1', 3600)
        auth = grants.authorization_for(path, 'lr-d4-fo-p00', L)
        self.assertEqual(auth['consumed_seeds'], [s0])
        why = admission.check_authorization(self.cases[0]['_spec'], self.e, auth)
        self.assertIn('INADMISSIBLE', [c['class'] for c in why])
        grants.claim(path, L, 'lr-d4-fo-p01')
        with self.assertRaisesRegex(grants.GrantRefused, 'wallclock'):
            grants.consume(path, L, self.cases[1]['seed'], 'ep-2', 3601)
        self.assertEqual(grants.check_usage(grants.load(path)[0], L, add_seeds=1), ['seeds 2 + 1 > max_seeds 2'])
        with self.assertRaisesRegex(grants.GrantRefused, 'not in grant'):
            grants.claim(path, L, 'lr-d4-fo-p02')
        u = grants.usage(grants.load(path)[0], L)
        self.assertEqual((u['seeds_claimed'], u['seeds_consumed'], u['wallclock_s']), (2, 1, 3600))

    def test_tampered_grant_is_invalid(self):
        path = self.adopt()
        os.chmod(path, 0o644)
        rec = rj(path)
        rec['scope']['max_cases'] = rec['scope']['max_seeds'] = 99
        wj(path, rec)
        os.chmod(path, 0o444)
        auth = grants.authorization_for(path, 'lr-d4-fo-p00')
        self.assertEqual(auth['status'], 'INVALID')
        self.assertTrue(admission.check_authorization(self.cases[0]['_spec'], self.e, auth))

    def test_delegation_changed_after_adopt_invalidates(self):
        path = self.adopt()
        wt(self.dlg, 'x', 'a')
        self.assertEqual(grants.authorization_for(path, 'lr-d4-fo-p00')['status'], 'INVALID')


def evidence(review, **over):
    ev = {'episode_record_sha256': H('ep'), 'review': {'path': review, 'sha256': common.sha256_file(review)},
          'contract': {'id': 'C-FO-1', 'sha256': H('contract')}, 'executor': {'release': 'r5', 'binary_sha256': H('exe')},
          'environment_sha256': H('env'), 'world_profile': {'id': 'small-sparse', 'version': 1},
          'runtime_image': 'sha256:' + H('img'), 'family_actuator': {'F06': H('act-F06'), 'F01': H('act-F01')},
          'remediation_mode': True, 'remediation_catalogue_digest': H('cat')}
    ev.update(over)
    return ev


class TestRegistry(Tmp):
    def setUp(self):
        super().setUp()
        self.R = registry.Registry(self.store)
        self.rv = self.write('QREVIEW.md', 'VERDICT: NO BLOCKER\nindependent qualification review\n')

    def qualify(self, subject, scope, campaign, seed, **ev):
        a = self.R.begin_attempt(subject, scope, campaign, seed)
        return self.R.record_result(subject, campaign, a['attempt'], 'QUALIFIED', evidence(self.rv, **ev))

    def test_attempt_limit_and_fresh_seed(self):
        for i in range(3):
            a = self.R.begin_attempt('F06', 'small-sparse@1', 'CAMP1', 100 + i)
            self.R.record_result('F06', 'CAMP1', a['attempt'], 'INVALID', reason='gate failed %d' % i)
        with self.assertRaisesRegex(registry.RegistryRefused, '3/3'):
            self.R.begin_attempt('F06', 'small-sparse@1', 'CAMP1', 200)
        with self.assertRaisesRegex(registry.RegistryRefused, 'fresh seed'):
            self.R.begin_attempt('F06', 'small-sparse@1', 'CAMP2', 100)
        a = self.R.begin_attempt('F06', 'small-sparse@1', 'CAMP2', 201)
        self.assertEqual(a['attempt'], 1)
        self.assertEqual(self.R.status('F06', 'small-sparse@1')['status'], 'INVALID')

    def test_ledger_seed_state_required(self):
        L = seeds.Ledger(self.store, self.d, v1_like_forbidden())
        s = seeds.derive_seed(self.d, 5)
        with self.assertRaisesRegex(registry.RegistryRefused, 'not claimed'):
            self.R.begin_attempt('F06', 'x', 'C', s, ledger=L)
        L.claim(s, 'lr-d4-fo-p05', 'G1')
        a = self.R.begin_attempt('F06', 'x', 'C', s, ledger=L)
        with self.assertRaisesRegex(registry.RegistryRefused, 'CONSUMED'):
            self.R.record_result('F06', 'C', a['attempt'], 'QUALIFIED', evidence(self.rv), ledger=L)
        L.consume(s, 'ep')
        self.R.record_result('F06', 'C', a['attempt'], 'QUALIFIED', evidence(self.rv), ledger=L)

    def test_qualified_needs_full_evidence_and_is_write_once(self):
        a = self.R.begin_attempt('F06', 's', 'C', 1)
        bad = self.write('BAD.md', 'VERDICT: BLOCKER\n')
        for ev, msg in ((evidence(self.rv, contract={'id': 'x'}), 'contract'), (evidence(bad), 'first line'),
                        (evidence(self.rv, family_actuator={}), 'family_actuator.F06'),
                        (evidence(self.rv, remediation_catalogue_digest=None), 'remediation_catalogue_digest')):
            with self.assertRaisesRegex(registry.RegistryRefused, msg):
                self.R.record_result('F06', 'C', a['attempt'], 'QUALIFIED', ev)
        r = self.R.record_result('F06', 'C', a['attempt'], 'QUALIFIED', evidence(self.rv))
        self.assertEqual(stat.S_IMODE(os.stat(r['_path']).st_mode), 0o444)
        with self.assertRaisesRegex(registry.RegistryRefused, 'write once'):
            self.R.record_result('F06', 'C', a['attempt'], 'BLOCKED', reason='x')
        with self.assertRaisesRegex(registry.RegistryRefused, 'QUALIFIED'):
            self.R.begin_attempt('F06', 's', 'C', 2)
        with self.assertRaisesRegex(registry.RegistryRefused, 'needs a reason'):
            self.R.record_result('F06', 'C', a['attempt'], 'CANNOT_MEET')

    def test_impact_only_affected_records(self):
        self.qualify('F06', 's', 'C', 1)
        self.qualify('F01', 's', 'C', 2, remediation_mode=False, remediation_catalogue_digest=None)
        self.qualify('compound:sequential:F01+F06', 's', 'C', 3, contract={'id': 'C-DC-1', 'sha256': H('dc1')})
        R = self.R
        self.assertEqual(R.impact({'executor_binary_sha256': H('other-exe')}), [])        # unrelated binary
        self.assertEqual(R.impact({'family_actuator': {'F03': '*'}}), [])                  # unrelated family
        subj = lambda hits: sorted(h['subject'] for h in hits)  # noqa: E731
        self.assertEqual(subj(R.impact({'family_actuator': {'F06': H('act-F06')}})), ['F06', 'compound:sequential:F01+F06'])
        self.assertEqual(subj(R.impact({'remediation_catalogue_digest': H('cat')})), ['F06', 'compound:sequential:F01+F06'])
        self.assertEqual(subj(R.impact({'contract_sha256': H('contract')})), ['F01', 'F06'])
        self.assertEqual(len(R.impact({'executor_binary_sha256': H('exe')})), 3)
        self.assertEqual(len(R.impact({'runtime_image': '*'})), 3)
        with self.assertRaises(registry.RegistryRefused):
            R.impact({'kernel': 'x'})
        hits = R.apply_impact({'family_actuator': {'F01': H('act-F01')}}, 'F01 actuator rebuilt')
        self.assertEqual(subj(hits), ['F01', 'compound:sequential:F01+F06'])
        self.assertEqual(R.status('F01', 's')['status'], 'INVALIDATED')
        self.assertEqual(R.status('F06', 's')['status'], 'QUALIFIED')
        self.assertEqual(subj(R.impact({'executor_binary_sha256': H('exe')})), ['F06'])   # invalidated ones not repeated
        a = R.begin_attempt('F01', 's', 'C2', 9)                                            # requalification reopened
        self.assertEqual(a['attempt'], 1)

    def test_subject_validation_and_tamper(self):
        for bad in ('F10', 'compound:sequential:F01', 'compound:weird:F01+F02', 'checkout'):
            with self.assertRaises(registry.RegistryRefused):
                self.R.begin_attempt(bad, 's', 'C', 1)
        a = self.R.begin_attempt('F06', 's', 'C', 1)
        os.chmod(a['_path'], 0o644)
        rec = rj(a['_path'])
        rec['seed'] = 2
        wj(a['_path'], rec)
        with self.assertRaisesRegex(registry.RegistryRefused, 'edited'):
            self.R.attempts()


def _load_capacity():
    import importlib.util
    spec = importlib.util.spec_from_file_location('campaign_capacity', os.path.join(os.path.dirname(HERE), 'tools', 'campaign_capacity.py'))
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


class TestCampaignCapacity(Tmp):
    """tools/campaign_capacity.py (review r1 M-5 / MINOR 5): per (subject, attempt), not-qualified list, prerequisites, inputs."""
    def setUp(self):
        super().setUp()
        self.cc = _load_capacity()
        camp = os.path.join(self.dir, 'lr', 'factory', 'campaigns', 'FACTORY-PV1-T')
        os.makedirs(camp)
        ev, t0 = [], 1762214400   # 2025-11-04T00:00:00Z
        at = lambda s: datetime.datetime.fromtimestamp(t0 + s, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')  # noqa: E731
        for i, mins in enumerate((44, 46, 50, 3)):     # 3 min = an aborted start, dropped by the >= 10 min filter
            ev += [{'kind': 'CASE_START', 'case': 'c%d' % i, 'at': at(i * 4000)},
                   {'kind': 'CASE_FINALIZED', 'case': 'c%d' % i, 'at': at(i * 4000 + mins * 60)}]
        self.events = os.path.join(camp, 'EVENTS.jsonl')
        wt(self.events, '\n'.join(json.dumps(e) for e in ev) + '\nnot json\n')
        self.start = self.cc.ts('2026-11-04T03:47:34Z')
        self.cut = self.cc.ts(self.cc.CUTOFF)

    def test_inputs_recorded_and_filter_count(self):
        v1 = self.cc.v1_durations(os.path.join(self.dir, 'lr'))
        f = v1['input_files'][0]
        with open(self.events, 'rb') as fh:
            self.assertEqual(f['sha256'], hashlib.sha256(fh.read()).hexdigest())
        self.assertEqual((f['rows'], f['unparsable_rows'], f['case_start'], f['case_finalized']), (9, 1, 4, 4))
        self.assertEqual((v1['n'], v1['median'], v1['max'], v1['dropped_by_filter']), (3, 46, 50, 1))
        self.assertEqual(v1['dropped'][0]['case'], 'c3')

    def test_r2_caps_and_domains(self):
        self.assertEqual((self.cc.CAPS['episodes'], self.cc.CAPS['seeds']), (24, 24))
        self.assertEqual(self.cc.SEED_DOMAINS['v2-fo1']['partitions'] * self.cc.SEED_DOMAINS['v2-fo1']['per_partition_limit'], 36)
        self.assertEqual(self.cc.SEED_DOMAINS['CX1']['capacity'], 8)

    def plan(self, sc, ep, start=None, hold=0):
        return self.cc.plan(sc, ep, 10, start or self.start, self.cut, {2: 45, 3: 60}, hold)

    def test_every_attempt_reported_and_s1_not_qualified(self):
        p = self.plan('S1', 52.43)
        keys = [(a['subject'], a['attempt']) for a in p['attempts']]
        want = [(s[0], 'initial') for s in self.cc.SUBJECTS] + [(s[0], 'requalification') for s in self.cc.SUBJECTS
                                                                 if s[1] != 'compound-precondition']
        self.assertEqual(sorted(keys), sorted(want))
        nq = {x['subject'] for x in p['subjects_not_qualified']}
        # the review's re-run: F07, F08, F04, F01, F02, F03, F06+F08, F05+F09 requalifications are not reached (+ X4)
        for sid in ('F07', 'F08', 'F04', 'F01', 'F02', 'F03', 'F06+F08', 'F05+F09', self.cc.X4):
            self.assertIn(sid, nq)
        self.assertEqual(set(p['subjects_qualified']) | nq, {s[0] for s in self.cc.SUBJECTS})
        self.assertEqual(self.plan('S0', 45.46)['subjects_not_qualified'], [])

    def test_compound_prerequisites(self):
        for sc, ep in (('S0', 45.46), ('S0', 52.43), ('S1', 45.46), ('S1', 52.43), ('S0', 159.9)):
            p = self.plan(sc, ep)
            st = {(a['subject'], a['attempt']): a for a in p['attempts']}
            rows = [r for r in p['rows'] if r.get('status') == 'SCHEDULED']
            pos = {(r['subject'], r['attempt']): i for i, r in enumerate(rows)}
            for comp, req in (('F06+F08', (self.cc.X4, 'F06', 'F08')), ('F05+F09', ('F05', 'F09'))):
                if st[(comp, 'initial')]['status'] != 'SCHEDULED':
                    continue
                for r in req:
                    need = (r, self.cc.needed_attempt(sc, r))
                    self.assertEqual(st[need]['status'], 'SCHEDULED', (sc, ep, comp, need))
                    self.assertLess(pos[need], pos[(comp, 'initial')], (sc, ep, comp, need))
        p = self.plan('S1', 52.43)   # the review case: X4 NOT_REACHED and F08 assumed failed -> F06+F08 is not scheduled
        st = {(a['subject'], a['attempt']): a['status'] for a in p['attempts']}
        self.assertTrue(st[('F06+F08', 'initial')].startswith('NOT_REACHED (prerequisite'))
        early = self.plan('S1', 20.0)   # enough time: F06+F08 is deferred to cycle 3, after the F08 requalification
        a = {(x['subject'], x['attempt']): x for x in early['attempts']}
        self.assertEqual((a[('F06+F08', 'initial')]['cycle'], a[('F06+F08', 'initial')]['status']), (3, 'SCHEDULED'))
        self.assertTrue(any(r['status'].startswith('DEFERRED to cycle 3') for r in early['rows'] if r['subject'] == 'F06+F08'))
        self.assertEqual(a[('F06+F08', 'requalification')]['status'], 'NOT_REACHED (no cycle after cycle 3)')

    def test_host_gate_hold_allowance(self):
        p0, p30 = self.plan('S0', 45.46), self.plan('S0', 45.46, hold=30)
        self.assertAlmostEqual(p30['per_episode_min'] - p0['per_episode_min'], 30)
        self.assertGreater(len(p30['subjects_not_qualified']), len(p0['subjects_not_qualified']))
        with self.assertRaises(SystemExit):
            self.cc.main(['--now', '2026-11-03T22:20:07Z', '--host-gate-hold-min', '31', '--v1-lr', os.path.join(self.dir, 'lr')])

    def test_main_two_runs(self):
        j = os.path.join(self.dir, 'cc.json')
        with open(os.devnull, 'w') as dn, unittest.mock.patch('sys.stdout', dn):
            self.cc.main(['--now', '2026-11-03T22:20:07Z', '--now', '2026-11-03T23:00:00Z', '--v1-lr', os.path.join(self.dir, 'lr'),
                          '--json', j, '--md', os.path.join(self.dir, 'cc.md')])
        out = rj(j)
        self.assertEqual([r['now'] for r in out['runs']], ['2026-11-03T22:20:07Z', '2026-11-03T23:00:00Z'])
        self.assertIn('S1/V1_MAX', out['runs'][0]['host_gate_hold_sensitivity'])
        c = out.pop('content_sha256')
        self.assertEqual(c, hashlib.sha256(json.dumps(out, sort_keys=True, separators=(',', ':')).encode()).hexdigest())


if __name__ == '__main__':
    unittest.main(verbosity=1)
