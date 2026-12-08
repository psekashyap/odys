"""An F01 effect member must be observable while its cause is active (planner.effect_observability_problem), offline.

QW-1v2 ep-a6883ba4197e73e4e148: the cause F07 paused svc-018's consumption of queue-001; svc-018 is reached only through
that queue and is the only caller of the effect svc-024, so no in-world call reached svc-024 during its crash and the
harness could only record F-POD-CRASH NOT_OBSERVED (INVALID). The planner now refuses such a member pair. The world below
is the shape of that world (factory-plan record of seed 9107098016900223142, reduced to the services that matter).
"""
import copy
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, '..', '..'))
from factory import planner as pl  # noqa: E402


def call(caller, target, route=False):
    return {'caller': caller, 'target': target, 'route': route, 'timeout_ms': 1000, 'worst_latency_ms': 5}


QW1 = {'amplification': {
    'traffic_entries': ['svc-000'],
    'calls': [call('svc-000', 'svc-001', True), call('svc-000', 'svc-002', True), call('svc-001', 'svc-005'),
              call('svc-018', 'svc-024')],
    'queue_links': [{'queue': 'queue-001', 'producer': 'svc-005', 'consumer': 'svc-018'}],
    'slot_queues': {'svc-018': {'q0': 'queue-001'}},
    'world_edges': [{'from': 'svc-018', 'to': 'svc-024', 'kind': 'sync'}]}}
CAUSE, EFFECT = {'service': 'svc-018', 'slot': 'q0'}, {'service': 'svc-024'}


class EffectObservability(unittest.TestCase):
    def test_the_qw1v2_world_is_refused_its_effect_has_no_caller_while_the_cause_is_active(self):
        why = pl.relation_problem('QW-1v2', CAUSE, EFFECT, QW1)
        self.assertEqual(why, "with svc-018's consumption of queue-001 stopped by the cause, no in-world caller of the effect "
                              "svc-024 (svc-018) receives traffic: the crash could never be observed")

    def test_another_live_caller_of_the_effect_makes_it_observable(self):
        rec = copy.deepcopy(QW1)
        rec['amplification']['calls'].append(call('svc-002', 'svc-024'))
        self.assertIsNone(pl.relation_problem('QW-1v2', CAUSE, EFFECT, rec))

    def test_a_cause_service_that_also_serves_http_keeps_calling_the_effect(self):
        rec = copy.deepcopy(QW1)
        rec['amplification']['calls'].append(call('svc-001', 'svc-018'))
        self.assertIsNone(pl.relation_problem('QW-1v2', CAUSE, EFFECT, rec))

    def test_another_queue_into_the_cause_service_keeps_it_live(self):
        rec = copy.deepcopy(QW1)
        rec['amplification']['queue_links'].append({'queue': 'queue-002', 'producer': 'svc-001', 'consumer': 'svc-018'})
        self.assertIsNone(pl.relation_problem('QW-1v2', CAUSE, EFFECT, rec))

    def test_unknown_traffic_fails_closed(self):
        self.assertIn('unknown', pl.effect_observability_problem('QW-1v2', {'service': 'svc-018', 'slot': 'q9'}, EFFECT, QW1))
        rec = copy.deepcopy(QW1)
        rec['amplification']['traffic_entries'] = []
        self.assertIn('unknown', pl.effect_observability_problem('QW-1v2', CAUSE, EFFECT, rec))

    def test_causes_that_keep_their_service_calling_are_not_screened(self):
        # DC-2v2 (F03 error rate on the caller) and DC-1v2 (F02 latency) keep the caller's calls flowing; IC-2v2 is independent
        for comp in ('DC-2v2', 'DC-1v2', 'IC-2v2'):
            self.assertIsNone(pl.effect_observability_problem(comp, CAUSE, EFFECT, QW1), comp)
        self.assertEqual(pl.CONSUMPTION_STOPPING_CAUSES, ('F07',))


if __name__ == '__main__':
    unittest.main()
