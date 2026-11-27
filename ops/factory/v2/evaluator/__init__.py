"""ODYS Factory V2 independent evaluator (Workstream F3; stdlib only; read-only).

An independent Python re-implementation of the Q01 acceptance checks over a sealed V2 stage and its frozen experiment contract's
tolerance record; it never runs or imports the Go evaluator. Entry points: evaluate.evaluate_contract (contract-v2 path),
v1_stage.evaluate_slot (sealed V1 slots, for agreement tests), run_evaluator.py (CLI).
"""
