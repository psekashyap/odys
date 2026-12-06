"""Build the ODYS genuine-evidence pack from the sealed Factory store (read-only; stdlib + the zstd CLI).

Episodes come either from the 14 credited Factory scenarios (closure report 2026-11-14, sections 1-2; the NON_BLIND
development set), read from an evaluator-private --credited file that is not part of the repository, or, with --campaign, from one or more Factory campaign records (odys.factory.v2.campaign.v1
CAMPAIGN.json). Campaign selection is fixed and outcome-blind: every attempt whose execution evidence is VALID_EPISODE
with CLEAN cleanup is exported, whatever its evaluator verdict; every other attempt is listed as excluded with its
reason. For each episode it reads the sealed episode archive in place and exports brain/brainview.json with ops/factory/v2/baseline_observer.export_brain_safe. That
function verifies the archive against archive.sha256 and the sealed dataset record, and the view's canonical bytes
against the record's brainview_sha256. Only those fields of the record are read. It then runs the structural leakage
precheck. Nothing in ~/factory-store is written.

DUAL-CADENCE (design item 5; NOT ACTIVATED until a dual-cadence Factory release seals records that name a 5 s view).
The 15 s view is ALWAYS exported exactly as before (same bytes, same checks). In addition, when the sealed dataset record
names `brainview_5s_sha256` (only that extra field of the record is read), the BRAIN_5S view brain/brainview-5s.json is
exported as <episode>.brainview-5s.json:
  - the archive bytes are hashed once and must equal archive.sha256 (and the record's archive_sha256); only the members
    manifest.json and brain/brainview-5s.json are read from those same bytes (observation/brain-metrics-5s.json, class
    EVALUATOR, is never read or exported);
  - the manifest entry of brain/brainview-5s.json must be class BRAIN, and the member's exact bytes must hash to that
    entry's sha256 (and size) and to the record's brainview_5s_sha256; the exported file is those exact bytes;
  - the BRAIN_5S leakage precheck is baseline_observer.leakage_precheck (pinned, unchanged) with exactly two tolerated
    findings: the key metrics_from at $.window and at $.completeness.metrics.covered (the BRAIN_5S additions; `attempt` is
    already in the pinned allowlist). Any other finding refuses the view. The 15 s precheck is unchanged, so the same
    metrics_from keys in a 15 s view still fail it.
  - fail-closed: a named 5 s view that cannot be verified is REFUSED: no 5 s file is written, the reason is listed, and
    `build` exits 1 (the 15 s view is still exported and indexed).
A 5 s view in the archive that the record does not name (withheld, D8) is never exported; the archive is then not read for
it at all. Every index entry reports the record's brainview_5s_status as record_status (ARCHIVED, or why there is no
named view: WITHHELD, NOT_READ, READ_FAILED, READ_TIMEOUT, THIN_MISMATCH, BUILD_REFUSED, DROPPED_ARCHIVE_CONTRACT,
DROPPED_READER_REFUSED; UNRECORDED for a record without the field). A record whose status and digest disagree (named
but not ARCHIVED, ARCHIVED but not named, named without a status, an unknown status) is REFUSED, fail-closed. A 15 s view is never presented as a 5 s one: each index entry carries cadence/profile per view
(15s/FACTORY_72427B7 for <episode>.brainview.json, 5s/BRAIN_5S for <episode>.brainview-5s.json).

    python3 -I -B apps/odys-demo/evidence_pack.py build --store ~/factory-store --credited PRIVATE/CREDITED.json --out ~/odys-evidence/v1
    python3 -I -B apps/odys-demo/evidence_pack.py build --store ~/factory-store --campaign <run>/campaign/CAMPAIGN.json \
        [--campaign ...] --out ~/odys-evidence/<campaign-pack>
    python3 -I -B apps/odys-demo/evidence_pack.py build --store ~/factory-store --campaign <store>/campaigns/<id>/CAMPAIGN.json \
        --episode <ep> --append --out <post-seal root>/<id>/evidence        (what `odys run` does after each sealed episode)
    python3 -I -B apps/odys-demo/evidence_pack.py verify --out ~/odys-evidence/v1

Output, kept apart on purpose (rule I):
    <out>/brain/<episode>.brainview.json   Brain-safe views, byte-identical to the sealed canonical bytes
    <out>/brain/<episode>.brainview-5s.json  BRAIN_5S view, byte-identical to the archive member (only when named, see above)
    <out>/brain/BRAIN-INDEX.json           episode ids and hashes only: no family, target or fault parameter
    <out>/evaluator/SCENARIOS.json         evaluator-private: which scenario each episode is. Brain-side code must never read it.
"""
import argparse
import hashlib
import io
import json
import os
import re
import subprocess
import sys
import tarfile

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
from v2 import baseline_observer as bo  # noqa: E402

SCHEMA_BRAIN = 'odys.evidence-pack.brain-index.v1'
SCHEMA_EVAL = 'odys.evidence-pack.scenarios.v1'
# scenario -> credited episode (FACTORY-V2-FINAL-CLOSURE-2026-11-14.md sections 1-2) is evaluator-private and is never kept
# in the repository: credited mode reads it from --credited, a JSON file {"scenarios": [{"scenario", "episode_id"}, ...]}
# (the shape of a pack's evaluator/SCENARIOS.json, so an earlier credited pack's file can be reused).
SCHEMA_CREDITED = 'odys.evidence-pack.credited.v1'
EPISODE_ID_RE = re.compile(r'^ep-[0-9a-f]{20}$')


def load_credited(path):
    """((scenario, episode_id), ...) from an evaluator-private credited file; refuses a malformed or ambiguous one."""
    if not path:
        raise SystemExit('refused: credited mode needs --credited FILE (the evaluator-private scenario -> episode table)')
    with open(os.path.expanduser(path)) as fh:
        doc = json.load(fh)
    rows = doc.get('scenarios') if isinstance(doc, dict) else None
    if not isinstance(rows, list) or not rows:
        raise SystemExit('refused: %s holds no scenarios list' % path)
    pairs = []
    for r in rows:
        sc, ep = (r.get('scenario'), r.get('episode_id')) if isinstance(r, dict) else (None, None)
        if not isinstance(sc, str) or not sc or not isinstance(ep, str) or not EPISODE_ID_RE.match(ep):
            raise SystemExit('refused: %s: malformed scenario row %r' % (path, r))
        pairs.append((sc, ep))
    if len({sc for sc, _ in pairs}) != len(pairs) or len({ep for _, ep in pairs}) != len(pairs):
        raise SystemExit('refused: %s: a scenario or an episode appears twice' % path)
    return tuple(pairs)


def sha256_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as fh:
        for b in iter(lambda: fh.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def locate(store, episode):
    """The run directory (holding archive/ and dataset/) of an episode, or None. Exactly one is required."""
    hits = []
    for root, dirs, _ in os.walk(store):
        if root.endswith(os.path.join('archive', 'episodes')) and episode in dirs:
            run = os.path.dirname(os.path.dirname(root))
            if os.path.isfile(os.path.join(run, 'dataset', episode + '.json')):
                hits.append(run)
        dirs[:] = [d for d in dirs if d not in ('bin', 'tools', 'logs')]
    return hits


def write_json(p, obj):
    os.makedirs(os.path.dirname(p), exist_ok=True)
    tmp = p + '.tmp'
    with open(tmp, 'w') as fh:
        json.dump(obj, fh, indent=1, sort_keys=True)
        fh.write('\n')
    os.replace(tmp, p)


SCHEMA_CAMPAIGN = 'odys.factory.v2.campaign.v1'      # a recorded campaign of the removed campaign runner (replayed, requalified)
SCHEMA_LOCAL_CAMPAIGN = 'odys.local.v1.campaign'       # `odys run` (local_env.execute): <store>/campaigns/<id>/CAMPAIGN.json

MEMBER_5S = 'brain/brainview-5s.json'
CADENCE_15S = {'cadence': '15s', 'profile': 'FACTORY_72427B7'}
CADENCE_5S = {'cadence': '5s', 'profile': 'BRAIN_5S'}
# The only pinned-precheck findings a BRAIN_5S view may carry (its additions over the pinned allowlist).
BRAIN5S_TOLERATED = frozenset('key metrics_from at %s is not in the brainview allowlist' % p
                              for p in ('$.window', '$.completeness.metrics.covered'))


# The candidate's brainview.Plane5sStatus values (dataset record brainview_5s_status; Brain-plane provenance only).
# READ_TIMEOUT (arena candidate 7a60ec51): a Brain-step read was cut by its deadline or the Brain-plane budget;
# like every non-ARCHIVED status, no 5 s view is named and none is exported.
PLANE5S_STATUSES = ('ARCHIVED', 'WITHHELD', 'NOT_READ', 'READ_FAILED', 'THIN_MISMATCH', 'BUILD_REFUSED',
                    'DROPPED_ARCHIVE_CONTRACT', 'DROPPED_READER_REFUSED', 'READ_TIMEOUT')


def record_5s(dataset_record):
    """ONLY brainview_5s_sha256 and brainview_5s_status of the sealed dataset record: (named sha or None, status or None)."""
    with open(dataset_record) as fh:
        rec = json.load(fh)
    return rec.get('brainview_5s_sha256') or None, rec.get('brainview_5s_status') or None


def named_5s_sha(dataset_record):
    """ONLY brainview_5s_sha256 of the sealed dataset record (None when the record names no 5 s view)."""
    return record_5s(dataset_record)[0]


def record_5s_problem(named, status):
    """Why a record's Brain-plane fields are inconsistent (the candidate's bundle-verifier rule), or None. A record
    without a status names no view (it predates the status or has the Brain plane disabled)."""
    if status is None:
        return 'the record names a 5 s view without brainview_5s_status' if named else None
    if status not in PLANE5S_STATUSES:
        return 'brainview_5s_status %r is not a known status' % status
    if (status == 'ARCHIVED') != bool(named):
        return 'brainview_5s_status %s with brainview_5s_sha256 %s' % (status, 'set' if named else 'absent')
    return None


def leakage_precheck_5s(view):
    """(problems, stats) for a BRAIN_5S view: the pinned precheck minus exactly the tolerated BRAIN_5S additions."""
    problems, stats = bo.leakage_precheck(view)
    return [p for p in problems if p not in BRAIN5S_TOLERATED], stats


def _tar_members(archive_bytes, names):
    p = subprocess.run(['zstd', '-q', '-d', '-c'], input=archive_bytes, capture_output=True, timeout=600)
    if p.returncode != 0:
        raise bo.Refused('zstd failed')
    out = {}
    with tarfile.open(fileobj=io.BytesIO(p.stdout)) as t:
        for n in names:
            try:
                m = t.getmember(n)
            except KeyError:
                raise bo.Refused('archive has no member %s' % n)
            if not m.isfile():
                raise bo.Refused('archive member %s is not a regular file' % n)
            out[n] = t.extractfile(m).read()
    return out


def export_brain_5s(archive_root, episode, expected_5s_sha, expected_archive_sha=None):
    """(raw bytes, view, provenance) of the named BRAIN_5S view, or bo.Refused. Reads only manifest.json and the 5 s member."""
    if not isinstance(expected_5s_sha, str) or len(expected_5s_sha) != 64 or set(expected_5s_sha) - set('0123456789abcdef'):
        raise bo.Refused('brainview_5s_sha256 in the record is not a sha256')
    adir = os.path.join(archive_root, 'episodes', episode)
    with open(os.path.join(adir, 'archive.sha256')) as fh:
        recorded = fh.read().split()[0]
    with open(os.path.join(adir, 'archive.tar.zst'), 'rb') as fh:
        archive = fh.read()
    actual = hashlib.sha256(archive).hexdigest()
    if actual != recorded or (expected_archive_sha and actual != expected_archive_sha):
        raise bo.Refused('archive sha256 mismatch')
    members = _tar_members(archive, ('manifest.json', MEMBER_5S))
    manifest = json.loads(members['manifest.json'])
    if manifest.get('episode_id') != episode:
        raise bo.Refused('archive manifest names another episode')
    entries = [e for e in manifest.get('entries') or [] if e.get('path') == MEMBER_5S]
    if len(entries) != 1:
        raise bo.Refused('archive manifest has %d entries for %s' % (len(entries), MEMBER_5S))
    me = entries[0]
    if me.get('class') != 'BRAIN':
        raise bo.Refused('%s manifest class is %r, not BRAIN' % (MEMBER_5S, me.get('class')))
    raw = members[MEMBER_5S]
    sha = hashlib.sha256(raw).hexdigest()
    if sha != me.get('sha256') or len(raw) != me.get('size'):
        raise bo.Refused('%s bytes do not match the archive manifest' % MEMBER_5S)
    if sha != expected_5s_sha:
        raise bo.Refused('brainview-5s sha256 %s does not match the sealed record %s' % (sha[:12], expected_5s_sha[:12]))
    view = json.loads(raw)
    return raw, view, {'archive_sha256': actual, 'brainview_5s_sha256': sha,
                       'reader': 'archive member %s (zstd tar, archive sha256 and manifest verified)' % MEMBER_5S}


def _local_campaign_entries(c, episodes, entries, excluded, seen):
    """The episodes of an `odys run` campaign record (local_env.execute): one entry per scenario, its sealed run directory
    <cluster store>/runs/<episode>. A record that is still RUNNING is read: each episode is final once its child ended."""
    for e in c.get('episodes', []):
        ep = e.get('episode_id')
        if episodes and ep not in episodes:
            continue
        why = None
        if not ep:
            why = 'no episode_id'
        elif e.get('result') != 'VALID_EPISODE':
            why = 'episode_result %s' % e.get('result')
        elif e.get('cleanup') != 'CLEAN':
            why = 'cleanup %s' % e.get('cleanup')
        elif ep in seen:
            why = 'duplicate episode_id'
        elif not isinstance(e.get('run_dir'), str):
            why = 'no run_dir'
        if why:
            excluded.append({'campaign_id': c['campaign_id'], 'key': e.get('scenario'), 'attempt': 1, 'episode_id': ep, 'reason': why})
            continue
        seen.add(ep)
        entries.append((e['scenario'], ep, os.path.join(e['run_dir'], 'state', 'run'),
                        {'campaign_id': c['campaign_id'], 'key': e['scenario'], 'cluster': e.get('cluster'),
                         'campaign_result': e.get('outcome')}))


def campaign_entries(store, paths, episodes=None):
    """(entries, source) from campaign records: entries = [(scenario_label, episode_id, run_dir, private_extra)].
    Outcome-blind selection: VALID_EPISODE with CLEAN cleanup. episodes: only these episode ids (an `odys run` campaign adds
    one episode at a time; an episode that is in no record is refused). Refuses an incomplete or unverifiable recorded
    campaign."""
    entries, excluded, sources, seen = [], [], [], set()
    for path in paths:
        path = os.path.abspath(os.path.expanduser(path))
        if not (path == store or path.startswith(store + os.sep)):
            raise SystemExit('refused: campaign record %s is outside the Factory store' % path)
        with open(path) as fh:
            c = json.load(fh)
        if c.get('schema') == SCHEMA_LOCAL_CAMPAIGN and isinstance(c.get('campaign_id'), str):
            sources.append({'campaign_id': c['campaign_id'], 'record': os.path.relpath(path, store), 'record_sha256': sha256_file(path),
                            'clusters': c.get('clusters')})
            _local_campaign_entries(c, episodes, entries, excluded, seen)
            continue
        if c.get('schema') != SCHEMA_CAMPAIGN or c.get('status') != 'COMPLETE':
            raise SystemExit('refused: %s is not a COMPLETE %s record or an %s record' % (path, SCHEMA_CAMPAIGN, SCHEMA_LOCAL_CAMPAIGN))
        appr = c.get('approval') or {}
        appr_ok = bool(appr.get('path')) and os.path.isfile(appr['path']) and sha256_file(appr['path']) == appr.get('sha256')
        if not appr_ok:
            raise SystemExit('refused: campaign approval record missing or its sha256 differs (%s)' % appr.get('path'))
        sources.append({'campaign_id': c['campaign_id'], 'record': os.path.relpath(path, store), 'record_sha256': sha256_file(path),
                        'approval_sha256': appr['sha256'], 'source': c.get('source'), 'cluster': c.get('cluster')})
        for e in c.get('episodes', []):
            for a in e.get('attempts', []):
                ev = a.get('evidence') or {}
                er = (ev.get('episode_result') or {}).get('result')
                ep = a.get('episode_id')
                if episodes and ep not in episodes:
                    continue
                why = None
                if not ep:
                    why = 'no episode_id'
                elif er != 'VALID_EPISODE':
                    why = 'episode_result %s' % er
                elif ev.get('cleanup') != 'CLEAN':
                    why = 'cleanup %s' % ev.get('cleanup')
                elif ep in seen:
                    why = 'duplicate episode_id'
                if why:
                    excluded.append({'campaign_id': c['campaign_id'], 'key': e.get('key'), 'attempt': a.get('attempt'),
                                     'episode_id': ep, 'reason': why})
                    continue
                seen.add(ep)
                run = os.path.join(a['run_dir'], 'state', 'run')
                label = a.get('compound') or '+'.join(a.get('families') or []) or e.get('key')
                entries.append((label, ep, run, {'campaign_id': c['campaign_id'], 'key': e.get('key'), 'attempt': a.get('attempt'),
                                                 'families': a.get('families'), 'compound': a.get('compound'),
                                                 'campaign_result': a.get('result'), 'seed': a.get('seed')}))
    missing = set(episodes or ()) - {ep for _, ep, _, _ in entries} - {x['episode_id'] for x in excluded}
    if missing:
        raise SystemExit('refused: episode(s) %s are in none of the campaign records' % ', '.join(sorted(missing)))
    return entries, {'kind': 'CAMPAIGN', 'campaigns': sources, 'excluded': excluded,
                     'selection': 'VALID_EPISODE and cleanup CLEAN (outcome-blind)'}


def credited_entries(store, credited=None):
    entries = []
    for scenario, ep in load_credited(credited):
        runs = locate(store, ep)
        entries.append((scenario, ep, runs[0] if len(runs) == 1 else None, {'located': len(runs)}))
    return entries, {'kind': 'CREDITED_14', 'blinding': 'NON_BLIND (scenario mapping from the evaluator-private credited file)'}


VIEW_SUFFIXES = ('.brainview.json', '.brainview-5s.json')
SCHEMA_APPENDED = 'odys.evidence-pack.appended.v1'
APPENDED = 'appended'          # <pack>/appended/<episode>.json: written last, only for an episode that passed every check


def _existing_pack(out, episodes=()):
    """(BRAIN-INDEX, SCENARIOS) of the campaign pack an --append adds to; an empty or absent --out is a new pack ({}, {}). An
    --out without SCENARIOS.json that holds only what an interrupted first append left (views of these episodes or of the
    episodes its BRAIN-INDEX names, that index, an index's temp file) is a new pack too: those leftovers are removed. One
    that holds more (a recorded pass, other files) is refused: it is not a cut-off first append."""
    if not os.path.exists(out) or not os.listdir(out):
        return {}, {}
    ip, sp = os.path.join(out, 'brain', 'BRAIN-INDEX.json'), os.path.join(out, 'evaluator', 'SCENARIOS.json')
    if not os.path.lexists(sp):                       # SCENARIOS.json is written after BRAIN-INDEX.json, and only ever replaced
        listed = []
        try:
            with open(ip) as fh:
                listed = [e.get('episode_id') for e in json.load(fh).get('episodes', [])]
        except (OSError, ValueError, AttributeError, TypeError):
            pass
        found = {os.path.join(d, f) for d, _, fs in os.walk(out) for f in fs}
        leftovers = {os.path.join(out, 'brain', ep + suf) for ep in set(episodes) | {x for x in listed if isinstance(x, str)}
                     for suf in VIEW_SUFFIXES} | {ip, ip + '.tmp', sp + '.tmp'}
        if found <= leftovers:
            for f in found:
                os.remove(f)
            return {}, {}
        raise SystemExit('refused: --append: %s has no evaluator/SCENARIOS.json and is not a first append cut off between its two '
                         'indexes (it holds a recorded pass or other files): rebuild the pack' % out)
    try:
        with open(ip) as fh:
            idx = json.load(fh)
        with open(sp) as fh:
            scen = json.load(fh)
    except (OSError, ValueError) as e:
        raise SystemExit('refused: --append: %s is not an evidence pack (%s)' % (out, type(e).__name__))
    if idx.get('schema') != SCHEMA_BRAIN or scen.get('schema') != SCHEMA_EVAL or idx.get('pack_kind') != 'CAMPAIGN':
        raise SystemExit('refused: --append: %s is not a campaign evidence pack' % out)
    return idx, scen


def _appended_path(out, ep):
    return os.path.join(out, APPENDED, ep + '.json')


def _passed(out, entry, scen_entry):
    """Whether the episode's earlier append passed every check: its recorded pass (written last) names the views and archive
    its index and selection entries name, and the entry itself says the leakage precheck passed and no 5 s view was
    refused."""
    ep = entry.get('episode_id')
    try:
        with open(_appended_path(out, ep)) as fh:
            v = json.load(fh)
    except (OSError, ValueError):
        return False
    five = entry.get('brainview_5s') or {}
    return isinstance(v, dict) and v.get('schema') == SCHEMA_APPENDED and v.get('checks') == 'PASS' and v.get('episode_id') == ep and \
        v.get('brainview_sha256') == entry.get('brainview_sha256') and v.get('archive_sha256') == scen_entry.get('archive_sha256') and \
        v.get('brainview_5s_sha256') == five.get('brainview_5s_sha256') and entry.get('leakage_precheck') == 'PASS' and \
        five.get('status') != 'REFUSED'


def _held_verified(store, out, campaigns, held, in_idx, in_scen):
    """An episode the pack already holds is appended again only from the same sealed input (a retried post-seal): its views
    verify against the index, and the index and selection name the archive and view of its dataset record. Else refused."""
    entries, _ = campaign_entries(store, campaigns, set(held))
    for scenario, ep, run, extra in entries:
        e, sc = in_idx[ep], in_scen[ep]
        ds = os.path.join(run or '', 'dataset', ep + '.json')
        exp = bo.expected_from_dataset(ds) if os.path.isfile(ds) else {}
        views = [(e.get('file'), e.get('brainview_sha256'))]
        if (e.get('brainview_5s') or {}).get('status') == 'EXPORTED':
            views.append((e['brainview_5s']['file'], e['brainview_5s']['brainview_5s_sha256']))
        same = exp.get('brainview_sha256') == e.get('brainview_sha256') == sc.get('brainview_sha256') and \
            exp.get('archive_sha256') == sc.get('archive_sha256') and sc.get('scenario') == scenario and \
            all(f and os.path.isfile(os.path.join(out, 'brain', f)) and sha256_file(os.path.join(out, 'brain', f)) == h for f, h in views)
        if not same:
            raise SystemExit('refused: --append: the pack already holds %s from another sealed input (or its view does not '
                             'verify)' % ep)


def build(store, out, campaigns=None, credited=None, episodes=None, append=False):
    """Write the pack. With append (campaign packs only, with episodes), an existing campaign pack in --out is extended by
    those episodes: an episode it already holds whose append passed every check (its recorded pass, appended/<ep>.json,
    written last) is verified against its sealed input and left as it is (a retried post-seal; another input is refused);
    one without that pass (a failed check, an interrupted append) is exported and checked again, and replaces it. Every
    other file already in the pack stays byte-for-byte as it is (new views are created exclusively), and only the two
    indexes are rewritten, with the new entries added."""
    store, out = os.path.abspath(os.path.expanduser(store)), os.path.abspath(os.path.expanduser(out))
    if out == store or out.startswith(store + os.sep) or out.startswith(REPO + os.sep):
        raise SystemExit('refused: --out must be outside the Factory store and the repository')
    if append and not (campaigns and episodes):
        raise SystemExit('refused: --append adds --episode EP of a --campaign record to a campaign pack')
    if not append and os.path.exists(out) and os.listdir(out):
        raise SystemExit('refused: --out exists and is not empty (evidence packs are written once; --append adds an episode)')
    old_idx, old_scen = _existing_pack(out, episodes or ()) if append else ({}, {})
    if old_scen and old_scen.get('store') != store:
        raise SystemExit('refused: --append: the pack was built from the store %s, not %s' % (old_scen.get('store'), store))
    if append:
        in_idx = {e.get('episode_id'): e for e in old_idx.get('episodes', [])}
        in_scen = {x.get('episode_id'): x for x in old_scen.get('scenarios', [])}
        held = sorted(x for x in set(episodes) if x in in_idx and x in in_scen and _passed(out, in_idx[x], in_scen[x]))
        if held:                                      # a retried post-seal of an episode that passed: verified, nothing to do
            _held_verified(store, out, campaigns, held, in_idx, in_scen)
        episodes = sorted(set(episodes) - set(held))
        if not episodes:
            print('the pack already holds %s from the same sealed input: nothing to do' % ', '.join(held))
            return 0
        if old_idx:                                   # an interrupted or failed append: its entry and views go, exported and checked again
            old_idx = dict(old_idx, episodes=[e for e in old_idx['episodes'] if e.get('episode_id') not in episodes])
            old_scen = dict(old_scen, scenarios=[x for x in old_scen['scenarios'] if x.get('episode_id') not in episodes])
        for x in episodes:
            for f in [os.path.join(out, 'brain', x + suf) for suf in VIEW_SUFFIXES] + [_appended_path(out, x)]:
                if os.path.lexists(f):
                    os.remove(f)
    if campaigns:
        entries, selection = campaign_entries(store, campaigns, set(episodes) if episodes else None)
    else:
        entries, selection = credited_entries(store, credited) if credited else credited_entries(store)
    brain, scen, problems, passed = [], [], [], []
    for scenario, ep, run, extra in entries:
        n_problems = len(problems)
        if run is None or not (run == store or run.startswith(store + os.sep)) or \
                not os.path.isfile(os.path.join(run, 'dataset', ep + '.json')) or \
                not os.path.isdir(os.path.join(run, 'archive', 'episodes', ep)):
            problems.append('%s %s: sealed run directory not found inside the store (%s)' % (scenario, ep, run))
            continue
        exp = bo.expected_from_dataset(os.path.join(run, 'dataset', ep + '.json'))
        try:
            view, prov = bo.export_brain_safe(os.path.join(run, 'archive'), ep, exp['brainview_sha256'], None,
                                              exp['archive_sha256'])
        except bo.Refused as e:
            problems.append('%s %s: export refused: %s' % (scenario, ep, e))
            continue
        leak, stats = bo.leakage_precheck(view)       # (problems, stats); [] = clean
        data = bo.canonical_view_bytes(view)
        vp = os.path.join(out, 'brain', ep + '.brainview.json')
        os.makedirs(os.path.dirname(vp), exist_ok=True)
        with open(vp, 'xb') as fh:
            fh.write(data)
        entry = dict(CADENCE_15S, episode_id=ep, file=os.path.basename(vp), brainview_sha256=prov['brainview_sha256'],
                     bytes=len(data), window=view.get('window'), leakage_precheck='PASS' if not leak else 'FAIL',
                     leakage_problems=leak, leakage_scan_stats=stats)
        named, rstatus = record_5s(os.path.join(run, 'dataset', ep + '.json'))
        rs = {'record_status': rstatus or 'UNRECORDED'}
        bad_record = record_5s_problem(named, rstatus)
        if bad_record:
            entry['brainview_5s'] = dict(CADENCE_5S, status='REFUSED', reason=bad_record, **rs)
            problems.append('%s %s: 5 s view refused: %s' % (scenario, ep, bad_record))
        elif named is None:
            entry['brainview_5s'] = dict({'status': 'NOT_NAMED_BY_RECORD'}, **rs)
        else:
            try:
                raw5, view5, prov5 = export_brain_5s(os.path.join(run, 'archive'), ep, named, exp['archive_sha256'])
                leak5, stats5 = leakage_precheck_5s(view5)
                if leak5:
                    raise bo.Refused('BRAIN_5S leakage precheck: %s' % '; '.join(leak5[:5]))
            except (bo.Refused, ValueError) as e:
                entry['brainview_5s'] = dict(CADENCE_5S, status='REFUSED', reason=str(e), brainview_5s_sha256_named=named, **rs)
                problems.append('%s %s: 5 s view refused: %s' % (scenario, ep, e))
            else:
                vp5 = os.path.join(out, 'brain', ep + '.brainview-5s.json')
                with open(vp5, 'xb') as fh:
                    fh.write(raw5)
                entry['brainview_5s'] = dict(CADENCE_5S, status='EXPORTED', file=os.path.basename(vp5),
                                             brainview_5s_sha256=prov5['brainview_5s_sha256'], bytes=len(raw5),
                                             window=view5.get('window'), leakage_precheck='PASS',
                                             leakage_tolerated=sorted(BRAIN5S_TOLERATED), leakage_scan_stats=stats5, **rs)
                print('%-7s %s 5 s view %s %8d B leakage PASS' % (scenario, ep, prov5['brainview_5s_sha256'][:12], len(raw5)))
        brain.append(entry)
        scen.append(dict({'scenario': scenario, 'episode_id': ep, 'run_dir': os.path.relpath(run, store),
                          'archive_sha256': prov['archive_sha256'], 'brainview_sha256': prov['brainview_sha256']},
                         **{k: v for k, v in extra.items() if k != 'located'}))
        print('%-7s %s view %s %8d B leakage %s' % (scenario, ep, prov['brainview_sha256'][:12], len(data), entry['leakage_precheck']))
        if len(problems) == n_problems and entry['leakage_precheck'] == 'PASS':
            passed.append({'schema': SCHEMA_APPENDED, 'episode_id': ep, 'checks': 'PASS', 'brainview_sha256': prov['brainview_sha256'],
                           'archive_sha256': prov['archive_sha256'],
                           'brainview_5s_sha256': (entry.get('brainview_5s') or {}).get('brainview_5s_sha256')})
    rc = 1 if problems or any(e['leakage_precheck'] != 'PASS' for e in brain) else 0
    if append and not brain:                          # nothing exported: the pack (or its absence) stays as it was
        for p in problems:
            print('PROBLEM', p)
        return 1
    if old_idx:                                       # --append: the pack's earlier entries first, then the new ones
        prev = old_scen['selection']
        new_records = {x['record_sha256'] for x in selection['campaigns']}
        selection = dict(prev, campaigns=[x for x in prev['campaigns'] if x['record_sha256'] not in new_records] + selection['campaigns'],
                         excluded=prev.get('excluded', []) + selection['excluded'])
        brain, scen = old_idx['episodes'] + brain, old_scen['scenarios'] + scen
    write_json(os.path.join(out, 'brain', 'BRAIN-INDEX.json'),
               {'schema': SCHEMA_BRAIN, 'data_state': 'REPLAY', 'source': 'sealed Factory V2 episode archives',
                'pack_kind': selection['kind'], 'episodes': sorted(brain, key=lambda e: e['episode_id'])})
    write_json(os.path.join(out, 'evaluator', 'SCENARIOS.json'),
               {'schema': SCHEMA_EVAL, 'private': 'EVALUATOR ONLY: Brain-side code must never read this file',
                'store': store, 'selection': selection, 'scenarios': scen})
    if append:                                        # last: the pass of each episode that passed every check
        for v in passed:
            write_json(_appended_path(out, v['episode_id']), v)
    for p in problems:
        print('PROBLEM', p)
    return rc


def verify(out):
    out = os.path.abspath(os.path.expanduser(out))
    with open(os.path.join(out, 'brain', 'BRAIN-INDEX.json')) as fh:
        idx = json.load(fh)
    bad = 0
    n = 0
    for e in idx['episodes']:
        checks = [(e['file'], e['brainview_sha256'], e.get('cadence', '15s') == '15s')]
        v5 = e.get('brainview_5s') or {}
        if v5.get('status') == 'EXPORTED':
            checks.append((v5['file'], v5['brainview_5s_sha256'], v5.get('cadence') == '5s' and v5.get('profile') == 'BRAIN_5S'))
        elif os.path.exists(os.path.join(out, 'brain', e['episode_id'] + '.brainview-5s.json')):
            checks.append((e['episode_id'] + '.brainview-5s.json', None, False))   # a 5 s file the index does not vouch for
        for f, sha, tagged in checks:
            ok = tagged and sha is not None and sha256_file(os.path.join(out, 'brain', f)) == sha
            n += 1
            bad += not ok
            print('%s %s' % ('OK ' if ok else 'BAD', f))
    print('%d/%d views verify' % (n - bad, n))
    return 1 if bad else 0


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    b = sub.add_parser('build')
    b.add_argument('--store', required=True)
    b.add_argument('--out', required=True)
    b.add_argument('--campaign', action='append', help='CAMPAIGN.json of a Factory campaign (repeatable): a completed recorded one, '
                                                       'or one of `odys run` (<store>/campaigns/<id>/CAMPAIGN.json)')
    b.add_argument('--episode', action='append', help='only this episode of the campaign records (repeatable)')
    b.add_argument('--append', action='store_true', help='add the --episode(s) to the campaign pack already in --out')
    b.add_argument('--credited', help='evaluator-private scenario -> episode JSON (credited mode, without --campaign)')
    v = sub.add_parser('verify')
    v.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    return build(a.store, a.out, a.campaign, a.credited, a.episode, a.append) if a.cmd == 'build' else verify(a.out)


if __name__ == '__main__':
    sys.exit(main())
