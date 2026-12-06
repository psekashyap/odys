"""FACTORY-V2 family registry (families/registry.py, owned by the Family Lead): one adapter instance per family F01-F09, by code and
by actuator. Moved verbatim from smoke/adapters.py by the C0 split; each adapter class lives in its families/fNN.py."""
from .base import core
from .f01 import F01Adapter
from .f02 import F02Adapter
from .f03 import F03Adapter
from .f04 import F04Adapter
from .f05 import F05Adapter
from .f06 import F06Adapter
from .f07 import F07Adapter
from .f08 import F08Adapter
from .f09 import F09Adapter

ADAPTERS = {a.code: a for a in (F01Adapter(), F02Adapter(), F03Adapter(), F04Adapter(), F05Adapter(), F06Adapter(), F07Adapter(), F08Adapter(),
                                F09Adapter())}
BY_ACTUATOR = {a.actuator: a for a in ADAPTERS.values()}


def get(code):
    if code not in ADAPTERS:
        raise core.Refused('unknown family %r (F01-F09)' % code)
    return ADAPTERS[code]


def for_plan(plan):
    """The adapter of a loaded plan (by its actuator; an F06 smoke plan has no family_code)."""
    a = BY_ACTUATOR.get(plan.get('actuator'))
    if a is None or (plan.get('family_code') not in (None, a.code)):
        raise core.Refused('the plan names no known family adapter (actuator %r, family %r)' % (plan.get('actuator'), plan.get('family_code')))
    a.refuse_if_unsupported()
    return a
