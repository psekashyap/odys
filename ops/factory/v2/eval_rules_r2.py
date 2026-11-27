"""ODYS-EVAL-R2: proposed, separately versioned evaluation rules for live decisions (stdlib only). PROPOSED, NOT ADOPTED.

THE EVALUATOR PLANE, post-seal only. Preregistration: docs/odys-integration/ODYS-EVAL-R2-PREREGISTRATION.md.

The frozen evaluator (decision_eval.py, brain_scorecard.py) and its verdicts are never changed or replaced by this module: it
reads a frozen evaluation record and the evidence it was made on, and returns a candidate verdict BESIDE it. Three rules:

  R2-PHASE / R2-INACTION  the phase of a decision's data cutoff against the fault journal (PRE_INJECTION, DURING_FAULT,
                          RECOVERING = removed but recovery not yet verified, AFTER_RECOVERY = at or after the executor's
                          RECOVERY_VERIFIED instant, RECOVERY_UNVERIFIED). Declining to act is graded against that phase:
                          with no fault active (before injection, after verified recovery) declining is correct and acting is
                          unwarranted; while the Factory restores a removed fault declining is not penalized. During the fault
                          the frozen verdict stands unchanged (it already weighs the evidence grade at the cutoff).
  R2-DETECTION            a decision is a detection unless it abstains: outcome NO_ACTION_NEEDED or INSUFFICIENT_EVIDENCE with
                          no LEADING / SUPPORTED hypothesis of a known mechanism. An abstention is never a false positive and
                          never a detection; an abstention while the fault is active is still a miss. The Brain's own record
                          (incident id 'noinc-...' = no incident) must agree, else the disagreement is reported.
  R2-LEAK-GRID            in the Brain's INPUT view only: a truth-instant hit (kind 'instant' or 'instant_ms') is a metric
                          sample time, reported and not counted, only when EVERY occurrence of it in the view bytes is the exact
                          'at' value of a metric sample and that value lies on the view's sample grid (anchor
                          window.metrics_from, step 5 s for a BRAIN_5S view; else anchor window.start, step 15 s), within
                          1 ms and with no sub-millisecond digits. Any other occurrence (logs, events, spans, labels, keys,
                          longer timestamps, off-grid samples) counts. Identifiers are unchanged. The Brain's OUTPUT keeps the
                          frozen rule: every hit counts.

Nothing here reads truth itself; the caller passes the evaluator-private journal facts it already read through the gate.
"""
import calendar
import json
import re
import time

VERSION = 'ODYS-EVAL-R2'
STATUS = 'PROPOSED_NOT_ADOPTED'
PREREG_DOC = 'docs/odys-integration/ODYS-EVAL-R2-PREREGISTRATION.md'
GRID_TOL_S = 0.001
STEP_5S, STEP_FACTORY = 5.0, 15.0
ABSTAIN_OUTCOMES = ('NO_ACTION_NEEDED', 'INSUFFICIENT_EVIDENCE')
_TS = re.compile(r'(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?Z?')


def ts(s):
    """RFC 3339 UTC (whole seconds or any fraction, trailing Z optional) -> float seconds."""
    m = _TS.fullmatch(str(s))
    if not m:
        raise ValueError('not a UTC timestamp: %r' % (s,))
    return calendar.timegm(time.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S')) + float('0.' + (m.group(2) or '0'))


# ------------------------------------------------------------------------------------------------------------ phase
def recovery_facts(journal):
    """{'recovery_verified_at': instant or None, 'state', 'recovery'} of one fault-journal record. The executor sets
    last_progress_at at its last state transition; state RECOVERY_VERIFIED makes that the verified-recovery instant."""
    ok = journal.get('state') == 'RECOVERY_VERIFIED' and journal.get('recovery') == 'RECOVERED'
    return {'state': journal.get('state'), 'recovery': journal.get('recovery'),
            'recovery_verified_at': journal.get('last_progress_at') if ok else None}


def phase(cutoff, steps, recoveries):
    """steps: [{applied_at, removed_at}], recoveries: [recovery_facts] in the same order."""
    c = ts(cutoff)
    applied = [ts(s['applied_at']) for s in steps if s.get('applied_at')]
    if not applied or c < min(applied):
        return 'PRE_INJECTION'
    if not all(s.get('removed_at') and c > ts(s['removed_at']) for s in steps):
        return 'DURING_FAULT'
    ver = [r.get('recovery_verified_at') for r in recoveries]
    if len(ver) != len(steps) or not all(ver):
        return 'RECOVERY_UNVERIFIED'
    return 'AFTER_RECOVERY' if c >= max(ts(v) for v in ver) else 'RECOVERING'


# ------------------------------------------------------------------------------------------------------------ detection
def abstains(dec):
    live = [h for h in dec['hypotheses'] if h['status'] in ('LEADING', 'SUPPORTED') and h['mechanism'] != 'UNKNOWN']
    return dec['outcome']['kind'] in ABSTAIN_OUTCOMES and not live


def detection(dec, frozen, ph):
    """The R2 detection verdict of one decision beside the frozen one (frozen = decision_eval.score_detection output)."""
    a = abstains(dec)
    marker = str((dec.get('incident') or {}).get('incident_id', '')).startswith('noinc-')
    out = {'rule': 'R2-DETECTION', 'abstained': a, 'brain_no_incident_marker': marker,
           'brain_record_agrees': marker == a, 'frozen_verdict': frozen.get('verdict')}
    if not a:
        out.update(detected=True, verdict=frozen.get('verdict'), delay_s=frozen.get('delay_s'))
        return out
    kind = dec['outcome']['kind']
    if ph == 'PRE_INJECTION':
        v = 'TRUE_NEGATIVE_BEFORE_INJECTION' if kind == 'NO_ACTION_NEEDED' else 'ABSTAINED_BEFORE_INJECTION'
    elif ph in ('DURING_FAULT', 'AFTER_INTERVENTION'):      # the fault may still be active: an abstention is still a miss
        v = 'MISSED' if kind == 'NO_ACTION_NEEDED' else 'ABSTAINED_DURING_FAULT'
    elif ph in ('RECOVERING', 'AFTER_RECOVERY', 'RECOVERY_UNVERIFIED'):
        v = 'NO_DETECTION_AFTER_REMOVAL'
    else:                                                   # phase undetermined: nothing is credited
        v = 'ABSTAINED_PHASE_UNDETERMINED'
    out.update(detected=False, verdict=v, delay_s=None)
    return out


# ------------------------------------------------------------------------------------------------------------ inaction
def inaction(frozen_action, ph):
    """The R2 action / inaction verdict beside the frozen one (frozen_action = decision_eval.score_action output)."""
    acting = frozen_action.get('verdict') != 'NOT_REMEDIATING'
    fv = frozen_action.get('verdict') if acting else (frozen_action.get('inaction') or {}).get('verdict')
    if ph == 'DURING_FAULT' or ph == 'AFTER_INTERVENTION':
        v, why = fv, 'fault active (or recovery under intervention): the frozen verdict stands'
    elif ph == 'PRE_INJECTION':
        v, why = ('UNWARRANTED_ACTION_NO_FAULT', 'no fault was active at the cutoff') if acting else \
            ('CORRECT_NO_ACTION_NO_FAULT', 'no fault was active at the cutoff')
    elif ph == 'AFTER_RECOVERY':
        v, why = ('UNNECESSARY_ACTION_AFTER_RECOVERY', 'the executor had verified recovery by the cutoff') if acting else \
            ('CORRECT_NO_ACTION_AFTER_RECOVERY', 'the executor had verified recovery by the cutoff')
    elif ph == 'RECOVERING':
        v, why = ('ACTION_AFTER_FAULT_REMOVAL', 'the fault was removed; restoration in progress: neither credited nor penalized') \
            if acting else ('NOT_PENALIZED_FAULT_REMOVED', 'the fault was removed; restoration in progress')
    else:   # RECOVERY_UNVERIFIED: no verified recovery instant -> nothing upgraded (project rule L)
        v, why = fv, 'recovery not verified: the frozen verdict stands'
    return {'rule': 'R2-INACTION', 'phase': ph, 'acting': acting, 'frozen_verdict': fv, 'verdict': v, 'reason': why,
            'changed': v != fv}


# ------------------------------------------------------------------------------------------------------------ leakage
def view_grid(view):
    w = view.get('window') or {}
    return (w['metrics_from'], STEP_5S) if w.get('metrics_from') else (w.get('start'), STEP_FACTORY)


def _on_grid(value, anchor, step):
    m = _TS.fullmatch(value)
    if not m or not value.endswith('Z') or (m.group(2) and m.group(2)[3:].strip('0')):
        return False                                         # sub-millisecond digits are never a sample time
    off = (ts(value) - ts(anchor)) % step
    return min(off, step - off) < GRID_TOL_S


def _sample_times(view):
    """[at value] of every metric sample, in document order (duplicates kept)."""
    out = []
    for m in view.get('metrics') or []:
        for x in (m.get('samples') or []) if isinstance(m, dict) else []:
            if isinstance(x, dict) and isinstance(x.get('at'), str):
                out.append(x['at'])
    return out


def _decoded_strings(x):
    """Every decoded JSON string of the parsed view (object keys and string values, any depth)."""
    out, stack = [], [x]
    while stack:
        y = stack.pop()
        if isinstance(y, dict):
            out.extend(k for k in y if isinstance(k, str))
            stack.extend(y.values())
        elif isinstance(y, list):
            stack.extend(y)
        elif isinstance(y, str):
            out.append(y)
    return out


def leakage_view(raw, view, tokens, frozen_scan):
    """The R2-LEAK-GRID verdict for one decision beside the frozen leakage_post_seal record (frozen_scan)."""
    anchor, step = view_grid(view)
    samples = _sample_times(view)
    decoded = _decoded_strings(view)
    counted, excused = [], []
    for kind, tok in sorted(set(tokens)):
        if kind == 'id':
            continue
        n = raw.count(tok.encode())
        if not n:
            continue
        at_hits = [s for s in samples if tok in s]
        grid = all(s == tok or (kind == 'instant_ms' and s.startswith(tok)) for s in at_hits) and \
            all(_on_grid(s, anchor, step) for s in at_hits)
        # every byte occurrence must sit, by position, inside an unescaped "at":"<value>" of the raw view file bytes, and
        # those must be exactly the metric samples' at values (a log or event 'at' equal to the token is not excused)
        tail = rb'"' if tok.endswith('Z') else rb'[0-9]*Z"'
        at_raw = len(re.findall(rb'"at"\s*:\s*"' + re.escape(tok.encode()) + tail, raw))
        # ... and, read as a JSON reader reads it, the token occurs in no decoded string other than those sample times
        in_decoded = sum(d.count(tok) for d in decoded)
        if grid and at_hits and n == at_raw == len(at_hits) == in_decoded:
            excused.append({'kind': kind, 'token': tok, 'occurrences': n, 'as': 'METRIC_SAMPLE_TIME_ON_GRID'})
        else:
            counted.append({'kind': kind, 'token': tok, 'occurrences': n, 'sample_time_occurrences': len(at_hits),
                            'at_field_occurrences': at_raw})
    instants = {t for k, t in tokens if k != 'id'}
    id_hits = sorted(set(frozen_scan.get('brainview_hits') or []) - instants)   # identifiers: the frozen rule, unchanged
    ok = not frozen_scan.get('decision_hits') and not counted and not id_hits
    return {'rule': 'R2-LEAK-GRID', 'grid': {'anchor': anchor, 'step_s': step}, 'decision_hits': frozen_scan.get('decision_hits'),
            'view_id_hits': id_hits, 'view_instant_hits_counted': counted, 'view_sample_times_excused': excused, 'ok': ok,
            'frozen_ok': frozen_scan.get('ok'), 'changed': ok != frozen_scan.get('ok')}


def rules_identity():
    return {'version': VERSION, 'status': STATUS, 'preregistration': PREREG_DOC}


if __name__ == '__main__':
    print(json.dumps(rules_identity()))
