"""Tests of the first-world capacity record (ops/factory/v2/host_capacity.py: bootstrap, load_bootstrap, admit).

    python3 -I -B ops/factory/v2/tests/test_v2_capacity_bootstrap.py

No cluster, no executor and no real store: every store is a temporary directory and every host is a dictionary of the
values host_capacity.probe() measures. Held here: without a record nothing changes (NOT_VERIFIED); a record admits only
a world that fits the measured host with every floor kept; no statement or acceptance admits a world that does not; the
record is bound to its cluster and safety profile, limited in size and time, refused when malformed or ambiguous, dead
after the first measured run; and a store with any calibration file is never judged by it.
"""
import copy
import io
import json
import os
import shutil
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import admission, common, factory_episode as fe, host_capacity as hc, preflight, safety_policy  # noqa: E402
import test_v2_admission_modes as am  # noqa: E402
import test_v2_factory_route as fr  # noqa: E402
import test_v2_runner_go as rg  # noqa: E402

T0 = 1795000000           # a fixed clock; the record is written at T0
WORLD = dict(requested_memory_mib=11 * 1024, requested_cpu_milli=6000)   # a small-sparse world: 11 GiB, 6 CPUs requested


def host(avail=30.0, cpus=8, disk=60.0, balloon=False):
    return {'at': 'T', 'mem_total_gib': 31.0, 'mem_available_gib': avail, 'swap_total_gib': 0.0, 'balloon_present': balloon,
            'balloon_deflate_on_oom': None, 'balloon_now_gib': 0.0, 'balloon_inflate_pages_total': 0, 'cpus': cpus,
            'disk_free_gib': disk}


class Base(unittest.TestCase):
    def setUp(self):
        self.store = tempfile.mkdtemp(prefix='odys-capacity-bootstrap-')
        self.addCleanup(shutil.rmtree, self.store, True)
        self.policy = safety_policy.current_environment_policy()
        self.floor = float(safety_policy.effective_limits(self.policy)['limits']['guard.floors.mem_available_min_gib'])
        self.disk_floor = float(safety_policy.effective_limits(self.policy)['limits']['host_gate.disk_free_min_gib'])

    def write(self, **kw):
        kw.setdefault('now', T0)
        return hc.bootstrap(self.store, self.policy, kw.pop('operator', 'operator'), kw.pop('services_max', 24), **kw)

    def admit(self, services=22, h=None, now=T0 + 60, policy=None, **kw):
        req = dict(WORLD, **kw)
        return hc.admit(services, policy or self.policy, self.store, host=h or host(), now=now, **req)

    def forge(self, name='BOOTSTRAP-X.json', drop=(), stamp=True, **change):
        """A hand-written record: the valid one with fields changed or dropped, re-stamped unless told otherwise."""
        d = os.path.join(self.store, hc.BOOTSTRAP_DIR)
        os.makedirs(d, exist_ok=True)
        utc = lambda t: __import__('time').strftime('%Y-%m-%dT%H:%M:%SZ', __import__('time').gmtime(t))   # noqa: E731
        doc = {'schema': hc.BOOTSTRAP_SCHEMA, 'statement': hc.BOOTSTRAP_STATEMENT, 'operator': 'operator',
               'cluster_uid': self.policy['environment']['cluster_uid'], 'policy_id': self.policy['policy_id'],
               'policy_sha256': safety_policy.policy_sha256(self.policy), 'services_max': 24,
               'created_at': utc(T0), 'expires_at': utc(T0 + 3600), 'prior_diagnostics': []}
        doc.update(change)
        for k in drop:
            doc.pop(k)
        if stamp:
            doc['content_sha256'] = common.sha256_obj({k: v for k, v in doc.items() if k != 'content_sha256'})
        with open(os.path.join(d, name), 'w') as f:
            json.dump(doc, f)
        return doc


class WithoutARecord(Base):
    def test_no_record_is_not_verified_as_before(self):
        a = self.admit()
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('no calibration evidence for this host', a['reason'])
        self.assertNotIn('basis', a)

    def test_admit_writes_nothing(self):
        self.write()
        before = sorted((r, sorted(f)) for r, _, f in os.walk(self.store))
        for h in (host(), host(avail=1.0), host(disk=1.0)):
            self.admit(h=h)
        self.assertEqual(sorted((r, sorted(f)) for r, _, f in os.walk(self.store)), before)


class Admission(Base):
    def setUp(self):
        super().setUp()
        self.path, self.doc = self.write()

    def test_a_world_that_fits_the_measured_host_is_admitted_with_its_evidence(self):
        a = self.admit()
        self.assertEqual(a['status'], hc.VERIFIED, a['reason'])
        self.assertEqual(a['basis'], hc.BOOTSTRAP_BASIS)
        self.assertEqual(a['bootstrap']['sha256'], common.sha256_file(self.path))
        self.assertEqual(a['world_projected_gib'], 11.0, 'the projection is the requested memory, not a discount of it')
        self.assertEqual(a['oom_budget_gib'], 30.0 - 11.0 - hc.HARD_RESERVE_GIB)
        self.assertEqual(a['completion_budget_gib'], 30.0 - 11.0 - self.floor)
        self.assertEqual(a['cpu'], {'requested_milli': 6000, 'physical_cap_milli': 7500})
        self.assertEqual(os.stat(self.path).st_mode & 0o777, 0o444)

    # ---- inadequate resources: the record never substitutes for them, with or without the balloon acceptance
    def test_insufficient_memory_for_the_oom_budget_is_refused(self):
        for accept in (False, True):
            a = self.admit(h=host(avail=11.5), accept_balloon_risk=accept)
            self.assertEqual(a['status'], hc.REFUSED)
            self.assertIn('modelled OOM risk', a['reason'])

    def test_memory_that_would_cross_the_guard_floor_is_refused_even_when_risk_is_accepted(self):
        avail = 11.0 + self.floor - 0.5          # above the OOM budget, below the guard floor
        self.assertGreater(avail - 11.0 - hc.HARD_RESERVE_GIB, 0)
        for accept in (False, True):
            for balloon in (False, True):
                a = self.admit(h=host(avail=avail, balloon=balloon), accept_balloon_risk=accept)
                self.assertNotEqual(a['status'], hc.VERIFIED, (accept, balloon))
        a = self.admit(h=host(avail=avail, balloon=True), accept_balloon_risk=True)
        self.assertEqual(a['status'], hc.REFUSED)
        self.assertIn('guard floor', a['reason'])

    def test_the_boundary_is_exact(self):
        self.assertEqual(self.admit(h=host(avail=11.0 + self.floor))['status'], hc.VERIFIED)
        self.assertEqual(self.admit(h=host(avail=11.0 + self.floor - 0.01))['status'], hc.REFUSED)

    def test_insufficient_cpu_is_refused(self):
        a = self.admit(h=host(cpus=4))
        self.assertEqual(a['status'], hc.REFUSED)
        self.assertIn('mCPU', a['reason'])
        self.assertEqual(self.admit(requested_cpu_milli=7501)['status'], hc.REFUSED)
        self.assertEqual(self.admit(requested_cpu_milli=7500)['status'], hc.VERIFIED)

    def test_insufficient_disk_is_refused_at_the_policy_floor(self):
        a = self.admit(h=host(disk=self.disk_floor - 0.1))
        self.assertEqual(a['status'], hc.REFUSED)
        self.assertIn('disk free', a['reason'])
        self.assertEqual(self.admit(h=host(disk=self.disk_floor))['status'], hc.VERIFIED)

    def test_this_vm_today_is_refused(self):
        # 8 CPUs, 27 GiB available, 13 GiB of disk free under a profile whose host-gate disk floor is above that
        # (this fixture's is the reference profile's 50 GiB): memory and CPU fit, the disk does not.
        a = self.admit(h=host(avail=27.0, disk=13.0))
        self.assertEqual(a['status'], hc.REFUSED)
        self.assertIn('disk free', a['reason'])

    def test_a_host_that_was_not_measured_is_not_verified(self):
        for k, v in (('mem_available_gib', None), ('cpus', None), ('disk_free_gib', None), ('mem_available_gib', float('nan')),
                     ('mem_available_gib', True), ('disk_free_gib', -1.0), ('balloon_present', None)):
            h = host()
            h[k] = v
            self.assertEqual(self.admit(h=h)['status'], hc.NOT_VERIFIED, (k, v))
        h = host()
        del h['disk_free_gib']
        self.assertEqual(self.admit(h=h)['status'], hc.NOT_VERIFIED)

    def test_requests_are_required_because_they_are_the_only_bound(self):
        for kw in ({'requested_memory_mib': None}, {'requested_cpu_milli': None}, {'requested_memory_mib': 0},
                   {'requested_cpu_milli': 0}, {'requested_memory_mib': -5}):
            self.assertEqual(self.admit(**kw)['status'], hc.NOT_VERIFIED, kw)
        self.assertEqual(hc.max_services(self.policy, self.store, host=host()), 0, 'no world size is advertised from a record')

    def test_a_balloon_of_unknown_size_still_needs_the_explicit_acceptance(self):
        a = self.admit(h=host(balloon=True))
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('balloon', a['reason'])
        a = self.admit(h=host(balloon=True), accept_balloon_risk=True)
        self.assertEqual((a['status'], a['risk']), (hc.VERIFIED, 'BALLOON_ABORT_RISK_ACCEPTED'))

    def test_a_larger_world_than_the_record_covers_is_refused(self):
        self.assertEqual(self.admit(services=24)['status'], hc.VERIFIED)
        self.assertEqual(self.admit(services=25)['status'], hc.REFUSED)
        self.assertEqual(self.admit(services=0)['status'], hc.REFUSED)

    def test_the_preflight_check_reports_the_same_refusals(self):
        shutil.rmtree(os.path.join(self.store, hc.BOOTSTRAP_DIR))
        hc.bootstrap(self.store, self.policy, 'operator', 24)     # the preflight reads the real clock
        rc, req = {'min_running_containers': 24}, (11 * 1024, 6000)
        ok = preflight.check_host_capacity(rc, self.policy, self.store, host=host(avail=60.0), requests=req)
        self.assertEqual((ok['status'], ok['evidence']['world_projected_gib']), ('VERIFIED', 11.0), ok)
        low = preflight.check_host_capacity(rc, self.policy, self.store, host=host(avail=60.0, disk=13.0), requests=req)
        self.assertEqual(low['status'], 'REFUSED', low)
        self.assertIn('disk free', low['detail'])
        gate = preflight.check_host_capacity(rc, self.policy, self.store, host=host(avail=30.0), requests=req)
        self.assertEqual(gate['status'], 'REFUSED', 'the host-gate memory floor of the preflight is untouched')
        self.assertIn('host-gate floor', gate['detail'])

    def test_the_host_gate_is_untouched_by_a_record(self):
        clock = iter(range(0, 100000, 30))
        g = hc.host_gate(self.policy, probe_fn=lambda: host(avail=60.0, disk=13.0), sleep=lambda s: None,
                         clock=lambda: next(clock))
        self.assertEqual(g['status'], hc.REFUSED)
        self.assertIn('disk free', g['reason'])


class PublicDiskFloor(Base):
    """The host-gate disk floor a newly derived candidate profile proposes (6 GiB), at each place that enforces it."""
    ENV = {'cluster': {'uid': '99999999-0000-4000-8000-000000000001', 'kubernetes_version': 'v1.34.0', 'node_count': 3},
           'context': 'kind-public'}

    def setUp(self):
        super().setUp()
        self.policy = safety_policy.candidate_policy(self.ENV, {'mem_total_gib': 31.3, 'disk_total_gib': 193.0})
        self.lim = safety_policy.effective_limits(self.policy)['limits']

    def gate(self, disk):
        clock = iter(range(0, 100000, 60))
        return hc.host_gate(self.policy, probe_fn=lambda: host(avail=60.0, disk=disk), sleep=lambda s: None, clock=lambda: next(clock))

    def test_a_derived_candidate_proposes_six_and_says_where_it_comes_from(self):
        e = self.policy['limits']['host_gate']['disk_free_min_gib']
        self.assertEqual((e['value'], e['provenance'], safety_policy.HOST_GATE_DISK_FREE_MIN_GIB), (6, 'DECLARED', 6))
        self.assertIn('guard', e['source'])
        self.assertEqual(safety_policy.validate(self.policy), [])
        self.assertEqual(self.policy['status'], 'CANDIDATE', 'deriving it adopts nothing')
        for disk in (40.0, 193.0, 2000.0):
            p = safety_policy.candidate_policy(self.ENV, {'mem_total_gib': 31.3, 'disk_total_gib': disk})
            self.assertEqual(p['limits']['host_gate']['disk_free_min_gib']['value'], 6, 'no longer a share of the disk')

    def test_the_host_gate_rejects_five_and_accepts_six(self):
        five, six = self.gate(5.0), self.gate(6.0)
        self.assertEqual(five['status'], hc.REFUSED)
        self.assertIn('disk free 5.0 GiB < host-gate floor 6 GiB', five['reason'])
        self.assertEqual(six['status'], hc.VERIFIED, six['reason'])
        self.assertEqual(self.gate(5.99)['status'], hc.REFUSED)
        self.assertTrue(all(s['disk_free_gib'] == 6.0 for s in six['samples']), 'the measured value is what was judged')

    def test_first_world_admission_rejects_five_and_accepts_six(self):
        self.write()
        self.assertEqual(self.admit(h=host(disk=6.0))['status'], hc.VERIFIED)
        a = self.admit(h=host(disk=5.0))
        self.assertEqual(a['status'], hc.REFUSED)
        self.assertIn('disk free 5.0 GiB is below the host-gate floor 6 GiB', a['reason'])

    def test_the_other_floors_of_the_candidate_are_unchanged(self):
        ref = safety_policy.effective_limits(safety_policy.current_environment_policy())['limits']
        self.assertEqual(self.lim['guard.floors.disk_free_min_gib'], 12, 'the guard disk floor is not this floor')
        self.assertEqual(self.lim['guard.floors.mem_available_min_gib'], 4)
        self.assertEqual(self.lim['host_gate.mem_available_min_gib'], 25)
        self.assertEqual(self.lim['host_gate.balloon_kb_max'], 0)
        same = [k for k in ref if k.startswith('guard.ceilings.') or k.startswith('wallclock.')]
        self.assertTrue(same and all(self.lim[k] == ref[k] for k in same))
        cmp = safety_policy.compare(self.policy, safety_policy.current_environment_policy())
        self.assertEqual(cmp['host_gate.disk_free_min_gib'], 'WEAKER', 'and it is reported as weaker than the reference')

    def test_the_preflight_still_holds_the_guard_disk_floor_between_six_and_twelve(self):
        # The preflight measures the disk itself (os.statvfs). 6 GiB passes the host-gate floor and not the guard floor.
        real = os.statvfs

        class Disk:
            def __init__(self, gib):
                self.f_frsize, self.f_bavail = 4096, int(gib * 2 ** 30 / 4096)
        real_mem = preflight.resources_mem_available_gib
        preflight.resources_mem_available_gib = lambda: 60.0
        try:
            got = {}
            for gib in (5, 6, 11, 12):
                preflight.os.statvfs = lambda path, gib=gib: Disk(gib)
                got[gib] = preflight.check_resources({}, self.policy, self.ENV)
        finally:
            preflight.os.statvfs, preflight.resources_mem_available_gib = real, real_mem
        self.assertEqual([got[g]['status'] for g in (5, 6, 11, 12)], ['REFUSED', 'REFUSED', 'REFUSED', 'VERIFIED'])
        self.assertIn('host disk 5.0 GiB < 6 GiB', got[5]['detail'])
        self.assertNotIn('host disk', got[6]['detail'])
        self.assertIn('guard disk floor 6.0 GiB < 12 GiB', got[6]['detail'])

    def test_a_request_cannot_lower_the_floor_of_an_adopted_profile(self):
        ref = safety_policy.current_environment_policy()          # an adopted profile with a higher floor
        with self.assertRaises(safety_policy.PolicyRefused):
            safety_policy.effective_limits(ref, {'host_gate.disk_free_min_gib': 6})
        with self.assertRaises(safety_policy.PolicyRefused):
            safety_policy.effective_limits(self.policy, {'host_gate.disk_free_min_gib': 5})
        self.assertEqual(safety_policy.effective_limits(self.policy, {'host_gate.disk_free_min_gib': 20})['limits']
                         ['host_gate.disk_free_min_gib'], 20, 'tightening stays possible')


class Binding(Base):
    def test_expiry(self):
        _, doc = self.write(ttl_s=3600)
        self.assertEqual(self.admit(now=T0 + 3599)['status'], hc.VERIFIED)
        a = self.admit(now=T0 + 3600)
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('expired', a['reason'])
        self.assertEqual(self.admit(now=T0 - 1)['status'], hc.NOT_VERIFIED, 'not before it was written')

    def test_the_validity_is_bounded(self):
        for ttl in (0, -1, hc.BOOTSTRAP_MAX_TTL_S + 1, 3600.5, True):
            with self.assertRaises(ValueError):
                self.write(ttl_s=ttl)
        self.forge(expires_at='2099-01-01T00:00:00Z')
        a = self.admit()
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('malformed', a['reason'])

    def test_another_cluster_is_refused(self):
        self.write()
        other = copy.deepcopy(self.policy)
        other['environment']['cluster_uid'] = '11111111-2222-4333-8444-555555555555'
        a = self.admit(policy=other)
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('cluster', a['reason'])

    def test_another_safety_profile_is_refused(self):
        self.write()
        other = copy.deepcopy(self.policy)
        other['policy_id'] = 'ENV-OTHER'
        self.assertEqual(self.admit(policy=other)['status'], hc.NOT_VERIFIED)
        looser = copy.deepcopy(self.policy)
        looser['note'] = 'a profile with other bytes'
        self.assertNotEqual(safety_policy.policy_sha256(looser), safety_policy.policy_sha256(self.policy))
        self.assertEqual(self.admit(policy=looser)['status'], hc.NOT_VERIFIED)

    def test_a_policy_without_a_cluster_binding_binds_no_record(self):
        _, doc = self.write()
        other = copy.deepcopy(self.policy)
        other['environment'] = {}
        self.assertTrue(any('cluster' in w for w in hc.bootstrap_problems(doc, other, self.store, T0 + 60)))
        with self.assertRaises(ValueError):
            hc.bootstrap(tempfile.mkdtemp(dir=self.store), other, 'operator', 24, now=T0)

    def test_dead_after_the_first_run_that_left_a_measurement(self):
        self.write()
        self.assertEqual(self.admit()['status'], hc.VERIFIED)
        hc.record_diagnostic(self.store, {'episode_id': 'EP-1', 'services': 22}, 'guard outcome ABORTED')
        a = self.admit()
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('EP-1.json', a['reason'])

    def test_a_new_decision_after_a_failed_first_run_names_what_it_has_seen(self):
        self.write(ttl_s=3600)
        hc.record_diagnostic(self.store, {'episode_id': 'EP-1', 'services': 22}, 'guard outcome ABORTED')
        with self.assertRaises(ValueError):
            self.write(now=T0 + 600)             # the first record has not expired: a second would be ambiguous
        _, doc = self.write(now=T0 + 3600)
        self.assertEqual(doc['prior_diagnostics'], ['EP-1.json'])
        self.assertEqual(self.admit(now=T0 + 3700)['status'], hc.VERIFIED)
        hc.record_diagnostic(self.store, {'episode_id': 'EP-2', 'services': 22}, 'cleanup DIRTY')
        self.assertEqual(self.admit(now=T0 + 3800)['status'], hc.NOT_VERIFIED)


class Established(Base):
    """A store with a capacity history is judged by its calibration only, exactly as before."""

    def calibrate(self, per=0.1409):
        hc.record_calibration(self.store, {'episode_id': 'EP-CAL', 'services': 22, 'requested_memory_mib': 0,
                                           'per_service_peak_gib': per, 'world_peak_gib': per * 22, 'excursions': []})

    def test_the_record_cannot_be_written_for_a_calibrated_store(self):
        self.calibrate()
        with self.assertRaises(ValueError):
            self.write()

    def test_a_record_left_in_a_calibrated_store_changes_no_verdict(self):
        self.calibrate()
        cases = [dict(services=22, h=host()), dict(services=22, h=host(avail=5.0)), dict(services=22, h=host(disk=1.0)),
                 dict(services=60, h=host()), dict(services=22, h=host(balloon=True)), dict(services=22, h=host(cpus=2))]
        before = [self.admit(**c) for c in cases]
        self.forge()                                         # a well-formed record in force
        self.forge(name='BOOTSTRAP-BAD.json', drop=('operator',))   # and a malformed one
        self.assertEqual([self.admit(**c) for c in cases], before)
        self.assertTrue(all('basis' not in a and 'bootstrap' not in a for a in before))
        self.assertEqual(before[2]['status'], hc.VERIFIED, 'the calibrated path has no disk term: the host gate holds it')

    def test_a_quarantined_calibration_does_not_reopen_the_first_world_path(self):
        self.forge()
        self.assertEqual(self.admit()['status'], hc.VERIFIED)
        self.calibrate()
        hc.quarantine(self.store, 'EP-CAL', 'measured under a balloon excursion')
        a = self.admit()
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertNotIn('basis', a)


class Malformed(Base):
    def refused(self, why):
        a = self.admit()
        self.assertEqual(a['status'], hc.NOT_VERIFIED, a)
        self.assertIn(why, a['reason'])

    def test_each_missing_field_is_refused(self):
        for k in sorted(hc.BOOTSTRAP_KEYS - {'content_sha256'}):
            shutil.rmtree(os.path.join(self.store, hc.BOOTSTRAP_DIR), True)
            self.forge(drop=(k,))
            self.refused('malformed')

    def test_an_unknown_field_is_refused(self):
        self.forge(accept_insufficient_memory=True)
        self.refused('malformed')

    def test_bad_values_are_refused(self):
        for change in ({'statement': 'I accept everything'}, {'operator': ''}, {'operator': '  '}, {'cluster_uid': ''},
                       {'policy_sha256': 'abc'}, {'services_max': 0}, {'services_max': '24'}, {'services_max': True},
                       {'services_max': 24.0}, {'created_at': '2026-11-29'}, {'expires_at': 'tomorrow'},
                       {'prior_diagnostics': None}, {'prior_diagnostics': ['b', 'a']}, {'schema': 'other'}):
            shutil.rmtree(os.path.join(self.store, hc.BOOTSTRAP_DIR), True)
            self.forge(**change)
            self.refused('malformed')

    def test_an_edited_record_is_refused(self):
        doc = self.forge()
        p = os.path.join(self.store, hc.BOOTSTRAP_DIR, 'BOOTSTRAP-X.json')
        doc['services_max'] = 500
        with open(p, 'w') as f:
            json.dump(doc, f)
        self.refused('content_sha256')

    def test_unreadable_records_are_refused(self):
        d = os.path.join(self.store, hc.BOOTSTRAP_DIR)
        os.makedirs(d)
        for body in ('', '{', '[]', 'null'):
            with open(os.path.join(d, 'BOOTSTRAP-X.json'), 'w') as f:
                f.write(body)
            self.assertEqual(self.admit()['status'], hc.NOT_VERIFIED, body)
        os.unlink(os.path.join(d, 'BOOTSTRAP-X.json'))
        os.mkdir(os.path.join(d, 'BOOTSTRAP-DIR.json'))
        self.refused('cannot be read')

    def test_a_link_to_a_record_is_refused(self):
        self.forge()
        d = os.path.join(self.store, hc.BOOTSTRAP_DIR)
        os.rename(os.path.join(d, 'BOOTSTRAP-X.json'), os.path.join(self.store, 'elsewhere.json'))
        os.symlink(os.path.join(self.store, 'elsewhere.json'), os.path.join(d, 'BOOTSTRAP-X.json'))
        self.refused('cannot be read')

    def test_a_malformed_record_beside_a_valid_one_is_refused(self):
        self.forge()
        self.assertEqual(self.admit()['status'], hc.VERIFIED)
        self.forge(name='BOOTSTRAP-Y.json', drop=('operator',))
        self.refused('malformed')

    def test_two_records_in_force_are_ambiguous(self):
        self.forge()
        self.forge(name='BOOTSTRAP-Y.json', services_max=200)
        self.refused('ambiguous')

    def test_a_record_for_another_cluster_beside_a_valid_one_is_refused(self):
        self.forge()
        self.forge(name='BOOTSTRAP-Y.json', cluster_uid='11111111-2222-4333-8444-555555555555')
        self.refused('not in force')

    def test_an_error_inside_the_check_admits_nothing(self):
        self.forge()
        real = hc.load_bootstrap
        hc.load_bootstrap = lambda *a, **k: (_ for _ in ()).throw(RuntimeError('boom'))
        try:
            self.refused('could not be evaluated')
        finally:
            hc.load_bootstrap = real


class Command(Base):
    def run_cli(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            try:
                rc = hc.main(list(argv))
            except SystemExit as e:
                rc = e.code
        return rc, out.getvalue(), err.getvalue()

    def policy_file(self, **change):
        p = os.path.join(self.store, 'POLICY.json')
        with open(p, 'w') as f:
            json.dump(dict(self.policy, **change), f)
        return p

    def test_the_command_writes_one_record_and_needs_the_exact_statement(self):
        args = ['bootstrap', '--store', self.store, '--policy', self.policy_file(), '--operator', 'operator', '--services-max', '24']
        rc, out, err = self.run_cli(*args)
        self.assertEqual(rc, 2, 'no statement')
        rc, out, err = self.run_cli(*args, '--i-state', 'yes')
        self.assertEqual(rc, 2)
        self.assertEqual(os.listdir(self.store), ['POLICY.json'], 'nothing written on a refusal')
        rc, out, err = self.run_cli(*args, '--i-state', hc.BOOTSTRAP_STATEMENT)
        self.assertEqual(rc, 0, err)
        rec = json.loads(out)
        self.assertEqual(rec['sha256'], common.sha256_file(rec['record']))
        self.assertEqual(hc.admit(22, self.policy, self.store, host=host(), **WORLD)['status'], hc.VERIFIED)
        rc, out, err = self.run_cli(*args, '--i-state', hc.BOOTSTRAP_STATEMENT)
        self.assertEqual(rc, 2, 'a second record while the first is in force')
        self.assertIn('ambiguous', err)

    def test_the_command_refuses_a_policy_that_is_not_adopted_and_a_long_validity(self):
        base = ['bootstrap', '--store', self.store, '--operator', 'operator', '--services-max', '24', '--i-state', hc.BOOTSTRAP_STATEMENT]
        rc, _, err = self.run_cli(*base, '--policy', self.policy_file(status='CANDIDATE'))
        self.assertEqual(rc, 2)
        self.assertIn('not ADOPTED', err)
        rc, _, err = self.run_cli(*base, '--policy', self.policy_file(), '--ttl-hours', '25')
        self.assertEqual(rc, 2)
        rc, _, err = self.run_cli(*base, '--policy', os.path.join(self.store, 'absent.json'))
        self.assertEqual(rc, 2)
        self.assertFalse(os.path.exists(os.path.join(self.store, hc.BOOTSTRAP_DIR)))


class HiddenTemporaries(Base):
    """A writer killed before or after the link leaves its hidden temporary file `.<name>.<pid>.<random>.tmp` beside the
    record (common.write_bytes_once). It is never read as a record: not as a first-world record and not as a measurement."""

    def leftover(self, rel, name, data):
        d = os.path.join(self.store, rel)
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, '.%s.4242.deadbeef.tmp' % name), 'w') as f:
            f.write(data)

    def test_a_record_that_was_never_published_admits_nothing(self):
        path, _ = self.write()
        data = common.read_text(path)
        os.unlink(path)                                      # killed before the link: only the complete temporary is left
        self.leftover(hc.BOOTSTRAP_DIR, os.path.basename(path), data)
        a = self.admit()
        self.assertEqual(a['status'], hc.NOT_VERIFIED)
        self.assertIn('no first-world bootstrap record', a['reason'])

    def test_a_leftover_beside_the_published_record_changes_nothing(self):
        path, _ = self.write()
        for data in (common.read_text(path), '{"schema": '):  # complete (killed after the link) or partial (killed while writing)
            with self.subTest(complete=data != '{"schema": '):
                self.leftover(hc.BOOTSTRAP_DIR, os.path.basename(path), data)
                self.assertEqual(self.admit()['status'], hc.VERIFIED)

    def test_a_partial_leftover_does_not_stop_a_record_from_being_written(self):
        self.leftover(hc.BOOTSTRAP_DIR, 'BOOTSTRAP-20261118T110640Z.json', '{"schema": ')
        path, _ = self.write()
        self.assertEqual(self.admit()['status'], hc.VERIFIED, os.path.basename(path))

    def test_a_leftover_measurement_is_not_a_measurement(self):
        self.leftover(hc.DIAGNOSTIC_DIR, 'EP-1.json', '{}')
        _, doc = self.write()
        self.assertEqual(doc['prior_diagnostics'], [])
        self.assertEqual(self.admit()['status'], hc.VERIFIED)
        self.leftover(hc.DIAGNOSTIC_DIR, 'EP-2.json', '{}')  # left after the record was written: still no measurement
        self.assertEqual(self.admit()['status'], hc.VERIFIED)


class OneLaunch(Base):
    """A first-world record admits at most ONE launch. The runner GO records its use (record_bootstrap_use: write-once, so
    of several concurrent uses exactly one succeeds); from then on the record admits no world and every further use, by a
    resumed or repeated campaign too, is refused. A store with a calibration takes the normal path and records nothing."""

    def use(self, episode='EP-1', now=T0 + 60):
        return hc.record_bootstrap_use(self.store, self.policy, '/runs/%s/PLAN.json' % episode, episode, now=now)

    def test_the_record_admits_one_launch(self):
        self.write()
        self.assertEqual(self.admit()['status'], hc.VERIFIED)
        used = self.use()
        self.assertTrue(os.path.isfile(used['path']))
        self.assertEqual(common.read_json(used['path'])['episode_id'], 'EP-1')
        a = self.admit(now=T0 + 120)
        self.assertEqual(a['status'], hc.NOT_VERIFIED, 'after its one launch the record admits no world')
        self.assertIn('one launch', a['reason'])
        with self.assertRaisesRegex(ValueError, 'one launch'):
            self.use('EP-2', now=T0 + 120)

    def test_a_use_by_a_process_that_saw_the_record_unused_still_fails_after_another_use(self):
        self.write()
        stale = hc.load_bootstrap(self.store, self.policy, T0 + 60)  # what a concurrent process saw before the other use
        self.use('EP-1')
        first = common.read_text(os.path.join(self.store, hc.BOOTSTRAP_USE_DIR, os.listdir(os.path.join(self.store, hc.BOOTSTRAP_USE_DIR))[0]))
        with mock.patch.object(hc, 'load_bootstrap', return_value=stale), self.assertRaises(FileExistsError):
            self.use('EP-2')
        self.assertIn('EP-1', first)
        self.assertEqual(len(os.listdir(os.path.join(self.store, hc.BOOTSTRAP_USE_DIR))), 1, 'the one use is never replaced')

    def test_a_calibrated_store_takes_the_normal_path_and_records_no_use(self):
        self.write()
        hc.record_calibration(self.store, {'episode_id': 'EP-CAL', 'services': 22, 'requested_memory_mib': 0,
                                           'per_service_peak_gib': 0.1409, 'world_peak_gib': 0.1409 * 22, 'excursions': []})
        self.assertIsNone(self.use())
        self.assertFalse(os.path.exists(os.path.join(self.store, hc.BOOTSTRAP_USE_DIR)))
        a = self.admit()
        self.assertEqual((a['status'], 'basis' in a), (hc.VERIFIED, False), 'admitted by the calibration, as before')

    def test_a_store_that_has_records_but_none_in_force_refuses_the_go(self):
        self.write(ttl_s=3600)
        with self.assertRaisesRegex(ValueError, 'expired'):
            self.use(now=T0 + 3600)                          # expired since the preflight
        self.assertIsNone(hc.record_bootstrap_use(tempfile.mkdtemp(dir=self.store), self.policy, 'p', 'EP-1', now=T0),
                          'a store without records leaves the GO to the preflight, as before')

    def test_the_measured_run_still_ends_it_and_a_diagnostic_is_not_a_calibration(self):
        self.write()
        self.use()
        hc.record_diagnostic(self.store, {'episode_id': 'EP-1', 'services': 22}, 'guard outcome ABORTED')
        self.assertEqual(self.admit(now=T0 + 120)['status'], hc.NOT_VERIFIED, 'a diagnostic-only measurement admits nothing')
        self.assertFalse(hc.has_history(self.store))


class TheRunnerGoUsesTheRecordOnce(rg.GoFixture):
    """At the runner GO (factory_episode.authorize_runner, under the store's seed lock): the first launch on a first-world
    record records its use; every further GO on that record is refused, whatever plan, seed or process asks for it."""

    def second(self, name='go2', n=9):
        seed = fr.SEED + n
        spec = dict(self.spec, seed=seed)
        _, plan = self.factory_plan(name, spec=spec, episode_id=fr.EP[:-4] + '%04d' % n, episode_seed=seed)
        a = dict(am.auth(spec), operator='operator.alice (SYNTHETIC)', approved_at='2026-11-11T00:00:00Z', expires_at=rg.FUTURE)
        adm = admission.admit(self.e, self.p, spec, a, None, mode='FACTORY', safety_policy_record=self.policy, safety_store=self.store,
                              launch=self.factory_launch(plan), approved_root=self.root, store=self.root)
        return lambda: fe.authorize_runner(self.plan_path(plan), spec, self.e, a, adm, self.policy, self.store), plan

    def test_one_launch_then_every_further_go_is_refused(self):
        hc.bootstrap(self.store, self.policy, 'operator', 24)
        go = common.read_json(self.authorize(self.authz(expires_at=rg.FUTURE)))
        self.assertTrue(os.path.isfile(go['first_world_use']['path']), 'the first GO records the use')
        authorize2, plan2 = self.second()
        with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'first-world'):
            authorize2()
        self.assertFalse(os.path.lexists(os.path.join(plan2['run_dir'], fe.OPERATOR_GO)), 'no second GO: nothing started')

    def test_concurrent_gos_on_one_record_launch_at_most_one(self):
        hc.bootstrap(self.store, self.policy, 'operator', 24)
        attempts = [lambda: self.authorize(self.authz(expires_at=rg.FUTURE))] + [self.second('go%d' % n, n)[0] for n in (2, 3, 4)]
        kids = []
        for go in attempts:
            pid = os.fork()
            if pid == 0:
                try:
                    go()
                    os._exit(0)
                except BaseException:   # noqa: BLE001
                    os._exit(1)
            kids.append(pid)
        codes = [os.waitpid(k, 0)[1] for k in kids]
        self.assertEqual(sum(1 for c in codes if c == 0), 1, 'one GO on the record, whichever process came first')

    def test_a_calibrated_store_launches_as_before(self):
        hc.bootstrap(self.store, self.policy, 'operator', 24)
        hc.record_calibration(self.store, {'episode_id': 'EP-CAL', 'services': 22, 'requested_memory_mib': 0,
                                           'per_service_peak_gib': 0.1409, 'world_peak_gib': 0.1409 * 22, 'excursions': []})
        go = common.read_json(self.authorize(self.authz(expires_at=rg.FUTURE)))
        self.assertNotIn('first_world_use', go)
        self.assertEqual(os.path.basename(self.second()[0]()), fe.OPERATOR_GO, 'a calibrated store has no one-launch limit')


if __name__ == '__main__':
    unittest.main()
