"""V2 rules for the families held in V1 (F01, F02, F03) and F04's bounded-lock lane. Every rule is refuse-only and runs
directly: no lift, adoption or approval record gates it (Rule 4). The roots below say where the V2 store lives by default and
which V1 roots a rule never writes under."""
import os

H = os.path.expanduser('~')
V2_ROOT = os.path.join(H, 'day9-ops', 'factory-v2')
PROTECTED = (os.path.join(H, 'day9-ops', 'nine-family-v1'), os.path.join(H, 'day9-live-roots'))


def under(path, root):
    """True when path is root or lies below it (both resolved)."""
    path, root = os.path.realpath(path), os.path.realpath(root)
    return path == root or path.startswith(root + os.sep)
