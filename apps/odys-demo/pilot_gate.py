"""Pilot gate for the bounded follow-on live campaign (stdlib; read only).

A follow-on scenario (live_scenario.sh FOLLOW_ON_SCENARIOS, live_campaign.py --mode follow-on) may launch only after the
ONE supervised PILOT (F03, the canary of the 3f5b8d5f catalog campaign) succeeded under exactly the pins in force now.
This module decides that from the pilot's own ledger, written by `live_campaign.py --mode pilot` at the pins-bound path
default_ledger(REV) = ~/odys-work/live-shadow/PILOT-<PILOT>-<REV[:12]>-LEDGER.jsonl (a pilot under earlier pins, e.g. the
f38adc38 PILOT-F05-LEDGER.jsonl, is never read, rewritten or reused), and re-reads the sealed Factory record the ledger
points at. It never writes anything and never runs a command.

PASS requires all of:
  1. the ledger is a regular file (not a symlink) of JSON lines, with exactly one CAMPAIGN_START whose scenarios are
     exactly [PILOT] and mode 'pilot', exactly one SCENARIO record (PILOT), and a CAMPAIGN_END (no CAMPAIGN_STOP);
  2. the SCENARIO record: outcome EXECUTED, rc 0, global_stop [], and pins REV / IMG / BRAIN5S equal to the pins given
     (the ones the wrapper validated from release_pins.conf);
  3. every attempt: result PASS, episode_result VALID_EPISODE, manifestation OBSERVED, recovery RECOVERED, cleanup CLEAN;
     at least one attempt; every guard breaching-tick count is 0;
  4. an ODYS_POST_SEAL record for PILOT with rc 0 (the ODYS post-seal chain ran on the pilot episode);
  5. re-assessing the sealed run directory now (live_campaign.assess) gives no global stop reason and the same attempts.

Anything else is REFUSED with every reason listed. Exit 0 on PASS, 4 on REFUSED (live_scenario.sh maps it to its own
refusal), 64 on usage errors.

    python3 -I -B apps/odys-demo/pilot_gate.py --rev <40 hex> --img sha256:<64 hex> --brain5s on|off [--ledger PATH]
"""
import argparse
import fcntl
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
PILOT = 'F03'   # the canary; live_scenario.sh PILOT_SCENARIO and live_campaign.PILOT mirror it (test_live_wrappers checks)
PILOT_LEDGER_RE = r'^PILOT-.+-LEDGER\.jsonl$'   # every pilot ledger name, of any pins (live_campaign never appends to one)
PILOT_LEDGER = os.path.join('~', 'odys-work', 'live-shadow', 'PILOT-%s-%s-LEDGER.jsonl')   # % (PILOT, REV[:12])
ATTEMPT_OK = {'result': 'PASS', 'episode_result': 'VALID_EPISODE', 'manifestation': 'OBSERVED', 'recovery': 'RECOVERED',
              'cleanup': 'CLEAN'}


def default_ledger(rev):
    return os.path.expanduser(PILOT_LEDGER % (PILOT, str(rev)[:12]))


def lock_path(ledger):
    return ledger + '.lock'


def acquire_pilot_lock(ledger):
    """The pilot driver's exclusive lock (an fd held for the whole pilot run), or None when another driver holds it."""
    os.makedirs(os.path.dirname(ledger), exist_ok=True)
    fd = os.open(lock_path(ledger), os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.close(fd)
        return None
    return fd


def _lock_held(path):
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        return False          # nobody holds the exclusive pilot lock: no pilot driver is running
    except OSError:
        return True
    finally:
        os.close(fd)


def pilot_in_progress(rev, ledger=None):
    """True only while `live_campaign.py --mode pilot` is running the pilot under REV: the pins-bound ledger is a regular file
    holding exactly one record, its CAMPAIGN_START (mode pilot, scenarios [PILOT]). Only then does live_scenario.sh launch PILOT
    without the gate; at every other time (no ledger, a recorded pilot, a failed or stopped pilot) PILOT is a follow-on and
    must pass check() (review 1beec237 MINOR-1). The driver must also be alive: it holds lock_path(ledger) exclusively for
    the whole pilot run (RR-MINOR-1), so a ledger left open by a crashed driver is not 'in progress'."""
    ledger = ledger or default_ledger(rev)
    if not os.path.isfile(ledger) or os.path.islink(ledger):
        return False
    try:
        with open(ledger) as fh:
            recs = [json.loads(line) for line in fh if line.strip()]
    except (OSError, ValueError):
        return False
    return (len(recs) == 1 and isinstance(recs[0], dict) and recs[0].get('event') == 'CAMPAIGN_START'
            and recs[0].get('mode') == 'pilot' and recs[0].get('scenarios') == [PILOT]
            and _lock_held(lock_path(ledger)))   # and a live pilot driver holds its lock (review RR-MINOR-1)


def _attempt_problems(eps, where):
    out = []
    if not eps:
        out.append('%s: no attempt recorded' % where)
    for e in eps or []:
        for k, want in ATTEMPT_OK.items():
            if e.get(k) != want:
                out.append('%s: attempt %s %s is %r, not %s' % (where, e.get('episode_id'), k, e.get(k), want))
    return out


def check(rev, img, brain5s, ledger=None, assess=None):
    """(ok, reasons). `assess` defaults to live_campaign.assess (injected by tests)."""
    ledger = ledger or default_ledger(rev)
    reasons = []
    if not os.path.isfile(ledger) or os.path.islink(ledger):
        return False, ['pilot ledger %s is missing or not a regular file (run the pilot first: live_campaign.py --mode pilot)'
                       % ledger]
    recs = []
    with open(ledger) as fh:
        for n, line in enumerate(fh, 1):
            if not line.strip():
                continue
            try:
                recs.append(json.loads(line))
            except ValueError:
                return False, ['pilot ledger line %d is not JSON' % n]
    ev = lambda name: [r for r in recs if isinstance(r, dict) and r.get('event') == name]  # noqa: E731
    starts, scens, ends, stops = ev('CAMPAIGN_START'), ev('SCENARIO'), ev('CAMPAIGN_END'), ev('CAMPAIGN_STOP')
    posts = [r for r in ev('ODYS_POST_SEAL') if r.get('scenario') == PILOT]
    if len(starts) != 1 or starts[0].get('scenarios') != [PILOT] or starts[0].get('mode') != 'pilot':
        reasons.append('the ledger must hold exactly one pilot CAMPAIGN_START with scenarios [%s] (found %d)' % (PILOT, len(starts)))
    if stops:
        reasons.append('the pilot campaign stopped: %s' % [s.get('reason') for s in stops])
    if len(ends) != 1:
        reasons.append('the pilot campaign has no single CAMPAIGN_END (found %d)' % len(ends))
    if len(scens) != 1 or scens[0].get('scenario') != PILOT:
        reasons.append('the ledger must hold exactly one SCENARIO record, %s (found %d)' % (PILOT, len(scens)))
        return False, reasons
    s = scens[0]
    if s.get('outcome') != 'EXECUTED' or s.get('rc') != 0:
        reasons.append('pilot outcome %s rc %s (need EXECUTED, 0)' % (s.get('outcome'), s.get('rc')))
    if s.get('global_stop') != []:
        reasons.append('pilot global stop reasons: %s' % s.get('global_stop'))
    pins = s.get('pins') or {}
    for k, want in (('REV', rev), ('IMG', img), ('BRAIN5S', brain5s)):
        if pins.get(k) != want:
            reasons.append('pilot ran with %s=%r, the pins now say %r' % (k, pins.get(k), want))
    reasons += _attempt_problems(s.get('episodes'), 'pilot')
    ticks = s.get('guard_breaching_ticks')
    if not isinstance(ticks, dict) or not ticks or any(v != 0 for v in ticks.values()):
        reasons.append('pilot guard breaching ticks %r (need every count 0)' % (ticks,))
    if len(posts) != 1 or posts[0].get('rc') != 0:
        reasons.append('the ODYS post-seal chain did not complete on the pilot (%s)' % [p.get('rc') for p in posts])
    run_dir = s.get('run_dir')
    if not run_dir or not os.path.isdir(run_dir):
        reasons.append('pilot run directory %r is not present' % run_dir)
    else:
        if assess is None:
            sys.path.insert(0, HERE)
            from live_campaign import assess  # noqa: E402
        try:
            stop, summ = assess(run_dir)
        except (OSError, ValueError, KeyError) as e:
            reasons.append('re-reading the sealed pilot record failed: %s' % e)
        else:
            if stop:
                reasons.append('re-reading the sealed pilot record gives stop reasons: %s' % stop)
            reasons += _attempt_problems(summ.get('episodes'), 'sealed pilot record')
            ids = lambda eps: sorted(str(e.get('episode_id')) for e in eps or [])  # noqa: E731
            if ids(summ.get('episodes')) != ids(s.get('episodes')):
                reasons.append('the sealed pilot record and the ledger name different episodes')
    return not reasons, reasons


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--rev', required=True)
    ap.add_argument('--img', required=True)
    ap.add_argument('--brain5s', required=True, choices=('on', 'off'))
    ap.add_argument('--ledger')
    ap.add_argument('--pilot-in-progress', action='store_true',
                    help='exit 0 only while the pins-bound pilot ledger holds just the pilot CAMPAIGN_START')
    a = ap.parse_args(argv)
    if a.pilot_in_progress:
        if pilot_in_progress(a.rev, a.ledger):
            print('pilot gate: %s pilot in progress under REV=%s (pins-bound pilot ledger open)' % (PILOT, a.rev))
            return 0
        return 4
    ok, reasons = check(a.rev, a.img, a.brain5s, a.ledger)
    if ok:
        print('pilot gate: PASS (%s pilot under REV=%s IMG=%s BRAIN5S=%s)' % (PILOT, a.rev, a.img, a.brain5s))
        return 0
    print('pilot gate: REFUSED')
    for r in reasons:
        print('REFUSED: %s' % r)
    return 4


if __name__ == '__main__':
    sys.exit(main())
