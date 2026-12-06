"""FACTORY-V2 family adapters package (owned by the Family Lead, Workstream C).

  base.py      the common FamilyAdapter + shared helpers + the I2 hook requirements(world_profile) (Family Lead)
  registry.py  ADAPTERS / BY_ACTUATOR / get / for_plan (Family Lead)
  fNN.py       one module per family F01-F09 (family workstream C-Fnn)

The submodules are imported on demand (base loads the reviewed f06_smoke module); importing the package alone does not.

The legacy family table: this package directory shadows the lead-owned module factory/families.py (a package wins over a
module of the same name), which remediation.py, admission.py, compound.py, arena_backend.py, cli.py, api/server.py, world_search
and the core tests import as `factory.families`. So the package executes that file, unchanged and still lead-owned, as the module
factory._families_table and re-exports its public names (FAMILIES, COMPOUND_CLASSES, REGISTRY_VERSION, registry_sha256, public_view):
`from factory import families; families.FAMILIES` keeps working byte-for-byte.
"""
import importlib.util as _ilu
import os as _os
import sys as _sys

_TABLE_PATH = _os.path.join(_os.path.dirname(_os.path.dirname(_os.path.abspath(__file__))), 'families.py')
_TABLE_NAME = __name__.rpartition('.')[0] + '._families_table' if '.' in __name__ else '_families_table'
if _TABLE_NAME in _sys.modules:
    table = _sys.modules[_TABLE_NAME]
else:
    _spec = _ilu.spec_from_file_location(_TABLE_NAME, _TABLE_PATH)
    table = _ilu.module_from_spec(_spec)
    _sys.modules[_TABLE_NAME] = table
    _spec.loader.exec_module(table)
for _k, _v in vars(table).items():
    if not _k.startswith('_'):
        globals()[_k] = _v
