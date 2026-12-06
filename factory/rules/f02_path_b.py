"""F02 Path B identity: the distinct, versioned F02 diagnostic contract V2-F02:E2v8/v1 (the version-8 E2 path).

Any experiment-options file makes an `arena-gate factory-run` F-SERVICE-LATENCY run a version-8 E2
(internal/episodeharness/experiment_options.go) that differs from every other family's E2 (version 4): the front door is the world's
load-profile plan, the onset is >= baseline_s + 60 s, the phase policy is recorded under arena.phase-policy.v2. Such runs are
named V2-F02:E2v8/v1 and are never compared with or pooled into ordinary E2 evidence (NON_COMPARABLE_WITH); factory_cli family
status reports them as a diagnostic contract and never credits them as F02 E2.
"""
PATH_ID = 'F02-PATH-B-E2V8-1'
SCENARIO_IDENTITY = 'V2-F02:E2v8/v1'
NON_COMPARABLE_WITH = ('E2',)
KEY_FAMILY = 'F02V8'          # planner candidate keys f02v8.N -> experiment ids odys-factory-<uid8>-f02v8-f02v8-<n>
