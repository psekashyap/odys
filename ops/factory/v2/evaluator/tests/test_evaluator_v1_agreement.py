"""Agreement of the independent evaluator with the recorded V1 Q01 verdicts of sealed V1 stages (read-only).

  nice -n 19 python3 -I -B ops/factory/v2/evaluator/tests/test_evaluator_v1_agreement.py
  ODYS_F3_V1_ALL=1 ...                     # all 69 recorded slots instead of the default 28-slot subset

The stages live under ~/day9-live-roots/LOCAL-RESEARCH-V1 (never written; only the files Q01 consumes are read, plus directory
listings for the seal structure). Absent root: skipped with the reason. The manifest is fixtures/v1-stages.json.
"""
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(HERE))))

from v2.iface import evaluation as i6  # noqa: E402
from v2.evaluator import evaluate as E  # noqa: E402
from v2.evaluator import v1_stage  # noqa: E402

LR = os.path.expanduser('~/day9-live-roots/LOCAL-RESEARCH-V1')
with open(os.path.join(HERE, 'fixtures', 'v1-stages.json')) as _f:
    MANIFEST = json.load(_f)
PRECONDITIONS = ('CONTRACT', 'TOLERANCES', 'SEAL', 'IDENTITY', 'LIFECYCLE', 'DRIVER', 'SERIALISATION')
EXCEPTION_CHECKS = {'Q01-RECOVERY', 'Q01-POST-RECOVERY', 'Q01-FAMILY-RECOVERY', 'Q01-QUEUE-DRAIN'}


@unittest.skipUnless(os.path.isdir(LR) and os.path.isdir(v1_stage.LR_HOME), 'sealed V1 roots or approved V1 records absent')
class V1Agreement(unittest.TestCase):
    def test_recorded_verdicts(self):
        want = None if os.environ.get('ODYS_F3_V1_ALL') else set(MANIFEST['default_subset'])
        tally = {'AGREE': 0, 'UNSUPPORTED_DETECTED': 0}
        for st in MANIFEST['stages']:
            key = '%s/%d' % (st['case'], st['seq'])
            if want is not None and key not in want:
                continue
            with self.subTest(stage=key):
                r = v1_stage.evaluate_slot(os.path.join(LR, st['case']), st['seq'])
                self.assertEqual(i6.validate(r), [])
                self.assertFalse([x for x in r['reasons'] if x.split(':')[0] in PRECONDITIONS], r['reasons'])
                bad = [c['id'] for c in r['checks'] if not c['agree']]
                if st['expected'] == 'AGREE':
                    self.assertEqual(bad, [])
                    self.assertFalse([x for x in r['reasons'] if x.startswith('DRIVER_DISAGREEMENT')])
                    self.assertEqual(r['driver']['outcome'], st['recorded_outcome'])
                    self.assertEqual(r['disposition'], {'PASS': E.TRAINABLE, 'REJECT': E.REJECT, 'INCONCLUSIVE': E.INCONCLUSIVE}[st['recorded_outcome']])
                    tally['AGREE'] += 1
                else:
                    # An exception this evaluator does not re-implement: detected, fail closed, never TRAINABLE.
                    self.assertEqual(r['disposition'], E.INVALID)
                    self.assertTrue(any(x.startswith('DRIVER_DISAGREEMENT') for x in r['reasons']))
                    self.assertTrue(any(n.startswith('UNSUPPORTED_V3_EXCEPTION') for n in r.get('notes', [])))
                    self.assertLessEqual({b.split('#')[0] for b in bad}, EXCEPTION_CHECKS)
                    tally['UNSUPPORTED_DETECTED'] += 1
        self.assertGreaterEqual(tally['AGREE'], 20)
        sys.stderr.write('\nV1 agreement: %s\n' % tally)


if __name__ == '__main__':
    unittest.main()
