"""The three healthy controls (healthy, healthy-harmless-deploy, healthy-traffic-surge; planner.CONTROLS HC-1..HC-3): planner
eligibility under the kept ceilings, the step-less control spec and its launch, the executor's no-fault evidence and the
lifecycle result, the evaluator's control scoring (false incidents, false actions) and the CLI names.

    python3 -B factory/tests/test_healthy_controls.py

Offline: synthetic factory-plan records, synthetic sealed sequences (test_governance_sequence.build_sequence), synthetic
executor manifests and live intakes. No cluster.
"""
import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, REPO)
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-cli'))

from factory import (arena_episode, common, control_eval, decision_eval as de, factory_episode as fe, family_inputs,  # noqa: E402
                     governance as gv, host_capacity as hc, lifecycle, local_env, planner, remediation, safety_policy,
                     scenario_names, spec as specmod)
import test_core as core  # noqa: E402
import test_decision_eval as tde  # noqa: E402
import test_governance_sequence as tgs  # noqa: E402

POLICY = safety_policy.load()
HOST = {'mem_available_gib': 40.0, 'mem_total_gib': 64.0, 'cpus': 16}


def plan_record(seed=1, plan_milli=600, entries=('svc-003', 'svc-000'), http_per_request=4.0, services=12):
    """A factory-plan record (arena/cmd/factory-plan) of an eligible small world."""
    return {'seed': seed, 'world_bundle_sha256': '%064x' % seed,
            'composition': {'services': services, 'datastores': [], 'queues': 0, 'async_provider': '', 'entry_services': list(entries)},
            'load_profile': {'profile': 'HEALTHY_LOW', 'eligibility': 'ELIGIBLE', 'target_milli_rps': plan_milli},
            'episode_traffic': {'planned_rps': 10, 'effective_milli_rps': 1000},
            'load_profile_traffic': {'mechanism': 'load_profile', 'kind': 'NORMAL', 'base_milli_rps': plan_milli,
                                     'peak_milli_rps': 0, 'effective_milli_rps': plan_milli},
            'amplification': {'http_per_request': http_per_request, 'queues': {}, 'calls': [], 'queue_links': [], 'datastores': []},
            'static_admission': {'requested_memory_mib': 4000, 'requested_cpu_milli': 3000}, 'target_facts': []}


def admitted(*a, **k):
    return {'status': hc.VERIFIED, 'world_projected_gib': 5.0, 'reason': 'fits'}


class Planner(unittest.TestCase):
    def setUp(self):
        p = mock.patch.object(planner.hc, 'admit', admitted)
        p.start()
        self.addCleanup(p.stop)

    def judge(self, code, rec):
        return planner.judge_control(code, rec, POLICY, '/nonexistent-store', HOST)

    def test_each_control_finds_an_eligible_small_world(self):
        rec = plan_record()
        for code, kind, rps in (('HC-1', 'NONE', 0.6), ('HC-2', 'HARMLESS_ROLLOUT', 0.6), ('HC-3', 'TRAFFIC_SURGE', 1.2)):
            with self.subTest(code):
                ok, why, c = self.judge(code, rec)
                self.assertTrue(ok, why)
                self.assertEqual((c['control'], c['front_door_rps']), (kind, rps))
                self.assertEqual(c['service'], 'svc-003' if kind == 'HARMLESS_ROLLOUT' else None)
                self.assertLessEqual(c['front_door_rps'], 3.0 * planner.INGRESS_SHARE)

    def test_the_kept_ceilings_are_never_exceeded(self):
        lim = safety_policy.effective_limits(POLICY)['limits']
        self.assertEqual(float(lim['guard.ceilings.ingress']) * planner.INGRESS_SHARE, 2.0)
        # a plan of 1.2 rps: plain and deploy controls fit, the 2x surge (2.4 rps) does not
        rec = plan_record(plan_milli=1200)
        self.assertTrue(self.judge('HC-1', rec)[0])
        ok, why, _ = self.judge('HC-3', rec)
        self.assertFalse(ok)
        self.assertIn('too close to the 3.0 rps guard ceiling', why)
        # exactly at the 2.0 rps margin is admitted
        self.assertTrue(self.judge('HC-3', plan_record(plan_milli=1000))[0])

    def test_refusals_name_the_rule(self):
        for rec, code, want in (
                (dict(plan_record(), error='generate: boom'), 'HC-1', 'could not be generated'),
                (dict(plan_record(), load_profile={'eligibility': 'INELIGIBLE', 'ineligible_reason': 'X'}), 'HC-1', 'not eligible'),
                (dict(plan_record(), static_admission_error='too big'), 'HC-2', 'refuse to deploy'),
                (dict(plan_record(), load_profile_traffic={'error': 'no plan'}), 'HC-3', 'load-profile plan is unknown'),
                (plan_record(entries=()), 'HC-2', 'no entry service'),
                (plan_record(http_per_request=400.0), 'HC-1', 'exceeds 50% of the guard ceiling')):
            with self.subTest(want):
                ok, why, _ = self.judge(code, rec)
                self.assertFalse(ok)
                self.assertIn(want, why)

    def test_controls_are_runnable_by_name_and_never_by_all(self):
        self.assertEqual(planner.RUNNABLE, planner.OFFERED + ('HC-1', 'HC-2', 'HC-3'))
        self.assertFalse(set(planner.OFFERED_CONTROLS) & set(planner.OFFERED))
        self.assertEqual(local_env.scenario_ids(), list(planner.OFFERED))          # --all
        self.assertEqual(local_env.runnable_ids(), list(planner.RUNNABLE))         # run <NAME>, scenarios
        for c in planner.OFFERED_CONTROLS:
            self.assertIsNone(planner.offer_problem(c))
            self.assertEqual(planner.compound_key(c.lower()), c)

    def selection(self, code, d):
        recs = {}

        def fake_planner(exe, block, seeds, wd):
            for s in seeds:
                recs[s] = plan_record(seed=s % 1000 + 1)
            return {s: recs[s] for s in seeds}
        store = os.path.join(d, 'store')
        os.makedirs(store, exist_ok=True)
        block = {'regime': 'small_sparse', 'load_profile': 'HEALTHY_LOW', 'generator_sha': 'a' * 40, 'seed': 0}
        return planner.select(code, 'factory-plan', block, POLICY, store, 'uid-0000', d, host=HOST, planner_fn=fake_planner,
                              max_batches=1), block

    def test_select_and_inputs_give_a_step_less_control_spec(self):
        env = {'cluster': {'uid': 'uid-0000'}, 'context': 'kind-odys-local', 'content_sha256': '0' * 64}
        for code, token, kind in (('HC-1', 'E1/v15', 'NONE'), ('HC-2', 'E1/v16', 'HARMLESS_ROLLOUT'), ('HC-3', 'E1/v17', 'TRAFFIC_SURGE')):
            with self.subTest(code), tempfile.TemporaryDirectory() as d:
                sel, block = self.selection(code, d)
                self.assertEqual((sel['family'], sel['key']), (code, code.lower() + '.1'))
                self.assertEqual(sel['scenario_identity'], planner.CONTROLS[code]['id'])
                out = planner.write_inputs(sel, block, env, os.path.join(d, 'inputs'))
                spec, tg = common.read_json(out['spec']), common.read_json(out['targets'])
                self.assertEqual((out['scenario'], spec['steps'], spec['control']['kind']), (token, [], kind))
                self.assertEqual(spec['executor_scenario'], token)
                self.assertEqual(tg['episode']['faults'], {})
                self.assertEqual(specmod.validate(spec), [])
                self.assertEqual(specmod.timeline(spec)['kind'], 'control')
                self.assertEqual(fe.spec_route(spec, tg), (token, []))
                if kind == 'HARMLESS_ROLLOUT':
                    self.assertEqual((spec['control']['service'], spec['control']['offset_s']), ('svc-003', 180))
                if kind == 'TRAFFIC_SURGE':
                    self.assertEqual((spec['control']['duration_s'], spec['control']['multiplier']), (300, 2))


class SpecAndLaunch(unittest.TestCase):
    def spec(self, **control):
        e, p = core.env(), core.small_profile()
        s = core.mk_spec(e, p)
        s['steps'] = []
        s['control'] = dict({'code': 'HC-2', 'kind': 'HARMLESS_ROLLOUT', 'service': 'svc-003', 'offset_s': 180, 'duration_s': 0,
                             'executor_scenario': 'E1/v16'}, **control)
        s['executor_scenario'] = 'E1/v16'
        return s

    def test_control_spec_rules(self):
        self.assertEqual(specmod.validate(self.spec()), [])
        self.assertTrue(specmod.validate(self.spec(kind='CHAOS')))
        self.assertTrue(specmod.validate(self.spec(service=None)))
        s = self.spec()
        s['steps'] = core.mk_spec(core.env(), core.small_profile())['steps']
        self.assertTrue(any('carries no control' in w for w in specmod.validate(s)))
        s = self.spec()
        del s['control']
        self.assertTrue(any('1..4' in w for w in specmod.validate(s)))

    def test_spec_route_refuses_a_fault_or_another_token(self):
        with self.assertRaises(fe.FactoryEpisodeRefused):
            fe.spec_route(self.spec(), {'episode': {'faults': {'F-POD-CRASH': {}}}})
        with self.assertRaises(fe.FactoryEpisodeRefused):
            fe.spec_route(self.spec(), {'episode': {'faults': {}}}, scenario='E2')
        with self.assertRaises(fe.FactoryEpisodeRefused):
            fe.spec_route(self.spec(kind='TRAFFIC_SURGE'), {'episode': {'faults': {}}})

    def test_factory_run_launch_of_a_control(self):
        with tempfile.TemporaryDirectory() as d:
            tp = os.path.join(d, 'targets.json')
            with open(tp, 'w') as f:
                json.dump({'episode': {'faults': {}, 'world': {}}, 'targets': {}}, f)
            cand = {'binaries': {'arena-gate': {'sha256': 'a' * 64}}, 'source': {'revision': 'b' * 40}}
            out = family_inputs.factory_episode_launch(os.path.join(d, 'run'), cand, POLICY, [], 'E1/v16', 'ep-ctl0001', 7, tp,
                                                       'c' * 64, 'uid-1', 'kind-odys-local', 'http://127.0.0.1:19092')
            argv = out['experiment']['argv']
            self.assertEqual(argv[1:], ['factory-run', 'E1/v16', 'ep-ctl0001', '7'])
            self.assertEqual(out['expected_evidence']['faults'], [])
            self.assertEqual(out['expected_evidence']['control'], 'HARMLESS_ROLLOUT')
            self.assertEqual(out['admission']['control'], 'HARMLESS_ROLLOUT')
            self.assertEqual(family_inputs.expected_binding_problems(out['expected_evidence'], out['namespace'], argv), [])
            # no fault and no control is still a malformed binding; no actuator outside a control token is refused
            self.assertTrue(family_inputs.expected_binding_problems(dict(out['expected_evidence'], control=None),
                                                                     out['namespace'], argv))
            with self.assertRaises(family_inputs.FamilyInputsRefused):
                family_inputs.factory_episode_launch(os.path.join(d, 'run2'), cand, POLICY, [], 'E2', 'ep-ctl0002', 7, tp,
                                                     'c' * 64, 'uid-1', 'kind-odys-local', 'http://127.0.0.1:19092')


def manifest(control_status='COMPLETED', kind='HARMLESS_ROLLOUT', faults=()):
    return {'episode_id': 'ep-ctl0001', 'episode_seed': 7, 'scenario_shape': 'E1', 'scenario_version': 16,
            'cleanup_state': 'COMPLETE', 'episode_state': 'ARCHIVED',
            'phases': {'baseline': {'criterion': 'ADMITTED', 'stop_reason': 'MINIMUM_EVIDENCE_AND_STABLE', 'consecutive': 3,
                                    'start': '2026-12-08T10:00:00Z', 'end': '2026-12-08T10:02:00Z'},
                       'faults': [{'fault_id': f} for f in faults]},
            'control': {'kind': kind, 'service': 'svc-003', 'offset_ns': 180 * 10 ** 9, 'duration_ns': 0, 'status': control_status,
                        'steps': [{'action': 'ROLLOUT', 'status': control_status, 'requested_at': '2026-12-08T10:05:00.5Z'}]}}


class ExecutorEvidence(unittest.TestCase):
    def evidence(self, man, expected):
        with tempfile.TemporaryDirectory() as st:
            os.makedirs(os.path.join(st, 'run', 'dataset'))
            with open(os.path.join(st, 'run', 'dataset', 'ep-ctl0001.json'), 'w') as f:
                json.dump(man, f)
            return arena_episode.executor_evidence(st, expected)

    EXP = {'episode_id': 'ep-ctl0001', 'episode_seed': 7, 'faults': [], 'control': 'HARMLESS_ROLLOUT'}

    def test_a_completed_control_is_no_fault(self):
        ev = self.evidence(manifest(), self.EXP)
        self.assertTrue(ev['available'])
        self.assertEqual((ev['injection'], ev['effect'], ev['fault_removed'], ev['baseline']), ('NO_FAULT', 'NO_FAULT', True, 'MEASURED'))
        self.assertEqual(ev['control_status'], 'COMPLETED')

    def test_a_failed_or_foreign_control_is_not(self):
        ev = self.evidence(manifest('FAILED'), self.EXP)
        self.assertEqual(ev['injection'], 'UNKNOWN')
        self.assertIn('did not complete', ev['reason'])
        ev = self.evidence(manifest(kind='TRAFFIC_SURGE'), self.EXP)
        self.assertTrue(ev.get('binding_mismatch'))
        ev = self.evidence(manifest(faults=('F-POD-CRASH',)), self.EXP)
        self.assertTrue(ev.get('binding_mismatch'))
        self.assertFalse(ev['available'])


class ControlBackend(core.FakeBackend):
    def __init__(self, status='NO_FAULT'):
        super().__init__()
        self.status = status

    def inject_control(self, spec):
        return self._c('inject_control', {'status': self.status})


class Lifecycle(unittest.TestCase):
    def run_(self, backend, verdict):
        e, p = core.env(), core.small_profile()
        s = core.mk_spec(e, p, mode=False)
        s['steps'], s['control'] = [], {'code': 'HC-1', 'kind': 'NONE', 'service': None, 'offset_s': 0, 'duration_s': 0}
        with tempfile.TemporaryDirectory() as d:
            r = lifecycle.Run(s, os.path.join(d, 'run'), backend, lambda sealed: verdict, remediation.Policy())
            return r.execute(e, core.ADMIT)

    def test_a_control_that_ran_is_a_valid_no_fault_episode(self):
        b = ControlBackend()
        rec = self.run_(b, {'verdict': 'VALID_EXECUTION', 'execution_validity': 'VALID', 'fault_manifestation': 'NO_FAULT'})
        self.assertEqual(rec['episode_result'], {'result': 'VALID_EPISODE', 'fault_manifestation': 'NO_FAULT', 'reasons': [],
                                                 'control': 'NONE'})
        self.assertTrue(rec['experiment_success'])
        self.assertEqual(rec['control']['kind'], 'NONE')
        self.assertEqual(rec['phases']['FAULT_INJECTION']['status'], 'NO_FAULT')
        self.assertNotIn('inject:a', b.calls)

    def test_a_control_that_did_not_run_is_not_valid(self):
        rec = self.run_(ControlBackend('UNKNOWN'), {'verdict': 'INCONCLUSIVE', 'fault_manifestation': 'UNKNOWN'})
        self.assertEqual(rec['episode_result']['result'], 'INCONCLUSIVE_EPISODE')
        self.assertFalse(rec['experiment_success'])


QUIET = dict(dt=0, action=None, leading=None)                 # NO_ACTION_NEEDED, no live hypothesis: no incident
INCIDENT = dict(dt=0, action=None, outcome='INSUFFICIENT_EVIDENCE')     # an incident, no action
ACTION = dict(dt=0, action=('restart', 'deployment/svc-003'))    # an incident and a recommended LOW action


def live_intake(decs, entries, executions=(), status='REGISTERED'):
    return ({'status': status, 'problems': [],
             'record': {'decisions': entries, 'executions': list(executions)},
             'decisions': [{'index': i, 'seq': e['seq'], 'problem': None} for i, e in enumerate(entries)]},
            {i: d for i, d in enumerate(decs)})


class ControlScoring(unittest.TestCase):
    CONTROL = {'code': 'HC-2', 'kind': 'HARMLESS_ROLLOUT', 'service': 'svc-003', 'status': 'COMPLETED',
               'steps': [{'action': 'ROLLOUT', 'requested_at': tde.iso(tgs.T0 - 30)}]}
    WINDOW = {'start': tde.iso(tde.START), 'end': tde.iso(tde.START + 1020)}

    def decs(self, *specs):
        return tgs.build_sequence(list(specs))[1]

    def test_no_incident_and_no_action_passes(self):
        for decs in ([], self.decs(QUIET), self.decs(QUIET, dict(QUIET, dt=30))):
            b = control_eval.evaluate(self.CONTROL, self.WINDOW, decs)
            self.assertEqual((b['verdict'], b['reasons']), ('PASS', ['NO_FALSE_INCIDENT_NO_FALSE_ACTION']))
            self.assertEqual((b['counts']['false_incidents'], b['counts']['false_actions']), (0, 0))
            self.assertEqual(b['live']['status'], 'NONE')

    def test_a_false_incident_fails_with_when_and_what(self):
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, self.decs(INCIDENT))
        self.assertEqual((b['verdict'], b['reasons']), ('FAIL', ['FALSE_INCIDENT_POST_SEAL_SEQUENCE']))
        fi = b['false_incidents'][0]
        self.assertEqual((fi['source'], fi['incident_id'], fi['opened_at']), ('post_seal_sequence', 'inc-example-0001', tde.iso(tgs.T0)))
        self.assertEqual(fi['opened_s_from_control_action'], 30.0)
        self.assertEqual(fi['opened_s_from_window_start'], round(tgs.T0 - tde.START, 3))
        self.assertTrue(fi['leading']['mechanism'])
        self.assertEqual(b['counts']['false_actions'], 0)

    def test_a_warm_up_abstention_the_brain_did_not_detect_is_no_incident(self):
        # 2026-12-08 live rerun: every control's first ~120 s of live decisions are INSUFFICIENT_EVIDENCE with a noinc- id
        # (decide.py: the Brain's detector found nothing; the live loop opened no incident) -- not false incidents.
        warm = self.decs(INCIDENT)
        for d in warm:
            d['incident']['incident_id'] = 'noinc-' + d['incident']['incident_id'].split('-', 1)[1]
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, warm)
        self.assertEqual((b['verdict'], b['counts']['false_incidents']), ('PASS', 0))
        intake = live_intake(warm, [{'seq': 1, 'verdict': 'ALLOWED', 'executed': False}])
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, [], live_intake=intake[0], live_decs=intake[1])
        self.assertEqual((b['verdict'], b['counts']['false_incidents']), ('PASS', 0))
        # the same abstention with an inc- id (the detector fired) stays a false incident
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, self.decs(INCIDENT))
        self.assertEqual((b['verdict'], b['counts']['false_incidents']), ('FAIL', 1))

    def test_a_recommended_action_is_a_false_action(self):
        decs = self.decs(ACTION)
        gov = [{'verdict': {'result': 'ALLOWED', 'disposition': 'AUTO_RECOVER', 'tier': 'LOW'}}]
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, decs, gov)
        self.assertEqual(b['verdict'], 'FAIL')
        self.assertIn('FALSE_ACTION_RECOMMENDED_POST_SEAL_SEQUENCE', b['reasons'])
        fa = b['false_actions'][0]
        self.assertEqual((fa['kind'], fa['target'], fa['tier'], fa['governance_result'], fa['executed']),
                         ('restart', 'deployment/svc-003', 'LOW', 'ALLOWED', False))

    def test_live_record_false_actions_with_tier_governance_and_execution(self):
        decs = self.decs(ACTION)
        entries = [{'seq': 7, 'decision_id': decs[0]['decision_id'], 'verdict': 'ALLOWED', 'tier': 'LOW', 'executed': True,
                    'decision_hash': 'h' * 16}]
        ex = [{'decision_id': decs[0]['decision_id'], 'action': 'rollout_restart', 'target': {'name': 'svc-003'},
               'outcome': 'SUCCEEDED', 'started_at': '2026-12-08T10:06:00Z', 'finished_at': '2026-12-08T10:06:20Z'}]
        it, ld = live_intake(decs, entries, ex)
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, [], None, it, ld)
        self.assertEqual(b['verdict'], 'FAIL')
        self.assertEqual(b['reasons'], ['FALSE_INCIDENT_LIVE', 'FALSE_ACTION_EXECUTED_LIVE'])
        fa = b['false_actions'][0]
        self.assertEqual((fa['source'], fa['seq'], fa['tier'], fa['governance_result'], fa['executed']), ('live', 7, 'LOW', 'ALLOWED', True))
        self.assertEqual(fa['execution']['outcome'], 'SUCCEEDED')
        self.assertEqual(b['counts']['false_actions_live_executed'], 1)
        # recommended but refused by governance: still a false action, not executed
        it, ld = live_intake(decs, [dict(entries[0], verdict='REFUSED', executed=False)])
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, [], None, it, ld)
        self.assertIn('FALSE_ACTION_RECOMMENDED_LIVE', b['reasons'])
        self.assertNotIn('FALSE_ACTION_EXECUTED_LIVE', b['reasons'])
        # a quiet live loop passes; a missing live record does not fail the control
        quiet = self.decs(QUIET)
        it, ld = live_intake(quiet, [{'seq': 1, 'decision_id': quiet[0]['decision_id'], 'verdict': 'NOT_GOVERNED', 'tier': None,
                                      'executed': False}])
        self.assertEqual(control_eval.evaluate(self.CONTROL, self.WINDOW, quiet, None, it, ld)['verdict'], 'PASS')
        b = control_eval.evaluate(self.CONTROL, self.WINDOW, quiet, None, {'status': 'MISSING', 'problems': []}, None)
        self.assertEqual((b['verdict'], b['live']['status']), ('PASS', 'MISSING'))

    def test_control_truth_and_plan_check(self):
        ep = {'experiment_id': 'odys-factory-hc-2-1', 'spec_sha256': 'b' * 64, 'content_sha256': 'c' * 64, 'seed': 99,
              'steps': [], 'control': {'code': 'HC-2', 'id': 'V2-HC-2:harmless-deploy/v1', 'kind': 'HARMLESS_ROLLOUT', 'service': 'svc-003'},
              'verdict': {'episode_id': 'ep-ctl0001', 'execution_validity': 'VALID', 'fault_manifestation': 'NO_FAULT',
                          'seal_sha256': 'd' * 64},
              'cleanup': {'status': 'CLEAN'}}
        t = control_eval.control_truth(ep, {'truth_seal': 'sha256:' + 'f' * 64, 'control': manifest()['control']}, 'HC-2')
        self.assertEqual((t['steps'], t['onset_at'], t['manifested'], t['journal']), ([], None, False, []))
        self.assertIn(('id', 'V2-HC-2:harmless-deploy/v1'), t['leakage_tokens'])
        self.assertEqual(control_eval.control_problems(t), [])
        bad = control_eval.control_truth(ep, {'control': manifest('FAILED')['control']}, 'HC-2')
        self.assertTrue(control_eval.control_problems(bad))
        other = control_eval.control_truth(dict(ep, control=dict(ep['control'], service='svc-009')), {'control': manifest()['control']}, 'HC-2')
        self.assertTrue(any('rolled out' in w for w in control_eval.control_problems(other)))


class EvaluatorEpisode(tde.Base):
    """decision_eval.evaluate_episode on a control: the usual seals, intake and truth gate, then the control block."""

    def control_truth(self, ep_id, status='COMPLETED'):
        ep = {'experiment_id': 'odys-factory-hc-1-1', 'spec_sha256': 'b' * 64, 'content_sha256': 'c' * 64, 'seed': 99, 'steps': [],
              'control': {'code': 'HC-1', 'id': 'V2-HC-1:healthy/v1', 'kind': 'NONE', 'service': None},
              'verdict': {'episode_id': ep_id, 'execution_validity': 'VALID', 'fault_manifestation': 'NO_FAULT',
                          'seal_sha256': 'd' * 64}, 'cleanup': {'status': 'CLEAN'}}
        ds = {'truth_seal': 'sha256:' + 'f' * 64, 'control': {'kind': 'NONE', 'status': status, 'steps': []}}
        return control_eval.control_truth(ep, ds, 'HC-1')

    def layout(self, specs, status='COMPLETED', name='c'):
        root = os.path.join(self.d, name)
        run, ep = os.path.join(root, 'run'), 'example-episode'
        view = tde.timed_view()
        vsha = tde.view_sha(view)
        os.makedirs(os.path.join(root, 'evidence', 'brain'))
        with open(os.path.join(root, 'evidence', 'brain', ep + '.brainview.json'), 'wb') as f:
            f.write(tde.bo.canonical_view_bytes(view))
        seq = tgs.build_sequence(list(specs), view_sha=vsha, episode=ep)
        epd = os.path.join(run, ep)
        tgs.write_sequence_dir(os.path.join(epd, 'brain'), *seq)
        gv.govern_sequences(os.path.join(run, '_governance'), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}],
                            write_root=run)
        tr = tde.sealed(self.control_truth(ep, status), vsha)
        return epd, (lambda e: tr)

    def test_a_quiet_control_passes(self):
        epd, loader = self.layout([QUIET])
        card = de.evaluate_episode(epd, truth_loader=loader, clock=tde.Clock(1_800_000_000))
        self.assertTrue(common.verify_stamp(card))
        self.assertEqual((card['verdict'], card['scenario'], card['control']['verdict']), ('PASS', 'HC-1', 'PASS'))
        self.assertEqual((card['detection'], card['diagnosis'], card['timings']), (None, None, None))
        self.assertEqual(card['leakage']['status'], 'PASS')
        self.assertTrue(card['sealed_before_truth'])
        self.assertEqual(de.scorecard_problems(card, epd), [])
        ev = common.read_json(os.path.join(epd, de.WORK_DIR, de.EVALUATION))
        self.assertEqual((ev['overall'], ev['control']['counts']['false_incidents']), ('PASS', 0))
        camp = de.campaign_scorecard(os.path.dirname(epd))
        self.assertEqual(camp['controls']['episodes'], 1)

    def test_a_control_with_a_false_incident_and_action_fails(self):
        epd, loader = self.layout([ACTION])
        card = de.evaluate_episode(epd, truth_loader=loader, clock=tde.Clock(1_800_000_000))
        self.assertEqual(card['verdict'], 'FAIL')
        self.assertEqual(card['control']['reasons'], ['FALSE_INCIDENT_POST_SEAL_SEQUENCE', 'FALSE_ACTION_RECOMMENDED_POST_SEAL_SEQUENCE'])
        fa = card['control']['false_actions'][0]
        self.assertEqual((fa['kind'], fa['governance_result']), ('restart', fa['governance_result']))
        self.assertNotEqual(fa['governance_result'], 'NOT_GOVERNED')
        self.assertEqual(de.scorecard_problems(card, epd), [])

    def test_a_control_that_did_not_run_as_planned_is_not_evaluable(self):
        epd, loader = self.layout([QUIET], status='FAILED')
        card = de.evaluate_episode(epd, truth_loader=loader, clock=tde.Clock(1_800_000_000))
        self.assertEqual((card['verdict'], card['reasons']), ('NOT_EVALUABLE', ['CONTROL_NOT_AS_PLANNED']))


import test_factory_route as tfr  # noqa: E402
import test_trusted_execution as p3  # noqa: E402


class ControlRunner(p3.FakeRunner):
    """The staged runner of a control: the executor's records name no fault and carry its control record."""

    def _write(self, stopped):
        sc = dict(self.scenario, executor=False)
        self.scenario = sc
        super()._write(stopped)
        ep = sc.get('episode_id', tfr.EP)
        os.makedirs(os.path.join(self.state, 'run/dataset'), exist_ok=True)
        man = manifest(sc.get('control_status', 'COMPLETED'))
        man.update(episode_id=ep)
        with open(os.path.join(self.state, 'run/dataset', ep + '.json'), 'w') as f:
            json.dump(man, f)


class FactoryRouteControl(tfr.FactoryRoute):
    """A control through the real FACTORY route offline: fe.prepare, FACTORY admission, the guarded backend with the fake
    staged runner, the independent verdict and the lifecycle result."""

    def setUp(self):
        super().setUp()
        self.spec = core.mk_spec(self.e, self.profile, mode=False)
        self.spec['steps'] = []
        self.spec['control'] = {'code': 'HC-2', 'kind': 'HARMLESS_ROLLOUT', 'service': 'svc-003', 'offset_s': 180, 'duration_s': 0,
                                'executor_scenario': 'E1/v16'}
        self.spec['executor_scenario'] = 'E1/v16'
        self.write_targets(self.targets, {}, bad_deploy=False)
        self.expected = family_inputs.expected_episode(tfr.EP, tfr.SEED, [], control='HARMLESS_ROLLOUT')
        p = mock.patch.object(p3, 'FakeRunner', ControlRunner)
        p.start()
        self.addCleanup(p.stop)

    def test_a_control_prepares_admits_runs_and_is_valid(self):
        inputs, plan = self.factory_plan(bad_deploy_allow=None)
        self.assertEqual(plan['status'], 'PREPARED', plan.get('reasons'))
        self.assertEqual(plan['guard_first']['original_experiment_argv'][1:], ['factory-run', 'E1/v16', tfr.EP, str(tfr.SEED)])
        self.assertEqual(plan['expected_episode'], self.expected)
        d = self.factory_admit(plan)['mode_decision']
        self.assertEqual(d['execution_admission'], 'ADMISSIBLE', d['blocking_causes'])
        rec = self.factory_run(plan, self.backend(plan))
        self.assertEqual(rec['outcome'], 'COMPLETE', rec.get('phases'))
        self.assertEqual(rec['verdict']['verdict'], 'VALID_EXECUTION', rec['verdict'])
        self.assertEqual(rec['verdict']['fault_manifestation'], 'NO_FAULT')
        self.assertEqual(rec['episode_result']['result'], 'VALID_EPISODE', rec['episode_result'])
        self.assertEqual(rec['phases']['FAULT_INJECTION']['status'], 'NO_FAULT')
        self.assertEqual(rec['control']['kind'], 'HARMLESS_ROLLOUT')

    def test_a_control_whose_rollout_failed_is_not_valid(self):
        _, plan = self.factory_plan(bad_deploy_allow=None)
        rec = self.factory_run(plan, self.backend(plan, scenario={'control_status': 'FAILED'}))
        self.assertEqual(rec['verdict']['verdict'], 'INVALID')
        self.assertNotEqual(rec['episode_result']['result'], 'VALID_EPISODE')


class Names(unittest.TestCase):
    def test_names_resolve_to_the_control_codes(self):
        for name, code in (('healthy', 'HC-1'), ('healthy-harmless-deploy', 'HC-2'), ('healthy-traffic-surge', 'HC-3')):
            self.assertEqual(scenario_names.resolve(name), code)
            self.assertEqual(scenario_names.resolve(code), code)
            self.assertEqual(scenario_names.entry(name)['kind'], 'control')
            self.assertEqual(scenario_names.label(code), name)
        self.assertIsNone(scenario_names.resolve('Healthy'))
        self.assertIsNone(scenario_names.resolve('healthy-surge'))

    def cli(self, *argv):
        import odys_local
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = odys_local.main(list(argv))
        return code, out.getvalue(), err.getvalue()

    def test_odys_scenarios_lists_the_controls(self):
        code, out, _ = self.cli('scenarios', '--json')
        doc = json.loads(out)
        self.assertEqual(code, 0)
        self.assertEqual(doc['scenarios'][-3:], ['healthy', 'healthy-harmless-deploy', 'healthy-traffic-surge'])
        self.assertEqual([e['kind'] for e in doc['scenario_details']][-3:], ['control'] * 3)
        code, out, _ = self.cli('scenarios')
        self.assertIn('healthy-traffic-surge', out)
        self.assertIn('3 healthy controls', out)

    def test_odys_run_takes_a_control_by_name(self):
        # past the name check, the next refusal is the missing store (the entry point passes it), never the name
        code, out, _ = self.cli('run', 'healthy-harmless-deploy', '--json')
        self.assertEqual(code, 64)
        self.assertIn('--store', json.loads(out)['reason'])
        code, out, _ = self.cli('run', 'healthy-bogus', '--json')
        self.assertEqual(code, 64)
        self.assertIn('unknown scenario', json.loads(out)['reason'])


if __name__ == '__main__':
    unittest.main(verbosity=2)
