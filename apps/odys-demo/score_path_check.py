"""Independent, truth-free check of the scored-model path of a run-seq run (integration owner; stdlib).

The Brain admits model scores through contracts.select_scores. This re-derives, without trusting the Brain, that for
every sealed decision of every sequence:
  1. the sequence and its decision chain are intact (contracts.problems + contracts.sequence_problems);
  2. every score in inputs.score_sha256s exists in the run's own score records (by verified seal) and passes
     contracts.score_admission at that decision's data_cutoff against the decision's own view, episode and data state;
  3. every MODEL_SCORE evidence item resolves to such an admitted record, and every hypothesis that cites it as
     supporting or contradicting is about the record's own SERVICE subject (a VIEW-subject record is never cited);
  4. no rejected score is also used.
Reads only <run>/<ep>/{brain,models} and the Brain-safe views of <evidence>/brain. No truth.

    python3 -I -B apps/odys-demo/score_path_check.py --run <run-seq dir> --evidence <pack>
"""
import argparse
import json
import os
import sys

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.join(REPO, 'contracts'))
import odys_contracts as oc  # noqa: E402


def load(p):
    with open(p) as fh:
        return json.load(fh)


def component_service(component):
    return component.split('/', 1)[0]


def check_episode(run, evidence, ep):
    b = os.path.join(run, ep, 'brain')
    seq = load(os.path.join(b, 'sequence.json'))
    decs = [load(os.path.join(b, 'd%03d' % i, 'decision.json')) for i in range(len(seq['decisions']))]
    probs = ['sequence: %s' % x for x in oc.problems(seq) + oc.sequence_problems(seq, decs)]
    view = load(os.path.join(evidence, 'brain', ep + '.brainview.json'))
    window = view['window']
    del view
    scores = {}
    sd = os.path.join(run, ep, 'models', 'scores')
    for f in (os.listdir(sd) if os.path.isdir(sd) else []):
        if f.endswith('.json'):
            r = load(os.path.join(sd, f))
            if r.get('schema') == 'odys.model.score.v1' and not oc._seal_problems(r):
                scores[r['seal']['content_sha256']] = r
    n = {'decisions': len(decs), 'used': 0, 'cited': 0, 'citations': 0}
    for d in decs:
        i, cut = d['sequence']['index'], d['data_cutoff']
        used = set(d['inputs']['score_sha256s'])
        if used & {x['score_sha256'] for x in d['inputs'].get('rejected_scores', [])}:
            probs.append('d%03d: a score is both used and rejected' % i)
        for sha in used:
            n['used'] += 1
            rec = scores.get(sha)
            if rec is None:
                probs.append('d%03d: used score %s is not among the run\'s sealed score records' % (i, sha[:12]))
                continue
            reason, detail = oc.score_admission(rec, d['inputs']['brainview_sha256'], d['incident']['episode_ref'],
                                                d['data_state'], cut, view_window=window)
            if reason:
                probs.append('d%03d: used score %s fails the gate at %s: %s %s' % (i, sha[:12], cut, reason, detail))
        cites = {}
        for h in d['hypotheses']:
            for e in h['supporting_evidence_ids'] + h['contradicting_evidence_ids']:
                cites.setdefault(e, []).append(h)
        for e in d['evidence']:
            if e['kind'] != 'MODEL_SCORE':
                continue
            n['cited'] += 1
            rec = scores.get(e['source_sha256'])
            if rec is None or e['source_sha256'] not in used:
                probs.append('d%03d: MODEL_SCORE %s does not resolve to an admitted score' % (i, e['evidence_id']))
                continue
            subj = rec['binding']['subject']
            for h in cites.get(e['evidence_id'], []):
                n['citations'] += 1
                if subj['kind'] != 'SERVICE' or subj['id'] != component_service(h['suspected_component']):
                    probs.append('d%03d: %s (%s %s) cited for %s (%s)' % (i, e['evidence_id'], subj['kind'], subj['id'],
                                                                        h['hypothesis_id'], h['suspected_component']))
    return n, probs


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--run', required=True)
    ap.add_argument('--evidence', required=True)
    a = ap.parse_args(argv)
    run, ev = os.path.abspath(os.path.expanduser(a.run)), os.path.abspath(os.path.expanduser(a.evidence))
    bad, tot = 0, {}
    for ep in sorted(os.listdir(run)):
        if not os.path.isfile(os.path.join(run, ep, 'brain', 'sequence.json')):
            continue
        n, probs = check_episode(run, ev, ep)
        for k, v in n.items():
            tot[k] = tot.get(k, 0) + v
        bad += len(probs)
        print('%-36s decisions %3d used %5d evidence %4d citations %4d  %s' % (
            ep, n['decisions'], n['used'], n['cited'], n['citations'], 'PASS' if not probs else 'FAIL %d' % len(probs)))
        for p in probs[:5]:
            print('   ', p)
    print('TOTAL %s problems %d' % (json.dumps(tot, sort_keys=True), bad))
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
