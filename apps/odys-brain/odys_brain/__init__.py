"""ODYS Brain, Level 3: causal detection, competing hypotheses, bounded read-only investigation and evidence-linked decisions.

Brain-side only (rule I): the Brain reads arena.brainview.v1 views, BRAIN-INDEX.json hashes and odys.model.score.v1 records,
through odys_brain.guard. It never reads evaluator truth, never calls the connector or any executor, and its mode is
OBSERVE or SHADOW. Python 3.12 stdlib only.
"""
NAME = 'odys-brain-l3'
VERSION = '0.3.0'
