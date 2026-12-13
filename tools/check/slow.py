"""The `slow` marker of the Python tests (stdlib).

    from slow import slow          # tools/check on sys.path

    @slow('starts the real launcher twice and waits on its lock')
    def test_...(self):

A test marked `slow` takes several seconds for a reason that cannot be removed (it waits on a real lock, generates
hundreds of worlds, runs a real subprocess chain). It always runs, in `odys check` and in a plain run of its file. Only a
developer's quick local loop skips it, by setting ODYS_SKIP_SLOW=1:

    ODYS_SKIP_SLOW=1 python3 -I -B tools/check/test_odys_cli.py

`odys check` (tools/check/fast_check.py) removes ODYS_SKIP_SLOW from the environment of every item, so a check run never
skips a slow test, and its exact skip counts hold. The Go tests use `go test -short` for the same purpose
(`if testing.Short() { t.Skip("slow: ...") }`).
"""
import os
import unittest

ENV = 'ODYS_SKIP_SLOW'


def slow(reason):
    """Mark a test (or a TestCase class) slow: skipped only when ODYS_SKIP_SLOW=1."""
    if not isinstance(reason, str) or not reason.strip():
        raise TypeError('slow() needs the reason the test is slow')
    return unittest.skipIf(os.environ.get(ENV) == '1', 'slow (%s=1): %s' % (ENV, reason))
