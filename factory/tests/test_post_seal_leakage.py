"""The post-seal leakage check (post_seal_leakage.py, rule LEAK-VERDICT-V2): the truncation family, the decoded reading of the
view, governance coverage, and the record the evaluator writes beside its evaluation.

    python3 -B -m unittest factory/tests/test_post_seal_leakage.py

Synthetic data only: no test here reads a genuine Factory view or truth record.
"""
import hashlib
import json
import os
import sys
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from factory import baseline_observer as bo, common, post_seal_leakage as psl  # noqa: E402
import test_decision_eval as tde  # noqa: E402

START = tde.START
SEC_A = '2026-11-14T10:10:44'
APPLIED = SEC_A + '.123456789Z'        # nine fractional digits
SEC_R = '2026-11-14T10:14:00'
REMOVED = SEC_R + '.5Z'                # trimmed: 500 ms
SPECS = [dict(dt=0, action=None)]


def zsec(t):
    """An epoch second as the view spells a whole-second sample time (no fraction)."""
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))


def truncations(frac='123456789'):
    return [frac[:k] for k in range(3, 10)]


class Pure(unittest.TestCase):
    def setUp(self):
        self.t = psl.instant_ns(SEC_A, '123456789')
        self.ws = psl.instant_ns(*psl.split_instant(bo.iso(START)))
        self.step = 5 * psl.NS

    def scan(self, text, inst=APPLIED):
        return psl.family_scan(('{"x":"%s"}' % text).encode(), inst, self.ws, self.step)

    def test_roundings_floor_and_ceil_at_every_precision(self):
        r = psl.roundings(self.t)
        for k in range(3, 10):
            u = 10 ** (9 - k)
            self.assertIn((k, 'floor'), r[self.t - self.t % u])
            if self.t % u:
                self.assertIn((k, 'ceil'), r[self.t - self.t % u + u])
        self.assertEqual(r[self.t], [(9, 'floor')])

    def test_every_truncation_delimited_any_suffix_is_counted(self):
        for f in truncations():
            for suffix in ('Z', '+00:00', '', ' x'):
                occ = self.scan(SEC_A + '.' + f + suffix)
                self.assertEqual([o['disposition'] for o in occ], ['COUNTED'], (f, suffix))
                self.assertTrue(occ[0]['contains_ms_token'])

    def test_zero_padding_and_trimming_spell_the_same_value(self):
        for text in (SEC_A + '.123000Z', SEC_A + '.123000000Z', SEC_A + '.1234567890000Z'):
            self.assertEqual(self.scan(text)[0]['disposition'], 'COUNTED', text)
        occ = psl.family_scan(('"%s.50Z" "%s.500000000Z"' % (SEC_R, SEC_R)).encode(), REMOVED, self.ws, self.step)
        self.assertEqual([o['disposition'] for o in occ], ['COUNTED', 'COUNTED'])

    def test_rounding_away_from_zero_including_a_carry_into_the_millisecond(self):
        self.assertEqual(self.scan(SEC_A + '.123457Z')[0]['clauses'], ['A:k=6:ceil'])
        self.assertEqual(self.scan(SEC_A + '.124Z')[0]['clauses'], ['A:k=3:ceil'])     # the plain millisecond scan misses this one
        self.assertFalse(self.scan(SEC_A + '.124Z')[0]['contains_ms_token'])
        t = SEC_A[:-2] + '59.9996Z'                                                    # ceil at 3 digits carries the second
        occ = psl.family_scan(b'"2026-11-14T10:11:00.000Z"', t, self.ws, self.step)
        self.assertEqual(occ[0]['clauses'], ['A:k=3:ceil'])

    def test_microsecond_prefix_undelimited(self):
        for text in (SEC_A + '.1234560', SEC_A + '.12345699', SEC_A + '.123456711Z'):
            occ = self.scan(text)
            self.assertEqual(occ[0]['disposition'], 'COUNTED', text)
            self.assertIn('B:us-prefix', occ[0]['clauses'])

    def test_the_coincidence_class_is_excused(self):
        for text in (SEC_A + '.123987654Z', SEC_A + '.1231Z', SEC_A + '.123400001Z'):
            occ = self.scan(text)
            self.assertEqual([o['disposition'] for o in occ], ['EXCUSED_COINCIDENCE'], text)
            self.assertEqual(occ[0]['clauses'], [])
            self.assertGreaterEqual(occ[0]['shared_digits'], 3)

    def test_other_milliseconds_and_seconds_are_not_occurrences(self):
        for text in (SEC_A + '.122999999Z', SEC_A + '.125Z', SEC_A[:-1] + '5.123456789Z', SEC_A + 'Z'):
            self.assertEqual(self.scan(text), [], text)

    def test_grid_classification_is_on_the_view_value_with_no_sub_ms_digits(self):
        sec = bo.iso(START + 600)[:19]
        inst = sec + '.000456789Z'
        occ = psl.family_scan(('"%s.000Z" "%s.000456Z" "%s.000000000Z"' % (sec, sec, sec)).encode(), inst, self.ws, self.step)
        self.assertEqual([o['disposition'] for o in occ], ['GRID_ALIGNED', 'COUNTED', 'GRID_ALIGNED'])
        off = psl.family_scan(('"%s.000Z"' % sec).encode(), inst, self.ws + 2 * 10 ** 9, self.step)  # 2 s off the grid
        self.assertEqual(off[0]['disposition'], 'COUNTED')

    def test_second_precision_instant_never_raises(self):
        inst = SEC_R + 'Z'
        tokens = [('instant', inst), ('instant_ms', inst[:23])]
        raw = ('{"window":{"start":"%s"},"logs":[{"at":"%s"},{"at":"%s.000Z"},{"at":"%s.000000123Z"}]}' % (
            bo.iso(START), inst, SEC_R, SEC_R)).encode()
        vid, vinst, fam, counted = psl.scan_raw(raw, json.loads(raw), tokens, [inst], bo.iso(START), 5.0)
        self.assertEqual(vinst, [inst])
        self.assertEqual([o['disposition'] for o in fam[0]['occurrences']], ['GRID_ALIGNED', 'COUNTED'])   # 10:14:00 is on the grid
        self.assertEqual(counted, 1)
        self.assertEqual(fam[0]['occurrences'][0]['pointers'], ['/logs/1/at'])

    # ---- a whole-second journal instant that is one of the view's own metric sample times. The shape of the recorded false
    # positive (campaign-20261207T112752Z ep-b16e6b211a6b7908403c): a 5 s view from 11:34:07Z (pre-roll 15 s) whose every
    # series has a sample at the backstop and recovery deadlines 11:47:57Z and 11:50:57Z.
    REC_START, REC_DEADLINES = '2026-12-07T11:34:07Z', ('2026-12-07T11:47:57Z', '2026-12-07T11:50:57Z')

    def recorded_view(self, extra=None):
        ws = bo.ts(self.REC_START)
        view = {'schema_version': 'arena.brainview.v1',
                'window': {'start': self.REC_START, 'end': zsec(ws + 1020), 'metrics_from': zsec(ws - 15)},
                'logs': [{'at': zsec(ws + 1), 'service': 'svc-001'}],
                'metrics': [{'name': 'm%d' % i, 'samples': [{'at': zsec(ws - 15 + 5 * k), 'value': k} for k in range(208)]}
                            for i in range(3)],
                'traces': [], 'kubernetes': {'events': []}}
        if extra:
            extra(view)
        raw = json.dumps(view).encode()
        return raw, json.loads(raw)

    def rec_scan(self, raw, view, step=5.0):
        return psl.scan_view(raw, view, [('instant', t) for t in self.REC_DEADLINES], [], self.REC_START, step)

    def test_recorded_deadlines_as_metric_sample_times_are_grid_aligned(self):
        raw, view = self.recorded_view()
        for t in self.REC_DEADLINES:
            self.assertEqual(raw.count(t.encode()), 3)                      # one sample in each series
        rv, dec, comb = self.rec_scan(raw, view)
        self.assertEqual((rv[1], dec['instant_hits'], comb['instant_hits']), ([], [], []))
        self.assertEqual(comb['instant_grid_aligned'], list(self.REC_DEADLINES))
        self.assertEqual(dec['instant_grid_aligned'], list(self.REC_DEADLINES))

    def test_a_sample_time_instant_anywhere_else_is_counted(self):
        d = self.REC_DEADLINES[0]
        plants = {'event message': lambda v: v['kubernetes']['events'].append({'at': zsec(bo.ts(d) + 1), 'message': 'until ' + d}),
                  'log time': lambda v: v['logs'].append({'at': d, 'service': 'svc-001'}),
                  'trace start': lambda v: v['traces'].append({'span_id': 's', 'start': d, 'end': d}),
                  'key': lambda v: v['kubernetes'].update({d: 1}),
                  'sample value': lambda v: v['metrics'][0]['samples'][0].update(value=d),
                  'longer sample time': lambda v: v['metrics'][1]['samples'][0].update(at='x' + d),
                  'nested metrics': lambda v: v['logs'].append({'metrics': [{'samples': [{'at': d}]}]}),
                  'window end': lambda v: v['window'].update(end=d)}
        for name, plant in plants.items():
            raw, view = self.recorded_view(plant)
            rv, dec, comb = self.rec_scan(raw, view)
            self.assertIn(d, comb['instant_hits'], name)
            self.assertNotIn(d, comb['instant_grid_aligned'], name)
            self.assertIn(self.REC_DEADLINES[1], comb['instant_grid_aligned'], name)       # the other one stays excused

    def test_a_sample_time_off_the_grid_or_with_sub_ms_digits_is_counted(self):
        off = '2026-12-07T11:47:58Z'                                        # 1 s off the 5 s grid
        raw, view = self.recorded_view(lambda v: v['metrics'].append({'name': 'x', 'samples': [{'at': off, 'value': 1}]}))
        rv, dec, comb = psl.scan_view(raw, view, [('instant', off)], [], self.REC_START, 5.0)
        self.assertEqual(comb['instant_hits'], [off])
        sub = '2026-12-07T11:47:57.000000001Z'
        raw, view = self.recorded_view(lambda v: v['metrics'].append({'name': 'x', 'samples': [{'at': sub, 'value': 1}]}))
        rv, dec, comb = psl.scan_view(raw, view, [('instant', sub)], [], self.REC_START, 5.0)
        self.assertEqual(comb['instant_hits'], [sub])
        raw, view = self.recorded_view()                                    # on the 5 s grid, judged on a 15 s view's grid
        rv, dec, comb = self.rec_scan(raw, view, step=15.0)
        self.assertEqual(comb['instant_hits'], list(self.REC_DEADLINES))   # 830 s and 1010 s: not multiples of 15
        self.assertEqual(comb['instant_grid_aligned'], [])

    def test_an_escaped_sample_time_is_counted(self):
        d = self.REC_DEADLINES[0]
        raw, view = self.recorded_view()
        raw = raw.replace(d.encode(), (d[:4] + '\\u002d' + d[5:]).encode(), 1)     # one sample time JSON-escaped
        rv, dec, comb = self.rec_scan(raw, json.loads(raw))
        self.assertEqual(dec['instant_hits'], [d])
        self.assertEqual(comb['instant_hits'], [d])

    def test_the_plain_v1_scan_keeps_its_rule(self):
        tokens = [('instant', t) for t in self.REC_DEADLINES]
        raw, view = self.recorded_view()
        out = psl.leakage_scan(tokens, {'decisions': []}, hashlib.sha256(raw).hexdigest(), self.REC_START, raw, 5.0)
        self.assertEqual((out['brainview_hits'], out['ok']), (list(self.REC_DEADLINES), False))

    def test_pointers(self):
        view = {'traces': [{'start': SEC_A + '.123987654Z'}], 'k': {SEC_A + '.123987654Z': 1}}
        raw = json.dumps(view).encode()
        vid, vinst, fam, counted = psl.scan_raw(raw, view, [('instant', APPLIED), ('instant_ms', APPLIED[:23])], [APPLIED],
                                                bo.iso(START), 5.0)
        self.assertEqual(counted, 0)
        self.assertEqual(fam[0]['occurrences'][0]['pointers'], ['/k/2026-11-14T10:10:44.123987654Z (key)', '/traces/0/start'])

    def glued_forms(self, inst):
        """The tester's U1 forms (probes2.json 'glued'): spellings of inst glued, with no delimiter, straight after
        another timestamp of the same second, whose digit run then runs into the truth spelling's year."""
        sec, g = psl.split_instant(inst)
        t = psl.instant_ns(sec, g)
        gp = psl._pad9(g)
        u4 = 10 ** 5
        ceil4 = t - t % u4 + (u4 if t % u4 else 0)
        forms = {'verbatim': inst, 'p0000': sec + '.' + g + '+00:00', 'fixed9': sec + '.' + gp + 'Z', 'trimmed': sec + '.' + gp.rstrip('0') + 'Z',
                 'floor3': sec + '.' + gp[:3] + 'Z', 'floor6': sec + '.' + gp[:6] + 'Z',
                 'ceil4': psl._sec_str(ceil4) + '.' + ('%09d' % (ceil4 % psl.NS))[:4] + 'Z'}
        other = str((int(gp[0]) + 5) % 10) + '99'
        return {k: sec + '.' + other + v for k, v in forms.items()}

    def test_u1_glued_after_a_timestamp_of_the_same_second_is_evaluated(self):
        """A3 (U1): every start position is scanned, so the glued truth spelling is a hit; the first timestamp, whose
        digit run swallowed the year, is evaluated too (and is not a hit)."""
        for inst in (APPLIED, '2026-11-14T10:14:00.12345678Z'):         # 9 and 8 fractional digits
            for name, text in self.glued_forms(inst).items():
                occ = self.scan(text, inst)
                self.assertIn('COUNTED', [o['disposition'] for o in occ], (inst[-6:], name))
                glued = [o for o in occ if o['offset'] > len('{"x":"') + 20]
                self.assertTrue(glued and glued[0]['disposition'] == 'COUNTED', (inst[-6:], name))

    def test_u1_glued_through_scan_view_with_pointers(self):
        inst = '2026-11-14T10:14:00.12345678Z'
        text = self.glued_forms(inst)['p0000']
        view = {'logs': [{'request_id': text}]}
        raw = json.dumps(view).encode()
        tokens = [('instant', inst), ('instant_ms', inst[:23])]
        vid, vinst, fam, counted = psl.scan_raw(raw, view, tokens, [inst], bo.iso(START), 5.0)
        self.assertEqual(vinst, [])                    # not the verbatim byte string: only the family can see it
        self.assertEqual(counted, 1)
        hit = [o for o in fam[0]['occurrences'] if o['disposition'] == 'COUNTED'][0]
        self.assertEqual(hit['pointers'], ['/logs/0/request_id'])


    # ---- A4 / U4: the decoded reading of the view
    def esc(self, text, i):
        return text[:i] + '\\u%04x' % ord(text[i]) + text[i + 1:]

    def view_with(self, raw_value, key=None):
        """A view whose logs carry raw_value (already JSON-escaped text) as a string value, or as a key when key is set."""
        tail = ('{"%s":1}' % raw_value) if key else ('{"request_id":"%s"}' % raw_value)
        raw = ('{"window":{"start":"%s"},"logs":[{"at":"%s"},%s]}' % (bo.iso(START), bo.iso(START + 5), tail)).encode()
        return raw, json.loads(raw)

    def decoded(self, raw, view, tokens, insts):
        return psl.scan_view(raw, view, tokens, insts, bo.iso(START), 5.0)

    def caught(self, raw, view, tokens, insts):
        rv, dec, comb = self.decoded(raw, view, tokens, insts)
        return bool(comb['id_hits'] or comb['instant_hits'] or comb['family_counted'])

    def spellings(self, inst):
        sec, g = psl.split_instant(inst)
        t = psl.instant_ns(sec, g)
        gp = psl._pad9(g)
        u4 = 10 ** 5
        ceil4 = t - t % u4 + (u4 if t % u4 else 0)
        return {'verbatim': inst, 'p0000': sec + '.' + g + '+00:00', 'fixed9': sec + '.' + gp + 'Z',
                'floor3': sec + '.' + gp[:3] + 'Z', 'floor6': sec + '.' + gp[:6] + 'Z',
                'ceil4': psl._sec_str(ceil4) + '.' + ('%09d' % (ceil4 % psl.NS))[:4] + 'Z'}

    def test_a4_u4_every_spelling_with_one_escaped_character_at_every_position(self):
        """U4: the verbatim full-precision instant and every N2-N5 spelling, one character escaped at every position, in
        a value, in a key and under an earlier duplicate key: 100 % caught. Before A4 (raw only) the dot was missed."""
        for inst in (APPLIED, '2026-11-14T10:14:00.12345678Z'):
            tokens = [('instant', inst), ('instant_ms', inst[:23])]
            for name, sp in self.spellings(inst).items():
                for i in range(len(sp)):
                    e = self.esc(sp, i)
                    self.assertEqual(json.loads('"%s"' % e), sp)
                    for key in (False, True):
                        raw, view = self.view_with(e, key)
                        self.assertTrue(self.caught(raw, view, tokens, [inst]), (inst[-6:], name, i, key))
                    dup = ('{"window":{"start":"%s"},"logs":[{"request_id":"%s","request_id":"clean"}]}' % (bo.iso(START), e)).encode()
                    self.assertTrue(self.caught(dup, json.loads(dup), tokens, [inst]), (inst[-6:], name, i, 'dup'))
            raw, view = self.view_with(self.esc(inst, 19))         # the escaped dot: the raw reading alone misses it
            vid, vinst, fam, counted = psl.scan_raw(raw, view, tokens, [inst], bo.iso(START), 5.0)
            self.assertEqual((vinst, counted), ([], 0))
            rv, dec, comb = self.decoded(raw, view, tokens, [inst])
            self.assertEqual((dec['instant_hits'], comb['instant_hits']), ([inst], [inst]))
            self.assertEqual(dec['hit_pointers'], [{'token': inst, 'pointers': ['/logs/1/request_id']}])

    def test_a4_u4_id_tokens_escaped_at_every_position(self):
        for tok in ('flt-7c1e2a9b', 'idem-0123456789abcdef', 'f' * 64, '7391998840656286961'):
            tokens = [('id', tok), ('instant_ms', APPLIED[:23])]
            for i in range(len(tok)):
                e = self.esc(tok, i)
                for key in (False, True):
                    raw, view = self.view_with('x ' + e + ' y', key)
                    rv, dec, comb = self.decoded(raw, view, tokens, [APPLIED])
                    self.assertEqual(comb['id_hits'], [tok], (tok[:4], i, key))
                    self.assertEqual(dec['id_hits'], [tok])

    def test_a4_whole_token_boundary_after_a_newline_escape(self):
        """Decoded, a newline is a boundary; raw, the escape letter n is a word character (A4.1)."""
        tok = 'flt-7c1e2a9b'
        raw, view = self.view_with('line one\\n' + tok)
        vid, _, _, _ = psl.scan_raw(raw, view, [('id', tok), ('instant_ms', APPLIED[:23])], [APPLIED], bo.iso(START), 5.0)
        self.assertEqual(vid, [])
        self.assertEqual(self.decoded(raw, view, [('id', tok), ('instant_ms', APPLIED[:23])], [APPLIED])[2]['id_hits'], [tok])

    def test_a4_excused_text_with_an_escape_stays_excused(self):
        """N7 with one escaped character: excused in the decoded reading, never counted."""
        tokens = [('instant', APPLIED), ('instant_ms', APPLIED[:23])]
        text = SEC_A + '.123987654Z'
        for i in range(len(text)):
            raw, view = self.view_with(self.esc(text, i))
            rv, dec, comb = self.decoded(raw, view, tokens, [APPLIED])
            self.assertEqual([o['disposition'] for o in dec['truncation_family'][0]['occurrences']], ['EXCUSED_COINCIDENCE'], i)
            self.assertEqual((dec['family_counted'], comb['instant_hits'], comb['id_hits']), (0, [], []), i)
            # the decoded reading adds no count: what is counted is the raw reading's own (an escaped fourth fraction digit
            # leaves a delimited 3-digit truncation in the raw bytes, counted before A4 too)
            self.assertEqual(comb['family_counted'], rv[3], i)
            self.assertEqual(rv[3], 1 if i == 23 else 0, i)
            # from the fifth digit on the raw bytes hold a different (shorter) excused text: one per reading (A4.1)
            self.assertEqual(comb['family_excused'], 2 if 24 <= i <= 28 else 1, i)      # 29: the zone (same text)

    def test_a4_raw_counted_and_decoded_excused_stays_counted(self):
        """A delimited 3-digit truncation followed by an escaped digit: raw COUNTED (floor_3), decoded EXCUSED (the decoded
        fourth digit differs from T's). Union: still a hit."""
        tokens = [('instant', APPLIED), ('instant_ms', APPLIED[:23])]
        raw, view = self.view_with(SEC_A + '.123\\u0039' + '87654Z')
        rv, dec, comb = self.decoded(raw, view, tokens, [APPLIED])
        self.assertEqual(rv[3], 1)
        self.assertEqual([o['disposition'] for o in dec['truncation_family'][0]['occurrences']], ['EXCUSED_COINCIDENCE'])
        self.assertEqual((comb['family_counted'], comb['family_excused']), (1, 1))

    def test_a4_unescaped_views_combined_equals_raw(self):
        """Regression: on a view with no escape the decoded reading reads the same texts, so the combined result is the raw
        one (every pre-A4 case on such a view behaves the same)."""
        forms = []
        for inst in (APPLIED, '2026-11-14T10:14:00.12345678Z'):
            forms += list(self.spellings(inst).values()) + list(Pure.glued_forms(self, inst).values())
        forms += [SEC_A + '.123987654Z', SEC_A + '.123Z', SEC_A + '.000Z', SEC_A + '.1234567891Z', 'x flt-7c1e2a9b y']
        insts = sorted([APPLIED, '2026-11-14T10:14:00.12345678Z'])
        tokens = [('id', 'flt-7c1e2a9b')] + [('instant', i) for i in insts] + [('instant_ms', i[:23]) for i in insts]
        for f in forms:
            raw, view = self.view_with(f)
            self.assertNotIn(b'\\', raw)
            rv, dec, comb = self.decoded(raw, view, tokens, insts)
            self.assertEqual(rv, psl.scan_raw(raw, view, tokens, insts, bo.iso(START), 5.0))
            self.assertEqual((comb['id_hits'], comb['instant_hits'], comb['family_counted'],
                              comb['family_grid_aligned'] + comb['family_excused']),
                             (rv[0], rv[1], rv[3], sum(x['grid_aligned'] + x['excused'] for x in rv[2])), f)
            self.assertEqual(dec['family_counted'], rv[3])

    def test_a4_a_view_that_is_not_json_is_read_raw_only(self):
        tokens = [('instant', APPLIED), ('instant_ms', APPLIED[:23])]
        raw = ('not json ' + APPLIED).encode()
        rv, dec, comb = psl.scan_view(raw, None, tokens, [APPLIED], bo.iso(START), 5.0)
        self.assertEqual((dec['applied'], dec['reason']), (False, 'VIEW_NOT_JSON'))
        self.assertEqual(rv, psl.scan_raw(raw, None, tokens, [APPLIED], bo.iso(START), 5.0))
        self.assertEqual(comb['instant_hits'], [APPLIED])

class Chain(tde.Base):
    """End to end on synthetic records: the evaluator writes its evaluation, then the leakage record beside it, in one pass."""

    def truth(self, applied=APPLIED, removed=REMOVED):
        return tde.synthetic_truth(applied=applied, removed=removed)

    def run_chain(self, plant_view=None, specs=SPECS, five=True, truth=None, name='w', **kw):
        """(evaluation record, leakage record); kw as tde.Base.chain (govern, gov, tamper, raw_edit)."""
        self.chain(list(specs), tt=truth or self.truth(), five=five, plant_view=plant_view, name=name, **kw)
        self.assertIsNotNone(self.res['leakage'], self.res['reasons'])
        return self.res['evaluation'], self.res['leakage']

    def test_clean(self):
        rec, v = self.run_chain()
        self.assertTrue(rec['leakage_post_seal']['ok'])
        self.assertTrue(v['ok'])
        self.assertTrue(common.verify_stamp(v))
        self.assertEqual((v['schema'], v['rule_version']), (psl.SCHEMA, psl.RULE_VERSION))
        self.assertEqual(v['evaluation']['content_sha256'], rec['content_sha256'])
        self.assertEqual(v['evaluation']['file_sha256'], common.sha256_file(os.path.join(self.ctx['w'], 'SEQUENCE-EVALUATION.json')))
        self.assertEqual(common.sha256_file(os.path.join(self.ctx['w'], psl.OUT_NAME)), self.res['leakage_file_sha256'])
        self.assertEqual(v['view_binding'], {k: rec['view_binding'][k] for k in v['view_binding']})
        self.assertEqual(v['truth_access'], rec['truth_access'])
        self.assertEqual(v['sequence_content_sha256'], rec['sequence']['content_sha256'])
        self.assertEqual(v['truth']['truth_seal'], rec['truth']['truth_seal'])
        self.assertEqual((rec['leakage']['status'], rec['leakage']['o2_coverage']), ('PASS', 'VERIFIED'))
        with open(os.path.join(self.ctx['w'], 'TRUTH-ACCESS.jsonl')) as f:
            self.assertEqual([json.loads(x)['reader'] for x in f], ['decision_eval'])

    def test_the_known_coincidence_class(self):
        """A span start sharing the applied millisecond: the plain scan counts it, the family rule excuses it with a pointer."""
        rec, v = self.run_chain(plant_view=lambda vw: vw['traces'].append({'span_id': 'sx', 'start': SEC_A + '.123987654Z'}))
        self.assertFalse(rec['leakage_post_seal']['ok'])
        self.assertEqual(rec['leakage_post_seal']['brainview_hits'], [APPLIED[:23]])
        self.assertTrue(v['ok'])
        fam = [f for f in v['input_view']['truncation_family'] if f['ms_token'] == APPLIED[:23]][0]
        self.assertEqual(fam['excused'], 1)
        o = fam['occurrences'][0]
        self.assertEqual((o['disposition'], o['pointers'], o['frac_digits'], o['shared_digits']),
                         ('EXCUSED_COINCIDENCE', ['/traces/13/start'], 9, 3))
        self.assertNotIn('LEAKAGE_LEAK_INPUT_VIEW', self.res['reasons'])

    def test_view_plants_are_caught(self):
        plants = [SEC_A + '.' + f + 'Z' for f in truncations()] + [SEC_A + '.123457Z', SEC_A + '.124Z', SEC_A + '.12345600Z',
                                                                    SEC_A + '.1234567', APPLIED]
        for i, p in enumerate(plants):
            rec, v = self.run_chain(plant_view=lambda vw, p=p: vw['traces'].append({'span_id': 'sx', 'start': p}), name='p%d' % i)
            self.assertFalse(v['ok'], p)
            self.assertGreaterEqual(v['input_view']['family_counted'] + len(v['input_view']['instant_hits']), 1, p)
            self.assertEqual(self.res['outcome'], 'FAIL', p)
            self.assertIn('LEAKAGE_LEAK_INPUT_VIEW', self.res['reasons'], p)

    def test_view_plants_in_an_event_message_with_an_offset_zone(self):
        for i, f in enumerate(truncations()):
            p = SEC_A + '.' + f + '+00:00'
            rec, v = self.run_chain(plant_view=lambda vw, p=p: vw['kubernetes']['events'].append(
                {'at': bo.iso(START + 641), 'reason': 'Note', 'message': 'at ' + p}), name='e%d' % i)
            self.assertFalse(v['ok'], p)
            self.assertFalse(rec['leakage_post_seal']['ok'], p)

    def test_view_identifiers_still_caught(self):
        tt = self.truth()
        for i, (k, t) in enumerate(x for x in tt['leakage_tokens'] if x[0] == 'id'):
            rec, v = self.run_chain(plant_view=lambda vw, t=t: vw['kubernetes']['events'].append(
                {'at': bo.iso(START + 641), 'reason': 'Note', 'message': 'ref ' + t + ' done'}), name='i%d' % i)
            self.assertFalse(v['ok'], t)
            self.assertEqual(v['input_view']['id_hits'], [t])

    def test_output_rule_every_truncation_and_the_excused_class(self):
        for i, text in enumerate([SEC_A + '.' + f for f in truncations()] + [SEC_A + '.123987654Z']):
            specs = [dict(dt=0, action=None, hyps={'h-deploy': {'statement': 'fault applied ' + text}})]
            rec, v = self.run_chain(specs=specs, name='o%d' % i)
            self.assertFalse(v['ok'], text)
            self.assertEqual(v['output_plane']['o1']['hits'], rec['leakage_post_seal']['decision_hits'])
            self.assertIn(APPLIED[:23], v['output_plane']['o1']['hits'])
            self.assertIn('LEAKAGE_LEAK_OUTPUT_PLANE', self.res['reasons'])

    def test_governance_verdicts_are_output(self):
        rec, v = self.run_chain(name='g0')
        self.assertEqual((v['status'], v['output_plane']['o2']['coverage']), ('PASS', 'VERIFIED'))
        self.assertEqual(v['output_plane']['o2']['members'][0]['index'], 0)
        b = v['output_plane']['o2']['binding']
        self.assertEqual(b['ledger_head'], b['ledger_chain_head'])
        rec, v = self.run_chain(gov=[{'note': 'applied ' + SEC_A + '.123'}], name='g1')
        self.assertTrue(rec['leakage_post_seal']['ok'])                      # the plain scan does not read governance
        self.assertEqual(v['status'], 'LEAK')                                # a hit is a LEAK even when coverage also fails
        self.assertEqual(v['output_plane']['o2']['hits'], [APPLIED[:23]])
        self.assertIn('LEAKAGE_LEAK_GOVERNANCE_PLANE', self.res['reasons'])

    # ---- governance coverage is fail-closed: NOT_VERIFIED, records written, the episode NOT_EVALUABLE
    def assertNotVerified(self, v, why):
        self.assertFalse(v['ok'])
        self.assertEqual((v['status'], v['output_plane']['o2']['coverage']), ('NOT_VERIFIED', 'NOT_VERIFIED'))
        self.assertTrue(any(why in p for p in v['output_plane']['o2']['coverage_problems']), v['output_plane']['o2']['coverage_problems'])
        self.assertEqual((self.res['outcome'], self.res['reasons']), ('NOT_EVALUABLE', ['LEAKAGE_NOT_VERIFIED']))
        self.assertTrue(common.verify_stamp(v))

    def test_no_governance_directory_is_not_verified(self):
        rec, v = self.run_chain(govern=False)
        self.assertNotVerified(v, 'no governance directory')

    def test_no_ledger_is_not_verified(self):
        rec, v = self.run_chain(tamper=lambda g, l: os.remove(l))
        self.assertNotVerified(v, 'no governance ledger')

    def test_missing_verdict_file_is_not_verified(self):
        def drop(g, l):
            os.chmod(os.path.join(g, 'd001', 'VERDICT.json'), 0o600)
            os.remove(os.path.join(g, 'd001', 'VERDICT.json'))
        rec, v = self.run_chain(specs=[dict(dt=0, action=None), dict(dt=30, action=None)], tamper=drop)
        self.assertNotVerified(v, 'decision 1: no governance verdict')

    def test_edited_verdict_is_not_verified(self):
        rec, v = self.run_chain(gov=[{'result': 'REFUSED'}])
        self.assertNotVerified(v, 'decision 0: the verdict stamp does not verify')

    def test_restamped_verdict_not_in_the_ledger_is_not_verified(self):
        def restamp(g, l):
            p = os.path.join(g, 'd000', 'VERDICT.json')
            x = common.read_json(p)
            x['result'] = 'REFUSED'
            x['content_sha256'] = common.sha256_obj({k: y for k, y in x.items() if k not in ('content_sha256', 'ledger')})
            os.chmod(p, 0o600)
            with open(p, 'w') as f:
                json.dump(x, f)
        rec, v = self.run_chain(tamper=restamp)
        self.assertNotVerified(v, 'is not the one SEQUENCE-GOVERNANCE.json names')
        self.assertTrue(any('not the ledger entry it cites' in p for p in v['output_plane']['o2']['coverage_problems']))

    def test_broken_ledger_chain_is_not_verified(self):
        def cut(g, l):
            with open(l) as f:
                lines = f.readlines()
            x = json.loads(lines[0])
            x['at'] = '2000-01-01T00:00:00Z'
            lines[0] = json.dumps(x, sort_keys=True) + '\n'
            os.chmod(l, 0o600)
            with open(l, 'w') as f:
                f.writelines(lines)
        rec, v = self.run_chain(tamper=cut)
        self.assertNotVerified(v, 'ledger chain does not verify')

    def test_row_count_mismatch_is_not_verified(self):
        def rows(g, l):
            p = os.path.join(g, 'SEQUENCE-GOVERNANCE.json')
            x = common.read_json(p)
            x['decisions'] = []
            os.chmod(p, 0o600)
            with open(p, 'w') as f:
                json.dump(common.stamp(x), f)
        rec, v = self.run_chain(tamper=rows)
        self.assertNotVerified(v, '0 governance rows')

    def test_other_ledger_is_not_verified(self):
        def other(g, l):
            os.chmod(l, 0o600)
            with open(l, 'w') as f:
                f.write('')
        rec, v = self.run_chain(tamper=other)
        self.assertNotVerified(v, 'ledger_head is not an entry')

    def test_verdict_file_not_json_or_a_list_is_not_verified(self):
        for i, body in enumerate(('{"schema": "odys.governance.verdict.v1", "result": ', '[]')):
            def garble(g, l, body=body):
                p = os.path.join(g, 'd000', 'VERDICT.json')
                os.chmod(p, 0o600)
                with open(p, 'w') as f:
                    f.write(body)
            rec, v = self.run_chain(tamper=garble, name='nj%d' % i)
            self.assertNotVerified(v, 'decision 0: VERDICT.json is not a JSON object')
            self.assertFalse(v['output_plane']['o2']['members'][0]['json_object'])

    def test_unparseable_verdict_bytes_are_still_scanned(self):
        def leak(g, l):
            p = os.path.join(g, 'd000', 'VERDICT.json')
            os.chmod(p, 0o600)
            with open(p, 'w') as f:
                f.write('not json, applied ' + SEC_A + '.123')
        rec, v = self.run_chain(tamper=leak)
        self.assertEqual(v['status'], 'LEAK')
        self.assertEqual(v['output_plane']['o2']['hits'], [APPLIED[:23]])

    def test_ledger_line_not_json_is_not_verified(self):
        def garble(g, l):
            os.chmod(l, 0o600)
            with open(l, 'a') as f:
                f.write('{not json\n')
        rec, v = self.run_chain(tamper=garble)
        self.assertNotVerified(v, 'governance ledger line')

    def test_governance_sequence_identity(self):
        for i, (field, value) in enumerate((('sequence_sha256', 'f' * 64), ('episode_ref', 'ep-other'), ('data_state', 'LIVE'),
                                            ('sequence_id', 'seq-other'))):
            def edit(g, l, field=field, value=value):
                p = os.path.join(g, 'SEQUENCE-GOVERNANCE.json')
                x = common.read_json(p)
                x[field] = value
                os.chmod(p, 0o600)
                with open(p, 'w') as f:
                    json.dump(common.stamp({k: y for k, y in x.items() if k != 'content_sha256'}), f)
            rec, v = self.run_chain(tamper=edit, name='m4%d' % i)
            self.assertNotVerified(v, 'SEQUENCE-GOVERNANCE.json %s is not the evaluated sequence' % field)

    def edit_ledger(self, l, f):
        with open(l, 'rb') as fh:
            lines = fh.read().split(b'\n')
        os.chmod(l, 0o600)
        with open(l, 'wb') as fh:
            fh.write(b'\n'.join(f(lines)))

    def ledger_entry(self, l, edit, at=0):
        def f(lines):
            x = json.loads(lines[at])
            edit(x)
            lines[at] = json.dumps(x, sort_keys=True).encode()
            return lines
        self.edit_ledger(l, f)

    def edit_seqgov(self, g, edit, raw=None):
        p = os.path.join(g, 'SEQUENCE-GOVERNANCE.json')
        os.chmod(p, 0o600)
        if raw is not None:
            with open(p, 'wb') as f:
                f.write(raw)
            return
        x = common.read_json(p)
        edit(x)
        with open(p, 'w') as f:
            json.dump(common.stamp({k: y for k, y in x.items() if k != 'content_sha256'}), f)

    def edit_verdict(self, g, edit=None, raw=None, i=0):
        p = os.path.join(g, 'd%03d' % i, 'VERDICT.json')
        os.chmod(p, 0o600)
        if raw is not None:
            with open(p, 'rb') as f:
                old = f.read()
            with open(p, 'wb') as f:
                f.write(raw(old) if callable(raw) else raw)
            return
        x = common.read_json(p)
        edit(x)
        with open(p, 'w') as f:
            json.dump(x, f)

    M3_KINDS = {
        'ledger_line_list': lambda self, g, l: self.edit_ledger(l, lambda L: L[:-1] + [b'[1,2]', b'']),
        'ledger_line_null': lambda self, g, l: self.edit_ledger(l, lambda L: L[:-1] + [b'null', b'']),
        'ledger_line_invalid_utf8': lambda self, g, l: self.edit_ledger(l, lambda L: L[:-1] + [b'{"a": "\xff"}', b'']),
        'ledger_entry_seq_list': lambda self, g, l: self.ledger_entry(l, lambda x: x.__setitem__('seq', [x['seq']])),
        'ledger_entry_sha256_list': lambda self, g, l: self.ledger_entry(l, lambda x: x.__setitem__('sha256', [x['sha256']])),
        'ledger_entry_verdict_not_object': lambda self, g, l: self.ledger_entry(l, lambda x: x.__setitem__('verdict', 'x')),
        'seqgov_null': lambda self, g, l: self.edit_seqgov(g, None, raw=b'null'),
        'seqgov_list': lambda self, g, l: self.edit_seqgov(g, None, raw=b'[]'),
        'seqgov_ledger_head_list': lambda self, g, l: self.edit_seqgov(g, lambda x: x.__setitem__('ledger_head', ['x'])),
        'verdict_ledger_seq_list': lambda self, g, l: self.edit_verdict(g, lambda x: x.__setitem__('ledger', {'seq': [1], 'sha256': 'x'})),
    }

    def test_every_governance_input_exception_is_not_verified_with_a_record(self):
        for n, (kind, tamper) in enumerate(sorted(self.M3_KINDS.items())):
            rec, v = self.run_chain(tamper=lambda g, l, t=tamper: t(self, g, l), name='m3k%02d' % n)
            self.assertEqual((v['status'], v['output_plane']['o2']['coverage']), ('NOT_VERIFIED', 'NOT_VERIFIED'), kind)
            self.assertTrue(v['output_plane']['o2']['coverage_problems'], kind)
            self.assertTrue(os.path.isfile(os.path.join(self.ctx['w'], psl.OUT_NAME)), kind)
            self.assertTrue(common.verify_stamp(v), kind)
            self.assertFalse(any('could not be computed' in p for p in v['output_plane']['o2']['coverage_problems']), kind)

    def test_verdict_duplicate_key_hiding_a_truth_instant_is_a_leak(self):
        rec, v = self.run_chain(tamper=lambda g, l: self.edit_verdict(
            g, raw=lambda b: b.replace(b'{', b'{"result": "' + APPLIED.encode() + b'", ', 1)))
        self.assertEqual(v['status'], 'LEAK')
        self.assertIn(APPLIED, v['output_plane']['o2']['hits'])
        self.assertTrue(any('decision 0: VERDICT.json has a duplicate key' in p for p in v['output_plane']['o2']['coverage_problems']))
        self.assertFalse(v['output_plane']['o2']['members'][0]['json_object'])

    def test_duplicate_keys_are_not_verified(self):
        def seqgov_dup(g, l):
            with open(os.path.join(g, 'SEQUENCE-GOVERNANCE.json'), 'rb') as f:
                raw = f.read()
            self.edit_seqgov(g, None, raw=raw.replace(b'{', b'{"schema": "x", ', 1))
        cases = {
            'verdict': lambda g, l: self.edit_verdict(g, raw=lambda b: b.replace(b'{', b'{"result": "x", ', 1)),
            'seqgov': seqgov_dup,
            'ledger_line': lambda g, l: self.edit_ledger(l, lambda L: [L[0].replace(b'{', b'{"kind": "x", ', 1)] + L[1:]),
        }
        why = {'verdict': 'VERDICT.json has a duplicate key', 'seqgov': 'SEQUENCE-GOVERNANCE.json has a duplicate key',
               'ledger_line': 'governance ledger line 1 has a duplicate key'}
        for n, (k, t) in enumerate(sorted(cases.items())):
            rec, v = self.run_chain(tamper=t, name='u5%d' % n)
            self.assertNotVerified(v, why[k])

    def test_not_verified_with_a_view_coincidence_stays_not_verified(self):
        rec, v = self.run_chain(govern=False, plant_view=lambda vw: vw['traces'].append({'span_id': 'sx', 'start': SEC_A + '.123987654Z'}))
        self.assertNotVerified(v, 'no governance directory')

    def test_u1_glued_view_plant_end_to_end(self):
        glued = Pure.glued_forms(self, APPLIED)
        for i, k in enumerate(('p0000', 'floor3', 'floor6', 'ceil4')):
            rec, v = self.run_chain(plant_view=lambda vw, t=glued[k]: vw['logs'].append({'at': bo.iso(START + 5), 'request_id': t}),
                                    name='u1%d' % i)
            self.assertEqual(v['status'], 'LEAK', k)
            self.assertGreaterEqual(v['input_view']['family_counted'], 1, k)

    # ---- the decoded reading end to end: an escaped spelling in the sealed view
    def plant_escaped(self, text, i, name):
        e = (text[:i] + '\\u%04x' % ord(text[i]) + text[i + 1:]).encode()
        return self.run_chain(plant_view=lambda vw: vw['logs'].append({'at': bo.iso(START + 5), 'request_id': 'PLACEHOLDER-A4'}),
                              raw_edit=lambda b: b.replace(b'PLACEHOLDER-A4', e), name=name)

    def test_escaped_verbatim_instant_end_to_end(self):
        rec, v = self.plant_escaped(APPLIED, 19, 'u4i')                  # the dot
        self.assertTrue(rec['leakage_post_seal']['ok'])                     # the plain raw scan misses it
        self.assertEqual(v['status'], 'LEAK')
        iv = v['input_view']
        self.assertEqual((iv['instant_hits'], iv['family_counted']), ([], 0))         # raw reading unchanged
        self.assertEqual(iv['decoded_reading']['instant_hits'], [APPLIED])
        self.assertEqual(iv['combined']['instant_hits'], [APPLIED])
        self.assertTrue(common.verify_stamp(v))

    def test_escaped_id_token_end_to_end(self):
        tok = [t for k, t in self.truth()['leakage_tokens'] if k == 'id' and len(t) >= 12][0]
        rec, v = self.plant_escaped(tok, len(tok) // 2, 'u4d')
        self.assertEqual(v['status'], 'LEAK')
        self.assertEqual(v['input_view']['id_hits'], [])
        self.assertEqual(v['input_view']['combined']['id_hits'], [tok])

    def test_clean_record_has_both_readings(self):
        rec, v = self.run_chain()
        iv = v['input_view']
        self.assertTrue(iv['decoded_reading']['applied'])
        self.assertEqual((iv['combined']['id_hits'], iv['combined']['instant_hits'], iv['combined']['family_counted']), ([], [], 0))

    def test_grid_aligned_view_value_is_classified(self):
        sec = bo.iso(START + 600)[:19]
        tt = self.truth(applied=sec + '.000456789Z')
        rec, v = self.run_chain(truth=tt, plant_view=lambda vw: vw['traces'].append({'span_id': 'sx', 'start': sec + '.000Z'}))
        self.assertTrue(v['ok'])
        fam = [f for f in v['input_view']['truncation_family'] if f['ms_token'] == sec + '.000'][0]
        self.assertEqual(fam['grid_aligned'], 1)
        rec, v = self.run_chain(truth=tt, plant_view=lambda vw: vw['traces'].append({'span_id': 'sx', 'start': sec + '.000456Z'}),
                                name='g2')
        self.assertFalse(v['ok'])

    def test_deadlines_on_metric_sample_times_pass_end_to_end(self):
        """The recorded false positive on the synthetic chain: whole-second backstop and recovery deadlines that are 5 s sample
        times of every series are GRID_ALIGNED; the same instant in an event message is still LEAKAGE_LEAK_INPUT_VIEW."""
        deadlines = (zsec(START + 600), zsec(START + 700))
        tt = self.truth()
        tt['leakage_tokens'] = sorted(set(map(tuple, tt['leakage_tokens'])) | {('instant', d) for d in deadlines})
        rec, v = self.run_chain(truth=tt)
        self.assertEqual(v['status'], 'PASS', v['input_view']['combined'])
        self.assertFalse(rec['leakage_post_seal']['ok'])          # the plain (v1) scan keeps its rule; v2 decides the episode
        self.assertEqual(v['input_view']['combined']['instant_grid_aligned'], list(deadlines))
        self.assertEqual(v['input_view']['instant_grid_aligned'], list(deadlines))
        self.assertNotIn('LEAKAGE_LEAK_INPUT_VIEW', self.res['reasons'])
        rec, v = self.run_chain(truth=tt, plant_view=lambda vw: vw['kubernetes']['events'].append(
            {'at': bo.iso(START + 641), 'reason': 'Note', 'message': 'backstop ' + deadlines[0]}), name='dl2')
        self.assertEqual(v['status'], 'LEAK')
        self.assertEqual(v['input_view']['combined']['instant_hits'], [deadlines[0]])
        self.assertIn('LEAKAGE_LEAK_INPUT_VIEW', self.res['reasons'])

    def test_fifteen_second_view(self):
        rec, v = self.run_chain(five=False,
                                plant_view=lambda vw: vw['traces'].append({'span_id': 'sx', 'start': SEC_A + '.123987654Z'}))
        self.assertFalse(rec['leakage_post_seal']['ok'])
        self.assertTrue(v['ok'])
        self.assertEqual((v['view_binding']['bound_cadence'], v['view_binding']['grid_step_s']), ('15s', 15.0))
        self.assertEqual(v['evaluation']['evaluator_version'], 'decision_eval-1')

    def test_scan_refuses_a_tokens_mismatch(self):
        with self.assertRaises(psl.LeakageRefused) as c:
            psl.scan_raw(b'{}', {}, [('instant_ms', APPLIED[:23])], ['2026-11-14T10:14:00.5Z'], bo.iso(START), 5.0)
        self.assertEqual(c.exception.code, 'TOKENS_MISMATCH')


if __name__ == '__main__':
    unittest.main()
