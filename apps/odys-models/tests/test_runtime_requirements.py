"""apps/odys-models/runtime-requirements.txt must pin exactly what golden-vector parity was established with (stdlib).

The parity record is read from the model root (common.PARITY_FILE), where it is regenerated on the scoring host.

    python3 -I -B apps/odys-models/tests/test_runtime_requirements.py
"""
import json
import os
import re
import sys
import unittest

APP = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, APP)
from odys_models import common  # noqa: E402  (stdlib: the parity record is data of the model root)
sys.path.append(os.path.join(common.REPO, 'tools', 'check'))
from model_release import needs_golden_parity  # noqa: E402  (the parity record is not part of the model release)


@needs_golden_parity
class RuntimeRequirements(unittest.TestCase):
    def setUp(self):
        with open(os.path.join(APP, 'runtime-requirements.txt')) as f:
            lines = [x.strip() for x in f if x.strip() and not x.startswith('#')]
        self.pins = {}
        for line in lines:
            m = re.fullmatch(r'([A-Za-z0-9._-]+)==([A-Za-z0-9._+!-]+)', line)
            self.assertIsNotNone(m, 'every requirement is an exact pin: %r' % line)
            self.assertNotIn(m.group(1).lower(), self.pins, 'listed twice: %s' % m.group(1))
            self.pins[m.group(1).lower()] = m.group(2)
        with open(common.PARITY_FILE) as f:     # <model root>/apps/odys-models/parity/GOLDEN-PARITY.json
            self.parity = json.load(f)

    def test_every_package_of_every_honoured_parity_entry_is_pinned_to_its_version(self):
        seen = 0
        for sid, e in self.parity['streams'].items():
            if e.get('status') != 'PASS':
                continue
            for pkg, version in (e.get('runtime') or {}).get('packages', {}).items():
                seen += 1
                self.assertEqual(self.pins.get(pkg.lower()), version, '%s: parity of %s was established with %s %s' % (pkg, sid, pkg, version))
        self.assertGreater(seen, 0, 'the parity record names its runtime packages')

    def test_the_parity_python_is_the_one_the_file_names(self):
        versions = {(e.get('runtime') or {}).get('python') for e in self.parity['streams'].values() if e.get('status') == 'PASS'}
        self.assertEqual(len(versions), 1)
        with open(os.path.join(APP, 'runtime-requirements.txt')) as f:
            self.assertIn('Python %s' % versions.pop(), f.read())


if __name__ == '__main__':
    unittest.main(verbosity=0)
