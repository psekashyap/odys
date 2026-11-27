"""Where no ODYS tool writes on a caller's word (stdlib).

Every output option of every tool behind `odys` names a place chosen by the caller. Five kinds of tree are never such
a place:

  a Factory store        the store in use, the default store (~/factory-store) and any directory that holds a WRITER.lock or
                         a STORE.json: sealed evidence, releases and human approvals live there
  a Git checkout         this repository, and any other directory that holds a .git (the checkout a live launch runs, a
                         freeze worktree): a file added there changes what that checkout is. The home directory itself
                         is exempt, for hosts whose home is under version control
  recorded outputs       where a launch driver keeps its ledgers and the post-seal outputs of its campaigns:
                         ~/odys-work/live-shadow, and any directory that holds a *-LEDGER.jsonl, with everything below
                         it. The hash-chained ledger of a governance state has such a name too, so an existing
                         governance state is protected in the same way
  a post-seal directory  any directory that holds run/SUMMARY.brain.json: the outputs of one campaign, recorded or
                         replayed, wherever they were copied to
  sealed evidence        any directory that holds a SHA256SUMS (a sealed stage, a sealed bundle or export) or an
                         ODYS-EVIDENCE-ROOT.json (an isolated copy of an episode's evidence): a file added there is a file
                         its seal does not list

The path is judged AS THE TOOL WILL OPEN IT: relative to the working directory, with every symlink on the way followed
and missing components kept. So a link cannot move an output into a protected tree, and a tree is recognised by what it
holds, wherever it is. Nothing is expanded: a path that begins with '~' is refused, because a tilde the shell did not
expand would become a directory of that name in the working directory, and so is a path that holds a control character
(a trailing line break is lost when a path is read back from a command). A caller that expands a path itself asks about
the expanded path. A directory on the way that cannot be listed is a refusal: what cannot be inspected is not written
into. --print gives the resolved absolute path of each accepted path, so that a caller can hand the tool exactly the
path that was judged.

This is a guard against a mistaken or careless destination. It is not a sandbox: it does not watch what a tool does
after the check, and a tree that carries none of these marks is not recognised. A stray mark in a shared directory
(a *-LEDGER.jsonl left in the temporary directory) refuses everything below that directory until it is removed.

A lock file is judged by more than its name (--lock): a lock is its file, so a path that is another name of a store's
writer lock (a hard link), or any file with more than one name, is refused as well.

  python3 -I -B apps/odys-demo/protected_paths.py [--store DIR] [--new | --lock] [--print] [--what TEXT] PATH [PATH ...]
Exit 0: every path may be written. Exit 64: one may not; the reason is printed. --new also refuses a path that exists.
"""
import argparse
import os
import stat
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
DEFAULT_STORE = '~/factory-store'
RECORDED = '~/odys-work/live-shadow'            # live_campaign.py gives this root to post_episode.sh
STORE_MARKS = ('WRITER.lock', 'STORE.json')
SEALED_MARKS = ('SHA256SUMS', 'ODYS-EVIDENCE-ROOT.json')
LEDGER_SUFFIX = '-LEDGER.jsonl'
POST_SEAL_MARK = os.path.join('run', 'SUMMARY.brain.json')


def resolve(path):
    """The path as a tool that opens it would reach it. Nothing is expanded."""
    return os.path.realpath(path)


def within(path, base):
    """True when path is base or lies below it, with every symlink of both resolved."""
    p, b = resolve(path), resolve(base)        # both as given: a caller that writes '~' expands it first
    return p == b or p.startswith(b.rstrip(os.sep) + os.sep)


def problem(path, store=None, new=False, repo=None):
    """Why `path` may not be written on a caller's word (None = it may). store: the Factory store in use."""
    if not isinstance(path, str) or not path:
        return 'no path was given'
    if path.startswith('~'):
        return ("%s begins with '~', which is not expanded here: it would become a directory of that name in the working directory. "
                "Write the path out" % path)
    if any(ord(c) < 32 or ord(c) == 127 for c in path):      # a caller that reads the judged path back from --print would lose a trailing newline
        return '%r holds a control character (a line break or a tab, for example): such a path is not handed on unchanged' % path
    real, home = resolve(path), resolve(os.path.expanduser('~'))
    for name, base in (('this repository', repo or REPO),
                       ('the Factory store', os.path.expanduser(store or os.environ.get('ODYS_FACTORY_STORE') or DEFAULT_STORE)),
                       ('the default Factory store', os.path.expanduser(DEFAULT_STORE)),
                       ('the recorded post-seal outputs', os.path.expanduser(RECORDED))):
        if within(real, base):
            return '%s resolves to %s, inside %s (%s)' % (path, real, name, resolve(base))
    d = real
    while True:
        if os.path.isdir(d):
            try:
                names = os.listdir(d)
            except OSError as e:
                return '%s: %s on its way cannot be inspected (%s), so nothing is written below it' % (path, d, e.strerror)
            marks = [m for m in STORE_MARKS if m in names]
            if marks:
                return '%s resolves to %s, inside a Factory store (%s holds %s)' % (path, real, d, marks[0])
            ledgers = sorted(n for n in names if n.endswith(LEDGER_SUFFIX))
            if ledgers:
                return '%s resolves to %s, inside recorded outputs or an existing governance state (%s holds %s)' % (path, real, d, ledgers[0])
            if 'run' in names and os.path.isfile(os.path.join(d, POST_SEAL_MARK)):
                return '%s resolves to %s, inside a post-seal directory (%s holds %s)' % (path, real, d, POST_SEAL_MARK)
            marks = [m for m in SEALED_MARKS if m in names]
            if marks:
                return '%s resolves to %s, inside sealed evidence (%s holds %s)' % (path, real, d, marks[0])
            if '.git' in names and d != home:
                return '%s resolves to %s, inside a Git checkout (%s)' % (path, real, d)
        parent = os.path.dirname(d)
        if parent == d:
            break
        d = parent
    if new and os.path.lexists(path):
        return '%s exists: a new path is required' % path
    return None


def lock_problem(path, store=None, repo=None):
    """Why `path` may not be taken as a lock file (None = it may). Beyond problem(): a lock is the file, not its name. A file
    that is a store's writer lock under another name, or that has more than one name at all, is refused; so is anything
    that is not a regular file."""
    why = problem(path, store, repo=repo)
    if why:
        return why
    try:
        st = os.stat(path)
    except OSError:
        return None                           # no such file: nothing takes a lock that is not there
    if not stat.S_ISREG(st.st_mode):
        return '%s is not a regular file' % path
    for base in (store or os.environ.get('ODYS_FACTORY_STORE') or DEFAULT_STORE, DEFAULT_STORE):
        try:
            other = os.stat(os.path.join(os.path.expanduser(base), 'WRITER.lock'))
        except OSError:
            continue
        if (other.st_dev, other.st_ino) == (st.st_dev, st.st_ino):
            return '%s is the writer lock of the Factory store %s under another name' % (path, resolve(os.path.expanduser(base)))
    if st.st_nlink > 1:
        return '%s has %d names (hard links): a lock is its file, and another name of it may be a lock that must not be held' % (path, st.st_nlink)
    return None


def first_problem(outputs, store=None, new=True):
    """The first refusal among the outputs a tool was asked to write, as 'OPTION: reason' (None = all may be written).
    outputs = [(option name, path or None)]. Asked before anything is computed, so a refusal costs nothing and leaves nothing."""
    for name, path in outputs:
        if path:
            why = problem(path, store, new)
            if why:
                return '%s: %s' % (name, why)
    return None


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--store')
    ap.add_argument('--new', action='store_true')
    ap.add_argument('--lock', action='store_true', help='the paths are lock files: see lock_problem')
    ap.add_argument('--print', action='store_true', dest='show', help='print the resolved absolute path of each accepted path')
    ap.add_argument('--what', default='the output')
    ap.add_argument('paths', nargs='+')
    a = ap.parse_args(argv)
    for p in a.paths:
        why = lock_problem(p, a.store) if a.lock else problem(p, a.store, a.new)
        if why:
            print('odys: %s: %s. Give a place outside every Factory store, Git checkout, recorded output and post-seal directory.' % (a.what, why),
                  file=sys.stderr)
            return 64
    if a.show:
        for p in a.paths:
            print(resolve(p))
    return 0


if __name__ == '__main__':
    sys.exit(main())
