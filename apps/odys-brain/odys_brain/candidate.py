"""Candidate rules B1/B2 behind ONE policy flag, default OFF (revision r1, 2026-11-18; RETROSPECTIVE / NON_BLIND).

OFF (the default, and the only state any frozen pipeline uses): no code path below changes behaviour, the schedule
policy hash stays the frozen 0.3.0 hash and every record is byte-identical to Brain 0.3.0 (tests/test_candidate.py proves it).
ON (only via `brain.py ... --candidate-b1b2` or `pipeline.py run-seq --brain-candidate-b1b2`): the B1 and B2 rule texts
are hashed into sequence.SCHEDULE (a different policy_sha256) and the Brain version becomes CANDIDATE_VERSION.
"""
ON = False
CANDIDATE_VERSION = '0.3.0-b1b2r1'


def enable():
    """Switch the candidate on for this process (before any decision is made). Never switched off again."""
    global ON
    from . import decide, sequence
    ON = True
    sequence.apply_candidate()
    decide.VERSION = sequence.VERSION = CANDIDATE_VERSION
