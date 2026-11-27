"""SI3 gate G2 comparator (15 s preservation): a new run-seq output vs a RECORDED one, defined before the comparison runs.

Read-only on both trees; writes only the --out report. Stdlib only.

    python3 -I -B apps/odys-demo/si3_g2_compare.py hash-tree --out H.json DIR [DIR ...]
    python3 -I -B apps/odys-demo/si3_g2_compare.py compare --recorded REC_RUN --new NEW_RUN --out REPORT.json

THE RULE (fixed here, before any G2 run):
  - File sets. Every JSON / JSONL file of the recorded run must exist in the new run with the same relative path, and the
    new run may hold no other JSON file. *.log and *.lock files are not compared (wall-clock text).
  - Each file pair is compared as parsed JSON (JSONL: line by line), leaf by leaf, after exactly these normalizations:
      VOLATILE   the value of a key in VOLATILE_KEYS (anywhere), or of a key in VOLATILE_IN (only under the named parent:
                 truth-access instants) is not compared; the key must be present on both sides. These are the wall-clock,
                 duration and source-revision fields the producers write (models runner/score.py: produced_at, started_at,
                 duration_ms, runtime_ms, source_git_sha; brain.py/sequence.py: source_git_sha, wall_s; pipeline: *_wall_s,
                 source_git_sha, dirty_tree; decision_eval_seq intake/gate: sealed_at, sealed_at_ts, truth_access at/at_ts,
                 TRUTH-ACCESS.jsonl at/at_ts).
      PATHS      a string beginning with the recorded run (or evidence) root is compared after replacing that root with the
                 new run (or evidence) root.
      HASHES     a hash-like string (64 hex, sha256:<64 hex>, or <prefix>-<24 hex> ids such as dec-, inc-, seq-) at the same
                 position may differ only through ONE consistent bijection old->new over the whole comparison (a seal that
                 embeds a volatile field changes everywhere it is cited, identically). Every non-identity pair is reported
                 with the keys it appeared under; a non-identity pair under a key in MUST_EQUAL_HASH (view, truth, tool,
                 policy digests) is a difference.
    Everything else must be equal: same keys, same list lengths, same scalars (verdicts, scores, timestamps of the data,
    counts, reasons).
  - S2_ADDITIVE: the run summaries' new view-provenance keys (SUMMARY.brain.json: top-level `views` and each episode
    row's `view`; evaluator/SUMMARY.json: `views`) are absent from recorded runs. They are not differences when present
    only on the new side AND they say: used 15s, cadence 15s, used_sha256 == the row/recorded brainview_sha256, and the
    5 s status is NO_5S_ENTRY. Anything else under them is a difference.
  - VERDICTS: additionally, every leaf whose key is a verdict field (verdict, overall, ok, result, final_reason, outcome,
    disposition, leakage_ok, sealed_before_truth) is listed side by side; any inequality is a difference (already implied).
Result IDENTICAL iff there is no difference and no file-set difference.
"""
import argparse
import hashlib
import json
import os
import re
import sys

VOLATILE_KEYS = frozenset(('produced_at', 'started_at', 'duration_ms', 'runtime_ms', 'source_git_sha', 'dirty_tree', 'wall_s',
                           'investigation_wall_s', 'models_wall_s', 'brain_wall_s', 'sealed_at', 'sealed_at_ts', 'seconds',
                           # AMENDMENT 1 (after the first G2 compare, disclosed in SI3-CHAIN.md): brain.py:171,247 write the
                           # process's peak RSS into the run.json sidecars (resource.getrusage), a host measurement
                           'max_rss_mib'))
VOLATILE_IN = {'truth_access': frozenset(('at', 'at_ts'))}
JSONL_VOLATILE = frozenset(('at', 'at_ts'))     # TRUTH-ACCESS.jsonl entries (the evaluator's truth-read instant)
MUST_EQUAL_HASH = frozenset(('brainview_sha256', 'truth_seal', 'evaluator_tool_sha256', 'policy_sha256', 'episode_json_sha256',
                             'archive_sha256', 'index_sha256', 'scenarios_sha256', 'grid_sha256'))
VERDICT_KEYS = frozenset(('verdict', 'overall', 'ok', 'result', 'final_reason', 'outcome', 'disposition', 'leakage_ok',
                          'sealed_before_truth'))
HASH_RE = re.compile(r'^(?:sha256:)?[0-9a-f]{64}$|^[a-z]{2,8}-[0-9a-f]{24}$')
# AMENDMENT 2 (after the second G2 compare, disclosed): the same hash tokens EMBEDDED in a longer string (governance.py
# connector ids 'gov:dec-<24 hex>', evidence refs 'odys.decision.v2:sha256:<64 hex>', dedup texts naming a decision id)
EMBED_RE = re.compile(r'(?<![0-9a-f])[0-9a-f]{64}(?![0-9a-f])|(?<![A-Za-z0-9])[a-z]{2,8}-[0-9a-f]{24}(?![0-9a-f])')
S2_ADDITIVE = {'SUMMARY.brain.json': ('views',), 'evaluator/SUMMARY.json': ('views',)}


def sha256_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as fh:
        for b in iter(lambda: fh.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def hash_tree(dirs):
    out = {}
    for d in dirs:
        d = os.path.realpath(os.path.expanduser(d))
        files = {}
        for root, _, fs in os.walk(d):
            for n in fs:
                p = os.path.join(root, n)
                if os.path.islink(p) or not os.path.isfile(p):
                    continue
                files[os.path.relpath(p, d)] = sha256_file(p)
        out[d] = {'files': len(files), 'tree_sha256': hashlib.sha256(json.dumps(files, sort_keys=True).encode()).hexdigest(),
                  'sha256': files}
    return out


def json_files(root):
    out = []
    for r, _, fs in os.walk(root):
        for n in fs:
            if n.endswith(('.json', '.jsonl')):
                out.append(os.path.relpath(os.path.join(r, n), root))
    return sorted(out)


def load(p):
    with open(p) as fh:
        if p.endswith('.jsonl'):
            return [json.loads(x) for x in fh if x.strip()]
        return json.load(fh)


class Cmp:
    def __init__(self, roots):
        self.roots = roots                 # [(old prefix, new prefix)]
        self.fwd, self.rev = {}, {}        # hash bijection
        self.rehash_keys = {}              # non-identity pair -> keys
        self.diffs = []
        self.verdicts = []

    def _path(self, s):
        for a, b in self.roots:
            if s == a or s.startswith(a + os.sep):
                return b + s[len(a):]
        return s

    def leaf(self, a, b, where, key):
        if isinstance(a, str) and isinstance(b, str) and HASH_RE.match(a) and HASH_RE.match(b):
            if a != b and key in MUST_EQUAL_HASH:
                self.diffs.append({'at': where, 'kind': 'MUST_EQUAL_HASH', 'recorded': a, 'new': b})
                return
            if self.fwd.get(a, b) != b or self.rev.get(b, a) != a:
                self.diffs.append({'at': where, 'kind': 'HASH_MAPPING_INCONSISTENT', 'recorded': a, 'new': b,
                                   'earlier': self.fwd.get(a) or self.rev.get(b)})
                return
            self.fwd[a], self.rev[b] = b, a
            if a != b:
                self.rehash_keys.setdefault(a, set()).add(key)
            return
        if isinstance(a, str) and isinstance(b, str):
            a = self._path(a)
            ta, tb = EMBED_RE.findall(a), EMBED_RE.findall(b)
            if a != b and ta and len(ta) == len(tb) and EMBED_RE.sub('#', a) == EMBED_RE.sub('#', b):
                for x, y in zip(ta, tb):      # AMENDMENT 2: each embedded token through the one bijection
                    self.leaf(x, y, where, key)
                return
        if a != b or type(a) is not type(b):
            self.diffs.append({'at': where, 'kind': 'VALUE', 'recorded': a if not isinstance(a, str) else a[:200],
                               'new': b if not isinstance(b, str) else b[:200]})

    def walk(self, a, b, where, key=None, parent=None, volatile=frozenset()):
        if isinstance(a, dict) and isinstance(b, dict):
            # AMENDMENT 1: a hash-like dict KEY (e.g. future_information.used_scores keyed by score seal) is paired through
            # the same bijection, built from the hash VALUES compared earlier (files are compared in sorted order, so a run's
            # brain/ records come before its eval-seq/ records); an unpaired key is a KEYS difference
            pairs = [(k, k) for k in sorted(a) if k in b]
            for k in sorted(set(a) - set(b)):
                if HASH_RE.match(k) and self.fwd.get(k) in b and self.fwd[k] not in a:
                    pairs.append((k, self.fwd[k]))
            pa, pb = {x for x, _ in pairs}, {y for _, y in pairs}
            if set(a) != pa or set(b) != pb:
                self.diffs.append({'at': where, 'kind': 'KEYS', 'only_recorded': sorted(set(a) - pa), 'only_new': sorted(set(b) - pb)})
            for k, kb in pairs:
                if k in VOLATILE_KEYS or k in volatile or k in VOLATILE_IN.get(key, ()):
                    continue
                if k in VERDICT_KEYS and not isinstance(a[k], (dict, list)):
                    self.verdicts.append({'at': where + '/' + k, 'recorded': a[k], 'new': b[kb], 'equal': a[k] == b[kb]})
                self.walk(a[k], b[kb], where + '/' + k, k, key)
            return
        if isinstance(a, list) and isinstance(b, list):
            if len(a) != len(b):
                self.diffs.append({'at': where, 'kind': 'LEN', 'recorded': len(a), 'new': len(b)})
                return
            for i, (x, y) in enumerate(zip(a, b)):
                self.walk(x, y, '%s/%d' % (where, i), key, parent)
            return
        self.leaf(a, b, where, key)


def check_s2_additive(rel, new, rec, problems):
    """S2 view-provenance keys present only in the new summaries: they must state the unchanged 15 s path."""
    def one(v, sha, where):
        ok = (v.get('used') == '15s' and v.get('cadence') == '15s' and v.get('used_sha256') == sha
              and (v.get('views', {}).get('5s') or {}).get('status', v.get('brainview_5s_status')) == 'NO_5S_ENTRY'
              if 'views' in v else
              v.get('used') == '15s' and v.get('cadence') == '15s' and v.get('used_sha256') == sha
              and v.get('brainview_sha256_15s') == sha and v.get('brainview_5s_status') == 'NO_5S_ENTRY')
        if not ok:
            problems.append({'at': where, 'kind': 'S2_ADDITIVE_UNEXPECTED', 'value': v})
    shas = None
    if rel == 'SUMMARY.brain.json':
        shas = {r['episode_id']: r['brainview_sha256'] for r in rec.get('episodes', [])}
        for r in new.get('episodes', []):
            if 'view' in r:
                one(r['view'], shas.get(r['episode_id']), '%s/episodes/%s/view' % (rel, r['episode_id']))
                del r['view']
    if 'views' in new:
        for ep, v in new['views'].items():
            one(v, (shas or {}).get(ep, v.get('brainview_sha256_15s')), '%s/views/%s' % (rel, ep))
        del new['views']
    return new


def compare(recorded, new, evidence_pairs=()):
    recorded, new = os.path.realpath(recorded), os.path.realpath(new)
    c = Cmp([(recorded, new)] + [(os.path.realpath(a), os.path.realpath(b)) for a, b in evidence_pairs])
    fr, fn = json_files(recorded), json_files(new)
    rep = {'recorded': recorded, 'new': new, 'files_recorded': len(fr), 'files_new': len(fn),
           'only_recorded': sorted(set(fr) - set(fn)), 'only_new': sorted(set(fn) - set(fr)), 'files': {}}
    s2 = []
    for rel in sorted(set(fr) & set(fn)):
        a, b = load(os.path.join(recorded, rel)), load(os.path.join(new, rel))
        if rel in S2_ADDITIVE and isinstance(b, dict):
            b = check_s2_additive(rel, b, a, s2)
        n0 = len(c.diffs)
        if rel.endswith('.jsonl'):
            if len(a) != len(b):
                c.diffs.append({'at': rel, 'kind': 'LEN', 'recorded': len(a), 'new': len(b)})
            for i, (x, y) in enumerate(zip(a, b)):
                c.walk(x, y, '%s:%d' % (rel, i), volatile=JSONL_VOLATILE if rel.endswith('TRUTH-ACCESS.jsonl') else frozenset())
        else:
            c.walk(a, b, rel)
        rep['files'][rel] = len(c.diffs) - n0
    c.diffs += s2
    keys = {}
    for a, ks in c.rehash_keys.items():
        for k in ks:
            keys[k] = keys.get(k, 0) + 1
    vd = [v for v in c.verdicts if not v['equal']]
    rep.update(differences=c.diffs[:500], n_differences=len(c.diffs), rehashed_values=len(c.rehash_keys),
               rehashed_under_keys=dict(sorted(keys.items())), verdict_fields_compared=len(c.verdicts),
               verdict_fields_differ=vd[:200], n_verdict_fields_differ=len(vd),
               evaluation_overall=[v for v in c.verdicts if v['at'].endswith('SEQUENCE-EVALUATION.json/overall')],
               result='IDENTICAL' if not c.diffs and not rep['only_recorded'] and not rep['only_new'] else 'DIFFERENT')
    return rep


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    h = sub.add_parser('hash-tree')
    h.add_argument('--out', required=True)
    h.add_argument('dirs', nargs='+')
    c = sub.add_parser('compare')
    c.add_argument('--recorded', required=True)
    c.add_argument('--new', required=True)
    c.add_argument('--evidence-pair', nargs=2, action='append', default=[], metavar=('RECORDED_EVIDENCE', 'NEW_EVIDENCE'))
    c.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    out = os.path.realpath(os.path.expanduser(a.out))
    if os.path.exists(out):
        raise SystemExit('refused: %s exists (reports are written once)' % out)
    if a.cmd == 'hash-tree':
        r = hash_tree(a.dirs)
        for d, v in r.items():
            print(v['tree_sha256'], v['files'], d)
    else:
        for d in [a.recorded] + [x for p in a.evidence_pair for x in p]:
            if out.startswith(os.path.realpath(d) + os.sep):
                raise SystemExit('refused: the report may not be written inside a compared tree')
        r = compare(a.recorded, a.new, a.evidence_pair)
        print(r['result'], 'differences', r['n_differences'], 'files', r['files_recorded'], r['files_new'],
              'rehashed', r['rehashed_values'], r['rehashed_under_keys'], 'verdicts', r['verdict_fields_compared'],
              'differ', r['n_verdict_fields_differ'])
    os.makedirs(os.path.dirname(out), exist_ok=True)
    with open(out, 'x') as fh:
        json.dump(r, fh, indent=1, sort_keys=True, default=sorted)
    return 0 if a.cmd == 'hash-tree' or r['result'] == 'IDENTICAL' else 1


if __name__ == '__main__':
    sys.exit(main())
