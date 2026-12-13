# Test results

Measured on 2026-12-12 in a clean Ubuntu 24.04.5 container (amd64): Python 3.12.3, Go 1.24.0. The run with the model
release also had OpenJDK 21; the other had no Java. Each run started from a fresh copy of this tree, with `pytest`
called with no options from the repository root.

## Python (plain `pytest`)

| Run | Passed | Failed | Errors | Skipped | Deselected (`lab`) | Expected failure | Time |
|---|---|---|---|---|---|---|---|
| Model release installed, TLC jar fetched, Java 21 | 3,891 | 0 | 0 | 3 | 66 | 1 | 54 min |
| Fresh clone, no model release, no Java | 3,817 | 0 | 0 | 77 | 66 | 1 | 42 min |

Skips with the model release installed (3):

| Count | Reason |
|---|---|
| 2 | `needs the pinned model venv (~/odys-venvs/models)`. These two tests in `apps/odys-models/tests/test_odys_models_venv.py` run only when `pytest` itself runs under the pinned model venv that `./odys setup --models` builds. |
| 1 | `slow (48 compiles, ~40 min): set V2_SLOW_BENIGN=1`. |

Without the model release, 70 tests skip with the reason "run ./odys setup to fetch the model release", 4 skip because
there is no Java for TLC, and the same 3 as above skip. After `./odys setup` the first 74 run.

The expected failure is `factory/tests/test_acceptance.py::TestRobustSimulation::test_incident_worlds_inc_inc2`. It is
marked `expectedFailure` on purpose: its docstring records which seeds break the out-of-sample error bound.

### Tests marked `lab` (66, deselected)

Some tests check results against data that is never published: sealed evidence, release directories, recorded parity
records and source revisions from the development hosts. They carry the pytest marker `lab` and skip with one reason,
"needs the private lab store; not published". `pytest.ini` deselects them (`addopts = -m "not lab"`), so a plain run
leaves them out. `pytest -m lab` selects only them. The decorator is in `tools/check/lab_data.py`, and the root
`conftest.py` turns it into the marker. Under `python3 -m unittest` they show up as ordinary skips with the same reason.

| Area | Tests |
|---|---|
| `apps/odys-models` (parity and shadow evidence, training-source fixtures, source checks) | 41 |
| `factory` (sealed V1 evidence, release records, lab store episodes) | 23 |
| `apps/odys-brain` | 2 |

## Go (`go test ./...`)

| Module | Packages passed | Packages failed | Time |
|---|---|---|---|
| `arena` | 62 | 0 | 17 min |
| `apps/odys-mission-control` | 36 | 0 | 11 min |

These tests skip, with the reason in the test:

| Test | Package | Why it skips |
|---|---|---|
| `TestF04EdgePolicyBounds`, `TestF04EdgePolicySealedAndRealized`, `TestF04EdgePolicyAbsentKeepsBundlesByteIdentical` | `arena/internal/worldgen` | The recorded F04 world came from a campaign seed derived from the private cluster identity. The public release replaces that seed, so the fixture cannot match. `tools/check/manifest.json` lists the same tests as unavailable in the export profile. |
| `TestF04EdgePolicyHandoffFactoryRunAdmitsAndRefuses`, 5 subtests of `TestFactoryHandoffGeneratedInputs` | `arena/cmd/arena-gate` | Same seed replacement. |
| `TestF04BoundedLockWorldJudgedWithItsOverrides` | `arena/cmd/factory-target` | Same seed replacement. |
| `TestEpisodeTrafficMatchesExecutorRecords` | `arena/cmd/factory-plan` | Same seed replacement. |
| `TestHistoricalV1FreezeStillVerifiesUnchanged` | `arena/internal/factory/campaign` | The published historical freeze has placeholder episode ids, so re-selecting the V1 campaign cannot reproduce it byte for byte. |
| `TestReplayRunbookFingerprintCheckIsExecutable` | `apps/odys-mission-control/internal` | `certutil` (package libnss3-tools) is not installed. Install it and the test runs. |

## TLA+ (TLC)

The pinned jar is tla2tools v1.7.4 (TLC 2.19, SHA-256 `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`).
`python3.12 tools/formal/tlc.py fetch` downloaded and verified it in the model run above, and the 15 tests in
`tools/formal/test_tlc.py` passed there (Java 21), with all 20 mutants refuted. In a separate run on 2026-12-11 (Java 17,
4 workers), the fast model gave the same counts as the recorded rows: 9,240,369 states generated, 1,659,332 distinct,
depth 24, 49 s. The full results are in [FORMAL-VERIFICATION.md](FORMAL-VERIFICATION.md#results).

## macOS

The demo and the full test suite need Linux; macOS is not supported yet. On macOS:

- several Go packages do not build, because `apps/odys-mission-control/internal/authz/revstore.go` uses
  `syscall.Stat_t.Ctim`, which exists only on Linux;
- tests that read `/proc/locks` fail;
- `demo-replay.sh` needs `flock`, which macOS does not ship;
- the safe-file checks refuse temporary paths under `/var`, because `/var` is a symlink to `/private/var`.
