"""The `needs_model_release` and `needs_golden_parity` markers of the Python tests (stdlib).

    sys.path.append(os.path.join(REPO, 'tools', 'check'))
    from model_release import needs_model_release

    @needs_model_release
    class TestX(unittest.TestCase):      # or on one test method

A test that reads the model release (the frozen detectors, the six-stream inventory and custody manifests, the runtime
pins, the research source the detectors import, which `./odys setup` downloads into the model root) is skipped, with
exactly REASON, where the release is not installed; where it is installed the test runs as it always did.

Installed means what `odys setup` reports as verified (apps/odys-cli/odys_setup.py, model_artifacts_state): install.status()
of apps/odys-models/odys_models/install.py finds every file apps/odys-models/model-artifacts.json lists in the model root
(common.MODEL_ROOT: $ODYS_MODEL_ROOT, else this checkout when it holds research/, else ~/.odys/models) with its committed
sha256. It is decided once per process.

`needs_golden_parity` marks a test that also reads the golden parity record (common.PARITY_FILE,
<model root>/apps/odys-models/parity/GOLDEN-PARITY.json). That record is not part of the model release: parity.py records
it on the scoring host, and it is not published. So such a test is also a `lab` test (lab_data.py): without the record it
skips with lab_data.REASON (and pytest deselects it by default); with the record and without the release it skips with
REASON; with both it runs.

The skip is an ordinary unittest skip, so a plain run of the file, `python3 -m unittest` and pytest all report it, and
`odys check` counts it against the declared skips of its item (tools/check/manifest.json).
"""
import functools
import os
import sys
import unittest

from lab_data import lab

REASON = 'run ./odys setup to fetch the model release'
MODELS_APP = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))), 'apps', 'odys-models')


def _models():
    """The odys_models package (its stdlib modules), imported without leaving apps/odys-models on sys.path."""
    sys.path.insert(0, MODELS_APP)
    try:
        import odys_models.common
        import odys_models.install
    finally:
        sys.path.remove(MODELS_APP)
    return sys.modules['odys_models']


@functools.lru_cache(maxsize=None)
def installed():
    """True when every file of the committed model manifest is in the model root with its committed hash."""
    return bool(_models().install.status()['ready'])


def needs_model_release(test):
    """Skip a test (or a TestCase class) with REASON unless the model release is installed."""
    return unittest.skipUnless(installed(), REASON)(test)


def golden_parity_recorded():
    """True when the golden parity record (never published) is in the model root."""
    return os.path.isfile(_models().common.PARITY_FILE)


def needs_golden_parity(test):
    """Mark a test (or a TestCase class) `lab` and skip it with lab_data.REASON unless the golden parity record is in the
    model root, then with REASON unless the model release is installed."""
    return lab(golden_parity_recorded())(needs_model_release(test))
