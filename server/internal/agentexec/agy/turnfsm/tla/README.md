# AGY turn reconciliation model

This directory holds the clean-room TLA+ model for the Antigravity cross-process
turn lifecycle addressed by issue #35511 (PR 2), together with its TLC
configuration files. It is the formal anchor for the JSONL edge cross-check in
`scripts/ci/agy_trace_check.py`.

## Files

- `AgyTurnRecon.tla` — the state machine: durable queue ledger, admitted
  generation fence, foreground/background settle, Send-Now/Stop escape and
  crash/reconcile recovery. `CONSTANT FIXED` selects the PR-2 semantics
  (`TRUE`) versus the pre-fix observed behaviour (`FALSE`).
- `cfg/normal.cfg`, `cfg/crash.cfg`, `cfg/deadlock.cfg` — must pass with
  `FIXED = TRUE`.
- `cfg/actual*.cfg` — the pre-fix `FIXED = FALSE` runs; the per-invariant
  configurations document which invariant the old behaviour violated.
- `cfg/probe_*.cfg` — witness probes that must find a counterexample.

## Edge alignment

The transition action names in the `NormalNext`/`FaultNext` unions are the
authoritative allowed-edge set. `scripts/ci/agy_trace_check.py edges` parses
them and asserts they equal the `Edge*` constants in
`../trace.go`. The CI path gate runs this drift check and validates a trace
export produced by `TestTraceExport` (`AGY_TRACE_OUT=<file>`).

## Running TLC

TLC is not vendored here: `tla2tools.jar` is a large third-party binary and is
deliberately not committed. Download the official TLA+ tools release and run,
for example:

```sh
TLA_JAR=/path/to/tla2tools.jar
java -cp "$TLA_JAR" tlc2.TLC -workers 4 -config cfg/normal.cfg AgyTurnRecon.tla
```

Run each `cfg/*.cfg` from this directory. The `normal`, `crash` and `deadlock`
configurations must finish without a violation; the `probe_*` configurations
are expected to report the named counterexample.
