"""F02 Path A identities: ordinary-E2 F02 (V2-F02:E2/v1) and DC-1 v2 (V2-DC-1:F02>F01/v2) behind the run-level pre-injection
gate (ARENA_FACTORY_PRE_INJECTION_GATE, schema arena.factory.pre-injection-screen.v1).

  - V2-F02:E2/v1 is ORDINARY F02 E2 evidence, credited to F02 family coverage only when its sealed manifest carries an admitted
    gate record pinned to the staged gate file (rules/f02_gate_evidence.gate_evidence). It is never pooled with Path B
    (V2-F02:E2v8/v1, NON_COMPARABLE_WITH).
  - V2-DC-1:F02>F01/v2 is the E4/v11 causal chain F02 > F01 behind the same gate; it supersedes V2-DC-1:F02>F01/v1 and has
    its own key family (DC-1v2, planner.COMPOUNDS).
The screen comes from rules/f02_screen.py; nothing here sets A, stress or a ceiling.
"""
from .. import executor_config as ec

PATH_ID = 'F02-PATH-A-GATE-1'
SCENARIO_IDENTITY = 'V2-F02:E2/v1'
KEY_FAMILY = 'F02A'           # planner candidate keys f02a.N -> experiment ids odys-factory-<uid8>-f02a-f02a-<n>
PATH_B_IDENTITY = 'V2-F02:E2v8/v1'
NON_COMPARABLE_WITH = (PATH_B_IDENTITY,)
GATE_FILE = ec.GATE_FILE
DC1_KEY = 'DC-1v2'
DC1_ID = 'V2-DC-1:F02>F01/v2'
DC1_SUPERSEDES = 'V2-DC-1:F02>F01/v1'
