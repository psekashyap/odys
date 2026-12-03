"""Tests of seed management for the local environment (ops/factory/v2/local_seeds.py, and `run` of local_env.py).

    python3 -I -B ops/factory/v2/tests/test_v2_local_seeds.py

No cluster and no executor: seeds are allocated, reserved, released and consumed in a temporary local home, and the
`run` tests use the simulated container runtime of test_v2_local_env.py. No episode is executed or simulated here; a
consumption is recorded for an episode id only to test that a consumed seed is never offered again.

Held here: automatic allocation, uniqueness (within a campaign, across commands, across processes), the reservation
contract (live holders exclude each other, a dead holder's seed is offered again), what a failed attempt leaves behind,
atomic consumption, explicit seeds and declared reproductions, and that a recorded seed can be re-derived from its
recorded inputs alone.
"""
import hashlib
import json
import multiprocessing
import os
import shutil
import signal
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import campaign, catalog, common, local_env as le, local_seeds as ls, planner, preflight  # noqa: E402
import test_v2_local_env as sim  # noqa: E402

UID = '0a1b2c3d-1111-4222-8333-444444444444'
OTHER_UID = 'ffffffff-1111-4222-8333-444444444444'
DEAD_LEASE = {'pid': 2 ** 22 + 12345, 'host': None, 'proc_start': 1, 'at': 0, 'expires_at': 0}   # no such process on this host


def _worker(args):
    home, n = args
    sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
    out = []
    for _ in range(n):
        out.append(ls.allocate(home, UID, 'F03', ls.holder_id('worker'))['seed'])
    return out


class Seeds(unittest.TestCase):
    def setUp(self):
        self.home = os.path.realpath(tempfile.mkdtemp(prefix='odys-seeds-'))
        self.me = ls.holder_id('test')

    def tearDown(self):
        shutil.rmtree(self.home)

    def events(self, res):
        return planner.read_stream(os.path.join(ls._stream_dir(self.home, res['stream_id']), 'STREAM.jsonl'))

    def die(self, res):
        """Make a reservation's holder a process that no longer exists (what a command that exited leaves behind)."""
        import socket
        planner._append(self.home, res['stream_id'], [('RESERVED', {'index': res['index'], 'key': res['key'], 'seed': res['seed'],
                                                                    'holder': res['holder'], 'lease': dict(DEAD_LEASE, host=socket.gethostname())})])

    # ------------------------------------------------------------------------------------- derivation
    def test_the_derivation_is_the_factorys_and_does_not_change(self):
        cid, key, seed = ls.derive(UID, 'F03', 1)
        self.assertEqual((cid, key), ('odys-factory/0a1b2c3d/F03', 'f03.1'))
        self.assertEqual(seed, campaign.entry_seed(cid, key))
        # golden values, also computed outside this code from the stated formula (sha256 of 'version|campaign id|key', the
        # first 8 bytes big-endian, shifted right by one): a change of the derivation would change every world of every run
        self.assertEqual(seed, 8166968057219815611)
        self.assertEqual(ls.derive(UID, 'DC-1v2', 7)[1:], ('dc-1v2.7', 7215062508545986016))
        digest = hashlib.sha256(('%s|%s|%s' % (campaign.SEED_VERSION, cid, key)).encode()).digest()
        self.assertEqual(seed, int.from_bytes(digest[:8], 'big') >> 1)
        self.assertTrue(all(ls.valid_seed(ls.derive(UID, s, i)[2]) for s in catalog.SCENARIOS for i in (1, 2, 1000)))

    def test_a_seed_depends_on_the_cluster_the_scenario_and_the_index_and_on_nothing_else(self):
        base = ls.derive(UID, 'F03', 1)[2]
        self.assertEqual(base, ls.derive(UID, 'F03', 1)[2])
        self.assertEqual(base, ls.derive(UID[:8] + '-another-suffix', 'F03', 1)[2], 'the campaign id carries the UID prefix')
        for other in (ls.derive(OTHER_UID, 'F03', 1), ls.derive(UID, 'F01', 1), ls.derive(UID, 'F03', 2)):
            self.assertNotEqual(base, other[2])
        for bad in (None, '', 'short', 1234):
            with self.subTest(bad), self.assertRaises(ls.SeedRefused):
                ls.derive(bad, 'F03', 1)
        for bad in (0, -1, 1.0, True, '1'):
            with self.subTest(bad), self.assertRaises(ls.SeedRefused):
                ls.derive(UID, 'F03', bad)

    def test_the_world_scenario_and_seed_are_three_things(self):
        """The seed fixes a world; the scenario is the fault put into it; the key says where the seed came from."""
        a, b = ls.allocate(self.home, UID, 'F03', self.me), ls.allocate(self.home, UID, 'F05', self.me)
        self.assertNotEqual(a['seed'], b['seed'])
        self.assertNotEqual(a['stream_id'], b['stream_id'], 'each scenario has its own stream')
        self.assertEqual((a['scenario'], a['key'], a['origin']), ('F03', 'f03.1', 'DERIVED'))
        self.assertEqual(a['seed_text'], str(a['seed']))
        self.assertEqual(a['fold'], planner.fold(a['seed']))

    # ------------------------------------------------------------------------------------- allocation and uniqueness
    def test_each_scenario_draws_from_the_regime_and_key_range_the_planner_uses(self):
        for s in catalog.SCENARIOS:
            want = ('small_dense', 100001) if s in ('IC-1', 'IC-2v2') else ('small_sparse', 1)
            self.assertEqual(ls.stream_for(s), want, s)
        self.assertEqual(ls.stream_for('IC-2v2'), tuple(planner.INDEPENDENT_REGIMES[-1]))
        r = ls.allocate(self.home, UID, 'IC-2v2', self.me)
        self.assertEqual((r['regime'], r['index'], r['key']), ('small_dense', 100001, 'ic-2v2.100001'))
        self.assertEqual(r['stream_id'], planner.stream_id(r['campaign_id'], 'small_dense', 100001), 'the stream the planner would open')
        self.assertEqual(ls.reconstruct(json.loads(json.dumps(r)), UID), [])

    def test_a_holder_that_asks_twice_gets_two_seeds(self):
        got = [ls.allocate(self.home, UID, 'F03', self.me) for _ in range(5)]
        self.assertEqual([g['index'] for g in got], [1, 2, 3, 4, 5])
        self.assertEqual(len({g['seed'] for g in got}), 5)

    def test_no_seed_repeats_within_a_campaign(self):
        taken, got = set(), []
        for s in catalog.SCENARIOS:
            r = ls.allocate(self.home, UID, s, self.me, avoid=taken)
            taken.add(r['seed'])
            got.append(r)
        self.assertEqual(len({g['seed'] for g in got}), 14)
        first = ls.derive(UID, 'F09', 1)[2]
        shutil.rmtree(os.path.join(self.home, 'seeds'))
        r = ls.allocate(self.home, UID, 'F09', self.me, avoid={first})         # a collision with a seed the campaign already holds
        self.assertEqual((r['index'], r['seed']), (2, ls.derive(UID, 'F09', 2)[2]), 'the next index is taken instead')

    def test_concurrent_commands_never_get_the_same_seed(self):
        with multiprocessing.get_context('fork').Pool(6) as pool:
            got = [s for part in pool.map(_worker, [(self.home, 8)] * 6) for s in part]
        self.assertEqual(len(got), 48)
        self.assertEqual(len(set(got)), 48, 'the choice and the reservation are one step under the seed lock')
        self.assertEqual(sorted(got), sorted(ls.derive(UID, 'F03', i)[2] for i in range(1, 49)), 'and no index was skipped')
        rep = [s for s in ls.report(self.home) if s['family'] == 'F03'][0]
        self.assertTrue(rep['cursor_checkpoint_current'])
        self.assertEqual(rep['reserved_live'], [], 'the workers are gone: none of their reservations is live')
        self.assertEqual(rep['stream_id'], planner.stream_id('odys-factory/0a1b2c3d/F03', 'small_sparse', 1), 'the stream the planner would open')

    # ------------------------------------------------------------------------------------- the reservation contract
    def test_a_reservation_of_a_command_that_exited_is_offered_again(self):
        """Observed and questioned before: a plan reserved a seed, and a later command was offered the same seed. That is
        the contract: a reservation is a lease of a live process. Nothing was started with the seed."""
        first = ls.allocate(self.home, UID, 'F03', 'gone-holder')
        self.die(first)
        again = ls.allocate(self.home, UID, 'F03', self.me)
        self.assertEqual((again['index'], again['seed']), (first['index'], first['seed']))
        self.assertFalse(ls.release(self.home, first, 'late', reoffer=True), 'the old holder no longer holds it and cannot release it')
        self.assertEqual(ls.allocate(self.home, UID, 'F03', self.me)['index'], 2, 'while the new holder lives, it is not offered a third time')

    def test_a_command_that_crashed_holding_a_seed_does_not_keep_it(self):
        """A real process this time: it reserves a seed and dies without releasing it (os._exit, no cleanup)."""
        r, w = os.pipe()
        pid = os.fork()
        if pid == 0:
            os.close(r)
            got = ls.allocate(self.home, UID, 'F03', ls.holder_id('crashing'))
            os.write(w, str(got['seed']).encode())
            os._exit(9)
        os.close(w)
        seed = int(os.read(r, 64))
        os.close(r)
        os.waitpid(pid, 0)
        rep = [s for s in ls.report(self.home) if s['family'] == 'F03'][0]
        self.assertEqual((rep['reserved'], rep['reserved_live'], rep['consumed']), ([1], [], 0), 'recorded as reserved, known not to be live')
        self.assertEqual(ls.allocate(self.home, UID, 'F03', self.me)['seed'], seed, 'the next command is offered the seed: nothing ran with it')

    def test_what_makes_a_seed_run_once_is_consumption_not_reservation(self):
        a = ls.allocate(self.home, UID, 'F03', 'gone-holder')
        self.die(a)
        b = ls.allocate(self.home, UID, 'F03', self.me)                       # the same seed, re-offered
        self.assertEqual(a['seed'], b['seed'])
        ls.consume(self.home, b, 'ep-b', os.path.join(self.home, 'runs', 'ep-b'))
        with self.assertRaises(ls.SeedRefused) as cm:
            ls.consume(self.home, a, 'ep-a', os.path.join(self.home, 'runs', 'ep-a'))
        self.assertIn('no longer reserved', str(cm.exception), 'two plans of one seed never both run')
        self.assertEqual(ls.allocate(self.home, UID, 'F03', self.me)['index'], 2)
        self.assertIn(b['seed'], planner.consumed_seeds(self.home))

    def test_consumption_is_refused_for_a_seed_any_record_already_consumed(self):
        a = ls.allocate(self.home, UID, 'F03', self.me)
        planner.consume_seed(self.home, a['seed'], 'ep-elsewhere', 'recorded by another path')   # the legacy ledger alone
        with self.assertRaises(ls.SeedRefused) as cm:
            ls.consume(self.home, a, 'ep-a', os.path.join(self.home, 'runs', 'ep-a'))
        self.assertIn('already consumed by ep-elsewhere', str(cm.exception))
        self.assertEqual(ls.allocate(self.home, UID, 'F03', self.me)['index'], 2, 'and it is not allocated again')

    def test_consumed_seeds_are_never_offered_again_also_after_the_process_is_gone(self):
        a = ls.allocate(self.home, UID, 'F03', self.me)
        rec = ls.consume(self.home, a, 'ep-1', os.path.join(self.home, 'runs', 'ep-1'))
        self.assertEqual((rec['seed'], rec['episode_id'], rec['reproduction_of']), (a['seed'], 'ep-1', []))
        kinds = [e['kind'] for e in self.events(a)]
        self.assertEqual(kinds, ['OPENED', 'RESERVED', 'CONSUMED'])
        self.assertEqual([x['seed'] for x in planner._ledger_lines(self.home)], [a['seed']], 'the ledger line the Factory reads')
        fresh = ls.allocate(self.home, UID, 'F03', ls.holder_id('later'))
        self.assertEqual(fresh['index'], 2)

    # ------------------------------------------------------------------------------------- failed and abandoned attempts
    def test_a_release_states_its_consequence(self):
        a = ls.allocate(self.home, UID, 'F03', self.me)
        with self.assertRaises(TypeError):
            ls.release(self.home, a, 'unclear', reoffer=None)
        self.assertTrue(ls.release(self.home, a, 'blocked before anything was created', reoffer=True))
        self.assertFalse(ls.release(self.home, a, 'twice', reoffer=True), 'a released reservation is not released again')
        b = ls.allocate(self.home, UID, 'F03', self.me)
        self.assertEqual(b['index'], 1, 'nothing was created with it: it is offered again')
        self.assertTrue(ls.release(self.home, b, 'the world was created and the run failed', reoffer=False))
        c = ls.allocate(self.home, UID, 'F03', self.me)
        self.assertEqual(c['index'], 2, 'a world existed: the index is retired')
        self.assertNotIn(b['seed'], planner.consumed_seeds(self.home), 'retired is not consumed: nothing claims it ran')
        last = [e for e in self.events(b) if e['kind'] == 'RELEASED'][-1]
        self.assertEqual((last['reoffer'], last['why']), (False, 'the world was created and the run failed'))

    def test_a_consumption_that_cannot_be_written_starts_nothing_and_keeps_the_seed_safe(self):
        a = ls.allocate(self.home, UID, 'F03', self.me)
        real = planner._ledger_append

        def full(*_):
            raise OSError(28, 'No space left on device')
        planner._ledger_append = full
        try:
            with self.assertRaises(ls.SeedRefused) as cm:
                ls.consume(self.home, a, 'ep-1', os.path.join(self.home, 'runs', 'ep-1'))
        finally:
            planner._ledger_append = real
        self.assertIn('nothing is started', str(cm.exception))
        # the chained CONSUMED event was written before the ledger line failed: the seed stays excluded (fail closed)
        self.assertIn(a['seed'], planner.consumed_seeds(self.home))
        self.assertEqual(ls.allocate(self.home, UID, 'F03', self.me)['index'], 2)

    def test_a_torn_seed_record_refuses_allocation(self):
        a = ls.allocate(self.home, UID, 'F03', self.me)
        with open(os.path.join(ls._stream_dir(self.home, a['stream_id']), 'STREAM.jsonl'), 'a') as f:
            f.write('{"kind": "RESERVED", "torn')
        for f in (lambda: ls.allocate(self.home, UID, 'F03', self.me), lambda: ls.reserve_explicit(self.home, UID, 'F03', 5, self.me),
                  lambda: ls.consume(self.home, a, 'ep', os.path.join(self.home, 'r'))):
            with self.assertRaises(ls.SeedRefused) as cm:
                f()
            self.assertIn('STREAM_LOG_CORRUPT', str(cm.exception))

    # ------------------------------------------------------------------------------------- explicit seeds
    def test_seeds_on_the_command_line_are_decimal_digits_in_range(self):
        self.assertEqual([ls.parse_seed(x) for x in ('0', '588', str(ls.SEED_MAX))], [0, 588, ls.SEED_MAX])
        for bad in ('', '-1', '+5', '5.0', '0x10', '1e3', ' 7', '7 ', '007', str(ls.SEED_MAX + 1), '9' * 30, '５８８', 'F03', None, 588):
            with self.subTest(bad), self.assertRaises(ls.SeedRefused):
                ls.parse_seed(bad)
        for bad in (-1, ls.SEED_MAX + 1, 1.0, True, '5'):
            self.assertFalse(ls.valid_seed(bad), bad)
            with self.assertRaises(ls.SeedRefused):
                ls.reserve_explicit(self.home, UID, 'F03', bad, self.me)

    def test_an_explicit_seed_is_reserved_consumed_and_then_refused(self):
        a = ls.reserve_explicit(self.home, UID, 'F03', 588, self.me)
        self.assertEqual((a['seed'], a['seed_text'], a['origin'], a['key'], a['reproduction_of']), (588, '588', 'EXPLICIT', 'explicit.588', []))
        with self.assertRaises(ls.SeedRefused) as cm:
            ls.reserve_explicit(self.home, UID, 'F03', 588, ls.holder_id('other'))
        self.assertIn('reserved by a running command', str(cm.exception))
        ls.consume(self.home, a, 'ep-588', os.path.join(self.home, 'runs', 'ep-588'))
        with self.assertRaises(ls.SeedRefused) as cm:
            ls.reserve_explicit(self.home, UID, 'F03', 588, self.me)
        self.assertIn('already used here (ep-588)', str(cm.exception))
        self.assertIn('--reuse-seed', str(cm.exception))
        with self.assertRaises(ls.SeedRefused):
            ls.reserve_explicit(self.home, UID, 'F05', 588, self.me)           # the same world for another scenario is still a reuse

    def test_a_reproduction_is_declared_and_recorded_as_one(self):
        a = ls.reserve_explicit(self.home, UID, 'F03', 588, self.me)
        ls.consume(self.home, a, 'ep-first', os.path.join(self.home, 'runs', 'ep-first'))
        b = ls.reserve_explicit(self.home, UID, 'F03', 588, self.me, reproduce=True)
        self.assertEqual(b['reproduction_of'], ['ep-first'])
        rec = ls.consume(self.home, b, 'ep-second', os.path.join(self.home, 'runs', 'ep-second'))
        self.assertEqual(rec['reproduction_of'], ['ep-first'], 'never an independent sample')
        self.assertEqual([e.get('reproduction_of') for e in self.events(b) if e['kind'] == 'RESERVED'], [[], ['ep-first']])

    def test_an_explicit_seed_equal_to_a_derived_one_is_one_seed(self):
        d = ls.allocate(self.home, UID, 'F03', self.me)
        with self.assertRaises(ls.SeedRefused):
            ls.reserve_explicit(self.home, UID, 'F03', d['seed'], ls.holder_id('other'))   # held by a live reservation
        ls.release(self.home, d, 'blocked', reoffer=True)
        e = ls.reserve_explicit(self.home, UID, 'F03', d['seed'], self.me)
        ls.consume(self.home, e, 'ep-x', os.path.join(self.home, 'runs', 'ep-x'))
        self.assertEqual(ls.allocate(self.home, UID, 'F03', self.me)['index'], 2, 'the derived stream skips the seed consumed as explicit')

    # ------------------------------------------------------------------------------------- reconstruction
    def test_a_recorded_seed_is_rederived_from_its_recorded_inputs(self):
        a = ls.allocate(self.home, UID, 'F03', self.me)
        entry = json.loads(json.dumps(a))                                      # as it comes back from a record
        self.assertEqual(ls.reconstruct(entry, UID), [])
        for change, word in (({'seed': a['seed'] + 1, 'seed_text': str(a['seed'] + 1)}, 'not the derivation'), ({'index': 2}, 'not those of this cluster'),
                             ({'key': 'f03.2'}, 'not those of this cluster'), ({'seed_text': '1'}, 'do not agree'), ({'fold': 1}, 'fold'),
                             ({'scenario': 'F05'}, 'not those of this cluster'), ({'origin': 'GUESSED'}, 'neither')):
            with self.subTest(change):
                self.assertTrue(any(word in w for w in ls.reconstruct(dict(entry, **change), UID)), ls.reconstruct(dict(entry, **change), UID))
        self.assertTrue(ls.reconstruct(entry, OTHER_UID), 'another cluster gives other seeds')
        e = ls.reserve_explicit(self.home, UID, 'F03', 588, self.me)
        self.assertEqual(ls.reconstruct(json.loads(json.dumps(e)), UID), [])
        self.assertEqual(ls.reconstruct(json.loads(json.dumps(e)), OTHER_UID), [], 'an explicit seed is the same world on any cluster')

    def test_a_seed_survives_json_as_a_number_and_as_text(self):
        big = ls.SEED_MAX                                                      # beyond 2^53: a reader with 64-bit floats would round it
        a = ls.reserve_explicit(self.home, UID, 'F03', big, self.me)
        back = json.loads(json.dumps(a, sort_keys=True))
        self.assertEqual((back['seed'], int(back['seed_text'])), (big, big))
        self.assertEqual(int(float(big)) == big, False, 'which is why the text form is recorded beside the number')

    def test_no_private_store_is_read(self):
        """Allocation uses the local home only: with HOME pointing nowhere and no Factory store, it works unchanged."""
        old = dict(os.environ)
        os.environ.update(HOME=os.path.join(self.home, 'no-home'), ODYS_FACTORY_STORE=os.path.join(self.home, 'no-store'))
        try:
            a = ls.allocate(self.home, UID, 'F03', self.me)
        finally:
            os.environ.clear()
            os.environ.update(old)
        self.assertEqual(a['seed'], ls.derive(UID, 'F03', 1)[2])
        self.assertEqual(sorted(os.listdir(self.home)), ['seeds'])


class Run(unittest.TestCase):
    """`odys local run` on the simulated runtime: seeds are automatic, recorded and released; nothing is executed."""

    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='odys-run-'))
        self.home = os.path.join(self.d, 'home')
        self.host = sim.FakeHost()
        le.up(self.home, sh=self.host, now=sim.NOW, which=sim.all_tools, statvfs=lambda p: sim.Disk(40))
        self.uid = self.host.clusters['odys-local']['uid']
        self.calls = len(self.host.calls)

    def tearDown(self):
        for r, ds, _ in os.walk(self.d):
            for x in ds:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def run_(self, scenarios, **kw):
        kw.setdefault('now', sim.NOW + 10)
        kw.setdefault('identity', lambda: {'revision': 'a' * 40, 'generator_tree': 'b' * 40, 'modified_files': False})
        return le.run(self.home, scenarios, **kw)

    def test_a_run_gets_its_seed_by_itself_and_records_the_plan(self):
        out = self.run_(['F03'])
        row = out['scenarios'][0]
        self.assertEqual((out['status'], out['executed'], row['executed']), ('BLOCKED', 0, False))
        self.assertEqual((row['seed'], row['key'], row['origin'], row['judged']), (ls.derive(self.uid, 'F03', 1)[2], 'f03.1', 'DERIVED', False))
        plan = common.read_json(out['plan']['path'])
        self.assertEqual(os.stat(out['plan']['path']).st_mode & 0o777, 0o444)
        self.assertEqual(out['plan']['sha256'], common.sha256_file(out['plan']['path']))
        self.assertEqual((plan['status'], plan['executed'], plan['mode'], plan['automatic_remediation']), ('BLOCKED', False, 'OBSERVE', False))
        self.assertEqual(plan['cluster'], {'name': 'odys-local', 'uid': self.uid})
        self.assertEqual(plan['source'], {'revision': 'a' * 40, 'generator_tree': 'b' * 40, 'modified_files': False})
        self.assertEqual(plan['world_profile'], le.WORLD_PROFILE)
        self.assertEqual((plan['runtime_image'], plan['seed_version']), (None, campaign.SEED_VERSION))
        self.assertIn('no executor image', plan['runtime_image_note'])
        self.assertEqual(plan['limits'], le.DEFAULT_LIMITS)
        self.assertEqual(le.verify_plan(out['plan']['path']), [])
        self.assertEqual(len(self.host.calls), self.calls, 'the cluster is never addressed')

    def test_the_recorded_world_profile_is_the_planners(self):
        block = planner.world_block({'source': {'revision': 'c' * 40}}, 'repo', 'sha256:' + '0' * 64, preflight.DEFAULT_AUTHORITY)
        self.assertEqual({k: block[k] for k in le.WORLD_PROFILE}, le.WORLD_PROFILE)
        self.assertEqual(block['regime'], ls.REGIME, 'the regime of a single-fault scenario; recorded per entry')

    def test_a_blocked_run_consumes_no_seed_and_the_next_run_is_offered_the_same_one(self):
        first = self.run_(['F03'])
        self.assertEqual(planner.consumed_seeds(self.home), set())
        self.assertEqual([s['reserved_live'] for s in ls.report(self.home)], [[]], 'nothing stays reserved')
        second = self.run_(['F03'], now=sim.NOW + 20)
        self.assertEqual(second['scenarios'][0]['seed'], first['scenarios'][0]['seed'], 'no world was created with it')
        self.assertNotEqual(second['plan']['path'], first['plan']['path'], 'each plan is its own record')
        self.assertEqual(second['plan']['campaign_identity'], first['plan']['campaign_identity'], 'the same inputs are the same campaign')

    def test_a_campaign_gives_every_scenario_its_own_seed_and_one_identity(self):
        out = self.run_(le.scenario_ids())
        seeds = [r['seed'] for r in out['scenarios']]
        self.assertEqual(len(set(seeds)), 14)
        self.assertEqual(out['counts']['BLOCKED_BY_DEPENDENCY'], 14)
        plan = common.read_json(out['plan']['path'])
        self.assertEqual([e['scenario'] for e in plan['entries']], list(catalog.SCENARIOS))
        self.assertEqual(le.verify_plan(out['plan']['path']), [])
        other = self.run_(['F03'], now=sim.NOW + 30)
        self.assertNotEqual(other['plan']['campaign_identity'], out['plan']['campaign_identity'])
        event = [json.loads(x) for x in common.read_text(os.path.join(self.home, 'infra', 'LAB-odys-local.events.jsonl')).splitlines()][-2]
        self.assertEqual((event['kind'], event['status'], len(event['seeds'])), ('RUN_REFUSED', 'BLOCKED', 14))

    def test_an_explicit_seed_reproduces_a_world_and_goes_with_one_scenario(self):
        out = self.run_(['F03'], seed=588)
        row = out['scenarios'][0]
        self.assertEqual((row['seed'], row['seed_text'], row['origin'], row['key']), (588, '588', 'EXPLICIT', 'explicit.588'))
        self.assertEqual(le.verify_plan(out['plan']['path']), [])
        self.assertEqual(self.run_(['F03'], seed=588, now=sim.NOW + 40)['scenarios'][0]['seed'], 588, 'not consumed: it can be planned again')
        for kw, scen in ((dict(seed=588), le.scenario_ids()), (dict(seed=588), ['F03', 'F05']), (dict(reuse_seed=True), ['F03']),
                         (dict(seed=-1), ['F03']), (dict(seed='588'), ['F03']), (dict(seed=2 ** 63), ['F03'])):
            with self.subTest(kw), self.assertRaises(le.LocalRefused) as cm:
                self.run_(scen, **kw)
            self.assertEqual(cm.exception.code, 64)

    def test_a_seed_already_used_is_refused_unless_the_reproduction_is_declared(self):
        res = ls.reserve_explicit(self.home, self.uid, 'F03', 588, ls.holder_id('earlier'))
        ls.consume(self.home, res, 'ep-earlier', os.path.join(self.home, 'runs', 'ep-earlier'))   # as a completed earlier run would have
        with self.assertRaises(le.LocalRefused) as cm:
            self.run_(['F03'], seed=588)
        self.assertIn('already used here (ep-earlier)', str(cm.exception))
        out = self.run_(['F03'], seed=588, reuse_seed=True)
        self.assertEqual(out['scenarios'][0]['reproduction_of'], ['ep-earlier'])
        self.assertEqual(common.read_json(out['plan']['path'])['entries'][0]['reproduction_of'], ['ep-earlier'])

    def test_a_failure_while_planning_releases_what_was_reserved(self):
        def broken():
            raise RuntimeError('the source identity could not be read')
        with self.assertRaises(RuntimeError):
            self.run_(le.scenario_ids(), identity=broken)
        self.assertTrue(all(s['reserved_live'] == [] and s['reserved'] == [] for s in ls.report(self.home)), 'no reservation is left behind')
        self.assertFalse(os.path.isdir(os.path.join(self.home, 'plans')) and os.listdir(os.path.join(self.home, 'plans')), 'and no plan record')
        self.assertEqual(self.run_(['F03'])['scenarios'][0]['key'], 'f03.1')

    def test_a_run_killed_while_planning_blocks_nothing_and_keeps_no_seed(self):
        def stuck():
            time.sleep(120)
        pid = os.fork()
        if pid == 0:
            try:
                le.run(self.home, ['F03'], now=sim.NOW + 10, identity=stuck)
            finally:
                os._exit(0)
        deadline = time.time() + 30
        while time.time() < deadline and not any(s['reserved_live'] for s in ls.report(self.home)):
            time.sleep(0.05)
        held = [s for s in ls.report(self.home) if s['reserved_live']]
        self.assertEqual(len(held), 1, 'the planning command holds its seed while it lives')
        with self.assertRaises(le.LocalRefused) as cm:
            self.run_(['F03'])
        self.assertIn('another `odys local` command', str(cm.exception), 'one writer at a time')
        os.kill(pid, signal.SIGKILL)
        os.waitpid(pid, 0)
        out = self.run_(['F03'])                                               # the writer lock died with the process
        self.assertEqual((out['scenarios'][0]['key'], out['status']), ('f03.1', 'BLOCKED'), 'and its seed is offered again')
        self.assertEqual(planner.consumed_seeds(self.home), set())
        self.assertEqual(os.listdir(os.path.join(self.home, 'plans')), [os.path.basename(out['plan']['path'])], 'the killed run left no plan record')

    def test_a_run_never_reports_an_execution(self):
        for out in (self.run_(['F03']), self.run_(le.scenario_ids(), now=sim.NOW + 11), self.run_(['F03'], seed=588, now=sim.NOW + 12)):
            text = json.dumps(out) + json.dumps(common.read_json(out['plan']['path']))
            for word in ('RUN_COMPLETE', 'SUCCESS', 'COMPLETED', 'VALID_EPISODE', 'PASS', '"VERIFIED"', 'RECOVERED'):
                self.assertNotIn(word, text, word)
            self.assertEqual((out['executed'], out['execution'], out['status']), (0, 'NONE: plan only, no episode was executed', 'BLOCKED'))
            self.assertTrue(all(r['executed'] is False and r['judged'] is False for r in out['scenarios']))
            self.assertEqual(out['counts']['RUNNABLE_AND_VERIFIED'], 0)

    def test_without_a_cluster_a_session_or_under_stop_no_seed_is_allocated(self):
        bare = os.path.join(self.d, 'bare')
        out = le.run(bare, ['F03'], now=sim.NOW)
        self.assertEqual((out['plan'], out['scenarios'][0]['seed']), (None, None))
        self.assertIn('no local cluster exists', out['scenarios'][0]['seed_status'])
        self.assertFalse(os.path.exists(bare), 'and nothing is written')
        out = self.run_(['F03'], now=sim.NOW + 13 * 3600)
        self.assertIn('session is not in force', out['scenarios'][0]['seed_status'])
        open(os.path.join(self.home, 'STOP'), 'w').close()
        out = self.run_(['F03'])
        self.assertIn('STOP latch', out['scenarios'][0]['seed_status'])
        self.assertFalse(os.path.isdir(os.path.join(self.home, 'seeds')), 'no seed stream was opened by any of these')

    def test_a_plan_record_that_was_changed_does_not_verify(self):
        out = self.run_(le.scenario_ids())
        plan = common.read_json(out['plan']['path'])
        for edit in (lambda p: p['entries'][0].update(seed=1, seed_text='1'), lambda p: p.update(status='COMPLETED', executed=True),
                     lambda p: p['entries'][1].update(seed=p['entries'][0]['seed'], seed_text=p['entries'][0]['seed_text'])):
            changed = json.loads(json.dumps(plan))
            edit(changed)
            path = os.path.join(self.d, 'changed.json')
            with open(path, 'w') as f:
                json.dump(changed, f)
            self.assertTrue(le.verify_plan(path))
        self.assertEqual(le.verify_plan(os.path.join(self.d, 'absent.json'))[0][:10], 'unreadable')

    def test_the_seed_and_scenario_stay_out_of_every_brain_safe_place(self):
        """A plan names the scenario and its seed: evaluator-side facts. They are written under the local home's plans/ and
        seeds/ only, never into a view directory, and the session record, which the cluster lifecycle reads, carries neither."""
        out = self.run_(['F03'])
        seed = out['scenarios'][0]['seed_text']
        hits = []
        for r, _, fs in os.walk(self.home):
            for f in fs:
                if seed in common.read_text(os.path.join(r, f)):
                    hits.append(os.path.relpath(os.path.join(r, f), self.home).split(os.sep)[0])
        self.assertEqual(sorted(set(hits)), ['infra', 'plans', 'seeds'])
        self.assertNotIn(seed, common.read_text(le.latest_session(self.home, 'odys-local')[1]))


if __name__ == '__main__':
    unittest.main()
