"""ODYS lab guide: one guided, read-only walk from "is this host a lab?" to "what exactly would the operator consent to?"

It reads the status sheet (odys_status.collect: the pre-launch guard's own answer, every authority record, the host gate,
the locks and the STOP latch) and turns it into ordered steps. For every authority that is missing or expired it names
the human-only script under ops/factory/v2/operator/ that grants it, and the bounds that script will ask the operator to
type (name, a UTC expiry within the script's limit, an explicit decision). Those scripts are the consent: they are
human-only by rule, ask for each bound interactively, refuse an unbounded or overlapping expiry, and write the record
write-once. They belong to the operator's separate lab authorization procedure, not to the public v0.1 workflow; a
checkout without ops/factory/v2/operator/ is told so instead of being given a script name.

This guide never writes, never takes a lock, never runs a script, never authorizes and never launches. `odys` has no
command that does any of these. A live run is started only by its operator (apps/odys-demo/live_campaign.py), and only
after every step below reads OK; the pre-launch guard still checks everything again before each launch.

    python3 -I -B apps/odys-demo/odys_lab.py [--store DIR] [--margin-s 5400] [--json]
Exit 0 when nothing is missing (the launch path is OPEN); 3 when the operator's consent or action is needed; 2 when the
sheet could not be read.
"""
import argparse
import glob
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
OPERATOR = os.path.join(REPO, 'ops', 'factory', 'v2', 'operator')
sys.path.insert(0, HERE)
import odys_status  # noqa: E402

OK, ACTION, INFO = 'OK', 'OPERATOR', 'INFO'


def latest_script(pattern):
    """The highest-numbered human-only script whose name matches pattern (a regex on the file name), or None."""
    best = None
    for p in sorted(glob.glob(os.path.join(OPERATOR, '*.sh'))):
        n = os.path.basename(p)
        if re.search(pattern, n):
            best = n
    return best


PINS = os.path.join(HERE, 'release_pins.conf')


def live_lane_pinned(pins=PINS):
    """True when the pinned release declares the executor live lane (a `LIVE_LANE=on` pin, written by the release
    ceremony of a release built with odys-live-v1); False when the pins file declares none; None when it is unreadable.
    A file read only: the guide starts no process."""
    try:
        with open(pins) as f:
            text = f.read()
    except OSError:
        return None
    return bool(re.search(r'(^|\s)LIVE_LANE=on(\s|$)', '\n'.join(l for l in text.splitlines() if not l.lstrip().startswith('#'))))


NO_SCRIPTS = ('the operator\'s separate lab authorization procedure, which is not part of the public v0.1 workflow: its '
              'human-only scripts (ops/factory/v2/operator/) are not in this checkout')


def human_only(script, bounds, prefix='HUMAN-ONLY'):
    """What to do for one missing authority: its script and bounds, or, without the operator scripts, where it is granted."""
    if script:
        return '%s: ops/factory/v2/operator/%s (%s)' % (prefix, script, bounds)
    if not os.path.isdir(OPERATOR):
        return '%s: %s' % (prefix, NO_SCRIPTS)
    return None


def steps(s):
    out = []

    def add(name, state, detail, do=None):
        out.append({'step': name, 'state': state, 'detail': detail, 'do': do})

    # 1. resources: the Factory's own host gate (one sample), locks, holds, STOP
    h = s.get('host') or {}
    add('host resources', OK if h.get('meets_host_gate_now') else ACTION,
        'meets the host gate now (one sample; the Factory waits for several settled samples before a launch)' if h.get('meets_host_gate_now')
        else 'below the host gate: ' + '; '.join(h.get('reasons') or ['no reading']),
        None if h.get('meets_host_gate_now') else 'free memory or disk until the host gate is met (`odys status` shows the floors)')
    blocked = [x for x, v in (('STOP latch set', s.get('stop_latch')), ('hold file present', s.get('hold_files')),
                              ('writer lock held', s.get('writer_lock') not in (None, 'FREE')),
                              ('heavy work running', s.get('heavy_processes'))) if v]
    add('latches and locks', OK if not blocked else ACTION, 'STOP clear, no hold, writer lock free, no heavy work' if not blocked else ', '.join(blocked),
        None if not blocked else 'clear them deliberately: the STOP latch and hold files are the operator\'s safety stops')

    # 2. what would launch: the separate launch control plane
    c = s.get('launch_control_plane') or {}
    add('launch source', OK if c.get('present') and c.get('clean') else ACTION,
        'the live launch runs %s at %s (%s); this checkout %s a launch source' % (
            c.get('path'), (c.get('git_head') or '?')[:12], 'clean' if c.get('clean') else 'NOT clean', 'is' if c.get('is_this_checkout') else 'is not'),
        None if c.get('present') and c.get('clean') else 'freeze and re-pin a launch source (operator; the launch scripts pin it by hash)')
    rel = s.get('release') or {}
    add('installed release', OK if rel.get('matches_pin') else ACTION, '%s, revision %s' % (rel.get('release_id'), (rel.get('revision') or '?')[:12]),
        None if rel.get('matches_pin') else 'install the pinned release (operator)')

    # odys-live-v1: does the pinned release's executor have the live observation lane (the real Brain during an
    # episode)? Read from release_pins.conf. INFO, never blocking: without it a run is observed after the seal only.
    lane = live_lane_pinned()
    add('live Brain lane', OK if lane else INFO,
        'the pinned release declares the executor live lane (LIVE_LANE=on): live_campaign.py --live-observe' if lane else
        'the pinned release %s declares no executor live lane: the Brain decides after the seal only' % ((rel.get('revision') or '?')[:12])
        if lane is False else 'the release pins file is unreadable: the live lane cannot be checked',
        None if lane else 'a new arena release from this source (human release GO, independent rebuild, install, release '
        'authorization); then `live_campaign.py --live-observe DIR`')

    # 3. authority: release authorization, lab scope, catalog authorization (each a human-only, bounded, write-once record)
    rev8 = (rel.get('revision') or '')[:8]
    ra = s.get('release_authorization') or {}
    fc = ra.get('factory_cli') or {}
    script = latest_script(r'-(renew|authorize)-release-%s' % re.escape(rev8)) if rev8 else None
    add('release authorization', OK if ra.get('left') else ACTION,
        'in force for %s' % ra.get('left') if ra.get('left') else '%s: %s' % (fc.get('record') or 'none', '; '.join(fc.get('problems') or ['missing'])),
        None if ra.get('left') else (human_only(script, 'you type: your name, an expiry within its limit, the acknowledgement; '
                                                'it binds the installed release only') or
                                     'HUMAN-ONLY: no authorization script exists for this release; one must be written and reviewed'))
    ls = s.get('lab_scope') or {}
    sc_script = latest_script(r'-adopt-lab-scope-\d+\.sh$')
    current = re.search(r'LAB-SCOPE-(\d+)', ls.get('record') or '')
    scripted = re.search(r'lab-scope-(\d+)', sc_script or '')
    renew_needs_new = bool(current and scripted and int(scripted.group(1)) <= int(current.group(1)))
    add('lab scope', OK if ls.get('left') else ACTION,
        'in force for %s (%s)' % (ls.get('left'), ls.get('record')) if ls.get('left') else '%s: %s' % (ls.get('record') or 'none', '; '.join(ls.get('problems') or ['missing'])),
        None if ls.get('left') else (
            'HUMAN-ONLY, after the release authorization: a new lab scope. Each adoption script is pinned to one reviewed '
            'proposal (%s adopts LAB-SCOPE-%s, already adopted): the integrator prepares the next proposal and its script '
            'with operator/tools/make_lab_scope_<N>_proposal.py; you review and run it (your name, an expiry at most 24 h '
            'and before the release authorization ends, an explicit decision)' % (sc_script, scripted.group(1)) if renew_needs_new else
            human_only(sc_script, 'your name, an expiry at most 24 h, an explicit decision') or
            'HUMAN-ONLY: no lab scope adoption script exists; one must be written and reviewed'))
    cat = s.get('catalog') or {}
    cat_script = latest_script(r'-adopt-catalog-authorization\.sh$')
    scen = cat.get('scenarios') or {}
    add('catalog authorization', OK if cat.get('state') == 'IN_FORCE' else ACTION,
        '%s %s; %d scenarios' % (cat.get('record') or 'none', cat.get('state'), len(scen)) +
        ('' if cat.get('state') == 'IN_FORCE' else ': ' + '; '.join((cat.get('problems') or [])[:2])),
        None if cat.get('state') == 'IN_FORCE' else
        human_only(cat_script, 'a launch budget per scenario and a valid_until before the release authorization and the lab scope '
                   'end', 'HUMAN-ONLY, after the lab scope') or
        'HUMAN-ONLY, after the lab scope: no catalog authorization script exists; one must be written and reviewed')

    # 4. the pre-launch guard's own answer
    wr = (s.get('pre_launch_guard') or {}).get('would_refuse') or []
    add('pre-launch guard', OK if s.get('launch_path') == 'OPEN' else ACTION,
        'launch path %s%s' % (s.get('launch_path'), '' if not wr else ': ' + '; '.join(wr[:3])), None)
    return out


CONSENT = """What a live run asks you to consent to (and what stays fixed whatever you consent to):
  - one release (its revision and images), one lab scope (cluster, context, actions) and one catalog budget per scenario,
    each with an expiry you type, bounded by the scripts (at most 24 h for a scope, never past the release authorization);
  - the guard's margin before those expiries (%d s): no launch starts closer to an expiry than that;
  - one world at a time under the writer lock; the guard, STOP and verified cleanup on every episode;
  - the Brain in OBSERVE: it records decisions; nothing executes them. Application remediation stays blocked by rule;
  - every result is sealed, evaluated after the seal, and qualified only through Q1/Q2 (NOT QUALIFIED unless registered
    prospectively under an adopted protocol).
When every step reads OK, the operator (never `odys`, never an agent) runs:
  ./odys plan <SCENARIO>                                   # a verified plan, or the refusal and its reason
  python3 -I -B apps/odys-demo/live_campaign.py --mode pilot --freeze-worktree <launch source> -- <SCENARIO>"""


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--store', default=os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
    ap.add_argument('--margin-s', type=int, default=5400)
    ap.add_argument('--json', action='store_true')
    a = ap.parse_args(argv)
    store = os.path.expanduser(a.store)
    if not os.path.isdir(store):
        msg = 'no Factory store at %s: this host is not a lab. DEMO and REPLAY need none (`odys demo`).' % store
        print(json.dumps({'schema': 'odys.lab-guide.v1', 'lab': False, 'detail': msg}) if a.json else msg)
        return 3
    try:
        s = odys_status.collect(store, a.margin_s)
    except Exception as e:  # noqa: BLE001 - the guide reports, it never raises past the operator
        print('odys lab: the status sheet could not be read: %s: %s' % (type(e).__name__, e), file=sys.stderr)
        return 2
    st = steps(s)
    todo = [x for x in st if x['state'] == ACTION]
    if a.json:
        print(json.dumps({'schema': 'odys.lab-guide.v1', 'lab': True, 'at': s.get('at'), 'steps': st, 'ready': not todo}, indent=1, sort_keys=True))
    else:
        print('ODYS lab guide (read-only; it writes, authorizes and launches nothing) at %s, store %s' % (s.get('at'), store))
        for i, x in enumerate(st, 1):
            print('%2d. %-22s %-9s %s' % (i, x['step'], x['state'], x['detail']))
            if x['do']:
                print('    -> %s' % x['do'])
        print()
        print(CONSENT % a.margin_s)
    return 0 if not todo else 3


if __name__ == '__main__':
    sys.exit(main())
