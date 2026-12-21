# UnifiedCutover — bounded TLA+ model of the controlled-upgrade cutover

This directory is the fused, bounded, anti-vacuous formal model for the Persona
controlled-upgrade cutover and its crash recovery. It is the PR 2 deliverable of
Issue #35566 (follow-up to PR 1, #35790, which fixed B1/B2/B3 in production).

The model is a **specification and proof harness**, not a replacement for the Go
drills. Every modeled fact is anchored to a real Go declaration at the sync
revision below; the Go drill traces are then checked against the model's legal
transition graph (see [Trace refinement](#trace-refinement)).

- Sync revision: `origin/main` @ `24c3dc11cfb` (contains #35790).
- Checker: TLC `tla2tools.jar` **v1.8.0** (official release), SHA-256
  `b6cd3c359d6b9f5ee8af6699fb8e0e87606cbbff644954fbe79fd8f4b68da6f7`, on
  OpenJDK 21.
- One command reproduces everything: `bash tools/run_suite.sh`
  (or `bash scripts/ci/upgrade_formal.sh` from the repository root).

## Fusion provenance

Two independent clean-room models were fused rather than one being extended:

| Source model | Strength it contributed | Where it lands here |
| --- | --- | --- |
| **Carbon** (`PersonaUpgradeCutover`) | watchdog `.watch` preemption, lock-first `ClaimRollback`, and the `boot()` ordering that runs `update.Unclaim` before the phase branch (B1/B2) | `Claim`, `RenameWatch`, `Unclaim`, `LegacyWatchArtifact`, `I7_*` |
| **Astra** (`Cutover`) | the `resolved`-vs-`pending.json` cleanup crash window, the Guardian `previous_restored` receipt, the strict evidence gate, and the reverse fixed-point recovery proof | `RetireRollback`, `CleanupPending`, `GuardianPrev`, `ReconcileNoAttemptPending` abstraction (`StrictReceipt`), `graph_check.py` |

Both models were written against the same production behavior and independently
re-derived the same fence/rollback structure. The fused model keeps the union
of their durable boundaries and drops their duplicated state vocabularies.

## What the model decides

- whether the commit fence may be crossed and whether it is monotone;
- which generation of each managed track is durable and whether old/new writers
  are mutually excluded;
- whether a rollback carries a verifiable **direction receipt** before the
  marker is cleaned;
- whether a crash between two durable writes has a **finite safe recovery
  path** for every reachable state;
- the three deployment topologies and their different journals.

### Topologies

| Site | Composition | Tracks | Journal / receipt |
| --- | --- | --- | --- |
| `Hub` | Hub alone | `{H}` | one install journal |
| `Pair` | Hub + built-in Manager sharing one journal | `{H, M}` | one install journal, two tracks |
| `Solo` | standalone Manager + Guardian | `{M}` | independent journal + Guardian `previous_restored` |

`Members`/`Last` are the topology's symmetric track set; `count ∈ 0..Last` is the
ordered migration prefix. The two-track set `AllTracks = {H, M}` is symmetric,
so `StopOld(t)`/`StartNew(t)` are parameterized and TLC enumerates both tracks
without multiplying the state space by ordered permutations.

## Explicit non-goals

These are deliberately **not** modeled; they are covered by Go drills, Postgres
tests or operations, and keeping them out is what bounds the state space:

- ACID internals of a single PostgreSQL transaction — each `Migrate` is one
  atomic commit; a lost reply is the `commit_unknown` prefix state.
- physical bit rot, fsync lies or tampered journal bytes.
- multi-hop generation arithmetic (N-1 → N only; the generation ledger is PR 3).
- code-signature verification, real binary contents and SHA-256 identity
  checks — `VerifyRestoredGroup` is abstracted as `image = "old"` plus the
  `evidence` token.
- UI copy, i18n, HTTP body values, real paths/IDs/URLs and live sessions.
- permanent lock starvation, service-manager failure and multi-attempt reuse.

## Boundedness

There is no unbounded counter, queue or version. The finite domains are: three
topologies; a two-element symmetric track set; a binary `image`; fixed phase /
marker / work / run / receipt / evidence enums; boolean flags; and a crash
budget `MaxCrashes` (`0` for the normal gate, `3` for the crash/deadlock/graph
gates). Writer sets are subsets of two tracks and migration progress is a
prefix count bounded by `Last ≤ 2`. This yields a small, complete graph rather
than a parameterized explosion.

Observed TLC sizes (OpenJDK 21, single run, ~1 s each):

| Config | Generated | Distinct | Depth |
| --- | ---: | ---: | ---: |
| `normal.cfg` (`MaxCrashes=0`, `NormalNext`) | 790 | 305 | — |
| `crash.cfg` / `deadlock.cfg` (`MaxCrashes=3`, `FaultNext`) | 6 858 | 2 252 | 22 |
| graph DOT (`graph.cfg`) | 6 858 | 2 252 | 22 |

Every individual TLC run is well under the 60 s budget (typically < 1 s).

## Source anchor table

Each row is machine-checked by [`tools/anchor_check.py`](tools/anchor_check.py)
against [`tools/anchors.tsv`](tools/anchors.tsv); the suite fails if a symbol is
renamed or removed. Line numbers are approximate at `24c3dc11cfb`; the symbol
pattern is the durable anchor.

| Fact | Production anchor |
| --- | --- |
| Phase vocabulary + `preFencePhases` | `server/internal/upgrade/install_state.go:63-103` |
| Rollback verdict / fence block | `install_state.go:181` (`rollbackVerdict`) |
| **B1** lock-first `ClaimRollback` | `install_state.go:333` |
| **B3** `RollbackPrograms` (restore + resolved/receipt write) | `install_state.go:390` |
| Durable fence `markCutoverMayCommit` | `install_state.go:421` |
| `RecordCommitted` / `RecordCommitUnknown` / `Resolve` | `install_state.go:434 / 439 / 450` |
| `pending.json` path | `server/internal/update/install.go:240` (`PendingPath`) |
| `RestoreAll` | `update/install.go:171` |
| Watch driver / rename target / history marker | `server/internal/update/watch.go:31 / 98 / 81` |
| **B2** `Unclaim` (`.watch` → pending) | `update/watch.go:104` |
| **B2** boot calls `Unclaim` before the phase branch | `server/internal/hub/selfupdate.go:358` |
| Real boot recovery entry for drills | `hub/selfupdate.go:470` (`BootRecoveryForTest`) |
| Begin-cutover save callback wiring | `server/internal/hub/selfupdate_cutover.go:49` |
| Watchdog atomic claim before rename | `server/internal/hubcli/updatewatch.go:58` |
| Restored-group SHA-256 identity | `server/internal/update/restore_identity.go:17` |
| **B3** strict `ReconcileNoAttemptPending` gate | `server/internal/upgrade/retired_rollback.go:23` |
| Hub built-in writer admission | `server/internal/upgrade/builtin.go:5` (`AdmitBuiltin`) |
| Solo manager startup admission / block | `server/internal/managerupdate/controlled.go:243` |
| Guardian `previous_restored` receipt | `server/internal/managerupdate/transaction.go:446` |

## The four-gate anti-vacuity proof

A model that passes its own invariants can still be vacuous (invariants never
reachable, a graph with no exit, or mutants that nothing catches). The suite
therefore runs four independent gates.

### Gate 1 — base TLC runs

`normal`, `crash` and a dedicated pure `deadlock` config all finish with
**0 errors and 0 deadlocks** (exit 0, `No error has been found`).

### Gate 2 — reverse fixed point + independent probes

`tools/graph_check.py` parses the TLC DOT graph with its own parser (it does not
trust TLC's verdict) and computes the reverse reachability fixed point seeded
from the safe terminals `run ∈ {end, hold}`:

- **2427 / 2427** states reach a safe terminal without another crash;
- safe terminals = **299**; no-exit states = **0**; stuck states = **0**.

It also independently BFS-computes a shortest path to each of eleven probe
targets, replays TLC's own counterexample witness over the parsed graph, and
requires the witness to land on the target **and** be BFS-minimal:

| Probe | Target | BFS min steps | TLC witness |
| --- | --- | ---: | --- |
| `HubCommit` | Hub commit → `end` | 14 | replay, minimal |
| `PairCommit` | Pair commit → `end` | 16 | replay, minimal |
| `SoloCommit` | Solo commit → `end` | 14 | replay, minimal |
| `RollbackAfterCrash` | Pair rollback after a crash → `end` | 7 | replay, minimal |
| `GuardianPrev` | Solo `previous_restored` → `end` | 8 | replay, minimal |
| `CommittedUnclaim` | committed + `.watch` + boot-off (B2 artifact) | 11 | replay, minimal |
| `FivePointCleanup` | five-action rollback cleanup → `end` | 6 | replay, minimal |
| `PartialFence` | Pair `count=1` → `commit_unknown` → `hold` | 12 | replay, minimal |
| `MismatchHold` | evidence mismatch → `hold` | 7 | replay, minimal |
| `BackupResume` | quiesced + durable backup, crash-reset `work` → boot resume point | 10 | replay, minimal |
| `MigrateResume` | Pair `count=1` + may_commit, crash-reset `work` → prefix resume | 12 | replay, minimal |

### Gate 3 — ablation (the B3 gate has teeth)

`cfg/ablate_b3.cfg` sets `StrictReceipt = FALSE`, i.e. the pre-B3 reconciler.
TLC **must fail** and does: it reaches `run = "stuck"` via
`Reserve → Prepare → Claim → RetireRollback → Crash → ReopenStuck`
(416 generated / 214 distinct before the counterexample stops the run). The same
trajectory is recoverable under the strict config, which Gate 2 covers for the
whole graph.

### Gate 4 — orthogonal single-line mutant kill matrix

`tools/mutant_matrix.py` writes isolated copies under `build/mutants/<id>/`
(the checked-in `UnifiedCutover.tla` is never modified), perturbs exactly one
guard/assignment line (each `old` anchor occurs exactly once), runs TLC against
all nine invariants, and re-runs the fixed point on the mutant graph. A mutant
is valid only when it kills **exactly its directed target** and no unrelated
invariant. Result:

| Mutant | Perturbation | Killed invariant(s) | FP gate |
| --- | --- | --- | --- |
| M1 | allow `RenameWatch` after `committed` (B1) | `I7_ClaimBeforeWatch` only | 24 no-exit |
| M2 | `Confirm` clears the marker while still committed (B2) | `I7_CommittedMarker` only | 407 no-exit |
| M3 | force `ReopenStuck` despite strict receipt (B3) | `I5_NoStuck` only | 264 stuck |
| M4 | commit with `count < Last` | `I3_AllTracksBeforeCommit` only | — |
| M5 | cross the fence without the paired backup | `I1_BackupBeforeGen` only | — |
| M6 | `Unclaim` ignores a committed `.watch` artifact (B2) | none | **fixed point killed** (485 no-exit) |
| M7 | route a pre-fence `quiesced` crash state into `hold` | `I5_RecoveryExit` only | — |

M1–M5 and M7 each kill precisely one safety invariant; M6 is an invariant-silent
mutation that the reverse fixed-point gate catches. M7 is the anti-vacuity
witness for the corrected `I5_RecoveryExit` hold branch: before the precedence
fix the hold conjunct was nested inside the `run = "end"` implication and was
vacuous, so no mutation could be caught there. The matrix script exits 0 only
when the actual kill sets equal the declared expectations.

## Trace refinement

The model is also checked against **real Go drill executions**. The
`cutovertrace` package (`server/internal/upgrade/cutovertrace/`,
`//persona:layer testkit`) is an opt-in JSONL recorder:

- set `PERSONA_UPGRADE_TRACE_OUT` to a directory (one `<scenario>.jsonl` per
  recorder) or to a `.jsonl` file (append stream); unset/empty disables it
  entirely, so production and ordinary tests pay nothing.
- each checkpoint records only a **normalized closed-vocabulary projection**
  (topology, phase, marker, image, run posture, work point, receipt/evidence
  kinds, boolean flags, track sets, bounded ints) plus the action delta since
  the previous checkpoint. It never records paths, IDs, URLs, SQL rows,
  credentials or free text — privacy by construction.

The seam is wired into the existing controlled-cutover drills:

- `server/internal/upgrade/cutover_trace_drill_test.go` — full Hub rollback /
  boot-reconcile and mismatch-fails-closed paths (real journal, `os.Rename` to
  `.watch`, `Unclaim`, `RestoreAll`, `ReconcileNoAttemptPending`);
- `server/internal/hubcli/trace_drill_test.go` — real `update.Watch` claim
  barrier, `BootRecoveryForTest` Unclaim ordering, mismatch hold;
- `server/internal/hub/selfupdate_cutover_reference_test.go` and
  `server/internal/managerupdate/controlled_reference_test.go` — Postgres
  reference split-table drills emit `seed` checkpoints for journal-level
  preconditions.

`tools/trace_validate.py` parses the TLC DOT graph and replays each trace as an
existential frontier: observed fields must match a reachable node and each
action delta must cross a legal edge; unobserved fields are wildcards. A
`seed: true` checkpoint resets the frontier to all graph nodes (all reachable
from `Init`) because that fixture constructs its durable precondition through
the real API rather than replaying the prefix.

A single `.jsonl` output is an **append stream**: several scenarios, or repeated
runs of one scenario, are concatenated and every recorder restarts its own
`seq` at 0. The validator splits such a file at each `scenario` change or new
`seq == 0` boundary and validates every segment independently, rejecting a
non-contiguous `seq` run or a mixed-scenario segment as interleaving/tampering.
The `.watch` marker is refined into source-qualified `watchReserved` /
`watchReady` / `watchApplied` / `watchConfirm` values so `Unclaim` restores the
exact preemption marker (a reserved pre-watch marker stays `reserved`; the drill
asserts the real `pending.json` keeps `controlled_ready = false`). The trace
projection still records the filesystem token `"watch"`, which matches any of
those graph nodes.

The checked-in [`traces/`](traces/) corpus has **17 files / 33 checkpoints**
from real runs (4 full from-`Init` paths plus the Postgres/seed fragments). The
suite additionally regenerates the five DB-free traces from current Go code.
Both sets validate as `INSIDE`. The `--tamper-selftest` mutates genuine traces
(illegal first action, skipped transition, receipt downgrade, forged
committed+watch+up state, forged stuck terminal, unknown action) and asserts
every illegal step is rejected immediately. The same self-test builds
multi-scenario and same-scenario repeated-append files, asserts they split into
two valid streams, and asserts an empty file, a `seq` gap, fine-grained
interleaving and a tampered second segment are all rejected.

## Running it

```sh
# Full suite (downloads + SHA-verifies the pinned jar if none is present).
bash server/internal/upgrade/spec/tools/run_suite.sh

# From the repository root, the CI lane entry:
bash scripts/ci/upgrade_formal.sh

# Use a preinstalled jar:
TLA2TOOLS_JAR=/path/to/tla2tools.jar bash scripts/ci/upgrade_formal.sh

# Also regenerate the Postgres reference traces (needs a disposable database):
PERSONA_TEST_DATABASE_URL='postgres://user@/db?host=/var/run/postgresql' \
  RUN_PG_TRACES=1 bash scripts/ci/upgrade_formal.sh
```

Outputs are written under `build/` (git-ignored): TLC logs, `graph.dot`,
`graph-report.json`, `anchor-report.json`, `mutant-matrix.json`, per-mutant
logs/graphs, and trace reports.

### CI gating

`.github/workflows/upgrade-formal.yml` runs this suite only when upgrade
state-machine paths change (`server/internal/upgrade/**`,
`server/internal/update/**`, `server/internal/hub/selfupdate*.go`,
`server/internal/hubcli/**`, `server/internal/managerupdate/**`, the spec and
the gate itself). Ordinary PRs do not start the job. The jar is cached under a
key that embeds its SHA-256 and is checksum-verified on every run.
