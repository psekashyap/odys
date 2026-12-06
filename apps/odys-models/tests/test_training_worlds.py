"""Every model version declares the worlds it was trained on (`training_worlds` in SIX-STREAM-INVENTORY.json), so the evaluator
can promote it only on worlds it never saw. Stdlib only; fake inventories, no model artifact.

  python3 -I -B apps/odys-models/tests/test_training_worlds.py

The ids below are FAKE (repeated hex digits). The real Day 9 training groups are world_bundle_sha256 values (the group key of the
Day 9 world-group split, arena.day9.world-group-split.v1, ops/factory/v2/tools/dataset_provider.py GROUP_KEY); they exist only in
the private packaging run's inputs, not in this repository.
"""
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from odys_models import inventory  # noqa: E402

DAY9_STYLE = ['1' * 64, '2' * 64, '3' * 64]          # fake Day 9-style group ids (world_bundle_sha256 shape)
NEW_FACTORY_WORLD = 'a' * 64                       # a fake world the Factory generated later
_ABSENT = object()                                   # no `training_worlds` key at all


def fake_stream(sid, training_worlds=_ABSENT):
    raw = {'stream': sid, 'frozen_candidate_id': 'FAKE-%s|v1' % sid if sid.startswith('M5') else 'FAKE-%s' % sid,
           'features_ordered': ['f0'], 'n_features': 1, 'min_window_index': 3, 'all_files': {}, 'primary_artifacts': [],
           'thresholds': None}
    if training_worlds is not _ABSENT:
        raw['training_worlds'] = training_worlds
    return raw


def fake_inventory(d, **by_stream):
    doc = {'streams': [fake_stream(s, by_stream.get(s.replace('-', '_'), _ABSENT)) for s in inventory.STREAM_IDS]}
    p = os.path.join(d, 'SIX-STREAM-INVENTORY.json')
    with open(p, 'w') as fh:
        json.dump(doc, fh)
    return p


class TrainingWorlds(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()

    def tearDown(self):
        self.tmp.cleanup()

    def test_a_declared_list_is_loaded_and_a_new_factory_world_is_unseen(self):
        specs = inventory.load(fake_inventory(self.tmp.name, M1=DAY9_STYLE))
        m1 = specs['M1']
        self.assertEqual((m1.training_worlds_status, m1.training_worlds), ('DECLARED', frozenset(DAY9_STYLE)))
        self.assertTrue(m1.unseen_world(NEW_FACTORY_WORLD))
        self.assertFalse(m1.unseen_world(DAY9_STYLE[1]))
        self.assertIsNone(m1.unseen_world(None))          # a world of unknown identity is never counted as unseen

    def test_no_declaration_is_refused_for_promotion(self):
        specs = inventory.load(fake_inventory(self.tmp.name, M3=[], M4='not-a-list'))
        self.assertEqual(specs['M1'].training_worlds_status, 'MISSING')
        self.assertEqual(specs['M3'].training_worlds_status, 'EMPTY')
        self.assertEqual(specs['M4'].training_worlds_status, 'MALFORMED')
        for sid in ('M1', 'M3', 'M4'):
            self.assertEqual(specs[sid].training_worlds, frozenset())
            self.assertIsNone(specs[sid].unseen_world(NEW_FACTORY_WORLD), sid)
            self.assertTrue(specs[sid].training_worlds_reason)

    def test_an_id_that_is_not_a_world_bundle_sha256_is_malformed(self):
        for bad in (['ABC'], ['A' * 64], [1], ['1' * 64, '1' * 64]):
            specs = inventory.load(fake_inventory(self.tmp.name, M1=bad))
            self.assertEqual(specs['M1'].training_worlds_status, 'MALFORMED', bad)
            self.assertIsNone(specs['M1'].unseen_world(NEW_FACTORY_WORLD))


if __name__ == '__main__':
    unittest.main()
