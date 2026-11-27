"""Post-run R-REM-1 conformance checker (V2-SC-1 r2; contract review r1 M-2). Read-only.

  python3 -I -B ops/factory/v2/remediation_check.py <dataset-manifest.json> --mode true|false --episode-id ID
      [--catalogue-digest HEX] [--catalogue-version arena.remediation-catalogue.v1]

Checks the sealed episode manifest (arena dataset manifest: `remediation` report + `phases.faults[]`) against R-REM-1:
  1a ordering   every executed action: REMEDIATION_STARTED >= the fault's EFFECT phase end, the EFFECT closed OBSERVED
                (stop_reason EFFECT_ESTABLISHED), REMEDIATION_FINISHED <= RECOVERY_REQUESTED (<= the fault's cleared_at)
  1b scope      action == the catalogue action for the actuator; namespace == arena-<episode-id>; catalogue version/digest
                == the release's (when given)
  1f mode false no executed action at all (decision reason MODE_DISABLED_BRAIN_VALIDATION)
  mode          the manifest's recorded mode == the configured mode
Verdict CONFORMANT, or INVALID (integrity class -> HALT for the campaign) with every violation. 1c (outcome) is reported as a label.
"""
import datetime
import json
import sys

CATALOGUE = {'F-BAD-DEPLOY': 'rollout_undo', 'F-ERROR-RATE': 'restart_workload', 'F-KAFKA-CONSUMER-SLOWDOWN': 'restart_workload',
             'F-MINIO-LATENCY': 'none', 'F-PG-LOCK-CONTENTION': 'none', 'F-POD-CRASH': 'platform_self_heal',
             'F-RABBIT-CONSUMER-SLOWDOWN': 'restart_workload', 'F-REDIS-LATENCY': 'none', 'F-SERVICE-LATENCY': 'restart_workload'}
CATALOGUE_VERSION = 'arena.remediation-catalogue.v1'


def ts(s):
    if not s:
        return None
    s = str(s).rstrip('Z')
    if '.' in s:
        a, b = s.split('.', 1)
        b = ''.join(ch for ch in b if ch.isdigit())[:6]
        s = a + '.' + b
        fmt = '%Y-%m-%dT%H:%M:%S.%f'
    else:
        fmt = '%Y-%m-%dT%H:%M:%S'
    return datetime.datetime.strptime(s, fmt).replace(tzinfo=datetime.timezone.utc).timestamp()


def _mode(v):
    if isinstance(v, bool):
        return v
    if v in ('true', 'false'):
        return v == 'true'
    return None


def check(manifest, mode, episode_id, catalogue_digest=None, catalogue_version=CATALOGUE_VERSION):
    v, labels = [], []
    rep = manifest.get('remediation')
    faults = {f.get('fault_id'): f for f in (manifest.get('phases') or {}).get('faults') or []}
    if rep is None:
        return {'verdict': 'INVALID', 'violations': ['no remediation report in the manifest although a mode is configured'],
                'labels': []}
    rec_mode = _mode(rep.get('factory_auto_remediation'))
    if rec_mode is None or rec_mode != mode:
        v.append('mode: recorded %r != configured %r' % (rep.get('factory_auto_remediation'), mode))
    if rep.get('catalogue_version') != catalogue_version:
        v.append('1b: catalogue version %r != %r' % (rep.get('catalogue_version'), catalogue_version))
    if catalogue_digest and rep.get('catalogue_digest') != catalogue_digest:
        v.append('1b: catalogue digest %r != release %r' % (rep.get('catalogue_digest'), catalogue_digest))
    for fr in rep.get('faults') or []:
        dec = fr.get('decision') or {}
        fid = dec.get('actuator_id') or fr.get('fault_id')  # contract re-review r2 minor 1
        r = fr.get('record')
        ev = {e.get('name'): ts(e.get('at')) for e in fr.get('events') or []}
        executed = bool(dec.get('execute')) or r is not None
        labels.append({'fault_id': fid, 'decision_reason': dec.get('reason'), 'action': dec.get('action'),
                       'outcome': fr.get('outcome'), 'rc': (r or {}).get('rc')})
        if not mode:
            if executed:
                v.append('1f: %s: a Factory action was executed in mode false' % fid)
            elif dec.get('reason') != 'MODE_DISABLED_BRAIN_VALIDATION':
                v.append('1f: %s: mode false decision reason %r' % (fid, dec.get('reason')))
            continue
        if not executed:
            continue
        want = CATALOGUE.get(fid)
        if dec.get('action') != want or (r and r.get('action') != want):
            v.append('1b: %s: action %r/%r != catalogue %r' % (fid, dec.get('action'), (r or {}).get('action'), want))
        if r and r.get('namespace') != 'arena-' + episode_id:
            v.append('1b: %s: namespace %r != arena-%s' % (fid, r.get('namespace'), episode_id))
        f = faults.get(fid) or {}
        eff = f.get('effect') or {}
        if eff.get('stop_reason') != 'EFFECT_ESTABLISHED':
            v.append('1a: %s: action executed but the EFFECT phase did not close OBSERVED (%r)' % (fid, eff.get('stop_reason')))
        st, fin, rr = ev.get('REMEDIATION_STARTED'), ev.get('REMEDIATION_FINISHED'), ev.get('RECOVERY_REQUESTED')
        eend, clr = ts(eff.get('end')), ts(f.get('cleared_at'))
        if st is None or fin is None:
            v.append('1a: %s: REMEDIATION_STARTED/FINISHED events missing' % fid)
        else:
            if eend is None or st < eend:
                v.append('1a: %s: REMEDIATION_STARTED %s precedes the EFFECT phase end %s' % (fid, st, eend))
            if rr is None or fin > rr:
                v.append('1a: %s: REMEDIATION_FINISHED %s is not <= RECOVERY_REQUESTED %s' % (fid, fin, rr))
            if clr is not None and fin > clr:
                v.append('1a: %s: REMEDIATION_FINISHED after the fault was cleared' % fid)
    return {'verdict': 'INVALID' if v else 'CONFORMANT', 'violations': v, 'labels': labels,
            'rule': 'V2-SC-1 R-REM-1a/1b/1f + recorded mode'}


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser()
    ap.add_argument('manifest')
    ap.add_argument('--mode', required=True, choices=('true', 'false'))
    ap.add_argument('--episode-id', required=True)
    ap.add_argument('--catalogue-digest')
    ap.add_argument('--catalogue-version', default=CATALOGUE_VERSION)
    a = ap.parse_args(argv)
    r = check(json.load(open(a.manifest)), a.mode == 'true', a.episode_id, a.catalogue_digest, a.catalogue_version)
    print(json.dumps(r, indent=1, sort_keys=True))
    return 0 if r['verdict'] == 'CONFORMANT' else 3


if __name__ == '__main__':
    sys.exit(main())
