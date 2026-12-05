"""Tests of apps/odys-demo/replay_compare.py on SYNTHETIC post-seal directories. No lab store or recorded output is read.

    python3 -I -B apps/odys-demo/test_replay_compare.py

The comparison must accept differences that only provenance explains (another commit, another time, another directory)
and must not accept anything else: a score, a verdict, a decision or an evaluation that changed, a reference that points
to another record, an input that is not the same, a file or a leaf that exists on one side only.

The fixture is a miniature of the real layout (the names and shapes of its leaves are those of real records): every
record has its own seal, references name the seal, the id or the file digest of another record, the governance ledger is
a hash chain of JSON lines, and one step leaves a log.
"""
import contextlib
import copy
import hashlib
import io
import json
import os
import re
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import replay_compare as rc  # noqa: E402


def _h(text):
    return hashlib.sha256(text.encode()).hexdigest()


EP = 'ep-synthetic'
VIEW = json.dumps({'fixture': 'SYNTHETIC', 'series': [1, 2, 3]}, sort_keys=True)
VIEW_SHA = _h(VIEW)                           # the digest of the Brain view of the fixture: an input
KEY = _h('restart deployment/svc-000')        # an idempotency key: a function of the action, whoever computes it
CUTOFF = '2026-11-19T13:13:19.302Z'           # logical time: the instant a decision looks at, the same in every replay
RUN = 'run/%s/' % EP
SEQ, DEC, TRACE, DRUN = (RUN + 'brain/' + x for x in ('sequence.json', 'd000/decision.json', 'd000/trace.json', 'd000/run.json'))
EV, INTAKE, ACCESS = (RUN + 'eval-seq/' + x for x in ('SEQUENCE-EVALUATION.json', 'INTAKE.json', 'TRUTH-ACCESS.jsonl'))
VERDICT, CONNECTOR = RUN + 'governance-seq/d000/VERDICT.json', RUN + 'governance-seq/d000/CONNECTOR.json'
M4, M5, FEATURE = RUN + 'models/scores/sc-1_M4.json', RUN + 'models/scores/sc-1_M5-D01.json', RUN + 'models/features/ft-1.json'
LEDGER, AUDIT = 'run/_governance/GOVERNANCE-LEDGER.jsonl', 'run/_governance/connector/observe/state/AUDIT.jsonl'
SUMMARY, EVALUATOR = 'run/SUMMARY.brain.json', 'run/evaluator/SUMMARY.json'
CARD, CAMPAIGN = RUN + 'SCORECARD.json', 'run/CAMPAIGN-SCORECARD.json'


def tree(root, commit, at, digest):
    """A minimal post-seal directory as one commit would have written it. `digest` stands for everything a seal takes from
    who produced a record and when: every seal, every derived id and every file digest of the tree follows from it. A
    commit that starts with 'a' is the first processing (it asks to be a blind candidate); any other is a replay."""
    first = commit[0] == 'a'
    seal = lambda what: _h('%s %s' % (digest, what))        # noqa: E731
    ts = 1763656200.5 if first else 1763706300.25
    dec, trace = 'dec-' + seal('decision id')[:24], 'tr-' + seal('trace id')[:24]
    m4, m5 = seal('score M4'), seal('score M5-D01')
    view = os.path.join(root, 'evidence', 'brain', EP + '.brainview.json')

    def put(rel, doc, lines=False):
        text = ''.join(json.dumps(x, sort_keys=True) + '\n' for x in doc) if lines else json.dumps(doc, sort_keys=True)
        p = os.path.join(root, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as f:
            f.write(text)
        return _h(text)

    put('evidence/brain/%s.brainview.json' % EP, json.loads(VIEW))
    put('evidence/brain/BRAIN-INDEX.json', {'episodes': [{'episode_id': EP, 'brainview_sha256': VIEW_SHA, 'file': EP + '.brainview.json'}]})

    score = {'score_id': 'sc:%s:svc-000:w000:M4' % EP, 'stream': {'stream_id': 'M4'}, 'status': 'SCORED', 'score': 0.25, 'verdict': 'NOT_ANOMALOUS',
             'not_scoreable': None, 'threshold': {'defined': True, 'value': 0.5}, 'produced_at': at,
             'runtime': {'started_at': at, 'duration_ms': 1.5 if first else 2.25},
             'binding': {'brainview_sha256': VIEW_SHA, 'episode_ref': EP, 'subject': {'id': 'svc-000'},
                         'window': {'from': '2026-11-19T13:12:53Z', 'to': '2026-11-19T13:13:08Z'}},
             'feature_record': {'feature_record_id': 'fr:%s:svc-000:w000:M4' % EP, 'content_sha256': seal('feature')}, 'seal': {'content_sha256': m4}}
    put(M4, score)
    put(M5, dict(copy.deepcopy(score), score_id='sc:%s:svc-000:w000:M5-D01' % EP, stream={'stream_id': 'M5-D01'}, status='NOT_SCOREABLE', score=None,
                 verdict=None, not_scoreable={'reason': 'GOLDEN_VECTOR_PARITY_UNVERIFIED'}, seal={'content_sha256': m5}))
    put(FEATURE, {'feature_record_id': 'fr:%s:svc-000:w000:M4' % EP, 'values': [1.0], 'source': {'sha256': VIEW_SHA, 'episode_ref': EP},
                  'provenance': {'produced_at': at, 'source_git_sha': commit}, 'seal': {'content_sha256': seal('feature')}})
    put(RUN + 'models/observability.json', {'produced_at': at, 'provenance': {'source_git_sha': commit}, 'runtime_ms': {'total': 10.0 if first else 12.5},
                                            'records': {'scores': 2},
                                            # the M5 gate state of a recording made before the shadow adoption (replay_campaign.m5_gate_state)
                                            'streams': {sid: {'parity': 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'status_counts': {'SCORED': 0, 'NOT_SCOREABLE': 1}}
                                                        for sid in ('M5-D01', 'M5-D02')}})

    decision_file = put(DEC, {
        'schema': 'odys.decision.v2', 'decision_id': dec, 'brain': {'source_git_sha': commit}, 'data_cutoff': CUTOFF,
        'outcome': {'kind': 'RECOMMEND', 'selected_action_id': 'a-restart-svc-000'},
        'candidate_actions': [{'action_id': 'a-restart-svc-000', 'kind': 'restart', 'target': 'deployment/svc-000', 'idempotency_key': KEY}],
        'incident': {'episode_ref': EP, 'incident_id': 'inc-1'},
        'inputs': {'brainview_sha256': VIEW_SHA, 'score_sha256s': [m4, m5], 'feature_record_sha256s': [], 'truth_accessed': False},
        'evidence': [{'evidence_id': 'ev-001', 'kind': 'MODEL_SCORE', 'source_sha256': m4}],
        'investigation': {'trace_id': trace, 'trace_sha256': seal('trace')},
        'sequence': {'index': 0, 'previous_decision_sha256': None, 'changes': {'action_before': None, 'action_after': KEY}},
        'seal': {'content_sha256': seal('decision')}})
    trace_file = put(TRACE, {
        'trace_id': trace, 'decision_id': dec, 'started_at': CUTOFF, 'budget': {'read_only': True},
        'rounds': [{'round': 1, 'queries': [
            {'query_id': 'q-1', 'kind': 'METRIC_RANGE', 'target': 'service:svc-000', 'result_sha256': _h('metric range of svc-000')},
            {'query_id': 'q-2', 'kind': 'MODEL_SCORE_LOOKUP', 'target': 'scores:2', 'result_sha256': seal('score lookup')}]}],
        'seal': {'content_sha256': seal('trace')}})
    put(DRUN, {'decision_id': dec, 'wall_s': 2.0 if first else 3.5, 'investigation_wall_s': 0.5 if first else 0.75,
               'inputs_opened': [[view, 'brainview'], [os.path.join(root, M4), 'score'], [os.path.join(root, M5), 'score']],
               'provenance': {'path': view, 'brainview_sha256': VIEW_SHA}})
    put(RUN + 'brain/run.json', {'wall_s': 60.0 if first else 99.0, 'max_rss_mib': 100.5 if first else 120.25, 'final_reason': 'SYMPTOMS_RESOLVED'})
    sequence_file = put(SEQ, {
        'brain': {'source_git_sha': commit}, 'brainview_sha256': VIEW_SHA, 'episode_ref': EP, 'incident_id': 'inc-1',
        'decisions': [{'index': 0, 'decision_id': dec, 'decision_sha256': seal('decision'), 'trace_sha256': seal('trace'), 'outcome': 'RECOMMEND',
                       'leading_hypothesis_id': 'h-error-rate', 'selected_action_key': KEY, 'data_cutoff': CUTOFF}],
        'seal': {'content_sha256': seal('sequence')}})
    with open(os.path.join(root, RUN + 'brain.log'), 'w') as f:
        f.write('d000 %s RECOMMEND after %.1f s\n' % (dec, 2.0 if first else 3.5))

    ledger_1, ledger_2, audit_1, audit_2 = (seal(x) for x in ('ledger line 1', 'ledger line 2', 'audit line 1', 'audit line 2'))
    request = {'decision_id': 'gov:' + dec, 'evidence_ref': 'odys.decision.v2:sha256:' + seal('decision'), 'idempotency_key': 'idem-act-' + KEY}
    verdict = {'decision_id': dec, 'decision_sha256': seal('decision'), 'result': 'ALLOWED', 'evaluated_at': CUTOFF,
               'action': {'action_id': 'a-restart-svc-000', 'idempotency_key': KEY},
               'rules': [{'rule': 'ACTION_DEDUP', 'result': 'PASS', 'detail': 'deduplicated: restart on deployment/svc-000 (idempotency_key %s) was already '
                          'ALLOWED by decision %s (ledger seq 1, 30 s ago): one action, not 2' % (KEY[:16], dec)}],
               'connector_request': request, 'ledger': {'seq': 1, 'sha256': ledger_1}, 'content_sha256': seal('verdict')}
    put(VERDICT, verdict)
    put(CONNECTOR, {'connector_audit_head': audit_2, 'response_sha256': seal('connector response'), 'final_outcome': 'OBSERVED', 'executed': False})
    put(RUN + 'governance-seq/SEQUENCE-GOVERNANCE.json', {
        'episode_ref': EP, 'decisions': [{'index': 0, 'decision_id': dec, 'decision_sha256': seal('decision'), 'verdict_sha256': seal('verdict'),
                                          'result': 'ALLOWED', 'ledger': {'seq': 1, 'sha256': ledger_1}}],
        'ledger_head': ledger_2, 'sequence_sha256': seal('sequence'), 'content_sha256': seal('sequence governance')})
    put(LEDGER, [{'seq': 1, 'kind': 'VERDICT', 'at': CUTOFF, 'decision_id': dec, 'prev': '0' * 64, 'sha256': ledger_1,
                  'verdict': {'decision_id': dec, 'result': 'ALLOWED', 'content_sha256': seal('verdict')}},
                 {'seq': 2, 'kind': 'CONNECTOR', 'at': CUTOFF, 'decision_id': dec, 'prev': ledger_1, 'sha256': ledger_2,
                  'connector': {'connector_audit_head': audit_2, 'response_sha256': seal('connector response')}, 'verdict_ref': {'seq': 1, 'sha256': ledger_1}}],
        lines=True)
    open(os.path.join(root, 'run', '_governance', 'GOVERNANCE.lock'), 'w').close()
    put(AUDIT, [{'seq': 1, 'kind': 'REQUEST', 'at': CUTOFF, 'decision_id': 'gov:' + dec, 'prev': '0' * 64, 'request': request,
                 'request_sha256': seal('connector request'), 'sha256': audit_1},
                {'seq': 2, 'kind': 'RESPONSE', 'at': CUTOFF, 'decision_id': 'gov:' + dec, 'prev': audit_1, 'sha256': audit_2,
                 'response': {'decision_id': 'gov:' + dec, 'request_sha256': seal('connector request'), 'final_outcome': 'OBSERVED',
                              'evidence_refs': [{'kind': 'decision', 'ref': request['evidence_ref']}]}}], lines=True)

    access = {'at': at, 'at_ts': ts, 'decision_file_sha256': decision_file, 'episode_id': EP, 'reader': 'decision_eval'}
    put(INTAKE, {'episode_id': EP, 'sequence_content_sha256': seal('sequence'), 'sequence_file_sha256': sequence_file, 'sealed_at': at, 'sealed_at_ts': ts,
                 'decisions': [{'index': 0, 'decision_id': dec, 'decision_content_sha256': seal('decision'), 'decision_file_sha256': decision_file,
                                'trace_content_sha256': seal('trace'), 'trace_file_sha256': trace_file}],
                 'content_sha256': seal('intake')})
    put(ACCESS, [access], lines=True)
    put(EV, {'episode_id': EP, 'outcome': 'PARTIAL', 'sequence': {'sealed_at': at, 'content_sha256': seal('sequence'), 'brain': {'source_git_sha': commit}},
             'decisions': [{'index': 0, 'decision_id': dec, 'declared_seal': seal('decision'), 'verdict': 'PARTIAL', 'future_information': {'used_scores': {
                 m4: {'status': 'USED', 'reason': None}, m5: {'status': 'FUTURE', 'reason': 'its window ends after the cutoff'}}}}],
             'truth_access': access, 'sealed_before_truth': True, 'content_sha256': seal('evaluation')})
    put(CARD, {'schema': 'odys.episode-scorecard.v1', 'episode_id': EP, 'outcome': 'PARTIAL', 'detection': {'verdict': 'DETECTED_DURING_FAULT'},
               'evaluation_sha256': seal('evaluation'), 'content_sha256': seal('scorecard')})
    put(CAMPAIGN, {'schema': 'odys.campaign-scorecard.v1', 'outcome': {'PARTIAL': 1}, 'blinding': {'NON_BLIND': 1},
                   'episodes': [{'episode_id': EP, 'scorecard_sha256': seal('scorecard')}], 'content_sha256': seal('campaign scorecard')})
    # the first processing of a fresh campaign pack asks to be a blind candidate; a replay by a later commit does not
    put(EVALUATOR, {'blinding': {'NON_BLIND': 1}, 'blinding_requested': 'BLIND_CANDIDATE' if first else 'NON_BLIND', 'source_git_sha': commit,
                    'dirty_tree': False, 'executor_factory_calls_total': 0,
                    'evaluation': {'evaluated': 1, 'campaign_scorecard': os.path.join(root, 'run', 'CAMPAIGN-SCORECARD.json')}})
    put(SUMMARY, {'source_git_sha': commit, 'dirty_tree': False, 'episodes': [{
        'episode_id': EP, 'n_decisions': 1, 'final_reason': 'SYMPTOMS_RESOLVED', 'incident_id': 'inc-1', 'scores_used': 2, 'contract_problems': [],
        'brainview_sha256': VIEW_SHA, 'sequence_sha256': seal('sequence'), 'brain_wall_s': 60.0 if first else 99.0, 'models_wall_s': 5.0 if first else 6.5,
        'decisions': [{'index': 0, 'outcome': 'RECOMMEND', 'leading': 'h-error-rate', 'action_key': KEY, 'data_cutoff': CUTOFF}],
        'models_summary': {'produced_at': at, 'source_git_sha': commit,
                           'streams': {'M4': {'status_counts': {'SCORED': 1}}, 'M5-D01': {'status_counts': {'NOT_SCOREABLE': 1}}}}}]})


def read(root, rel):
    """The document at rel: a JSON value, or the list of the JSON lines of a .jsonl file."""
    with open(os.path.join(root, rel)) as f:
        return [json.loads(x) for x in f if x.strip()] if rel.endswith('.jsonl') else json.load(f)


def write(root, rel, doc):
    p = os.path.join(root, rel)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, 'w') as f:
        f.write(''.join(json.dumps(x, sort_keys=True) + '\n' for x in doc) if rel.endswith('.jsonl') else json.dumps(doc, sort_keys=True))


def rename(old, new, where=lambda d: d):
    """An edit that moves a leaf (or a subtree) to another name, in the object `where` finds."""
    def change(doc):
        where(doc)[new] = where(doc).pop(old)
    return change


class Fixture(unittest.TestCase):
    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='replaycmp-'))
        self.a, self.b = os.path.join(self.d, 'recorded'), os.path.join(self.d, 'replay')
        self.fresh()

    def tearDown(self):
        shutil.rmtree(self.d)

    def fresh(self):
        for side in (self.a, self.b):
            shutil.rmtree(side, ignore_errors=True)
        tree(self.a, 'a' * 40, '2026-11-19T13:26:53Z', 'a1' * 32)
        tree(self.b, 'b' * 40, '2026-11-20T03:21:53Z', 'b2' * 32)

    def edit(self, rel, change, side=None):
        """Change one document of the replay (or of the side given)."""
        doc = read(side or self.b, rel)
        change(doc)
        write(side or self.b, rel, doc)

    def both(self, rel, change):
        for side in (self.a, self.b):
            self.edit(rel, change, side)

    def verdict(self):
        out = rc.compare(self.a, self.b)
        return out['verdict'], out

    def main(self, argv):
        """The exit status of the tool as a command; what it printed is kept in self.printed."""
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed):
            code = rc.main(argv)
        self.printed = printed.getvalue()
        return code

    def seal(self, what, side=None):
        """The seal the fixture gave a record on one side (the replay unless said)."""
        return _h('%s %s' % ('a1' * 32 if side == self.a else 'b2' * 32, what))

    def differs(self, name):
        v, out = self.verdict()
        self.assertEqual(v, 'CONTENT_DIFFERS', '%s: %s' % (name, out['unexplained'][:3] or out['missing'][:3]))
        self.assertGreaterEqual(out['unexplained_count'], 1)
        return out

    def each(self, cases, check=None):
        """cases = {name: [(rel, change, 'replay' | 'recorded' | 'both'), ...]}: each alone, on a fresh pair of trees."""
        for name, edits in cases.items():
            with self.subTest(name):
                self.fresh()
                for rel, change, side in edits:
                    self.both(rel, change) if side == 'both' else self.edit(rel, change, self.a if side == 'recorded' else self.b)
                (check or self.differs)(name)


class Compare(Fixture):
    def test_another_commit_time_and_directory_is_still_the_same_content(self):
        v, out = self.verdict()
        self.assertEqual(v, 'CONTENT_REPRODUCED', out['unexplained'])
        self.assertEqual((out['evidence_files'], out['score_records'], out['produced_by']), (2, 2, {'recorded': 'a' * 40, 'replay': 'b' * 40}))
        self.assertGreater(sum(out['provenance_differences'].values()), 8, 'the fixture does differ in provenance')
        self.assertEqual(out['input_differences'], {'blinding_requested': {'recorded': 'BLIND_CANDIDATE', 'replay': 'NON_BLIND', 'file': 'run/evaluator/SUMMARY.json'}},
                         'an operator-side request passed differently is named, and is neither content nor provenance')
        self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b]), 0)
        self.assertRegex(self.printed, r'^CONTENT_REPRODUCED: evidence files 2 .*unexplained 0; missing 0\n')
        for line in ('operator-side request differs (not content): blinding_requested recorded BLIND_CANDIDATE, replay NON_BLIND',
                     '%s: 1 decisions, ' % EP, 'NOT COMPARED *.log: 1 file(s)'):
            self.assertIn(line, self.printed)
        self.assertEqual(len(re.findall(r'(?m)^  accepted +\d+  ', self.printed)), len(rc.RULES), 'the report names every rule that accepted something')

    def test_every_change_of_content_is_caught(self):
        decision = lambda d: d['decisions'][0]         # noqa: E731
        cases = {
            'a score value': (M4, lambda d: d.update(score=0.2500001)),
            'a verdict': (M4, lambda d: d.update(verdict='ANOMALOUS')),
            'an abstention that became a score': (M5, lambda d: d.update(status='SCORED', score=0.1, verdict='NO_THRESHOLD', not_scoreable=None)),
            'a refusal reason': (M5, lambda d: d.update(not_scoreable={'reason': 'BUNDLE_TRUST_FAILED'})),
            'a decision outcome': (SEQ, lambda d: decision(d).update(outcome='NO_ACTION_NEEDED')),
            'a decision cutoff': (SEQ, lambda d: decision(d).update(data_cutoff='2026-11-19T13:13:49.302Z')),
            'an evaluation outcome': (EV, lambda d: d.update(outcome='PASS')),
            'what the evaluator says about a used score': (EV, lambda d: [v.update(status='FUTURE', reason='x') for v in decision(d)['future_information']['used_scores'].values()]),
            'the scorecard of the evaluator': (CARD, lambda d: d.update(detection={'verdict': 'NOT_DETECTED'})),
            'the campaign scorecard': (CAMPAIGN, lambda d: d.update(outcome={'PASS': 1})),
            'a text that changed beyond its identifiers': (VERDICT, lambda d: d['rules'][0].update(detail=d['rules'][0]['detail'].replace('deduplicated', 'escalated'))),
            'the decisions of the summary': (SUMMARY, lambda d: d['episodes'][0]['decisions'][0].update(action_key='other')),
            'the model status counts': (SUMMARY, lambda d: d['episodes'][0]['models_summary']['streams']['M4'].update(status_counts={'SCORED': 2})),
            'a record count': (RUN + 'models/observability.json', lambda d: d['records'].update(scores=3)),
            'the evaluator\'s own blinding label': (EVALUATOR, lambda d: d.update(blinding={'BLIND': 1})),
            'a replay made from a dirty tree': (EVALUATOR, lambda d: d.update(dirty_tree=True)),
            'an executor call': (EVALUATOR, lambda d: d.update(executor_factory_calls_total=1)),
            'a field of the run summary outside the named ones': (SUMMARY, lambda d: d['episodes'][0].update(view={'used': '15s'})),
            # a name that looks like provenance does not excuse a value that is content
            'an action id that names another target': (DEC, lambda d: d['candidate_actions'][0].update(action_id='a-restart-svc-001')),
            'the digest of an input': (DEC, lambda d: d['inputs'].update(brainview_sha256='c3' * 32)),
            'a time field that holds no time': (EV, lambda d: d['sequence'].update(sealed_at='never')),
            'a duration that became a text': (RUN + 'brain/run.json', lambda d: d.update(wall_s='fast')),
            'an opened input that names another file': (DRUN, lambda d: d['inputs_opened'][1].__setitem__(0, d['inputs_opened'][1][0].replace('sc-1_M4', 'sc-9_M4'))),
            'a decision id of another kind': (SEQ, lambda d: decision(d).update(decision_id='none')),
        }
        flags = {'the decisions of the summary': 'decisions', 'the model status counts': 'model_status_counts'}

        def check(name):
            out = self.differs(name)
            self.assertEqual([k for k, same in out['episodes'][0]['same'].items() if not same], [flags[name]] if name in flags else [],
                             'the per-episode line names exactly what differs in the summary')

        self.each({name: [(rel, change, 'replay')] for name, (rel, change) in cases.items()}, check)
        self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b]), 1)

    def test_evidence_must_be_byte_identical(self):
        with open(os.path.join(self.b, 'evidence', 'brain', EP + '.brainview.json'), 'a') as f:
            f.write(' ')
        self.assertEqual(self.verdict()[0], 'CONTENT_DIFFERS')

    def test_a_file_on_one_side_only_is_incomplete_never_reproduced(self):
        os.remove(os.path.join(self.b, EV))
        v, out = self.verdict()
        self.assertEqual((v, len(out['missing'])), ('INCOMPLETE', 1))
        self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b]), 3)
        shutil.rmtree(os.path.join(self.b, 'run'))
        self.assertEqual(self.verdict()[0], 'INCOMPLETE')

    def test_a_missing_scorecard_is_incomplete(self):
        os.remove(os.path.join(self.b, CARD))
        v, out = self.verdict()
        self.assertEqual((v, out['missing']), ('INCOMPLETE', ['replay lacks ' + CARD]))
        shutil.rmtree(os.path.join(self.b, RUN + 'eval-seq'))
        self.assertEqual(self.verdict()[1]['missing'], ['replay lacks ' + CARD, 'replay lacks %seval-seq/ (3 files)' % RUN],
                         'a directory one side lacks is named once')

    def test_a_file_only_the_replay_wrote_is_incomplete_too(self):
        write(self.b, 'run/evaluator/EXTRA.json', {'overall': {'PASS': 1}})
        v, out = self.verdict()
        self.assertEqual((v, out['missing']), ('INCOMPLETE', ['recorded lacks run/evaluator/EXTRA.json']))

    def test_a_score_record_missing_on_one_side_is_caught(self):
        """A score record is a file like any other: one side lacking it is INCOMPLETE (it was CONTENT_DIFFERS while score records
        were paired by stream, subject and window instead of by file)."""
        os.remove(os.path.join(self.b, M4))
        v, out = self.verdict()
        self.assertEqual((v, out['missing']), ('INCOMPLETE', ['replay lacks %s' % M4]))
        self.assertGreaterEqual(out['unexplained_count'], 1, 'and what named that record now names nothing')

    def test_the_report_is_write_once(self):
        out = os.path.join(self.d, 'cmp.json')
        self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b, '--out', out]), 0)
        with open(out, 'rb') as f:
            first = f.read()
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b, '--out', out]), 2)        # refused before anything is compared
            self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b, '--out', os.path.join(rc.__file__, '..', 'x.json')]), 2)
        self.assertIn('exists: a new path is required', err.getvalue())
        self.assertIn('inside this repository', err.getvalue())
        with open(out, 'rb') as f:
            self.assertEqual(f.read(), first)


class Review(Fixture):
    """Finding F7 of the independent review: each of these was CONTENT_REPRODUCED."""

    def test_1_a_digest_that_is_a_function_of_content_names_another_thing(self):
        other = _h('restart deployment/svc-001')
        self.each({
            'selected_action_key': [(SEQ, lambda d: d['decisions'][0].update(selected_action_key=other), 'replay')],
            'idempotency_key': [(DEC, lambda d: d['candidate_actions'][0].update(idempotency_key=other), 'replay')],
            'action_after': [(DEC, lambda d: d['sequence']['changes'].update(action_after=other), 'replay')],
            'action_before': [(DEC, lambda d: d['sequence']['changes'].update(action_before=_h('scale deployment/svc-000')), 'recorded'),
                              (DEC, lambda d: d['sequence']['changes'].update(action_before=other), 'replay')],
        })

    def test_2_a_number_quoted_in_a_text_is_not_an_identifier(self):
        said = lambda x: 'anomaly score %s below threshold' % x        # noqa: E731
        self.each({
            'a text leaf of the evaluation': [(EV, lambda d: d.update(reason=said('0.250000000000')), 'recorded'), (EV, lambda d: d.update(reason=said('0.990000000000')), 'replay')],
            'the parity text of a score record': [(M5, lambda d: d['not_scoreable'].update(parity=said('0.250000000000')), 'recorded'),
                                                  (M5, lambda d: d['not_scoreable'].update(parity=said('0.990000000000')), 'replay')],
            'a text that may quote identifiers': [(VERDICT, lambda d: d['rules'][0].update(detail=d['rules'][0]['detail'] + ' at 0.250000000000'), 'recorded'),
                                                  (VERDICT, lambda d: d['rules'][0].update(detail=d['rules'][0]['detail'] + ' at 0.990000000000'), 'replay')],
        })

    def test_3_what_is_said_of_two_used_scores_may_not_be_swapped(self):
        def swap(d):
            used = d['decisions'][0]['future_information']['used_scores']
            (ka, va), (kb, vb) = sorted(used.items())
            used[ka], used[kb] = vb, va
        self.each({'USED and FUTURE swapped between the two scores of a decision': [(EV, swap, 'replay')]})

    def test_4_the_ledgers_are_compared_line_by_line(self):
        self.each({
            'a verdict of the governance ledger': [(LEDGER, lambda d: d[0]['verdict'].update(result='REFUSED'), 'replay')],
            'the governance ledger has one more line': [(LEDGER, lambda d: d.append(dict(d[1], seq=3)), 'replay')],
            'who read the truth': [(ACCESS, lambda d: d[0].update(reader='brain'), 'replay')],
            'a second truth access': [(ACCESS, lambda d: d.append(dict(d[0])), 'replay')],
            'the outcome the connector answered': [(AUDIT, lambda d: d[1]['response'].update(final_outcome='EXECUTED'), 'replay')],
        })

    def test_5_a_file_on_one_side_only_is_incomplete_wherever_it_is(self):
        def incomplete(name):
            v, out = self.verdict()
            self.assertEqual(v, 'INCOMPLETE', name)
            self.assertEqual(len(out['missing']), 1, out['missing'])
            self.assertEqual(self.main(['--recorded', self.a, '--replay', self.b]), 3)

        gone = lambda rel: (lambda: os.remove(os.path.join(self.b, rel)))        # noqa: E731
        cases = {
            'a governance verdict only the replay wrote': lambda: write(self.b, RUN + 'governance-seq/d001/VERDICT.json', {'result': 'ALLOWED'}),
            'an evidence file only the replay has': lambda: write(self.b, 'evidence/brain/ep-other.brainview.json', {'fixture': 'SYNTHETIC'}),
            'an evidence file only the recorded side has': lambda: write(self.a, 'evidence/evaluator/SCENARIOS.json', {'scenarios': []}),
            'a ledger only the replay wrote': lambda: write(self.b, RUN + 'eval-seq/OTHER.jsonl', [{'reader': 'x'}]),
            'a score record the replay lacks': gone(M4),
            'a feature record the replay lacks': gone(FEATURE),
            'a log the replay lacks': gone(RUN + 'brain.log'),
            'a scorecard only the replay wrote': lambda: write(self.b, 'run/ep-other/SCORECARD.json', {'outcome': 'PASS'}),
        }
        for name, arrange in cases.items():
            with self.subTest(name):
                self.fresh()
                arrange()
                incomplete(name)

    def test_6_no_episode_compared_is_never_reproduced(self):
        none = lambda d: d.update(episodes=[])        # noqa: E731

        def never(name):
            v, out = self.verdict()
            self.assertIn(v, ('CONTENT_DIFFERS', 'INCOMPLETE'), name)
            self.assertEqual(out['episodes'], [])
            self.assertNotEqual(self.main(['--recorded', self.a, '--replay', self.b]), 0)

        self.each({'no episode in either summary, and an evaluation differs': [(SUMMARY, none, 'both'), (EV, lambda d: d.update(outcome='PASS'), 'replay')],
                   'no episode in either summary, and nothing else differs': [(SUMMARY, none, 'both')]}, never)

    def test_7_a_score_record_is_compared_leaf_by_leaf(self):
        self.each({
            'a score bound to another input view': [(M4, lambda d: d['binding'].update(brainview_sha256='c3' * 32), 'replay')],
            'a score bound to another episode': [(M4, lambda d: d['binding'].update(episode_ref='ep-other'), 'replay')],
            'the threshold of a score': [(M4, lambda d: d['threshold'].update(value=0.75), 'replay')],
            'the feature record a score was computed from': [(M4, lambda d: d['feature_record'].update(content_sha256='c3' * 32), 'replay')],
            'the values of a feature record': [(FEATURE, lambda d: d.update(values=[2.0]), 'replay')],
        })

    def test_8_a_decision_that_names_another_sealed_episode(self):
        self.each({
            'two episode ids that differ only inside a hex run': [(SEQ, lambda d: d['decisions'][0].update(incident={'episode_ref': 'ep-' + 'a' * 20}), 'recorded'),
                                                                  (SEQ, lambda d: d['decisions'][0].update(incident={'episode_ref': 'ep-' + 'b' * 20}), 'replay')],
            'the episode of the evidence pack against another': [(DEC, lambda d: d['incident'].update(episode_ref='ep-' + 'b' * 20), 'replay')],
        })

    def test_9_leaves_are_strict(self):
        self.each({
            'an empty list recorded, the key absent in the replay': [(DEC, lambda d: d['inputs'].pop('feature_record_sha256s'), 'replay')],
            'an empty object in the replay, the key absent in the recorded': [(DEC, lambda d: d['inputs'].update(rejected_scores={}), 'replay')],
            'an empty list against an empty object': [(DEC, lambda d: d['inputs'].update(feature_record_sha256s={}), 'replay')],
            'an empty list against null': [(DEC, lambda d: d['inputs'].update(feature_record_sha256s=None), 'replay')],
            'false against 0': [(EVALUATOR, lambda d: d.update(dirty_tree=0), 'replay')],
            'true against 1': [(TRACE, lambda d: d['budget'].update(read_only=1), 'replay')],
            '1 against 1.0': [(DEC, lambda d: d['sequence'].update(index=0.0), 'replay')],
            'a list that is one element longer': [(FEATURE, lambda d: d['values'].append(1.0), 'replay')],
            'null against the text null': [(M4, lambda d: d.update(not_scoreable='None'), 'replay')],
        })

    def test_the_reviewers_own_reproduction(self):
        """The cases of the review's own script, with its edits as it wrote them (its two helpers close their files here)."""
        def ed(root, rel, f, new=False):
            p = os.path.join(root, rel)
            d = {}
            if not new:
                with open(p) as fh:
                    d = json.load(fh)
            f(d)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'w') as fh:
                json.dump(d, fh)

        def wr(root, rel, text):
            p = os.path.join(root, rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'w') as fh:
                fh.write(text)

        h, E = _h, EP
        seq, ev, sc = 'run/%s/brain/sequence.json' % E, 'run/%s/eval-seq/SEQUENCE-EVALUATION.json' % E, 'run/%s/models/scores/sc-1_M4.json' % E
        cases = {
            'another action target (selected_action_key)': lambda a, b: [ed(r, seq, lambda d: d['decisions'][0].update(selected_action_key=h(x))) for r, x in ((a, 'svc-000'), (b, 'svc-001'))],
            'a score quoted in a text leaf': lambda a, b: [ed(r, ev, lambda d: d.update(reason='anomaly score %s below threshold' % x)) for r, x in ((a, '0.250000000000'), (b, '0.990000000000'))],
            'USED/FUTURE swapped between two scores': lambda a, b: [ed(r, ev, lambda d: d.update(used_scores={h('M4' + r): {'status': x}, h('M5' + r): {'status': y}})) for r, x, y in ((a, 'USED', 'FUTURE'), (b, 'FUTURE', 'USED'))],
            'the governance ledger differs': lambda a, b: [wr(r, 'run/_governance/GOVERNANCE-LEDGER.jsonl', json.dumps({'verdict': x}) + '\n') for r, x in ((a, 'REFUSED'), (b, 'ALLOWED'))],
            'a governance verdict only the replay wrote': lambda a, b: ed(b, 'run/%s/governance-seq/d001/VERDICT.json' % E, lambda d: d.update(result='ALLOWED'), new=True),
            'no episode in either summary, every record differs': lambda a, b: [ed(r, 'run/SUMMARY.brain.json', lambda d: d.update(episodes=[])) for r in (a, b)] + [ed(b, ev, lambda d: d.update(outcome='PASS'))],
            'a score bound to another input view': lambda a, b: [ed(r, sc, lambda d: d['binding'].update(brainview_sha256=x)) for r, x in ((a, VIEW_SHA), (b, 'c3' * 32))],
            'a decision naming another sealed episode': lambda a, b: [ed(r, seq, lambda d: d['decisions'][0].update(incident={'episode_ref': 'ep-' + x * 20})) for r, x in ((a, 'a'), (b, 'b'))],
            'control: an evaluation outcome differs': lambda a, b: ed(b, ev, lambda d: d.update(outcome='PASS')),
        }
        for name, f in cases.items():
            with self.subTest(name):
                self.fresh()
                f(self.a, self.b)
                self.assertIn(self.verdict()[0], ('CONTENT_DIFFERS', 'INCOMPLETE'), name)


class Rules(Fixture):
    """Every rule that accepts a difference needs BOTH a leaf name (and place) and a value shape: the very difference the
    fixture carries is refused under another name, and a value of another shape is refused under the right name."""

    def cases(self):
        query = lambda d: d['rounds'][0]['queries'][1]        # noqa: E731
        opened = lambda d: d['inputs_opened'][1]              # noqa: E731
        return {
            'own identity': {
                'wrong name: a seal under another key': [(SEQ, rename('seal', 'stamp'), 'both')],
                'wrong place: the id of a decision in a record that is not the decision': [(DEC, rename('decision_id', 'decision_ref'), 'both')],
                'wrong shape: a seal that is no digest': [(SEQ, lambda d: d['seal'].update(content_sha256='unsealed'), 'replay')],
                'wrong shape: a seal of another length': [(SEQ, lambda d: d['seal'].update(content_sha256='b2' * 20), 'replay')],
                'wrong shape: an id of another kind': [(DEC, lambda d: d.update(decision_id='tr-' + 'b2' * 12), 'replay')],
            },
            'reference': {
                'wrong value: the seal of another record of the replay': [(SEQ, lambda d: d['decisions'][0].update(trace_sha256=self.seal('decision')), 'replay')],
                'wrong value: a digest of nothing': [(INTAKE, lambda d: d['decisions'][0].update(decision_file_sha256='c3' * 32), 'replay')],
                'wrong value: the two scores of a decision in the other order': [(DEC, lambda d: d['inputs']['score_sha256s'].reverse(), 'replay')],
                'wrong value: the id of nothing': [(TRACE, lambda d: d.update(decision_id='dec-' + 'c3' * 12), 'replay')],
                'wrong value: the record of the recorded side, not its own': [(SEQ, lambda d: d['decisions'][0].update(decision_sha256=self.seal('decision', self.a)), 'replay')],
                'wrong value: the previous line of another chain': [(LEDGER, lambda d: d[1].update(prev=self.seal('audit line 1')), 'replay')],
                'wrong shape: no text': [(SEQ, lambda d: d['decisions'][0].update(decision_sha256=7), 'replay')],
            },
            'producing commit': {
                'wrong name': [(EVALUATOR, rename('source_git_sha', 'built_from'), 'both')],
                'wrong value: a third commit': [(FEATURE, lambda d: d['provenance'].update(source_git_sha='c' * 40), 'replay')],
                'wrong shape: an abbreviated commit': [(FEATURE, lambda d: d['provenance'].update(source_git_sha='b' * 12), 'replay')],
            },
            'production time': {
                'wrong name': [(M4, rename('produced_at', 'decided_at'), 'both')],
                'wrong place: the logical start of a trace': [(TRACE, lambda d: d.update(started_at='2026-11-20T03:21:53Z'), 'replay')],
                'wrong place: the logical time of a ledger line': [(LEDGER, lambda d: d[0].update(at='2026-11-20T03:21:53Z'), 'replay')],
                'wrong place: an access time outside a truth access': [(EV, rename('truth_access', 'last_access'), 'both')],
                'wrong shape: no instant': [(M4, lambda d: d.update(produced_at='yesterday'), 'replay')],
                'wrong shape: an epoch number': [(M4, lambda d: d['runtime'].update(started_at=1763706300), 'replay')],
            },
            'production epoch': {
                'wrong name': [(INTAKE, rename('sealed_at_ts', 'sealed_epoch'), 'both')],
                'wrong shape: a text': [(INTAKE, lambda d: d.update(sealed_at_ts='1763706300.25'), 'replay')],
                'wrong shape: a truth value': [(ACCESS, lambda d: d[0].update(at_ts=True), 'replay')],
            },
            'duration or size': {
                'wrong name': [(RUN + 'brain/run.json', rename('wall_s', 'budget_s'), 'both')],
                'wrong place: a duration outside the runtime of a record': [(M4, rename('runtime', 'limits'), 'both')],
                'wrong shape: a text': [(RUN + 'brain/run.json', lambda d: d.update(max_rss_mib='large'), 'replay')],
                'wrong shape: a negative number': [(DRUN, lambda d: d.update(investigation_wall_s=-1.0), 'replay')],
                'wrong shape: a truth value': [(RUN + 'models/observability.json', lambda d: d['runtime_ms'].update(total=True), 'replay')],
            },
            'path under the output root': {
                'wrong name': [(DRUN, rename('inputs_opened', 'outputs'), 'both')],
                'wrong place: a path outside the provenance of a record': [(DRUN, rename('provenance', 'origin'), 'both')],
                'wrong shape: another file below the root': [(DRUN, lambda d: opened(d).__setitem__(0, opened(d)[0].replace('sc-1_M4', 'sc-1_M5-D01')), 'replay')],
                'wrong shape: a file of the recorded tree': [(DRUN, lambda d: opened(d).__setitem__(0, opened(d)[0].replace(self.b, self.a)), 'replay')],
                'wrong shape: a path outside both trees': [(EVALUATOR, lambda d: d['evaluation'].update(campaign_scorecard='/tmp/CAMPAIGN-SCORECARD.json'), 'replay')],
            },
            'score lookup digest': {
                'wrong name': [(TRACE, lambda d: rename('result_sha256', 'answer_sha256')(query(d)), 'both')],
                'wrong place: the result of a query over the evidence': [(TRACE, lambda d: d['rounds'][0]['queries'][0].update(result_sha256='c3' * 32), 'replay')],
                'wrong place: a lookup of another kind': [(TRACE, lambda d: query(d).update(kind='TRACE_LOOKUP'), 'both')],
                'wrong shape: no digest': [(TRACE, lambda d: query(d).update(result_sha256='none'), 'replay')],
            },
            'quoted identities': {
                'wrong name': [(VERDICT, lambda d: rename('detail', 'note')(d['rules'][0]), 'both')],
                'wrong place: a detail outside the rules': [(VERDICT, rename('rules', 'notes'), 'both')],
                'wrong value: the id of nothing': [(VERDICT, lambda d: d['rules'][0].update(detail=d['rules'][0]['detail'].replace(d['decision_id'], 'dec-' + 'c3' * 12)), 'replay')],
                'wrong value: another idempotency key': [(VERDICT, lambda d: d['rules'][0].update(detail=d['rules'][0]['detail'].replace(KEY[:16], 'f' * 16)), 'replay')],
                'wrong value: the seal of another record': [(VERDICT, lambda d: d['connector_request'].update(evidence_ref='odys.decision.v2:sha256:' + self.seal('trace')), 'replay')],
                'wrong value: another prefix around the same id': [(AUDIT, lambda d: d[0].update(decision_id=d[0]['decision_id'].replace('gov:', 'ops:')), 'replay')],
                'wrong shape: no text': [(AUDIT, lambda d: d[1]['response']['evidence_refs'][0].update(ref=None), 'replay')],
            },
            'operator-side request': {
                'wrong name': [(EVALUATOR, rename('blinding_requested', 'blinding_claimed'), 'both')],
                'wrong place: in another record': [(SUMMARY, lambda d: d.update(blinding_requested='BLIND_CANDIDATE'), 'recorded'), (SUMMARY, lambda d: d.update(blinding_requested='NON_BLIND'), 'replay')],
                'wrong shape: no request the pipeline knows': [(EVALUATOR, lambda d: d.update(blinding_requested='BLIND'), 'replay')],
            },
        }

    def test_the_fixture_exercises_every_rule_and_every_rule_is_tested(self):
        v, out = self.verdict()
        self.assertEqual(v, 'CONTENT_REPRODUCED', out['unexplained'])
        table = {r['rule']: r for r in out['rules']}
        self.assertEqual(sorted(table), sorted(rc.RULES), 'the result carries the whole rule table')
        self.assertEqual(sorted(self.cases()), sorted(rc.RULES), 'every rule has its refusals below')
        for rule, row in table.items():
            self.assertGreaterEqual(row['accepted'], 1, 'the fixture has a difference that %r accepts' % rule)
            self.assertTrue(row['needs'])
        accepted = sum(r['accepted'] for r in out['rules'] if r['rule'] != 'operator-side request')
        self.assertEqual(accepted, sum(out['provenance_differences'].values()))
        self.assertEqual(table['operator-side request']['accepted'], len(out['input_differences']))

    def test_every_rule_needs_its_leaf_name_and_its_value_shape(self):
        for rule, cases in self.cases().items():
            self.assertTrue(any(k.startswith('wrong name') or k.startswith('wrong place') or rule == 'reference' for k in cases), rule)
            self.assertTrue(any(k.startswith('wrong shape') or k.startswith('wrong value') for k in cases), rule)
            self.each({'%s, %s' % (rule, name): edits for name, edits in cases.items()})


class References(Fixture):
    def test_a_reference_follows_the_record_it_names(self):
        v, out = self.verdict()
        self.assertEqual(v, 'CONTENT_REPRODUCED', out['unexplained'])
        r = out['references_resolved']
        self.assertGreater(r['digests']['reference'], 10)
        self.assertEqual(r['digests']['unexplained'], 0)
        self.assertEqual(r['digests']['differing'], sum(v for k, v in r['digests'].items() if k != 'differing'))
        self.assertEqual((r['ids']['differing'], r['ids']['unexplained']), (r['ids']['own identity'] + r['ids']['reference'], 0))

    def test_two_records_that_declare_the_seal_of_each_other_are_not_two_references(self):
        """The seals of the two score records exchanged in the replay: each record now carries the other's seal, and every
        reference of the replay still names a seal that exists. What a decision used is no longer what it used before."""
        m4, m5 = self.seal('score M4'), self.seal('score M5-D01')
        self.edit(M4, lambda d: d['seal'].update(content_sha256=m5))
        self.edit(M5, lambda d: d['seal'].update(content_sha256=m4))
        self.differs('exchanged seals')

    def test_a_digest_keyed_entry_is_paired_through_its_record(self):
        used = lambda d: d['decisions'][0]['future_information']['used_scores']        # noqa: E731
        self.each({
            'an entry keyed by the seal of nothing': [(EV, lambda d: used(d).update({'c3' * 32: used(d).pop(self.seal('score M4'))}), 'replay')],
            'an entry the replay lacks': [(EV, lambda d: used(d).pop(self.seal('score M4')), 'replay')],
            'an entry keyed by the recorded seal': [(EV, lambda d: used(d).update({self.seal('score M4', self.a): used(d).pop(self.seal('score M4'))}), 'replay')],
        })


class Walk(Fixture):
    def test_every_file_is_compared_or_listed_with_a_reason(self):
        v, out = self.verdict()
        self.assertEqual(v, 'CONTENT_REPRODUCED', out['unexplained'])
        n = sum(len(fs) for top in ('evidence', 'run') for _, _, fs in os.walk(os.path.join(self.a, top)))
        self.assertEqual(out['files'], {'recorded': n, 'replay': n})
        logs = [x for x in out['not_compared'] if x['kind'] == '*.log']
        self.assertEqual([(x['files'], x['paths']) for x in logs], [(1, [RUN + 'brain.log'])])
        self.assertIn('log', logs[0]['reason'])
        self.assertEqual(out['evidence_files'] + out['json_files'] + out['jsonl_files'] + out['other_files'] + sum(x['files'] for x in out['not_compared'] if 'files' in x), n,
                         'every file is in exactly one count')
        self.assertEqual((out['jsonl_files'], out['jsonl_lines'], out['other_files']), (3, 5, 1))

    def test_a_file_of_an_unknown_kind_is_compared_byte_for_byte(self):
        for side, text in ((self.a, 'bundle 1\n'), (self.b, 'bundle 1\n')):
            with open(os.path.join(side, RUN + 'models', 'state.bin'), 'w') as f:
                f.write(text)
        self.assertEqual(self.verdict()[0], 'CONTENT_REPRODUCED')
        with open(os.path.join(self.b, RUN + 'models', 'state.bin'), 'w') as f:
            f.write('bundle 2\n')
        self.differs('a file of an unknown kind')
        self.fresh()
        with open(os.path.join(self.b, 'run', '_governance', 'GOVERNANCE.lock'), 'w') as f:
            f.write('held\n')
        self.differs('a lock file that holds something')

    def test_what_cannot_be_read_as_what_it_is_called_is_a_difference(self):
        def text(rel, s):
            def arrange():
                with open(os.path.join(self.b, rel), 'w') as f:
                    f.write(s)
            return arrange

        def link():
            os.remove(os.path.join(self.b, M4))
            os.symlink(os.path.join(self.a, M4), os.path.join(self.b, M4))

        cases = {'a JSON file cut short': text(M4, '{"status": "SCORED", '), 'a key written twice': text(RUN + 'brain/run.json', '{"wall_s": 1.0, "wall_s": 99.0}'),
                 'a ledger line that is no JSON': text(ACCESS, 'not json\n'), 'a JSON file that is empty': text(EV, ''),
                 'a link in place of a record': link}
        for name, arrange in cases.items():
            with self.subTest(name):
                self.fresh()
                arrange()
                self.assertIn(self.verdict()[0], ('CONTENT_DIFFERS', 'INCOMPLETE'), name)
                self.assertNotEqual(self.main(['--recorded', self.a, '--replay', self.b]), 0)

    def test_an_episode_without_a_record_was_not_compared(self):
        for side in (self.a, self.b):
            shutil.rmtree(os.path.join(side, 'run', EP))
        v, out = self.verdict()
        self.assertEqual(v, 'INCOMPLETE', out['missing'])
        self.fresh()
        self.edit(SUMMARY, lambda d: d['episodes'].append(dict(d['episodes'][0], episode_id='ep-other')))
        v, out = self.verdict()
        self.assertEqual(v, 'INCOMPLETE')
        self.assertIn('recorded summary lacks episode ep-other', out['missing'])

    def test_two_empty_directories_are_incomplete(self):
        a, b = os.path.join(self.d, 'empty-a'), os.path.join(self.d, 'empty-b')
        os.makedirs(a)
        os.makedirs(b)
        self.assertEqual(rc.compare(a, b)['verdict'], 'INCOMPLETE')
        self.assertEqual(self.main(['--recorded', a, '--replay', b]), 3)

    def test_a_directory_is_not_a_replay_of_itself_and_a_copy_names_where_it_came_from(self):
        out = rc.compare(self.a, self.a)
        self.assertEqual((out['verdict'], out['unexplained_count']), ('INCOMPLETE', 0))
        self.assertIn('the same directory', out['missing'][0])
        os.symlink(self.a, os.path.join(self.d, 'link'))
        self.assertEqual(self.main(['--recorded', self.a, '--replay', os.path.join(self.d, 'link')]), 3)
        copy = os.path.join(self.d, 'copy')
        shutil.copytree(self.a, copy)                    # every record of the copy still names the files of the recorded tree
        out = rc.compare(self.a, copy)
        self.assertEqual(out['verdict'], 'CONTENT_DIFFERS')
        self.assertTrue(all('RECORDED directory' in u.get('why', '') for u in out['unexplained']), out['unexplained'][:2])

    def test_a_replay_kept_below_the_recorded_directory_is_compared_like_any_other(self):
        inside = os.path.join(self.a, 'replays', 'b2')
        tree(inside, 'b' * 40, '2026-11-20T03:21:53Z', 'b2' * 32)
        out = rc.compare(self.a, inside)
        self.assertEqual(out['verdict'], 'CONTENT_REPRODUCED', out['unexplained'])
        self.assertIn('replays', [x for x in out['not_compared'] if 'recorded' in x][0]['recorded'])

    def test_a_file_where_a_directory_belongs_is_not_passed_over(self):
        shutil.rmtree(os.path.join(self.b, 'evidence'))
        with open(os.path.join(self.b, 'evidence'), 'w') as f:
            f.write('{}')
        v, out = self.verdict()
        self.assertEqual(v, 'INCOMPLETE')
        self.assertTrue(any(u['file'] == 'evidence' for u in out['unexplained']), out['unexplained'])

    def test_the_identities_of_the_evidence_pack_are_collected_from_its_files_and_its_index(self):
        out = rc.compare(self.a, self.b)
        self.assertEqual(out['input_identities'], 3, 'the digests of the two files of the pack (the view digest is also in the index) and the episode id')
        write(self.a, 'evidence/brain/BRAIN-INDEX.json', {'episodes': {'ep-' + 'c' * 20: {'approval_sha256': 'd' * 64, 'revision': 'e' * 40, 'n': 3, 'cadence': '15s'}}})
        shutil.copy(os.path.join(self.a, 'evidence/brain/BRAIN-INDEX.json'), os.path.join(self.b, 'evidence/brain/BRAIN-INDEX.json'))
        self.assertEqual(rc.compare(self.a, self.b)['input_identities'], 5, 'two file digests, and an id, a digest and a commit of the index')

    def test_the_result_keeps_its_public_keys(self):
        for arrange in (lambda: None, lambda: self.edit(EV, lambda d: d.update(outcome='PASS')), lambda: os.remove(os.path.join(self.b, EV))):
            arrange()
            out = rc.compare(self.a, self.b)
            for key in ('verdict', 'evidence_files', 'json_files', 'leaves', 'score_records', 'missing', 'unexplained', 'unexplained_count', 'provenance_differences',
                        'input_differences', 'produced_by', 'episodes', 'not_compared', 'references_resolved', 'rules'):
                self.assertIn(key, out)
            self.assertLessEqual(len(out['unexplained']), 60)
            self.assertTrue(all(isinstance(v, int) for v in out['provenance_differences'].values()))
            json.dumps(out)


class Pins(Fixture):
    """Conditions that a single-condition mutation of the tool showed no test was holding. Each case is the one place
    where that condition is the only thing between a difference and CONTENT_REPRODUCED."""

    def lookup(self, value):
        """An edit that gives the score-lookup query of the trace (the one digest a named rule accepts unresolved) a result digest."""
        def change(d):
            d['rounds'][0]['queries'][1]['result_sha256'] = value
        return change

    def traced(self, name):
        """The trace was edited: give the intake record of each side the digest of its trace file as it now is, as the pipeline
        would have written it. Otherwise the stale reference alone is the difference, and the condition under test is not."""
        for side in (self.a, self.b):
            with open(os.path.join(side, TRACE), 'rb') as f:
                now = hashlib.sha256(f.read()).hexdigest()
            self.edit(INTAKE, lambda d: d['decisions'][0].update(trace_file_sha256=now), side)
        out = self.differs(name)
        self.assertEqual({u['file'] for u in out['unexplained']}, {TRACE}, 'the trace itself is what differs, nothing else')
        return out

    def test_a_result_digest_is_accepted_only_where_and_as_the_rule_says(self):
        m4_recorded = self.seal('score M4', self.a)
        self.each({
            'an input identity, under the one name whose rule accepts a digest it cannot resolve':
                [(TRACE, self.lookup(VIEW_SHA), 'recorded'), (TRACE, self.lookup('c3' * 32), 'replay')],
            'the identity of a recorded record that the replay does not follow, under that name':
                [(TRACE, self.lookup(m4_recorded), 'recorded'), (TRACE, self.lookup('c3' * 32), 'replay')],
            'the result digest of a query of another kind':
                [(TRACE, lambda d: d['rounds'][0]['queries'][0].update(result_sha256='c3' * 32), 'replay')],
            'two results that are not digests':
                [(TRACE, self.lookup('not a digest, recorded'), 'recorded'), (TRACE, self.lookup('not a digest, replayed'), 'replay')]},
            check=self.traced)
        self.fresh()
        self.edit(TRACE, self.lookup(VIEW_SHA), self.a)
        self.edit(TRACE, self.lookup('c3' * 32))
        self.assertIn('an identity of the evidence pack', self.traced('the reason is named')['unexplained'][0]['why'])

    def test_provenance_names_count_only_at_their_place(self):
        def nest(d):
            d['nested'] = {'blinding_requested': d.pop('blinding_requested')}
        self.each({'started_at of a trace: logical time, not production time':
                   [(TRACE, lambda d: d.update(started_at='2026-11-20T03:21:53Z'), 'replay')]}, check=self.traced)
        self.each({
            'the operator request, one level down': [(EVALUATOR, nest, 'both')],
            'at_ts outside a truth-access record':
                [(DRUN, lambda d: d.update(at_ts=1.0), 'recorded'), (DRUN, lambda d: d.update(at_ts=2.0), 'replay')],
            'duration_ms outside runtime':
                [(DRUN, lambda d: d.update(duration_ms=1.0), 'recorded'), (DRUN, lambda d: d.update(duration_ms=2.0), 'replay')]})

    def test_a_replay_that_names_a_recorded_record_did_not_derive_it(self):
        """The same value on both sides is not always the same content: here the replay quotes the seal of the RECORDED
        decision although its own decision record has another."""
        stale = self.seal('decision', self.a)
        self.edit(SEQ, lambda d: d['decisions'][0].update(decision_sha256=stale))
        out = self.differs('a stale reference')
        self.assertIn('names a record of the RECORDED side', out['unexplained'][0]['why'])

    def test_without_an_evidence_pack_on_either_side_nothing_is_established(self):
        for side in (self.a, self.b):
            shutil.rmtree(os.path.join(side, 'evidence'))
        v, out = self.verdict()
        self.assertEqual(v, 'INCOMPLETE')
        self.assertIn('the recorded directory holds no evidence pack', out['missing'])

    def test_a_key_written_twice_is_not_read_as_its_last_value(self):
        rel = RUN + 'brain/run.json'
        with open(os.path.join(self.b, rel)) as f:
            text = f.read()
        self.assertEqual(self.verdict()[0], 'CONTENT_REPRODUCED')
        with open(os.path.join(self.b, rel), 'w') as f:
            f.write(text[:-1] + ', "final_reason": "SYMPTOMS_RESOLVED"}')        # the same value again: the last one wins in a plain reader
        self.assertEqual(json.loads(text)['final_reason'], 'SYMPTOMS_RESOLVED')
        out = self.differs('a duplicated key')
        self.assertIn('writes a key twice', out['unexplained'][0]['problem'])

    def test_the_order_of_seal_and_truth_access_is_content(self):
        """When the truth was opened and when the sequence was sealed are times of production: each differs in a replay and each
        is accepted. Which came first is not: the evaluator states it (sealed_before_truth), and that leaf is compared."""
        self.edit(EV, lambda d: d.update(sealed_before_truth=False))
        out = self.differs('the replay opened the truth before its sequence was sealed')
        self.assertEqual([(u['file'], u['leaf']) for u in out['unexplained']], [(EV, '/sealed_before_truth')])

    def test_an_empty_object_or_list_is_one_leaf(self):
        base = self.verdict()[1]['leaves']
        self.both(DRUN, lambda d: d.update(nothing_here={}, none_here=[]))
        v, out = self.verdict()
        self.assertEqual((v, out['leaves']), ('CONTENT_REPRODUCED', base + 2))


if __name__ == '__main__':
    unittest.main(verbosity=0)
