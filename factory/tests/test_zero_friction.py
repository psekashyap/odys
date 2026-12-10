"""Zero-friction Factory (offline, SYNTHETIC; no cluster, no fault, no real process launched).

host capacity: evidence-calibrated world footprint, balloon excursion reserve, OOM vs guard-abort budgets, V1 host gate;
planner: published deterministic rule with readable rejections, consumed seeds never reused, held families refused;
CLI: honest LAB command authority, bounded retry policy, no scanned process names in its own command lines.
"""
import json
import os
import re
import shutil
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from factory import common, factory_cli as fc, host_capacity as hc, planner as pl, preflight as pf  # noqa: E402
import test_admission_modes as am  # noqa: E402
import test_core as core  # noqa: E402

SCAN = re.compile(r'arena-gate|arena-factory-production|arena-ctl')


def ledger(path, values, phases=None):
    """A guard ledger with MemAvailable per tick (15 s apart)."""
    with open(path, 'w') as f:
        for i, v in enumerate(values):
            ph = (phases or {}).get(i, 'RUNNING' if 0 < i < len(values) - 1 else 'STARTING')
            f.write(json.dumps({'stage': 'TICK', 'at': '2026-11-11T07:%02d:%02d+00:00' % (40 + i // 4, (i % 4) * 15),
                                'data': {'phase': ph, 'observed': {'mem_available_gib': v}}}) + '\n')
    return path


# the shape of the first live episode (ep-<withheld>): steady ~26.7, a 21 GiB balloon ramp, instant release
VALID_REC = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'},
             'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED'}}
LIVE = [29.04, 27.81, 27.57, 27.54, 26.98, 26.26, 23.8, 20.96, 18.09, 15.04, 12.36, 9.82, 7.77, 5.79, 26.75, 26.7, 26.66, 25.92, 26.6, 27.73]


def host(avail=60.0, balloon=True, now=0.0, disk=120.0):
    return {'mem_total_gib': 31.3, 'mem_available_gib': avail, 'balloon_present': balloon, 'balloon_deflate_on_oom': True,
            'balloon_now_gib': now, 'cpus': 8, 'disk_free_gib': disk, 'at': 'x'}


class Base(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.store = os.path.join(self.root, 'store')
        os.makedirs(self.store)
        self.e = core.env()
        self.policy = am.adopted_policy(self.e, os.path.join(self.root, 'pstore'))

    def tearDown(self):
        shutil.rmtree(self.root, ignore_errors=True)

    def calibrate(self, values=LIVE, services=22):
        rec = hc.derive_from_guard_ledger(ledger(os.path.join(self.root, 'g.jsonl'), values), services, 6272, 'ep-test',
                                          attribution='balloon (test)')
        hc.record_calibration(self.store, rec)
        return rec


class HostCapacity(Base):
    def test_calibration_separates_the_balloon_excursion_from_the_world(self):
        rec = self.calibrate()
        self.assertAlmostEqual(rec['world_peak_gib'], 29.04 - 25.92, places=2)
        self.assertEqual(len(rec['excursions']), 1)
        self.assertGreater(rec['excursions'][0]['size_gib'], 20)
        self.assertEqual(rec['excursions'][0]['attribution'], 'balloon (test)')
        samples = [{'at': json.loads(ln)['at'], 'balloon_now_gib': 26.98 - json.loads(ln)['data']['observed']['mem_available_gib']
                    if 6 <= i <= 13 else 0.0} for i, ln in enumerate(open(os.path.join(self.root, 'g.jsonl')))]
        exact = hc.derive_from_guard_ledger(os.path.join(self.root, 'g.jsonl'), 22, 6272, 'ep-x', host_samples=samples)
        self.assertEqual(exact['excursions'], [], 'with recorded balloon sizes the excursion is subtracted exactly')

    def test_unsuitable_worlds_are_rejected_before_deployment(self):
        self.calibrate()
        h = host(29.0)
        self.assertEqual(hc.admit(22, self.policy, self.store, host=h)['status'], hc.REFUSED, 'the live world size, today')
        self.assertEqual(hc.admit(22, self.policy, self.store, host=h)['risk'], 'BALLOON_ABORT_RISK')
        self.assertEqual(hc.admit(15, self.policy, self.store, host=h)['status'], hc.VERIFIED)
        a = hc.admit(22, self.policy, self.store, host=host(29.0, balloon=False))
        self.assertEqual((a['status'], a.get('risk')), (hc.VERIFIED, None), 'no balloon device: no excursion reserve')
        big = hc.admit(400, self.policy, self.store, host=host(29.0, balloon=False), requested_memory_mib=100 * 1024)
        self.assertEqual(big['status'], hc.REFUSED, 'OOM never accepted')
        self.assertIn('OOM', big['reason'])

    def test_extrapolated_worlds_use_requested_memory_and_physical_cpu(self):
        self.calibrate()   # largest calibrated world: 22 services
        h, nb = host(29.0), host(29.0, balloon=False)
        self.assertIn('beyond the calibrated range', hc.admit(40, self.policy, self.store, host=nb)['reason'],
                      'no requested memory -> no extrapolation (fails closed)')
        a = hc.admit(40, self.policy, self.store, host=nb, requested_memory_mib=11840, requested_cpu_milli=6250)
        self.assertEqual(a['status'], hc.VERIFIED, a['reason'])
        self.assertEqual(a['world_projected_gib'], 11.56, 'requested memory (11.56 GiB) exceeds 40 x 0.232 = 9.27 GiB')
        self.assertEqual(a['extrapolated']['largest_calibrated_services'], 22)
        self.assertEqual(hc.admit(27, self.policy, self.store, host=nb)['status'], hc.VERIFIED,
                         'inside 1.25 x the calibrated range the per-service model applies')
        c = hc.admit(20, self.policy, self.store, host=nb, requested_cpu_milli=7600)
        self.assertEqual(c['status'], hc.REFUSED)
        self.assertIn('8 physical CPUs less the measured 500 m idle overhead (7500 m)', c['reason'])
        n = hc.max_services(self.policy, self.store, host=h)
        self.assertTrue(15 <= n < 22, n)
        self.assertEqual(hc.max_services(self.policy, self.store, host=host(10.0)), 0, 'a busy host admits nothing')

    def test_max_services_reaches_the_largest_worlds(self):
        # large-dense worlds have 120-200 services: a host that admits 230 is reported as 230, never capped at 199
        seen = []

        def admit(n, *a, **k):
            seen.append(n)
            return {'status': hc.VERIFIED if n <= 230 else hc.REFUSED}
        with mock.patch.object(hc, 'admit', admit):
            self.assertEqual(hc.max_services(self.policy, self.store, host=host()), 230)
            self.assertEqual(seen[-1], 231)
        with mock.patch.object(hc, 'admit', lambda *a, **k: {'status': hc.VERIFIED}):
            self.assertEqual(hc.max_services(self.policy, self.store, host=host()), hc.MAX_SERVICES_SEARCH)
        self.assertGreater(hc.MAX_SERVICES_SEARCH, 200)

    def test_insufficient_evidence_fails_closed(self):
        self.assertEqual(hc.admit(5, self.policy, self.store, host=host())['status'], hc.NOT_VERIFIED, 'no calibration')
        rec = hc.derive_from_guard_ledger(ledger(os.path.join(self.root, 'flat.jsonl'), [29, 28, 28, 28, 28, 29]), 10, 2000, 'ep-flat')
        hc.record_calibration(self.store, rec)
        self.assertEqual(hc.admit(5, self.policy, self.store, host=host(balloon=True))['status'], hc.VERIFIED,
                         'a balloon that is not inflated takes nothing now')
        self.assertEqual(hc.admit(5, self.policy, self.store, host=dict(host(), balloon_present=None))['status'], hc.NOT_VERIFIED,
                         'a host that does not say whether it has a balloon is not measured')
        self.assertEqual(hc.admit(5, self.policy, self.store, host=host(balloon=False))['status'], hc.VERIFIED)

    def test_host_gate_waits_for_the_balloon_and_is_bounded(self):
        seq = [host(now=3.0, avail=20), host(now=0.0), host(now=0.0), host(now=0.0), host(now=0.0), host(now=0.0), host(now=0.0)]
        t = [0.0]
        g = hc.host_gate(self.policy, probe_fn=lambda: seq.pop(0) if seq else host(), sleep=lambda s: t.__setitem__(0, t[0] + s),
                         clock=lambda: t[0])
        self.assertEqual(g['status'], hc.VERIFIED, g['reason'])
        self.assertIn('balloon', ' '.join(g['samples'][0]['reasons']))
        t[0] = 0.0
        g = hc.host_gate(self.policy, probe_fn=lambda: host(now=1.0), sleep=lambda s: t.__setitem__(0, t[0] + s), clock=lambda: t[0])
        self.assertEqual(g['status'], hc.REFUSED)
        self.assertLessEqual(g['waited_s'], 1800 + 30)

    def unreported_policy(self, setting):
        p = json.loads(json.dumps(self.policy))
        p['limits']['host_gate']['balloon_unreported'] = {'value': setting, 'provenance': 'DECLARED', 'source': 'test'}
        return p

    def test_the_balloon_is_measured_at_admission_and_recorded_either_way(self):
        """No acknowledgement: a balloon that is not inflated now takes nothing and is admitted on the normal budget; an
        inflated one is refused with its measured size; a size the host cannot report is the policy file's decision
        (default refuse). Every admission record carries the balloon state."""
        for calibrated in (False, True):
            with self.subTest(calibrated=calibrated):
                if calibrated:
                    self.calibrate(LIVE[:6] + [26.9] * 14)   # no excursion on record
                kw = {'requested_memory_mib': 4096, 'requested_cpu_milli': 2000}
                ok = hc.admit(15, self.policy, self.store, host=host(60.0, now=0.0), **kw)
                self.assertEqual(ok['status'], hc.VERIFIED, ok['reason'])
                self.assertEqual({k: ok['balloon'][k] for k in ('present', 'reported', 'size_gib', 'inflated', 'decision', 'unreported_setting')},
                                 {'present': True, 'reported': True, 'size_gib': 0.0, 'inflated': False, 'decision': 'ADMIT',
                                  'unreported_setting': None})
                bad = hc.admit(15, self.policy, self.store, host=host(60.0, now=2.5), **kw)
                self.assertEqual(bad['status'], hc.REFUSED)
                self.assertIn('2.50 GiB', bad['reason'])
                self.assertEqual((bad['balloon']['inflated'], bad['balloon']['decision']), (True, 'REFUSE'))
                silent = dict(host(60.0), balloon_now_gib=None)
                no = hc.admit(15, self.policy, self.store, host=silent, **kw)
                self.assertEqual(no['status'], hc.REFUSED, 'default: an unreported balloon is refused')
                self.assertEqual((no['balloon']['reported'], no['balloon']['unreported_setting'], no['balloon']['decision']),
                                 (False, 'refuse', 'REFUSE'))
                self.assertIn('balloon_unreported', no['reason'])
                yes = hc.admit(15, self.unreported_policy('admit'), self.store, host=silent, **kw)
                self.assertEqual(yes['status'], hc.VERIFIED, yes['reason'])
                self.assertEqual((yes['balloon']['unreported_setting'], yes['balloon']['decision']), ('admit', 'ADMIT'))
                self.assertEqual(hc.admit(15, self.unreported_policy('refuse'), self.store, host=silent, **kw)['status'], hc.REFUSED)
                none = hc.admit(15, self.policy, self.store, host=host(60.0, balloon=False), **kw)
                self.assertEqual((none['status'], none['balloon']['present'], none['balloon']['decision']), (hc.VERIFIED, False, 'ADMIT'))
        self.assertNotIn('accept_balloon_risk', hc.admit.__code__.co_varnames)

    def test_the_probe_reports_an_unreported_balloon_size_as_unknown(self):
        mem = lambda: {'MemTotal': 32 * hc.GIB, 'MemAvailable': 30 * hc.GIB}   # noqa: E731
        h = hc.probe(meminfo=mem, vmstat=lambda: {'nr_free_pages': 1}, device=lambda: (True, True))
        self.assertIsNone(h['balloon_now_gib'])
        self.assertEqual(hc.probe(meminfo=mem, vmstat=lambda: {'nr_balloon_pages': 0}, device=lambda: (True, True))['balloon_now_gib'], 0.0)
        t = [0.0]
        g = hc.host_gate(self.policy, probe_fn=lambda: dict(host(), balloon_now_gib=None), sleep=lambda s: t.__setitem__(0, t[0] + s),
                         clock=lambda: t[0])
        self.assertEqual(g['status'], hc.REFUSED, 'the host gate applies the same policy setting, without waiting for it')
        self.assertEqual(g['waited_s'], 0.0)
        g = hc.host_gate(self.unreported_policy('admit'), probe_fn=lambda: dict(host(), balloon_now_gib=None),
                         sleep=lambda s: t.__setitem__(0, t[0] + s), clock=lambda: t[0])
        self.assertEqual(g['status'], hc.VERIFIED, g['reason'])

    def test_preflight_capacity_check_uses_the_world_service_count(self):
        self.calibrate()
        rc = {'min_running_containers': 24}
        self.assertEqual(pf.check_host_capacity(rc, self.policy, self.store, host=host(29.0))['status'], pf.REFUSED)
        self.assertEqual(pf.check_host_capacity({'min_running_containers': 17}, self.policy, self.store, host=host(60.0))['status'], pf.VERIFIED)
        self.assertEqual(pf.check_host_capacity({'min_running_containers': 17}, self.policy, self.store, host=host(60.0, now=0.5))['status'],
                         pf.REFUSED, 'an inflated balloon is refused at admission')
        chk = pf.check_host_capacity({'min_running_containers': 17}, self.policy, self.store, host=host(60.0, now=0.5))
        self.assertEqual((chk['evidence']['balloon']['inflated'], chk['evidence']['balloon']['decision']), (True, 'REFUSE'))
        self.assertIn('0.50 GiB', chk['detail'])

    def test_a_reported_inflated_balloon_is_refused_without_a_detected_device(self):
        """A balloon driver that is not virtio, or not bound, still reports nr_balloon_pages: a reported size above the
        threshold is refused whether or not a device was detected, at admission and at the execution preflight."""
        kw = {'requested_memory_mib': 4096, 'requested_cpu_milli': 2000}
        unseen = host(60.0, balloon=False, now=2.0)
        a = hc.admit(15, self.policy, self.store, host=unseen, **kw)
        self.assertEqual(a['status'], hc.REFUSED, a['reason'])
        self.assertEqual((a['balloon']['present'], a['balloon']['inflated'], a['balloon']['decision']), (False, True, 'REFUSE'))
        self.assertIn('2.00 GiB', a['reason'])
        chk = pf.check_host_capacity({'min_running_containers': 17}, self.policy, self.store, host=unseen)
        self.assertEqual(chk['status'], pf.REFUSED, chk['detail'])
        self.assertEqual(chk['evidence']['balloon']['decision'], 'REFUSE')
        small = hc.admit(15, self.policy, self.store, host=host(60.0, balloon=False, now=0.0), **kw)
        self.assertEqual((small['status'], small['balloon']['decision']), (hc.VERIFIED, 'ADMIT'), small['reason'])


def fact(svc, fam='POD_CRASH_RESTART', slot='', expected_rps=0.4, timeout=1000, worst=20.0):
    return {'fault_family': fam, 'service': svc, 'slot': slot, 'expected_rps': expected_rps, 'min_caller_timeout_ms': timeout,
            'worst_call_latency_ms': worst}


def world(seed, services=15, rps=400, facts=(), eligible='ELIGIBLE', static_err=None, episode_milli=1000, http_per_request=30.5,
          queues=None, slot_queues=None, provider=None):
    """provider: the world's async provider (composition.async_provider; absent: legacy Redis Streams, '')."""
    r = {'seed': seed, 'world_bundle_sha256': '%064x' % seed, 'composition': {'services': services},
         'load_profile': {'eligibility': eligible, 'target_milli_rps': rps}, 'target_facts': list(facts),
         'episode_traffic': {'planned_rps': 10, 'effective_milli_rps': episode_milli, 'limiting_cause': 'async_queue'},
         # COMPOUND-LP: factory-plan reports the world's own load-profile plan a compound runs (a steady plan: its rate)
         'load_profile_traffic': {'mechanism': 'load_profile', 'kind': 'LOW', 'base_milli_rps': rps, 'peak_milli_rps': 0,
                                  'effective_milli_rps': rps},
         'amplification': {'http_per_request': http_per_request, 'queues': queues or {}, 'slot_queues': slot_queues or {}}}
    if static_err:
        r['static_admission_error'] = static_err
    if provider is not None:
        r['composition']['async_provider'] = provider
    return r


class Planner(Base):
    def test_a_pinned_world_is_judged_by_the_whole_rule_and_never_replaced(self):
        """`odys run S --world CAMPAIGN_ID:KEY` (owner demonstration worlds): the seed is the stream's own derivation, the
        world is judged under the whole rule, the stream is neither read nor advanced, and a refusal takes no other world."""
        self.calibrate()
        pin = pl.parse_pin('odys-factory/41fff1b3/F09:f09.10')
        seed = pl.cm.entry_seed('odys-factory/41fff1b3/F09', 'f09.10')
        self.assertEqual(seed, 635065151719899861)
        good = {seed: world(seed, services=20, rps=340, facts=[fact('svc-001', 'MINIO_SLOW', 'o0', expected_rps=0.85)])}
        asked = []

        def gen(recs):
            return lambda exe, block, seeds, wd: (asked.append(list(seeds)), {s: recs[s] for s in seeds if s in recs})[1]
        s3 = pl.cm.entry_seed('odys-factory/41fff1b3/F03', 'f03.10')
        sel = pl.select('F03', 'exe', {'load_profile': 'HEALTHY_LOW'}, self.policy, self.store, 'uid-1', self.root, host=host(60.0),
                        planner_fn=gen({s3: world(s3, services=20, rps=500, facts=[fact('svc-001', 'SERVICE_ERROR', expected_rps=0.5)])}),
                        pin=pl.parse_pin('odys-factory/41fff1b3/F03:f03.10'), reserve=self.root)
        self.assertEqual((sel['campaign_id'], sel['key'], sel['pinned']['by'], sel['stream']['persisted']),
                         ('odys-factory/41fff1b3/F03', 'f03.10', 'odys run --world', False))
        self.assertEqual(sel['seed'], pl.cm.entry_seed('odys-factory/41fff1b3/F03', 'f03.10'))
        self.assertFalse(pl.release_seed(self.store, sel, 'x'), 'no stream reservation to release')
        with self.assertRaisesRegex(pl.PlannerRefused, 'is not a F03 world'):
            pl.select('F03', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0), planner_fn=gen(good), pin=pin)
        with self.assertRaisesRegex(pl.PlannerRefused, 'pins the world of a single-fault scenario; DC-2v2 is a compound'):
            pl.select('DC-2v2', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0), planner_fn=gen(good), pin=pin)
        thin = {seed: world(seed, services=20, rps=400, eligible='INSUFFICIENT_EVIDENCE', facts=[fact('svc-001', 'SERVICE_ERROR')])}
        asked.clear()
        with self.assertRaisesRegex(pl.PlannerRefused, 'is refused by the rule, and no other world is taken'):
            pl.select('F03', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0), planner_fn=gen(
                {pl.cm.entry_seed('odys-factory/41fff1b3/F03', 'f03.11'): thin[seed]}), pin=pl.parse_pin('odys-factory/41fff1b3/F03:f03.11'))
        self.assertEqual(len(asked), 1, 'one world generated: no fallback search')
        pl.consume_seed(self.store, pl.cm.entry_seed('odys-factory/41fff1b3/F03', 'f03.12'), 'ep-1', 'runner started')
        with self.assertRaisesRegex(pl.PlannerRefused, 'was already consumed; a seed is never reused'):
            pl.select('F03', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0), planner_fn=gen(good),
                      pin=pl.parse_pin('odys-factory/41fff1b3/F03:f03.12'))
        for bad in ('f09.10', 'odys-factory/41fff1b3/F09', 'odys-factory/XYZ/F09:f09.10', 'odys-factory/41fff1b3/F09:f09.0'):
            with self.subTest(bad), self.assertRaisesRegex(pl.PlannerRefused, 'is not CAMPAIGN_ID:KEY'):
                pl.parse_pin(bad)

    def test_candidates_are_deterministic_and_skip_consumed_seeds(self):
        cid, a = pl.candidate_seeds('uid-1', 'F01', set(), n=4)
        self.assertEqual(pl.candidate_seeds('uid-1', 'F01', set(), n=4), (cid, a))
        self.assertEqual(cid, 'odys-factory/uid-1/F01')
        self.assertEqual([k for k, _ in a], ['f01.1', 'f01.2', 'f01.3', 'f01.4'])
        pl.consume_seed(self.store, a[0][1], 'ep-1', 'runner started')
        _, b = pl.candidate_seeds('uid-1', 'F01', pl.consumed_seeds(self.store), n=4)
        self.assertNotIn(a[0][1], [s for _, s in b], 'a consumed seed is never offered again')

    def test_seeds_of_started_runs_are_consumed_even_without_a_ledger_entry(self):
        """The five manual F01 attempts (seed 4842510065820908390) predate the seed ledger; their runner GO is the record."""
        def run_dir(rel, seed, go=True):
            rd = os.path.join(self.store, rel)
            os.makedirs(os.path.join(rd, 'inputs'))
            common.write_once(os.path.join(rd, 'inputs', 'targets.json'), {'episode': {'world': {'seed': seed}}})
            if go:
                common.write_once(os.path.join(rd, 'OPERATOR-GO.json'), {})
        run_dir('runs/ep-manual', 4842510065820908390)
        run_dir('runs/ep-planonly', 111, go=False)
        run_dir('factory/20261111T000000Z/campaign/episodes/f01/a1/run', 222)
        pl.consume_seed(self.store, 333, 'ep-ledger', 'runner started')
        self.assertEqual(pl.consumed_seeds(self.store), {4842510065820908390, 222, 333}, 'a plan-only run consumes nothing')
        os.makedirs(os.path.join(self.store, 'runs', 'ep-broken'))
        common.write_once(os.path.join(self.store, 'runs', 'ep-broken', 'OPERATOR-GO.json'), {})
        with self.assertRaisesRegex(pl.PlannerRefused, 'no readable world seed'):
            pl.consumed_seeds(self.store)

    def test_rule_explains_each_rejection_and_picks_the_first_eligible(self):
        self.calibrate()
        _, cands = pl.candidate_seeds('uid-1', 'F01', set(), n=6)
        s = [x for _, x in cands]
        recs = {s[0]: world(s[0], eligible='INELIGIBLE'), s[1]: world(s[1], static_err='MinIO selectors both set'),
                s[2]: world(s[2], facts=[fact('svc-001', 'SERVICE_ERROR')]), s[3]: world(s[3], rps=2868, facts=[fact('svc-001')]),
                s[4]: world(s[4], services=22, facts=[fact('svc-001')]), s[5]: world(s[5], services=14, facts=[fact('svc-003'), fact('svc-004')])}
        sel = pl.select('F01', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(29.0),
                        planner_fn=lambda *a: recs, n=6)
        self.assertEqual(sel['seed'], s[5])
        self.assertEqual(sel['choice']['fact']['service'], 'svc-003', 'first fact in service order')
        why = [r['why'] for r in sel['rejected']]
        for w, rx in zip(why, ('load profile is not eligible', 'executor would refuse to deploy', 'no pod crash restart target',
                               'too close to the 3.0 rps guard ceiling', 'does not fit this host')):
            self.assertIn(rx, w)

    def test_a_fault_target_below_the_floor_is_lifted_to_it(self):
        """f03.297 (ep-ba7d66ecf2a323ebccc3): svc-000 carried 0.30 rps, 4.5 requests per 15 s evaluator bucket, and its
        credited-recovery window measured 7 of 12 buckets. A target below MIN_TARGET_RPS (5 per 15 s) is not refused: the
        world is regenerated at the next load-profile tier (every path x2 / x3) and judged again under every rule."""
        from factory import baseline_observer as bo
        self.assertGreaterEqual(pl.MIN_TARGET_RPS, bo.MIN_REQ / bo.BUCKET_S)
        self.assertEqual(pl.LOAD_PROFILE_TIERS, ('HEALTHY_LOW', 'HEALTHY_NORMAL', 'HEALTHY_HIGH'))
        self.calibrate()
        permille = {'HEALTHY_LOW': 250, 'HEALTHY_NORMAL': 500, 'HEALTHY_HIGH': 750}

        def tiered(seed, base_milli, http_per_request=30.5):
            """factory-plan at the block's tier: the load profile and every path rate scale with the tier's per-mille."""
            def gen(exe, block, seeds, wd):
                k = permille[block.get('load_profile', 'HEALTHY_LOW')] / 250.0
                return {seed: world(seed, services=20, rps=round(base_milli * k), http_per_request=http_per_request,
                                    facts=[fact('svc-000', 'SERVICE_ERROR', expected_rps=base_milli * k / 1000.0)])}
            return gen
        low = tiered(8181500185381580186, 160)({}, {'load_profile': 'HEALTHY_LOW'}, [], '')[8181500185381580186]
        ok, why, _ = pl.judge_candidate('F03', low, self.policy, self.store, host(60.0))
        self.assertFalse(ok)
        self.assertIn('svc-000: carries 0.160 rps at the executed rate, below the target floor', why)
        # lifted: LOW 0.16 -> NORMAL 0.32 (still below) -> HIGH 0.48 rps, inside every ceiling and the host
        gen = tiered(8181500185381580186, 160)
        ok, why, choice, rec = pl.floor_lift(
            lambda rc, blk: pl.judge_candidate('F03', rc, self.policy, self.store, host(60.0)) + (rc,),
            low, 8181500185381580186, {'load_profile': 'HEALTHY_LOW'},
            lambda blk, sd: gen('exe', blk, [sd], '')[sd])
        self.assertTrue(ok, why)
        self.assertEqual(choice['load_profile'], 'HEALTHY_HIGH')
        self.assertGreaterEqual(choice['fact']['expected_rps'] * choice['front_door_rps'] / (rec['load_profile']['target_milli_rps'] / 1000.0),
                                pl.MIN_TARGET_RPS)
        self.assertIn('lifted HEALTHY_LOW -> HEALTHY_HIGH', why)
        # through select: the selection carries the tier, and the inputs generate the lifted world
        sel = pl.select('F03', 'exe', {'load_profile': 'HEALTHY_LOW', 'regime': 'small_sparse'}, self.policy, self.store,
                        'uid-1', self.root, host=host(60.0), n=1,
                        planner_fn=lambda exe, blk, seeds, wd: {s: tiered(s, 200)(exe, blk, [s], wd)[s] for s in seeds})
        self.assertEqual(sel['choice']['load_profile'], 'HEALTHY_NORMAL', '0.20 -> 0.40 rps at the first tier')
        self.assertEqual(sel['choice']['front_door_rps'], 0.4)
        # a target at the floor is not lifted
        ok, why, choice = pl.judge_candidate('F03', world(5, services=20, rps=440, facts=[fact('svc-000', 'SERVICE_ERROR', expected_rps=0.44)]),
                                             self.policy, self.store, host(60.0))
        self.assertTrue(ok, why)
        self.assertNotIn('load_profile', choice)

    def test_a_lift_that_would_breach_a_guard_ceiling_is_refused(self):
        self.calibrate()
        permille = {'HEALTHY_LOW': 250, 'HEALTHY_NORMAL': 500, 'HEALTHY_HIGH': 750}

        def gen(blk, sd):
            k = permille[blk.get('load_profile', 'HEALTHY_LOW')] / 250.0
            # amplification 75: 0.30 rps is inside the 2/3 cumulative screen (31 500 of 80 000), 0.60 rps is not (63 000 x
            # 1.6 peak = 72 rps internal is fine, but 0.60 x 75 x 1400 = 63 000 cumulative and 228 060 spans > 213 333)
            return world(sd, services=20, rps=round(300 * k), http_per_request=75.0,
                         facts=[fact('svc-000', 'SERVICE_ERROR', expected_rps=0.15 * k)])
        low = gen({'load_profile': 'HEALTHY_LOW'}, 7)
        ok, why, choice, _ = pl.floor_lift(
            lambda rc, blk: pl.judge_candidate('F03', rc, self.policy, self.store, host(60.0)) + (rc,),
            low, 7, {'load_profile': 'HEALTHY_LOW'}, gen)
        self.assertFalse(ok)
        self.assertIsNone(choice)
        self.assertIn('a target is below the target floor at HEALTHY_LOW and the lifted plan is refused', why)
        self.assertIn('HEALTHY_NORMAL: its projected trace volume', why)
        self.assertIn('exceeds 67% of the guard ceiling 320000', why)

    def test_front_door_is_the_executed_episode_rate(self):
        """The rate the executor drives. A bare single fault (E2 v0) runs as the FactoryFaultVersion backstop overlay of its
        world's own load-profile plan (arena-gate factoryBackstopScenario, since 2026-12-07): f03.297
        (ep-ba7d66ecf2a323ebccc3) recorded EpisodePlannedMilliRPS = EffectiveMilliRPS = 306, the load profile, and its guard
        saw at most 0.36 rps. Before that overlay (ep-<withheld>) f01.1's load profile was 1.026 rps but the executor drove
        E2's 10 rps plan clamped to the 4 rps safe peak (guard abort at 4.08 rps): the steady rule, which F02 (E2/v1) keeps."""
        self.calibrate()
        f011 = world(8112980168676394069, services=20, rps=1026, facts=[fact('svc-001')], episode_milli=4000)
        self.assertEqual((pl.drives_load_profile('F01'), pl.drives_load_profile('F03'), pl.drives_load_profile('F02')),
                         (True, True, False))
        self.assertEqual(pl.front_door_rps(f011)[0], 4.0, 'the steady rule: max(load profile, plan clamped to the safe peak)')
        ok, why, choice = pl.judge_candidate('F01', f011, self.policy, self.store, host(60.0))
        self.assertTrue(ok, why)
        self.assertEqual(choice['front_door_rps'], 1.026, 'the bare E2 drives its load-profile plan')
        hot = world(8112980168676394069, services=20, rps=2100, facts=[fact('svc-001')], episode_milli=1000)
        ok, why, _ = pl.judge_candidate('F01', hot, self.policy, self.store, host(60.0))
        self.assertFalse(ok)
        self.assertIn('front door would carry 2.10 rps', why)
        self.assertIn('E2 backstop overlay', why)
        ep5 = world(4842510065820908390, services=20, rps=368, facts=[fact('svc-001')], episode_milli=1000)
        for lt in ({}, {'error': 'episode world load profile has no traffic plan'}):
            with self.subTest(lt):
                r = dict(ep5, load_profile_traffic=lt)
                ok, why, _ = pl.judge_candidate('F01', r, self.policy, self.store, host(60.0))
                self.assertFalse(ok, 'without the executed rate the world is refused (fails closed)')
                self.assertIn('executed front-door rate is unknown', why)

    def test_selection_keeps_a_margin_for_the_preflight_recheck(self):
        self.calibrate()
        h = host(29.0)
        n = hc.max_services(self.policy, self.store, host=h)
        self.assertEqual(hc.admit(n, self.policy, self.store, host=h)['status'], hc.VERIFIED, 'fits the host right now')
        _, cands = pl.candidate_seeds('uid-1', 'F01', set(), n=1)
        recs = {cands[0][1]: world(cands[0][1], services=n, facts=[fact('svc-001')])}
        ok, why, _ = pl.judge_candidate('F01', recs[cands[0][1]], self.policy, self.store, h)
        self.assertFalse(ok, 'a world that only fits without the selection margin is not selected')
        self.assertIn('does not fit this host', why)

    def test_no_eligible_world_refuses_with_the_host_limit(self):
        self.calibrate()
        with self.assertRaisesRegex(pl.PlannerRefused, 'admits at most'):
            pl.select('F01', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(29.0),
                      planner_fn=lambda e, b, seeds, w: {x: world(x, services=40, facts=[fact('svc-001')]) for x in seeds}, n=3)

    def test_only_a_scenario_rule_or_an_unknown_name_refuses(self):
        for f, rx in (('F06', 'DEF-010'), ('F99', 'unknown')):
            with self.subTest(f), self.assertRaisesRegex(pl.PlannerRefused, rx):
                pl.select(f, 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(), planner_fn=lambda *a: {})

    def test_inputs_bind_the_selected_world_and_slot_targets(self):
        self.calibrate()
        sel = {'family': 'F05', 'campaign_id': 'odys-factory/uid-1/F05', 'key': 'f05.1', 'seed': 77, 'service_count': 12,
               'world_bundle_sha256': 'a' * 64, 'choice': {'fact': fact('svc-006', 'REDIS_SLOW', 'd0'), 'actuator': 'F-REDIS-LATENCY',
                                                         'provider_kind': 'redis', 'params': {'latency_ms': 400}}}
        out = pl.write_inputs(sel, {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in'))
        t = common.read_json(out['targets'])
        self.assertEqual(t['targets']['target/svc-006'], {'container': 'arena-node', 'deployment': 'svc-006', 'kind': 'redis',
                                                          'scope': 'episode', 'slot': 'd0'})
        self.assertEqual(t['episode']['world']['seed'], 77)
        self.assertEqual(out['min_running_containers'], 14)
        self.assertEqual(common.read_json(out['spec'])['steps'][0]['params'], {'latency_ms': 400})
        self.assertEqual(t['episode']['world'].get('load_profile'), None, 'the block\'s tier, untouched without a lift')
        lifted = dict(sel, choice=dict(sel['choice'], load_profile='HEALTHY_NORMAL'))
        out = pl.write_inputs(lifted, {'regime': 'small_sparse', 'seed': 0, 'load_profile': 'HEALTHY_LOW'}, self.e,
                              os.path.join(self.root, 'in-lifted'))
        self.assertEqual(common.read_json(out['targets'])['episode']['world']['load_profile'], 'HEALTHY_NORMAL',
                         'the floor lift\'s tier is the generation input the executor regenerates the world from')


class RuntimeControlAndAdmissionPreview(Base):
    def sel(self, family, act, kind, params, svc='svc-000'):
        return {'family': family, 'campaign_id': 'odys-factory/uid-1/%s' % family, 'key': family.lower() + '.5', 'seed': 77,
                'service_count': 19, 'world_bundle_sha256': 'a' * 64,
                'choice': {'fact': fact(svc, 'SERVICE_ERROR'), 'actuator': act, 'provider_kind': kind, 'params': params}}

    def test_generated_specs_declare_runtime_control_for_families_that_need_it(self):
        """f03.5 plan 92ff5818 (2026-11-11): admission refused F03 as CAPABILITY_MISSING a.runtime_control because the
        generated step target never declared it; F01 (no runtime control needed) was unaffected."""
        from factory import admission
        for family, act, kind, params, need in (('F03', 'F-ERROR-RATE', 'workload_control', {'error_ppm': 500000}, True),
                                                ('F01', 'F-POD-CRASH', 'kubernetes', {'pod_count': 1}, False)):
            with self.subTest(family):
                out = pl.write_inputs(self.sel(family, act, kind, params), {'regime': 'small_sparse', 'seed': 0}, self.e,
                                      os.path.join(self.root, 'in-' + family))
                step = common.read_json(out['spec'])['steps'][0]
                self.assertEqual(step['target'].get('runtime_control'), True if need else None)
                causes = admission.check_family(step, self.e, admission.telemetry_capabilities(self.e))
                self.assertFalse([c for c in causes if c['check'].endswith('.runtime_control')], causes)

    def test_admission_preview_refuses_any_blocking_cause(self):
        lab = {'policy': self.policy, 'store': self.store, 'release': {}}
        rc = {'class': 'CAPABILITY_MISSING', 'check': 'a.runtime_control', 'detail': 'the target does not run it'}

        def fake(causes, ea='ADMISSIBLE'):
            return lambda *a, **k: {'mode_decision': {'execution_admission': ea, 'blocking_causes': causes, 'scientific_findings': [{}]}}
        self.assertEqual(fc.admission_preview(lab, self.e, {}, 'p', admit=fake([]))['status'], pf.VERIFIED)
        r = fc.admission_preview(lab, self.e, {}, 'p', admit=fake([rc], 'CAPABILITY_MISSING'))
        self.assertEqual(r['status'], pf.REFUSED)
        self.assertIn('a.runtime_control', r['detail'])
        self.assertEqual(fc.admission_preview(lab, self.e, {}, 'p', admit=fake([], 'INADMISSIBLE'))['status'], pf.REFUSED)

        def boom(*a, **k):
            raise RuntimeError('verify_boundary failed')
        self.assertEqual(fc.admission_preview(lab, self.e, {}, 'p', admit=boom)['status'], pf.REFUSED, 'fails closed')
        seen = {}

        def spy(*a, **k):
            seen.update(k)
            return fake([])()
        fc.admission_preview(lab, self.e, {}, 'p', admit=spy)
        self.assertNotIn('authorization', seen, 'admission takes no authorization record')


class SevenFamilyRules(Base):
    def setUp(self):
        super().setUp()
        self.calibrate()

    def judge(self, family, rec):
        return pl.judge_candidate(family, rec, self.policy, self.store, host(60.0))

    def test_every_family_is_offered_without_an_opt_in_and_f06_needs_its_image(self):
        for f in ('F01', 'F02', 'F03', 'F04', 'F05', 'F07', 'F08', 'F09'):
            self.assertIsNone(pl.offer_problem(f, store_root=self.store), f)
        self.assertIn('no verified bad-deploy image on this cluster', pl.offer_problem('F06', store_root=self.store))
        self.assertNotIn('provider_opt_in', pl.offer_problem.__code__.co_varnames)

    def test_latency_families_keep_below_every_caller_timeout(self):
        bad = world(1, facts=[fact('svc-003', 'REDIS_SLOW', 'd0', expected_rps=0.5, worst=650.0)])
        ok, why, _ = self.judge('F05', bad)
        self.assertFalse(ok)
        self.assertIn("400 ms + worst healthy call 650 ms is not below its callers' 1000 ms timeout", why)
        good = world(2, facts=[fact('svc-003', 'REDIS_SLOW', 'd0', expected_rps=0.5, worst=650.0),
                               fact('svc-004', 'REDIS_SLOW', 'd1', expected_rps=0.5, worst=120.0)])
        ok, why, ch = self.judge('F05', good)
        self.assertTrue(ok, why)
        self.assertEqual((ch['fact']['service'], ch['fact']['slot']), ('svc-004', 'd1'), 'the first fact that passes')
        ok, why, _ = self.judge('F09', world(3, facts=[fact('svc-005', 'MINIO_LATENCY', 'd0', expected_rps=0.5, worst=710.0)]))
        self.assertFalse(ok)
        self.assertIn('300 ms + worst healthy call 710 ms', why)

    def test_queue_consumers_bound_backlog_and_drain(self):
        # the fault is held to its 600 s backstop (planner.FAULT_WINDOW_S): a stopped consumer's backlog is lambda x 600 s
        q = {'queue-001': {'records_per_request': 0.5, 'consumer': 'svc-003', 'service_ms': 100.0}}   # 300 <= 333
        sq = {'svc-003': {'q0': 'queue-001'}}
        ok, why, ch = self.judge('F07', world(4, rps=1000, facts=[fact('svc-003', 'KAFKA_CONSUMER_SLOWDOWN', 'q0')], queues=q, slot_queues=sq))
        self.assertTrue(ok, why)
        self.assertEqual(ch['topic'], 'queue-001')
        big = {'queue-001': {'records_per_request': 2.0, 'consumer': 'svc-003', 'service_ms': 100.0}}   # 1200 > 333
        ok, why, _ = self.judge('F07', world(5, rps=1000, facts=[fact('svc-003', 'KAFKA_CONSUMER_SLOWDOWN', 'q0')], queues=big, slot_queues=sq))
        self.assertFalse(ok)
        self.assertIn('could hold 1200 records if consumption stopped (limit 333 of the 500 guard ceiling)', why)
        one = {'queue-001': {'records_per_request': 1.0, 'consumer': 'svc-003', 'service_ms': 100.0}}   # 600 > 333 (240 s: 240)
        ok, why, _ = self.judge('F07', world(9, rps=1000, facts=[fact('svc-003', 'KAFKA_CONSUMER_SLOWDOWN', 'q0')], queues=one, slot_queues=sq))
        self.assertFalse(ok, 'admitted under the 12 min timing (240 s fault), refused now the fault is held to 600 s')
        self.assertIn('could hold 600 records', why)
        slow = {'queue-001': {'records_per_request': 0.5, 'consumer': 'svc-003', 'service_ms': 800.0}}  # 300 at 0.75/s spare
        ok, why, _ = self.judge('F08', world(6, rps=1000, facts=[fact('svc-003', 'RABBIT_CONSUMER_SLOWDOWN', 'q0')], queues=slow, slot_queues=sq))
        self.assertFalse(ok)
        self.assertIn('would not drain within the 180 s recovery grace', why)
        thin = {'queue-001': {'records_per_request': 0.05, 'consumer': 'svc-003', 'service_ms': 100.0}}  # 12 messages
        ok, why, _ = self.judge('F08', world(7, rps=1000, facts=[fact('svc-003', 'RABBIT_CONSUMER_SLOWDOWN', 'q0')], queues=thin, slot_queues=sq,
                                     provider='rabbitmq'))
        self.assertFalse(ok)
        self.assertIn('only 12 messages on queue-001', why)
        # a latency target that also consumes a queue is held to the same bound
        ok, why, _ = self.judge('F05', world(8, rps=1000, facts=[fact('svc-003', 'REDIS_SLOW', 'd0', expected_rps=0.5)], queues=big, slot_queues=sq))
        self.assertFalse(ok)
        self.assertIn('could hold 1200 records', why)

    def test_trace_telemetry_needs_explicit_world_evidence(self):
        """A pre-world cluster has no trace backend (the trace sink lives in every episode world): F05/F09 need explicit
        evidence; an empty or source-less declaration never counts."""
        from factory import admission
        env = dict(self.e, observability=dict(self.e.get('observability') or {}, traces=False, in_cluster_hints=[]))
        tel = admission.telemetry_capabilities(env)
        base = {'step_id': 'a', 'family': 'F05', 'target': {'selector': {'name': 'svc-003'}, 'runtime_control': True,
                                                            'technology_evidence': {'technology': 'cache.redis', 'source': 'x'}}}
        for ev, refused in ((None, True), ({}, True), ({'traces': {}}, True), ({'traces': {'source': ''}}, True),
                            ({'metrics': {'source': 'x'}}, True), ({'traces': {'source': 'arena episode world trace sink'}}, False)):
            with self.subTest(ev):
                st = json.loads(json.dumps(base))
                if ev is not None:
                    st['target']['telemetry_evidence'] = ev
                tc = [c for c in admission.check_family(st, env, tel) if c['check'].endswith('.telemetry')]
                self.assertEqual(bool(tc), refused, tc)

    def test_only_the_cumulative_screens_follow_the_17_min_timing(self):
        # INTERFACES-2: 1020 s window, 600 s backstop. Cumulative volume follows each scenario's timeline (window + grace +
        # recovery observation) over the calibrated 1100 s / 960 s; the fault-window backlog follows the backstop; the rate
        # screens, the effect floor window and every guard ceiling stay as they were.
        self.assertEqual((pl.E2_BACKSTOP_S, pl.FAULT_WINDOW_S, pl.EFFECT_WINDOW_S), (600, 600, 240))
        self.assertEqual(pl.EPISODE_TIMELINE_S, {'E2': 1260, 'E3': 1260, 'E3/v10': 1260, 'E4': 1380, 'E4/v11': 1380})
        self.assertEqual((pl.EPISODE_HTTP_SECONDS, pl.episode_http_seconds('E4/v11'), pl.episode_http_seconds('E9')), (1400.0, 1520.0, 1520.0))
        self.assertEqual((pl.TRAFFIC_SHARE, pl.UNVERIFIED_TRAFFIC_SHARE, pl.INGRESS_SHARE, pl.INTERNAL_PEAK_FACTOR, pl.SPANS_PER_HTTP),
                         (2.0 / 3.0, 0.5, 2.0 / 3.0, 1.6, 3.62))
        self.assertEqual(pl.safety_policy.ceilings(self.policy),
                         {'ingress': 3.0, 'internal': 300.0, 'retry': 30.0, 'cumulative': 120000.0, 'trace': 320000.0, 'queue': 500.0})
        rec = world(15, facts=[fact('svc-001')], http_per_request=40.0)
        e2, e4 = pl.traffic_projection(rec, 1.0), pl.traffic_projection(rec, 1.0, 'E4/v11')
        self.assertEqual(e2['internal_peak_rps'], e4['internal_peak_rps'], 'a rate does not grow with the window')
        self.assertEqual((e2['cumulative_http'], e4['cumulative_http']), (56000, 60800))

    def test_world_traffic_volume_stays_inside_the_guard_ceilings(self):
        # the 17 min timing: 1400 s of executed traffic per E2 episode (planner.EPISODE_HTTP_SECONDS); ceilings unchanged
        ok, why, _ = self.judge('F01', world(9, rps=1000, facts=[fact('svc-001')], http_per_request=110.0))   # 154 000 cumulative
        self.assertFalse(ok)
        self.assertIn('cumulative HTTP 154000 requests exceeds 67% of the guard ceiling 120000', why)
        ok, why, _ = self.judge('F01', world(10, rps=1000, facts=[fact('svc-001')], http_per_request=50.0))   # 70 000 x 3.62 > 213 333
        self.assertFalse(ok)
        self.assertIn('trace volume', why)
        # ep-<withheld> (amplification 50.2), admitted under the 12 min timing (199 896 spans), no longer fits the 2/3 trace
        # screen: 254 414 spans > 213 333 (the 320 000 ceiling is not raised)
        ok, why, _ = self.judge('F01', world(11, rps=1000, facts=[fact('svc-001')], http_per_request=50.2))
        self.assertFalse(ok)
        self.assertIn('trace volume 254414 spans exceeds 67% of the guard ceiling 320000', why)
        ok, why, ch = self.judge('F01', world(14, rps=1000, facts=[fact('svc-001')], http_per_request=40.0))
        self.assertTrue(ok, why)
        self.assertEqual(ch['traffic'], {'internal_peak_rps': 64.0, 'cumulative_http': 56000, 'trace_spans': 202720})
        rec = world(12, rps=1000, facts=[fact('svc-001')])
        del rec['amplification']
        self.assertIn('request amplification is unknown', self.judge('F01', rec)[1], 'fails closed')
        self.assertIn('only 0 requests', self.judge('F03', world(13, rps=1000, facts=[fact('svc-009', 'SERVICE_ERROR', expected_rps=0.0)]))[1])

    def test_provider_inputs_bind_topic_slot_technology_and_runtime_control(self):
        from factory import admission, factory_episode as fe
        cases = (('F07', 'KAFKA_CONSUMER_SLOWDOWN', 'F-KAFKA-CONSUMER-SLOWDOWN', 'kafka', {'partition': -1}, 'q0', 'queue-002'),
                 ('F08', 'RABBIT_CONSUMER_SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN', 'rabbitmq', {'delay_ms': 1000}, 'q0', None),
                 ('F09', 'MINIO_LATENCY', 'F-MINIO-LATENCY', 'minio', {'latency_ms': 300}, 'd1', None),
                 ('F05', 'REDIS_SLOW', 'F-REDIS-LATENCY', 'redis', {'latency_ms': 400}, 'd0', None))
        for family, ff, act, kind, params, slot, topic in cases:
            with self.subTest(family):
                sel = {'family': family, 'campaign_id': 'odys-factory/uid-1/' + family, 'key': family.lower() + '.1', 'seed': 5,
                       'service_count': 20, 'world_bundle_sha256': 'b' * 64,
                       'choice': {'fact': fact('svc-003', ff, slot), 'actuator': act, 'provider_kind': kind, 'params': params, 'topic': topic}}
                out = pl.write_inputs(sel, {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in-' + family))
                t = common.read_json(out['targets'])['targets']['target/svc-003']
                if topic:
                    # executor contract: the fault binding slot equals the target slot (2026-11-11 F07 refusal: "binding slot
                    # \"q0\" differs from target slot \"\""); a Kafka target carries the slot AND the topic
                    self.assertEqual((t.get('topic'), t.get('slot')), (topic, slot))
                else:
                    self.assertEqual((t.get('slot'), t.get('topic')), (slot, None))
                f = common.read_json(out['targets'])['episode']['faults'][act]
                self.assertEqual(f['slot'], t.get('slot', ''), 'the binding slot is the target slot')
                self.assertEqual(t['kind'], kind)
                spec = common.read_json(out['spec'])
                step = spec['steps'][0]
                self.assertEqual(step['target']['runtime_control'], True)
                self.assertEqual(step['target']['technology_evidence']['technology'], pl.FAMILIES[family]['technology'])
                causes = admission.check_family(step, self.e, admission.telemetry_capabilities(self.e))
                env_no_traces = dict(self.e, observability=dict(self.e.get('observability') or {}, traces=False, in_cluster_hints=[]))
                causes = admission.check_family(step, env_no_traces, admission.telemetry_capabilities(env_no_traces))
                self.assertFalse([c for c in causes if c['class'] == 'CAPABILITY_MISSING'], causes)
                self.assertEqual(fe.spec_route(spec, common.read_json(out['targets'])), ('E2', [act]))


class ScaleLadder(Base):
    def test_ladder_names_the_binding_limit_of_every_world(self):
        self.calibrate()
        sa = lambda cpu, mem: {'requested_cpu_milli': cpu, 'requested_memory_mib': mem, 'requested_pods': 30}   # noqa: E731

        def fake(exe, block, seeds, wd):
            out = {}
            for i, sd in enumerate(seeds):
                r = world(sd, services=20 + i, facts=[fact('svc-001')], http_per_request=[30.0, 50.0, 30.0, 30.0][i % 4])
                r['static_admission'] = sa(3000, 5000)
                if i % 4 == 2:
                    r['static_admission'] = sa(7600, 5000)          # beyond the physical CPU cap
                if i % 4 == 3:
                    r['episode_traffic']['effective_milli_rps'] = 4000  # front door
                out[sd] = r
            return out
        lad = pl.scale_ladder('exe', {'regime': 'x'}, self.policy, self.store, 'uid-1', self.root, host=host(60.0),
                              n=4, planner_fn=fake)
        self.assertEqual([r['regime'] for r in lad['rungs']], list(pl.REGIME_LADDER))
        b = [w['binding'] for w in lad['rungs'][0]['worlds']]
        self.assertEqual(b, [None, 'trace_spans', 'host_capacity', 'front_door_rps'])
        self.assertEqual(lad['rungs'][0]['largest_fitting_services'], 20)
        self.assertIn('physical CPUs', lad['rungs'][0]['worlds'][2]['dimensions']['host_capacity']['value']['reason'])
        _, again = pl.candidate_seeds('uid-1', 'scale-small_sparse', set(), n=4)
        self.assertEqual([w['seed'] for w in lad['rungs'][0]['worlds']], [x for _, x in again], 'deterministic seeds')


class FamilyStatus(Base):
    def lifecycle(self, ep, family, result='VALID_EPISODE', effect='OBSERVED', guard='EXPERIMENT_EXITED', tamper=False,
                  recovery='RECOVERED', experiment_id=None, steps=None):
        rd = os.path.join(self.store, 'runs', ep)
        st = os.path.join(rd, 'state')
        arc = os.path.join(st, 'run', 'archive', 'episodes', ep)
        os.makedirs(arc)
        with open(os.path.join(arc, 'archive.tar.zst'), 'wb') as f:
            f.write(b'archive')
        with open(os.path.join(arc, 'archive.sha256'), 'w') as f:
            f.write(common.sha256_file(os.path.join(arc, 'archive.tar.zst')) + '  archive.tar.zst\n')
        with open(os.path.join(st, 'RESULT.json'), 'w') as f:
            f.write('{}')
        with open(os.path.join(st, 'SHA256SUMS'), 'w') as f:
            f.write('%s  RESULT.json\n' % common.sha256_file(os.path.join(st, 'RESULT.json')))
        if tamper:
            with open(os.path.join(st, 'RESULT.json'), 'w') as f:
                f.write('{"edited": true}')
        os.makedirs(rd + '-lifecycle')
        common.write_once(os.path.join(rd + '-lifecycle', 'EPISODE.json'), {
            'steps': steps or [{'family': family}], 'episode_result': {'result': result, 'fault_manifestation': effect},
            'experiment_id': experiment_id or 'manual-%s' % ep,
            'cleanup': {'status': 'CLEAN'}, 'verdict': {'guard_outcome': guard, 'recovery': recovery, 'episode_id': ep}})

    def test_three_statuses_come_only_from_evidence(self):
        self.lifecycle('ep-ok', 'F01')
        self.lifecycle('ep-tampered', 'F03', tamper=True)
        self.lifecycle('ep-aborted', 'F05', guard='ABORTED')
        self.lifecycle('ep-unobserved', 'F09', effect='NOT_OBSERVED')
        pfdir = os.path.join(self.store, 'factory', '20261111T000000Z', 'f01-a1')
        os.makedirs(pfdir)
        common.write_once(os.path.join(pfdir, 'PREFLIGHT.json'), {'verdict': 'VERIFIED'})
        st = fc.family_status(self.store)
        self.assertEqual((st['F01']['LIVE_VERIFIED'], st['F01']['live_episodes'], st['F01']['ENGINEERING_READY']), ('YES', ['ep-ok'], 'YES'))
        self.assertEqual(st['F03']['LIVE_VERIFIED'], 'NO', 'a seal that no longer verifies is not evidence')
        self.assertEqual(st['F05']['LIVE_VERIFIED'], 'NO', 'a guard abort is never live verification')
        self.assertEqual(st['F09']['LIVE_VERIFIED'], 'NO', 'a valid run without the observed effect is not live verification')
        self.assertTrue(all(x['QUALIFIED'] == 'NO' for x in st.values()), 'FACTORY never claims QUALIFIED')
        self.assertEqual(st['F02']['ENGINEERING_READY'], 'NO')
        self.assertEqual(st['F02']['engineering_detail'], 'latest plan preflight None', 'F02 is offered; only a plan makes it ready')
        self.assertNotIn('provider_opt_in_required', st['F07'])

    def test_compounds_are_credited_by_exact_identity_and_only_with_recovery(self):
        two = [{'family': 'F03'}, {'family': 'F01'}]
        # the real DC-2 shape: exact identity, manifested, recovery NOT_RECOVERED -> manifestation-only, never LIVE_VERIFIED
        self.lifecycle('ep-dc2', 'F03', recovery='NOT_RECOVERED', steps=two, experiment_id='odys-factory-5e5e0005-dc-2-dc-2-1')
        self.lifecycle('ep-ic2', 'F03', steps=two, experiment_id='odys-factory-5e5e0005-ic-2-ic-2-1')
        self.lifecycle('ep-anon', 'F03', steps=two, experiment_id='hand-written-compound')
        self.lifecycle('ep-f05', 'F05', experiment_id='odys-factory-5e5e0005-f05-f05-3')
        st = fc.family_status(self.store, tuple(fc.family_status.__defaults__[0]) + ('IC-2', 'DC-2'))
        self.assertEqual((st['DC-2']['LIVE_VERIFIED'], st['DC-2']['manifestation_only_episodes']), ('NO', ['ep-dc2']))
        self.assertEqual(st['IC-2']['live_episodes'], ['ep-ic2'], 'IC-2 is credited only with its own episode')
        self.assertNotIn('ep-ic2', st['DC-2']['live_episodes'] + st['DC-2']['manifestation_only_episodes'])
        self.assertTrue(all('ep-anon' not in x['live_episodes'] for x in st.values()), 'an unknown compound identity is never credited')
        self.assertEqual(fc.scenario_identity({'experiment_id': 'hand-written', 'steps': two}), 'UNKNOWN')
        self.assertEqual(st['F05']['live_episodes'], ['ep-f05'])
        self.assertEqual(st['F03']['live_episodes'], [], 'a compound never credits its member families')


def calls(*pairs, route=()):
    return [{'caller': a, 'target': b, 'route': (a, b) in route, 'timeout_ms': 1000, 'worst_latency_ms': 20.0} for a, b in pairs]


class FullSpectrumRules(Base):
    def setUp(self):
        super().setUp()
        self.calibrate()

    def judge(self, family, rec):
        return pl.judge_candidate(family, rec, self.policy, self.store, host(60.0))

    def test_f02_conservative_rung_and_l2_floor(self):
        self.assertEqual(pl.FAMILIES['F02']['params'], {'latency_ms': 100}, 'the lowest V1 ladder rung')
        ok, why, _ = self.judge('F02', world(1, facts=[fact('svc-003', 'LATENCY_DEGRADATION', expected_rps=0.5)], http_per_request=30.0))
        self.assertTrue(ok, why)
        rec = world(2, facts=[fact('svc-003', 'LATENCY_DEGRADATION', expected_rps=0.5)], http_per_request=38.0)
        ok, why, _ = self.judge('F02', rec)
        self.assertFalse(ok)
        # under the 17 min timing the trace screen binds first (an unverified family: 50 % of 320 000 spans admits a baseline
        # of at most 31.6 internal rps, below the L2 floor's 37.3 rps); the L2 floor rule itself is unchanged
        self.assertIn('trace volume 192584 spans exceeds 50% of the guard ceiling 320000', why)
        lim = pl.safety_policy.effective_limits(self.policy)['limits']
        self.assertIn('F02 L2 at the floor: baseline 38.0 rps x A 6.43 x stress 1.25 = 305.4 >= 300 rps',
                      pl._fact_problem('F02', rec['target_facts'][0], rec, 1.0, 2.5, lim))
        ok, why, _ = self.judge('F02', world(3, facts=[fact('svc-003', 'LATENCY_DEGRADATION', expected_rps=0.5, worst=905.0)]))
        self.assertIn("100 ms + worst healthy call 905 ms is not below its callers' 1000 ms timeout", why)

    def test_f04_bounded_lock_rule(self):
        from factory.rules import f04_bounded_lock as f4
        stores = [{'name': 'pg-1', 'kind': 'postgres', 'services': ['svc-006']}, {'name': 'pg-2', 'kind': 'postgres', 'services': ['svc-006']},
                  {'name': 'rd-1', 'kind': 'redis', 'services': ['svc-006']}]
        rec = world(4, facts=[fact('svc-006', 'DB_LOCK_CONTENTION', 'd0', expected_rps=0.5, timeout=1500)])
        rec['amplification']['datastores'] = stores
        k, p = f4.derive(rec['target_facts'][0], rec, 1.0, 2.5)
        self.assertEqual(p, [])
        self.assertEqual((f4.LOCK_TIMEOUT_MS, f4.WAIT_BOUND_MS, k['wait_bound_ms']), (400, 850, 850), 'a queued waiter waits up to 2 x lock_timeout (real PG)')
        self.assertEqual(k['world_overrides']['lock_timeouts'], [{'datastore': 'pg-1', 'lock_timeout_ms': 400},
                                                                 {'datastore': 'pg-2', 'lock_timeout_ms': 400}], 'every postgres store')
        self.assertEqual(k['params'], {'hold_ms': 240000, 'lock_rows': 1})
        self.assertTrue(250 < f4.LOCK_TIMEOUT_MS < 1000)
        for mut, rx in ((lambda r, f: f.update(worst_call_latency_ms=720.0), 'P3'),
                        (lambda r, f: f.update(expected_rps=5.0), 'P5: 21.25 requests (every user of the locked datastore, retries included)'),
                        # measured real-PG regression: a 1000 ms caller timeout passed the old single-wait P3 (500 + 20 < 1000)
                        (lambda r, f: f.update(min_caller_timeout_ms=850), 'P3: svc-006: worst lock wait 850 ms (2 x lock_timeout 400 ms + 50 ms overhead)'),
                        # the 1000 ms generated caller timeout is admitted at 400 ms with a 20 ms healthy call (850 + 20 < 1000)
                        (lambda r, f: f.update(expected_rps=1.2), 'P5: 5.10 requests'),
                        (lambda r, f: r['amplification'].update(datastores=[]), 'P2'),
                        (lambda r, f: r['amplification'].update(queues={'queue-1': {'consumer': 'svc-006', 'records_per_request': 1,
                                                                                    'service_ms': 10}}), 'P5: svc-006 (a user of the locked datastore) consumes'),
                        # independent review 2026-11-12 MAJOR-1: every user of the locked datastore waits too
                        (lambda r, f: (r['amplification']['datastores'][0]['services'].append('svc-007'),
                                       r['target_facts'].append(fact('svc-007', 'DB_LOCK_CONTENTION', 'd0', timeout=860))),
                         'P3: svc-007: worst lock wait 850 ms'),
                        (lambda r, f: r['amplification']['datastores'][0]['services'].append('svc-008'), 'P3: svc-008 shares the locked datastore but has no contention fact'),
                        (lambda r, f: (r['amplification']['datastores'][0]['services'].append('svc-009'),
                                       r['target_facts'].append(fact('svc-009', 'DB_LOCK_CONTENTION', 'd0', timeout=1500)),
                                       r['amplification'].update(queues={'q-9': {'consumer': 'svc-009', 'records_per_request': 1, 'service_ms': 10}})),
                         'P5: svc-009 (a user of the locked datastore) consumes q-9'),
                        # MAJOR-2: a failed attempt is retried (generator RetryCount 1), so a caller's caller can time out
                        (lambda r, f: r['amplification'].update(calls=[{'caller': 'svc-001', 'target': 'svc-003', 'timeout_ms': 1000, 'worst_latency_ms': 40},
                                                                       {'caller': 'svc-003', 'target': 'svc-006', 'timeout_ms': 1500, 'worst_latency_ms': 20}]),
                         'P3: svc-001 -> svc-003 (upstream of svc-006) would time out')):
            with self.subTest(rx):
                r2 = json.loads(json.dumps(rec))
                mut(r2, r2['target_facts'][0])
                self.assertIn(rx, ' '.join(f4.derive(r2['target_facts'][0], r2, 1.0, 2.5)[1]))
        self.assertFalse(hasattr(f4, 'adoption'), 'F04 takes no lift or adoption record')

    def test_f04_world_needs_exactly_one_postgres_the_connector_can_bind(self):
        # live 2026-12-10 ep-0290455574d5708c11b4 (f04.3): ds-001 and ds-004 were both PostgreSQL; the owner approved the
        # Brain's terminate_db_connections and the Engine BLOCKED it on WORLD_POSTGRES_BOUND (local_env binds no PostgreSQL in
        # a world with several), so the planner admits only worlds whose one PostgreSQL the connector binds
        one = world(4, facts=[fact('svc-006', 'DB_LOCK_CONTENTION', 'd0', expected_rps=0.5, timeout=1500)])
        one['amplification']['datastores'] = [{'name': 'ds-004', 'kind': 'postgres', 'services': ['svc-006']},
                                              {'name': 'rd-1', 'kind': 'redis', 'services': ['svc-006']}]
        ok, why, _ = self.judge('F04', one)
        self.assertTrue(ok, why)
        two = json.loads(json.dumps(one))
        two['amplification']['datastores'].insert(0, {'name': 'ds-001', 'kind': 'postgres', 'services': ['svc-002']})
        ok, why, choice = self.judge('F04', two)
        self.assertEqual((ok, choice), (False, None))
        self.assertIn('2 PostgreSQL datastores (ds-001, ds-004)', why)
        self.assertIn('WORLD_POSTGRES_BOUND', why)
        self.assertEqual(pl.reason_category(why), 'postgres_binding')

    def test_f04_selection_regenerates_the_world_with_its_lock_timeouts(self):
        seen = []

        def fake(exe, block, seeds, wd):
            seen.append(block.get('world_overrides'))
            out = {}
            for sd in seeds:
                r = world(sd, services=18, facts=[fact('svc-006', 'DB_LOCK_CONTENTION', 'd0', expected_rps=0.5, timeout=1500)])
                r['amplification']['datastores'] = [{'name': 'pg-1', 'kind': 'postgres', 'services': ['svc-006']}]
                r['world_bundle_sha256'] = ('%064x' % sd) if not block.get('world_overrides') else 'f' * 64
                out[sd] = r
            return out
        sel = pl.select('F04', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0),
                        n=2, planner_fn=fake)
        self.assertFalse(sel.get('preview_only'), 'F04 is offered: no hold, no lift')
        self.assertEqual(seen[1], {'schema': 'arena.worldgen.world-overrides.v1', 'lock_timeouts': [{'datastore': 'pg-1', 'lock_timeout_ms': 400}]})
        self.assertEqual(sel['world_bundle_sha256'], 'f' * 64, 'the overridden world is the one bound')

    @staticmethod
    def f04e_world(seed=4, applied=False, fields=True):
        """svc-001 -> svc-003 -> svc-006 (svc-006 uses pg-1), plus svc-001 -> svc-009 (outside the lock lane); the front door
        routes to svc-001. applied: the world as regenerated with the edge policy (worldgen applies it to its edges)."""
        r = world(seed, services=18, facts=[fact('svc-006', 'DB_LOCK_CONTENTION', 'd0', expected_rps=0.5, timeout=1000)])
        a = r['amplification']
        a['datastores'] = [{'name': 'pg-1', 'kind': 'postgres', 'services': ['svc-006']}]
        pol = {('svc-001', 'svc-003'), ('svc-003', 'svc-006')}
        a['world_edges'], a['calls'] = [], [{'caller': 'svc-000', 'target': 'svc-001', 'route': True, 'timeout_ms': 1000,
                                             'worst_latency_ms': 60}]
        for x, y, worst in (('svc-001', 'svc-003', 40), ('svc-001', 'svc-009', 5), ('svc-003', 'svc-006', 20)):
            on = applied and (x, y) in pol
            e = {'from': x, 'to': y, 'kind': 'sync'}
            if fields:
                e.update(retry_count=0 if on else 1, timeout_ms=2010 if on else 1000, backoff_ms=10)   # backoff unchanged
            a['world_edges'].append(e)
            a['calls'].append({'caller': x, 'target': y, 'route': False, 'timeout_ms': 2010 if on else 1000, 'worst_latency_ms': worst})
        return r

    def test_f04_edge_policy_is_emitted_bounded_and_judged_with_its_effect(self):
        from factory.rules import f04_bounded_lock as f4
        base = self.f04e_world()
        fct = base['target_facts'][0]
        k, p = f4.derive(fct, base, 1.0, 1.0)
        self.assertEqual(p, [], 'with the policy the generated world meets P3 incl. upstream')
        want = {'rule': 'arena.worldgen.edge-policy.bounded-lock.v1',
                'edges': [{'from': 'svc-001', 'to': 'svc-003', 'retry_count': 0, 'timeout_ms': 2010},
                          {'from': 'svc-003', 'to': 'svc-006', 'retry_count': 0, 'timeout_ms': 2010}]}
        self.assertEqual(k['world_overrides'], {'schema': 'arena.worldgen.world-overrides.v1', 'edge_policies': want,
                                                'lock_timeouts': [{'datastore': 'pg-1', 'lock_timeout_ms': 400}]},
                         'only edges into the lock lane; svc-001 -> svc-009 untouched; the cap 1000 x 2 + 10 = 2010 ms')
        # the regenerated world: the same overrides re-derived (idempotent), realized, still eligible
        regen = self.f04e_world(applied=True)
        k2, p2 = f4.derive(regen['target_facts'][0], regen, 1.0, 1.0)
        self.assertEqual((p2, k2['world_overrides']), ([], k['world_overrides']))
        self.assertEqual(f4.realized(regen, k['world_overrides']), [])
        self.assertIn('does not carry the edge policy on svc-001 -> svc-003', ' '.join(f4.realized(base, k['world_overrides'])),
                      'a planner binary that ignored edge_policies is caught')
        # every earlier refusal is kept, and the new ones refuse
        for mut, rx in (
                # a factory-plan without the edge fields: no policy can be derived -> fail closed
                (lambda r: r.update(self.f04e_world(fields=False)), 'the planner reports no retry_count'),
                # the front-door route keeps 1000 ms: a slow route target cannot absorb the 850 ms wait
                (lambda r: r['amplification']['calls'][0].update(worst_latency_ms=160), 'P3: svc-000 -> svc-001 (upstream of svc-006) would time out'),
                # a runtime call into the lane with no world edge gets no policy and counts the generated retry (fail closed)
                (lambda r: r['amplification']['calls'].append({'caller': 'svc-009', 'target': 'svc-006', 'route': False,
                                                               'timeout_ms': 1000, 'worst_latency_ms': 20}),
                 'P3: svc-009 -> svc-006 retries 1 time(s) on a path to the locked datastore'),
                # diamond: svc-003 also calls svc-007, another user of pg-1 -> two waits on one svc-001 -> svc-003 call
                (lambda r: (r['amplification']['datastores'][0]['services'].append('svc-007'),
                            r['target_facts'].append(fact('svc-007', 'DB_LOCK_CONTENTION', 'd0', expected_rps=0.1, timeout=1000)),
                            r['amplification']['world_edges'].append({'from': 'svc-003', 'to': 'svc-007', 'kind': 'sync', 'retry_count': 1,
                                                                      'timeout_ms': 1000, 'backoff_ms': 10}),
                            r['amplification']['calls'].append({'caller': 'svc-003', 'target': 'svc-007', 'route': False, 'timeout_ms': 1000,
                                                                'worst_latency_ms': 20}),
                            r['amplification']['calls'][1].update(worst_latency_ms=400)),
                 '1700 ms of lock waits on its path'),
                (lambda r: r['target_facts'][0].update(worst_call_latency_ms=1200.0), "P3: svc-006: worst lock wait 850 ms"),
                (lambda r: r['target_facts'][0].update(expected_rps=6.0), 'P5: 5.10 requests'),
                (lambda r: r['amplification'].update(queues={'q-1': {'consumer': 'svc-006', 'records_per_request': 1, 'service_ms': 10}}),
                 'P5: svc-006 (a user of the locked datastore) consumes q-1')):
            with self.subTest(rx):
                r2 = json.loads(json.dumps(base))
                mut(r2)
                self.assertIn(rx, ' '.join(f4.derive(r2['target_facts'][0], r2, 1.0, 1.0)[1]))

    def test_f04_selection_refuses_a_regenerated_world_without_the_edge_policy(self):
        seen = []

        def fake(exe, block, seeds, wd, honour=True):
            seen.append(block.get('world_overrides'))
            return {sd: self.f04e_world(sd, applied=bool(block.get('world_overrides')) and honour) for sd in seeds}
        sel = pl.select('F04', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0),
                        n=2, planner_fn=fake, preview=True)
        self.assertEqual(seen[1]['edge_policies']['edges'][0], {'from': 'svc-001', 'to': 'svc-003', 'retry_count': 0, 'timeout_ms': 2010})
        self.assertEqual(sel['choice']['world_overrides'], seen[1], 'the bound world is the one generated with the policy')
        with self.assertRaisesRegex(pl.PlannerRefused, 'does not carry the edge policy'):
            pl.select('F04', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=host(60.0),
                      n=2, planner_fn=lambda *a: fake(*a, honour=False), preview=True)

    def f06_records(self, **over):
        import hashlib
        d = os.path.join(self.store, 'f06')
        os.makedirs(d, exist_ok=True)
        good = 'localhost/arena-runtime@sha256:' + 'c' * 64
        bad = 'localhost/arena-runtime@sha256:' + 'b' * 64
        iv = dict({'schema': 'x', 'verdict': 'PASS', 'good_image': good, 'bad_image': bad, 'variant': 'bad-v1',
                   'recipe_sha256': common.sha256_file(pl.F06_RECIPE), 'source_revision': 'r' * 40}, **over)
        raw = json.dumps(iv).encode()
        with open(os.path.join(d, 'IMAGE-VERIFY.json'), 'wb') as f:
            f.write(raw)
        with open(os.path.join(d, 'NODES-VERIFY.json'), 'w') as f:
            json.dump({'verdict': 'PASS', 'image_verify_sha256': hashlib.sha256(raw).hexdigest(), 'nodes': {'n1': {}, 'n2': {}},
                       'cluster_uid': 'ks-uid-1'}, f)
        return {'runtime_image': good, 'revision': 'r' * 40, 'nodes': ['n1', 'n2'], 'cluster_uid': 'ks-uid-1'}

    def test_f06_needs_verified_records_matching_the_release(self):
        self.assertIn('no verified bad-deploy image', pl.offer_problem('F06', store_root=self.store))
        ident = self.f06_records()
        self.assertIsNone(pl.offer_problem('F06', store_root=self.store, lab_identity=ident))
        for gone in ('cluster_uid', 'nodes'):
            # an executable admission never falls back to fewer identity checks than the records bind
            self.assertIn('F06 bad deploy', str(pl.offer_problem('F06', store_root=self.store,
                                                                 lab_identity={k: v for k, v in ident.items() if k != gone})))
        b, p = pl.f06_problems(self.store, **ident)
        self.assertEqual((b['bad_digest'], p), ('sha256:' + 'b' * 64, []))
        for over, rx in (({'variant': 'bad-v2'}, 'variant'), ({'recipe_sha256': '0' * 64}, 'recipe sha256'),
                         ({'source_revision': 's' * 40}, 'source revision'), ({'verdict': 'FAIL'}, 'must PASS'),
                         ({'good_image': 'localhost/arena-runtime@sha256:' + 'd' * 64}, 'good image')):
            with self.subTest(rx):
                shutil.rmtree(os.path.join(self.store, 'f06'))
                self.assertIn(rx, ' '.join(pl.f06_problems(self.store, **dict(self.f06_records(**over), runtime_image=ident['runtime_image'],
                                                                                revision=ident['revision']))[1]))
        shutil.rmtree(os.path.join(self.store, 'f06'))
        self.f06_records()
        self.assertIn('NODES-VERIFY covers', ' '.join(pl.f06_problems(self.store, **dict(ident, nodes=['n1', 'n2', 'n3']))[1]))
        sel = {'family': 'F06', 'campaign_id': 'odys-factory/uid-1/F06', 'key': 'f06.1', 'seed': 6, 'service_count': 20,
               'world_bundle_sha256': 'e' * 64, 'choice': {'fact': fact('svc-004', 'BAD_DEPLOY'), 'actuator': 'F-BAD-DEPLOY',
                                                         'provider_kind': 'kubernetes', 'params': {'bad_variant': 1, 'restore_on_recover': 1}}}
        out = pl.write_inputs(sel, {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in-f06'), bad_image=b)
        t = common.read_json(out['targets'])['targets']['target/svc-004']
        self.assertEqual(t['bad_images'], {'1': b['bad_image']})
        self.assertEqual(t['bad_deploy']['variants']['1']['variant'], 'bad-v1')
        allow = pl.bad_deploy_allow(sel, b)
        from factory import factory_episode as fe
        self.assertEqual(fe._bad_deploy_allow(allow, ident['runtime_image'], 'sha256:' + 'c' * 64), allow, 'the guard allowance shape')
        self.assertEqual(fe.bad_deploy_binding_problems(common.read_json(out['targets']), ident['runtime_image'], allow), [])

    def test_compound_relationships_are_structural(self):
        # svc-000 entry -> 001 -> 002 ; 000 -> 003 -> 004 (two branches), queue 004 -> 002 links them in one world variant
        base = world(20, facts=[fact('svc-002', 'SERVICE_ERROR', expected_rps=0.5), fact('svc-004', 'SERVICE_ERROR', expected_rps=0.5),
                                fact('svc-001'), fact('svc-002'), fact('svc-004')])
        base['amplification'].update(calls=calls(('svc-000', 'svc-001'), ('svc-001', 'svc-002'), ('svc-000', 'svc-003'), ('svc-003', 'svc-004')),
                                     traffic_entries=['svc-000'], queue_links=[],
                                     world_edges=[{'from': 'svc-001', 'to': 'svc-002', 'kind': 'sync'}])
        f = {x['service'] + x['fault_family'][:2]: x for x in base['target_facts']}
        self.assertIsNone(pl.relation_problem('IC-2', f['svc-002SE'], f['svc-004PO'], base), 'separate branches are independent')
        self.assertIn('connected', pl.relation_problem('IC-2', f['svc-002SE'], f['svc-002PO'] | {'service': 'svc-001'}, base))
        linked = json.loads(json.dumps(base))
        linked['amplification']['queue_links'] = [{'queue': 'q', 'producer': 'svc-004', 'consumer': 'svc-002'}]
        self.assertIn('connected', pl.relation_problem('IC-2', f['svc-002SE'], f['svc-004PO'], linked), 'a queue is a path')
        # IC-2 ep-<withheld>: the executor proves independence over DISJOINT closures; a shared datastore fails it
        shared_ds = json.loads(json.dumps(base))
        shared_ds['amplification']['datastores'] = [{'name': 'ds-003', 'kind': 'postgres', 'services': ['svc-002', 'svc-004']}]
        self.assertIn('both reach datastore:ds-003', pl.relation_problem('IC-2', f['svc-002SE'], f['svc-004PO'], shared_ds))
        own_ds = json.loads(json.dumps(base))
        own_ds['amplification']['datastores'] = [{'name': 'ds-1', 'kind': 'redis', 'services': ['svc-002']},
                                                 {'name': 'ds-2', 'kind': 'redis', 'services': ['svc-004']}]
        self.assertIsNone(pl.relation_problem('IC-2', f['svc-002SE'], f['svc-004PO'], own_ds), 'private datastores stay independent')
        self.assertIsNone(pl.relation_problem('DC-2', {'service': 'svc-001'}, {'service': 'svc-002'}, base), 'direct callee')
        self.assertIn('neither the cause', pl.relation_problem('DC-2', {'service': 'svc-001'}, {'service': 'svc-004'}, base))
        no_edge = json.loads(json.dumps(base))
        no_edge['amplification']['world_edges'] = []
        self.assertIn("not a WorldSpec edge, which the executor's E4 check requires",
                      pl.relation_problem('DC-2', {'service': 'svc-001'}, {'service': 'svc-002'}, no_edge))
        self.assertIn('distinct direct callee', pl.relation_problem('DC-2', {'service': 'svc-001'}, {'service': 'svc-001'}, base))
        self.assertIn('traffic entry', pl.relation_problem('DC-2', {'service': 'svc-000'}, {'service': 'svc-001'}, base))
        chain = json.loads(json.dumps(base))
        chain['amplification']['calls'] = calls(('svc-000', 'svc-001'), ('svc-001', 'svc-002'), ('svc-002', 'svc-003'), ('svc-003', 'svc-004'))
        ok, why, _ = pl.judge_compound('IC-2', chain, self.policy, self.store, host(60.0), True)
        self.assertFalse(ok)
        self.assertIn('no two services of this world are structurally independent', why)

    def test_a_compound_f06_member_gets_its_own_guard_allowance(self):
        # IC-1 plan 2026-11-12 crashed in prepare: bad_deploy_allow returned None for a compound with an F06 member
        b = {'bad_image': 'localhost/arena-runtime@sha256:' + 'b' * 64, 'bad_digest': 'sha256:' + 'b' * 64}
        sel = {'family': 'IC-1', 'choice': {'fact': {'service': 'svc-001'},
                                            'members': [{'fact': {'service': 'svc-001'}}, {'fact': {'service': 'svc-002'}}]}}
        self.assertEqual(pl.bad_deploy_allow(sel, b), {'deployment': 'svc-002', 'container': 'arena-node',
                                                       'image_reference': b['bad_image'], 'image_digest': b['bad_digest']})
        self.assertIsNone(pl.bad_deploy_allow(dict(sel, family='IC-2'), b), 'no F06 member, no allowance')
        self.assertIsNone(pl.bad_deploy_allow(sel, None))

    def test_independent_compounds_search_small_dense_after_small_sparse(self):
        # 2026-11-12: no small_sparse world has a structurally independent pair (0 of 1024 for IC-2 and IC-1); the candidate
        # list continues, pre-registered, in small_dense (keys from 100001) under unchanged rules and ceilings
        seen = []

        def planner_fn(exe, block, seeds, wd):
            seen.append((block['regime'], len(seeds)))
            return {s: {'tag': block['regime'], 'world_bundle_sha256': '%064x' % s} for s in seeds}

        def judge(comp, rec, policy, store, host_, accept, screen=None):
            self.assertIs(policy, self.policy, 'the adopted policy (ceilings) is passed through unchanged')
            if rec.get('tag') == 'small_dense':
                return True, 'eligible', {'services': 27, 'members': [], 'compound': dict(pl.COMPOUNDS[comp], key=comp)}
            return False, 'no two services of this world are structurally independent', None
        with mock.patch.object(pl, 'judge_compound', judge):
            sel = pl.select_compound('IC-2', 'exe', {'regime': 'small_sparse', 'seed': 0}, self.policy, self.store, 'uid-1',
                                     self.root, host=host(60.0), n=3, planner_fn=planner_fn)
        self.assertEqual(seen, [('small_sparse', 3), ('small_dense', 3)])
        self.assertEqual((sel['world_regime'], sel['key']), ('small_dense', 'ic-2.100001'))
        self.assertEqual(len(sel['rejected']), 3)
        self.assertTrue(all(r['why'].endswith('[small_sparse]') for r in sel['rejected']))
        self.assertEqual(sel['seed'], pl.candidate_seeds('uid-1', 'IC-2', set(), n=1, start=100001)[1][0][1], 'pre-registered seed')
        self.assertNotIn(sel['seed'], [s for _, s in pl.candidate_seeds('uid-1', 'IC-2', set(), n=1280)[1]], 'disjoint key range')
        fc_exp_id = pl.experiment_id(pl.campaign_id('5e5e0005-18fa', 'IC-2'), sel['key'])
        from factory import factory_cli as fcli
        self.assertTrue(fcli._EXPERIMENT_ID.match(fc_exp_id), 'experiment id format unchanged: %s' % fc_exp_id)
        with mock.patch.object(pl, 'judge_compound', lambda *a: (False, 'connected', None)):
            with self.assertRaises(pl.PlannerRefused) as cm_:
                pl.select_compound('IC-1', 'exe', {'regime': 'small_sparse', 'seed': 0}, self.policy, self.store, 'uid-1',
                                   self.root, host=host(60.0), n=2, planner_fn=planner_fn)
        # SEED-STREAM-V1: the explicit stream refusal; 2 keys x MAX_BATCHES rounds x 2 regimes, not one fixed window
        self.assertIn('STREAM_NO_ELIGIBLE_IN_BATCHES', str(cm_.exception))
        self.assertIn('among %d candidates' % (2 * pl.MAX_BATCHES * 2), str(cm_.exception))
        self.assertNotIn('regimes', pl.COMPOUNDS['DC-2'], 'causal chains keep their single regime')

    def test_the_v1_compounds_are_superseded_and_keep_their_holds(self):
        # a live DC-2 episode: the F01 recovery window lay wholly inside the F03 cause window; v2 succeeds it
        for v1 in ('DC-2', 'IC-2', 'QW-1', 'DC-1'):
            self.assertIn('not offered (superseded', pl.offer_problem(v1, self.store))
            with self.assertRaises(pl.PlannerRefused):
                pl.select(v1, None, {}, self.policy, self.store, 'uid', self.root)
        self.assertIn('V2-DC-2:F03>F01/v1 is held: RELEASE_CHANGE_REQUIRED', pl.offer_problem('DC-2', self.store, _member=True))
        self.assertIn('V2-IC-2:F03+F01/v1 is held: RELEASE_CHANGE_REQUIRED', pl.offer_problem('IC-2', self.store, _member=True),
                      'ep-<withheld>: an overlapping F01 member cannot record recovery on c4328fd')
        for v2 in ('DC-2v2', 'IC-2v2', 'QW-1v2', 'DC-1v2'):
            self.assertIsNone(pl.offer_problem(v2, self.store), v2)
        self.assertNotIn('is held', pl.offer_problem('IC-1', self.store) or '', 'IC-1 (F03+F06) has no contract hold')

    def test_compound_inputs_mirror_the_executor_schedules(self):
        from factory import factory_episode as fe
        for comp, scen in (('DC-2', 'E4'), ('IC-2', 'E3')):
            with self.subTest(comp):
                c = pl.COMPOUNDS[comp]
                members = [{'fact': fact('svc-001', 'SERVICE_ERROR'), 'actuator': 'F-ERROR-RATE', 'provider_kind': 'workload_control',
                            'params': {'error_ppm': 500000}},
                           {'fact': fact('svc-004'), 'actuator': 'F-POD-CRASH', 'provider_kind': 'kubernetes', 'params': {'pod_count': 1}}]
                sel = {'family': comp, 'campaign_id': 'odys-factory/uid-1/' + comp, 'key': comp.lower() + '.1', 'seed': 9,
                       'service_count': 16, 'world_bundle_sha256': 'a' * 64,
                       'choice': {'members': members, 'compound': dict(c, key=comp), 'fact': members[0]['fact']}}
                out = pl.write_inputs(sel, {'regime': 'small_sparse', 'seed': 0}, self.e, os.path.join(self.root, 'in-' + comp))
                if comp == 'IC-2':
                    out2 = pl.write_inputs(dict(sel, world_regime='small_dense'), {'regime': 'small_sparse', 'seed': 0}, self.e,
                                           os.path.join(self.root, 'in2-' + comp))
                    self.assertEqual(common.read_json(out2['targets'])['episode']['world']['regime'], 'small_dense', 'the judged regime is generated')
                    self.assertEqual(common.read_json(out2['world'])['regime'], 'small_dense')
                    self.assertEqual(common.read_json(out['targets'])['episode']['world']['regime'], 'small_sparse')
                spec, tg = common.read_json(out['spec']), common.read_json(out['targets'])
                self.assertEqual(fe.spec_route(spec, tg), (scen, ['F-ERROR-RATE', 'F-POD-CRASH']))
                self.assertEqual(out['scenario'], scen)
                self.assertEqual(sorted(tg['episode']['faults']), ['F-ERROR-RATE', 'F-POD-CRASH'])
                if scen == 'E4':
                    self.assertEqual([s['duration_s'] for s in spec['steps']], [360, 180])
                    self.assertEqual(spec['steps'][1]['start'], {'after': {'step': 'a', 'edge': 'start', 'delay_s': 120}})

    def test_unverified_families_and_compounds_get_the_tighter_budget(self):
        self.assertEqual((pl.traffic_share('F01'), pl.traffic_share('F05')), (2.0 / 3.0, 0.5))
        rec = world(30, rps=1000, facts=[fact('svc-003', 'REDIS_SLOW', 'd0', expected_rps=0.5)], http_per_request=40.0)   # 202 720 spans
        ok, why, _ = self.judge('F05', rec)
        self.assertFalse(ok)
        self.assertIn('exceeds 50% of the guard ceiling', why)
        self.assertTrue(self.judge('F01', world(31, facts=[fact('svc-003')], http_per_request=40.0))[0], 'live-verified F01 keeps 2/3')


class CleanupReconciliation(Base):
    def _escalated_run(self, ns='arena-ep-x'):
        rd = os.path.join(self.root, 'ep', 'run')
        st = os.path.join(rd, 'state')
        os.makedirs(st)
        common.write_once(os.path.join(st, 'GUARD-RESULT.json'), {'namespace': ns, 'outcome': 'EXPERIMENT_EXITED', 'cleanup_verified': True})
        with open(os.path.join(st, 'GUARD-LEDGER.jsonl'), 'w') as f:
            f.write(json.dumps({'at': '2026-11-11T19:06:17Z', 'stage': 'CLEANUP_VERIFIED', 'data': {'namespace': ns, 'present': False}}) + '\n')
        common.write_once(os.path.join(st, 'PIDS.json'), {'runner': 2 ** 22 + 7, 'gate': 2 ** 22 + 8, 'guard': 2 ** 22 + 9})
        esc = os.path.join(rd, 'ESCALATION.json')
        with open(esc, 'w') as f:
            json.dump({'status': 'CLEANUP_UNKNOWN', 'namespace': ns, 'namespace_present_now': False, 'guard_cleanup_verified': True,
                       'runner_namespace_present_after': None, 'stopped_descendants': [], 'surviving_descendants': []}, f)
        return esc

    def _kube(self, ns_present=False):
        class P:
            def __init__(self, rc, out='', err=''):
                self.returncode, self.stdout, self.stderr = rc, out, err

        def run(argv, **kw):
            a = argv[3:]
            if a[:2] == ['get', 'namespace']:
                return P(0, 'namespace/' + a[2]) if ns_present else P(1, '', 'Error from server (NotFound): namespaces "%s" not found' % a[2])
            if a[:2] == ['get', 'namespaces']:
                return P(0, 'namespace/kube-system\n' + ('namespace/arena-ep-x\n' if ns_present else ''))
            return P(0, '')
        return run

    def test_reconciliation_is_separate_read_only_and_keeps_the_original_classification(self):
        """F08 2026-11-11: CLEANUP_UNKNOWN only because the interrupted runner wrote no namespace_present_after; the record
        states what was verified afterwards without editing the escalation or the episode."""
        esc = self._escalated_run()
        before = common.sha256_file(esc)
        lab = {'store': self.store, 'context': 'kind-x'}
        with mock.patch.object(fc.subprocess, 'run', self._kube()):
            rec, path = fc.reconcile_escalation(lab, esc, now='2026-11-11T19:30:00Z')
        self.assertEqual(rec['verdict'], 'RECONCILED_CLEAN', rec['checks'])
        self.assertEqual((rec['original_status'], rec['missing_evidence']), ('CLEANUP_UNKNOWN', ['runner_namespace_present_after']))
        self.assertEqual(common.sha256_file(esc), before, 'the escalation is never edited')
        self.assertEqual(os.stat(path).st_mode & 0o777, 0o444)
        self.assertTrue(path.startswith(os.path.join(self.store, 'reconciliations')))
        with mock.patch.object(fc.subprocess, 'run', self._kube(ns_present=True)):
            rec2, _ = fc.reconcile_escalation(lab, esc, now='2026-11-11T19:31:00Z')
        self.assertEqual(rec2['verdict'], 'NOT_RECONCILED')
        self.assertEqual({c['id'] for c in rec2['checks'] if c['status'] != 'VERIFIED'}, {'namespace_absent_now', 'no_episode_namespaces'})


class CLI(Base):
    def test_retry_only_after_a_clean_factory_failure(self):
        clean_invalid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'INVALID_EPISODE', 'reasons': ['x']}}
        self.assertTrue(fc.retry_reason(clean_invalid)[0])
        infra = dict(clean_invalid, verdict={'guard_outcome': 'EXPERIMENT_EXITED', 'failures': ['executor exit 1']})
        self.assertTrue(fc.retry_reason(infra)[0], 'a genuine clean infrastructure failure stays retryable')
        # ep-<withheld>: guard ABORTED (ingress ceiling), cleanup CLEAN, INVALID -> terminal
        abort = dict(clean_invalid, verdict={'guard_outcome': 'ABORTED', 'failures': ['runner ABORTED', 'guard ABORTED']})
        ok, why = fc.retry_reason(abort)
        self.assertFalse(ok)
        self.assertIn('terminal for this invocation', why)
        for rec in ({'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'NOT_OBSERVED'}},
                    {'outcome': 'FAILED', 'cleanup': {'status': 'CLEANUP_UNKNOWN'}, 'episode_result': {'result': 'INCONCLUSIVE_EPISODE'}},
                    {'outcome': 'STOPPED', 'cleanup': {'status': 'CLEAN'}, 'episode_result': {'result': 'INVALID_EPISODE'}},
                    {'outcome': 'COMPLETE', 'cleanup': {'status': 'FAILED_CLEANUP'}, 'episode_result': {'result': 'INVALID_EPISODE'}}):
            with self.subTest(rec):
                self.assertFalse(fc.retry_reason(rec)[0])

    def test_every_completed_run_calibrates_the_capacity_model(self):
        rd = os.path.join(self.root, 'runs', 'ep-c')
        os.makedirs(os.path.join(rd, 'state'))
        ledger(os.path.join(rd, 'state', 'GUARD-LEDGER.jsonl'), LIVE)
        with open(os.path.join(rd, 'HOST-SAMPLES.jsonl'), 'w') as f:
            for i, ln in enumerate(open(os.path.join(rd, 'state', 'GUARD-LEDGER.jsonl'))):
                v = json.loads(ln)['data']['observed']['mem_available_gib']
                f.write(json.dumps({'at': json.loads(ln)['at'][:19] + 'Z', 'balloon_now_gib': (26.98 - v) if 6 <= i <= 13 else 0.0}) + '\n')
        common.write_once(os.path.join(rd, 'state', 'GUARD-RESULT.json'), {'outcome': 'EXPERIMENT_EXITED'})
        prepared = {'plan_path': os.path.join(rd, 'PLAN.json'), 'episode_id': 'ep-c', 'selection': {'service_count': 22}}
        c = fc.record_run_calibration({'store': self.store}, prepared, VALID_REC, log=lambda m: None)
        self.assertEqual(c['excursions'], [], 'the measured balloon is subtracted, not mistaken for world usage')
        self.assertEqual(hc.load_calibration(self.store)['records'][0]['episode_id'], 'ep-c')
        self.assertEqual(c['eligibility']['result'], 'VALID_EPISODE')

    def test_an_invalid_or_aborted_run_never_calibrates_admission(self):
        """ep-<withheld>: lifecycle COMPLETE but INVALID_EPISODE (guard abort during deploy, 4 RUNNING ticks)
        was recorded as a 1.28 GiB / 0.064 GiB-per-service calibration. Such runs are diagnostic evidence only."""
        self.calibrate()   # the trustworthy record
        before = hc.admit(15, self.policy, self.store, host=host(29.0))
        invalid = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'},
                   'episode_result': {'result': 'INVALID_EPISODE', 'fault_manifestation': 'UNKNOWN'}}
        cases = (('ep-inv', invalid, 'ABORTED', 'episode result INVALID_EPISODE'),
                 ('ep-abort', VALID_REC, 'ABORTED', 'guard outcome ABORTED'),
                 ('ep-noguard', VALID_REC, None, 'guard outcome None'),
                 ('ep-dirty', dict(VALID_REC, cleanup={'status': 'CLEANUP_UNKNOWN'}), 'EXPERIMENT_EXITED', 'cleanup CLEANUP_UNKNOWN'),
                 ('ep-fail', dict(VALID_REC, outcome='FAILED'), 'EXPERIMENT_EXITED', 'lifecycle outcome FAILED'))
        for ep, rec, gout, reason in cases:
            with self.subTest(ep):
                rd = os.path.join(self.root, 'runs', ep)
                os.makedirs(os.path.join(rd, 'state'))
                ledger(os.path.join(rd, 'state', 'GUARD-LEDGER.jsonl'), LIVE)
                if gout:
                    common.write_once(os.path.join(rd, 'state', 'GUARD-RESULT.json'), {'outcome': gout})
                prepared = {'plan_path': os.path.join(rd, 'PLAN.json'), 'episode_id': ep, 'selection': {'service_count': 400}}
                self.assertIsNone(fc.record_run_calibration({'store': self.store}, prepared, rec, log=lambda m: None))
                d = common.read_json(os.path.join(self.store, hc.DIAGNOSTIC_DIR, ep + '.json'))
                self.assertEqual((d['use'], d['ineligible_reason']), ('DIAGNOSTIC_ONLY', reason), 'kept as evidence')
        self.assertEqual([r['episode_id'] for r in hc.load_calibration(self.store)['records']], ['ep-test'])
        self.assertEqual(hc.admit(15, self.policy, self.store, host=host(29.0))['world_projected_gib'], before['world_projected_gib'])

    def test_a_quarantined_record_is_kept_but_excluded_from_admission(self):
        self.calibrate()
        trusted = hc.admit(15, self.policy, self.store, host=host(60.0))['world_projected_gib']
        # an already-recorded ineligible record (as ep-<withheld> was); this one would visibly move the model
        hc.record_calibration(self.store, {'episode_id': 'ep-partial', 'services': 20, 'per_service_peak_gib': 0.9,
                                           'excursions': [{'size_gib': 40.0}]})
        self.assertNotEqual(hc.admit(15, self.policy, self.store, host=host(60.0))['world_projected_gib'], trusted)
        hc.quarantine(self.store, 'ep-partial', 'INVALID_EPISODE: guard abort during deploy', at='2026-11-11T12:00:00Z')
        hc.quarantine(self.store, 'ep-partial', 'again')   # idempotent
        self.assertEqual(hc.admit(15, self.policy, self.store, host=host(60.0))['world_projected_gib'], trusted)
        self.assertIn('ep-partial', [r['episode_id'] for r in hc.load_calibration(self.store)['records']], 'never deleted')
        q = hc.load_quarantine(self.store)['quarantined']
        self.assertEqual([(x['episode_id'], x['reason']) for x in q], [('ep-partial', 'INVALID_EPISODE: guard abort during deploy')])
        self.assertTrue(os.path.exists(os.path.join(self.store, 'capacity', 'QUARANTINE.1.json')))
        self.assertFalse(os.path.exists(os.path.join(self.store, 'capacity', 'QUARANTINE.2.json')))

    def test_no_balloon_acknowledgement_flag_is_accepted(self):
        """The balloon is measured at admission; no flag accepts its risk (`odys run ... --accept-balloon-risk` exits 64 in
        tools/check/test_odys_cli.py; the Factory CLI rejects it as an unknown argument before anything runs)."""
        import contextlib
        import io
        for args in (['run', '--family', 'F01', '--accept-balloon-risk'], ['readiness', '--accept-balloon-risk'],
                     ['scale', '--accept-balloon-risk']):
            with self.subTest(args=args), contextlib.redirect_stderr(io.StringIO()) as err, self.assertRaises(SystemExit) as cm, \
                    mock.patch.object(fc, 'local_lab_context', lambda *a, **k: self.fail('nothing runs')):
                fc.main(['--store', self.store, '--local-home', self.root] + args)
            self.assertEqual(cm.exception.code, 2)
            self.assertIn('unrecognized arguments: --accept-balloon-risk', err.getvalue())
        for fn in (fc.run_family, fc.run_all, fc.plan_episode, fc.scale_report, fc.readiness_report, pl.select, pl.judge_candidate,
                   pf.check_host_capacity, pf.run_preflight, fc.fe.run, hc.max_services):
            self.assertNotIn('accept_balloon_risk', fn.__code__.co_varnames, fn.__name__)

    def test_run_family_stops_after_a_guard_abort_despite_remaining_attempts(self):
        abort = {'outcome': 'COMPLETE', 'cleanup': {'status': 'CLEAN'},
                 'episode_result': {'result': 'INVALID_EPISODE', 'fault_manifestation': 'UNKNOWN', 'reasons': ['x']},
                 'verdict': {'guard_outcome': 'ABORTED', 'failures': ['guard ABORTED']}}
        planned = []

        def plan(lab, family, work, attempt, log=None, environment=None, plan_only=False):
            planned.append(attempt)
            os.makedirs(work, exist_ok=True)
            rd = os.path.join(self.root, 'runs', 'ep-%d' % attempt)
            os.makedirs(rd, exist_ok=True)
            return {'episode_id': 'ep-%d' % attempt, 'plan_sha256': 'p' * 64, 'plan_path': os.path.join(rd, 'PLAN.json'),
                    'preflight': {'verdict': 'VERIFIED', 'checks': [{'id': 'host_capacity', 'status': 'VERIFIED', 'detail': 'fits',
                                                                      'evidence': {'balloon': {'decision': 'ADMIT', 'size_gib': 0.0}}}]},
                    'environment': {}, 'inputs': {'spec_sha256': 's', 'spec': 'x'}, 'selection': {'seed': attempt, 'service_count': 16}}
        lab = {'store': self.store, 'release': {}, 'policy': {}}
        with mock.patch.object(fc, 'plan_episode', plan), \
                mock.patch.object(fc.common, 'read_json', lambda p: {}), mock.patch.object(fc.fe, 'run', lambda *a, **k: abort), \
                mock.patch.object(fc, 'scorecard', lambda p, r, w, **kw: {'result': 'INVALID_EPISODE', 'fault_manifestation': 'UNKNOWN', 'cleanup': 'CLEAN'}), \
                mock.patch.object(fc, 'record_run_calibration', lambda *a, **k: None):
            out = fc.run_family(lab, 'F01', 3, self.root, log=lambda m: None)
        self.assertEqual(planned, [1], 'no second attempt is planned or run')
        self.assertFalse(out['attempts'][0]['retry']['allowed'])
        self.assertEqual(out['attempts'][0]['balloon'], {'decision': 'ADMIT', 'size_gib': 0.0, 'measured_at': 'admission'},
                         'the attempt keeps the admission balloon measurement (odys run copies it into CAMPAIGN.json)')

    def test_a_later_invocation_never_reuses_a_plan_only_run_dir(self):
        from factory import campaign as cm
        first = fc.fresh_episode_id(self.store, 'odys-factory/uid-1/F01', 'f01.1', 1)
        self.assertEqual(first, cm.episode_id('odys-factory/uid-1/F01', 'f01.1', 1))
        os.makedirs(os.path.join(self.store, 'runs', first))   # left behind by `odys factory run` without --authorize
        second = fc.fresh_episode_id(self.store, 'odys-factory/uid-1/F01', 'f01.1', 1)
        self.assertNotEqual(second, first)
        self.assertEqual(second, cm.episode_id('odys-factory/uid-1/F01', 'f01.1', 2))

    def test_factory_command_lines_never_name_a_scanned_process(self):
        """Lesson of attempt 3: nothing the Factory itself launches may collide with the runner's process scan."""
        src = open(fc.__file__).read() + open(pl.__file__).read()
        for m in re.finditer(r"\[(?:sys\.executable|kubectl|'docker'|'sg'|exe)[^\]]*\]", src):
            self.assertIsNone(SCAN.search(m.group(0)), m.group(0))
        with mock.patch.object(fc.os, 'access', return_value=False), mock.patch.object(fc.grp, 'getgrnam') as g, \
                mock.patch.object(fc.getpass, 'getuser', return_value='op'), mock.patch.object(fc.os, 'execvp') as ex, \
                mock.patch.dict(os.environ, {'ODYS_FACTORY_SG': ''}):
            g.return_value.gr_mem = ['op']
            fc.ensure_docker(['factory', 'run', '--family', 'F01'])
        prog, args = ex.call_args[0]
        self.assertEqual(args[:3], ['sg', 'docker', '-c'])
        self.assertIsNone(SCAN.search(args[3]))
        self.assertIn('ODYS_FACTORY_SG=1', args[3], 're-exec happens once')


if __name__ == '__main__':
    unittest.main()
