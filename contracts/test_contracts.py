"""Focused tests for the ODYS shared contracts (stdlib unittest).

    python3 -I -m unittest discover -s contracts -p 'test_*.py'
"""
import copy
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(HERE)
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, 'examples'))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
import odys_contracts as oc  # noqa: E402
import build_examples  # noqa: E402

EX = os.path.join(HERE, 'examples')


def load(name):
    with open(os.path.join(EX, name)) as fh:
        return json.load(fh)


def mutate(rec, fn, reseal=True):
    r = copy.deepcopy(rec)
    fn(r)
    return oc.seal(r) if reseal else r


NO_INVENTORY = 'the six-stream inventory is a model artifact, not installed in %s (odys setup --models PATH)' % (
    os.path.dirname(os.path.dirname(os.path.dirname(build_examples.INVENTORY))))


class Examples(unittest.TestCase):
    @unittest.skipUnless(os.path.isfile(build_examples.INVENTORY), NO_INVENTORY)
    def test_examples_valid_and_deterministic(self):
        built = build_examples.build()
        for name, rec in built.items():
            self.assertEqual(load(name), rec, '%s is stale: rerun build_examples.py' % name)
            self.assertEqual(oc.problems(rec), [], name)
        self.assertEqual(oc.decision_trace_problems(built['decision.json'], built['investigation-trace.json']), [])

    def test_every_schema_file_is_a_known_contract(self):
        names = sorted(f[:-len('.schema.json')] for f in os.listdir(oc.SCHEMA_DIR) if f.endswith('.schema.json'))
        self.assertEqual(names, sorted(oc.CONTRACTS))
        for n in names:
            s = oc.load_schema(n)
            self.assertEqual(s['$id'], 'urn:odys:schema:' + n)
            self.assertEqual(s['properties']['schema']['const'], n)
            self.assertIs(s['additionalProperties'], False)


class Parity(unittest.TestCase):
    def test_action_kinds_equal_connector_actions(self):
        from v2.connector import schemas as conn
        self.assertEqual(tuple(conn.ACTIONS), oc.CONNECTOR_ACTIONS)
        kinds = oc.load_schema('odys.decision.v2')['properties']['candidate_actions']['items']['properties']['kind']['enum']
        self.assertEqual(tuple(kinds), oc.CONNECTOR_ACTIONS)

    def test_high_floor_equals_the_connector_approval_floor(self):
        """The actions a model never justifies are exactly the policy's always-HIGH actions."""
        from v2.connector import policy as pol
        self.assertEqual(tuple(pol.APPROVAL_FLOOR), oc.HIGH_FLOOR_ACTIONS)

    def test_decision_modes_never_include_auto_recover(self):
        from v2.connector import schemas as conn
        modes = oc.load_schema('odys.decision.v2')['properties']['mode']['enum']
        self.assertEqual(modes, [m for m in conn.MODES if m != 'AUTO_RECOVER'])

    @unittest.skipUnless(os.path.isfile(build_examples.INVENTORY), NO_INVENTORY)
    def test_stream_ids_equal_six_stream_inventory(self):
        with open(build_examples.INVENTORY) as fh:
            inv = json.load(fh)
        self.assertEqual(tuple(s['stream'] for s in inv['streams']), oc.STREAM_IDS)
        enum = oc.load_schema('odys.model.score.v1')['properties']['stream']['properties']['stream_id']['enum']
        self.assertEqual(tuple(enum), oc.STREAM_IDS)


class Refusals(unittest.TestCase):
    def assertRefused(self, rec, fragment):
        p = oc.problems(rec)
        self.assertTrue(any(fragment in x for x in p), 'expected %r in %s' % (fragment, p))

    # -- sealing
    def test_tampering_after_seal_is_detected(self):
        d = mutate(load('decision.json'), lambda r: r['confidence'].update(value=0.99), reseal=False)
        self.assertRefused(d, 'seal: content_sha256 does not match')

    # -- leakage and blinding (rule I)
    def test_label_aligned_or_truth_derived_features_cannot_be_represented(self):
        for key in ('label_aligned', 'truth_inputs_read', 'window_phase_aligned'):
            self.assertRefused(mutate(load('features.json'), lambda r: r['leakage'].update({key: True})), 'must be false')

    def test_decision_with_truth_access_is_refused(self):
        self.assertRefused(mutate(load('decision.json'), lambda r: r['inputs'].update(truth_accessed=True)), 'must be false')

    def test_decision_cannot_request_auto_recover(self):
        self.assertRefused(mutate(load('decision.json'), lambda r: r.update(mode='AUTO_RECOVER')), 'is not one of')

    def test_scores_are_shadow_only(self):
        self.assertRefused(mutate(load('score.not-scoreable.json'), lambda r: r.update(mode='LIVE')), 'must be "SHADOW"')

    def test_unknown_keys_are_refused(self):
        self.assertRefused(mutate(load('score.not-scoreable.json'), lambda r: r.update(fault_family='F06')), 'unknown key')

    # -- feature record
    def test_feature_order_must_follow_contract(self):
        def swap(r):
            r['features'][0], r['features'][1] = r['features'][1], r['features'][0]
        self.assertRefused(mutate(load('features.json'), swap), 'names/order differ')

    def test_missing_must_be_explicit(self):
        def fill(r):
            r['features'][0]['value'] = 1.0       # still flagged missing
        self.assertRefused(mutate(load('features.json'), fill), 'missing must be true exactly when value is null')

    def test_present_value_must_cite_inputs(self):
        def drop(r):
            f = next(x for x in r['features'] if not x['missing'])
            f['inputs'] = []
        self.assertRefused(mutate(load('features.json'), drop), 'must cite its source inputs')

    def test_cadence_flag_must_be_honest(self):
        self.assertRefused(mutate(load('features.json'), lambda r: r['source'].update(cadence_ok=True)), 'cadence_ok must equal')

    # -- score record
    def test_not_scoreable_cannot_carry_a_score(self):
        self.assertRefused(mutate(load('score.not-scoreable.json'), lambda r: r.update(score=1.0)), 'NOT_SCOREABLE needs score null')

    def test_scored_needs_hash_verified_artifact(self):
        r = mutate(load('score.scored-synthetic.json'), lambda r: r['artifact'].update(hash_verified=False))
        self.assertRefused(r, 'hash_verified true')

    def test_verdict_must_follow_threshold_and_direction(self):
        def flip(r):
            r['threshold'].update(defined=True, value=0.1)
            r['verdict'] = 'NOT_ANOMALOUS'           # 0.42 > 0.1 with HIGHER_IS_MORE_ANOMALOUS
        self.assertRefused(mutate(load('score.scored-synthetic.json'), flip), 'verdict does not follow')

    # -- decision
    def test_claims_must_cite_known_evidence(self):
        def bad(r):
            r['explanation']['claims'][0]['evidence_ids'] = ['ev-404']
        self.assertRefused(mutate(load('decision.json'), bad), 'cites unknown evidence')

    def test_recommend_needs_policy_allowed(self):
        def refuse(r):
            r['policy'].update(result='REFUSED', reasons=['cooldown active'])
        self.assertRefused(mutate(load('decision.json'), refuse), 'RECOMMEND needs policy.result ALLOWED')

    def test_refusal_needs_reason_and_no_selected_action(self):
        def refuse(r):
            r['outcome'] = {'kind': 'REFUSE', 'selected_action_id': None, 'refusal_reason': None}
        p = oc.problems(mutate(load('decision.json'), refuse))
        self.assertTrue(any('allows no SELECTED action' in x for x in p), p)
        self.assertTrue(any('needs a refusal_reason' in x for x in p), p)

    def test_rejected_action_needs_reason(self):
        self.assertRefused(mutate(load('decision.json'), lambda r: r['candidate_actions'][1].update(rejection_reason=None)),
                           'rejection_reason is required')

    # -- trace and trace/decision binding
    def test_trace_queries_are_read_only(self):
        self.assertRefused(mutate(load('investigation-trace.json'),
                                  lambda r: r['rounds'][0]['queries'][0].update(read_only=False)), 'must be true')

    def test_trace_budget_is_enforced(self):
        self.assertRefused(mutate(load('investigation-trace.json'), lambda r: r['budget'].update(max_queries=2)),
                           'exceeds budget.max_queries')

    def test_decision_must_bind_the_sealed_trace(self):
        d = load('decision.json')
        t = mutate(load('investigation-trace.json'), lambda r: r['rounds'][1]['hypothesis_updates'][1].update(posterior=0.9))
        p = oc.decision_trace_problems(d, t)
        self.assertTrue(any('is not the trace seal' in x for x in p), p)
        self.assertTrue(any('posterior differs from its last trace update' in x for x in p), p)

    def test_hypothesis_updates_chain(self):
        d = load('decision.json')
        t = mutate(load('investigation-trace.json'), lambda r: r['rounds'][1]['hypothesis_updates'][1].update(prior=0.5))
        self.assertTrue(any('is not the previous posterior' in x for x in oc.decision_trace_problems(d, t)))

    def test_timestamps_order_independent_of_precision(self):
        self.assertLess(oc.ts_epoch('2026-11-14T10:00:00.5Z'), oc.ts_epoch('2026-11-14T10:00:01Z'))
        self.assertGreater(oc.ts_epoch('2026-11-14T10:00:00.5Z'), oc.ts_epoch('2026-11-14T10:00:00Z'))


if __name__ == '__main__':
    unittest.main()
