"""ODYS live remediation loop (odys-live-loop-v1): ONE process per `odys run` episode that runs the real Brain, governance
and, in remediation mode auto, the connector Engine on the episode's live views while the episode runs.

`odys run` (factory/local_env.py execute) starts it before each Factory child, as a sibling of that child (never its
descendant: the child refuses to start with children and counts its descendants at cleanup), in its own session, with its
output in <out>/loop.log; and stops it after the child exited, on every exit path (<out>/STOP-LOOP, then SIGTERM, then
SIGKILL). It never takes <home>/LOCAL.lock or the store's writer lock.

    python3 -I -B apps/odys-cli/live_loop.py --cluster-home H --store S --lane-root R --out O --campaign C --mode auto|observe
        [--poll-s 1] [--cadence-s 15] [--lane-idle-s 180] [--no-models]

What it does:
  1. waits for exactly one NEW episode directory <R>/<episode-id>/ (one created after its start; the lane root is the
     cluster's persistent ARENA_BRAIN_LIVE_DIR, so earlier episodes are there too) and follows it;
  2. per new live view (live_observer.prepare_view: the index line and the file's sha256 verified, else REFUSED; the SHADOW
     models): the Brain in sequence mode (odys_brain.sequence.live_step, in its own process: `live_loop.py brain-step`):
     ONE incident per episode (incident_id keyed on the episode), so the action identity and the approval's decision hash
     stay the same across views. The decision is sealed (written once 0444, its sha256 recorded) BEFORE governance reads it;
  3. governance (factory/governance.py) of every sealed decision, through the cluster's persistent governance state
     <H>/connector/governance (the one governance ledger bound to the connector state <H>/connector/state), with the live
     config <H>/connector/governance-config.json {principal odys-local, live {lane_root R, max_evidence_age_s 120}} and the
     operator connector binding (governance.operator_binding of <H>/connector/state and <H>/connector/config.json);
     govern(decision, trace, live_dir=<R>/<episode-id>). A LOW action is executed once by the Engine; a HIGH action opens
     its approval request (the one approvals root, answered by `odys approve|deny <hash>`) and nobody else polls it: the
     loop re-governs the pending decision every cadence (and at once when the approval appears) until it is APPROVED (then
     executed once), DENIED or EXPIRED (the request's TTL, or the approval budget: incident opened_at + 600 - 180 = + 420 s,
     the loop's bound on onset + backstop - evaluation window; INTERFACES-2; the evaluator, which knows the onset, is
     authoritative for the budget). Re-governing never extends a TTL: a decision
     past its own expires_at or its evidence age is refused by governance, and the next live view's decision (the same
     incident, so the same decision hash) is governed instead. In mode observe (ODYS_REMEDIATION_MODE=observe) the same
     loop runs and nothing is executed; HIGH requests are still recorded. One action per episode: after an execution the
     loop governs nothing more of the episode (the Engine's cap stands behind it). A connector BLOCKED answer (a rollout
     in progress, capacity, STOP, a writer lock) does not end the pursuit: governance releases the verdict (RELEASED) and
     the loop keeps governing the incident's decisions, so the action is submitted again once the block may have cleared
     (governance's RESUBMISSION bounds it: attempts, spacing, the first request's TTL; an approval stays the same one);
  4. writes, under <O>/<episode-id>/, NNNN/{models,brain,OBSERVATION.json} (odys.live-observation.v1, as the observer
     writes it, with the loop's fields added inside brain and governance), LIVE-OBSERVER.jsonl and, once at the end
     (0444), LIVE-LOOP.json (odys.live-loop.v1: the episode's decisions, executions, approvals and the governance ledger
     slice they wrote).

It ends when the lane's views stop (no new view for --lane-idle-s after the first one: LANE_ENDED; no view at all within
--lane-start-s: ERROR:NO_LANE_VIEW), on <O>/STOP-LOOP (STOP_REQUESTED), on
SIGTERM (ERROR:TERMINATED) or when its launcher is gone (reparented: ERROR:ORPHANED), and exits 0 (1 on an error, 2 on a
usage refusal). Before an episode appeared, a stop ends it with nothing written. It never reads the Factory store, the
sealed archive or the evaluator's records: nothing it gives the Brain can carry the injected fault.
"""
import argparse
import hashlib
import json
import os
import re
import signal
import stat
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
BRAIN_APP = os.path.join(REPO, 'apps', 'odys-brain')
SELF = os.path.abspath(__file__)
PY = sys.executable

SCHEMA = 'odys.live-loop.v1'
LIVE_LOOP = 'LIVE-LOOP.json'
STOP_FILE = 'STOP-LOOP'
LOG_FILE = 'loop.log'
PRINCIPAL = 'odys-local'                 # local_env.CONNECTOR_PRINCIPAL: the connector config's principal
CADENCE_S = 15                           # INTERFACES §6: ARENA_BRAIN_LIVE_CADENCE_S
MAX_EVIDENCE_AGE_S = 120                 # the governance live block
# The fixed episode timing (INTERFACES-2; arena episodeharness.FactoryFaultTTL 600 s = detection 120 + HIGH approval TTL 300 +
# evaluation 180). The loop cannot know the onset: it bounds it by the incident's opened_at (opened_at >= onset), so its
# budget opened_at + 420 s is never earlier than the evaluator's onset + 420 s; the evaluator (decision_eval_executed), which
# reads the onset and the journal's backstop, is authoritative: an approval the loop accepts after onset + 420 s earns no credit.
FAULT_BACKSTOP_S, EVALUATION_WINDOW_S = 600, 180
APPROVAL_BUDGET_S = FAULT_BACKSTOP_S - EVALUATION_WINDOW_S   # 420 s after onset; the loop bounds onset by the incident's opened_at
LANE_IDLE_S = 180
# The lane dir exists before the episode's first view (arena-gate creates it before deploy and warm-up): the idle
# timeout counts only once a view has been seen; before that the loop waits at most LANE_START_S (odys run stops it
# with STOP-LOOP when the Factory child ends, long before).
LANE_START_S = 1800
BRAIN_MODE, DATA_STATE = 'SHADOW', 'LIVE'   # the Brain asks SHADOW; the policy mode and the binding decide execution
MODES = ('auto', 'observe')
REMEDIATION_MODE_ENV = 'ODYS_REMEDIATION_MODE'
EPISODE_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}')
NOT_ADVANCED = 4                         # brain-step: the view does not advance the live sequence


def waits_for_effect(failed, approval_request, decision):
    """A RECOMMEND refused only for the time-based effect wait, so it is re-governed until it clears: EFFECT_OBSERVED alone,
    or, for a HIGH action, EFFECT_OBSERVED with the APPROVAL_REQUIRED that follows from it (governance opens the approval
    request only when every other rule passes, so none exists yet). Live cycle F06 (ep-82baef0951ddfa52c1b3): the rollback
    was refused at detection by both, never re-governed, and no approval was ever requested."""
    if (decision.get('outcome') or {}).get('kind') != 'RECOMMEND':
        return False
    return failed == ['EFFECT_OBSERVED'] or (sorted(failed) == ['APPROVAL_REQUIRED', 'EFFECT_OBSERVED'] and not approval_request)


def _iso(t):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(int(t)))


def sha256_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def cluster_paths(home):
    """The per-cluster locations of the loop (INTERFACES §5)."""
    h = os.path.abspath(home)
    c = os.path.join(h, 'connector')
    return {'home': h, 'connector': c, 'connector_state': os.path.join(c, 'state'), 'connector_config': os.path.join(c, 'config.json'),
            'governance_state': os.path.join(c, 'governance'), 'governance_config': os.path.join(c, 'governance-config.json'),
            'lane_root': os.path.join(h, 'live-lane')}


def governance_config(lane_root):
    """The live governance config (a full odys.governance.config.v2; INTERFACES §5 names its principal and live block)."""
    from factory import governance as gv
    return {'schema': gv.CONFIG_SCHEMA, 'principal': PRINCIPAL, 'namespace_template': gv.DEFAULT_CONFIG['namespace_template'],
            'live': {'lane_root': lane_root, 'max_evidence_age_s': MAX_EVIDENCE_AGE_S}}


def write_private(path, obj):
    """`path` replaced atomically, 0600, never through a symlink."""
    tmp = '%s.%d.tmp' % (path, os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'w') as f:
        json.dump(obj, f, indent=1, sort_keys=True)
        f.write('\n')
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def private_dir_problem(d, what):
    try:
        st = os.lstat(d)
    except OSError:
        return '%s %s does not exist' % (what, d)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o022:
        return '%s %s is not a real directory of this user without group/world write' % (what, d)
    return None


def _inside(p, base):
    p, base = os.path.realpath(p), os.path.realpath(base)
    return p == base or p.startswith(base.rstrip(os.sep) + os.sep)


# ------------------------------------------------------------------------------------------------ the Brain step
def brain_step_main(argv):
    """`live_loop.py brain-step`: one live view through odys_brain.sequence.live_step, in its own process (the Brain imports
    nothing of the Factory). Writes <out>/{trace,decision,run}.json (each sealed record once, 0444) and --state-out (the
    live sequence state the next view's step continues). Exit 0; 4 when the view does not advance the sequence; 1 when a
    written record does not validate; 3 on a refusal."""
    ap = argparse.ArgumentParser(prog='live_loop.py brain-step', allow_abbrev=False)
    ap.add_argument('--brainview', required=True)
    ap.add_argument('--sha256', required=True)
    ap.add_argument('--episode-ref', required=True)
    ap.add_argument('--state', help='the live sequence state of the previous step (absent: the episode\'s first view)')
    ap.add_argument('--previous', help='the sealed decision that state names (absent: none yet)')
    ap.add_argument('--scores')
    ap.add_argument('--mode', default=BRAIN_MODE, choices=('OBSERVE', 'SHADOW'))
    ap.add_argument('--data-state', default=DATA_STATE, choices=('LIVE', 'REPLAY', 'SYNTHETIC'))
    ap.add_argument('--out', required=True)
    ap.add_argument('--state-out', required=True)
    a = ap.parse_args(argv)
    if BRAIN_APP not in sys.path:
        sys.path.insert(0, BRAIN_APP)
    import brain as brain_cli  # noqa: E402  (apps/odys-brain/brain.py: emit, check_written, source_git_sha)
    from odys_brain import authority as authority_mod, sequence as seqmod  # noqa: E402
    from odys_brain.common import Refused  # noqa: E402
    from odys_brain.decide import decide  # noqa: E402
    from odys_brain.view import load_scores, load_view  # noqa: E402
    try:
        if os.path.lexists(a.state_out) or os.path.lexists(os.path.join(a.out, 'decision.json')):
            raise Refused('%s or %s exists: a step is written once' % (a.state_out, a.out))
        view, prov = load_view(a.brainview, expected_sha256=a.sha256)
        scores, notes = load_scores(a.scores) if a.scores else ([], [])
        if a.state:
            with open(a.state) as f:
                state = json.load(f)
        else:
            state = seqmod.new_live_state(a.episode_ref, a.mode, a.data_state)
        if (state.get('episode_ref'), state.get('mode'), state.get('data_state')) != (a.episode_ref, a.mode, a.data_state):
            raise Refused('the live sequence state is of another episode, mode or data state')
        previous = None
        if a.previous:
            with open(a.previous) as f:
                previous = json.load(f)
        r = seqmod.live_step(view, prov, state, previous, decide, scores=scores, source_git_sha=brain_cli.source_git_sha(),
                             authority=authority_mod.default())
    except Refused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    if r is None:
        print(json.dumps({'advanced': False, 'reason': 'the view does not advance the live sequence'}))
        return NOT_ADVANCED
    d, t, side, st = r
    side['score_notes'] = notes
    brain_cli.emit(a.out, d, t, side)                        # the trace, then the decision: each written once, 0444
    brain_cli.write_once(a.state_out, st)
    probs = brain_cli.check_written(a.out)
    print(json.dumps({'decision_id': d['decision_id'], 'incident_id': d['incident']['incident_id'],
                      'outcome': d['outcome']['kind'], 'sequence_index': (d.get('sequence') or {}).get('index'),
                      'valid': not probs, 'problems': probs[:5]}))
    return 0 if not probs else 1


# ------------------------------------------------------------------------------------------------ the loop
class Loop:
    """One episode's live loop. clock, sleep, binding (a governance.ConnectorBinding) and brain (argv, log) -> (rc, wall)
    are injectable for tests; production uses the wall clock, governance.operator_binding and a Brain-step process."""

    def __init__(self, a, clock=time.time, sleep=time.sleep, binding=None, brain=None, env=None, out=sys.stdout):
        import live_observer as lo
        from factory import governance as gv
        from factory.connector import approvals as appr, engine as eng, executor as ex, policy as pol
        self.lo, self.gv, self.appr, self.eng, self.ex, self.pol = lo, gv, appr, eng, ex, pol
        self.a, self.clock, self.sleep, self.binding, self.stdout = a, clock, sleep, binding, out
        self.brain = brain or lo.run
        self.env = dict(os.environ if env is None else env)
        self.env[REMEDIATION_MODE_ENV] = a.mode
        self.paths = cluster_paths(a.cluster_home)
        self.lane, self.out = os.path.abspath(a.lane_root), os.path.abspath(a.out)
        self.terminated = False
        self.ppid = os.getppid()            # `odys run`: a loop whose launcher is gone (reparented) stops by itself
        self.gov = None
        self.ep = self.live = self.epout = None
        self.decisions, self.executions, self.approvals = [], [], {}
        self.pending, self.closed, self.latest_for, self.executed = None, {}, {}, None
        # a RECOMMEND refused only by EFFECT_OBSERVED (time-based: it clears by itself) is re-governed until its own
        # expires_at, so a valid recommendation is not lost when later views grade the evidence lower (live smoke F03)
        self.waiting = None
        self.state_path = self.prev_path = None
        self.incident_id = None
        self.ledger_before = None

    def say(self, *x):
        print('live_loop:', *x, file=self.stdout, flush=True)

    def orphaned(self):
        return os.getppid() != self.ppid

    def stop_requested(self):
        return self.terminated or self.orphaned() or os.path.lexists(os.path.join(self.out, STOP_FILE))

    # ---- setup
    def usage_problem(self):
        a = self.a
        if a.mode not in MODES:
            return '--mode must be one of %s' % (MODES,)
        for p, what in ((a.cluster_home, '--cluster-home'), (a.store, '--store'), (a.lane_root, '--lane-root'), (a.out, '--out')):
            if not os.path.isabs(p):
                return '%s must be an absolute path' % what
        why = private_dir_problem(self.lane, 'the lane root')
        if why:
            return why
        for base, what in ((self.lane, 'the lane root'), (a.store, 'the store'), (REPO, 'this repository')):
            if _inside(self.out, base):
                return '--out %s lies inside %s' % (self.out, what)
        return None

    def wait_for_episode(self, initial):
        """The one new episode directory of the lane root, or None when asked to stop first. More than one: refused."""
        while True:
            names = sorted(n for n in os.listdir(self.lane) if n not in initial)
            new = [n for n in names if os.path.isdir(os.path.join(self.lane, n)) and not os.path.islink(os.path.join(self.lane, n))]
            if len(new) > 1:
                raise RuntimeError('MORE_THAN_ONE_EPISODE: %s appeared under %s after the loop started' % (new, self.lane))
            if new:
                return new[0]
            if self.stop_requested():
                return None
            self.sleep(self.a.poll_s)

    def open_governance(self):
        gv = self.gv
        cfg = governance_config(self.lane)
        write_private(self.paths['governance_config'], cfg)
        binding = self.binding or gv.operator_binding(self.paths['connector_state'], self.paths['connector_config'])
        self.binding = binding
        self.gov = gv.Governor(self.paths['governance_state'], cfg, clock=self.clock, connector=binding, env=self.env)
        e = self.gov.ledger.entries
        self.ledger_before = (e[-1]['seq'] if e else 0, self.gov.ledger.head)
        ccfg, _, _ = self.eng.load_config_bound(binding.config_path)
        self.audit_dir = (ccfg or {}).get('intervention_audit_dir') or os.path.join(binding.state_dir, 'interventions')

    # ---- governance
    def proposal_hash(self, dec, act):
        """The decision hash (approvals.decision_hash) the selected action of `dec` is proposed under."""
        doc = self.gov.policy()[0]
        if doc is None:
            return None
        try:
            req = self.gv.brain_request(dec, act, 'OBSERVE', self.clock(), self.gov.cfg, doc)
            return self.appr.decision_hash(req) if req.get('target') else None
        except Exception:  # noqa: BLE001 - an unmappable action has no hash; governance states why
            return None

    def tier(self, act):
        doc = self.gov.policy()[0]
        pa = self.pol.action(doc, act['kind']) if doc and act else None
        return pa['tier'] if pa else None

    def entry(self, seq, dec, view_sha, verdict, tier, executed, h, again):
        # decision_sha256: the sealed decision's content seal, the digest its governance verdict binds (the file's own
        # digest is OBSERVATION.json's brain.sealed.sha256)
        e = {'seq': seq, 'decision_id': dec.get('decision_id'), 'decision_sha256': (dec.get('seal') or {}).get('content_sha256'),
             'decision_hash': h,
             'view_sha256': view_sha, 'verdict': verdict, 'tier': tier, 'executed': executed}
        if again:
            e['re_governed'] = True
        self.decisions.append(e)

    def govern(self, seq, dec, tr, dsha, view_sha, again=False):
        """Govern one sealed decision (or re-govern it): the OBSERVATION governance fields."""
        gv = self.gv
        act = gv.selected_action(dec)
        h = self.proposal_hash(dec, act) if act else None
        tier = self.tier(act) if act else None
        if self.executed is not None or (h and h in self.closed):
            why = ('ONE_ACTION_PER_EPISODE: decision %s of this episode was executed; nothing more is governed' % self.executed
                   if self.executed is not None else 'APPROVAL_%s: the approval of decision hash %s was answered %s; the '
                   'action is no longer pursued in this episode' % (self.closed[h], h, self.closed[h]))
            self.entry(seq, dec, view_sha, 'NOT_GOVERNED', tier, False, h, again)
            return {'result': 'NOT_GOVERNED', 'reason': why, 'executed': False, 'decision_hash': h}
        if h:
            self.latest_for[h] = (seq, dec, tr, dsha, view_sha)
        try:
            g = self.gov.govern(dec, tr, live_dir=self.live)
        except Exception as e:  # noqa: BLE001 - recorded, never raised past the episode
            self.entry(seq, dec, view_sha, 'REFUSED_UNGOVERNABLE', tier, False, h, again)
            return {'result': 'REFUSED_UNGOVERNABLE', 'error': type(e).__name__, 'detail': str(e)[:300], 'executed': False,
                    'decision_hash': h}
        v, c = g['verdict'], g.get('connector') if isinstance(g.get('connector'), dict) else None
        executed = bool(c and c.get('executed') and c.get('mode') == gv.LIVE_MODE)
        ar = v.get('approval_request') or {}
        failed = [r['rule'] for r in v.get('refusals') or []]
        label = v['result']
        if label == 'REFUSED' and failed == ['APPROVAL_REQUIRED'] and ar.get('status') == 'PENDING_APPROVAL':
            label = 'PENDING_APPROVAL'
        self.entry(seq, dec, view_sha, label, tier, executed, v.get('decision_hash') or h, again)
        rec = self.lo.governance_record(g, executed=executed)
        rec.update(decision_hash=v.get('decision_hash'), tier=tier, ledger_seq=(v.get('ledger') or {}).get('seq'),
                   verdict_sha256=v.get('content_sha256'), approval_request=ar or None, re_governed=again,
                   connector=None if c is None else {k: c.get(k) for k in ('mode', 'status', 'final_outcome', 'reasons',
                                                                         'executed', 'executed_now', 'decision_hash')})
        hh = v.get('decision_hash') or h
        if hh and ar and hh not in self.approvals:
            self.approvals[hh] = {'decision_hash': hh, 'requested_at': self.requested_at(hh), 'answer': None,
                                  'answered_at': None, 'expires_at': ar.get('expires_at')}
        if hh and hh in self.approvals and self.approvals[hh]['answer'] is None and v['result'] != 'ALLOWED' \
                and ar.get('status') in ('PENDING_APPROVAL', 'APPROVED'):
            self.pending = hh
            self.approvals[hh]['last_governed'] = self.clock()
        if v['result'] == 'ALLOWED' and hh in self.approvals and self.approvals[hh]['answer'] is None:
            self.answer(hh, 'APPROVED', self.answered_at(hh))
        elif ar.get('status') == 'DENIED' and hh in self.approvals and self.approvals[hh]['answer'] is None:
            self.answer(hh, 'DENIED', self.answered_at(hh))
        if c is not None and c.get('released'):
            # the connector BLOCKED it and governance released the verdict (RELEASED): the action is still pursued, and the
            # next decision of the incident is governed and submitted again once the block may have cleared
            self.closed.pop(hh, None)
            self.say('connector BLOCKED %s (%s): released, attempt %d of %d' % (
                (hh or '')[:16], ','.join(c.get('reasons') or []), c['released']['attempt'], c['released']['max_attempts']))
        if executed:
            self.executed = dec.get('decision_id')
            self.executions.append(self.execution(dec, v, c))
            self.waiting = None
        elif v['result'] == 'REFUSED' and waits_for_effect(failed, ar, dec):
            try:
                exp = self.gv.ts(dec['expires_at'])
            except (KeyError, TypeError, ValueError):
                exp = None
            self.waiting = {'args': (seq, dec, tr, dsha, view_sha), 'last': self.clock(), 'expires': exp}
        elif self.waiting is not None and self.waiting['args'][1].get('decision_id') == dec.get('decision_id'):
            self.waiting = None          # re-governed and refused for another reason, or allowed: no longer waiting
        return rec

    def requested_at(self, h):
        try:
            hist = self.gov.approvals.history(h)
        except self.appr.ApprovalRefused:
            return None
        return hist[-1]['request'].get('requested_at') if hist else None

    def answered_at(self, h):
        try:
            hist = self.gov.approvals.history(h)
        except self.appr.ApprovalRefused:
            return None
        d = hist[-1].get('decision') if hist else None
        return d.get('decided_at') if d else None

    def answer(self, h, answer, at, why=None):
        a = self.approvals[h]
        a.update(answer=answer, answered_at=at)
        if why:
            a['expired_by'] = why
        a.pop('last_governed', None)
        self.closed[h] = answer
        if self.pending == h:
            self.pending = None
        self.say('approval %s %s at %s%s' % (h[:16], answer, at, ' (%s)' % why if why else ''))

    def execution(self, dec, v, c):
        """The executions[] entry of an executed verdict, from the intervention audit the executor wrote (under the connector
        decision_id the verdict's request carried: attempt n of a released action is '<id>:a<n>')."""
        did = (v.get('connector_request') or {}).get('decision_id') or self.gv.request_decision_id(dec)
        d = os.path.join(self.audit_dir, re.sub(r'[^A-Za-z0-9._-]', '_', did))
        pre, outcome = os.path.join(d, self.ex.PRE_INTERVENTION), os.path.join(d, self.ex.INTERVENTION_OUTCOME)
        rec = {}
        try:
            with open(outcome) as f:
                rec = json.load(f)
        except (OSError, ValueError):
            pass
        req = v.get('connector_request') or {}
        return {'decision_id': dec.get('decision_id'), 'connector_decision_id': did,
                'action': (req.get('action') or {}).get('type'), 'target': req.get('target'),
                'pre_intervention_sha256': sha256_file(pre) if os.path.isfile(pre) else None,
                'outcome': rec.get('outcome') or (c or {}).get('final_outcome'), 'started_at': rec.get('started_at'),
                'finished_at': rec.get('finished_at'), 'connector_status': (c or {}).get('status'),
                'connector_final_outcome': (c or {}).get('final_outcome')}

    WAIT_REGOVERN_S = 5

    def pursue_waiting(self):
        """A recommendation refused only by EFFECT_OBSERVED: re-governed every WAIT_REGOVERN_S until it is allowed (and
        executed), refused for another reason, or its decision expires (expires_at, the decision's own validity)."""
        w = self.waiting
        if w is None or self.executed is not None:
            return
        now = self.clock()
        if w['expires'] is not None and now >= w['expires']:
            self.say('waiting recommendation %s expired before its effect wait ended' % w['args'][1].get('decision_id'))
            self.waiting = None
            return
        if now - w['last'] >= self.WAIT_REGOVERN_S:
            w['last'] = now
            g = self.govern(*w['args'], again=True)
            self.say('re-governed waiting recommendation %s: %s' % (w['args'][1].get('decision_id'), g.get('result')))

    def pursue(self):
        """The pending HIGH approval: answered DENIED, EXPIRED (its request TTL or the approval budget), or re-governed at
        once when it was approved and every cadence while it waits. Also a recommendation waiting for its effect."""
        self.pursue_waiting()
        h = self.pending
        if h is None:
            return
        a, now = self.approvals[h], self.clock()
        try:
            hist = self.gov.approvals.history(h)
        except self.appr.ApprovalRefused as e:
            self.say('approvals unavailable: %s' % e)
            return
        cur = hist[-1] if hist else None
        dec = (cur or {}).get('decision')
        req = (cur or {}).get('request') or {}
        ts = self.gv.ts
        budget = None if self.opened_at is None else self.opened_at + APPROVAL_BUDGET_S
        if dec and dec.get('verdict') == 'DENIED':
            return self.answer(h, 'DENIED', dec.get('decided_at'))
        approved = bool(dec and dec.get('verdict') == 'APPROVED')
        if approved and budget is not None and ts(dec['decided_at']) > budget:
            return self.answer(h, 'EXPIRED', _iso(budget), 'APPROVAL_BUDGET')
        if not approved:
            try:
                req_exp = ts(req['expires_at'])
            except (KeyError, TypeError, ValueError):
                req_exp = None
            if req_exp is not None and now >= req_exp and (budget is None or req_exp <= budget):
                return self.answer(h, 'EXPIRED', req['expires_at'], 'REQUEST_TTL')
            if budget is not None and now >= budget:
                return self.answer(h, 'EXPIRED', _iso(budget), 'APPROVAL_BUDGET')
        due = now - a.get('last_governed', 0) >= self.a.cadence_s
        if (approved and not a.get('seen_approved')) or due:
            a['seen_approved'] = approved
            seq, d, tr, dsha, vsha = self.latest_for[h]
            g = self.govern(seq, d, tr, dsha, vsha, again=True)
            if self.pending == h:
                a['last_governed'] = now
            self.say('re-governed %s (decision %s): %s' % (h[:16], d.get('decision_id'), g.get('result')))

    @property
    def opened_at(self):
        if not self.state_path:
            return None
        try:
            with open(self.state_path) as f:
                return json.load(f).get('opened_at')
        except (OSError, ValueError):
            return None

    # ---- one view
    def process(self, line):
        lo, seq = self.lo, line['seq']
        rec, view, used_sha, scores = lo.prepare_view(self.live, line, self.epout, self.ep, models=not self.a.no_models,
                                                      now=self.clock())
        if view is None:
            return rec
        d = os.path.join(self.epout, '%04d' % seq)
        bout, sout = os.path.join(d, 'brain'), os.path.join(d, 'brain-state.json')
        argv = [PY, '-I', '-B', SELF, 'brain-step', '--brainview', view, '--sha256', used_sha, '--episode-ref', self.ep,
                '--mode', BRAIN_MODE, '--data-state', DATA_STATE, '--out', bout, '--state-out', sout]
        if self.state_path:
            argv += ['--state', self.state_path]
        if self.prev_path:
            argv += ['--previous', self.prev_path]
        if scores:
            argv += ['--scores', scores]
        rc, wall = self.brain(argv, os.path.join(d, 'brain.log'))
        rec['brain'] = {'rc': rc, 'wall_s': wall}
        dp, tp = os.path.join(bout, 'decision.json'), os.path.join(bout, 'trace.json')
        if rc == NOT_ADVANCED:
            rec.update(status='SKIPPED_STALE', refusal='the view does not advance the live sequence (its end is not after '
                                                       'the previous decision\'s cutoff)')
        elif rc != 0 or not os.path.isfile(dp) or not os.path.isfile(sout):
            rec['status'] = 'BRAIN_FAILED'
        else:
            # sealed before governance: the decision is the file written once (0444); governance gets its parsed bytes
            dsha, mode = sha256_file(dp), stat.S_IMODE(os.lstat(dp).st_mode)
            with open(dp, 'rb') as f:
                raw = f.read()
            if hashlib.sha256(raw).hexdigest() != dsha or mode & 0o222:
                rec['status'] = 'BRAIN_FAILED'
                rec['brain']['error'] = 'the decision is not a sealed write-once file'
            else:
                dec = json.loads(raw.decode('utf-8'))
                with open(tp) as f:
                    tr = json.load(f)
                self.state_path = sout
                if dec.get('sequence') is not None:
                    self.prev_path = dp
                    self.incident_id = dec['incident']['incident_id']
                rec['brain'].update(lo.brain_record(dec, dp))
                rec['brain'].update(incident_id=dec['incident']['incident_id'],
                                    sequence_index=(dec.get('sequence') or {}).get('index'),
                                    sealed={'file': os.path.relpath(dp, self.epout), 'sha256': dsha, 'mode': '%04o' % mode},
                                    decided_at=dec.get('decided_at'), expires_at=dec.get('expires_at'))
                if dec['outcome']['kind'] == 'NO_ACTION_NEEDED':
                    self.waiting = None      # the symptoms resolved: a waiting recommendation is moot
                rec['governance'] = self.govern(seq, dec, tr, dsha, used_sha)
        rec['timing']['finished_at'] = _iso(self.clock())
        lo.write_once(os.path.join(d, 'OBSERVATION.json'), rec)
        return rec

    def log(self, rec):
        p = os.path.join(self.epout, '%04d' % rec['seq'], 'OBSERVATION.json')
        cad = ((rec.get('models') or {}).get('cadence') or {}).get('status')
        with open(os.path.join(self.epout, self.lo.LOG), 'a') as f:
            f.write(json.dumps({'seq': rec['seq'], 'status': rec['status'], 'observation': os.path.relpath(p, self.epout),
                                'sha256': sha256_file(p), 'cadence': cad}, sort_keys=True) + '\n')
        self.say('%s %04d %s %s %s' % (self.ep, rec['seq'], rec['status'], (rec.get('brain') or {}).get('outcome'),
                                       (rec.get('governance') or {}).get('result')))

    def skipped(self, line, why):
        d = os.path.join(self.epout, '%04d' % line['seq'])
        os.makedirs(d, mode=0o750)
        rec = {'schema': self.lo.SCHEMA, 'episode_ref': self.ep, 'seq': line['seq'], 'data_state': 'LIVE',
               'window': line.get('window'), 'view': {'file': line.get('file'), 'sha256': line.get('sha256')},
               'status': 'SKIPPED_STALE', 'refusal': why, 'timing': self.lo.timing(line, self.clock(), self.lo.DEFAULT_MAX_LAG_S)}
        self.lo.write_once(os.path.join(d, 'OBSERVATION.json'), rec)
        return rec

    def follow(self):
        """Process the episode's views until the lane ends or a stop is asked: (ended_reason)."""
        lo, done, last = self.lo, 0, self.clock()
        while True:
            if self.stop_requested():
                for line in lo.index_lines(self.live)[done:]:
                    if isinstance(line, dict) and isinstance(line.get('seq'), int) and not line.get('_malformed'):
                        self.log(self.skipped(line, 'not processed: the loop was stopped before it could be'))
                return 'ERROR:TERMINATED' if self.terminated else 'ERROR:ORPHANED' if self.orphaned() else 'STOP_REQUESTED'
            lines = lo.index_lines(self.live)
            new = lines[done:]
            for i, line in enumerate(new):
                if not isinstance(line, dict) or not isinstance(line.get('seq'), int) or line.get('_malformed'):
                    line = {'seq': done + 1, '_malformed': True}
                newest = new[-1].get('seq') if isinstance(new[-1], dict) else None
                if i < len(new) - 1 and not line.get('_malformed') and isinstance(newest, int):
                    rec = lo.skip_stale(self.epout, line, self.ep, newest, self.clock(), lo.DEFAULT_MAX_LAG_S)
                else:
                    rec = self.process(line)
                self.log(rec)
                done += 1
                last = self.clock()
            self.pursue()
            if done and self.clock() - last > self.a.lane_idle_s:
                return 'LANE_ENDED'
            if not done and self.clock() - last > self.a.lane_start_s:
                return 'ERROR:NO_LANE_VIEW'
            self.sleep(self.a.poll_s)

    def summary(self, started_at, ended_reason):
        e = self.gov.ledger.entries if self.gov else []
        after = (e[-1]['seq'] if e else 0, self.gov.ledger.head if self.gov else None)
        before = self.ledger_before or (None, None)
        approvals = []
        for h, x in self.approvals.items():
            if x['answer'] is None:          # the episode ended unanswered: no longer pursued, no credit
                x.update(answer='EXPIRED', answered_at=_iso(self.clock()), expired_by='LOOP_ENDED')
            approvals.append({k: v for k, v in x.items() if k not in ('last_governed', 'seen_approved')})
        return {'schema': SCHEMA, 'episode_id': self.ep, 'namespace': 'arena-%s' % self.ep.lower(), 'mode': self.a.mode,
                'campaign_id': self.a.campaign, 'started_at': started_at, 'ended_at': _iso(self.clock()),
                'ended_reason': ended_reason, 'governance_state': self.paths['governance_state'],
                'ledger': {'from_seq': None if before[0] is None else before[0] + 1, 'to_seq': after[0],
                           'head_sha256_before': before[1], 'head_sha256_after': after[1]},
                'connector_state': getattr(self.binding, 'state_dir', None), 'intervention_audit_dir': getattr(self, 'audit_dir', None),
                'approvals_root': self.gov.approvals.root if self.gov else None, 'incident_id': self.incident_id,
                'lane_dir': self.live, 'cadence_s': self.a.cadence_s, 'decisions': self.decisions,
                'executions': self.executions, 'approvals': approvals}

    def run(self):
        """The loop: 0 when it ended normally (LANE_ENDED, STOP_REQUESTED, or no episode before the stop), 1 on an error."""
        initial = set(os.listdir(self.lane))
        started_at = _iso(self.clock())
        os.makedirs(self.out, mode=0o750, exist_ok=True)
        self.say('started (mode %s, lane root %s, campaign %s)' % (self.a.mode, self.lane, self.a.campaign))
        ended, rc = None, 0
        try:
            self.ep = self.wait_for_episode(initial)
            if self.ep is None:
                self.say('no episode appeared under %s before the stop: nothing to record' % self.lane)
                return 0
            if not EPISODE_RE.fullmatch(self.ep):
                raise RuntimeError('EPISODE_DIR_NAME: %r is not an episode id' % self.ep)
            self.live, self.epout = os.path.join(self.lane, self.ep), os.path.join(self.out, self.ep)
            os.makedirs(self.epout, mode=0o750)            # new: one output per episode, never reused
            self.say('following %s -> %s' % (self.live, self.epout))
            self.open_governance()
            ended = self.follow()
        except Exception as e:  # noqa: BLE001 - recorded in LIVE-LOOP.json when the episode is known
            ended, rc = 'ERROR:%s: %s' % (type(e).__name__, str(e)[:300]), 1
            self.say(ended)
        finally:
            try:
                if self.epout and os.path.isdir(self.epout):
                    s = self.summary(started_at, ended or 'ERROR:INTERRUPTED')
                    self.lo.write_once(os.path.join(self.epout, LIVE_LOOP), s)
                    self.say('%s written: %d decisions, %d executions, %d approvals, ended %s' % (
                        LIVE_LOOP, len(s['decisions']), len(s['executions']), len(s['approvals']), s['ended_reason']))
            finally:
                if self.gov is not None:
                    self.gov.close()
        return rc if not (ended or '').startswith('ERROR') else 1


def parser():
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--cluster-home', required=True)
    ap.add_argument('--store', required=True, help='the cluster store (never read or written; --out must lie outside it)')
    ap.add_argument('--lane-root', required=True)
    ap.add_argument('--out', required=True)
    ap.add_argument('--campaign', required=True)
    ap.add_argument('--mode', required=True, choices=MODES)
    ap.add_argument('--poll-s', type=float, default=1.0)
    ap.add_argument('--cadence-s', type=float, default=CADENCE_S)
    ap.add_argument('--lane-idle-s', type=float, default=LANE_IDLE_S)
    ap.add_argument('--lane-start-s', type=float, default=LANE_START_S)
    ap.add_argument('--no-models', action='store_true')
    return ap


def main(argv=None, install_signals=False, **kw):
    """kw: Loop's injectables (tests). install_signals: SIGTERM ends the loop at its next step (ERROR:TERMINATED), with
    LIVE-LOOP.json written; set by the command line only."""
    argv = sys.argv[1:] if argv is None else argv
    if argv[:1] == ['brain-step']:
        return brain_step_main(argv[1:])
    for p in (REPO, HERE):
        if p not in sys.path:
            sys.path.insert(0, p)
    a = parser().parse_args(argv)
    loop = Loop(a, **kw)
    why = loop.usage_problem()
    if why:
        print('live_loop: %s' % why, file=sys.stderr)
        return 2

    def on_term(signum, frame):
        loop.terminated = True
    if install_signals:
        signal.signal(signal.SIGTERM, on_term)
    return loop.run()


if __name__ == '__main__':
    sys.exit(main(install_signals=True))
