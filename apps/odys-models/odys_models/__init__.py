"""ODYS lane B: six frozen SHADOW model streams over Brain-safe features (stdlib core; model runtimes optional).

Nothing here retrains, refits or re-thresholds a model. Every artifact is SHA-256 verified against
research/manifests/SIX-STREAM-INVENTORY.json before it is read, and every research source file imported is verified
against research/manifests/CUSTODY-MANIFEST.tsv. Inputs are arena.brainview.v1 metric planes only.
"""
import sys

sys.dont_write_bytecode = True   # never write __pycache__ into research/ (frozen, rule N) or this tree

PRODUCER = 'odys-models'
PRODUCER_VERSION = '1.0.0'
