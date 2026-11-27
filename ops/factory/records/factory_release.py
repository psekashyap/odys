"""factory_release.py: the release registry of the LOCAL-RESEARCH-V1 factory (C13 integration; stdlib only, read-only).

A campaign spec names its release: "release": "C12" | "C13" (absent = "C12"). The planner (factory_plan.py), the supervisor
(arena_factory.py, via the campaign's "release_name") and the release manifest select every release-dependent value here and
nowhere else.

C12 (the default) is the frozen release these tools were adopted with. Its values are the constants the C12 tools hard-code
(make_lr_c12_records.py, make_lr_go3_records.py, lr_image_preflight_c12.py, lr_preseed_feasibility.py, lr-c12-build): they are
restated below, compared with those tools by test, and selecting C12 changes no byte of any C12 output.

Every other release is described ONLY by its signed record approved/<R>/RELEASE.json (schema day9.local-research.release.v2):
revision, build directory, binaries, runtime image, Go helpers, factory tools, contracts and records, each re-verified on disk by
verify() on every use. A release whose record is absent, unsigned or does not verify is refused; nothing is inferred.

Release C13 (scope: F01 under R0 only, F03 under the C13 traffic budget, F07/F08 under Q01 v3 queue_drain; F04 BLOCKED; F02, F05,
F06, F09 stay C12-validated and are planned under C12 only) additionally needs approved/C13/FIRST-STAGE-ACCEPTANCE.json (the
accepted C13 first-stage report, which d9live.FirstStageValidation binds to the C13 build) before a d9-run case can be planned.
"""
import hashlib, json, os, re

H = os.path.expanduser('~')
N = H + '/day9-ops/nine-family-v1'
LR = N + '/LOCAL-RESEARCH-V1'
TOOLS = LR + '/tools'
APPROVED = LR + '/approved'
ROOTS = H + '/day9-live-roots/LOCAL-RESEARCH-V1'
DEFAULT = 'C12'
SCHEMA_V2 = 'day9.local-research.release.v2'
FSA_SCHEMA = 'day9.local-research.first-stage-acceptance.v1'
REPO_IMAGE = 'registry.example.invalid/retired-project/arena-dependencies/arena-runtime'
EXPORTER = 'day8eng/regress/cp-prep/tools/export_prom_v3.py'
NAME_RE = r'C1[2-9]'

# ---- C12: the frozen release (restated; test_c13_release.py pins every value against the C12 tools that hard-code it)
C12_REV = '970428482ea627741b65b9580209f74c3f7f5b51'
C12 = {
    'name': 'C12', 'revision': C12_REV, 'short': C12_REV[:12], 'build_dir': N + '/build/' + C12_REV[:12],
    'release_record': APPROVED + '/C12/RELEASE.json', 'record_dir': APPROVED + '/C12',
    'q01': {'contract': 'arena.d9.q01.v2', 'schema': 'arena.d9.q01-tolerances.v2', 'path': APPROVED + '/C12/Q01-V2-TOLERANCES.json'},
    'source_manifest': APPROVED + '/C12/SOURCE-MANIFEST-%s.sha256' % C12_REV[:12],
    'preflight': TOOLS + '/lr_image_preflight_c12.py', 'preflight_adoption': APPROVED + '/C12/PREFLIGHT-ADOPTION.json',
    'gate': TOOLS + '/lr_preseed_feasibility.py', 'helpers_dir': TOOLS + '/lr-c12-build/bin', 'gate_helpers_dir': TOOLS + '/lr-preseed-build/bin',
    'first_stage_validation': {'path': ROOTS + '/lr-case-p26/validation/P000002-gate-a-dq-v4.json',
                               'sha256': '7fbd0bacc075b926f34fc6a0b1b8afb0ed8a55afe276f91c0b973102854b0e14'},
    'blocked': None,          # the planner's own BLOCKED table (factory_plan.BLOCKED, unchanged)
    'planned_families': None,  # every family of the planner's FAMILY table (unchanged)
}

# ---- C13: names and paths only; every identity (rev, shas, image) comes from approved/C13/RELEASE.json
C13_FAMILIES = ('F01', 'F03', 'F07', 'F08')
C13_BLOCKED = {
    'F04': 'BLOCKED for C13 (DELEGATED-DECISIONS D7): 0 of 364 PostgreSQL-bound targets feasible under the frozen safety budget; a valid '
           'bounded-wait F04 needs an EFFECT-STANDARD revision (proposals/C13/f04/REPORT.md)',
    'F02': 'C12-validated (lr-case-p22); planned under release C12 only, not in the C13 scope',
    'F05': 'C12-validated (lr-case-p25); planned under release C12 only, not in the C13 scope',
    'F06': 'C12-validated (lr-d2-p04); planned under release C12 only, not in the C13 scope (C13 builds no bad-deploy image)',
    'F09': 'C12-validated (lr-d2-p06); planned under release C12 only, not in the C13 scope',
}
C13_RULE_APPENDIX = (
    '\nC13 (release C13 only; spec "release": "C13"; integrated from the lanes q01, queue, f03, f04 and seal, DELEGATED-DECISIONS '
    'D6-D11): the C13 scope is F01, F03, F07 and F08; F04 is BLOCKED and F02, F05, F06 and F09 are planned under C12 only. P1 is the '
    'C13 preflight lr_image_preflight_c13.py (checks 1-9 with the C13 lr-plan and production binary, check 6 with lr_traffic_budget_c13.py: '
    'the F03 GATE_A retry term is the call-graph worst-case bound, every non-F03 evaluation is the frozen v2.1 one; check 9 a PREREGISTERED '
    'arena.d9.q01.v3 record) and the frozen first-stage check against the accepted C13 first-stage report. P5 is the C13 gate '
    'lr_preseed_feasibility_c13.py with the C13 Go helpers: F9-E/F9-EM/F9-D for F03, F7-EM2/F7-GA/F7-G/F7-BQ/F7-FR/F1-M and, under a '
    'queue_drain record, F7-P3 for F07/F08, and for F01 the F7-B lift B1-B5 (R0: the pinned record is a PREREGISTERED Q01 v3 record '
    'with anchored_recovery F-POD-CRASH and the config pins the C13 release). Every other criterion and the selection order are '
    'unchanged. '
    'P3-D10 (C13 only, HARD, refuse-only; scientific release review MAJOR-2, decision D20): for every stage k (E1, GATE_A, E2) and guard metric m '
    'of the candidate, predicted(k,m) x 1.25 x max(1, rho(k,m)) < ceiling(m), with rho from the versioned table p3_d10_rho.json (pinned by sha256 '
    'in PLAN.json and the selection ledger), and for F07/F08 E2 predicted internal + 1.25 x B_hi x k_c / 30 < 300 (B_hi the F7-G backlog bound '
    'of the target queue, k_c the cold-cache HTTP executions of one consumption of its consumer). The C13 campaign is one finite bundle: '
    'cases_per_family 1, families within F01/F03/F07/F08, at most 4 cases / 8 seeds, and one C13 campaign only; its GO carries the '
    'delegation block and, with F03, the registered F03 first-case acceptance criteria.\n')


class ReleaseError(Exception):
    pass


# ---- C13 delegation (DELEGATED-DECISIONS D1; release review MINOR-3 / MINOR-6)
DELEGATION_NATURE = 'DELEGATED_OPERATOR_AUTHORITY'
DELEGATION = {'path': 'go-inputs/OPERATOR-MESSAGE-C13-DELEGATED-AUTHORIZATION.verbatim.md',
              'sha256': '1ffdb3fe180dadc69b2657a48496f49c97e877c945b5d3b57ff3ad20f5249915'}
DECISIONS_LOG = LR + '/proposals/C13/DELEGATED-DECISIONS.md'
# The delegation authorizes ONE finite C13 bundle: one case per family of the C13 scope, at most 4 cases / 8 seeds.
C13_LIMITS = {'cases_per_family': 1, 'max_cases': 4, 'max_seeds': 8, 'max_campaigns': 1}

# ---- F03 first-case acceptance (scientific release review MAJOR-1, decision D20): registered BEFORE the campaign is signed; the
# planner's sign requires the campaign GO to carry exactly this block when F03 is in the campaign, and
# admission/f03_first_case_acceptance.py checks it, read-only, on the sealed case for the first-pair reviewer.
F03_FIRST_CASE_ACCEPTANCE = {
    'schema': 'day9.c13.f03-first-case-acceptance.v1',
    'source': 'REPORTS-C11/DAY9-C13-RELEASE-REVIEW-SCI.md (cd550811) MAJOR-1; proposals/C13/f03/REPORT.md pre-registered criteria',
    'criteria': [
        'per stage (GATE_A and E2): the measured guard retry_rps maximum <= the signed C13 preflight retry prediction of that stage',
        'per stage (GATE_A and E2): the measured guard internal_http_rps maximum <= the predicted internal of that stage',
        'per stage (GATE_A and E2): the measured retained trace spans maximum <= the predicted trace of that stage',
        'E2: the realised target non-2xx ratio over the Q01 effect window is within [p - 0.05, p + 0.05], p = error_ppm / 1e6',
        'no guard breach in any stage (every GUARD-RESULT outcome EXPERIMENT_EXITED, cleanup verified, no TICK breaching)',
    ],
    'tolerance_non2xx': 0.05,
    'on_failure': ('any failed criterion is recorded; F03 is not LIVE_VALIDATED until the first-pair reviewer decides, F03 is '
                   'RE-BLOCKED for any later campaign, and nothing is refit'),
}


def f03_acceptance_sha256():
    return hashlib.sha256(json.dumps(F03_FIRST_CASE_ACCEPTANCE, sort_keys=True, separators=(',', ':')).encode()).hexdigest()


# ---- P3-D10 (scientific release review MAJOR-2, decision D20): the versioned rho table lives in p3_d10_rho.json (sibling)
P3_D10_FILE = 'p3_d10_rho.json'


def delegation_block(decision_ids, channel, decided_at):
    """The uniform delegation block every C13 GO / adoption record carries (fill-in helper for drafts)."""
    return {'nature': DELEGATION_NATURE, 'delegation': dict(DELEGATION), 'decision_ids': list(decision_ids), 'channel': channel, 'decided_at': decided_at}


def delegation_problems(go, lr=LR, decisions_log=None):
    """Every reason a C13 GO / adoption record does not carry a valid delegation block; [] = valid. The block: nature
    DELEGATED_OPERATOR_AUTHORITY, delegation {path, sha256} = the verbatim operator message (re-hashed), decision_ids (each a D-number
    present in DELEGATED-DECISIONS.md), channel, decided_at (RFC 3339, the actual decision time)."""
    why = []
    if not isinstance(go, dict):
        return ['not a record']
    if go.get('nature') != DELEGATION_NATURE:
        why.append('nature %r is not %s' % (go.get('nature'), DELEGATION_NATURE))
    d = go.get('delegation') or {}
    if d.get('path') != DELEGATION['path'] or d.get('sha256') != DELEGATION['sha256']:
        why.append('delegation %r is not %s' % (d, DELEGATION))
    else:
        p = os.path.join(lr, d['path'])
        if not os.path.isfile(p) or sha(p) != d['sha256']:
            why.append('the delegation message %s is missing or not its sha256' % p)
    ids = go.get('decision_ids')
    if not (isinstance(ids, list) and ids and all(isinstance(x, str) and re.fullmatch(r'D\d+(-correction)?', x) for x in ids)):
        why.append('decision_ids %r is not a non-empty list of D-numbers' % (ids,))
    else:
        log = decisions_log or DECISIONS_LOG
        text = open(log).read() if os.path.isfile(log) else ''
        missing = [x for x in ids if ('| %s |' % x) not in text]
        if missing:
            why.append('decision_ids %s are not in %s' % (missing, log))
    if not (isinstance(go.get('channel'), str) and go['channel'].strip() and not go['channel'].lstrip().startswith('<')):
        why.append('no channel')
    if not (isinstance(go.get('decided_at'), str) and re.fullmatch(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z', go['decided_at'])):
        why.append('decided_at %r is not an RFC 3339 UTC instant (the actual decision time)' % go.get('decided_at'))
    return why


def sha(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def name_of(doc):
    """The release a spec or a campaign names. A spec: "release": "<name>" (absent = C12). A campaign: "release_name" (written only
    for a non-C12 campaign) or, as every campaign signed before C13, "release": <the C12 revision> = C12. Anything else refuses."""
    doc = doc or {}
    if 'release_name' in doc:
        n = doc['release_name']
        if not (isinstance(n, str) and re.fullmatch(NAME_RE, n)):
            raise ReleaseError('release_name %r is not a release name' % (n,))
        return n
    r = doc.get('release')
    if r is None or r == C12_REV:
        return DEFAULT
    if isinstance(r, str) and re.fullmatch(NAME_RE, r):
        return r
    raise ReleaseError('release %r is neither a release name nor the C12 revision (a non-C12 campaign names release_name)' % (r,))


def _file_problem(path, want, what):
    if not isinstance(path, str) or not os.path.isfile(path):
        return '%s %s missing' % (what, path)
    if want is not None and sha(path) != want:
        return '%s %s is not its pinned sha256 %s' % (what, path, str(want)[:12])
    return None


def load(name, approved=APPROVED, build_root=None):
    """The release `name` as a dict (C12: the frozen constants; other: approved/<name>/RELEASE.json, verified). Raises ReleaseError."""
    if name == 'C12':
        return dict(C12)
    if not isinstance(name, str) or not re.fullmatch(NAME_RE, name):
        raise ReleaseError('unknown release %r' % (name,))
    rp = os.path.join(approved, name, 'RELEASE.json')
    if not os.path.isfile(rp):
        raise ReleaseError('release %s has no record %s (an UNSIGNED draft is never used)' % (name, rp))
    rec = json.load(open(rp))
    why = verify_record(rec, name, approved, build_root)
    if why:
        raise ReleaseError('release %s record %s does not verify: %s' % (name, rp, '; '.join(why)[:2000]))
    rev = rec['revision']
    out = {'name': name, 'revision': rev, 'short': rev[:12], 'build_dir': rec['build']['dir'], 'release_record': rp, 'record_sha256': sha(rp),
           'record_dir': os.path.join(approved, name), 'record': rec,
           'q01': {'contract': rec['contracts']['q01'], 'schema': rec['contracts']['q01_tolerances_schema'], 'path': rec['records']['q01']['path']},
           'source_manifest': rec['records']['source_manifest']['path'], 'preflight': rec['factory']['preflight']['path'],
           'preflight_adoption': rec['records']['preflight_adoption']['path'], 'gate': rec['factory']['gate']['path'],
           'helpers_dir': os.path.dirname(rec['helpers']['lr-plan']['path']),
           'gate_helpers_dir': os.path.dirname(rec['helpers']['lr-preseed-go']['path']),
           'helpers': {k: v['path'] for k, v in rec['helpers'].items()},
           'blocked': dict(C13_BLOCKED) if name == 'C13' else {}, 'planned_families': C13_FAMILIES if name == 'C13' else (),
           'rule_appendix': C13_RULE_APPENDIX if name == 'C13' else '',
           'first_stage_validation': first_stage(name, approved, rev)}
    return out


REQUIRED_BINARIES = ('arena-ctl', 'arena-factory-production', 'arena-gate', 'd8lv2-gatea', 'd8lv3-tool', 'nf-diagplan')
REQUIRED_HELPERS = ('lr-plan', 'lr-inspect', 'lr-fsv', 'lr-kafka-feasible', 'lr-preseed-go')


def verify_record(rec, name, approved=APPROVED, build_root=None):
    """Every reason the release record does not describe exact bytes on disk; [] = verifies. Read-only."""
    why = []
    if rec.get('schema') != SCHEMA_V2 or rec.get('release') != name:
        return ['schema %r / release %r is not %s / %s' % (rec.get('schema'), rec.get('release'), SCHEMA_V2, name)]
    if rec.get('status') != 'ADOPTED' or not rec.get('adopted_by') or not rec.get('adoption_go', {}).get('sha256'):
        why.append('the record is not ADOPTED from a GO (status %r)' % rec.get('status'))
    else:
        go = os.path.join(approved, rec['adoption_go'].get('file', ''))
        p = _file_problem(go, rec['adoption_go']['sha256'], 'adoption GO')
        if p:
            why.append(p)
    rev = rec.get('revision') or ''
    if not re.fullmatch(r'[0-9a-f]{40}', rev):
        return why + ['revision %r is not a 40-hex commit' % rev]
    b = rec.get('build') or {}
    if b.get('dir') != (build_root or N + '/build') + '/' + rev[:12] or b.get('double_build') != 'BITIDENTICAL (out-a == out-b)':
        why.append('build dir %r / double build %r' % (b.get('dir'), b.get('double_build')))
    bins = rec.get('binaries') or {}
    if sorted(bins) != sorted(REQUIRED_BINARIES):
        why.append('binaries %s are not %s' % (sorted(bins), list(REQUIRED_BINARIES)))
    for n, s in sorted(bins.items()):
        p = _file_problem(os.path.join(b.get('dir', ''), 'out-a', 'bin', n), s, 'binary')
        if p:
            why.append(p)
    img = rec.get('runtime_image') or {}
    try:
        line = open(os.path.join(b.get('dir', ''), 'image-id.txt')).read().split()
    except OSError:
        line = []
    if img.get('ref') != REPO_IMAGE + ':nf-' + rev[:12] or line != [img.get('digest'), rev] or not str(img.get('digest', '')).startswith('sha256:'):
        why.append('runtime image %r does not match image-id.txt %r of the build' % (img, line))
    for n in REQUIRED_HELPERS:
        h = (rec.get('helpers') or {}).get(n) or {}
        p = _file_problem(h.get('path'), h.get('sha256'), 'helper ' + n)
        if p:
            why.append(p)
    for n, x in sorted((rec.get('factory') or {}).items()):
        p = _file_problem(x.get('path'), x.get('sha256'), 'factory tool ' + n)
        if p:
            why.append(p)
    for k in ('preflight', 'gate', 'traffic_budget'):
        if k not in (rec.get('factory') or {}):
            why.append('factory.%s not pinned' % k)
    c = rec.get('contracts') or {}
    if c.get('q01') != 'arena.d9.q01.v3' or c.get('q01_tolerances_schema') != 'arena.d9.q01-tolerances.v3' or c.get('dq') != 'day9-dq-v4' \
            or c.get('guard') != 'guard_v4_def010':
        why.append('contracts %r are not Q01 v3 / DQ v4 / guard v4' % c)
    for k in ('q01', 'source_manifest', 'preflight_adoption'):
        r = (rec.get('records') or {}).get(k) or {}
        p = _file_problem(r.get('path'), r.get('sha256'), 'record ' + k)
        if p:
            why.append(p)
    q = (rec.get('records') or {}).get('q01') or {}
    if not why and q.get('path'):
        why += q01_problems(json.load(open(q['path'])), c)
    ex = rec.get('exporter') or {}
    p = _file_problem(os.path.join(b.get('dir', ''), 'src', EXPORTER), ex.get('sha256'), 'exporter v3')
    if p or ex.get('path') != EXPORTER:
        why.append(p or 'exporter path %r' % ex.get('path'))
    return why


def q01_problems(q, contracts):
    """A release's Q01 record must be the PREREGISTERED record of the release contract (v3: at least one optional member)."""
    why = []
    if q.get('contract') != contracts.get('q01') or q.get('schema') != contracts.get('q01_tolerances_schema') or q.get('status') != 'PREREGISTERED' \
            or not q.get('preregistered_by') or not q.get('preregistered_at') or q.get('campaign_id') != 'D9_MULTISEED_PILOT_V1':
        why.append('the Q01 record is not a PREREGISTERED %s record of campaign D9_MULTISEED_PILOT_V1 (%s)'
                   % (contracts.get('q01'), {k: q.get(k) for k in ('contract', 'schema', 'status', 'campaign_id')}))
    if contracts.get('q01') == 'arena.d9.q01.v3' and not (q.get('anchored_recovery') or q.get('queue_drain')):
        why.append('a Q01 v3 record carries neither anchored_recovery nor queue_drain')
    return why


def first_stage(name, approved, rev):
    """The accepted first-stage report of release `name` ({path, sha256}) or None: approved/<name>/FIRST-STAGE-ACCEPTANCE.json, written
    from a GO after the release's own d9-gatea first stage (it names the report d9live.FirstStageValidation binds to the build)."""
    p = os.path.join(approved, name, 'FIRST-STAGE-ACCEPTANCE.json')
    if not os.path.isfile(p):
        return None
    a = json.load(open(p))
    r = a.get('first_stage_validation') or {}
    if a.get('schema') != FSA_SCHEMA or a.get('release') != name or a.get('revision') != rev or a.get('status') != 'ACCEPTED' \
            or _file_problem(r.get('path'), r.get('sha256'), 'first-stage report'):
        raise ReleaseError('%s does not name an accepted first-stage report of %s %s' % (p, name, rev[:12]))
    return {'path': r['path'], 'sha256': r['sha256']}


def of_config(cfg, approved=APPROVED, build_root=None):
    """The release a run config belongs to: C12 if its runtime.generator_sha is the C12 revision, else the record under approved/*/
    whose revision it names (verified). Unknown = ReleaseError."""
    rev = ((cfg or {}).get('runtime') or {}).get('generator_sha')
    if rev == C12_REV:
        return load('C12', approved)
    for rp in (sorted(os.listdir(approved)) if os.path.isdir(approved) else []):
        if re.fullmatch(NAME_RE, rp) and rp != 'C12' and os.path.isfile(os.path.join(approved, rp, 'RELEASE.json')):
            try:
                rec = json.load(open(os.path.join(approved, rp, 'RELEASE.json')))
            except ValueError:
                continue
            if rec.get('revision') == rev:
                return load(rp, approved, build_root)
    raise ReleaseError('no adopted release record names revision %r' % (rev,))


if __name__ == '__main__':
    import sys
    if len(sys.argv) == 3 and sys.argv[1] == 'verify':
        try:
            r = load(sys.argv[2])
            print(json.dumps({'release': r['name'], 'revision': r['revision'], 'verdict': 'PASS'}))
            sys.exit(0)
        except ReleaseError as e:
            print(json.dumps({'release': sys.argv[2], 'verdict': 'REFUSED', 'reason': str(e)}))
            sys.exit(4)
    print(__doc__)
    sys.exit(2)
