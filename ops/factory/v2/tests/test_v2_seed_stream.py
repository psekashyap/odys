"""Seed stream (offline, SYNTHETIC; no cluster, no fault, no real process; docs/factory-v2/SEED-STREAM-V1.md).

The planner's candidate keys, seeds and campaign ids are unchanged; what is new is the durable, hash-chained, flock-protected
stream per (campaign id, regime, first index): forward-only bounded batches from a cursor, host-dependent rejections in a
bounded re-check queue, explicit refusals, RESERVED before inputs, CONSUMED at the runner GO under the seed lock (two plans of
one seed never both run), duplicate experiments skipped, and crash cases that resolve deterministically.
"""
import gc
import inspect
import json
import multiprocessing
import os
import subprocess
import sys
import tempfile
import unittest
import warnings
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import campaign as cm, common, factory_episode as fe, planner as pl  # noqa: E402
import test_v2_runner_go as rg  # noqa: E402
import test_v2_zero_friction as zf  # noqa: E402

UID = 'uid-1'
LAB_UID = '5e5e0005-0000-4000-8000-5e5e00000005'
BLOCK = {'regime': 'small_sparse', 'seed': 0, 'generator_sha': 'a' * 40}


def _kw(fn, **kw):
    """Only the keyword arguments fn accepts: on the pre-stream planner (70751e0) these tests then fail on behaviour (the old
    128-key window, no stream record), not merely on a missing parameter."""
    return {k: v for k, v in kw.items() if k in inspect.signature(fn).parameters}


class Fake:
    """A factory-plan stand-in: kind_of(index) -> 'ok' (eligible F01 world), 'bad' (release-deterministic rejection) or
    'big' (14 services: eligible on a 60 GiB host, refused for host capacity on a 4 GiB one). Every world gets a distinct
    labelled structure (identity L) unless same_world maps indices together."""

    def __init__(self, family_key, kind_of, uid=UID, starts=(1,), span=4000, same_world=None, rps_of=None):
        self.kind_of, self.same_world, self.idx, self.calls = kind_of, same_world or {}, {}, []
        self.rps_of = rps_of or (lambda i: 400)
        cid = pl.campaign_id(uid, family_key)
        for st in starts:
            for i in range(st, st + span):
                self.idx[cm.entry_seed(cid, '%s.%d' % (family_key.lower(), i))] = i

    def __call__(self, exe, block, seeds, wd):
        self.calls.append([self.idx[s] for s in seeds])
        return {s: self.rec(s, block) for s in seeds}

    def rec(self, s, block=None):
        i = self.idx[s]
        k = self.kind_of(i)
        r = zf.world(s, eligible='INELIGIBLE') if k == 'bad' else zf.world(s, services=14, facts=[zf.fact('svc-003')], rps=self.rps_of(i))
        r['amplification']['world_edges'] = [{'from': 'svc-000', 'to': 'svc-003', 'kind': 'sync', 'timeout_ms': self.same_world.get(i, i)}]
        r['tag'] = (block or {}).get('regime')
        return r

    def judged(self):
        return [i for c in self.calls for i in c]


class StreamBase(zf.Base):
    def setUp(self):
        super().setUp()
        self.calibrate()
        self.wd = os.path.join(self.root, 'work')
        os.makedirs(self.wd)

    def select(self, fake, host=None, n=4, mb=None, reserve='holder-A', store=None, block=BLOCK, uid=UID, family='F01'):
        return pl.select(family, 'exe', dict(block), self.policy, store or self.store, uid, self.wd, host=host or zf.host(60.0),
                         accept_balloon_risk=True, planner_fn=fake, n=n, **_kw(pl.select, reserve=reserve, max_batches=mb))

    def go(self, sel, ep, run_dir=None, write_go=True, store=None):
        """The seed section of factory_episode.authorize_runner, exactly: under the seed lock, refuse a consumed seed, record
        CONSUMED, then create the GO file."""
        store = store or self.store
        run_dir = run_dir or os.path.join(self.root, 'runs', ep)
        with pl.seed_lock(store):
            why = pl.seed_go_problems(store, sel['seed'])
            if why:
                return why
            pl.record_go_consumption(store, sel['seed'], ep, run_dir)
            if write_go:
                os.makedirs(run_dir, exist_ok=True)
                common.write_once(os.path.join(run_dir, fe.OPERATOR_GO), {'seed': sel['seed']})
        return []

    def stream_dir(self, sel, store=None):
        return os.path.join(store or self.store, 'seeds', 'streams', sel['stream']['stream_id'][:16])

    def events(self, sel, store=None):
        return pl.read_stream(os.path.join(self.stream_dir(sel, store), 'STREAM.jsonl'))


class SeedStream(StreamBase):
    def test_01_legacy_key_derivation_and_ledger_are_unchanged(self):
        self.assertEqual(pl.candidate_seeds(LAB_UID, 'F01', set(), n=1)[1], [('f01.1', 8112980168676394069)])
        self.assertEqual(cm.entry_seed(pl.campaign_id(LAB_UID, 'F01'), 'f01.1'), 8112980168676394069)
        os.makedirs(os.path.join(self.store, 'seeds'))
        with open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'), 'w') as f:   # the lab ledger's first line, verbatim shape
            f.write(json.dumps({'at': '2026-11-11T11:01:57Z', 'episode_id': 'ep-0000000000000000f101', 'reason': 'runner started',
                                'seed': 8112980168676394069}) + '\n')
        fake = Fake('F01', lambda i: 'ok', uid=LAB_UID)
        sel = self.select(fake, uid=LAB_UID)
        self.assertEqual((sel['key'], sel['stream']['index']), ('f01.2', 2), 'the legacy consumed f01.1 is skipped by the stream')
        self.assertEqual(sel['campaign_id'], 'odys-factory/5e5e0005/F01')
        self.assertEqual(pl.experiment_id(sel['campaign_id'], sel['key']), 'odys-factory-5e5e0005-f01-f01-2', 'experiment id format')
        j = [e for e in self.events(sel) if e['kind'] == 'JUDGED']
        self.assertEqual((j[0]['key'], j[0]['verdict']), ('f01.1', 'CONSUMED'))
        self.assertNotIn(1, fake.calls[0], 'a consumed seed is not even generated')

    def test_02_consumed_seeds_are_never_reused(self):
        fake = Fake('F01', lambda i: 'ok' if i % 3 == 0 else 'bad')
        seeds = []
        for k in range(6):
            sel = self.select(fake, n=4)
            self.assertEqual(self.go(sel, 'ep-%d' % k), [])
            seeds.append(sel['seed'])
        self.assertEqual(len(set(seeds)), 6, 'every runner GO consumed a fresh seed')
        self.assertEqual(sel['stream']['index'], 18, 'eligible keys 3, 6, ..., 18 in order')
        self.assertTrue(set(seeds) <= pl.consumed_seeds(self.store))
        led = [json.loads(x) for x in open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'))]
        self.assertEqual([x['seed'] for x in led], seeds, 'the legacy ledger mirrors every consumption (fsynced, locked)')
        self.assertEqual(len([e for e in self.events(sel) if e['kind'] == 'CONSUMED']), 6)
        self.assertIn('already consumed', ' '.join(self.go(sel, 'ep-again')), 'the GO re-check refuses a consumed seed')

    def test_04_crash_between_reserve_and_go_is_deterministic_and_after_consumed_excluded(self):
        fake = Fake('F01', lambda i: 'ok' if i in (2, 5, 9) else 'bad')
        a = self.select(fake, reserve='plan-A')
        # crash: plan A wrote its inputs and died before its GO; the next plan gets the SAME key and seed (nothing ran)
        with mock.patch.object(pl, '_lease_live', lambda lease: False):   # plan A's process is gone
            b = self.select(fake, reserve='plan-B')
        self.assertEqual((b['key'], b['seed']), (a['key'], a['seed']))
        self.assertEqual(b['stream']['index'], 2)
        self.assertEqual(self.go(b, 'ep-b'), [])
        c = self.select(fake, reserve='plan-C')
        self.assertEqual(c['key'], 'f01.5', 'after the GO the next plan gets a different key')
        # a plan refused before its GO releases its key, which is not re-offered
        self.assertTrue(pl.release_seed(self.store, c, 'preflight REFUSED'))
        self.assertFalse(pl.release_seed(self.store, a, 'stale holder'), 'a holder that no longer holds the key releases nothing')
        d = self.select(fake, reserve='plan-D')
        self.assertEqual(d['key'], 'f01.9')
        # crash after CONSUMED, before the GO file: the seed stays excluded and is reported for review
        rd = os.path.join(self.root, 'runs', 'ep-d')
        self.assertEqual(self.go(d, 'ep-d', run_dir=rd, write_go=False), [])
        self.assertFalse(os.path.lexists(os.path.join(rd, fe.OPERATOR_GO)))
        self.assertIn(d['seed'], pl.consumed_seeds(self.store))
        rep = [r for r in pl.stream_report(self.store) if r['family'] == 'F01'][0]
        self.assertEqual(rep['consumed_without_go'], ['ep-d'])
        self.assertEqual(rep['consumed'], 2)
        with self.assertRaises(pl.StreamRefused):
            self.select(fake, reserve='plan-E', mb=2)

    def test_05_forward_progress_past_an_exhausted_batch(self):
        fake = Fake('F01', lambda i: 'ok' if i in (300, 1400) else 'bad')
        sel = self.select(fake, n=128)
        self.assertEqual(sel['key'], 'f01.300', 'the old 128-key window would have refused here')
        self.assertEqual(sel['stream']['next_index_after'], 301)
        self.assertEqual(self.go(sel, 'ep-300'), [])
        fake.calls.clear()
        with self.assertRaises(pl.StreamRefused) as cm_:
            self.select(fake, n=128)
        self.assertEqual(cm_.exception.code, 'STREAM_NO_ELIGIBLE_IN_BATCHES')
        self.assertIn('the stream continues from small_sparse %d' % (301 + 8 * 128), str(cm_.exception))
        st = cm_.exception.stats['regimes'][0]
        self.assertEqual((st['eligible_under_this_basis'], st['static'], st['host']), (1, 299 + 1024, 0))
        self.assertNotIn('among 128 candidates', str(cm_.exception))
        self.assertEqual(min(fake.judged()), 301, 'no key below the cursor is generated or judged again')
        # a release change continues forward: no reset, no re-judging below the cursor
        fake.calls.clear()
        sel2 = self.select(fake, n=128, block=dict(BLOCK, generator_sha='b' * 40))
        self.assertEqual(sel2['key'], 'f01.1400')
        self.assertEqual(min(fake.judged()), 301 + 1024)
        self.assertNotEqual(sel2['stream']['basis'], sel['stream']['basis'])

    def test_06_host_dependent_rejections_are_rechecked_a_bounded_number_of_times(self):
        fake = Fake('F01', lambda i: 'big')
        busy = zf.host(4.0)   # admits at most 9 services with the balloon risk accepted
        for k in range(1 + pl.TRANSIENT_RETRIES):
            with self.assertRaises(pl.StreamRefused) as cm_:
                self.select(fake, host=busy, n=2, mb=1)
            self.assertIn('host-dependent', str(cm_.exception))
        firsts = [c for c in fake.calls if 1 in c]
        self.assertEqual(len(firsts), 1 + pl.TRANSIENT_RETRIES, 'judged once fresh, then re-checked exactly TRANSIENT_RETRIES times')
        ev = pl.read_stream(os.path.join(self.store, 'seeds', 'streams',
                                         pl.stream_id(pl.campaign_id(UID, 'F01'), 'small_sparse', 1)[:16], 'STREAM.jsonl'))
        self.assertEqual(sorted(e['index'] for e in ev if e['kind'] == 'DROPPED'), [1, 2])
        fake.calls.clear()
        sel = self.select(fake, n=2)   # the host recovered: queued keys come first, dropped ones never again
        self.assertEqual(sel['key'], 'f01.3', 'keys 1 and 2 were dropped after the bound; 3..8 are queued, 3 first')
        self.assertNotIn(1, fake.judged())
        self.assertEqual(fake.calls[0][0], 3, 'the re-check queue is judged before any fresh batch')

    def test_07_explicit_exhaustion_and_structural_emptiness(self):
        fake = Fake('F01', lambda i: 'bad')
        with mock.patch.object(pl, 'INDEX_CEILING', 10):
            with self.assertRaises(pl.StreamRefused) as cm_:
                self.select(fake, n=4)
            self.assertEqual(cm_.exception.code, 'STREAM_EXHAUSTED')
            self.assertIn('<= 10', str(cm_.exception))
            fake.calls.clear()
            with self.assertRaises(pl.StreamRefused) as cm2:
                self.select(fake, n=4)
            self.assertEqual(cm2.exception.code, 'STREAM_EXHAUSTED')
            self.assertEqual(fake.calls, [], 'an exhausted stream generates nothing')
        ev = [e for e in pl.read_stream(os.path.join(self.store, 'seeds', 'streams', pl.stream_id(pl.campaign_id(UID, 'F01'),
                                                                                                    'small_sparse', 1)[:16], 'STREAM.jsonl'))]
        self.assertEqual(len([e for e in ev if e['kind'] == 'EXHAUSTED']), 1)
        self.assertEqual(max(e['index'] for e in ev if e['kind'] == 'JUDGED'), 10)
        f3 = Fake('F03', lambda i: 'bad')
        with mock.patch.object(pl, 'STRUCTURAL_MIN_JUDGED', 20):
            for _ in range(2):
                with self.assertRaises(pl.StreamRefused) as cm3:
                    pl.select('F03', 'exe', dict(BLOCK), self.policy, self.store, UID, self.wd, host=zf.host(60.0),
                              accept_balloon_risk=True, planner_fn=f3, n=10, **_kw(pl.select, reserve='h'))
            self.assertEqual(cm3.exception.code, 'STREAM_STRUCTURALLY_EMPTY')
            self.assertEqual(len(f3.judged()), 20, 'after 0 of 20 release-deterministic judgments nothing more is generated')

    def test_08_deterministic_reproduction_and_cursor_rebuild(self):
        def run(store):
            os.makedirs(store, exist_ok=True)
            fake = Fake('F01', lambda i: 'ok' if i % 5 == 0 else 'bad')
            out = []
            for k in range(4):
                s = self.select(fake, store=store)
                out.append((s['key'], s['seed']))
                self.go(s, 'ep-%d' % k, run_dir=os.path.join(store, 'r%d' % k), store=store)
            return out, s
        a, sa = run(self.store)
        other = os.path.join(self.root, 'store2')
        self.calibrate_into(other)
        b, _ = run(other)
        self.assertEqual(a, b, 'the same store state, release, policy and host give the same selection sequence')
        d = self.stream_dir(sa)
        cur = open(os.path.join(d, 'CURSOR.json'), 'rb').read()
        st = pl.replay(pl.read_stream(os.path.join(d, 'STREAM.jsonl')))
        ck = {k: v for k, v in json.loads(cur).items() if k not in ('content_sha256', 'log_bytes')}
        self.assertEqual(ck, json.loads(json.dumps(st)), 'the incremental checkpoint equals a full replay of the log')
        os.unlink(os.path.join(d, 'CURSOR.json'))
        pl.rebuild_cursor(d)
        self.assertEqual(open(os.path.join(d, 'CURSOR.json'), 'rb').read(), cur, 'CURSOR.json rebuilds byte-for-byte from the log')

    def calibrate_into(self, store):
        rec = zf.hc.derive_from_guard_ledger(zf.ledger(os.path.join(self.root, 'g2.jsonl'), zf.LIVE), 22, 6272, 'ep-test',
                                             attribution='balloon (test)')
        zf.hc.record_calibration(store, rec)
        return rec

    def test_09_log_chain_tamper_and_torn_lines_fail_closed(self):
        fake = Fake('F01', lambda i: 'ok' if i > 2 else 'bad')
        sel = self.select(fake)
        p = os.path.join(self.stream_dir(sel), 'STREAM.jsonl')
        good = open(p).read()
        lines = good.splitlines(True)
        e = json.loads(lines[1])
        e['verdict'] = 'ELIGIBLE'
        with open(p, 'w') as f:
            f.write(lines[0] + json.dumps(e, sort_keys=True) + '\n' + ''.join(lines[2:]))
        with self.assertRaisesRegex(pl.PlannerRefused, 'STREAM_LOG_CORRUPT: .* line 2 breaks the hash chain'):
            self.select(fake)
        with open(p, 'w') as f:
            f.write(good + good.splitlines(True)[-1][:40])
        with self.assertRaisesRegex(pl.PlannerRefused, 'STREAM_LOG_CORRUPT: .*torn line'):
            self.select(fake)
        with self.assertRaisesRegex(pl.PlannerRefused, 'STREAM_LOG_CORRUPT'):
            pl.consumed_seeds(self.store)
        with open(p, 'w') as f:
            f.write(good)
        with open(os.path.join(self.stream_dir(sel), 'CURSOR.json'), 'w') as f:
            f.write('{"torn')
        again = self.select(fake)
        self.assertEqual(again['key'], sel['key'], 'a torn CURSOR.json is only a checkpoint: rebuilt from the log')
        self.assertEqual(common.read_json(os.path.join(self.stream_dir(sel), 'CURSOR.json'))['head'],
                         pl.read_stream(p)[-1]['sha256'])

    def test_10_concurrent_writers_serialize_on_the_flock(self):
        sid = pl.stream_id('odys-factory/uid-1/F01', 'small_sparse', 1)
        pl._append(self.store, sid, [('OPENED', {'stream_id': sid, 'campaign_id': 'odys-factory/uid-1/F01', 'family': 'F01',
                                                 'regime': 'small_sparse', 'start': 1, 'version': pl.STREAM_VERSION})])
        ctx = multiprocessing.get_context('fork')
        procs = [ctx.Process(target=_writer, args=(self.store, sid, w)) for w in range(4)]
        for p in procs:
            p.start()
        for p in procs:
            p.join(60)
            self.assertEqual(p.exitcode, 0)
        ev = pl.read_stream(os.path.join(self.store, 'seeds', 'streams', sid[:16], 'STREAM.jsonl'))
        self.assertEqual(len(ev), 1 + 4 * 25, 'every append landed, the chain verifies')
        self.assertEqual(len([ln for ln in open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'))]), 4 * 25)
        self.assertEqual(pl.replay(ev)['released'], 4 * 25)

    def test_11_duplicate_experiments_are_skipped_and_recorded(self):
        fake = Fake('F01', lambda i: 'ok', same_world={2: 1})   # f01.2 generates exactly the world of f01.1
        a = self.select(fake)
        self.assertEqual(self.go(a, 'ep-a'), [])
        b = self.select(fake)
        self.assertEqual(b['key'], 'f01.3', 'f01.2 repeats the consumed experiment (same world, scenario, target, parameters)')
        dup = [e for e in self.events(b) if e['kind'] == 'JUDGED' and e['verdict'] == 'DUPLICATE']
        self.assertEqual([e['key'] for e in dup], ['f01.2'])
        self.assertEqual(dup[0]['world_identity'], a['stream']['world_identity'])
        self.assertNotEqual(b['stream']['world_identity'], a['stream']['world_identity'])
        rep = [r for r in pl.stream_report(self.store) if r['family'] == 'F01'][0]
        self.assertEqual((rep['duplicates_skipped'], rep['distinct_consumed_worlds']), (1, 1))

    def test_12_independent_compound_regimes_find_keys_beyond_the_old_window(self):
        fake = Fake('IC-2v2', lambda i: 'bad', starts=(1, 100001), span=1200)

        def judge(comp, rec, policy, store, host_, accept):
            if rec.get('tag') == 'small_dense' and rec['seed'] in {s for s, i in fake.idx.items() if i == 100401}:
                return True, 'eligible', {'services': 27, 'members': [], 'compound': dict(pl.COMPOUNDS[comp], key=comp)}
            return False, 'no two services of this world are structurally independent', None
        with mock.patch.object(pl, 'judge_compound', judge):
            sel = pl.select_compound('IC-2v2', 'exe', dict(BLOCK), self.policy, self.store, UID, self.wd, host=zf.host(60.0),
                                     planner_fn=fake, **_kw(pl.select_compound, reserve='h'))
        self.assertEqual((sel['key'], sel['world_regime']), ('ic-2v2.100401', 'small_dense'))
        self.assertEqual(sel['seed'], pl.candidate_seeds(UID, 'IC-2v2', set(), n=1, start=100401)[1][0][1], 'unchanged derivation')
        self.assertEqual(max(i for c in fake.calls for i in c if i < 100001), 4 * 128, 'small_sparse judged round-robin, 4 batches')
        self.assertLessEqual(max(i for c in fake.calls for i in c if i < 100001), 100000, 'the sparse range ends before 100001')


def _writer(store, sid, w):
    for k in range(25):
        pl._append(store, sid, [('RELEASED', {'index': w * 100 + k, 'seed': w * 100 + k, 'holder': 'w%d' % w, 'why': 'concurrency'})])
        pl.consume_seed(store, 10 ** 6 + w * 100 + k, 'ep-w%d-%d' % (w, k), 'concurrency test')
    os._exit(0)


class TwoPlansOneSeedAtTheRealGo(rg.GoFixture):
    def test_03_two_plans_of_one_seed_never_both_run(self):
        """A.4 regression: two plans of one seed made before either ran (a suite and a separate run, or two plan-only
        invocations later authorized). The second runner GO is refused under the seed lock; nothing is written for it."""
        _, plan2 = self.factory_plan('go-second')
        self.assertEqual(plan2['status'], 'PREPARED', plan2.get('reasons'))
        pp2 = self.plan_path(plan2)
        a = self.authz(expires_at=rg.FUTURE)
        self.assertEqual(self.authorize(a), self.go)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'seed %d is already consumed by' % self.spec['seed']):
            fe.authorize_runner(pp2, self.spec, self.e, a, self.adm(a), self.policy, self.store)
        self.assertFalse(os.path.lexists(os.path.join(plan2['run_dir'], fe.OPERATOR_GO)))
        led = [json.loads(x) for x in open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'))]
        self.assertEqual([x['seed'] for x in led], [self.spec['seed']], 'CONSUMED was written once, before the first GO')
        self.assertEqual(common.read_json(self.go)['seed_consumption']['seed'], self.spec['seed'])


# ---------------------------------------------------------------- revision r1 (independent review 1 findings)
def _go_dir(root, camp, key, attempt):
    return os.path.join(root, camp, 'episodes', key, 'a%d' % attempt, 'run')


class R1RetryIsBounded(rg.CampaignBasis):
    """MAJOR-1: the same-approval exception admits a consumed seed only for the same campaign directory and item key, below
    the approval's max_attempts, while the approval is unexpired (real fe.authorize_runner)."""

    test_verified_campaign_approval_writes_a_go_naming_it = None   # inherited fixture tests run in test_v2_runner_go
    test_expired_mismatched_or_unhuman_campaign_approval_refuses = None

    def plan_at(self, run_dir):
        os.makedirs(os.path.dirname(run_dir), exist_ok=True)
        _, p = self.factory_plan(os.path.basename(os.path.dirname(os.path.dirname(run_dir))) + os.path.basename(os.path.dirname(run_dir)),
                                 run_dir=run_dir)
        self.assertEqual(p['status'], 'PREPARED', p.get('reasons'))
        return self.plan_path(p)

    def go_at(self, pp, a, basis):
        return fe.authorize_runner(pp, self.spec, self.e, a, self.adm(a), self.policy, self.store, basis=basis)

    def test_r1_retry_needs_same_campaign_item_and_is_bounded_by_max_attempts(self):
        a = self.authz(expires_at=rg.FUTURE)
        one = self.approval()                       # max_attempts absent: 1
        self.go_at(self.plan_at(_go_dir(self.root, 'campA', 'f06', 1)), a, one)
        for name, rd, rx in (('another campaign directory', _go_dir(self.root, 'campB', 'f06', 2), 'same approval, campaign directory'),
                             ('another item key', _go_dir(self.root, 'campA', 'f01', 2), 'same approval, campaign directory'),
                             ('not a campaign run dir', os.path.join(self.root, 'loose', 'x', 'run'), 'already consumed'),
                             ('same item, max_attempts 1 used', _go_dir(self.root, 'campA', 'f06', 2), 'max_attempts 1')):
            with self.subTest(name):
                with self.assertRaisesRegex(fe.FactoryEpisodeRefused, rx):
                    self.go_at(self.plan_at(rd), a, one)
                self.assertFalse(os.path.lexists(os.path.join(rd, fe.OPERATOR_GO)))
        led = [json.loads(x) for x in open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'))]
        self.assertEqual(len([x for x in led if x['seed'] == self.spec['seed']]), 1, 'exactly one consumption')

    def test_r1_retry_within_max_attempts_is_admitted_once_more_then_refused(self):
        a = self.authz(expires_at=rg.FUTURE)
        two = self.approval(max_attempts=2)
        self.go_at(self.plan_at(_go_dir(self.root, 'campA', 'f06', 1)), a, two)
        self.go_at(self.plan_at(_go_dir(self.root, 'campA', 'f06', 2)), a, two)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'max_attempts 2'):
            self.go_at(self.plan_at(_go_dir(self.root, 'campA', 'f06', 3)), a, two)
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'same approval, campaign directory'):
            self.go_at(self.plan_at(_go_dir(self.root, 'campA', 'f06', 4)), a, self.approval(max_attempts=5))
        doc = dict(json.load(open(two['approval_path'])), expires_at=rg.PAST)
        with pl.seed_lock(self.store):
            why = pl.seed_go_problems(self.store, self.spec['seed'], {'sha256': common.sha256_file(two['approval_path']), 'doc': doc},
                                      _go_dir(self.root, 'campA', 'f06', 2))
        self.assertIn('expired', ' '.join(why))


def _no_space_open(real):
    def op(path, flags, *a, **k):
        if '.tmp-' in str(path) and fe.OPERATOR_GO in str(path):
            raise OSError(28, 'No space left on device')
        return real(path, flags, *a, **k)
    return op


class R1MalformedRecordsRefuse(rg.GoFixture):
    """2-4: every malformed or unreadable ledger / stream record is a refusal (PlannerRefused, FactoryEpisodeRefused at the
    GO), never TypeError/AttributeError/KeyError/PermissionError/OSError; a GO-file failure after CONSUMED is a refusal and
    the seed is listed as consumed without a GO, ledger-only consumptions included."""

    def ledger(self, text):
        os.makedirs(os.path.join(self.store, 'seeds'), exist_ok=True)
        with open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'), 'w') as f:
            f.write(text)

    def test_r2_malformed_ledger_lines_are_refusals(self):
        for bad in ('[1]\n', '{"episode_id": "e"}\n', '"str"\n', '{"seed": true}\n', '{"seed": -1}\n', '{"seed": 1}'):
            with self.subTest(bad):
                self.ledger(bad)
                with self.assertRaisesRegex(pl.PlannerRefused, 'SEED_LEDGER_CORRUPT'):
                    pl.consumed_seeds(self.store)
                with pl.seed_lock(self.store):
                    self.assertIn('SEED_LEDGER_CORRUPT', ' '.join(pl.seed_go_problems(self.store, self.spec['seed'])))
                with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'SEED_LEDGER_CORRUPT'):
                    self.authorize(self.authz(expires_at=rg.FUTURE))
                self.assertFalse(os.path.lexists(self.go))
                with self.assertRaisesRegex(pl.PlannerRefused, 'SEED_LEDGER_CORRUPT'):
                    pl.consume_seed(self.store, 5, 'ep-5', 'x')

    def test_r3_unreadable_or_malformed_stream_is_a_refusal(self):
        sid = 'b' * 64
        pl._append(self.store, sid, [('OPENED', {'stream_id': sid, 'campaign_id': 'c/x/F07', 'family': 'F07', 'regime': 'r', 'start': 1})])
        p = os.path.join(self.store, 'seeds', 'streams', sid[:16], 'STREAM.jsonl')
        os.chmod(p, 0)
        try:
            if os.access(p, os.R_OK):
                self.skipTest('running with privileges that ignore file modes')
            with pl.seed_lock(self.store):
                self.assertIn('STREAM_LOG_UNREADABLE', ' '.join(pl.seed_go_problems(self.store, 99)))
            with self.assertRaisesRegex(pl.PlannerRefused, 'STREAM_LOG_UNREADABLE'):
                pl.consumed_seeds(self.store)
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'STREAM_LOG_UNREADABLE'):
                self.authorize(self.authz(expires_at=rg.FUTURE))
            self.assertEqual(pl.stream_report(self.store)[0]['status'], 'CORRUPT')
        finally:
            os.chmod(p, 0o600)
        ev = pl.read_stream(p)   # a hand-written event, correctly chained, but not a judgment
        e = {'index': 'x', 'kind': 'JUDGED', 'seq': ev[-1]['seq'] + 1, 'prev': ev[-1]['sha256'], 'at': 'x'}
        e['sha256'] = common.sha256_obj(e)
        with open(p, 'a') as f:
            f.write(json.dumps(e, sort_keys=True) + '\n')
        with self.assertRaisesRegex(pl.PlannerRefused, 'STREAM_LOG_CORRUPT'):
            pl.consumed_seeds(self.store)
        with pl.seed_lock(self.store):
            self.assertIn('STREAM_LOG_CORRUPT', ' '.join(pl.seed_go_problems(self.store, 99)))

    def test_r4_go_file_failure_after_consumed_is_a_recorded_refusal(self):
        a = self.authz(expires_at=rg.FUTURE)
        adm = self.adm(a)
        with mock.patch.object(fe.os, 'open', _no_space_open(fe.os.open)):
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'CONSUMED WITHOUT GO'):
                self.authorize(a, adm=adm)
        self.assertFalse(os.path.lexists(self.go))
        self.assertEqual([x for x in os.listdir(self.plan['run_dir']) if x.startswith(fe.OPERATOR_GO)], [], 'no partial GO file')
        self.assertIn(self.spec['seed'], pl.consumed_seeds(self.store))
        self.assertEqual([x['seed'] for x in pl.ledger_consumed_without_go(self.store)], [self.spec['seed']],
                         'a ledger-only consumption (no stream reserved this seed) is listed')
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'already consumed'):
            self.authorize(a, adm=adm)


class R1Reconciliation(zf.Base):
    def test_r5_post_run_reconciliation_never_masks_a_completed_run(self):
        os.makedirs(os.path.join(self.store, 'seeds'))
        with open(os.path.join(self.store, 'seeds', 'CONSUMED.jsonl'), 'w') as f:
            f.write('{"torn\n')
        from v2 import factory_cli as fc
        valid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'VALID_EPISODE'}}
        rd = os.path.join(self.root, 'runs', 'ep-1')

        def plan(lab, family, work, attempt, accept, log=None, provider_opt_in=None):
            os.makedirs(rd, exist_ok=True)
            return {'episode_id': 'ep-1', 'plan_sha256': 'p' * 64, 'plan_path': os.path.join(rd, 'PLAN.json'),
                    'preflight': {'verdict': 'VERIFIED', 'checks': []}, 'environment': {}, 'inputs': {'spec_sha256': 's', 'spec': 'x'},
                    'selection': {'seed': 5, 'service_count': 16}}

        def run(*a, **k):
            open(os.path.join(rd, fe.OPERATOR_GO), 'w').close()
            return valid
        logs = []
        lab = {'store': self.store, 'release': {}, 'policy': {}}
        card = {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED', 'cleanup': 'CLEAN'}
        with mock.patch.object(fc, 'plan_episode', plan), mock.patch.object(fc, 'lab_authority', lambda *a, **k: None), \
                mock.patch.object(fc.common, 'read_json', lambda p: {}), mock.patch.object(fc.fe, 'run', run), \
                mock.patch.object(fc, 'scorecard', lambda p, r, w, **kw: card), \
                mock.patch.object(fc, 'record_run_calibration', lambda *a, **k: None):
            out = fc.run_family(lab, 'F01', ['odys'], True, 1, True, self.root, log=logs.append)
        at = out['attempts'][0]
        self.assertEqual(at['result'], 'VALID_EPISODE', 'the completed run is kept')
        self.assertTrue(at['seed_reconciliation'].startswith('PROBLEM: SEED_LEDGER_CORRUPT'), at.get('seed_reconciliation'))
        self.assertTrue(any('reconciliation problem' in m for m in logs))


class R1BoundedAndScoped(StreamBase):
    def test_r6_go_check_and_append_read_only_the_checkpoint_and_tail(self):
        cid = pl.campaign_id(UID, 'F01')
        sid = pl.stream_id(cid, 'small_sparse', 1)
        pl._append(self.store, sid, [('OPENED', {'stream_id': sid, 'campaign_id': cid, 'family': 'F01', 'regime': 'small_sparse',
                                                 'start': 1, 'version': pl.STREAM_VERSION})])
        pl._append(self.store, sid, [('JUDGED', {'index': i, 'key': 'f01.%d' % i, 'seed': 10 ** 9 + i, 'basis': 'b', 'verdict': 'INELIGIBLE',
                                                 'reason_class': 'static', 'category': 'family_rule', 'reason': 'x' * 200})
                                     for i in range(1, 3001)])
        with mock.patch.object(pl, 'replay', side_effect=AssertionError('full replay of the whole log')):
            with pl.seed_lock(self.store):
                self.assertEqual(pl.seed_go_problems(self.store, 7), [])
                pl.record_go_consumption(self.store, 7, 'ep-7', '/nowhere/run')
            pl._append(self.store, sid, [('REFUSED', {'code': 'x', 'stats': {}})])
            self.assertIn(7, pl.consumed_seeds(self.store))
        self.assertEqual(pl.load_stream(os.path.join(self.store, 'seeds', 'streams', sid[:16]))[0]['next_index'], 3001)
        with warnings.catch_warnings(record=True) as w:
            warnings.simplefilter('always', ResourceWarning)
            pl._ledger_lines(self.store)
            gc.collect()
        self.assertEqual([x for x in w if issubclass(x.category, ResourceWarning)], [], 'the ledger file is closed')

    def test_r8_duplicates_are_scoped_to_release_cluster_and_workload(self):
        fake = Fake('F01', lambda i: 'ok', same_world={2: 1, 3: 1}, rps_of=lambda i: 380 if i == 3 else 400)
        a = self.select(fake)
        self.assertEqual(self.go(a, 'ep-a'), [])
        b = self.select(fake, block=dict(BLOCK, generator_sha='b' * 40))
        self.assertEqual(b['key'], 'f01.2', 'the same structure under a new release is not "already used"')
        self.assertEqual(self.go(b, 'ep-b'), [])
        c = self.select(fake, block=dict(BLOCK, generator_sha='b' * 40))
        self.assertEqual(c['key'], 'f01.3', 'the same structure with another workload (load profile) is another experiment')

    def test_r9_a_live_holders_reservation_is_not_re_offered_nor_its_experiment(self):
        fake = Fake('F01', lambda i: 'ok' if i in (2, 3, 5) else 'bad', same_world={3: 2})
        a = self.select(fake, reserve='plan-A')
        self.assertEqual(a['key'], 'f01.2')
        b = self.select(fake, reserve='plan-B')
        self.assertEqual(b['key'], 'f01.5', 'f01.2 is held by a live plan; f01.3 would repeat its reserved experiment')
        ev = [e for e in self.events(b) if e['kind'] == 'JUDGED' and e['index'] == 3]
        self.assertEqual(ev[0]['verdict'], 'DUPLICATE')
        lease = [e for e in self.events(a) if e['kind'] == 'RESERVED'][0]['lease']
        self.assertEqual((lease['pid'], lease['host']), (os.getpid(), __import__('socket').gethostname()))
        self.assertEqual([r['reserved_live'] for r in pl.stream_report(self.store)], [[2, 5]])
        again = self.select(fake, reserve='plan-A')
        self.assertEqual(again['key'], 'f01.2', 'the holder itself gets its reservation back')

    def test_r13_seed_lock_reentrancy_is_keyed_by_real_path(self):
        link = self.store + '-link'
        os.symlink(self.store, link)
        code = ('import sys; sys.path.insert(0, %r); from v2 import planner as pl\n'
                'with pl.seed_lock(%r):\n    with pl.seed_lock(%r):\n        print("ok")\n') % (
            os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..')), self.store, link)
        try:
            p = subprocess.run([sys.executable, '-B', '-c', code], capture_output=True, text=True, timeout=20)
            self.assertEqual(p.stdout.strip(), 'ok', p.stderr)
        except subprocess.TimeoutExpired:
            self.fail('nested seed_lock through a symlinked store path deadlocked')
        finally:
            os.unlink(link)


class _Patches:
    def __init__(self, mods):
        self.mods, self.old = mods, {}

    def __enter__(self):
        for (m, n), v in self.mods.items():
            self.old[(m, n)] = getattr(m, n)
            setattr(m, n, v)

    def __exit__(self, *a):
        for (m, n), v in self.old.items():
            setattr(m, n, v)


class R1LaneLaunch(unittest.TestCase):
    """10: an F02 seed refused at the GO never opens a lane launch; a GO refused after the launch closes it (fail closed)."""

    def setUp(self):
        self.d = tempfile.mkdtemp()

    def run_f02(self, seed_consumed):
        calls = []
        if seed_consumed:
            os.makedirs(os.path.join(self.d, 'seeds'))
            with open(os.path.join(self.d, 'seeds', 'CONSUMED.jsonl'), 'w') as f:
                f.write(json.dumps({'seed': 77, 'episode_id': 'ep-earlier'}) + '\n')
        plan = {'expected_episode': {'episode_id': 'ep-x'}, 'run_dir': self.d + '/runs/ep-x', 'experiment': {'files': {}}}
        os.makedirs(plan['run_dir'])
        pp = os.path.join(plan['run_dir'], 'PLAN.json')
        with open(pp, 'w') as f:
            json.dump(plan, f)
        spec = {'seed': 77, 'steps': [{'step_id': 'a', 'family': 'F02'}]}
        mods = {(fe, 'node_image_problems'): lambda k, imgs: [], (fe, 'required_node_images'): lambda p: [],
                (fe.admission, 'admit'): lambda *a, **k: {'mode_decision': {'execution_admission': 'ADMISSIBLE'}},
                # the pre-GO lifecycle projection (F04-LIVE-2026-11-13-BLOCKED fix) is stubbed like admit
                (fe.admission, 'lifecycle_projection'): lambda *a, **k: ({}, {'execution_admission': 'ADMISSIBLE', 'blocking_causes': []}),
                (fe.f02_lane, 'admission_inputs'): lambda *a: {},
                (fe.f02_lane, 'begin'): lambda *a: (calls.append('LAUNCH'), {'episode_id': 'ep-x'})[1],
                (fe.f02_lane, 'close'): lambda store, ap, ep, rd: calls.append('CLOSE %s' % ep)}
        with _Patches(mods):
            with self.assertRaises(fe.FactoryEpisodeRefused) as cm_:
                fe.run(self.d, {'cluster': {'uid': UID}}, {}, spec, {}, {}, {}, pp, self.d + '/lc', kubectl=object(),
                       preflight_fn=lambda *a: {'verdict': 'VERIFIED', 'checks': []})
        self.assertFalse(os.path.lexists(os.path.join(plan['run_dir'], fe.OPERATOR_GO)))
        return calls, str(cm_.exception)

    def test_r10_consumed_seed_opens_no_lane_launch(self):
        calls, why = self.run_f02(True)
        self.assertEqual(calls, [], 'no LAUNCH record for a seed the GO would refuse')
        self.assertIn('already consumed', why)

    def test_r10_go_refused_after_launch_closes_it(self):
        calls, why = self.run_f02(False)
        self.assertEqual(calls, ['LAUNCH', 'CLOSE ep-x'], 'the launch is closed (EVIDENCE_INCOMPLETE halts the lane), never left open')
        self.assertIn('runner GO refused', why)


if __name__ == '__main__':
    unittest.main()
