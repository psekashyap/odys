"""The Factory store (odys.factory.v2.operator-store.v1): where every episode record is kept.

Layout (all created 0700; nothing here deletes or rewrites a record):
  <root>/STORE.json      marker (0444): schema, owner, uid, created_at, layout
  <root>/proposals/      generated inputs that are not evidence (capacity reports)
  <root>/reports/        reports written about the store's evidence
  <root>/runs/           execution evidence (launch plans, sealed stages)
  <root>/STOP            STOP latch (exists = stop)
  <root>/WRITER.lock     single Kubernetes writer lock (flock)
  <root>/ACTION.lock     the STOP/action lock (flock, action_lock): the remediation executor holds it from its last STOP and
                         namespace-ownership check through its kubectl call; setting STOP (set_stop) and releasing a world
                         namespace take it too, so neither can fall between that check and that call

A store is accepted only when STORE.json verifies, and the root and its layout directories are real directories (no symlink
component) owned by this uid and not group/other-writable. `odys up` and `odys run` create the store when it is absent
(ensure); the owner recorded in the marker is the OS account, nothing more. The safety policy is the committed, editable
file factory/policy/safety-policy.json (safety_policy.py), not a store record.
"""
import argparse
import contextlib
import fcntl
import json
import os
import stat
import sys
import time

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from factory import common, profile as prof, resources, safety_policy  # noqa: E402
else:
    from . import common, profile as prof, resources, safety_policy

SCHEMA = common.schema('operator-store')
LAYOUT = ('proposals', 'reports', 'runs')


class StoreRefused(RuntimeError):
    pass


def paths(root):
    r = os.path.abspath(root)
    d = {k: os.path.join(r, k) for k in LAYOUT}
    d.update(root=r, marker=os.path.join(r, 'STORE.json'), stop=os.path.join(r, 'STOP'), writer_lock=os.path.join(r, 'WRITER.lock'),
             action_lock=os.path.join(r, 'ACTION.lock'))
    return d


# The executor holds the action lock for a bounded time (one namespace read, the pre record, the identity check and one
# kubectl call, each with its own timeout), so a STOP setter waits at most STOP_LOCK_WAIT_S; an executor that finds the lock
# taken for ACTION_LOCK_WAIT_S refuses.
ACTION_LOCK_WAIT_S, STOP_LOCK_WAIT_S = 30, 180


class ActionLockBusy(TimeoutError):
    pass


@contextlib.contextmanager
def action_lock(root, wait_s=ACTION_LOCK_WAIT_S, sleep=time.sleep, clock=time.monotonic):
    """Hold <root>/ACTION.lock (exclusive flock) for the body; ActionLockBusy when it is not free within wait_s. Process death
    releases it (the descriptor closes), so a crashed holder never leaves it taken."""
    fd = os.open(paths(root)['action_lock'], os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
    try:
        deadline = clock() + wait_s
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if clock() >= deadline:
                    raise ActionLockBusy('the action lock %s is held for more than %ss' % (paths(root)['action_lock'], wait_s))
                sleep(0.05)
        yield
    finally:
        os.close(fd)


def set_stop(root, note, wait_s=STOP_LOCK_WAIT_S):
    """Create the STOP latch of the store at root under the action lock (an existing latch is left as it is), so an executor
    that has passed its last STOP check finishes its one kubectl call before the latch exists, and every later check sees it.
    Returns (path, locked): when the lock is not free within wait_s (a holder past every bound of its own) the latch is still
    created, without the lock: STOP is never withheld."""
    p = paths(root)['stop']

    def create():
        if not os.path.lexists(p):
            with open(p, 'w') as f:
                f.write(note.rstrip('\n') + '\n')
    try:
        with action_lock(root, wait_s):
            create()
        return p, True
    except ActionLockBusy:
        create()
        return p, False


def _private_dir_problems(path, what):
    a = os.path.abspath(path)
    if os.path.realpath(a) != a:
        return ['%s %s has a symlink component' % (what, a)]
    try:
        st = os.lstat(a)
    except OSError as e:
        return ['%s %s: %s' % (what, a, e)]
    why = []
    if not stat.S_ISDIR(st.st_mode):
        why.append('%s %s is not a directory' % (what, a))
    if st.st_uid != os.getuid():
        why.append('%s %s is owned by uid %d, not this operator uid %d' % (what, a, st.st_uid, os.getuid()))
    if st.st_mode & 0o022:
        why.append('%s %s is group/other-writable (%o)' % (what, a, stat.S_IMODE(st.st_mode)))
    return why


def problems(root):
    """Reasons the directory is NOT a valid operator store (empty = valid)."""
    if not root:
        return ['no store given']
    p = paths(root)
    why = _private_dir_problems(p['root'], 'store root')
    if why:
        return why
    try:
        st = os.lstat(p['marker'])
        m = common.read_json(p['marker'])
    except (OSError, ValueError) as e:
        return ['STORE.json unreadable: %s' % e]
    if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o222:
        why.append('STORE.json must be a read-only regular file')
    if not isinstance(m, dict) or m.get('schema') != SCHEMA or not common.verify_stamp(m) or m.get('uid') != os.getuid():
        why.append('STORE.json is not a stamped %s marker of this uid' % SCHEMA)
    for k in LAYOUT:
        why += _private_dir_problems(p[k], k + '/')
    return why


def init(root, operator):
    """Create a fresh store. Refuses an existing non-empty directory (a store is never re-initialised over records)."""
    if not (isinstance(operator, str) and operator.strip()):
        raise StoreRefused('an owner name is required')
    p = paths(root)
    if os.path.lexists(p['root']) and (not os.path.isdir(p['root']) or os.listdir(p['root'])):
        raise StoreRefused('%s exists and is not an empty directory' % p['root'])
    parent = os.path.dirname(p['root'])
    if os.path.realpath(parent) != parent:
        raise StoreRefused('the store parent %s has a symlink component' % parent)
    os.makedirs(p['root'], mode=0o700, exist_ok=True)
    os.chmod(p['root'], 0o700)
    for k in LAYOUT:
        os.mkdir(p[k], 0o700)
    common.write_once(p['marker'], common.stamp({'schema': SCHEMA, 'operator': operator.strip(), 'uid': os.getuid(),
                                                  'created_at': common.utcnow(), 'layout': list(LAYOUT)}))
    why = problems(p['root'])
    if why:
        raise StoreRefused('; '.join(why))
    return p


def _os_user():
    try:
        import getpass
        return getpass.getuser()
    except Exception:   # noqa: BLE001 -- no passwd entry (a container): the uid still identifies the account
        return 'uid-%d' % os.getuid()


def ensure(root):
    """The store at `root`, created when the directory is absent or empty; an existing store must verify (problems)."""
    p = paths(root)
    if not os.path.lexists(p['marker']) and (not os.path.lexists(p['root']) or (os.path.isdir(p['root']) and not os.listdir(p['root']))):
        return init(root, _os_user())
    why = problems(root)
    if why:
        raise StoreRefused('store %s is not valid: %s' % (p['root'], '; '.join(why)))
    return p


def capacity_report(environment, host=None, usage=None, namespace_usage=None):
    """resources.assess of every built-in profile on this environment: feasible profiles first, smallest recommended."""
    rows = []
    for pid, p in sorted(prof.builtin_profiles().items(), key=lambda kv: kv[1]['topology']['services_max']):
        ra = resources.assess(environment, p, host=host, usage=usage, namespace_usage=namespace_usage)
        rows.append({'profile_id': pid, 'profile_sha256': prof.profile_sha256(p), 'verdict': ra['verdict'],
                     'shortfalls': ra['shortfalls'], 'need': ra['need'], 'free': ra['free']})
    feasible = [r['profile_id'] for r in rows if not r['shortfalls']]
    return {'schema': common.schema('capacity-report'), 'environment_sha256': (environment or {}).get('content_sha256'),
            'fingerprint': safety_policy.fingerprint(environment), 'profiles': rows, 'feasible': feasible,
            'recommended': feasible[0] if feasible else None,
            'advice': None if feasible else 'no built-in profile fits the measured capacity; give the cluster (or the Linux VM '
                                             'hosting it) more CPU/memory, or plan a smaller custom profile'}


def main(argv=None):
    ap = argparse.ArgumentParser(prog='odys-factory store')
    sub = ap.add_subparsers(dest='cmd', required=True)
    i = sub.add_parser('init')
    i.add_argument('root')
    i.add_argument('--operator', help='the owner recorded in the marker (default: this OS account)')
    c = sub.add_parser('check')
    c.add_argument('root')
    x = ap.parse_args(argv)
    try:
        if x.cmd == 'init':
            print(json.dumps(init(x.root, x.operator or _os_user()), indent=1))
        elif x.cmd == 'check':
            why = problems(x.root)
            print(json.dumps({'valid': not why, 'problems': why}, indent=1))
            return 0 if not why else 3
    except (StoreRefused, OSError, ValueError, KeyError) as e:
        print(json.dumps({'refused': str(e)}, indent=1))
        return 3
    return 0


if __name__ == '__main__':
    sys.exit(main())
