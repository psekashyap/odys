"""Regenerate canon_vectors.json: Python's canonical JSON (the contract seal form) for a torture list of inputs.

    python3 -I internal/odysrec/testdata/gen_canon_vectors.py > internal/odysrec/testdata/canon_vectors.json

The Go canonicalizer (canon.go) must reproduce every "canonical" byte for byte. The oracle is the same expression as
contracts/odys_contracts.py canonical().
"""
import json
import random


def canonical(obj):
    return json.dumps(obj, sort_keys=True, separators=(',', ':'), ensure_ascii=True)


floats = ['0.0', '-0.0', '1.0', '1.5', '0.1', '0.2', '0.30000000000000004', '1e-4', '1e-5', '0.0001', '0.00001',
          '0.00012345', '1e15', '1e16', '1e17', '123456789012345678.0', '9999999999999998.0', '1e22', '1e23', '5e-324',
          '1.7976931348623157e308', '2.5E+3', '2.5e-3', '-1.25e-7', '3.141592653589793', '0.8888888888888888',
          '2.3091568218946774', '100.0', '1234567890123456.7', '12345678901234567.0', '1e-400', '0.5e1', '-2E-0']
rng = random.Random(20261114)
for _ in range(300):
    m = rng.choice([rng.random(), rng.uniform(-1e6, 1e6), rng.random() * 10 ** rng.randint(-12, 22)])
    floats.append(repr(m))
    floats.append('%.17g' % m if 'e' in '%.17g' % m or '.' in '%.17g' % m else ('%.17g' % m) + '.0')
ints = ['0', '-0', '7', '-42', '123456789012345678901234567890', '9007199254740993']
strings = ['', 'plain', 'quote " backslash \\ slash /', 'ctl \n\r\t\b\f \u0001\u001f', 'del \u007f', 'arrow ->',
           'html <script>&amp;', 'latin éü', 'cjk 中文', 'emoji \U0001F600 \U0010FFFF', 'nbsp ',
           'line sep    ']

vectors = []
for f in floats:
    vectors.append('{"v":%s}' % f)
for i in ints:
    vectors.append('{"v":%s}' % i)
for s in strings:
    vectors.append(json.dumps({'v': s, s: 1}, ensure_ascii=False))
vectors.append('{"b": {"z": [1, 2.0, {"y": null, "x": true}], "a": false}, "A": [], "seal": {"x": 1}, "é": {}}')
vectors.append('{ "nested" : [ [ ], { } , [ 1.10 , -0.0e0 ] ] }')

out = []
for raw in vectors:
    obj = json.loads(raw)
    out.append({'input': raw, 'canonical': canonical(obj),
                'canonical_without_seal': canonical({k: v for k, v in obj.items() if k != 'seal'})})
print(json.dumps(out, indent=1, ensure_ascii=True))
