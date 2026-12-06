"""Whether a sealed F02 (V2-F02:E2/v1) or DC-1 v2 (V2-DC-1:F02>F01/v2) run executed behind a verified run-level gate.

gate_evidence(run_dir, episode_id) reads only sealed evidence: the stage SHA256SUMS (re-hashed now), the PLAN.json the sealed
STAGE-SUMMARY.json executed, the gate file the plan staged and the pre_injection_gate record of the sealed episode manifest.
factory_cli family status and the DC-1 v2 recovery evaluator (evaluator/compound_recovery_dc1.py) use it. That the executor
implemented the gate is shown by the manifest's own admitted gate record, not by a table of release revisions. F02 runs
behind rules/f02_screen.py; the bootstrap lane that once produced the screen is gone.
"""
import os

from .. import common, executor_config as ec
from . import f02_mta1 as base

GATE_FILE = ec.GATE_FILE


def _is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def _sealed(state):
    """{relative name: sha256} of the stage SHA256SUMS, or RuleError when any entry does not re-hash now."""
    p = os.path.join(state, 'SHA256SUMS')
    if not os.path.isfile(p):
        raise base.RuleError('%s: no SHA256SUMS (the stage is not sealed)' % state)
    out = {}
    for ln in common.read_text(p).splitlines():
        if not ln.strip():
            continue
        h, name = ln.split(None, 1)
        name = name.strip().lstrip('*')
        f = os.path.join(state, name)
        if not os.path.isfile(f) or common.sha256_file(f) != h:
            raise base.RuleError('%s: %s does not re-hash to its SHA256SUMS entry' % (state, name))
        out[name] = h
    return out


def gate_evidence(run_dir, episode_id, compound=False, gate_sha256=None):
    """(facts, problems): the run executed behind a VERIFIED gate. The sealed STAGE-SUMMARY executed that PLAN.json; the plan
    stages the gate file (and its pin equals gate_sha256 when given); the sealed manifest run/dataset/<episode>.json carries
    pre_injection_gate with the gate schema, that pin, K (0 for E2, >= 1 for E4/v11) and an admitted record below its ceiling,
    screened with the staged gate's own ceiling, A and stress. Read-only; never raises."""
    try:
        state = os.path.join(run_dir, 'state')
        sums = _sealed(state)
        pf = os.path.join(run_dir, 'PLAN.json')
        plan = common.read_json(pf)
        why = []
        rev = (plan.get('release') or {}).get('revision')
        if 'STAGE-SUMMARY.json' not in sums or common.read_json(os.path.join(state, 'STAGE-SUMMARY.json')).get(
                'plan_sha256') != common.sha256_file(pf):
            why.append('the sealed STAGE-SUMMARY.json does not bind this PLAN.json')
        pin = (((plan.get('experiment') or {}).get('files') or {}).get(GATE_FILE) or {}).get('sha256')
        if not pin or (gate_sha256 is not None and pin != gate_sha256):
            why.append('the plan stages no gate pinned %s (got %s)' % (str(gate_sha256)[:12], str(pin)[:12]))
        mrel = 'run/dataset/%s.json' % episode_id
        if mrel not in sums:
            return None, why + ['the stage seal lists no manifest %s' % mrel]
        g = common.read_json(os.path.join(state, mrel)).get('pre_injection_gate') or {}
        r = g.get('record') or {}
        k = g.get('retry_bound', 0)
        if g.get('schema') != ec.GATE_SCHEMA or g.get('sha256') != pin:
            why.append('the manifest gate %s %s is not the staged gate %s' % (g.get('schema'), str(g.get('sha256'))[:12], str(pin)[:12]))
        if (compound and not (_is_int(k) and k >= 1)) or (not compound and k != 0) or r.get('retry_bound', 0) != k:
            why.append('the manifest gate retry bound %r / record %r is not the %s shape' % (k, r.get('retry_bound'), 'E4/v11' if compound else 'E2'))
        proj, ceil = r.get('projected_rps'), r.get('ceiling_rps')
        if r.get('verdict') != 'SCREEN_ADMITTED' or r.get('unavailable_cause') or not isinstance(proj, (int, float)) or \
                not isinstance(ceil, (int, float)) or not proj < ceil <= 300.0:
            why.append('the manifest gate record is not an admitted screen below its ceiling (%s, %r / %r)' % (r.get('verdict'), proj, ceil))
        # the record screened with the STAGED gate (its ceiling, A and stress), not some other screen
        gref = ((plan.get('experiment') or {}).get('files') or {}).get(GATE_FILE) or {}
        gdoc, gw = ec.verify_gate_file(gref.get('path'), pin)
        if gw:
            why.append('the staged gate does not re-verify: %s' % '; '.join(gw))
        elif (r.get('ceiling_rps'), r.get('amplification'), r.get('stress')) != (
                min(float(gdoc['ceiling_rps']), 300.0), gdoc['amplification'], gdoc['stress']):
            why.append('the manifest gate record screened ceiling %r / A %r / stress %r, the staged gate is %r / %r / %r' % (
                r.get('ceiling_rps'), r.get('amplification'), r.get('stress'), gdoc['ceiling_rps'], gdoc['amplification'], gdoc['stress']))
        return ({'release': rev, 'gate_sha256': pin, 'retry_bound': k, 'record': r} if not why else None), why
    except (OSError, ValueError, KeyError, TypeError, AttributeError, base.RuleError) as e:
        return None, ['gate evidence unreadable: %s' % e]
