"""pytest configuration of the repository: the `lab` marker.

A test marked with tools/check/lab_data.py's `lab` decorator needs data that is never published. Here it gets the
pytest marker `lab`, which pytest.ini registers and deselects by default (`-m "not lab"`); `pytest -m lab` selects
these tests. The test files themselves do not import pytest, so they also run under `python3 -m unittest`.
"""
import importlib.util
import os

import pytest

_spec = importlib.util.spec_from_file_location('lab_data', os.path.join(os.path.dirname(os.path.abspath(__file__)), 'tools', 'check', 'lab_data.py'))
lab_data = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(lab_data)


@pytest.hookimpl(tryfirst=True)     # before the -m deselection of pytest's own mark plugin
def pytest_collection_modifyitems(config, items):
    for item in items:
        if lab_data.is_lab(getattr(item, 'obj', None)) or lab_data.is_lab(getattr(item, 'cls', None)):
            item.add_marker(pytest.mark.lab)
