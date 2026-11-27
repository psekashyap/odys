"""FACTORY-V2 fault-only family adapters: the re-export shim of the C0 split.

The adapters moved to the package ops/factory/v2/families/ (base.py: FamilyAdapter + the shared helpers, Family Lead;
registry.py: ADAPTERS / BY_ACTUATOR / get / for_plan; fNN.py: one module per family, its family workstream). This module re-exports
every name it used to define, so fo_case.py, the smoke tests and any `import adapters` caller keep working unchanged. Patch the
defining module (families.base), not this shim: a rebinding here does not reach the moved code.
"""
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
import f06_smoke as core  # noqa: E402,F401  (puts ops/factory on sys.path for the v2 package)
from v2.families import base, registry  # noqa: E402,F401
from v2.families.base import *  # noqa: E402,F401,F403
from v2.families.base import _lr, _wrap_module  # noqa: E402,F401
from v2.families.registry import ADAPTERS, BY_ACTUATOR, for_plan, get  # noqa: E402,F401
from v2.families.f01 import F01Adapter  # noqa: E402,F401
from v2.families.f02 import F02Adapter  # noqa: E402,F401
from v2.families.f03 import F03Adapter  # noqa: E402,F401
from v2.families.f04 import F04Adapter  # noqa: E402,F401
from v2.families.f05 import F05Adapter  # noqa: E402,F401
from v2.families.f06 import F06Adapter  # noqa: E402,F401
from v2.families.f07 import F07Adapter  # noqa: E402,F401
from v2.families.f08 import F08Adapter  # noqa: E402,F401
from v2.families.f09 import F09Adapter  # noqa: E402,F401
