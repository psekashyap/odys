"""Tests for the V2 shared interfaces factory/iface (stdlib unittest; offline, no cluster).

  nice -n 19 python3 -I -B factory/tests/test_iface.py
Every example validates and equals its examples/<name>.json bytes; every required field (at every depth) and every sha256 /
timestamp field present in an example has a negative case; the I4 / I8 / I3 / I5 / I6 / I7 rules are exercised; the constants the
interfaces mirror are pinned against their sources (Python modules and the Go files).
"""
import copy
import json
import math
import os
import re
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
REPO = os.path.dirname(os.path.dirname(HERE))

from factory import common  # noqa: E402
from factory import iface  # noqa: E402
from factory.iface import _v, compound, connector, contract, derivation, evaluation, executor, fault, identity, metrics, world  # noqa: E402

SPECS = {s: m.SPECS[s] for m in iface.MODULES for s in m.SPECS}


def restamp(rec):
    return common.stamp({k: v for k, v in rec.items() if k != 'content_sha256'})


def reseal(c):
    """A contract with its scientific_sha256 and content_sha256 recomputed (isolates one semantic rule)."""
    c = {k: v for k, v in c.items() if k not in ('content_sha256', 'scientific_sha256')}
    c['scientific_sha256'] = contract.scientific_sha256(c)
    return common.stamp(c)


def admitted():
    """The SYNTHETIC FROZEN I4 example taken through admission and injection (status ADMITTED), resealed."""
    c = copy.deepcopy(contract.example_frozen())
    c['status'] = 'ADMITTED'
    c['lifecycle']['admission'] = {'at': '2026-11-04T10:10:00Z', 'inputs': {'admission_record_sha256': 'a' * 64},
                                   'by': 'factory/admission.py', 'verdict': 'ADMISSIBLE'}
    c['injection_at'] = '2026-11-04T10:27:00Z'
    return reseal(c)


def all_examples():
    """[(schema, example)] of every canonical example plus the extra worked examples (1.3: the SYNTHETIC FROZEN I4 contract)."""
    out = sorted(iface.examples().items())
    for n, obj in sorted(iface.extra_examples().items()):
        out.append((obj['schema'], obj))
    return out


def go_src(rel):
    with open(os.path.join(REPO, rel)) as f:
        return f.read()


class Examples(unittest.TestCase):
    def test_every_example_validates(self):
        ex = iface.examples()
        self.assertEqual(set(ex), set(SPECS))
        self.assertEqual(len(ex), 13)    # 1.5: amplification-evidence.v1
        for s, obj in sorted(ex.items()):
            with self.subTest(schema=s):
                self.assertEqual(obj['schema'], s)
                self.assertEqual(iface.validate_any(obj), [])
                self.assertEqual(iface.REGISTRY[s].validate(obj), [])

    def test_examples_on_disk_are_generated_bytes(self):
        names = sorted(os.listdir(iface.EXAMPLES_DIR))
        ex = iface.examples()
        extra = iface.extra_examples()
        self.assertEqual(names, sorted([s[len('odys.factory.v2.'):] + '.json' for s in ex] + list(extra)))
        for n, obj in extra.items():
            with self.subTest(file=n), open(os.path.join(iface.EXAMPLES_DIR, n), 'rb') as f:
                self.assertEqual(f.read(), iface.example_bytes(obj))
                self.assertEqual(iface.validate_any(obj), [])
        for s, obj in ex.items():
            with self.subTest(schema=s), open(os.path.join(iface.EXAMPLES_DIR, s[len('odys.factory.v2.'):] + '.json'), 'rb') as f:
                raw = f.read()
                self.assertEqual(raw, iface.example_bytes(obj), 'regenerate: iface.write_examples() (python3 -B -c "from factory import iface; iface.write_examples()")')
                self.assertEqual(iface.validate_any(json.loads(raw)), [])

    def test_deterministic(self):
        a, b = iface.examples(), iface.examples()
        self.assertEqual(common.canonical(a), common.canonical(b))
        for s, obj in a.items():
            bad = copy.deepcopy(obj)
            bad['zz_unknown'] = 1
            bad['content_sha256'] = 'X'
            first = iface.validate_any(bad)
            self.assertTrue(first)
            self.assertEqual(first, iface.validate_any(copy.deepcopy(bad)))

    def test_registry_and_validate_any(self):
        self.assertIn('not a registered interface', iface.validate_any({'schema': 'odys.factory.v2.nope.v1'})[0])
        self.assertTrue(iface.validate_any([]))
        self.assertIs(iface.REGISTRY[connector.REQUEST_SCHEMA], connector.BrainRequest)
        from factory.connector import schemas
        self.assertIs(connector.validate_request, schemas.validate_request)
        self.assertEqual((connector.REQUEST_SCHEMA, connector.RESPONSE_SCHEMA), (schemas.REQUEST_SCHEMA, schemas.RESPONSE_SCHEMA))
        with open(os.path.join(os.path.dirname(HERE), 'connector', 'examples', 'request_restart.json')) as f:
            req = json.load(f)
        self.assertEqual(iface.validate_any(req), schemas.validate_request(req))


class Negatives(unittest.TestCase):
    def test_unknown_top_level_key_refused(self):
        for s, obj in iface.examples().items():
            with self.subTest(schema=s):
                bad = restamp(dict(obj, extra_field=1))
                self.assertIn('extra_field: is not a known field', iface.validate_any(bad))

    def test_each_required_field(self):
        n = 0
        for s, obj in all_examples():
            for path, spec, keys in SPECS[s].walk(obj, ''):
                if not isinstance(spec, _v.Obj):
                    continue
                for k in spec.required:
                    with self.subTest(schema=s, field=_v._p(path, k)):
                        bad = copy.deepcopy(obj)
                        tgt = bad
                        for x in keys:
                            tgt = tgt[x]
                        del tgt[k]
                        why = iface.REGISTRY[s].validate(bad) if (path, k) == ('', 'schema') else iface.validate_any(bad)
                        self.assertIn('%s: is required' % _v._p(path, k), why)
                        n += 1
        self.assertGreater(n, 300)
        for s, obj in iface.examples().items():
            self.assertIn('not a registered interface', iface.validate_any({k: v for k, v in obj.items() if k != 'schema'})[0])

    def test_top_level_required_tables(self):
        for m in iface.MODULES:
            for s, spec in m.SPECS.items():
                self.assertIn('schema', spec.required)
                self.assertIn('content_sha256', spec.required, s)
        self.assertIs(world.REQUIRED, world.PROFILE_REQUIRED)
        self.assertEqual(contract.SPEC.required, contract.REQUIRED)

    def test_each_sha_field(self):
        n = 0
        for s, obj in all_examples():
            for path, keys in _v.fields_of_kind(SPECS[s], obj, 'sha'):
                for v in ('A' * 64, 'a' * 63, 'g' * 64, 64):
                    with self.subTest(schema=s, field=path, value=v):
                        bad = copy.deepcopy(obj)
                        _v.set_keys(bad, keys, v)
                        self.assertIn('%s: must be a 64-hex lowercase sha256' % path, iface.validate_any(bad))
                        n += 1
        self.assertGreater(n, 100)

    def test_each_timestamp_field(self):
        n = 0
        for s, obj in all_examples():
            fields = _v.fields_of_kind(SPECS[s], obj, 'ts')
            self.assertTrue(fields or s == metrics.SCHEMA, s)
            for path, keys in fields:
                for v in ('2026-11-04T10:00:00+00:00', '2026-11-04 10:00:00Z', '2026-11-04T10:00:00', 1793786400, '2026-13-04T10:00:00Z'):
                    with self.subTest(schema=s, field=path, value=v):
                        bad = copy.deepcopy(obj)
                        _v.set_keys(bad, keys, v)
                        self.assertTrue(any(p.startswith(path + ':') for p in iface.validate_any(bad)), (path, v))
                        n += 1
        self.assertGreater(n, 60)

    def test_content_stamp_checked(self):
        for s, obj in iface.examples().items():
            with self.subTest(schema=s):
                bad = dict(obj, content_sha256='0' * 64)
                self.assertIn('content_sha256: is not the sha256 of the canonical record without it (common.stamp)',
                              iface.validate_any(bad))


class ContractI4(unittest.TestCase):
    def setUp(self):
        self.c = admitted()

    def test_v1_reference_never_governing(self):
        bad = copy.deepcopy(self.c)
        bad['v1_reference']['governing'] = True
        self.assertIn('v1_reference.governing: must be False', contract.validate(reseal(bad)))
        bad['v1_reference']['governing'] = 0
        self.assertIn('v1_reference.governing: must be False', contract.validate(reseal(bad)))

    def test_freeze_after_injection_refused(self):
        bad = dict(self.c, injection_at='2026-11-04T09:59:00Z')
        why = contract.validate(reseal(bad))
        self.assertIn('injection_at: freeze_at 2026-11-04T10:00:00Z must precede injection_at 2026-11-04T09:59:00Z', why)
        bad = dict(self.c, injection_at=self.c['freeze_at'])
        self.assertTrue(any(p.startswith('injection_at: freeze_at') for p in contract.validate(reseal(bad))))
        bad = copy.deepcopy(self.c)
        bad['freeze_at'] = bad['lifecycle']['freeze']['at'] = '2026-11-04T10:30:00Z'
        bad['lifecycle']['admission']['at'] = '2026-11-04T10:31:00Z'
        self.assertTrue(any(p.startswith('injection_at: freeze_at') for p in contract.validate(reseal(bad))))

    def test_lifecycle_order_and_freeze_pin(self):
        bad = copy.deepcopy(self.c)
        bad['lifecycle']['derivation']['at'] = '2026-11-04T10:01:00Z'
        self.assertIn('lifecycle.freeze.at: precedes lifecycle.derivation.at (discovery -> measurement -> derivation -> freeze -> admission)',
                      contract.validate(reseal(bad)))
        bad = copy.deepcopy(self.c)
        bad['lifecycle']['freeze']['at'] = '2026-11-04T10:00:01Z'
        self.assertIn('lifecycle.freeze.at: must equal freeze_at', contract.validate(reseal(bad)))
        bad = copy.deepcopy(self.c)
        bad['lifecycle']['admission'] = None
        why = contract.validate(reseal(bad))
        self.assertIn('lifecycle.admission: recorded exactly when status is ADMITTED', why)
        self.assertIn('injection_at: an injection follows a recorded admission', why)

    def test_scientific_sha_invariant_under_admission_and_executor(self):
        c = copy.deepcopy(self.c)
        sci = c['scientific_sha256']
        c.pop('injection_at')
        c['status'], c['lifecycle']['admission'] = 'FROZEN', None
        c['executor'] = {'schema': c['executor']['schema'], 'sha256': '1' * 64}
        self.assertEqual(contract.scientific_sha256(c), sci)
        c = reseal(c)
        self.assertEqual(c['scientific_sha256'], sci)
        self.assertEqual(contract.validate(c), [])
        bad = copy.deepcopy(self.c)
        bad['acceptance']['checks'][0]['criterion']['value'] = 0.79
        self.assertIn('scientific_sha256: is not the sha256 of the scientific view (contract.scientific_view)',
                      contract.validate(restamp(bad)))

    def test_v1_records_never_govern(self):
        for sha, name in contract.V1_RECORD_SHAS.items():
            bad = copy.deepcopy(self.c)
            bad['acceptance']['tolerances']['sha256'] = sha
            self.assertTrue(any('is the V1 %s record' % name in p for p in contract.validate(reseal(bad))))

    def test_holm_allocation(self):
        bad = copy.deepcopy(self.c)
        bad['acceptance']['checks'][0]['alpha_allocated']['design_alpha'] = 0.05
        self.assertIn('acceptance.checks[0].alpha_allocated.design_alpha: must be family_alpha / m (the Bonferroni level; the strictest '
                      'Holm level)',
                      contract.validate(reseal(bad)))
        bad = copy.deepcopy(self.c)
        bad['acceptance']['checks'].pop(1)          # 1.7: the last check is the guard (its own family)
        self.assertIn('acceptance.checks[0].alpha_allocated.m: 2, but Holm family episode has 1 checks', contract.validate(reseal(bad)))
        bad = copy.deepcopy(self.c)
        bad['acceptance']['family_wise']['alpha'] = 0.1
        self.assertTrue(any('family_alpha: is not acceptance.family_wise.alpha' in p for p in contract.validate(reseal(bad))))

    def test_check_semantics(self):
        cases = [
            (lambda k: k['criterion'].__setitem__('op', '>='), 'acceptance.checks[0].criterion.op: >= contradicts the effect direction decrease'),
            (lambda k: k['mde_ref'].__setitem__('value', 0.9), 'acceptance.checks[0]: the minimum effect 0.9 does not lie beyond the criterion 0.8 (unpowerable)'),
            (lambda k: k['power'].__setitem__('at_mde', 0.5), 'acceptance.checks[0].power.at_mde: below the target power; the contract must be INADMISSIBLE (STATISTICAL_POWER)'),
            (lambda k: k.__setitem__('metric', 'no_such_metric'), 'acceptance.checks[0].metric: no_such_metric is not in the I10 metric catalogue'),
            (lambda k: k['histogram_resolution'].__setitem__('applies', True), 'acceptance.checks[0].histogram_resolution.applies: must be False for slot_op_rate_ratio'),
            (lambda k: k['mde_ref'].__setitem__('policy_sha256', '1' * 64), 'acceptance.checks[0].mde_ref.policy_sha256: is not the acceptance.tolerances policy'),
            (lambda k: k.__setitem__('member', 'zz'), 'acceptance.checks[0].member: zz is not a member step'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                bad = copy.deepcopy(self.c)
                mut(bad['acceptance']['checks'][0])
                self.assertIn(msg, contract.validate(reseal(bad)))
        ok = copy.deepcopy(self.c)
        ok['acceptance']['checks'][0]['power']['at_mde'] = 0.5
        ok['verdict'] = 'INADMISSIBLE'
        self.assertEqual(contract.validate(reseal(ok)), [])

    def test_members_shape(self):
        bad = copy.deepcopy(self.c)
        bad['scope']['relationship'] = 'independent'
        why = contract.validate(reseal(bad))
        self.assertIn('members: a single-family contract has one member and no compound_spec; a compound has >= 2 and its I7 spec', why)
        self.assertIn('acceptance.checks[0].member: a compound check names its member step', why)
        bad = copy.deepcopy(self.c)
        bad['scope']['families'] = ['F05']
        self.assertIn('members.by_step: the member families are not scope.families', contract.validate(reseal(bad)))

    def test_v1_sections_carried(self):
        from factory import contract_builder
        v1_keys = {'schema', 'contract_id', 'status', 'effective', 'adoption', 'scope', 'capacity', 'schedule', 'workload', 'amplification',
                   'power', 'safety', 'acceptance', 'envelope', 'at_rate', 'members', 'v1_reference', 'verdict', 'binding', 'causes',
                   'conditions', 'provenance', 'content_sha256'}
        self.assertLessEqual(v1_keys, set(contract.REQUIRED))
        self.assertEqual(contract.V1_SCHEMA, contract_builder.SCHEMA)
        self.assertEqual(contract.VERDICTS, contract_builder.VERDICTS)
        for k in ('freeze_at', 'lifecycle', 'executor', 'evaluation', 'scientific_sha256'):
            self.assertIn(k, contract.REQUIRED)
        self.assertEqual(set(contract.REQUIRED['lifecycle'].required),
                         {'discovery', 'pre_injection_measurement', 'derivation', 'freeze', 'admission'})
        self.assertEqual(set(contract.CHECK.required), {
            'id', 'role', 'member', 'metric', 'h0', 'h1', 'direction', 'criterion', 'alpha_allocated', 'power', 'mde_ref', 'n_required',
            'n_effective_rule', 'histogram_resolution', 'disposition_rules'})
        self.assertEqual(set(contract.REQUIRED['acceptance'].required['tolerances'].required),
                         {'sha256', 'schema', 'derivation_sha256', 'policy_sha256'})
        self.assertEqual(set(contract.REQUIRED['acceptance'].required['tolerances'].optional), {'path'})   # 1.3


class SciencePolicyI3(unittest.TestCase):
    def test_no_v1_default(self):
        p = derivation.example_policy()
        self.assertIn('v1_defaults_used: must be False', derivation.validate(restamp(dict(p, v1_defaults_used=True))))
        bad = copy.deepcopy(p)
        bad['minimum_effect']['F04']['slot_op_rate_ratio']['provenance'] = 'V1_REFERENCE'
        self.assertTrue(any(x.startswith('minimum_effect.F04.slot_op_rate_ratio.provenance:') for x in derivation.validate(restamp(bad))))
        for k in ('alpha', 'power', 'family_wise', 'minimum_effect'):
            bad = {x: y for x, y in p.items() if x != k}
            self.assertIn('%s: is required' % k, derivation.validate(restamp(bad)))
        self.assertFalse(hasattr(derivation, 'DEFAULTS'))

    def test_policy_rules(self):
        p = derivation.example_policy()
        self.assertEqual(p['family_wise']['method'], 'holm')
        self.assertIn('not a claim that each check', derivation.CONTROLLED)
        cases = [
            (lambda q: q['family_wise'].__setitem__('method', 'bonferroni'), "family_wise.method: must be 'holm'"),
            (lambda q: q['family_wise'].__setitem__('alpha', 0.06), 'family_wise.alpha: the episode budget may not exceed the per-check ceiling alpha'),
            (lambda q: q['minimum_effect']['F04']['slot_op_rate_ratio'].__setitem__('unit', 'fraction_of_baseline'),
             'minimum_effect.F04.slot_op_rate_ratio: an absolute effect is in the metric unit ratio and names no baseline_quantity'),
            (lambda q: q['minimum_effect']['F02']['target_http_p95_delta_s'].pop('baseline_quantity'),
             'minimum_effect.F02.target_http_p95_delta_s: a relative_to_baseline effect has unit fraction_of_baseline and names its baseline_quantity'),
            (lambda q: q['minimum_effect']['F06'].__setitem__('slot_op_rate_ratio', q['minimum_effect']['F04']['slot_op_rate_ratio']),
             'minimum_effect.F06.slot_op_rate_ratio: the catalogue does not list F06 for slot_op_rate_ratio'),
            (lambda q: q['minimum_effect']['F04']['slot_op_rate_ratio'].__setitem__('declared_at', '2026-11-04T08:00:01Z'),
             'minimum_effect.F04.slot_op_rate_ratio.declared_at: after the policy declared_at'),
            (lambda q: q['minimum_effect']['F04']['slot_op_rate_ratio']['justification'].pop('formula'),
             'minimum_effect.F04.slot_op_rate_ratio.justification.formula: is required'),
            (lambda q: q.__setitem__('status', 'ADOPTED'), 'adoption: an ADOPTED policy records its adoption {ref, decided_at, decided_by}'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                bad = copy.deepcopy(p)
                mut(bad)
                self.assertIn(msg, derivation.validate(restamp(bad)))

    def test_derivation_input_prospective(self):
        d = derivation.example_input()
        cases = [
            (lambda q: q.__setitem__('produced_at', '2026-11-04T10:00:01Z'), 'produced_at: the derivation input is assembled no later than freeze_at'),
            (lambda q: q['target_episode'].__setitem__('onset_at', '2026-11-04T10:00:00Z'), 'target_episode.onset_at: the injection follows freeze_at'),
            (lambda q: q['mechanism_params']['lock_timeout_ms'].__setitem__('at', '2026-11-04T10:00:00Z'), 'mechanism_params.lock_timeout_ms.at: dated at or after freeze_at'),
            (lambda q: q['capacity']['internal_ceiling_rps'].pop('evidence_id'), 'capacity.internal_ceiling_rps: needs a time (at) or an evidence_id (derive.check_prospective)'),
            (lambda q: q.__setitem__('v1_reference', {'governing': True, 'record': {'path': 'x', 'sha256': '1' * 64}, 'note': 'n'}), 'v1_reference.governing: must be False'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                bad = copy.deepcopy(d)
                mut(bad)
                self.assertIn(msg, derivation.validate(restamp(bad)))


class GrantI8(unittest.TestCase):
    def setUp(self):
        self.g = connector.example()

    def test_namespace_and_verbs(self):
        for ns in ('arena-d6-0123', 'default', 'kube-system', 'arena-ep-', 'Arena-ep-x', 'arena-ep-x' + 'a' * 60):
            with self.subTest(ns=ns):
                self.assertTrue(any(p.startswith('namespace:') for p in connector.validate(restamp(dict(self.g, namespace=ns)))))
        self.assertTrue(any(p.startswith('verbs[1]:') for p in connector.validate(restamp(dict(self.g, verbs=['restart', 'delete'])))))
        self.assertIn('verbs: each entry once', connector.validate(restamp(dict(self.g, verbs=['restart', 'restart']))))
        self.assertTrue(any(p.startswith('allowed_lifecycle_states[0]:') for p in
                            connector.validate(restamp(dict(self.g, allowed_lifecycle_states=['CLEANUP'])))))

    def test_ttl_mode_budget(self):
        self.assertIn('expires_at: must be issued_at + ttl_s', connector.validate(restamp(dict(self.g, ttl_s=1800))))
        self.assertIn('max_mode: the connector is SHADOW-only while the episode runs its own FACTORY_AUTO_REMEDIATION',
                      connector.validate(restamp(dict(self.g, max_mode='AUTO_RECOVER'))))
        self.assertEqual(connector.validate(restamp(dict(self.g, max_mode='AUTO_RECOVER', in_episode_auto_remediation=False))), [])
        b = dict(self.g['budget'], per_workload_max=3)
        self.assertIn('budget.per_workload_max: exceeds max_actions', connector.validate(restamp(dict(self.g, budget=b))))

    def test_reuses_connector_constants(self):
        from factory import lifecycle
        from factory.connector import schemas
        self.assertLessEqual(set(connector.GRANT_STATES), set(lifecycle.PHASES))
        self.assertEqual(connector.REQUIRED['verbs'].item.values, schemas.ACTIONS)
        self.assertEqual(connector.REQUIRED['workloads'].item.required['kind'].values, schemas.WORKLOAD_KINDS)
        self.assertEqual(connector.REQUIRED['max_mode'].values, schemas.MODES)


class ExecutorI5(unittest.TestCase):
    def setUp(self):
        self.e = executor.example()

    def _opts(self, mut):
        e = copy.deepcopy(self.e)
        mut(e['experiment_options'])
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        return restamp(e)

    def test_sha_pins(self):
        self.assertEqual(self.e['experiment_options_sha256'], common.sha256_obj(self.e['experiment_options']))
        bad = copy.deepcopy(self.e)
        bad['experiment_options']['timing']['onset_jitter_s'] = 31
        self.assertIn('experiment_options_sha256: is not sha256(common.canonical(experiment_options))', executor.validate(restamp(bad)))
        bad = copy.deepcopy(self.e)
        bad['world_overrides_sha256'] = None
        self.assertIn('world_overrides_sha256 / wiring.world_overrides_path: null exactly when world_overrides is null',
                      executor.validate(restamp(bad)))

    def test_timing_bounds(self):
        cases = [
            (lambda o: o['timing']['faults'][0].__setitem__('onset_s', 359), 'experiment_options.timing.faults[0].onset_s: before baseline_s + 60 s'),
            (lambda o: o['timing'].__setitem__('observation_window_s', 869), 'experiment_options.timing.faults[0]: onset + jitter + ttl + recovery observation exceeds the observation window'),
            (lambda o: o['timing'].__setitem__('recovery_grace_s', 242), 'experiment_options.timing.recovery_grace_s: must exceed recovery_observation_s + the 2 s poll and be at most the window'),
            (lambda o: o['timing']['faults'].append({'onset_s': 400, 'ttl_s': 60}), 'experiment_options.timing.faults: 2 fault timing(s) for scenario E2'),
            (lambda o: o['phase_policy'].__setitem__('recovery_min_evidence_s', 201), 'experiment_options.timing.recovery_observation_s: 240 s < recovery_min_evidence_s + (recovery_consecutive - 1) x recovery_poll_s + max(20 s, discovery_lag_s + recovery_poll_s) = 241 s'),
            (lambda o: o['phase_policy'].__setitem__('effect_min_evidence_s', 136), 'experiment_options.phase_policy: effect minimum evidence + consecutive polls exceed the shortest fault ttl_s'),
            (lambda o: o.__setitem__('targeted_load', []), 'experiment_options.targeted_load: must be the world_overrides targeted_load (the runner refuses other streams)'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                self.assertIn(msg, executor.validate(self._opts(mut)))
        self.assertTrue(any(p.startswith('experiment_options.timing.observation_window_s:') for p in
                            executor.validate(self._opts(lambda o: o['timing'].__setitem__('observation_window_s', 3600)))))
        self.assertTrue(any(p.startswith('experiment_options.timing.baseline_s:') for p in
                            executor.validate(self._opts(lambda o: o['timing'].__setitem__('baseline_s', 119)))))

    def test_overrides_bounds(self):
        def ov(mut):
            e = copy.deepcopy(self.e)
            mut(e['world_overrides'])
            e['world_overrides_sha256'] = common.sha256_obj(e['world_overrides'])
            return restamp(e)
        for v in (250, 1000):
            self.assertTrue(any(p.startswith('world_overrides.lock_timeouts[0].lock_timeout_ms:') for p in
                                executor.validate(ov(lambda w: w['lock_timeouts'][0].__setitem__('lock_timeout_ms', v)))))
        self.assertTrue(any(p.startswith('world_overrides.replicas[0].replicas:') for p in
                            executor.validate(ov(lambda w: w.__setitem__('replicas', [{'service': 'svc-orders', 'replicas': 4}])))))
        e = copy.deepcopy(self.e)
        for doc in (e['experiment_options'], e['world_overrides']):
            doc['targeted_load'] = [{'service': 'svc-orders', 'milli_rps': 1600}]
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        e['world_overrides_sha256'] = common.sha256_obj(e['world_overrides'])
        self.assertIn('experiment_options.targeted_load: front door 1500 + targeted 1600 milli-rps exceeds the 3000 ingress ceiling',
                      executor.validate(restamp(e)))

    def test_go_constants(self):
        ex = go_src('arena/internal/episodeharness/experiment_options.go')
        ov = go_src('arena/internal/worldgen/overrides.go')
        on = go_src('arena/internal/episodeharness/onset.go')
        ad = go_src('arena/internal/episodeharness/adaptive.go')
        self.assertIn('MaxExperimentWindow = %d * time.Second' % executor.MAX_WINDOW_S, ex)
        self.assertIn('MinOnsetAfterBaseline = %d * time.Second' % executor.MIN_ONSET_AFTER_BASELINE_S, ex)
        self.assertRegex(on, r'MinBaselineBeforeOnset\s*=\s*2 \* time.Minute')
        self.assertEqual(executor.MIN_BASELINE_S, 120)
        self.assertIn('const WorldOverridesSchema = "%s"' % executor.OVERRIDES_SCHEMA, ov)
        for name, v in (('MaxReplicaOverride', executor.MAX_REPLICAS), ('MinLockTimeoutMs', executor.MIN_LOCK_TIMEOUT_MS),
                        ('MaxLockTimeoutMs', executor.MAX_LOCK_TIMEOUT_MS), ('MaxTargetedStreams', _v.MAX_TARGETED_STREAMS),
                        ('MaxTargetedStreamMilliRPS', _v.MAX_TARGETED_STREAM_MILLI_RPS)):
            self.assertRegex(ov, r'%s\s*=\s*%d\b' % (name, v))
        self.assertIn('const IngressCeilingMilliRPS = %d' % _v.INGRESS_CEILING_MILLI_RPS, ov)
        go_fields = re.findall(r'^\t(\w+)\s+(?:int|time\.Duration)\s*$', ad.split('type PhasePolicy struct')[1].split('\n}')[0], re.M)
        snake = [re.sub(r'(?<!^)(?=[A-Z])', '_', f).lower() for f in go_fields]
        self.assertEqual([f[:-2] if f.endswith('_s') else f for f in executor.PHASE_POLICY_FIELDS], snake)
        self.assertEqual(go_src('arena/internal/traffic/traffic.go').count('`json:"milli_rps"`'), 1)


class EvaluationI6(unittest.TestCase):
    def test_dispositions(self):
        r = evaluation.example()
        bad = copy.deepcopy(r)
        bad['checks'][0]['independent_value'] = 0.42
        why = evaluation.validate(restamp(bad))
        self.assertTrue(any(p.startswith('checks[0].agree: must be False') for p in why))
        bad['checks'][0]['agree'] = False
        why = evaluation.validate(restamp(bad))
        self.assertIn('disposition: a driver / independent disagreement is INVALID', why)
        bad['disposition'], bad['reasons'] = 'INVALID', ['F04-SLOT-OP-RATE: driver 0.41 vs independent 0.42']
        self.assertEqual(evaluation.validate(restamp(bad)), [])
        bad = copy.deepcopy(r)
        bad['checks'][1]['driver_verdict'] = bad['checks'][1]['verdict'] = 'MISSING'
        self.assertIn('disposition: TRAINABLE needs every check PASS and agreed and the driver outcome PASS', evaluation.validate(restamp(bad)))
        bad['disposition'] = 'INCONCLUSIVE'
        self.assertIn('reasons: a non-TRAINABLE disposition states its reasons', evaluation.validate(restamp(bad)))
        bad['disposition'] = 'REJECT'
        self.assertIn('disposition: REJECT needs a FAIL check', evaluation.validate(restamp(bad)))
        inf = dict(r, checks=[], driver=None, disposition='INFEASIBLE', reasons=['STATISTICAL_POWER: no window reaches n_required'])
        self.assertEqual(evaluation.validate(restamp(inf)), [])
        self.assertEqual(set(evaluation.DISPOSITIONS), {'TRAINABLE', 'REJECT', 'INVALID', 'INCONCLUSIVE', 'INFEASIBLE'})

    def test_q01_statuses(self):
        src = go_src('arena/internal/factory/quiescence/evaluate.go')
        for s in evaluation.CHECK_VERDICTS + evaluation.DRIVER_OUTCOMES:
            self.assertIn('"%s"' % s, src)


class CompoundI7(unittest.TestCase):
    def test_rules(self):
        s = compound.example()
        cases = [
            (lambda q: q['members'][0]['schedule'].__setitem__('after', {'step': 'b', 'edge': 'end', 'delay_s': 0}), 'members[0].schedule: exactly one of at_s or after'),
            (lambda q: q['members'][1]['schedule']['after'].__setitem__('step', 'zz'), 'members[1].schedule.after.step: zz is not a member'),
            (lambda q: q.__setitem__('propagation_edges', []), 'propagation_edges: a causal_chain declares at least one propagation edge'),
            (lambda q: q['members'][2].__setitem__('step_id', 'a'), 'members: step_id must be unique'),
            (lambda q: q['members'][2]['target'].update(service='svc-orders', slot='pg-main'), 'shared_budget.disjoint_targets: two members share a target'),
            (lambda q: q['members'].__setitem__(slice(1, None), []), 'members: must be a list of 2..8 items'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                bad = copy.deepcopy(s)
                mut(bad)
                self.assertIn(msg, compound.validate(restamp(bad)))
        bad = copy.deepcopy(s)
        bad['members'][0]['schedule'] = {'after': {'step': 'b', 'edge': 'start', 'delay_s': 0}, 'duration_s': 60, 'clear': 'by_end'}
        bad['members'][2]['schedule'] = {'after': {'step': 'a', 'edge': 'start', 'delay_s': 0}, 'duration_s': 60, 'clear': 'by_end'}
        why = compound.validate(restamp(bad))
        self.assertIn('members: at least one member has an absolute at_s', why)
        self.assertTrue(any('form a cycle' in p for p in why))

    def test_mirrors_compound_module(self):
        from factory import compound as cmod
        self.assertEqual(compound.RELATIONSHIPS, cmod.RELATIONSHIPS)
        self.assertEqual(set(compound.SIGNALS), set(cmod.SIGNALS))


class WorldFaultI1I2(unittest.TestCase):
    def test_profile_reuses_v1_validation(self):
        p = world.example_profile()
        bad = copy.deepcopy(p)
        bad['topology']['class'] = 'blob'
        self.assertTrue(any(x.startswith('v1 profile: topology.class') for x in world.validate(restamp(bad))))
        bad = copy.deepcopy(p)
        bad['services'][1]['role'] = 'front_door'
        self.assertTrue(any(x.startswith('services: exactly one front_door') for x in world.validate(restamp(bad))))
        bad = copy.deepcopy(p)
        bad['dependency_graph']['edges'][0]['to'] = 'svc-none'
        self.assertIn('dependency_graph.edges[0]: frontdoor -> svc-none names a service the world does not have', world.validate(restamp(bad)))
        bad = copy.deepcopy(p)
        bad['world']['generator'] = None
        self.assertIn('world.generator / world.bundle_sha256: a worldgen world names its generator and bundle', world.validate(restamp(bad)))
        bad = copy.deepcopy(p)
        bad['traffic_plan']['targeted_load'] = [{'service': 'frontdoor', 'milli_rps': 10}]
        self.assertIn('traffic_plan.targeted_load: frontdoor is not a non-front-door service of the world', world.validate(restamp(bad)))
        from factory import profile
        self.assertEqual(profile.validate(world.v1_view(p)), [])
        self.assertEqual(set(world.V1_KEYS) | {'schema'}, set(profile.REQUIRED))

    def test_measurement_segment_rules(self):
        m = world.example_measurement()
        cases = [
            (lambda s: s.__setitem__('end', s['start']), 'segments[0]: end <= start'),
            (lambda s: s['target'].__setitem__('errors', [0, 0, 0]), 'segments[0].target: requests and errors must be per-window series of one length'),
            (lambda s: s['namespace'].__setitem__('errors', [41, 0, 0, 0]), 'segments[0].namespace: errors exceed requests in a window'),
            (lambda s: s.pop('histogram_bounds_s'), 'segments[0].histogram_bounds_s.target: is required with latency.target (histogram resolution)'),
            (lambda s: s['latency']['target'].__setitem__('0.07', 1), "segments[0].latency.target: buckets ['0.07'] are not in histogram_bounds_s"),
            (lambda s: s['files_read'].__setitem__('extra.json', '9' * 64), 'segments[0].sha256: is not the sha256 of files_read'),
            (lambda s: s.__setitem__('phase', 'effect'), "segments[0].phase: 'effect' must be one of ['discovery', 'profiling', 'healthy_episode', 'baseline', 'pre_injection']"),
            (lambda s: s.__setitem__('end', '2026-11-04T09:14:00Z'), 'segments[0]: ends after measured_at'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                bad = copy.deepcopy(m)
                mut(bad['segments'][0])
                self.assertIn(msg, world.validate(restamp(bad)))

    def test_segment_field_names_are_derive_names(self):
        from factory import derive
        self.assertEqual(world.PRE_INJECTION_PHASES, derive.PRE_INJECTION_PHASES)
        self.assertEqual(derivation.MODES, derive.MODES)
        self.assertEqual(_v.PROVENANCES, derive.PROVENANCES)
        from factory import contract_builder, profile
        self.assertEqual(_v.PROVENANCES, contract_builder.PROVENANCES)
        self.assertEqual(world.DEP_SOURCES, profile.DEP_SOURCES)
        seg = world.SEGMENT
        self.assertEqual(set(seg.required) | set(seg.optional) - {'histogram_bounds_s', 'files_read', 'slots', 'design_effect', 'services'},  # iface-only
                         {'evidence_id', 'episode_id', 'phase', 'start', 'end', 'step_s', 'source', 'sha256', 'target', 'namespace',
                          'latency', 'latency_windows', 'slot', 'queue', 'scrape'})
        self.assertEqual(set(seg.optional['queue'].required), {'depth', 'consumed', 'handler_s'})
        self.assertEqual(set(derive.check_prospective({'freeze_at': '2026-11-04T10:00:00Z', 'evidence': world.example_measurement()['segments'],
                                                       'science': {'declared_at': '2026-11-04T08:00:00Z'}})), set())

    def test_fault_requirements_rules(self):
        f = fault.example()
        cases = [
            (lambda q: q.__setitem__('actuator', 'F-POD-CRASH'), 'actuator / name: F-POD-CRASH / DB_LOCK_CONTENTION is not the registry F-PG-LOCK-CONTENTION / DB_LOCK_CONTENTION'),
            (lambda q: q.__setitem__('status', 'REFUSED'), 'refusal: required exactly when status is REFUSED'),
            (lambda q: q['signals'][0].__setitem__('direction', 'increase'), 'signals: effect slot_op_rate_ratio direction increase contradicts mechanism.moves decrease'),
            (lambda q: q['holds'][0].__setitem__('enforced_at', 'PLANNING'), "holds[0].enforced_at: must be 'AUTHORIZATION'"),
            (lambda q: q['quiescence'].__setitem__('queue', True), 'quiescence.rules: K0-K7 / R0-R5 are named exactly when queue quiescence is needed'),
            (lambda q: q['target_eligibility'].__setitem__('eligible', []), 'target_eligibility.eligible: a REQUIREMENTS record names at least one eligible target (else REFUSED TOPOLOGY)'),
            (lambda q: q['signals'][0].__setitem__('metric', 'nope'), 'signals[0].metric: nope is not in the I10 metric catalogue'),
        ]
        for mut, msg in cases:
            with self.subTest(msg=msg):
                bad = copy.deepcopy(f)
                mut(bad)
                self.assertIn(msg, fault.validate(restamp(bad)))
        ref = dict(f, status='REFUSED', refusal={'class': 'TOPOLOGY', 'reason': 'no postgres slot', 'numbers': {'postgres_slots': 0}})
        self.assertEqual(fault.validate(restamp(ref)), [])
        from factory import families
        self.assertLessEqual({v['remediation'] for v in families.FAMILIES.values()}, set(fault.REMEDIATION_CLASSES))


class MetricsI10(unittest.TestCase):
    def test_q01_set_pinned_to_go(self):
        src = go_src('arena/internal/factory/quiescence/tolerances.go')
        block = src.split('var Metrics = map[string]string{')[1].split('\n}')[0]
        consts = dict(re.findall(r'(Metric\w+)\s*=\s*"([a-z0-9_]+)"', src))
        go = {consts[k] for k in re.findall(r'^\t(Metric\w+):', block, re.M)}
        self.assertEqual(go, set(metrics.Q01_V3_METRICS))
        self.assertEqual({n for n, e in metrics.CATALOGUE.items() if e['q01_v3_supported']}, set(metrics.Q01_V3_METRICS))

    def test_mechanism_metrics_present(self):
        need = {'target_pod_replaced', 'target_readiness_gap_s', 'target_http_p95_delta_s', 'ns_internal_http_rate_ratio',
                'target_non2xx_exact_binomial', 'slot_lock_wait_fraction', 'slot_lock_timeout_rate', 'slot_op_rate_ratio',
                'slot_datastore_p95_delta_s', 'slot_queue_growth_rate', 'slot_queue_arrival_rate', 'slot_queue_consume_rate_ratio',
                'compound_overlap_error_ratio_excess', 'compound_member_attribution'}
        self.assertLessEqual(need, metrics.names())
        from factory import derive
        for fam, mech in derive.MECHANISMS.items():
            for m in mech['moves']:
                self.assertIn(m, metrics.CATALOGUE)
                self.assertIn(fam, metrics.CATALOGUE[m]['families'], (fam, m))
        for fam in ('F%02d' % i for i in range(1, 10)):
            self.assertTrue(any(fam in e['families'] for e in metrics.CATALOGUE.values()), fam)

    def test_catalogue_rules(self):
        c = metrics.example()
        bad = copy.deepcopy(c)
        bad['metrics']['slot_queue_growth_rate']['q01_v3_supported'] = True
        self.assertTrue(any(p.startswith('metrics.slot_queue_growth_rate: q01_v3_supported only') for p in metrics.validate(restamp(bad))))
        bad = copy.deepcopy(c)
        bad['metrics']['slot_queue_growth_rate']['families'] = []
        self.assertIn('metrics.slot_queue_growth_rate: names no family (only a compound_only metric may)', metrics.validate(restamp(bad)))


class IdentityI9(unittest.TestCase):
    def test_identity(self):
        from factory import seeds
        self.assertEqual(identity.LEDGER_SCHEMA, seeds.LEDGER_SCHEMA)
        r = identity.example()
        c = contract.example_frozen()
        self.assertEqual(r['contract_sha256'], c['scientific_sha256'])
        self.assertEqual(r['executor_config_sha256'], executor.example(c['scientific_sha256'])['content_sha256'])
        bad = copy.deepcopy(r)
        bad['seed_ledger']['consume_event_sha256'] = None
        self.assertIn('seed_ledger.consume_event_sha256: an evaluated episode references its CONSUME event', identity.validate(restamp(bad)))
        self.assertTrue(any(p.startswith('seed:') for p in identity.validate(restamp(dict(r, seed=-1)))))

    def test_cross_references_consistent(self):
        c = contract.example_frozen()
        e = executor.example()
        self.assertEqual(e['contract_sha256'], c['scientific_sha256'])
        self.assertEqual(c['executor']['sha256'], e['content_sha256'])
        self.assertEqual(evaluation.example()['contract_sha256'], c['scientific_sha256'])
        self.assertEqual(connector.example()['contract_sha256'], c['scientific_sha256'])
        self.assertEqual(derivation.example_input()['science_policy']['sha256'], c['acceptance']['tolerances']['policy_sha256'])


def has(why, prefix):
    return any(p.startswith(prefix) for p in why)


class Revision11(unittest.TestCase):
    """Interface revision 1.1 (iface/CHANGES.md): additive optional fields (a positive and a negative case each) and the I8 tightening."""

    # 1.2 FIX rules (CHANGES.md): the frozen 1.0 / 1.1 examples carried non-cumulative latency le maps and an I7 causal_chain whose
    # schedule order contradicted its propagation edge; exactly these two examples are refused, with exactly these reasons.
    # 1.3 FIX rules: every frozen I4 example (1.0 / 1.1 / 1.2) carried a free-text rank_rule (now the enum bonferroni |
    # holm_stepdown), and its scientific_sha256 included acceptance.tolerances.path (test_old_i4_examples_fix_reasons); the 1.2 I5
    # example carried a drain_policy looser than the arena DefaultPolicy with no derivation.
    OLD_RANK_RULE = ('Holm step-down: the r-th smallest p-value of the m checks is tested at family_alpha / (m - r + 1); power is '
                     'computed at design_alpha = family_alpha / m')
    I4_RANK_RULE_REFUSAL = ["acceptance.checks[0].alpha_allocated.rank_rule: %r must be one of ['bonferroni', 'holm_stepdown']"
                            % OLD_RANK_RULE,
                            "acceptance.checks[1].alpha_allocated.rank_rule: %r must be one of ['bonferroni', 'holm_stepdown']"
                            % OLD_RANK_RULE]
    # 1.6 FIX (REVIEW-GO-SEMANTICS-GEN-B-DELTA-149edc6 N-1): the I5 examples since 1.2 carry a recovery_anchor without
    # max_inflight_s / max_inflight_provenance.
    I5_ANCHOR_REFUSAL = ['experiment_options.recovery_anchor.max_inflight_s: is required',
                         'experiment_options.recovery_anchor.max_inflight_provenance: is required']
    FIX_REFUSED = {
        ('1.3', 'executor-config.v1.json'): I5_ANCHOR_REFUSAL,
        ('1.4', 'executor-config.v1.json'): I5_ANCHOR_REFUSAL,
        ('1.5', 'executor-config.v1.json'): I5_ANCHOR_REFUSAL,
        ('1.0', 'experiment-contract.v2.json'): I4_RANK_RULE_REFUSAL,
        ('1.1', 'experiment-contract.v2.json'): I4_RANK_RULE_REFUSAL,
        ('1.2', 'experiment-contract.v2.json'): I4_RANK_RULE_REFUSAL,
        ('1.2', 'executor-config.v1.json'): I5_ANCHOR_REFUSAL,     # structural (1.6) first; the 1.3 drain refusal is a rule
        ('1.2*', 'executor-config.v1.json'): ['experiment_options.drain_policy: queue_depth_floor, lookback_s looser than the arena '
                                              'DefaultPolicy; a looser policy carries its derivation'],
        ('1.0', 'compound-spec.v1.json'): ['members[2]: causal_chain schedule order is causal order (plan.go): c must start strictly '
                                           'after b starts (60 s) and before it ends (180 s), not at 30 s'],
        ('1.0', 'world-measurement.v1.json'): ['segments[0].latency.target: le counts must be cumulative (non-decreasing in le)'],
        ('1.1', 'compound-spec.v1.json'): ['members[2]: causal_chain schedule order is causal order (plan.go): c must start strictly '
                                           'after b starts (60 s) and before it ends (180 s), not at 30 s'],
        ('1.1', 'world-measurement.v1.json'): ['segments[0].slots.svc-orders/pg-main.latency: le counts must be cumulative '
                                               '(non-decreasing in le)',
                                               'segments[0].latency.target: le counts must be cumulative (non-decreasing in le)'],
    }

    def test_v10_examples_still_validate(self):
        for rev in ('1.0', '1.1', '1.2', '1.3', '1.4', '1.5'):
            d = os.path.join(os.path.dirname(iface.EXAMPLES_DIR), 'examples-' + rev)
            names = sorted(os.listdir(d))
            # 1.3 adds the SYNTHETIC FROZEN I4 example, 1.5 amplification-evidence.v1
            self.assertEqual(len(names), {'1.3': 13, '1.4': 13, '1.5': 14}.get(rev, 12))
            for n in names:
                with self.subTest(rev=rev, file=n), open(os.path.join(d, n)) as f:
                    self.assertEqual(iface.validate_any(json.load(f)), self.FIX_REFUSED.get((rev, n), []))
        # the 1.2 I5 example, its anchor completed, is still refused for its 1.3 drain reason
        with open(os.path.join(os.path.dirname(iface.EXAMPLES_DIR), 'examples-1.2', 'executor-config.v1.json')) as f:
            e = json.load(f)
        e['experiment_options']['recovery_anchor'].update(max_inflight_s=300, max_inflight_provenance='DECLARED')
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        self.assertEqual(executor.validate(restamp(e)), self.FIX_REFUSED[('1.2*', 'executor-config.v1.json')])

    def test_old_i4_examples_fix_reasons(self):
        """Past the rank_rule refusal, an older I4 example is refused for the 1.3 scientific-view change (its recorded
        scientific_sha256 hashed acceptance.tolerances.path) and, being ADMITTED, for the missing measurement seal (no policy adoption is read: Rule 4)."""
        for rev in ('1.0', '1.1', '1.2'):
            with self.subTest(rev=rev), open(os.path.join(os.path.dirname(iface.EXAMPLES_DIR), 'examples-' + rev,
                                                          'experiment-contract.v2.json')) as f:
                c = json.load(f)
            self.assertEqual(c['acceptance']['tolerances']['path'], 'contracts/small-sparse-s4711.F04.c1/Q01-TOLERANCES.json')
            self.assertNotEqual(contract.scientific_sha256(c), c['scientific_sha256'])
            old_view = {k: v for k, v in c.items() if k not in contract.POST_FREEZE_KEYS}      # the 1.2 view: path included
            old_view['lifecycle'] = {k: v for k, v in c['lifecycle'].items() if k != 'admission'}
            self.assertEqual(common.sha256_obj(old_view), c['scientific_sha256'])
            for k in c['acceptance']['checks']:
                k['alpha_allocated']['rank_rule'] = 'holm_stepdown'
            self.assertEqual(contract.validate(restamp(c)), [
                'scientific_sha256: is not the sha256 of the scientific view (contract.scientific_view)',
                'measurement_seal: a FROZEN / ADMITTED contract records the seal of its pre-injection measurement (status ADMITTED)'])

    # ---- I1 world-profile.v2
    def test_edge_timeout_ms(self):
        p = world.example_profile()
        self.assertEqual(p['dependency_graph']['edges'][0]['timeout_ms'], 1000)
        bad = copy.deepcopy(p)
        bad['dependency_graph']['edges'][0]['timeout_ms'] = 0
        self.assertTrue(has(world.validate(restamp(bad)), 'dependency_graph.edges[0].timeout_ms:'))

    def test_datastores_lock_timeout(self):
        p = world.example_profile()
        self.assertEqual(p['datastores'][0]['lock_timeout_ms'], 500)
        for v in (250, 1000):
            bad = copy.deepcopy(p)
            bad['datastores'][0]['lock_timeout_ms'] = v
            self.assertTrue(has(world.validate(restamp(bad)), 'datastores[0].lock_timeout_ms:'))
        ok = copy.deepcopy(p)
        ok['datastores'][0]['lock_timeout_ms'] = None
        self.assertEqual(world.validate(restamp(ok)), [])
        bad = copy.deepcopy(p)
        bad['services'][1]['datastore_slots'][0]['technology'] = bad['datastores'][0]['technology'] = 'cache.redis'
        self.assertIn('datastores[0].lock_timeout_ms: only a db.postgres datastore has a lock timeout', world.validate(restamp(bad)))
        bad = copy.deepcopy(p)
        bad['datastores'][0]['name'] = 'pg-other'
        self.assertIn('datastores[0]: pg-other (db.postgres) is not a datastore slot of a service', world.validate(restamp(bad)))

    def test_telemetry_histogram_bounds(self):
        p = world.example_profile()
        self.assertIn('http_request_duration_seconds', p['telemetry_cadence']['histogram_bounds_s'])
        bad = copy.deepcopy(p)
        bad['telemetry_cadence']['histogram_bounds_s']['datastore_duration_seconds'] = [0.1, 0.05]
        self.assertIn('telemetry_cadence.histogram_bounds_s.datastore_duration_seconds: must be strictly ascending', world.validate(restamp(bad)))
        bad = copy.deepcopy(p)
        bad['telemetry_cadence']['histogram_bounds_s'] = {'HTTP': [0.1]}
        self.assertTrue(has(world.validate(restamp(bad)), 'telemetry_cadence.histogram_bounds_s: key'))

    # ---- I1 world-measurement.v1
    def _seg(self, mut):
        m = copy.deepcopy(world.example_measurement())
        mut(m['segments'][0])
        return world.validate(restamp(m))

    def test_slots(self):
        self.assertIn('svc-orders/pg-main', world.example_measurement()['segments'][0]['slots'])
        self.assertTrue(has(self._seg(lambda s: s['slots'].__setitem__('pg-main', {'kind': 'datastore'})), 'segments[0].slots: key'))
        self.assertIn("segments[0].slots.svc-orders/pg-main: a datastore slot carries no ['depth'] series",
                      self._seg(lambda s: s['slots']['svc-orders/pg-main'].__setitem__('depth', [0])))
        self.assertIn('segments[0].slots.svc-orders/pg-main.histogram_bounds_s: is required with latency (histogram resolution)',
                      self._seg(lambda s: s['slots']['svc-orders/pg-main'].pop('histogram_bounds_s')))
        self.assertIn('segments[0].slots.svc-orders/pg-main: timeouts must be a per-window series of the ops length, never above ops',
                      self._seg(lambda s: s['slots']['svc-orders/pg-main'].__setitem__('timeouts', [13, 0, 0, 0])))
        self.assertIn('segments[0].slots.svc-orders/pg-main.latency: buckets must be in strictly ascending histogram_bounds_s',
                      self._seg(lambda s: s['slots']['svc-orders/pg-main']['latency'].__setitem__('0.02', 1)))
        self.assertTrue(has(self._seg(lambda s: s['slots']['svc-worker/orders-q'].__setitem__('kind', 'cache')),
                            'segments[0].slots.svc-worker/orders-q.kind:'))

    def test_design_effect(self):
        self.assertEqual(world.example_measurement()['segments'][0]['design_effect']['value'], 1.4)
        self.assertTrue(has(self._seg(lambda s: s['design_effect'].__setitem__('value', 0)), 'segments[0].design_effect.value:'))
        self.assertIn('segments[0].design_effect.method: is required', self._seg(lambda s: s['design_effect'].pop('method')))

    def test_arrival_counts(self):
        q = {'depth': [0, 1, 0, 0], 'consumed': [6, 7, 6, 6], 'handler_s': [0.1, 0.1, 0.1, 0.1], 'arrival_counts': [6, 8, 5, 6]}
        self.assertEqual(self._seg(lambda s: s.__setitem__('queue', dict(q))), [])
        self.assertIn('segments[0].queue: arrival_counts / consumed / handler_s must be per-window series of one length',
                      self._seg(lambda s: s.__setitem__('queue', dict(q, arrival_counts=[6]))))
        self.assertIn('segments[0].slots.svc-worker/orders-q: arrival_counts / consumed / handler_s must be per-window series of one length',
                      self._seg(lambda s: s['slots']['svc-worker/orders-q'].__setitem__('arrival_counts', [1, 2])))
        self.assertTrue(has(self._seg(lambda s: s.__setitem__('queue', dict(q, arrival_counts=[-1, 0, 0, 0]))), 'segments[0].queue.arrival_counts[0]:'))

    def test_handler_mean_s(self):
        q = {'depth': [0], 'consumed': [6], 'handler_s': [0.1], 'handler_mean_s': 0.016}
        self.assertEqual(self._seg(lambda s: s.__setitem__('queue', dict(q))), [])
        self.assertTrue(has(self._seg(lambda s: s.__setitem__('queue', dict(q, handler_mean_s=-0.1))), 'segments[0].queue.handler_mean_s:'))
        self.assertTrue(has(self._seg(lambda s: s['slots']['svc-worker/orders-q'].__setitem__('handler_mean_s', 'x')),
                            'segments[0].slots.svc-worker/orders-q.handler_mean_s:'))

    # ---- I2 fault-requirements.v1
    def _fault(self, mut):
        f = copy.deepcopy(fault.example())
        mut(f)
        return fault.validate(restamp(f))

    def test_fault_derivation(self):
        self.assertEqual(len(fault.example()['derivation']['inputs']), 2)
        self.assertIn('derivation.formula: is required', self._fault(lambda f: f['derivation'].pop('formula')))
        self.assertTrue(has(self._fault(lambda f: f['derivation']['inputs'].append({'schema': 'x', 'sha256': 'nothex'})),
                            'derivation.inputs[2].sha256:'))

    def test_fault_produced_at_may_equal_profile(self):
        self.assertEqual(self._fault(lambda f: f.__setitem__('produced_at', world.example_profile()['produced_at'])), [])
        self.assertTrue(has(self._fault(lambda f: f.__setitem__('produced_at', '2026-11-04T09:00:00+00:00')), 'produced_at:'))

    def test_compound_roles_allowed(self):
        for ok in (['A'], ['B'], ['A', 'B'], ['any']):
            self.assertEqual(self._fault(lambda f: f.__setitem__('compound_roles_allowed', ok)), [], ok)
        self.assertEqual(self._fault(lambda f: f.pop('compound_roles_allowed')), [])
        for bad in (['any', 'A'], ['A', 'A']):
            self.assertIn("compound_roles_allowed: distinct role labels from A-Z, or exactly ['any']",
                          self._fault(lambda f: f.__setitem__('compound_roles_allowed', bad)))
        self.assertTrue(has(self._fault(lambda f: f.__setitem__('compound_roles_allowed', ['c'])), 'compound_roles_allowed[0]:'))
        self.assertEqual(self._fault(lambda f: f.__setitem__('compound_roles_allowed', ['C'])), [])    # 1.10: labels A-Z
        self.assertTrue(has(self._fault(lambda f: f.__setitem__('compound_roles_allowed', [])), 'compound_roles_allowed:'))

    def test_effect_window_s(self):
        self.assertEqual(self._fault(lambda f: f.__setitem__('effect_window_s', 120)), [])
        for v in (0, 3600, True):
            self.assertTrue(has(self._fault(lambda f: f.__setitem__('effect_window_s', v)), 'effect_window_s:'), v)

    # ---- I3 science-policy.v1
    def _pol(self, mut):
        p = copy.deepcopy(derivation.example_policy())
        mut(p)
        return derivation.validate(restamp(p))

    def test_attenuation(self):
        self.assertEqual(derivation.example_policy()['attenuation']['value'], 0.8)
        self.assertEqual(self._pol(lambda p: p['attenuation'].__setitem__('value', 1.0)), [])
        for v in (0, 1.5):
            self.assertTrue(has(self._pol(lambda p: p['attenuation'].__setitem__('value', v)), 'attenuation.value:'), v)
        self.assertIn('attenuation.justification: is required', self._pol(lambda p: p['attenuation'].pop('justification')))

    def test_count_assurance(self):
        self.assertEqual(self._pol(lambda p: p['count_assurance'].__setitem__('level', 0.99)), [])
        for v in (0, 1.0):
            self.assertTrue(has(self._pol(lambda p: p['count_assurance'].__setitem__('level', v)), 'count_assurance.level:'), v)

    def test_telemetry_alpha(self):
        self.assertEqual(self._pol(lambda p: p.pop('telemetry_alpha')), [])
        for v in (0, 1, '0.01'):
            self.assertTrue(has(self._pol(lambda p: p.__setitem__('telemetry_alpha', v)), 'telemetry_alpha:'), v)

    # ---- I5 executor-config.v1 world_overrides.latency_buckets (B)
    def _lb(self, lb):
        e = copy.deepcopy(executor.example())
        e['world_overrides']['latency_buckets'] = lb
        e['world_overrides_sha256'] = common.sha256_obj(e['world_overrides'])
        return executor.validate(restamp(e))

    def test_latency_buckets_positive(self):
        lb = executor.example()['world_overrides']['latency_buckets']
        self.assertEqual(lb, executor.log_buckets(0.001, 10.0, 0.5))
        for args in ((0.0001, 30, 0.25), (0.005, 2.5, 1.0), (0.001, 1.0, 0.15), (0.0001, 0.0005, 0.6)):
            with self.subTest(args=args):
                b = executor.log_buckets(*args)
                if 4 <= len(b['bounds_s']) <= 64:
                    self.assertEqual(self._lb(b), [])
        e = copy.deepcopy(executor.example())
        e['world_overrides'] = {'schema': executor.OVERRIDES_SCHEMA, 'latency_buckets': executor.log_buckets(0.001, 10.0, 0.5)}
        e['experiment_options']['targeted_load'] = []
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        e['world_overrides_sha256'] = common.sha256_obj(e['world_overrides'])
        self.assertEqual(executor.validate(restamp(e)), [])

    def test_latency_buckets_negative(self):
        good = executor.log_buckets(0.001, 10.0, 0.5)
        at = 'world_overrides.latency_buckets'
        b = good['bounds_s']
        cases = [
            (dict(good, bounds_s=[0.002] + b[1:]), at + '.bounds_s[0]: must equal min_s'),
            (dict(good, bounds_s=b[:5] + [round(b[5] * 1.001, 9)] + b[6:]), at + '.bounds_s: consecutive ratios at [4, 5] are not 1 + relative_width within 1e-05'),
            (dict(good, bounds_s=b + [executor.round6(b[-1] * 1.5)]), at + '.bounds_s: the last bound must be the first bound >= max_s'),
            (dict(good, bounds_s=b[:-1]), at + '.bounds_s: the last bound must be the first bound >= max_s'),
            (dict(good, bounds_s=[0.001, 0.0015, 0.00225, 0.0033750001] + b[4:]), at + '.bounds_s: values [3] are not rounded to 6 significant digits'),
            (dict(good, relative_width=0.5000001), at + '.relative_width: must be rounded to 6 significant digits'),
            (dict(executor.log_buckets(0.02, 0.05, 0.25), min_s=0.02, max_s=0.02), at + '.min_s: must be below max_s'),
        ]
        for lb, msg in cases:
            with self.subTest(msg=msg):
                self.assertIn(msg, self._lb(lb))
        for k, v in (('rule', 'arena.telemetry.latency-buckets.linear.v1'), ('min_s', 0.00005), ('max_s', 31), ('relative_width', 0.01),
                     ('relative_width', 1.5), ('bounds_s', b[:3]), ('bounds_s', [b[0]] * 65)):
            with self.subTest(field=k, value=v):
                self.assertTrue(has(self._lb(dict(good, **{k: v})), '%s.%s' % (at, k)))
        self.assertIn(at + '.bounds_s: is required', self._lb({k: v for k, v in good.items() if k != 'bounds_s'}))

    # ---- I10 metric-catalogue.v1
    def test_new_catalogue_entries(self):
        new = ('ns_http_p95_rel_delta', 'ns_request_rate', 'baseline_non2xx_level', 'baseline_queue_level', 'kafka_offset_lag_growth',
               'kafka_position_advance', 'slot_queue_handler_mean_s', 'queue_arrival_count', 'slot_lock_timeout_rate', 'slot_lock_wait_fraction')
        src = go_src('arena/internal/factory/quiescence/tolerances.go').split('var Metrics = map[string]string{')[1].split('\n}')[0]
        for n in new:
            with self.subTest(metric=n):
                e = metrics.CATALOGUE[n]
                self.assertFalse(e['q01_v3_supported'])
                self.assertNotIn('"%s"' % n, src)
                self.assertTrue(e['families'])
        self.assertEqual(metrics.CATALOGUE['slot_queue_handler_mean_s']['families'], ['F07', 'F08'])
        self.assertIn('queue_kafka_partition_offset', metrics.CATALOGUE['kafka_offset_lag_growth']['source']['series'])
        self.assertIn('KafkaPartitionOffsetMetric = "queue_kafka_partition_offset"', go_src('arena/internal/telemetry/kafka_offsets.go'))
        bad = copy.deepcopy(metrics.example())
        bad['metrics']['kafka_offset_lag_growth']['q01_v3_supported'] = True
        self.assertTrue(has(metrics.validate(restamp(bad)), 'metrics.kafka_offset_lag_growth: q01_v3_supported only'))
        bad = copy.deepcopy(metrics.example())
        bad['metrics']['ns_request_rate']['statistic'] = 'velocity'
        self.assertTrue(has(metrics.validate(restamp(bad)), 'metrics.ns_request_rate.statistic:'))

    # ---- I4 executor placeholder
    def test_executor_placeholder_only_in_draft(self):
        c = contract.example()                                  # 1.3: the canonical DRAFT carries the placeholder
        self.assertEqual((c['status'], c['executor']['sha256']), ('DRAFT', '0' * 64))
        self.assertEqual(contract.validate(c), [])
        for st, base in (('FROZEN', contract.example_frozen()), ('ADMITTED', admitted())):
            bad = copy.deepcopy(base)
            bad['executor'] = {'schema': bad['executor']['schema'], 'sha256': '0' * 64}
            self.assertIn('executor.sha256: the 64-zero placeholder is allowed only while status is DRAFT (status %s)' % st,
                          contract.validate(reseal(bad)))

    # ---- I8 tightening (REVIEW-CONNECTOR-GEN-E-e8934d7)
    def test_grant_excludes_recovery_evaluation(self):
        g = connector.example()
        self.assertNotIn('RECOVERY_EVALUATION', g['allowed_lifecycle_states'])
        self.assertEqual(connector.GRANT_STATES, ('OBSERVATION', 'REMEDIATION'))
        for states in (['RECOVERY_EVALUATION'], ['OBSERVATION', 'RECOVERY_EVALUATION']):
            why = connector.validate(restamp(dict(g, allowed_lifecycle_states=states)))
            self.assertTrue(has(why, 'allowed_lifecycle_states[%d]:' % (len(states) - 1)), why)
        self.assertEqual(connector.validate(restamp(dict(g, allowed_lifecycle_states=['REMEDIATION']))), [])


class Revision12(unittest.TestCase):
    """Interface revision 1.2 (iface/CHANGES.md): additive optional fields (a positive and a negative case each) and two FIX rules."""

    def _prof(self, mut):
        p = copy.deepcopy(world.example_profile())
        mut(p)
        return world.validate(restamp(p))

    def _meas(self, mut):
        m = copy.deepcopy(world.example_measurement())
        mut(m)
        return world.validate(restamp(m))

    # ---- I1 world-profile.v2
    def test_consumer_concurrency_and_rps(self):
        q = world.example_profile()['services'][2]['queue_slots'][0]
        self.assertEqual((q['consumer_concurrency']['value'], q['consumer_rps']['provenance']), (1, 'MEASURED'))
        self.assertEqual(self._prof(lambda p: p['services'][2]['queue_slots'][0].__setitem__(
            'consumer_rps', {'value': 40, 'provenance': 'ESTIMATE'})), [])
        self.assertTrue(has(self._prof(lambda p: p['services'][2]['queue_slots'][0]['consumer_concurrency'].__setitem__('value', 0)),
                            'services[2].queue_slots[0].consumer_concurrency.value:'))
        self.assertTrue(has(self._prof(lambda p: p['services'][2]['queue_slots'][0]['consumer_rps'].__setitem__('provenance', 'GUESS')),
                            'services[2].queue_slots[0].consumer_rps.provenance:'))

        def producer(p):
            p['services'][2]['queue_slots'][0]['role'] = 'producer'
        self.assertIn('services[2].queue_slots[0]: consumer_concurrency / consumer_rps describe a consumer slot only', self._prof(producer))

    def test_amplification_evidence(self):
        self.assertIn('amplification_evidence', world.example_profile()['dependency_graph']['edges'][0])
        self.assertEqual(self._prof(lambda p: p['dependency_graph']['edges'][0].__setitem__('amplification_evidence', None)), [])
        self.assertIn('dependency_graph.edges[1].amplification_evidence: a sync_http edge only', self._prof(
            lambda p: p['dependency_graph']['edges'][1].__setitem__('amplification_evidence', {'schema': 'x.v1', 'sha256': '1' * 64})))
        self.assertTrue(has(self._prof(lambda p: p['dependency_graph']['edges'][0]['amplification_evidence'].__setitem__('sha256', 'x')),
                            'dependency_graph.edges[0].amplification_evidence.sha256:'))

    def test_edge_retries_ops_per_request(self):
        e = world.example_profile()['dependency_graph']['edges'][0]
        self.assertEqual((e['retries']['value'], e['ops_per_request']['value']), (1, 1.0))
        self.assertEqual(self._prof(lambda p: p['dependency_graph']['edges'][1].__setitem__(
            'ops_per_request', {'value': 2.5, 'provenance': 'MEASURED'})), [])
        self.assertTrue(has(self._prof(lambda p: p['dependency_graph']['edges'][0]['retries'].__setitem__('value', -1)),
                            'dependency_graph.edges[0].retries.value:'))
        self.assertTrue(has(self._prof(lambda p: p['dependency_graph']['edges'][0]['ops_per_request'].pop('provenance')),
                            'dependency_graph.edges[0].ops_per_request.provenance: is required'))

    def test_runtime_control(self):
        self.assertIs(world.example_profile()['services'][1]['runtime_control']['value'], True)
        self.assertEqual(self._prof(lambda p: p['services'][2].__setitem__('runtime_control', {'value': False, 'provenance': 'DECLARED'})), [])
        self.assertTrue(has(self._prof(lambda p: p['services'][1]['runtime_control'].__setitem__('value', 1)),
                            'services[1].runtime_control.value:'))

    def test_release_runtime(self):
        self.assertEqual(world.example_profile()['release_runtime']['id'], 'r3')
        self.assertEqual(self._prof(lambda p: p.pop('release_runtime')), [])
        self.assertIn('release_runtime.sha256: is required', self._prof(lambda p: p['release_runtime'].pop('sha256')))

    def test_technology_tags(self):
        from factory import discovery
        self.assertEqual(world.TECH_TAGS, tuple(sorted(set(discovery.TECH_HINTS.values()))))
        self.assertLessEqual(set(world.WORLDGEN_KIND_TAGS.values()), set(world.TECH_TAGS))
        self.assertTrue(set(world.TAG_ALIASES.values()) <= set(world.TECH_TAGS) and not set(world.TAG_ALIASES) & set(world.TECH_TAGS))
        wg = ''.join(go_src(os.path.join('arena/internal/worldgen', n)) for n in sorted(os.listdir(os.path.join(REPO, 'arena/internal/worldgen')))
                     if n.endswith('.go') and not n.endswith('_test.go'))
        for kind in world.WORLDGEN_KIND_TAGS:
            self.assertIn('"%s"' % kind, wg)
        self.assertEqual(self._prof(lambda p: p['services'][1]['technology_hint'].append('obs.metrics')), [])
        self.assertIn("services[1].datastore_slots[0].technology: 'object.minio' is not a canonical technology tag; use 'objectstore.s3'",
                      self._prof(lambda p: p['services'][1]['datastore_slots'][0].__setitem__('technology', 'object.minio')))
        self.assertTrue(has(self._prof(lambda p: p['services'][2]['technology_hint'].__setitem__(0, 'queue.pulsar')),
                            "services[2].technology_hint[0]: 'queue.pulsar' is not a canonical technology tag"))

    # ---- I1 world-measurement.v1
    def test_services_series(self):
        sv = world.example_measurement()['segments'][0]['services']
        self.assertEqual(set(sv), {'svc-orders', 'svc-worker'})
        self.assertEqual(self._meas(lambda m: m['segments'][0]['services'].__setitem__('svc-x', {'requests': [1], 'errors': [1]})), [])
        self.assertIn('segments[0].services.svc-worker: errors exceed requests in a window',
                      self._meas(lambda m: m['segments'][0]['services']['svc-worker'].__setitem__('errors', [7, 0, 0, 0])))
        self.assertIn('segments[0].services.svc-worker: requests and errors must be per-window series of one length',
                      self._meas(lambda m: m['segments'][0]['services']['svc-worker'].__setitem__('errors', [0])))
        self.assertIn('segments[0].services.svc-orders.histogram_bounds_s: is required with latency (histogram resolution)',
                      self._meas(lambda m: m['segments'][0]['services']['svc-orders'].pop('histogram_bounds_s')))
        self.assertTrue(has(self._meas(lambda m: m['segments'][0]['services'].__setitem__('SVC', {'requests': [], 'errors': []})),
                            'segments[0].services: key'))

    def test_latency_maps_cumulative(self):
        self.assertEqual(world.example_measurement()['segments'][0]['latency']['target']['+Inf'], 30)
        msg = 'le counts must be cumulative (non-decreasing in le)'
        cases = [
            (lambda s: s['latency'].__setitem__('target', {'0.05': 20, '0.1': 9, '0.25': 1, '+Inf': 0}), 'segments[0].latency.target: ' + msg),
            (lambda s: s['slots']['svc-orders/pg-main'].__setitem__('latency', {'0.005': 30, '0.01': 15, '+Inf': 48}),
             'segments[0].slots.svc-orders/pg-main.latency: ' + msg),
            (lambda s: s['services']['svc-orders'].__setitem__('latency', {'0.05': 20, '0.1': 19, '+Inf': 30}),
             'segments[0].services.svc-orders.latency: ' + msg),
            (lambda s: s.__setitem__('latency_windows', {'target': [{'0.05': 3, '+Inf': 2}]}), 'segments[0].latency_windows.target[0]: ' + msg),
            (lambda s: s['latency'].__setitem__('target', {'0.05': 20, '0.1': 29}),
             'segments[0].latency.target: a cumulative le map carries the +Inf bucket (the total)'),
        ]
        for mut, want in cases:
            with self.subTest(want=want):
                self.assertIn(want, self._meas(lambda m: mut(m['segments'][0])))
        # 1.7: the windows also sum to the segment map and each +Inf is that window's target requests [7, 8, 7, 8]
        tw = [{'0.05': 5, '0.1': 7, '+Inf': 7}, {'0.05': 5, '0.1': 8, '+Inf': 8}, {'0.05': 5, '0.1': 7, '+Inf': 7},
              {'0.05': 5, '0.1': 7, '0.25': 8, '+Inf': 8}]
        self.assertEqual(self._meas(lambda m: m['segments'][0].__setitem__('latency_windows', {'target': tw})), [])
        self.assertIn('CUMULATIVE', world.__doc__)
        self.assertIn('THE per-slot convention', world.__doc__)
        self.assertIn('THE per-target / per-service convention', world.__doc__)

    def test_gate_a_block(self):
        g = world.example_measurement()['gate_a']
        self.assertEqual(g['crash_to_ready_s']['value'], 11.5)
        self.assertEqual(self._meas(lambda m: m['gate_a'].__setitem__('undo_s', {'value': 8, 'provenance': 'MEASURED'})), [])
        self.assertTrue(has(self._meas(lambda m: m['gate_a']['rollout_s'].__setitem__('value', -1)), 'gate_a.rollout_s.value:'))
        self.assertIn('gate_a.restart_s: is not a known field',
                      self._meas(lambda m: m['gate_a'].__setitem__('restart_s', {'value': 1, 'provenance': 'MEASURED'})))
        self.assertEqual(set(world.GATE_A_KEYS), {'rollout_s', 'undo_s', 'crash_to_ready_s', 'pod_churn_per_min', 'kube_state_scrape_gaps_s',
                                                  'harness_check_latency_s'})   # 1.5: harness_check_latency_s

    # ---- I2 fault-requirements.v1
    def _fault(self, mut):
        f = copy.deepcopy(fault.example())
        mut(f)
        return fault.validate(restamp(f))

    def test_measures(self):
        self.assertEqual(len(fault.example()['measures']), 3)
        self.assertIn('measures[0].metric: nope is not in the I10 metric catalogue', self._fault(lambda f: f['measures'][0].__setitem__('metric', 'nope')))
        self.assertIn('measures: ids must be unique', self._fault(lambda f: f['measures'][1].__setitem__('id', 'F04-M-OPRATE')))
        self.assertTrue(has(self._fault(lambda f: f['measures'][0].__setitem__('role', 'mechanism')), 'measures[0].role:'))

    def test_safety_screens(self):
        self.assertEqual(self._fault(lambda f: f['safety_screens'][0].update(metric='slot_lock_wait_fraction', limit={'op': '<=', 'value': 0.9})), [])
        self.assertIn('safety_screens[1].enforced_at: an AUTHORIZATION screen is enforced at the LIVE_GATE (holds never refuse a plan)',
                      self._fault(lambda f: f['safety_screens'][1].__setitem__('enforced_at', 'PLANNING')))
        self.assertTrue(has(self._fault(lambda f: f['safety_screens'][0].__setitem__('class', 'OPTIONAL')), 'safety_screens[0].class:'))

    def test_contract_bounds(self):
        self.assertEqual(self._fault(lambda f: f['contract_bounds'].__setitem__(
            'guard.internal', {'hi': 270.0, 'unit': 'rps', 'class': 'SAFETY_CEILING', 'detail': 'internal ceiling at the margin'})), [])
        self.assertIn('contract_bounds.front_door_rps: lo > hi', self._fault(lambda f: f['contract_bounds']['front_door_rps'].__setitem__('hi', 0.1)))
        self.assertIn('contract_bounds.x: names lo and / or hi',
                      self._fault(lambda f: f['contract_bounds'].__setitem__('x', {'unit': 'rps', 'class': 'EXECUTOR', 'detail': 'd'})))
        from factory import contract_builder
        self.assertEqual(fault.BOUND_CLASSES, contract_builder.CLASSES)

    def test_compound_roles_allowed_confirmed(self):
        self.assertIn('compound_roles_allowed', fault.OPTIONAL)
        self.assertEqual(fault.example()['compound_roles_allowed'], ['any'])

    # ---- I7 compound-spec.v1
    def _cs(self, mut):
        c = copy.deepcopy(compound.example())
        mut(c)
        return compound.validate(restamp(c))

    def test_observation_window(self):
        self.assertEqual(compound.example()['observation_window_s'], 600)
        self.assertEqual(self._cs(lambda c: c.__setitem__('observation_window_s', 180)), [])
        self.assertIn('observation_window_s: a member ends after the observation window', self._cs(lambda c: c.__setitem__('observation_window_s', 179)))

    def test_member_effect_window_and_signal_params(self):
        self.assertEqual(self._cs(lambda c: c['members'][0].__setitem__('effect_window_s', 120)), [])
        self.assertIn('members[2].effect_window_s: exceeds the member duration_s', self._cs(lambda c: c['members'][2].__setitem__('effect_window_s', 61)))
        self.assertIn('members[1].min_growth: a queue_backlog signal parameter', self._cs(lambda c: c['members'][1].__setitem__('min_growth', 5)))
        self.assertIn('members[0].slow_threshold_s: a latency / datastore_latency signal parameter',
                      self._cs(lambda c: c['members'][0].__setitem__('slow_threshold_s', 0.5)))
        self.assertTrue(has(self._cs(lambda c: c['members'][1].__setitem__('slow_threshold_s', 0)), 'members[1].slow_threshold_s:'))
        self.assertTrue(has(self._cs(lambda c: c['members'][1]['match'].__setitem__('Bad-Key', 'x')), 'members[1].match: key'))
        self.assertEqual(self._cs(lambda c: c['members'][0].__setitem__('match', {'service': 'svc-worker', 'queue_slot': 'orders-q'})), [])

    def test_causal_chain_order_fix(self):
        c = compound.example()
        tl = compound.resolve(c)
        order = [m['step_id'] for m in c['members']]
        self.assertEqual(order, sorted(order, key=lambda s: tl[s][0]))
        for (a, b) in zip(order, order[1:]):
            self.assertTrue(tl[a][0] < tl[b][0] < tl[a][1])
        why = self._cs(lambda c: c['members'][2]['schedule'].__setitem__('at_s', 30))
        self.assertTrue(has(why, 'members[2]: causal_chain schedule order is causal order (plan.go)'))
        why = self._cs(lambda c: c['members'][2]['schedule'].__setitem__('at_s', 170))
        self.assertTrue(has(why, 'members[2]: causal_chain schedule order is causal order (plan.go)'))
        self.assertIn("propagation_edges[0]: c -> b runs against the causal (schedule) order ['a', 'b', 'c']",
                      self._cs(lambda c: c['propagation_edges'][0].update(from_step='c', to_step='b')))
        ind = self._cs(lambda c: (c.__setitem__('relationship', 'independent'), c['members'][2]['schedule'].__setitem__('at_s', 30)))
        self.assertEqual(ind, [])
        self.assertIn('is the causal order', ' '.join(compound.__doc__.split()))

    # ---- I5 experiment-options.v2 (B)
    def _opts(self, mut):
        e = copy.deepcopy(executor.example())
        mut(e['experiment_options'])
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        return executor.validate(restamp(e))

    def test_recovery_anchor(self):
        self.assertEqual(executor.example()['experiment_options']['recovery_anchor']['tail_s'], 2)     # 1.6: tail <= max_inflight_s
        long_tail = {'tail_s': 300, 'max_inflight_s': 300}
        self.assertEqual(self._opts(lambda o: o['recovery_anchor'].update(long_tail)), [])   # 420+30+180+300+240 = 1170
        self.assertIn('experiment_options.timing.faults[0]: onset + jitter + ttl + recovery_anchor.tail_s + recovery observation exceeds '
                      'the observation window', self._opts(lambda o: (o['recovery_anchor'].update(long_tail),
                                                                        o['timing'].__setitem__('observation_window_s', 899))))
        for k, v in (('mode', 'after_removal'), ('tail_s', 0), ('tail_s', 301)):
            self.assertTrue(has(self._opts(lambda o: o['recovery_anchor'].__setitem__(k, v)), 'experiment_options.recovery_anchor.%s:' % k))

    def test_drain_policy(self):
        # 1.3 FIX caps (floor <= 100, factors <= 5, slack <= 60); was 500 / 10 / 300
        self.assertEqual(self._opts(lambda o: o['drain_policy'].update(queue_depth_floor=0, rate_slack_rps=60, lookback_s=300)), [])
        for k, v in (('queue_depth_floor', 101), ('queue_depth_factor', 0.9), ('rate_factor', 5.1), ('rate_slack_rps', -1),
                     ('lookback_s', 9), ('lookback_s', 30.5)):
            with self.subTest(field=k, value=v):
                self.assertTrue(has(self._opts(lambda o: o['drain_policy'].__setitem__(k, v)), 'experiment_options.drain_policy.%s:' % k))
        self.assertIn('experiment_options.drain_policy.lookback_s: is required', self._opts(lambda o: o['drain_policy'].pop('lookback_s')))

    def test_pre_injection_screen(self):
        self.assertEqual(self._opts(lambda o: o['pre_injection_screen'].update(amplification=1000, ceiling_rps=0.5)), [])
        for k, v in (('metric', 'ingress_rps'), ('amplification', 0.5), ('stress', 1001), ('ceiling_rps', 0), ('ceiling_rps', 301)):
            with self.subTest(field=k, value=v):
                self.assertTrue(has(self._opts(lambda o: o['pre_injection_screen'].__setitem__(k, v)),
                                    'experiment_options.pre_injection_screen.%s:' % k))

    def test_scrape_interval_vs_jitter(self):
        self.assertEqual(self._opts(lambda o: o.__setitem__('scrape_interval_s', 30)), [])            # jitter 30 >= 30
        self.assertIn('experiment_options.onset_jitter_s: 30 s is below the plan scrape_interval_s 31 s',
                      self._opts(lambda o: o.__setitem__('scrape_interval_s', 31)))
        self.assertEqual(self._opts(lambda o: (o.pop('scrape_interval_s'), o['timing'].__setitem__('onset_jitter_s', 0))), [])
        self.assertTrue(has(self._opts(lambda o: o.__setitem__('scrape_interval_s', 0)), 'experiment_options.scrape_interval_s:'))

    # ---- I10 metric-catalogue.v1
    def test_new_metrics(self):
        src = go_src('arena/internal/factory/quiescence/tolerances.go').split('var Metrics = map[string]string{')[1].split('\n}')[0]
        for n, fam in (('queue_redelivered_total', 'F08'), ('binomial_fraction_consistency', 'F03'), ('latency_exceedance_fraction', 'F02')):
            with self.subTest(metric=n):
                e = metrics.CATALOGUE[n]
                self.assertFalse(e['q01_v3_supported'])
                self.assertNotIn('"%s"' % n, src)
                self.assertIn(fam, e['families'])
        self.assertIn('two-sided', metrics.CATALOGUE['binomial_fraction_consistency']['aggregation'])
        self.assertTrue(metrics.CATALOGUE['latency_exceedance_fraction']['histogram'])
        # 1.3 FIX: the note names the gen-b export; it must not claim "NOT exported" once metrics.go defines the series, and
        # before gen-b merges it must name gen-b as the export's source (so the static catalogue is right in both trees).
        note = metrics.CATALOGUE['queue_redelivered_total']['notes']
        self.assertIn('arena/internal/telemetry/metrics.go', note)
        if 'queue_redelivered_total' in go_src('arena/internal/telemetry/metrics.go'):
            self.assertNotIn('NOT exported', note)
            self.assertIn('QueueRedeliveredMetric', go_src('arena/internal/telemetry/metrics.go'))
        else:
            self.assertIn('from gen-b', note)
        bad = copy.deepcopy(metrics.example())
        bad['metrics']['latency_exceedance_fraction']['families'] = []
        self.assertIn('metrics.latency_exceedance_fraction: names no family (only a compound_only metric may)', metrics.validate(restamp(bad)))



class Revision13(unittest.TestCase):
    """Interface revision 1.3 (iface/CHANGES.md): I4 policy_adoption / measurement_seal and their rules, the tolerances path FIX,
    the multiplicity naming FIX (REVIEW-STATISTICAL-GEN-A M-3 / M-6 / M-10 / m-4); I5 discovery lag and drain derivation, the
    drain caps FIX (REVIEW-GO-SEMANTICS-GEN-B-2ffda60 MAJOR-3)."""

    def setUp(self):
        self.d, self.f = contract.example(), contract.example_frozen()

    def v(self, base, mut):
        c = copy.deepcopy(base)
        mut(c)
        return contract.validate(reseal(c))

    # ---- examples
    def test_examples(self):
        self.assertEqual(iface.REVISION, '1.11')
        d, f = self.d, self.f
        self.assertEqual((d['status'], d['acceptance']['family_wise']['method']), ('DRAFT', 'bonferroni'))
        self.assertEqual({k['alpha_allocated']['rank_rule'] for k in d['acceptance']['checks']}, {'bonferroni'})
        self.assertFalse(d['acceptance']['tolerances']['path'].startswith('/'))
        self.assertEqual(f['status'], 'FROZEN')
        # Rule 4: no operator approval record, not even a SYNTHETIC one
        for rec in (d, f):
            self.assertNotIn('policy_adoption', rec)
            self.assertNotIn('decided_by', json.dumps(rec))
            self.assertNotIn('approver', json.dumps(rec))
        self.assertNotIn('path', f['acceptance']['tolerances'])
        self.assertIn('SYNTHETIC', f['notes'][0])
        self.assertIn('no real approval', f['notes'][0])
        self.assertEqual(contract.validate(f), [])
        self.assertEqual(contract.validate(d), [])
        self.assertEqual(contract.validate(admitted()), [])
        self.assertEqual(d['measurement_seal']['stage_sums_sha256'], world.example_measurement()['stage']['sha256sums_sha256'])
        self.assertEqual(d['measurement_seal']['sealed_at'], world.example_measurement()['stage']['sealed_at'])
        # downstream records pin the FROZEN identity
        self.assertEqual(contract.example_scientific_sha256(), f['scientific_sha256'])
        for rec in (executor.example(), evaluation.example(), connector.example(), identity.example()):
            self.assertEqual(rec['contract_sha256'], f['scientific_sha256'])
        self.assertIn('measurement_seal', contract.scientific_view(f))

    def test_draft_without_measurement_seal(self):
        self.assertEqual(self.v(self.d, lambda c: c.pop('measurement_seal')), [])

    # ---- measurement seal
    def test_seal_before_freeze_every_status(self):
        for base in (self.d, self.f):
            for at in ('2026-11-04T10:00:00Z', '2026-11-04T10:00:01Z'):
                with self.subTest(status=base['status'], sealed_at=at):
                    why = self.v(base, lambda c: c['measurement_seal'].__setitem__('sealed_at', at))
                    self.assertIn('measurement_seal.sealed_at: the measurement seal %s must be strictly before freeze_at '
                                  '2026-11-04T10:00:00Z' % at, why)

    def test_seal_not_after_derivation(self):
        why = self.v(self.f, lambda c: c['measurement_seal'].__setitem__('sealed_at', '2026-11-04T09:45:01Z'))
        self.assertEqual(why, ['measurement_seal.sealed_at: the measurement seal 2026-11-04T09:45:01Z follows lifecycle.derivation.at '
                               '2026-11-04T09:45:00Z'])
        self.assertEqual(self.v(self.f, lambda c: c['measurement_seal'].__setitem__('sealed_at', '2026-11-04T09:45:00Z')), [])

    def test_frozen_without_seal_refused(self):
        for base in (self.f, admitted()):
            with self.subTest(status=base['status']):
                self.assertEqual(self.v(base, lambda c: c.pop('measurement_seal')), [
                    'measurement_seal: a FROZEN / ADMITTED contract records the seal of its pre-injection measurement (status %s)'
                    % base['status']])

    # ---- policy adoption (Rule 4: an operator approval record; never read)
    OLD_ADOPTIONS = {
        'adopted': {'policy_sha256': None, 'status': 'ADOPTED', 'proposal': {'id': 'V2-SC-1-r6-CLASS-B.r3', 'sha256': '6' * 64},
                    'adoption_record': {'schema': 'odys.factory.v2.policy-adoption.SYNTHETIC-EXAMPLE', 'sha256': 'e' * 64},
                    'decided_at': '2026-11-04T09:40:00Z', 'decided_by': 'SYNTHETIC EXAMPLE: no real approver'},
        'proposed on frozen': {'policy_sha256': None, 'status': 'PROPOSED', 'proposal': {'id': 'p', 'sha256': '6' * 64}},
        'decided after the freeze': {'policy_sha256': None, 'status': 'ADOPTED', 'proposal': {'id': 'p', 'sha256': '6' * 64},
                                     'adoption_record': {'schema': 'go-adopt', 'sha256': 'e' * 64}, 'decided_at': '2026-11-04T10:05:00Z'},
        'another policy': {'policy_sha256': '1' * 64, 'status': 'ADOPTED', 'proposal': {'id': 'p', 'sha256': '6' * 64}},
        'not an object': 'ADOPTED'}

    def test_no_status_needs_a_policy_adoption(self):
        for base in (self.d, self.f, admitted()):
            with self.subTest(status=base['status']):
                self.assertEqual(self.v(base, lambda c: c.pop('policy_adoption', None)), [])

    def test_an_old_policy_adoption_is_accepted_and_ignored(self):
        """A contract written before Rule 4 may carry policy_adoption: it is accepted whatever it states (the Go binding decodes
        it leniently and ignores it) and stays inside that record's scientific view, so its recorded identity still verifies."""
        for base in (self.d, self.f, admitted()):
            for name, pa in self.OLD_ADOPTIONS.items():
                def add(c, pa=pa):
                    old = copy.deepcopy(pa)
                    if isinstance(old, dict) and old['policy_sha256'] is None:
                        old['policy_sha256'] = c['acceptance']['tolerances']['policy_sha256']
                    c['policy_adoption'] = old
                with self.subTest(status=base['status'], adoption=name):
                    self.assertEqual(self.v(base, add), [])
        c = copy.deepcopy(self.f)
        c['policy_adoption'] = self.OLD_ADOPTIONS['adopted']
        self.assertIn('policy_adoption', contract.scientific_view(c))
        self.assertNotEqual(contract.scientific_sha256(c), self.f['scientific_sha256'])

    def test_the_measurement_seal_still_binds_without_an_adoption(self):
        why = self.v(self.f, lambda c: (c.pop('policy_adoption', None), c['measurement_seal'].__setitem__('sealed_at', c['freeze_at'])))
        self.assertEqual(why, ['measurement_seal.sealed_at: the measurement seal 2026-11-04T10:00:00Z must be strictly before freeze_at '
                               '2026-11-04T10:00:00Z',
                               'measurement_seal.sealed_at: the measurement seal 2026-11-04T10:00:00Z follows lifecycle.derivation.at '
                               '2026-11-04T09:45:00Z'])

    # ---- tolerances path (M-10)
    def test_tolerances_path_relative(self):
        for p in ('/home/x/contracts/Q01-TOLERANCES.json', '/Q01.json', 'contracts/../../etc/Q01.json', '..', 'a/..'):
            with self.subTest(path=p):
                self.assertEqual(self.v(self.d, lambda c: c['acceptance']['tolerances'].__setitem__('path', p)), [
                    'acceptance.tolerances.path: %r must be a relative path (no leading /, no .. segment)' % p])
        for p in ('Q01-TOLERANCES.json', 'a/b..c/Q01.json', './contracts/Q01.json'):
            self.assertEqual(self.v(self.d, lambda c: c['acceptance']['tolerances'].__setitem__('path', p)), [])
        self.assertEqual(self.v(self.d, lambda c: c['acceptance']['tolerances'].pop('path')), [])

    def test_path_outside_scientific_sha(self):
        """Identical inputs built into two directories (or with no path) have one scientific_sha256 (M-10 probe)."""
        shas, stamps = set(), set()
        for p in ('build-a/contracts/c1/Q01-TOLERANCES.json', 'build-b/elsewhere/Q01-TOLERANCES.json', None):
            c = copy.deepcopy(self.d)
            if p is None:
                c['acceptance']['tolerances'].pop('path')
            else:
                c['acceptance']['tolerances']['path'] = p
            c = reseal(c)
            self.assertEqual(contract.validate(c), [])
            shas.add(c['scientific_sha256'])
            stamps.add(c['content_sha256'])
        self.assertEqual(shas, {self.d['scientific_sha256']})
        self.assertEqual(len(stamps), 3)                       # the path is still bound by the content stamp
        self.assertNotIn('path', contract.scientific_view(self.d)['acceptance']['tolerances'])
        self.assertIn('path', self.d['acceptance']['tolerances'])   # the view does not mutate the record
        bad = copy.deepcopy(self.d)
        bad['acceptance']['tolerances']['sha256'] = '7' * 64          # the tolerances themselves still are science
        self.assertNotEqual(contract.scientific_sha256(bad), self.d['scientific_sha256'])

    # ---- multiplicity naming (m-4)
    def test_bonferroni_family_refuses_holm_stepdown(self):
        why = self.v(self.d, lambda c: c['acceptance']['checks'][1]['alpha_allocated'].__setitem__('rank_rule', 'holm_stepdown'))
        self.assertEqual(why, ['acceptance.checks[1].alpha_allocated.rank_rule: family_wise.method bonferroni allows only the '
                               'bonferroni rank rule, not holm_stepdown'])

    def test_holm_method(self):
        def holm(c, rules):
            c['acceptance']['family_wise'].update(method='holm', controlled=derivation.CONTROLLED)
            for k, r in zip(c['acceptance']['checks'], rules):
                k['alpha_allocated']['rank_rule'] = r
        self.assertEqual(self.v(self.f, lambda c: holm(c, ('holm_stepdown', 'holm_stepdown'))), [])
        self.assertEqual(self.v(self.f, lambda c: holm(c, ('bonferroni', 'bonferroni'))), [])
        why = self.v(self.f, lambda c: holm(c, ('holm_stepdown', 'bonferroni')))
        self.assertIn("acceptance.checks[0].alpha_allocated.rank_rule: Holm family episode mixes rank rules ['bonferroni', "
                      "'holm_stepdown'] (one rank rule per family)", why)
        self.assertEqual(len(why), 2)
        self.assertTrue(has(self.v(self.f, lambda c: c['acceptance']['family_wise'].__setitem__('method', 'sidak')),
                            'acceptance.family_wise.method:'))
        self.assertTrue(has(self.v(self.f, lambda c: c['acceptance']['checks'][0]['alpha_allocated'].__setitem__(
            'rank_rule', 'Holm step-down')), 'acceptance.checks[0].alpha_allocated.rank_rule:'))
        self.assertEqual((contract.FAMILY_WISE_METHODS, contract.RANK_RULES), (('holm', 'bonferroni'), ('bonferroni', 'holm_stepdown')))

    def test_docstring_names_bonferroni(self):
        doc = ' '.join(contract.__doc__.split())
        self.assertIn('A check judged against a fixed per-check threshold at alpha / m is a Bonferroni test', doc)
        self.assertIn('holm_stepdown is valid only where EVERY check of that holm_family is a p-value test', doc)
        self.assertIn('does not enforce this', doc)
        self.assertNotIn('the Holm allocation', doc)
        self.assertNotIn('strictest Holm level), so', doc)

    # ---- I5 phase_policy discovery lag (B)
    def _opts(self, mut):
        e = copy.deepcopy(executor.example())
        mut(e['experiment_options'])
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        return executor.validate(restamp(e))

    def test_discovery_lag(self):
        pp = executor.example()['experiment_options']['phase_policy']
        self.assertEqual((pp['discovery_lag_s'], pp['discovery_lag_provenance']), (5, 'MEASURED'))
        for k in ('discovery_lag_s', 'discovery_lag_provenance'):
            self.assertEqual(self._opts(lambda o: o['phase_policy'].pop(k)), [
                'experiment_options.phase_policy: discovery_lag_s and discovery_lag_provenance are present together or not at all'])
        self.assertEqual(self._opts(lambda o: [o['phase_policy'].pop(k) for k in ('discovery_lag_s', 'discovery_lag_provenance')]), [])
        for v in (0, -1, 60.5, True):
            self.assertTrue(has(self._opts(lambda o: o['phase_policy'].__setitem__('discovery_lag_s', v)),
                                'experiment_options.phase_policy.discovery_lag_s:'))
        self.assertEqual(self._opts(lambda o: o['phase_policy'].__setitem__('discovery_lag_s', 60)), [])
        self.assertTrue(has(self._opts(lambda o: o['phase_policy'].__setitem__('discovery_lag_provenance', 'V1_REFERENCE')),
                            'experiment_options.phase_policy.discovery_lag_provenance:'))

    def test_recovery_closing_rule(self):
        # recovery_observation_s 240, min_evidence 45, consecutive 3, poll 10: floor = 45 + 20 + max(20, lag + 10)
        def at(ro, lag=None):
            def mut(o):
                o['timing']['recovery_observation_s'] = ro
                if lag is None:
                    o['phase_policy'].pop('discovery_lag_s')
                    o['phase_policy'].pop('discovery_lag_provenance')
                else:
                    o['phase_policy']['discovery_lag_s'] = lag
            return self._opts(mut)
        msg = ('experiment_options.timing.recovery_observation_s: %d s < recovery_min_evidence_s + (recovery_consecutive - 1) x '
               'recovery_poll_s + max(20 s, discovery_lag_s + recovery_poll_s) = %g s')
        self.assertEqual(at(85), [])                     # absent: lag 2 s, max(20, 12) = 20
        self.assertIn(msg % (84, 85), at(84))
        self.assertEqual(at(85, 10), [])                 # max(20, 20) = 20
        self.assertEqual(at(95, 20), [])                 # max(20, 30) = 30
        self.assertIn(msg % (94, 95), at(94, 20))
        self.assertIn(msg % (114, 114.5), at(114, 39.5))
        self.assertEqual(at(115, 39.5), [])
        self.assertEqual((executor.DEFAULT_DISCOVERY_LAG_S, executor.RECOVERY_SLACK_FLOOR_S), (2, 20))
        self.assertIn('recovery_observation_s >= recovery_min_evidence_s + (recovery_consecutive - 1) x recovery_poll_s + '
                      'max(20, discovery_lag_s + recovery_poll_s)', ' '.join(executor.__doc__.split()))

    # ---- I5 drain_policy derivation + caps
    def test_drain_derivation(self):
        dp = executor.example()['experiment_options']['drain_policy']
        self.assertEqual(dp['derivation']['quantile'], 0.99)
        self.assertEqual(executor.drain_looser_fields(dp), ['queue_depth_floor', 'lookback_s'])
        self.assertEqual(self._opts(lambda o: o['drain_policy'].pop('derivation')), [
            'experiment_options.drain_policy: queue_depth_floor, lookback_s looser than the arena DefaultPolicy; a looser policy '
            'carries its derivation'])
        tight = dict(executor.DRAIN_DEFAULT, queue_depth_floor=3, rate_slack_rps=1)
        self.assertEqual(self._opts(lambda o: o.__setitem__('drain_policy', dict(tight))), [])          # tighter: no derivation
        self.assertEqual(self._opts(lambda o: o.__setitem__('drain_policy', dict(executor.DRAIN_DEFAULT))), [])
        for k, v in (('queue_depth_floor', 5.5), ('queue_depth_factor', 2.5), ('rate_factor', 1.6), ('rate_slack_rps', 3),
                     ('lookback_s', 20), ('lookback_s', 60)):
            with self.subTest(field=k, value=v):
                self.assertEqual(self._opts(lambda o: o.__setitem__('drain_policy', dict(executor.DRAIN_DEFAULT, **{k: v}))), [
                    'experiment_options.drain_policy: %s looser than the arena DefaultPolicy; a looser policy carries its derivation' % k])
        for k, v in (('evidence_ids', []), ('quantile', 0), ('quantile', 1), ('method', '')):
            with self.subTest(field=k, value=v):
                self.assertTrue(has(self._opts(lambda o: o['drain_policy']['derivation'].__setitem__(k, v)),
                                    'experiment_options.drain_policy.derivation.%s:' % k))
        self.assertIn('experiment_options.drain_policy.derivation.quantile: is required',
                      self._opts(lambda o: o['drain_policy']['derivation'].pop('quantile')))

    def test_drain_caps_fix(self):
        caps = {'queue_depth_floor': 100, 'queue_depth_factor': 5, 'rate_factor': 5, 'rate_slack_rps': 60, 'lookback_s': 300}
        self.assertEqual(self._opts(lambda o: o['drain_policy'].update(caps)), [])
        for k, v in (('queue_depth_floor', 100.5), ('queue_depth_factor', 5.01), ('rate_factor', 6), ('rate_slack_rps', 60.1),
                     ('lookback_s', 301), ('queue_depth_floor', 500), ('rate_slack_rps', 300)):
            with self.subTest(field=k, value=v):
                self.assertTrue(has(self._opts(lambda o: o['drain_policy'].__setitem__(k, v)), 'experiment_options.drain_policy.%s:' % k))
        dp = go_src('arena/internal/drainprobe/drainprobe.go')
        self.assertIn('var DefaultPolicy = Policy{QueueDepthFloor: 5, QueueDepthFactor: 2, RateFactor: 1.5, RateSlackRPS: 2, '
                      'Lookback: 30 * time.Second}', dp)
        self.assertEqual(executor.DRAIN_DEFAULT, {'queue_depth_floor': 5, 'queue_depth_factor': 2, 'rate_factor': 1.5,
                                                  'rate_slack_rps': 2, 'lookback_s': 30})


class Revision14(unittest.TestCase):
    """Interface revision 1.4 (iface/CHANGES.md): I2 refusal class POLICY, I1 gate_a definitions + per_service, I10 F05 on
    target_http_p95_delta_s and the kafka_offset_lag_growth FIX (log_end - position)."""

    # ---- I2 refusal class POLICY (C-F01, C-F07)
    def test_policy_refusal_class(self):
        self.assertEqual(iface.REVISION, '1.11')
        self.assertIn('POLICY', fault.REFUSAL_CLASSES)
        self.assertIn('STATISTICAL_POWER', fault.REFUSAL_CLASSES)
        f = fault.example()
        ref = dict(f, status='REFUSED', refusal={'class': 'POLICY', 'reason': 'the science policy has no F01 minimum_effect entry for '
                                                 'target_non2xx_ratio_delta', 'numbers': {'policy_entries': 0}})
        self.assertEqual(fault.validate(restamp(ref)), [])
        bad = dict(ref, refusal=dict(ref['refusal'], **{'class': 'POLICY:'}))
        self.assertTrue(has(fault.validate(restamp(bad)), 'refusal.class:'))
        doc = ' '.join(fault.__doc__.split())
        self.assertIn('1.4 adds the refusal class POLICY', doc)
        self.assertIn('distinct from STATISTICAL_POWER', doc)
        self.assertNotIn('POLICY', fault.BOUND_CLASSES)            # a refusal class, not a contract bound class

    # ---- I1 gate_a (C-F01)
    def _meas(self, mut):
        m = copy.deepcopy(world.example_measurement())
        mut(m)
        return world.validate(restamp(m))

    def test_gate_a_definitions(self):
        doc = ' '.join(world.__doc__.split())
        self.assertIn('`kube_state_scrape_gaps_s` is the measured UPPER BOUND (the max gap', doc)
        self.assertIn('not a median', doc)
        self.assertIn('`pod_churn_per_min` is the namespace-wide pod churn rate over the healthy pre-injection segment', doc)
        g = world.example_measurement()['gate_a']
        self.assertNotIn('median', g['kube_state_scrape_gaps_s']['source'])
        self.assertIn('max', g['kube_state_scrape_gaps_s']['source'])

    def test_gate_a_per_service(self):
        ps = world.example_measurement()['gate_a']['per_service']
        self.assertEqual(ps['svc-orders']['crash_to_ready_s']['value'], 11.5)
        self.assertEqual(world.GATE_A_SERVICE_KEYS, ('crash_to_ready_s', 'rollout_s', 'undo_s', 'harness_check_latency_s'))   # 1.5
        self.assertEqual(self._meas(lambda m: m['gate_a']['per_service'].__setitem__(
            'svc-worker', {'undo_s': {'value': 8, 'provenance': 'DECLARED', 'source': 'rollout undo bound'}})), [])
        self.assertEqual(self._meas(lambda m: m['gate_a'].pop('per_service')), [])
        self.assertIn('gate_a.per_service.svc-orders.pod_churn_per_min: is not a known field',
                      self._meas(lambda m: m['gate_a']['per_service']['svc-orders'].__setitem__(
                          'pod_churn_per_min', {'value': 0, 'provenance': 'MEASURED'})))
        self.assertTrue(has(self._meas(lambda m: m['gate_a']['per_service']['svc-orders']['rollout_s'].__setitem__('value', -1)),
                            'gate_a.per_service.svc-orders.rollout_s.value:'))
        self.assertTrue(has(self._meas(lambda m: m['gate_a']['per_service']['svc-orders']['rollout_s'].__setitem__('provenance', 'X')),
                            'gate_a.per_service.svc-orders.rollout_s.provenance:'))
        self.assertTrue(has(self._meas(lambda m: m['gate_a']['per_service'].__setitem__('Svc_Bad', {})), 'gate_a.per_service: key'))
        self.assertTrue(has(self._meas(lambda m: m['gate_a'].__setitem__('per_service', {})), 'gate_a.per_service:'))
        self.assertEqual(self._meas(lambda m: m['gate_a']['per_service'].__setitem__('svc-worker', {})),
                         ["gate_a.per_service.svc-worker: names at least one of ['crash_to_ready_s', 'rollout_s', 'undo_s', "
                          "'harness_check_latency_s']"])

    # ---- I10 (C-F05, C-F07)
    def test_f05_target_p95_delta(self):
        self.assertEqual(metrics.CATALOGUE['target_http_p95_delta_s']['families'], ['F02', 'F05'])
        self.assertTrue(metrics.CATALOGUE['target_http_p95_delta_s']['q01_v3_supported'])
        p = copy.deepcopy(derivation.example_policy())
        p['minimum_effect']['F05'] = {'target_http_p95_delta_s': copy.deepcopy(p['minimum_effect']['F02']['target_http_p95_delta_s'])}
        self.assertEqual(derivation.validate_policy(restamp(p)), [])     # refused before 1.4: the catalogue listed F02 only
        p['minimum_effect']['F08'] = {'target_http_p95_delta_s': copy.deepcopy(p['minimum_effect']['F02']['target_http_p95_delta_s'])}
        self.assertIn('minimum_effect.F08.target_http_p95_delta_s: the catalogue does not list F08 for target_http_p95_delta_s',
                      derivation.validate_policy(restamp(p)))

    def test_kafka_lag_is_unread_backlog(self):
        e = metrics.CATALOGUE['kafka_offset_lag_growth']
        self.assertIn('{offset="log_end"} - queue_kafka_partition_offset{offset="position"}', e['source']['query'])
        self.assertNotIn('committed', e['source']['query'])
        self.assertIn('unread backlog', e['description'])
        self.assertIn('log_end - consumer position', e['description'])
        go = go_src('arena/internal/telemetry/kafka_offsets.go')
        self.assertRegex(go, r'KafkaOffsetPosition\s*=\s*"position"')
        self.assertIn('"log_end"', go)
        with open(os.path.join(os.path.dirname(iface.EXAMPLES_DIR), 'examples-1.3', 'metric-catalogue.v1.json')) as f:
            old = json.load(f)['metrics']['kafka_offset_lag_growth']['source']['query']
        self.assertIn('{offset="committed"}', old)                      # the 1.3 definition this FIX replaces
        self.assertEqual(metrics.validate(metrics.example()), [])


class Revision15(unittest.TestCase):
    """Interface revision 1.5 (iface/CHANGES.md): I10 binomial expected fraction FIX, ns_non2xx_ratio_delta F03 / F06,
    slot_lock_wait_fraction bound; I1 slots ops_by_kind, services latency_windows, gate_a harness_check_latency_s; new
    amplification-evidence.v1."""

    def _meas(self, mut):
        m = copy.deepcopy(world.example_measurement())
        mut(m)
        return world.validate(restamp(m))

    def _seg(self, mut):
        return self._meas(lambda m: mut(m['segments'][0]))

    # ---- I10
    def test_binomial_expected_fraction(self):
        e = metrics.CATALOGUE['binomial_fraction_consistency']
        self.assertIn('expected fraction p + (1 - p) * p0, p = error_ppm / 1e6 the injected error fraction and p0 the measured '
                      'healthy baseline non-2xx fraction', e['aggregation'])
        self.assertIn('p + (1 - p) * p0', e['description'])
        self.assertNotIn('p0 + error_ppm', e['aggregation'])
        self.assertEqual(e['families'], ['F03'])

    def test_ns_non2xx_families(self):
        e = metrics.CATALOGUE['ns_non2xx_ratio_delta']
        self.assertEqual(e['families'], ['F03', 'F04', 'F06'])
        self.assertTrue(e['q01_v3_supported'])
        p = copy.deepcopy(derivation.example_policy())
        entry = copy.deepcopy(p['minimum_effect']['F06']['target_non2xx_ratio_delta'])
        for fam in ('F03', 'F06'):
            p['minimum_effect'].setdefault(fam, {})['ns_non2xx_ratio_delta'] = copy.deepcopy(entry)
        self.assertEqual(derivation.validate_policy(restamp(p)), [])
        p['minimum_effect']['F05'] = {'ns_non2xx_ratio_delta': copy.deepcopy(entry)}
        self.assertIn('minimum_effect.F05.ns_non2xx_ratio_delta: the catalogue does not list F05 for ns_non2xx_ratio_delta',
                      derivation.validate_policy(restamp(p)))

    def test_lock_wait_bound(self):
        self.assertEqual(metrics.lock_wait_bound_s(executor.log_buckets(0.005, 2.0, 0.15)['bounds_s']), 0.25033)
        self.assertEqual(metrics.lock_wait_bound_s([0.1, 0.25, 0.5]), 0.25)
        self.assertEqual(metrics.lock_wait_bound_s([0.5, 0.1, 0.3]), 0.3)
        self.assertEqual(metrics.lock_wait_bound_s([0.1, 0.99999]), 0.99999)
        for b in ([0.1, 1.0, 2.5], [0.1, 0.2], []):
            self.assertIsNone(metrics.lock_wait_bound_s(b), b)
        bounds = world.example_profile()['telemetry_cadence']['histogram_bounds_s']['datastore_duration_seconds']
        self.assertEqual(metrics.lock_wait_bound_s(bounds), 0.25)
        q = ' '.join(metrics.CATALOGUE['slot_lock_wait_fraction']['source']['query'].split())
        self.assertIn('the first planned histogram bound >= 0.25 s', q)
        self.assertIn('0.25033 on the log layouts', q)
        self.assertIn('refuses TELEMETRY, when no bound lies in [0.25, 1.0) s', q)
        self.assertIn('TELEMETRY', fault.REFUSAL_CLASSES)
        self.assertTrue(metrics.CATALOGUE['slot_lock_wait_fraction']['histogram'])

    # ---- I1 world-measurement
    def test_ops_by_kind(self):
        sl = world.example_measurement()['segments'][0]['slots']['svc-orders/pg-main']
        self.assertEqual([sum(v[j] for v in sl['ops_by_kind'].values()) for j in range(4)], sl['ops'])
        self.assertEqual(world.OP_KINDS, ('query', 'update', 'insert', 'delete', 'other'))
        at = 'segments[0].slots.svc-orders/pg-main'
        self.assertEqual(self._seg(lambda s: s['slots']['svc-orders/pg-main']['ops_by_kind'].__setitem__('other', [0, 0, 0, 0])), [])
        self.assertEqual(self._seg(lambda s: s['slots']['svc-orders/pg-main']['ops_by_kind']['query'].append(1)),
                         ['%s.ops_by_kind: every kind series has the ops length' % at])
        self.assertEqual(self._seg(lambda s: s['slots']['svc-orders/pg-main']['ops_by_kind']['query'].__setitem__(2, 9)),
                         ['%s.ops_by_kind: the kinds do not sum to ops in windows [2]' % at])
        self.assertIn('%s.ops_by_kind.select: is not a known field' % at,
                      self._seg(lambda s: s['slots']['svc-orders/pg-main']['ops_by_kind'].__setitem__('select', [0, 0, 0, 0])))
        self.assertEqual(self._seg(lambda s: s['slots']['svc-orders/pg-main'].__setitem__('ops_by_kind', {})),
                         ['%s.ops_by_kind: splits the slot ops (needs ops and at least one kind)' % at])
        self.assertIn('%s.ops_by_kind: splits the slot ops (needs ops and at least one kind)' % at,
                      self._seg(lambda s: (s['slots']['svc-orders/pg-main'].pop('ops'), s['slots']['svc-orders/pg-main'].pop('timeouts'))))
        self.assertIn("segments[0].slots.svc-worker/orders-q: a queue slot carries no ['ops_by_kind'] series",
                      self._seg(lambda s: s['slots']['svc-worker/orders-q'].__setitem__('ops_by_kind', {'other': [1]})))

    def test_service_latency_windows(self):
        sv = world.example_measurement()['segments'][0]['services']['svc-orders']
        self.assertEqual([w['+Inf'] for w in sv['latency_windows']], sv['requests'])
        self.assertEqual(self._seg(lambda s: s['services']['svc-orders'].__setitem__('latency_windows', [{}, {}, {}, {}])), [])
        self.assertIn('segments[0].services.svc-orders.latency_windows[1]: le counts must be cumulative (non-decreasing in le)',
                      self._seg(lambda s: s['services']['svc-orders']['latency_windows'].__setitem__(1, {'0.05': 9, '0.1': 2, '+Inf': 9})))
        self.assertIn("segments[0].services.svc-orders.latency_windows[0]: buckets ['0.07'] are not in histogram_bounds_s",
                      self._seg(lambda s: s['services']['svc-orders']['latency_windows'][0].__setitem__('0.07', 6)))
        self.assertEqual(self._seg(lambda s: s['services']['svc-worker'].__setitem__('latency_windows', [{'0.1': 6, '+Inf': 6}])),
                         ['segments[0].services.svc-worker.histogram_bounds_s: is required with latency_windows (histogram resolution)'])
        self.assertTrue(has(self._seg(lambda s: s['services']['svc-orders'].__setitem__('latency_windows', {})),
                            'segments[0].services.svc-orders.latency_windows:'))

    def test_harness_check_latency(self):
        g = world.example_measurement()['gate_a']
        self.assertEqual(g['harness_check_latency_s']['value'], 3.2)
        self.assertIn('upper bound', g['harness_check_latency_s']['source'])
        self.assertEqual(self._meas(lambda m: m['gate_a']['per_service']['svc-orders'].__setitem__(
            'harness_check_latency_s', {'value': 4.0, 'provenance': 'MEASURED'})), [])
        self.assertEqual(self._meas(lambda m: m['gate_a']['per_service'].__setitem__(
            'svc-worker', {'harness_check_latency_s': {'value': 9.5, 'provenance': 'ESTIMATE'}})), [])
        self.assertTrue(has(self._meas(lambda m: m['gate_a']['harness_check_latency_s'].__setitem__('value', -0.1)),
                            'gate_a.harness_check_latency_s.value:'))
        doc = ' '.join(world.__doc__.split())
        self.assertIn('measured UPPER BOUND on one recovery / verification check from issue to verdict', doc)
        self.assertIn('input to the phase-policy discovery and slack rules', doc)
        self.assertIn('one 10 s poll', doc)

    # ---- amplification-evidence.v1 (C-F02)
    def test_amplification_evidence(self):
        a = world.example_amplification()
        self.assertEqual(a['schema'], 'odys.factory.v2.amplification-evidence.v1')
        self.assertEqual(world.validate_amplification(a), [])
        self.assertEqual(iface.validate_any(a), [])
        self.assertIs(iface.REGISTRY[world.AMPLIFICATION_SCHEMA], world)
        self.assertEqual(set(world.AMPLIFICATION_REQUIRED), {'schema', 'edge', 'method', 'measured', 'evidence_ids', 'segment_ref',
                                                            'at', 'content_sha256'})
        # the example profile's sync_http edge references exactly this record
        p = world.example_profile()
        edge = p['dependency_graph']['edges'][0]
        self.assertEqual(edge['amplification_evidence']['sha256'], a['content_sha256'])
        self.assertEqual(edge['amplification_evidence']['schema'], a['schema'])
        self.assertEqual((edge['from'], edge['to']), (a['edge']['from'], a['edge']['to']))
        self.assertEqual(world.validate(p), [])

        def amp(mut):
            b = copy.deepcopy(a)
            mut(b)
            return world.validate_amplification(restamp(b))
        self.assertEqual(amp(lambda b: b['measured']['retries'].__setitem__('value', 0.05)),
                         ['measured.retries: must satisfy ci_lo <= value <= ci_hi'])
        self.assertEqual(amp(lambda b: b['measured']['ops_per_request'].__setitem__('ci_lo', 1.01)),
                         ['measured.ops_per_request: must satisfy ci_lo <= value <= ci_hi'])
        self.assertEqual(amp(lambda b: b['edge'].__setitem__('to', 'frontdoor')), ['edge: from and to must be different services'])
        self.assertEqual(amp(lambda b: b['evidence_ids'].append(b['evidence_ids'][0])), ['evidence_ids: must be unique'])
        self.assertTrue(has(amp(lambda b: b.__setitem__('evidence_ids', [])), 'evidence_ids:'))
        self.assertTrue(has(amp(lambda b: b['measured']['ops_per_request'].__setitem__('value', -1)), 'measured.ops_per_request.value:'))
        self.assertIn('segment_ref.path: is not a known field', amp(lambda b: b['segment_ref'].__setitem__('path', 'x')))
        self.assertIn('content_sha256: is not the sha256 of the canonical record without it (common.stamp)',
                      world.validate_amplification(dict(a, method='other')))


class Revision16(unittest.TestCase):
    """Interface revision 1.6 (iface/CHANGES.md): I5 recovery_anchor max_inflight FIX (REVIEW-GO-SEMANTICS-GEN-B-DELTA-149edc6
    N-1); I10 binomial_upper semantics (REVIEW-GEN-F-2960a99 M-2) and the endpoint-filter note (MINOR-5)."""

    def _opts(self, mut):
        e = copy.deepcopy(executor.example())
        mut(e['experiment_options'])
        e['experiment_options_sha256'] = common.sha256_obj(e['experiment_options'])
        return executor.validate(restamp(e))

    # ---- I5 recovery_anchor
    def test_anchor_requires_max_inflight(self):
        self.assertEqual(iface.REVISION, '1.11')
        ra = executor.example()['experiment_options']['recovery_anchor']
        self.assertEqual(ra, {'mode': 'after_restore_tail', 'tail_s': 2, 'max_inflight_s': 2.75, 'max_inflight_provenance': 'DECLARED'})
        for k in ('max_inflight_s', 'max_inflight_provenance'):
            self.assertIn('experiment_options.recovery_anchor.%s: is required' % k, self._opts(lambda o: o['recovery_anchor'].pop(k)))
        for v in (0, -1, 300.5, True, '3'):
            self.assertTrue(has(self._opts(lambda o: o['recovery_anchor'].__setitem__('max_inflight_s', v)),
                                'experiment_options.recovery_anchor.max_inflight_s:'), v)
        self.assertTrue(has(self._opts(lambda o: o['recovery_anchor'].__setitem__('max_inflight_provenance', 'V1_REFERENCE')),
                            'experiment_options.recovery_anchor.max_inflight_provenance:'))
        self.assertEqual(executor.MAX_INFLIGHT_PROVENANCES, ('MEASURED', 'DECLARED', 'ESTIMATE'))
        self.assertEqual(self._opts(lambda o: o.pop('recovery_anchor')), [])            # still optional as a whole

    def test_tail_within_max_inflight(self):
        self.assertEqual(self._opts(lambda o: o['recovery_anchor'].update(tail_s=3, max_inflight_s=3)), [])
        self.assertEqual(self._opts(lambda o: o['recovery_anchor'].update(tail_s=300, max_inflight_s=300)), [])
        self.assertEqual(self._opts(lambda o: o['recovery_anchor'].__setitem__('tail_s', 3)), [
            'experiment_options.recovery_anchor.tail_s: 3 s exceeds max_inflight_s 2.75 s (the excluded tail may not outlast the '
            'longest in-flight call)'])
        # N-1 probe: tail 300 on a world whose longest call is a few seconds
        self.assertIn('experiment_options.recovery_anchor.tail_s: 300 s exceeds max_inflight_s 2.75 s (the excluded tail may not '
                      'outlast the longest in-flight call)', self._opts(lambda o: o['recovery_anchor'].__setitem__('tail_s', 300)))

    def test_anchor_docstring(self):
        doc = ' '.join(executor.__doc__.split())
        for t in ('max_inflight_s in (0, 300] is the world-derived maximum in-flight call duration computed by executor_config',
                  'SUM over the path\'s edges of timeout_ms x (retries + 1) + backoff x retries',
                  'plus the lock_timeout_ms of datastores on the path',
                  'plus the measured queue handler_mean_s of queues fed on the path',
                  'is the weakest provenance of its inputs', 'tail_s <= max_inflight_s'):
            self.assertIn(t, doc)

    # ---- I10 binomial_upper (M-2)
    def test_binomial_upper_not_plug_in(self):
        e = metrics.CATALOGUE['target_non2xx_exact_binomial']
        self.assertEqual(e['aggregation'], metrics.BINOMIAL_UPPER_AGGREGATION)
        for t in ('H0 p_w <= p_B + d', 'not a known plug-in', 'one-sided Clopper-Pearson upper bound of p_B',
                  'at alpha_i / 2', 'Binomial(n_w, min(1, U_B + d))', 'size <= alpha_i by the union bound'):
            self.assertIn(t, e['aggregation'])
        doc = ' '.join(metrics.__doc__.split())
        self.assertIn('The baseline is ESTIMATED, never a known plug-in', doc)
        self.assertIn('U_B is the one-sided Clopper-Pearson upper bound of p_B at alpha_i / 2', doc)
        self.assertIn('Binomial(n_w, min(1, U_B + d)) at alpha_i / 2; by the union bound the size is <= alpha_i', doc)
        for n, x in metrics.CATALOGUE.items():                  # no entry keeps the plug-in wording
            text = ' '.join([x['aggregation'], x['description'], x['source']['query']])
            self.assertNotIn('vs the baseline p0', text, n)
            if x['aggregation'].startswith('binomial_upper') or x['statistic'] == 'binomial_upper':
                self.assertIn('Clopper-Pearson', text, n)
        # the entry keeps its statistic name; only its semantics are corrected
        self.assertEqual(metrics.CATALOGUE['target_non2xx_exact_binomial']['statistic'], 'exact_binomial')

    # ---- I10 endpoint filter (MINOR-5)
    def test_no_endpoint_filter(self):
        doc = ' '.join(metrics.__doc__.split())
        self.assertIn('NON_BUSINESS_ENDPOINTS exclusion (health / readiness / metrics paths) is NOT part of any I10 query unless the '
                      'entry says so', doc)
        self.assertIn('An evaluator that filters must request an I10 change', doc)
        self.assertEqual(metrics.example()['notes'], metrics.ENDPOINT_FILTER_NOTE)
        for n, x in metrics.CATALOGUE.items():
            self.assertNotIn('endpoint', x['source']['query'], n)


class Revision17(unittest.TestCase):
    """Interface revision 1.7 (iface/CHANGES.md): I1 latency-window sums and queue conservation (FIX); I4 checks[].guard / on_fail
    and disposition_rules.inconclusive; I10 gate_a_departure."""

    TW = [{'0.05': 5, '0.1': 7, '+Inf': 7}, {'0.05': 5, '0.1': 8, '+Inf': 8}, {'0.05': 5, '0.1': 7, '+Inf': 7},
          {'0.05': 5, '0.1': 7, '0.25': 8, '+Inf': 8}]      # sums to the example target map; +Inf = target requests [7, 8, 7, 8]

    def _seg(self, mut):
        m = copy.deepcopy(world.example_measurement())
        mut(m['segments'][0])
        return world.validate(restamp(m))

    def _tw(self, mut=None):
        tw = copy.deepcopy(self.TW)
        if mut:
            mut(tw)
        return self._seg(lambda s: s.__setitem__('latency_windows', {'target': tw}))

    # ---- I1 1(a) window sums
    def test_namespace_windows_sum(self):
        self.assertEqual(self._tw(), [])
        self.assertEqual(self._tw(lambda tw: tw[0].update({'0.05': 6})),
                         ["segments[0].latency_windows.target: the windows do not sum to the segment latency map at le ['0.05']"])
        # 1.10 (X-1): a +-1 counter / histogram skew between adjacent windows is tolerated (Revision110 pins the > 1 case)
        self.assertEqual(self._tw(lambda tw: tw.__setitem__(slice(0, 2), [tw[1], tw[0]])), [])
        self.assertIn('segments[0].latency_windows.target: one window per requests window (3 windows, 4 requests)',
                      self._tw(lambda tw: tw.pop()))
        # step reading: window 3 omits 0.025 (reads 0) and the segment map omits 0.025 too; adding it to one side breaks the sum
        self.assertEqual(self._tw(lambda tw: tw[3].update({'0.025': 1})),
                         ["segments[0].latency_windows.target: the windows do not sum to the segment latency map at le ['0.025']"])
        self.assertEqual(self._seg(lambda s: s.__setitem__('latency_windows', {'target': [{}, {}, {}, {}]})), [])   # no per-window data
        self.assertEqual(self._seg(lambda s: s.__setitem__('latency_windows', {'namespace': [{'+Inf': 40}]})), [])  # no namespace map

    def test_service_and_slot_windows_sum(self):
        self.assertEqual(self._seg(lambda s: s['services']['svc-orders']['latency_windows'][1].update({'0.1': 7, '+Inf': 7})), [
            "segments[0].services.svc-orders.latency_windows: the windows do not sum to the segment latency map at le "
            "['0.1', '0.25', '+Inf']"])          # 1.10: the +Inf 7 vs requests 8 skew (1) is within X-1 tolerance
        sw = [{'0.005': 8, '0.01': 11, '0.05': 12, '+Inf': 12}, {'0.005': 7, '0.01': 11, '0.05': 11, '+Inf': 11},
              {'0.005': 7, '0.01': 11, '0.05': 12, '+Inf': 12}, {'0.005': 8, '0.01': 12, '0.05': 13, '+Inf': 13}]
        self.assertEqual(self._seg(lambda s: s['slots']['svc-orders/pg-main'].__setitem__('latency_windows', sw)), [])
        sw[0]['0.005'] = 9
        self.assertEqual(self._seg(lambda s: s['slots']['svc-orders/pg-main'].__setitem__('latency_windows', sw)), [
            "segments[0].slots.svc-orders/pg-main.latency_windows: the windows do not sum to the segment latency map at le ['0.005']"])

    def test_stepper_is_step(self):
        """_windows_sum's bisecting _stepper gives _step's value for every key: sparse, unsorted, repeated le spellings
        (the first in dict order wins), +Inf, keys between, below and above the present ones, NaN."""
        import random
        rng = random.Random(7)
        les = ['0.001', '0.005', '0.01', '0.025', '0.05', '0.1', '0.25', '0.5', '1', '2.5', '5', '10', '+Inf']
        probes = les + ['0.0001', '0.007', '0.3', '7', '1e3', '1.0', '0.10', 'NaN']
        maps = [{}, {'+Inf': 3}, {'0.1': 2, '0.10': 5, '+Inf': 9}, {'0.10': 5, '0.1': 2}, {'NaN': 4, '1': 1}]
        for _ in range(300):
            keys = rng.sample(les + ['1.0', '0.10', '1e1'], rng.randint(1, 10))
            maps.append({k: rng.randint(0, 50) for k in keys})
        for h in maps:
            at = world._stepper(h)
            for k in probes + list(h):
                self.assertEqual(at(k), world._step(h, k), (h, k))

    # ---- I1 1(b) queue conservation
    def test_queue_conservation(self):
        q = world.example_measurement()['segments'][0]['slots']['svc-worker/orders-q']
        a, c, d = q['arrival_counts'], q['consumed'], q['depth']
        self.assertEqual([a[i] - (c[i] + d[i] - d[i - 1]) for i in range(1, 4)], [0, 0, 0])
        # the enforced indexing is the same-window one; the shifted a[i-1] reading does not hold on the example (convention pin)
        self.assertNotEqual([a[i - 1] - (c[i] + d[i] - d[i - 1]) for i in range(1, 4)], [0, 0, 0])
        at = 'segments[0].slots.svc-worker/orders-q'
        msg = '%s: arrival_counts[i] != consumed[i] + depth[i] - depth[i-1] (within 1 message) at windows %s'
        self.assertEqual(self._seg(lambda s: s['slots']['svc-worker/orders-q']['arrival_counts'].__setitem__(2, 7)), [msg % (at, [2])])
        self.assertEqual(self._seg(lambda s: s['slots']['svc-worker/orders-q']['arrival_counts'].__setitem__(2, 6)), [])     # 1 msg
        self.assertEqual(self._seg(lambda s: s['slots']['svc-worker/orders-q']['arrival_counts'].__setitem__(0, 60)), [])    # window 0
        self.assertEqual(self._seg(lambda s: s['slots']['svc-worker/orders-q']['depth'].__setitem__(1, 4)), [msg % (at, [1, 2])])
        self.assertEqual(self._seg(lambda s: s['slots']['svc-worker/orders-q']['depth'].append(0)), [])   # other length: not checked
        self.assertEqual(self._seg(lambda s: s['slots']['svc-worker/orders-q'].pop('arrival_counts')), [])
        sq = {'depth': [0, 2, 1], 'consumed': [5, 5, 6], 'handler_s': [0.1, 0.1, 0.1], 'arrival_counts': [5, 7, 5]}
        self.assertEqual(self._seg(lambda s: s.__setitem__('queue', dict(sq))), [])
        self.assertEqual(self._seg(lambda s: s.__setitem__('queue', dict(sq, arrival_counts=[5, 4, 5]))),
                         [msg % ('segments[0].queue', [1])])
        self.assertIn('depth[i] is the depth at the END of window i', ' '.join(world.__doc__.split()))
        self.assertIn('arrival_counts[i] == consumed[i] + depth[i] - depth[i-1], within 1 message', ' '.join(world.__doc__.split()))

    # ---- I4 2(a) guard / on_fail
    def v(self, mut):
        c = copy.deepcopy(contract.example_frozen())
        mut(c['acceptance']['checks'])
        return contract.validate(reseal(c))

    def test_example_guard(self):
        g = contract.example()['acceptance']['checks'][-1]
        self.assertEqual((g['metric'], g['role'], g['guard'], g['on_fail']), ('gate_a_departure', 'baseline', True, 'INCONCLUSIVE'))
        self.assertEqual(g['alpha_allocated']['holm_family'], 'guard')
        self.assertEqual(contract.validate(contract.example_frozen()), [])
        self.assertEqual(contract.validate(contract.example()), [])
        self.assertEqual(self.v(lambda ks: ks[-1].__setitem__('on_fail', 'INCONCLUSIVE')), [])

    def test_guard_rules(self):
        self.assertEqual(self.v(lambda ks: ks[-1].__setitem__('on_fail', 'REJECT')), [
            'acceptance.checks[2].on_fail: a guard check fails INCONCLUSIVE, never REJECT',
            'acceptance.checks[2]: gate_a_departure is judged only by a baseline guard with on_fail INCONCLUSIVE'])
        self.assertIn('acceptance.checks[2].on_fail: a guard check fails INCONCLUSIVE, never REJECT',
                      self.v(lambda ks: ks[-1].pop('on_fail')))                       # absent = REJECT
        for role in ('effect', 'recovery', 'stationarity'):
            with self.subTest(role=role):
                why = self.v(lambda ks: ks[0].update(guard=True, on_fail='INCONCLUSIVE', role=role))
                self.assertIn('acceptance.checks[0].guard: a %s check may not be a guard (only baseline)' % role, why)
        self.assertIn('acceptance.checks[2]: gate_a_departure is judged only by a baseline guard with on_fail '
                      'INCONCLUSIVE', self.v(lambda ks: ks[-1].pop('guard')))
        self.assertIn('acceptance.checks[2]: gate_a_departure is judged only by a baseline guard with on_fail '
                      'INCONCLUSIVE', self.v(lambda ks: ks[-1].__setitem__('guard', False)))
        self.assertEqual(self.v(lambda ks: ks[0].__setitem__('on_fail', 'INCONCLUSIVE')), [        # 1.8: only a guard may
            'acceptance.checks[0].on_fail: INCONCLUSIVE is allowed only on a guard check (role effect: its FAIL may not be declared away)'])
        self.assertEqual(self.v(lambda ks: ks[0].__setitem__('on_fail', 'REJECT')), [])
        self.assertTrue(has(self.v(lambda ks: ks[0].__setitem__('on_fail', 'PASS')), 'acceptance.checks[0].on_fail:'))
        self.assertTrue(has(self.v(lambda ks: ks[0].__setitem__('guard', 'yes')), 'acceptance.checks[0].guard:'))
        self.assertEqual((contract.GUARD_ROLES, contract.ON_FAIL), (('baseline',), ('REJECT', 'INCONCLUSIVE')))
        doc = ' '.join(contract.__doc__.split())
        self.assertIn("compares the episode's OWN pre-injection baseline with the Gate-A distribution", doc)
        self.assertIn('effect, recovery and stationarity checks may not', doc)
        self.assertIn('a recovery or post-recovery guard would turn a genuine non-recovery into INCONCLUSIVE', doc)
        self.assertNotIn('no other check is ever downgraded', doc)         # 1.8: replaced by the effect-only downgrade

    def test_stationarity_or_recovery_guard_refused(self):
        """1.7 amended (D-STAT-2, r6r4 NEW-1): the example guard moved to a stationarity or recovery window is refused."""
        for role in ('stationarity', 'recovery'):
            with self.subTest(role=role):
                self.assertEqual(self.v(lambda ks: ks[-1].__setitem__('role', role)), [
                    'acceptance.checks[2].guard: a %s check may not be a guard (only baseline)' % role,
                    'acceptance.checks[2]: gate_a_departure is judged only by a baseline guard with on_fail INCONCLUSIVE'])
        self.assertEqual(self.v(lambda ks: ks[-1].update(role='stationarity', guard=False, on_fail='REJECT', metric='slot_op_rate_ratio',
                                                         mde_ref=dict(ks[-1]['mde_ref'], metric='slot_op_rate_ratio'))), [])

    def test_binomial_effective_counts(self):
        """1.7 amended (D-STAT-1, r6r4 NEW-2): every binomial entry is judged on dispersion-deflated effective counts."""
        binom = [n for n, e in metrics.CATALOGUE.items() if e['statistic'] == 'exact_binomial' or 'binomial' in e['aggregation']]
        self.assertEqual(sorted(binom), ['binomial_fraction_consistency', 'target_non2xx_exact_binomial'])
        for n in binom:
            self.assertIn(metrics.BINOMIAL_EFFECTIVE_COUNTS, metrics.CATALOGUE[n]['aggregation'], n)
        for t in ('binomial_upper floors k_w and n_B and ceils n_w and k_B', "n_effective_rule.inflation (>= 1, upper-CI phi x tau)"):
            self.assertIn(t, metrics.BINOMIAL_EFFECTIVE_COUNTS)        # 1.8: directional rounding (was floor for both)
        doc = ' '.join(metrics.__doc__.split())
        for t in ('EVERY binomial statistic (the tests binomial_upper, binomial_band, binomial_two_sided and the exact_binomial entries)',
                  'The union-bound Clopper-Pearson rule above stays the r3 test', "Chan's exact unconditional test is deferred"):
            self.assertIn(t, doc)
        self.assertEqual(metrics.CATALOGUE['target_non2xx_exact_binomial']['aggregation'], metrics.BINOMIAL_UPPER_AGGREGATION)
        self.assertIn('Clopper-Pearson', metrics.BINOMIAL_UPPER_AGGREGATION)

    # ---- I4 2(b) disposition_rules.inconclusive
    def test_disposition_inconclusive(self):
        d = contract.example()['acceptance']['checks'][0]['disposition_rules']
        self.assertEqual(d['inconclusive'], {'n_below': 'n_required_x_inflation', 'max_gap_s': 15})
        self.assertIn('INCONCLUSIVE', d)                                                  # the prose is kept
        ok = [{}, {'resolution': 'bucket_width'}, {'max_gap_s': 0.5}, {'n_below': 'n_required_x_inflation', 'max_gap_s': 30,
                                                                         'resolution': 'bucket_width'}]
        for x in ok:
            self.assertEqual(self.v(lambda ks: ks[1]['disposition_rules'].__setitem__('inconclusive', x)), [], x)
        self.assertEqual(self.v(lambda ks: ks[1]['disposition_rules'].pop('inconclusive', None)), [])
        for k, val in (('n_below', 'n_required'), ('max_gap_s', 0), ('max_gap_s', -1), ('resolution', 'quantile')):
            with self.subTest(field=k, value=val):
                self.assertTrue(has(self.v(lambda ks: ks[0]['disposition_rules']['inconclusive'].__setitem__(k, val)),
                                    'acceptance.checks[0].disposition_rules.inconclusive.%s:' % k))
        self.assertIn('acceptance.checks[0].disposition_rules.inconclusive.extra: is not a known field',
                      self.v(lambda ks: ks[0]['disposition_rules']['inconclusive'].__setitem__('extra', 1)))
        doc = ' '.join(contract.__doc__.split())
        for t in ('the observed n is below n_required x n_effective_rule.inflation', 'a scrape gap in the judged window exceeds '
                  'max_gap_s', 'the criterion lies within the full bucket widths'):
            self.assertIn(t, doc)

    # ---- I10 gate_a_departure
    def test_gate_a_departure_metric(self):
        e = metrics.CATALOGUE['gate_a_departure']
        self.assertEqual((e['unit'], e['statistic'], e['series'], e['q01_v3_supported'], e['histogram']),
                         ('dimensionless', 'two_sample_departure', 'judged', False, False))
        self.assertEqual(e['families'], ['F%02d' % i for i in range(1, 10)])            # every family (the ALL convention)
        self.assertIn("episode's own pre-injection baseline windows, against the same statistic over the Gate-A windows",
                      e['source']['query'])
        for t in ("two-sided two-sample test at the check's alpha", 'between-segment term', 'effective blocks'):
            self.assertIn(t, e['aggregation'])
        self.assertEqual(metrics.validate(metrics.example()), [])
        self.assertEqual(contract.GUARD_METRICS, ('gate_a_departure',))


class Revision18(unittest.TestCase):
    """Interface revision 1.8 (iface/CHANGES.md; REVIEW-GEN-F-DELTA2-037054e L-1, MINOR, D-1, D-2): I4 guard precedence and the
    guard-only on_fail INCONCLUSIVE; I10 directional, exact-at-multiples effective counts."""

    def v(self, mut):
        c = copy.deepcopy(contract.example_frozen())
        mut(c['acceptance']['checks'])
        return contract.validate(reseal(c))

    # ---- I4 guard precedence (L-1 ruling)
    def test_guard_precedence_text(self):
        """The 1.8 L-1 effect-only rule is superseded by 1.9 (Revision19); its text must be gone."""
        self.assertEqual(iface.REVISION, '1.11')
        doc = ' '.join(contract.__doc__.split())
        self.assertNotIn('downgrades ONLY effect-role FAILs', doc)
        self.assertNotIn('ALL OTHER FAILs STAND', doc)
        self.assertNotIn('no other check is ever downgraded', doc)
        self.assertIn('supersedes the 1.8 L-1 effect-only rule', doc)

    # ---- I4 on_fail INCONCLUSIVE only on a guard (MINOR)
    def test_on_fail_inconclusive_guard_only(self):
        msg = 'acceptance.checks[%d].on_fail: INCONCLUSIVE is allowed only on a guard check (role %s: its FAIL may not be declared away)'
        for i, role in ((0, 'effect'), (1, 'recovery'), (1, 'stationarity'), (1, 'baseline')):
            with self.subTest(role=role):
                self.assertEqual(self.v(lambda ks: ks[i].update(role=role, on_fail='INCONCLUSIVE')), [msg % (i, role)])
        self.assertEqual(self.v(lambda ks: ks[1].update(role='recovery', on_fail='INCONCLUSIVE', guard=False)), [msg % (1, 'recovery')])
        self.assertEqual(self.v(lambda ks: ks[1].update(role='recovery', on_fail='REJECT')), [])
        self.assertEqual(self.v(lambda ks: None), [])                          # the example guard keeps on_fail INCONCLUSIVE
        doc = ' '.join(contract.__doc__.split())
        self.assertIn('INCONCLUSIVE is allowed ONLY on a guard check', doc)

    # ---- I10 effective counts (D-1, D-2)
    def test_exact_multiples(self):
        from fractions import Fraction
        self.assertEqual(math.floor(33 / 1.1), 29)                               # the D-2 IEEE defect
        self.assertEqual((metrics.eff_floor(33, 1.1), metrics.eff_ceil(33, 1.1)), (30, 30))
        for infl in (1.0, 1.1, 1.2, 1.3, 1.4, 2.4, 3.0):
            q = Fraction(str(infl))
            for x in range(0, 2001):
                e = Fraction(x) / q
                self.assertEqual(metrics.eff_floor(x, infl), math.floor(e), (x, infl))
                self.assertEqual(metrics.eff_ceil(x, infl), math.ceil(e), (x, infl))

    def test_directional_rounding(self):
        # the D-1 example: kw / nw / kB / nB = 47 / 143 / 13 / 251, infl 2
        self.assertEqual(metrics.effective_counts('binomial_upper', 2, k_w=47, n_w=143, k_b=13, n_b=251),
                         {'k_w': 23, 'n_w': 72, 'k_b': 7, 'n_b': 125})
        self.assertEqual(metrics.effective_counts('binomial_two_sided', 2, k_w=47, n_w=143), {'k_w': [23, 24], 'n_w': 72})
        self.assertEqual(metrics.effective_counts('binomial_two_sided', 2, k_w=46, n_w=142), {'k_w': [23], 'n_w': 71})
        self.assertEqual(metrics.effective_counts('binomial_band', 2, n_w=143), {'n_w': 71})
        self.assertEqual(metrics.effective_counts('binomial_upper', 1.1, k_w=33, n_w=33, k_b=33, n_b=33),
                         {'k_w': 30, 'n_w': 30, 'k_b': 30, 'n_b': 30})
        with self.assertRaises(ValueError):
            metrics.effective_counts('exact_binomial', 2, n_w=10)
        t = metrics.BINOMIAL_EFFECTIVE_COUNTS
        for x in ('binomial_upper floors k_w and n_B and ceils n_w and k_B', 'binomial_two_sided uses n_eff = ceil(n / infl) and the '
                  'larger p of k_eff = floor and ceil(k / infl)', 'binomial_band decides on the raw k / n and checks feasibility at '
                  'n_eff = floor(n / infl)', 'floor(x / infl + 1e-9), ceil(x / infl - 1e-9)'):
            self.assertIn(x, t)
        doc = ' '.join(metrics.__doc__.split())
        for x in ('binomial_upper (PASS = H0 rejected) k_w and n_B round DOWN (floor), n_w and k_B round UP (ceil)',
                  'the LARGER p-value is used', 'the decision uses the RAW k / n', 'so an exact multiple is not off by one',
                  'The union-bound Clopper-Pearson rule above stays the r3 test', "Chan's exact unconditional test is deferred"):
            self.assertIn(x, doc)
        self.assertNotIn('k_eff = floor(k / infl), n_eff = floor(n / infl)', doc)  # the 1.7 floor-both text is gone
        for n in ('target_non2xx_exact_binomial', 'binomial_fraction_consistency'):
            self.assertIn(t, metrics.CATALOGUE[n]['aggregation'])


class Revision19(unittest.TestCase):
    """Interface revision 1.9 (iface/CHANGES.md): guard precedence D-STAT-5 (REVIEW-STATISTICAL-GEN-A-3b04036-r6r5), superseding
    1.8 L-1: a measured pre-injection guard departure downgrades EVERY FAIL to MISSING (GUARD_DEPARTURE)."""

    def setUp(self):
        self.c = contract.example_frozen()
        self.ids = [k['id'] for k in self.c['acceptance']['checks']]     # effect, effect, guard
        self.guard = self.ids[-1]

    def _recovery_contract(self):
        c = copy.deepcopy(self.c)
        c['acceptance']['checks'][1]['role'] = 'recovery'
        return reseal(c)

    def test_departure_plus_recovery_fail_is_inconclusive(self):
        c = self._recovery_contract()
        self.assertEqual(contract.validate(c), [])
        v = {self.ids[0]: 'PASS', self.ids[1]: 'FAIL', self.guard: 'FAIL'}        # recovery FAIL + measured guard departure
        out = contract.guard_precedence(contract.contract_rows(c, v))
        self.assertEqual(out, {self.ids[0]: ('PASS', None), self.ids[1]: ('MISSING', 'GUARD_DEPARTURE'),
                               self.guard: ('MISSING', 'GUARD_DEPARTURE')})
        self.assertEqual([x for x, _ in out.values() if x == 'FAIL'], [])          # every FAIL is MISSING
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, v)), 'INCONCLUSIVE')
        # all FAIL with a departure: still INCONCLUSIVE, every row MISSING / GUARD_DEPARTURE
        allfail = {i: 'FAIL' for i in self.ids}
        self.assertEqual(set(contract.guard_precedence(contract.contract_rows(c, allfail)).values()), {('MISSING', 'GUARD_DEPARTURE')})
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, allfail)), 'INCONCLUSIVE')
        # I6 accepts the resulting rows as INCONCLUSIVE (needs MISSING and no FAIL)
        e = copy.deepcopy(evaluation.example())
        e['contract_sha256'] = c['scientific_sha256']
        e['checks'] = [{'id': i, 'metric': None, 'driver_value': None, 'independent_value': None, 'agreement_tolerance': 0,
                        'driver_verdict': vv, 'verdict': vv, 'agree': True, **({'detail': d} if d else {})}
                       for i, (vv, d) in contract.guard_precedence(contract.contract_rows(c, v)).items()]
        e['disposition'], e['reasons'] = 'INCONCLUSIVE', ['GUARD_DEPARTURE: %s departed from Gate-A' % self.guard]
        self.assertEqual(evaluation.validate(restamp(e)), [])

    def test_unmeasured_guard_is_never_a_departure(self):
        c = self._recovery_contract()
        v = {self.ids[0]: 'PASS', self.ids[1]: 'FAIL', self.guard: 'MISSING'}
        self.assertEqual(contract.guard_precedence(contract.contract_rows(c, v)), {i: (x, None) for i, x in v.items()})
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, v)), 'REJECT')               # the recovery FAIL stands
        v = {self.ids[0]: 'FAIL', self.ids[1]: 'PASS', self.guard: 'PASS'}
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, v)), 'REJECT')               # no departure: every FAIL stands
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, {i: 'PASS' for i in self.ids})), 'TRAINABLE')
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, {self.ids[0]: 'PASS', self.ids[1]: 'MISSING', self.guard: 'PASS'})),
                         'INCONCLUSIVE')

    def test_text_and_kept_rules(self):
        doc = ' '.join(contract.__doc__.split())
        for t in ('a MEASURED pre-injection guard departure (the guard check FAILs) downgrades EVERY FAIL to MISSING with detail '
                  'GUARD_DEPARTURE, so the disposition is INCONCLUSIVE',
                  'An UNMEASURED guard is MISSING and is never a departure',
                  'a departure is measured BEFORE injection and cannot be caused by the fault',
                  'invalidates EVERY Gate-A-derived threshold, recovery included',
                  'The NEW-1 masking concern was about recovery-window guards, which are forbidden',
                  'disposition false-REJECT rate was uncontrolled, 0.10-0.91'):
            self.assertIn(t, doc)
        self.assertEqual(contract.GUARD_DEPARTURE, 'GUARD_DEPARTURE')
        g = contract.example()['acceptance']['checks'][-1]
        self.assertIn('downgrades every FAIL to MISSING (GUARD_DEPARTURE)', g['disposition_rules']['INCONCLUSIVE'])
        self.assertIn('downgrades every FAIL to MISSING (GUARD_DEPARTURE)', metrics.CATALOGUE['gate_a_departure']['description'])
        # kept from 1.8: on_fail INCONCLUSIVE only on guards; guards baseline-only; directional rounding
        c = copy.deepcopy(self.c)
        c['acceptance']['checks'][1].update(role='recovery', on_fail='INCONCLUSIVE')
        self.assertTrue(has(contract.validate(reseal(c)), 'acceptance.checks[1].on_fail: INCONCLUSIVE is allowed only on a guard'))
        self.assertEqual(contract.GUARD_ROLES, ('baseline',))
        self.assertEqual(metrics.effective_counts('binomial_upper', 2, k_w=47, n_w=143, k_b=13, n_b=251),
                         {'k_w': 23, 'n_w': 72, 'k_b': 7, 'n_b': 125})


class Revision110(unittest.TestCase):
    """Interface revision 1.10 (iface/CHANGES.md): I1 X-1 +Inf tolerance; I4 D-STAT-5a scientific-only downgrade and typed
    planning; I2 v1_reference and role labels; I10 compound design_alpha / v4 fault_count and the MAX_EFFECT_WINDOW_S pin."""

    TW = Revision17.TW

    def _seg(self, mut):
        m = copy.deepcopy(world.example_measurement())
        mut(m['segments'][0])
        return world.validate(restamp(m))

    def _tw(self, mut):
        tw = copy.deepcopy(self.TW)
        mut(tw)
        return self._seg(lambda s: s.__setitem__('latency_windows', {'target': tw}))

    # ---- I1 X-1
    def test_inf_tolerance(self):
        self.assertEqual(world.INF_WINDOW_TOLERANCE, 1)
        at = 'segments[0].latency_windows.target'
        # requests [7, 8, 7, 8]; windows 0 / 1 swapped: skew 1 each, totals equal -> tolerated
        self.assertEqual(self._tw(lambda tw: tw.__setitem__(slice(0, 2), [tw[1], tw[0]])), [])
        # a per-window skew of 2 is refused (windows 0 and 3 shifted by 2, buckets still summing)
        w0 = {'0.05': 5, '0.1': 5, '+Inf': 5}
        w3 = {'0.05': 5, '0.1': 9, '0.25': 10, '+Inf': 10}
        self.assertEqual(self._tw(lambda tw: (tw.__setitem__(0, w0), tw.__setitem__(3, w3))),
                         ["%s: window +Inf must equal that window's requests within 1 at windows [0, 3]" % at])
        # segment totals: the segment +Inf against the requests total, within 1
        self.assertEqual(self._seg(lambda s: (s['target'].__setitem__('requests', [7, 8, 7, 9]),
                                              s.__setitem__('latency_windows', {'target': copy.deepcopy(self.TW)}))), [])
        self.assertEqual(self._seg(lambda s: (s['target'].update(requests=[8, 9, 8, 7], errors=[0, 0, 0, 0]),
                                              s.__setitem__('latency_windows', {'target': copy.deepcopy(self.TW)}))),
                         ['%s: the segment +Inf 30 and the requests total 32 differ by more than 1' % at])
        # the bucket sum stays exact
        self.assertEqual(self._tw(lambda tw: tw[2].update({'0.05': 6})),
                         ["%s: the windows do not sum to the segment latency map at le ['0.05']" % at])
        doc = ' '.join(world.__doc__.split())
        self.assertIn('each window\'s +Inf equals that window\'s requests within +-1', doc)
        self.assertIn('The bucket sum stays EXACT', doc)

    # ---- I4 D-STAT-5a
    def _c(self):
        c = copy.deepcopy(contract.example_frozen())
        c['acceptance']['checks'][1]['role'] = 'recovery'
        return reseal(c)

    def test_integrity_never_downgraded(self):
        c = self._c()
        ids = [k['id'] for k in c['acceptance']['checks']]
        v = {ids[0]: 'PASS', ids[1]: 'FAIL', ids[2]: 'FAIL'}                    # recovery FAIL + measured guard departure
        rows = contract.contract_rows(c, v, {'FREEZE': ('freeze', 'FAIL')})
        out = contract.guard_precedence(rows)
        self.assertEqual(out['FREEZE'], ('FAIL', None))                          # never downgraded
        self.assertEqual(out[ids[1]], ('MISSING', 'GUARD_DEPARTURE'))
        d = contract.guard_disposition(rows)
        self.assertIn(d, ('INVALID', 'REJECT'))
        self.assertNotEqual(d, 'INCONCLUSIVE')
        self.assertEqual(d, 'INVALID')
        for kind in contract.INTEGRITY_KINDS:
            with self.subTest(kind=kind):
                r = contract.contract_rows(c, v, {'X': (kind, 'FAIL')})
                self.assertEqual(contract.guard_precedence(r)['X'], ('FAIL', None))
                self.assertEqual(contract.guard_disposition(r), 'INVALID')
        # without the integrity FAIL the 1.9 rule holds
        self.assertEqual(contract.guard_disposition(contract.contract_rows(c, v, {'FREEZE': ('freeze', 'PASS')})), 'INCONCLUSIVE')
        self.assertEqual(contract.INTEGRITY_KINDS, ('freeze', 'identity', 'lifecycle', 'seal', 'binding', 'telemetry', 'window'))
        self.assertEqual(contract.SCIENTIFIC_ROLES,
                         ('effect', 'recovery', 'post_recovery', 'baseline', 'stationarity', 'pre_injection'))

    def test_scientific_roles_downgraded(self):
        for role in contract.SCIENTIFIC_ROLES:
            with self.subTest(role=role):
                rows = [{'id': 'g', 'kind': 'scientific', 'role': 'baseline', 'guard': True, 'verdict': 'FAIL'},
                        {'id': 'x', 'kind': 'scientific', 'role': role, 'guard': False, 'verdict': 'FAIL'}]
                self.assertEqual(contract.guard_precedence(rows)['x'], ('MISSING', 'GUARD_DEPARTURE'))
                self.assertEqual(contract.guard_disposition(rows), 'INCONCLUSIVE')
        with self.assertRaises(ValueError):
            contract.guard_precedence([{'id': 'x', 'kind': 'scientific', 'role': 'freeze', 'guard': False, 'verdict': 'FAIL'}])
        with self.assertRaises(ValueError):
            contract.guard_precedence([{'id': 'x', 'kind': 'checksum', 'role': None, 'guard': False, 'verdict': 'FAIL'}])
        doc = ' '.join(contract.__doc__.split())
        self.assertIn('the downgrade applies ONLY to SCIENTIFIC checks', doc)
        self.assertIn('INTEGRITY and precondition checks', doc)
        self.assertIn('are NEVER downgraded', doc)

    # ---- I4 planning (D)
    def test_planning(self):
        pl = contract.example()['members']['by_step']['m1']['planning']
        self.assertEqual(pl['schedule'], {'at_s': 420, 'duration_s': 180, 'clear': 'by_end'})
        self.assertIn('actuator_params', pl)

        def v(mut):
            c = copy.deepcopy(contract.example())
            mut(c['members']['by_step']['m1'])
            return contract.validate(reseal(c))
        self.assertEqual(v(lambda m: m.pop('planning')), [])
        self.assertEqual(v(lambda m: m['planning'].pop('schedule')), [])
        self.assertEqual(v(lambda m: m['planning'].update(separation='TARGET_DISJOINT', contaminated_by=[])), [])   # D's keys stay
        self.assertTrue(has(v(lambda m: m['planning'].__setitem__('actuator_params', [1])), 'members.by_step.m1.planning.actuator_params:'))
        self.assertIn('members.by_step.m1.planning.schedule.duration_s: is required',
                      v(lambda m: m['planning']['schedule'].pop('duration_s')))
        self.assertTrue(has(v(lambda m: m['planning']['schedule'].__setitem__('clear', 'never')), 'members.by_step.m1.planning.schedule.clear:'))
        self.assertTrue(has(v(lambda m: m.__setitem__('planning', [])), 'members.by_step.m1.planning:'))

    # ---- I2
    def _fault(self, mut):
        f = copy.deepcopy(fault.example())
        mut(f)
        return fault.validate(restamp(f))

    def test_v1_reference(self):
        r = fault.example()['v1_reference']
        self.assertIs(r['governing'], False)
        self.assertEqual(self._fault(lambda f: f['v1_reference'].pop('record')), [])
        self.assertIn('v1_reference.governing: must be False', self._fault(lambda f: f['v1_reference'].__setitem__('governing', True)))
        self.assertIn('v1_reference.note: is required', self._fault(lambda f: f['v1_reference'].pop('note')))
        self.assertTrue(has(self._fault(lambda f: f['v1_reference']['record'].__setitem__('sha256', 'x')), 'v1_reference.record.sha256:'))
        self.assertIn('v1_reference.record.path: is not a known field',
                      self._fault(lambda f: f['v1_reference']['record'].__setitem__('path', 'p')))

    def test_role_labels(self):
        for ok in (['A', 'B', 'C'], ['C'], [chr(65 + i) for i in range(26)], ['any']):
            self.assertEqual(self._fault(lambda f: f.__setitem__('compound_roles_allowed', ok)), [], ok)
        for bad in (['AB'], ['a'], ['any', 'C'], ['C', 'C']):
            self.assertTrue(self._fault(lambda f: f.__setitem__('compound_roles_allowed', bad)), bad)
        self.assertIn('labels A-Z', ' '.join(fault.__doc__.split()))

    # ---- I10
    def test_compound_text_and_effect_window_pin(self):
        doc = ' '.join(metrics.__doc__.split())
        self.assertIn('arena.d9.q01-tolerances.v4 with fault_count N', doc)
        self.assertIn("every compound_only aggregation is a TEST AT THE CHECK'S design_alpha", doc)
        for n, e in metrics.CATALOGUE.items():
            if e.get('compound_only'):
                self.assertIn("a test at the check's design_alpha", e['aggregation'], n)
                self.assertNotIn('95 %', e['aggregation'], n)
        self.assertRegex(go_src('arena/internal/episodeharness/experiment_options.go'),
                         r'MaxExperimentWindow\s*=\s*%d \* time\.Second' % fault.MAX_EFFECT_WINDOW_S)
        self.assertEqual(fault.MAX_EFFECT_WINDOW_S, executor.MAX_WINDOW_S)


class Revision111(unittest.TestCase):
    """Interface revision 1.11 (iface/CHANGES.md; REVIEW-GEN-C-ea36232 MAJOR-2): I2 mechanism.params evidence_id is one exact
    segment id; sub-series selectors go in evidence_key (MEASURED only), several segments in evidence_ids."""

    SEG = 'small-sparse-s4711/gate-a#healthy'

    def _p(self, mut):
        f = copy.deepcopy(fault.example())
        mut(f['mechanism']['params']['baseline_slot_ops_per_window'])
        return fault.validate(restamp(f))

    def test_example(self):
        self.assertEqual(iface.REVISION, '1.11')
        p = fault.example()['mechanism']['params']['baseline_slot_ops_per_window']
        self.assertEqual((p['evidence_id'], p['evidence_key'], p['provenance']), (self.SEG, 'slots["svc-orders/pg-main"]', 'MEASURED'))
        self.assertIn(p['evidence_id'], [s['evidence_id'] for s in world.example_measurement()['segments']])   # exact segment id
        self.assertEqual(fault.validate(fault.example()), [])

    def test_evidence_id_exact(self):
        at = 'mechanism.params.baseline_slot_ops_per_window'
        for bad in (self.SEG + ' slots[svc-orders/pg-main]', self.SEG + ',small-sparse-s4711/gate-a#baseline',
                    'small-sparse-s4711/gate-a#gate_a.crash_to_ready_s', self.SEG + '#x', 'small sparse#healthy',
                    'small-sparse-s4711/gate-a[0]', self.SEG + '\t'):
            with self.subTest(evidence_id=bad):
                why = self._p(lambda p: p.__setitem__('evidence_id', bad))
                self.assertEqual(len(why), 1, why)
                self.assertTrue(why[0].startswith("%s: evidence id %r is not one exact segment id" % (at, bad[:80])), why)
        for ok in (self.SEG, 'stages/lr-case-p22/gate-a#pre_injection', 'small-sparse-s4711/gate-a'):
            self.assertEqual(self._p(lambda p: p.__setitem__('evidence_id', ok)), [], ok)

    def test_evidence_key(self):
        at = 'mechanism.params.baseline_slot_ops_per_window'
        for ok in ('slots["svc/slot"]', 'services["svc"]', 'gate_a.crash_to_ready_s', 'gate_a.per_service["svc"].undo_s'):
            self.assertEqual(self._p(lambda p: p.__setitem__('evidence_key', ok)), [], ok)
        for bad in ('slots[svc/slot]', 'slots["a","b"]', '#gate_a.k', 'Gate_A.x', 'slots["a b"]', ''):
            self.assertTrue(has(self._p(lambda p: p.__setitem__('evidence_key', bad)), '%s.evidence_key:' % at), bad)
        for prov in ('DECLARED', 'ESTIMATE', 'V1_REFERENCE'):
            self.assertEqual(self._p(lambda p: p.__setitem__('provenance', prov)),
                             ['%s.evidence_key: only a MEASURED parameter names a sub-series (provenance %s)' % (at, prov)])
        self.assertEqual(self._p(lambda p: p.pop('evidence_id')),
                         ['%s.evidence_key: selects a sub-series of the segment named by evidence_id (absent)' % at])
        self.assertEqual(self._p(lambda p: p.pop('evidence_key')), [])

    def test_evidence_ids(self):
        at = 'mechanism.params.baseline_slot_ops_per_window'
        two = [self.SEG, 'small-sparse-s4711/gate-a#baseline']
        self.assertEqual(self._p(lambda p: (p.pop('evidence_id'), p.pop('evidence_key'), p.__setitem__('evidence_ids', two))), [])
        self.assertEqual(self._p(lambda p: p.__setitem__('evidence_ids', two)), [])                 # evidence_id is one of them
        self.assertEqual(self._p(lambda p: p.__setitem__('evidence_ids', two[1:])),
                         ['%s.evidence_id: with evidence_ids it must be one of them' % at])
        self.assertEqual(self._p(lambda p: p.__setitem__('evidence_ids', [self.SEG, self.SEG])), ['%s.evidence_ids: must be unique' % at])
        why = self._p(lambda p: p.__setitem__('evidence_ids', [self.SEG, 'a#b,c#d']))
        self.assertTrue(why and why[0].startswith("%s: evidence id 'a#b,c#d' is not one exact segment id" % at), why)
        self.assertTrue(has(self._p(lambda p: p.__setitem__('evidence_ids', [])), '%s.evidence_ids:' % at))

    def test_docstring(self):
        doc = ' '.join(fault.__doc__.split())
        self.assertIn("consumers (A's check_inputs) match evidence_id exactly against the segment ids", doc)
        self.assertIn('evidence_key needs an evidence_id and provenance MEASURED', doc)
        self.assertIn('lists them in the optional `evidence_ids`', doc)

if __name__ == '__main__':
    unittest.main()
