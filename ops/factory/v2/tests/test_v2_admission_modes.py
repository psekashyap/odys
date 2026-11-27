"""Focused offline tests for P2A mode-aware admission and the P2B FACTORY execution-safety boundary
(admission.admit(mode=...), admission.mode_decision, admission.execution_safety, cli admit --mode / --safety-policy).
Fixtures are the existing offline ones in test_v2_core (no cluster, no network). An adopted safety-policy store is built in a
temporary directory and verified by the real safety_policy.live_admissible (its V2 root constant is pointed at that directory).

  python3 -I -B ops/factory/v2/tests/test_v2_admission_modes.py
"""
import contextlib
import copy
import io
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import admission, cli, common, safety_policy  # noqa: E402
import test_v2_core as core  # noqa: E402

GI = 1 << 30
CONTRACT = {'id': 'V2-SC-1', 'families': ['F06', 'F02', 'F01'], 'compound': {'sequential': True}}


def auth(s):
    return {'status': 'ADOPTED', 'spec_sha256': core.specmod.spec_sha256(s), 'cluster_uid': 'uid-1', 'seeds': [s['seed']]}


def step(family='F06', **kw):
    st = {'step_id': 'a', 'family': family, 'target': {'selector': {'name': 'svc-001'}, 'runtime_control': True},
          'params': {}, 'start': {'at_s': 0}, 'duration_s': 240, 'cleanup': {'mandatory': True}}
    st.update(kw)
    return st


class _Fixture(unittest.TestCase):
    """Shared offline fixture (no tests of its own)."""

    def setUp(self):
        self.e, self.p = core.env(), core.small_profile()
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name   # an approved root with no lift record: F01/F02/F03 holds stand

    def tearDown(self):
        self.tmp.cleanup()

    def spec(self, steps=None, env=None, prof=None, remediation=True):
        return core.mk_spec(env or self.e, prof or self.p, steps, mode=remediation)

    def admit(self, s, mode, env=None, prof=None, authorization='auto', contract=CONTRACT, **kw):
        a = auth(s) if authorization == 'auto' else authorization
        kw.setdefault('approved_root', self.root)
        kw.setdefault('store', self.root)
        return admission.admit(env or self.e, prof or self.p, s, a, contract, mode=mode, **kw)

    def both(self, s, **kw):
        return {m: self.admit(s, m, **kw) for m in admission.MODES}

    def assert_blocked_both(self, s, want_class, want_category, **kw):
        legacy = self.admit(s, None, **kw)
        self.assertEqual(legacy['verdict'], want_class)
        for m, r in self.both(s, **kw).items():
            d = r['mode_decision']
            if m == 'QUALIFY':
                self.assertEqual(d['execution_admission'], want_class, (m, d['blocking_causes']))
            else:   # P2B: unverified execution safety also blocks FACTORY; the original blocker must still be listed
                self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE')
            self.assertIn(want_category, d['blockers_by_category'], m)
            self.assertTrue(any(b['class'] == want_class for b in d['blocking_causes']), (m, d['blocking_causes']))
            self.assertEqual(r['verdict'], legacy['verdict'], 'verdict keeps its legacy meaning in every mode')
        return legacy


class ModeTests(_Fixture):
    # ---- legacy / QUALIFY unchanged
    def test_legacy_record_has_no_mode_decision(self):
        s = self.spec()
        r = self.admit(s, None)
        self.assertNotIn('mode_decision', r)
        self.assertEqual(r['verdict'], 'ADMISSIBLE', r['causes'])
        self.assertEqual(admission.admit(self.e, self.p, s, auth(s), CONTRACT)['verdict'], 'ADMISSIBLE')

    def test_qualify_equals_legacy_across_scenarios(self):
        s = self.spec()
        busy = core.env(extra_ns=('arena-ep-9',))
        big = copy.deepcopy(self.p)
        big['resource_envelope']['memory_bytes'] = 500 * GI
        scenarios = [
            (s, {}), (s, {'authorization': None}), (s, {'contract': {'id': 'x', 'families': []}}), (s, {'contract': None}),
            (self.spec(env=busy), {'env': busy}), (self.spec(prof=big), {'prof': big}),
            (s, {'writer_state': {'stop': 'operator STOP'}}), (s, {'baseline': {'status': 'MISSING', 'reason': 'gap'}}),
        ]
        for sp, kw in scenarios:
            legacy = self.admit(sp, None, **kw)
            q = self.admit(sp, 'QUALIFY', **kw)
            self.assertEqual(q['verdict'], legacy['verdict'])
            self.assertEqual(q['causes'], legacy['causes'])
            d = q['mode_decision']
            self.assertEqual(d['execution_admission'], legacy['verdict'], kw)
            self.assertEqual(len(d['blocking_causes']), len(legacy['causes']), 'QUALIFY waives nothing')
            self.assertEqual(d['scientific_findings'], [])
            self.assertEqual(d['research_only_allowlist'], [])
            self.assertTrue(common.verify_stamp(q))

    def test_qualify_reports_scientific_requirements(self):
        s = self.spec()
        self.assertEqual(self.admit(s, 'QUALIFY')['mode_decision']['scientific_qualification'], 'ADMISSION_REQUIREMENTS_MET')
        d = self.admit(s, 'QUALIFY', contract=None)['mode_decision']
        self.assertEqual((d['execution_admission'], d['scientific_qualification']),
                         ('SCIENTIFICALLY_UNSUPPORTED', 'ADMISSION_REQUIREMENTS_NOT_MET'))

    # ---- research-only vs safety
    def test_research_only_contract_gap_is_a_factory_finding(self):
        s = self.spec()
        for contract in (None, {'id': 'other', 'families': ['F01']}):
            r = self.admit(s, 'FACTORY', contract=contract)
            d = r['mode_decision']
            self.assertEqual(r['verdict'], 'SCIENTIFICALLY_UNSUPPORTED', 'lifecycle still sees the legacy verdict')
            # P2B: the waiver alone never admits; only the execution-safety prerequisites block
            self.assertEqual(d['execution_admission'], 'INADMISSIBLE')
            self.assertEqual([b['check'] for b in d['blocking_causes']],
                             ['execution_safety.' + k for k in admission.EXECUTION_SAFETY_PREREQUISITES])
            self.assertEqual([f['check'] for f in d['scientific_findings']], ['contract.family'])
            f = d['scientific_findings'][0]
            self.assertEqual((f['category'], f['blocking'], f['class']), ('RESEARCH_ONLY', False, 'SCIENTIFICALLY_UNSUPPORTED'))
            self.assertIn('FACTORY does not require research qualification', f['basis'])
            self.assertEqual(d['scientific_qualification'], 'NOT_CLAIMED')
            self.assertFalse(d['consumed_by_lifecycle'])
            self.assertTrue(common.verify_stamp(r))

    def test_findings_and_safety_are_reported_separately(self):
        s = self.spec()
        d = self.admit(s, 'FACTORY', contract=None, writer_state={'held': True, 'holder': 'pid 42'})['mode_decision']
        self.assertEqual(d['execution_admission'], 'INADMISSIBLE')
        self.assertIn('single_writer', [b['check'] for b in d['blockers_by_category']['SAFETY']])
        self.assertEqual([f['check'] for f in d['scientific_findings']], ['contract.family'])

    def test_allowlist_is_exact_check_ids_not_classes(self):
        self.assertEqual(set(admission.FACTORY_RESEARCH_ONLY_CHECKS), {'contract.family', 'contract.compound'})
        self.assertFalse(set(admission.FACTORY_RESEARCH_ONLY_CHECKS) & set(admission.VERDICTS))
        d = admission.mode_decision([{'class': 'SCIENTIFICALLY_UNSUPPORTED', 'check': 'contract.something_new',
                                      'detail': 'x', 'evidence': None}], 'SCIENTIFICALLY_UNSUPPORTED', 'FACTORY')
        self.assertEqual([b['check'] for b in d['blocking_causes'] if b['category'] == 'SCIENTIFIC'], ['contract.something_new'],
                         'an unlisted scientific check still blocks')
        self.assertEqual(d['scientific_findings'], [])

    def test_compound_evaluator_is_research_only_and_baseline_stays_blocking_in_factory(self):
        # Readiness sweep: a missing compound evaluator is scientific qualification; QUALIFY blocks, FACTORY records it.
        st = step()
        comp = self.spec([st, dict(st, step_id='b', target={'selector': {'name': 'svc-002'}})])
        q = self.admit(comp, 'QUALIFY', contract=dict(CONTRACT, compound={}))['mode_decision']
        self.assertIn('contract.compound', [b['check'] for b in q['blocking_causes']])
        d = self.admit(comp, 'FACTORY', contract=dict(CONTRACT, compound={}))['mode_decision']
        self.assertNotIn('contract.compound', [b['check'] for b in d['blocking_causes']])
        self.assertIn('contract.compound', [x['check'] for x in d['scientific_findings']])
        self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE', 'execution safety is still not verified here')
        d = self.admit(self.spec(), 'FACTORY', baseline={'status': 'INVALID', 'reason': 'counter reset'})['mode_decision']
        self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE')
        self.assertEqual([b['check'] for b in d['blockers_by_category']['SCIENTIFIC']], ['baseline'])

    # ---- controls that block both modes
    def test_missing_authorization_blocks_both(self):
        s = self.spec()
        self.assert_blocked_both(s, 'AUTHORIZATION_REQUIRED', 'AUTHORIZATION', authorization=None)
        d = self.admit(s, 'FACTORY', authorization=None, contract=None)['mode_decision']
        self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE')
        self.assertIn('authorization', [b['check'] for b in d['blockers_by_category']['AUTHORIZATION']],
                      'a research waiver never lifts authorization')
        bad = dict(auth(s), status='DRAFT')
        self.assert_blocked_both(s, 'AUTHORIZATION_REQUIRED', 'AUTHORIZATION', authorization=bad)

    def test_resource_shortfall_blocks_both(self):
        big = copy.deepcopy(self.p)
        big['resource_envelope']['memory_bytes'] = 500 * GI
        self.assert_blocked_both(self.spec(prof=big), 'RESOURCE_BLOCKED', 'RESOURCE', prof=big)

    def test_active_experiment_stop_and_writer_lock_block_both(self):
        busy = core.env(extra_ns=('arena-ep-9',))
        self.assert_blocked_both(self.spec(env=busy), 'INADMISSIBLE', 'SAFETY', env=busy)
        s = self.spec()
        legacy = self.assert_blocked_both(s, 'INADMISSIBLE', 'SAFETY', writer_state={'stop': 'operator STOP'})
        self.assertIn('emergency_stop', [c['check'] for c in legacy['causes']])
        self.assert_blocked_both(s, 'INADMISSIBLE', 'SAFETY', writer_state={'held': True})

    def test_capability_and_remediation_ownership_block_both(self):
        s = self.spec([step('F07')])
        self.assert_blocked_both(s, 'CAPABILITY_MISSING', 'CAPABILITY', contract=dict(CONTRACT, families=['F07']))
        e = core.env()
        e = dict(e, autoscalers=[{'namespace': 'app', 'name': 'hpa', 'target': 'svc-001', 'min': 1, 'max': 3}])
        e = common.stamp({k: v for k, v in e.items() if k != 'content_sha256'})
        self.assert_blocked_both(self.spec(env=e), 'INADMISSIBLE', 'SAFETY', env=e)

    # ---- family holds and mechanism restrictions
    def test_unresolved_holds_block_qualify_and_only_hazards_block_factory(self):
        """Generalization mission: QUALIFY keeps every hold (B). FACTORY keeps the F02 traffic-risk hazard blocking and records
        the F01 visibility and F03 statistical holds as RESEARCH_ONLY findings; it still never admits without VERIFIED
        execution safety."""
        contract = dict(CONTRACT, families=['F01', 'F02', 'F03'])
        for fam, params in (('F01', {}), ('F02', {}), ('F03', {'error_ppm': 500000})):
            s = self.spec([step(fam, params=params)], remediation=False)
            q = self.admit(s, 'QUALIFY', contract=contract)['mode_decision']
            self.assertNotEqual(q['execution_admission'], 'ADMISSIBLE', fam)
            self.assertIn('a.hold.%s' % fam, [b['check'] for b in q['blockers_by_category']['AUTHORIZATION']])
            f = self.admit(s, 'FACTORY', contract=contract)['mode_decision']
            self.assertNotEqual(f['execution_admission'], 'ADMISSIBLE', (fam, 'no verified execution safety'))
            blocking = [b['check'] for b in f['blocking_causes']]
            findings = {x['check']: x for x in f['scientific_findings']}
            if fam == 'F02':
                self.assertIn('a.hold.F02', [b['check'] for b in f['blockers_by_category']['AUTHORIZATION']], 'F02 hazard')
                self.assertNotIn('a.hold.F02', findings)
            else:
                self.assertNotIn('a.hold.%s' % fam, blocking)
                self.assertEqual(findings['a.hold.%s' % fam]['category'], 'RESEARCH_ONLY')
                self.assertFalse(findings['a.hold.%s' % fam]['blocking'])
            self.assertTrue(all(b['check'].startswith('execution_safety.') or b['check'] == 'a.hold.F02' for b in f['blocking_causes']),
                            (fam, blocking))
        s = self.spec([step('F03', params={'error_ppm': 500000})], remediation=False)
        q = self.admit(s, 'QUALIFY', contract=dict(CONTRACT, families=['F03']))['mode_decision']
        self.assertIn('a.hold', [b['check'] for b in q['blockers_by_category']['SCIENTIFIC']], 'F03 RE-BLOCKED blocks QUALIFY')
        f = self.admit(s, 'FACTORY', contract=dict(CONTRACT, families=['F03']))['mode_decision']
        self.assertIn('a.hold', [x['check'] for x in f['scientific_findings']], 'F03 RE-BLOCKED is a FACTORY finding')

    def test_factory_research_only_allowlist_is_family_bound(self):
        """A hold suffix is research-only only for its own family: an F02 step reporting `.hold.F01` still blocks."""
        s = self.spec([step('F02')], remediation=False)
        fake = [admission._cause('AUTHORIZATION_REQUIRED', 'a.hold.F01', 'spoofed'),
                admission._cause('SCIENTIFICALLY_UNSUPPORTED', 'a.hold', 'spoofed')]
        d = admission.mode_decision(fake, 'AUTHORIZATION_REQUIRED', 'FACTORY', s)
        self.assertEqual(d['scientific_findings'], [])
        self.assertIn('a.hold.F01', [b['check'] for b in d['blocking_causes']])

    def test_f04_unqualified_mechanism_blocks_factory(self):
        e = core.env(techs=('postgres',))
        s = self.spec([step('F04', target={'selector': {'name': 'svc-000'}})], env=e, remediation=False)
        d = self.admit(s, 'FACTORY', env=e, contract=dict(CONTRACT, families=['F04']))['mode_decision']
        self.assertIn('a.qualification', [b['check'] for b in d['blockers_by_category']['SCIENTIFIC']])
        self.assertNotEqual(d['execution_admission'], 'ADMISSIBLE')
        # A declared qualification run is research: FACTORY refuses it, QUALIFY keeps its legacy behaviour.
        q = self.spec([step('F04', target={'selector': {'name': 'svc-000'}}, qualification_run=True)], env=e, remediation=False)
        df = self.admit(q, 'FACTORY', env=e, contract=dict(CONTRACT, families=['F04']))['mode_decision']
        self.assertIn('a.mode.qualification_run', [b['check'] for b in df['blockers_by_category']['SAFETY']])
        self.assertEqual(df['execution_admission'], 'INADMISSIBLE')
        legacy = self.admit(q, None, env=e, contract=dict(CONTRACT, families=['F04']))
        dq = self.admit(q, 'QUALIFY', env=e, contract=dict(CONTRACT, families=['F04']))['mode_decision']
        self.assertEqual(dq['execution_admission'], legacy['verdict'])
        self.assertNotIn('a.qualification', [c['check'] for c in legacy['causes']])

    # ---- fail closed and refusal of bad input
    def test_unknown_causes_fail_closed(self):
        for cause in ({'class': 'BRAND_NEW_CLASS', 'check': 'x', 'detail': 'd'}, {'check': 'contract.family', 'detail': 'd'},
                      {'class': None, 'check': 'contract.family'}):
            for m in admission.MODES:
                d = admission.mode_decision([cause], 'ADMISSIBLE', m)
                self.assertEqual(d['execution_admission'], 'INADMISSIBLE', (cause, m))
                self.assertEqual(d['blocking_causes'][0]['category'], 'UNCLASSIFIED')
                self.assertEqual(d['scientific_findings'], [])

    def test_invalid_mode_refused(self):
        s = self.spec()
        for bad in ('factory', 'AUTO', '', 'SHADOW', 1):
            with self.assertRaises(ValueError):
                self.admit(s, bad)
            with self.assertRaises(ValueError):
                admission.mode_decision([], 'ADMISSIBLE', bad)
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as e:
            cli.main(['admit', '--environment', 'e', '--profile', 'p', '--spec', 's', '--mode', 'factory'])
        self.assertEqual(e.exception.code, 2)

    def test_admit_mode_defaults_to_factory(self):
        s = self.spec()
        r = admission.admit_mode(self.e, self.p, s, authorization=auth(s), contract=None, approved_root=self.root, store=self.root)
        self.assertEqual(r['mode_decision']['mode'], 'FACTORY')
        self.assertEqual(admission.DEFAULT_MODE, 'FACTORY')

    def test_cli_admit_modes_and_legacy_exit_code(self):
        s = self.spec()
        with tempfile.TemporaryDirectory() as d:
            paths = {}
            for name, obj in (('env', self.e), ('profile', self.p), ('spec', s), ('auth', auth(s))):
                paths[name] = os.path.join(d, name + '.json')
                with open(paths[name], 'w') as f:
                    json.dump(obj, f)
            base = ['admit', '--environment', paths['env'], '--profile', paths['profile'], '--spec', paths['spec'],
                    '--authorization', paths['auth']]   # no --contract: only the research-only contract gap remains
            out = {}
            for extra in ([], ['--mode', 'FACTORY'], ['--mode', 'QUALIFY']):
                buf = io.StringIO()
                with contextlib.redirect_stdout(buf):
                    rc = cli.main(base + extra)
                out[tuple(extra)] = (rc, json.loads(buf.getvalue()))
        rc, r = out[()]
        self.assertEqual((rc, r['verdict']), (3, 'SCIENTIFICALLY_UNSUPPORTED'))
        self.assertNotIn('mode_decision', r, 'no --mode = the legacy record')
        rc, r = out[('--mode', 'FACTORY')]   # P2B: no safety evidence -> blocked, finding still visible
        self.assertEqual((rc, r['mode_decision']['execution_admission'], r['verdict']), (3, 'INADMISSIBLE', 'SCIENTIFICALLY_UNSUPPORTED'))
        self.assertEqual([f['check'] for f in r['mode_decision']['scientific_findings']], ['contract.family'])
        rc, r = out[('--mode', 'QUALIFY')]
        self.assertEqual((rc, r['mode_decision']['execution_admission']), (3, 'SCIENTIFICALLY_UNSUPPORTED'))



def adopted_policy(environment, root, declared=None, tamper=None):
    """An ADOPTED (RECORD) safety policy for `environment`, with its adoption, review and evidence files written under `root`
    exactly as safety_policy.live_admissible verifies them."""
    p = safety_policy.candidate_policy(environment, {'mem_total_gib': 64, 'disk_total_gib': 200}, declared)
    os.makedirs(os.path.join(root, 'approved'), exist_ok=True)
    os.makedirs(os.path.join(root, 'reports'), exist_ok=True)
    ev = os.path.join(root, 'reports', 'healthy-envelope-run.json')
    with open(ev, 'w') as f:
        json.dump({'guard_breaches': 0}, f)
    p['status'] = 'ADOPTED'
    p['validation'] = {'verdict': 'PASS', 'evidence': [{'path': 'reports/healthy-envelope-run.json', 'sha256': common.sha256_file(ev)}]}
    rv = os.path.join(root, 'reports', 'REVIEW-policy.md')
    with open(rv, 'w') as f:
        f.write('VERDICT: NO BLOCKER\n')
    rec = {'decision': 'ADOPT_SAFETY_POLICY', 'policy_sha256': safety_policy.policy_sha256(p),
           'review': {'path': 'reports/REVIEW-policy.md', 'sha256': common.sha256_file(rv)}}
    rp = os.path.join(root, 'approved', 'ADOPT-%s.json' % p['policy_id'])
    if os.path.exists(rp):   # D1: a second adoption in the same store replaces the 0444 record (non-root safe)
        os.chmod(rp, 0o644)
        os.remove(rp)
    with open(rp, 'w') as f:
        json.dump(rec, f)
    os.chmod(rp, 0o444)
    p['adoption'] = {'kind': 'RECORD', 'record': os.path.relpath(rp, root), 'sha256': common.sha256_file(rp)}
    if tamper:
        tamper(p)
    return p


class SafetyBoundaryTests(_Fixture):
    """P2B: FACTORY execution admission needs VERIFIED execution safety, derived only by the trusted verifier."""

    def setUp(self):
        super().setUp()
        self.store = os.path.join(self.root, 'v2store')
        self.root_patch = mock.patch.object(safety_policy, 'V2_ROOT', self.store)
        self.root_patch.start()

    def tearDown(self):
        self.root_patch.stop()
        super().tearDown()

    def statuses(self, d):
        return {p['id']: p['status'] for p in d['execution_safety']['prerequisites']}

    def factory(self, s, policy, store='auto', **kw):
        return self.admit(s, 'FACTORY', safety_policy_record=policy, safety_store=self.store if store == 'auto' else store,
                          **kw)['mode_decision']

    def test_waiver_alone_never_admits(self):
        d = self.factory(self.spec(), None, contract=None)
        self.assertEqual([f['check'] for f in d['scientific_findings']], ['contract.family'])
        self.assertEqual(d['execution_admission'], 'INADMISSIBLE')
        self.assertEqual(d['execution_safety']['verdict'], 'NOT_VERIFIED')
        self.assertEqual(set(self.statuses(d).values()), {'NOT_VERIFIED'})

    def test_verified_policy_is_derived_but_runtime_binding_still_blocks(self):
        pol = adopted_policy(self.e, self.store)
        d = self.factory(self.spec(), pol, contract=None)
        self.assertEqual(self.statuses(d), {'safety_policy': 'VERIFIED', 'runtime_guard_binding': 'NOT_VERIFIED',
                                            'step_wallclock': 'VERIFIED'})
        self.assertEqual(d['execution_safety']['verdict'], 'NOT_VERIFIED')
        self.assertEqual(d['execution_admission'], 'INADMISSIBLE')
        self.assertEqual([b['check'] for b in d['blocking_causes']], ['execution_safety.runtime_guard_binding'])
        self.assertEqual([f['check'] for f in d['scientific_findings']], ['contract.family'], 'findings stay visible')
        sp = [p for p in d['execution_safety']['prerequisites'] if p['id'] == 'safety_policy'][0]
        self.assertEqual(sp['evidence']['policy_sha256'], safety_policy.policy_sha256(pol))

    def test_invalid_or_unbound_policy_fails(self):
        s = self.spec()
        good = adopted_policy(self.e, self.store)
        cases = {
            'candidate': safety_policy.candidate_policy(self.e, {'mem_total_gib': 64}),
            'historical r3 by reference': safety_policy.current_environment_policy(),
            'caller boolean': {'safety_passed': True, 'status': 'ADOPTED'},
            'tampered limits': dict(good, limits=dict(good['limits'], guard=dict(good['limits']['guard'], ceilings=dict(
                good['limits']['guard']['ceilings'], ingress={'value': 999.0, 'provenance': 'DECLARED', 'source': 'x'})))),
            'bound to another cluster': adopted_policy(self.e, self.store,
                                                       tamper=lambda p: p['environment'].update(cluster_uid='uid-other')),
        }
        for name, pol in cases.items():
            d = self.factory(s, pol)
            self.assertEqual(self.statuses(d)['safety_policy'], 'FAILED', name)
            self.assertEqual(self.statuses(d)['step_wallclock'], 'NOT_VERIFIED', name)
            self.assertEqual(d['execution_admission'], 'INADMISSIBLE', name)
        d = self.factory(s, good, store=self.root)   # not the V2 store: the verifier refuses it
        self.assertEqual(self.statuses(d)['safety_policy'], 'FAILED')
        d = self.factory(s, good, store=None)
        self.assertEqual(self.statuses(d)['safety_policy'], 'NOT_VERIFIED')

    def test_policy_on_a_different_environment_fails(self):
        pol = adopted_policy(self.e, self.store)
        e3 = core.env(n_nodes=3)
        d = self.factory(self.spec(env=e3), pol, env=e3)
        self.assertEqual(self.statuses(d)['safety_policy'], 'FAILED')
        self.assertIn('node_count', [p for p in d['execution_safety']['prerequisites'] if p['id'] == 'safety_policy'][0]['detail'])

    def test_wallclock_over_policy_fails(self):
        pol = adopted_policy(self.e, self.store, {'wallclock.episode_max_s': {'value': 100, 'source': 'operator'}})
        d = self.factory(self.spec(), pol)
        self.assertEqual(self.statuses(d)['safety_policy'], 'VERIFIED')
        self.assertEqual(self.statuses(d)['step_wallclock'], 'FAILED')
        self.assertEqual(d['execution_safety']['verdict'], 'FAILED')

    def test_verifier_error_fails_closed(self):
        pol = adopted_policy(self.e, self.store)
        with mock.patch.object(safety_policy, 'live_admissible', side_effect=RuntimeError('boom')):
            d = self.factory(self.spec(), pol)
        self.assertEqual(self.statuses(d)['safety_policy'], 'FAILED')
        self.assertIn('fail closed', d['execution_safety']['prerequisites'][0]['detail'])

    def test_other_controls_still_block_with_verified_policy(self):
        pol = adopted_policy(self.e, self.store)
        s = self.spec()
        for kw, cat, check in (({'authorization': None}, 'AUTHORIZATION', 'authorization'),
                               ({'writer_state': {'stop': 'operator STOP'}}, 'SAFETY', 'emergency_stop'),
                               ({'writer_state': {'held': True}}, 'SAFETY', 'single_writer')):
            d = self.factory(s, pol, **kw)
            self.assertEqual(self.statuses(d)['safety_policy'], 'VERIFIED')
            self.assertIn(check, [b['check'] for b in d['blockers_by_category'][cat]], kw)
        busy = core.env(extra_ns=('arena-ep-9',))
        d = self.factory(self.spec(env=busy), adopted_policy(busy, self.store), env=busy)
        self.assertIn('single_writer', [b['check'] for b in d['blockers_by_category']['SAFETY']])
        big = copy.deepcopy(self.p)
        big['resource_envelope']['memory_bytes'] = 500 * GI
        d = self.factory(self.spec(prof=big), pol, prof=big)
        self.assertIn('RESOURCE', d['blockers_by_category'])
        h = self.spec([step('F02')], remediation=False)
        d = self.factory(h, pol, contract=dict(CONTRACT, families=['F02']))
        self.assertIn('a.hold.F02', [b['check'] for b in d['blockers_by_category']['AUTHORIZATION']])

    def test_public_projection_cannot_be_given_safety(self):
        d = admission.mode_decision([], 'ADMISSIBLE', 'FACTORY')
        self.assertEqual(d['execution_admission'], 'INADMISSIBLE')
        self.assertEqual(d['execution_safety']['verdict'], 'NOT_VERIFIED')
        with self.assertRaises(TypeError):
            admission.mode_decision([], 'ADMISSIBLE', 'FACTORY', None, {'verdict': 'VERIFIED'})

    def test_unknown_safety_states_fail_closed(self):
        ok = [{'id': k, 'status': 'VERIFIED'} for k in admission.EXECUTION_SAFETY_PREREQUISITES]
        P = admission._project
        self.assertEqual(P([], 'ADMISSIBLE', 'FACTORY', None, {'verdict': 'VERIFIED', 'prerequisites': ok})['execution_admission'],
                         'ADMISSIBLE', 'only when every prerequisite is VERIFIED')
        bad = {
            'unknown status': [dict(ok[0], status='MAYBE')] + ok[1:],
            'missing prerequisite': ok[1:],
            'unknown new prerequisite failing': ok + [{'id': 'new_check', 'status': 'FAILED'}],
            'unknown new prerequisite verified': ok + [{'id': 'new_check', 'status': 'VERIFIED'}],
        }
        for name, pre in bad.items():
            d = P([], 'ADMISSIBLE', 'FACTORY', None, {'verdict': 'VERIFIED', 'prerequisites': pre})
            self.assertEqual(d['execution_admission'], 'INADMISSIBLE', name)
        d = P([], 'ADMISSIBLE', 'FACTORY', None, {'verdict': 'NOT_VERIFIED', 'prerequisites': ok})
        self.assertEqual(d['execution_admission'], 'INADMISSIBLE', 'verdict must also be VERIFIED (invariant)')

    def test_qualify_and_legacy_ignore_safety_inputs(self):
        pol = adopted_policy(self.e, self.store)
        s = self.spec()
        base = self.admit(s, 'QUALIFY')
        q = self.admit(s, 'QUALIFY', safety_policy_record=pol, safety_store=self.store)
        self.assertNotIn('execution_safety', q['mode_decision'])
        self.assertEqual((q['verdict'], q['causes'], q['mode_decision']['execution_admission']),
                         (base['verdict'], base['causes'], base['mode_decision']['execution_admission']))
        legacy = self.admit(s, None, safety_policy_record=pol, safety_store=self.store)
        self.assertNotIn('mode_decision', legacy)
        self.assertEqual(legacy['verdict'], 'ADMISSIBLE')

    def test_cli_safety_flags(self):
        pol = adopted_policy(self.e, self.store)
        s = self.spec()
        with tempfile.TemporaryDirectory() as d:
            paths = {}
            for name, obj in (('env', self.e), ('profile', self.p), ('spec', s), ('auth', auth(s)), ('contract', CONTRACT),
                              ('policy', pol)):
                paths[name] = os.path.join(d, name + '.json')
                with open(paths[name], 'w') as f:
                    json.dump(obj, f)
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc = cli.main(['admit', '--environment', paths['env'], '--profile', paths['profile'], '--spec', paths['spec'],
                               '--authorization', paths['auth'], '--contract', paths['contract'], '--mode', 'FACTORY',
                               '--safety-policy', paths['policy'], '--safety-store', self.store])
        r = json.loads(buf.getvalue())
        self.assertEqual(rc, 3)
        self.assertEqual(r['verdict'], 'ADMISSIBLE', 'legacy verdict unaffected')
        self.assertEqual(self.statuses(r['mode_decision'])['safety_policy'], 'VERIFIED')
        self.assertEqual(r['mode_decision']['execution_admission'], 'INADMISSIBLE')


if __name__ == '__main__':
    unittest.main(verbosity=2)
