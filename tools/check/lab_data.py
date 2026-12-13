"""The `lab` marker of the Python tests that need data that is never published (stdlib).

    sys.path.append(os.path.join(REPO, 'tools', 'check'))
    from lab_data import lab

    @lab(os.path.isdir(SEALED_ROOTS))       # on a TestCase class or on one test method
    def test_x(self): ...

Some tests read data that exists only on the development hosts and is not published with ODYS: the lab store, sealed
evidence and release directories, private documents, source revisions and branches that a public clone does not hold,
and the parity evidence recorded on the scoring host. `lab(present)` marks such a test. `present` is the condition the
test needs (the data is there); where it is false the test is skipped with exactly REASON, where it is true the test
runs as it always did. Put `lab` above any other skip decorator of the same test, so that its reason is the one
reported when the data is absent.

The skip is an ordinary unittest skip, so a plain run of the file and `python3 -m unittest` report it. The decorator
also sets the attribute ATTR on the test (a class passes it on to its subclasses); the root conftest.py turns that into
the pytest marker `lab`, and pytest.ini deselects that marker by default (`-m "not lab"`). So a plain `pytest` leaves
these tests out, `pytest -m lab` runs only them, and `pytest -m "lab or not lab"` runs everything.
"""
import unittest

REASON = 'needs the private lab store; not published'
ATTR = 'odys_lab'


def lab(present):
    """Mark a test (or a TestCase class) as needing unpublished data, and skip it with REASON unless `present`."""
    def mark(test):
        test = unittest.skipUnless(present, REASON)(test)
        setattr(test, ATTR, True)
        return test
    return mark


def is_lab(obj):
    """True when `obj` (a test function, a bound test method or a TestCase class) carries the mark."""
    return bool(getattr(obj, ATTR, False))
