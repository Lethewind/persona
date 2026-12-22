# Per-Group Claims Rollback and Recovery Runbook

## Background

`Entry.Claims` (`json:"claims,omitempty"`) stores per-group sighting sets inside `state.json`, and v2 event records in `events.jsonl` / `events-archive/` record `cl_obs`, `cl_forget`, and `cl_set` patches.

Because `encoding/json` ignores unknown fields on unmarshal, rolling back to a binary built before `Entry.Claims` existed is safe at runtime: the older binary loads `state.json` normally and continues serving existing readers unchanged. However, the first time the older binary saves `state.json`, the unknown `"claims"` field is omitted from the rewritten `state.json` (while historical `cl_*` records remain in `events.jsonl` and `events-archive/`).

The first time a claims-aware binary commits at least one entry carrying `Entry.Claims` via `Store.Save`, it creates an empty sidecar marker `claims-written.marker` (mode `0600`) in the state directory. Older pre-claims binaries ignore this marker and leave it in place across rollbacks.

## Event Log Retention Window

`events.jsonl` is **not** retained indefinitely:

- Active `events.jsonl` rotates automatically when it exceeds **16 MiB** or crosses a calendar month boundary into `events-archive/events-YYYY-MM-NNN.jsonl.gz` (with sidecar `.meta.json`).
- `Store.PruneEventArchives` deletes the oldest archived segments once the archive exceeds **12 months** of age or **256 MiB** total compressed size.

Because of this bounded retention window, an entry whose baseline `Entry.Claims` or `cl_set` event aged out of `events-archive/` cannot be replayed losslessly from events alone.

## Automatic Startup Recovery

When a claims-aware binary starts in read-write mode (`!readOnly`), startup checks `curate.NeedsClaimsRollbackRecovery(st)` and runs `curate.RecoverClaimsFromEvents(st)` before publishing the first snapshot:

1. **Zero-I/O skip for steady-state and fresh upgrades**: Startup returns immediately without reading `events.jsonl` or `events-archive/` whenever `state.json` is empty, at least one hot entry already carries `Claims != nil`, or `claims-written.marker` does not exist in the state directory (e.g. a first upgrade that has never persisted `Claims` yet).
2. **Legacy preservation**: Entries that have `Claims == nil` and never recorded any `Entry.Claims` or `cl_*` event remain `Claims == nil` (unchanged legacy state).
3. **Two-pass bounded-memory replay**: When recovery triggers (`claims-written.marker` exists and every hot entry has `Claims == nil`), recovery streams `events-archive/` (oldest first) plus `events.jsonl` in two passes:
   - Pass 1 scans raw event bytes to collect only missing entry IDs that have at least one `claims` or `cl_*` record, skipping JSON decoding for legacy-only entries.
   - Pass 2 replays only those candidate entries, retaining compact 5-field evidence stubs (`Source`, `Ref`, `Day`, `N`, `Seq`, capped at 60 rows per candidate entry) plus the candidate's reconstructed `Claims` in memory — proportional to the number of claims-bearing entries rather than the entire event archive or full quote payloads — and validates each reconstructed store via `ReadableFor(e.Evidence)`.
4. **Conservative fallback**:
   - If the baseline was pruned by archive rotation (`archive_truncated`), or if the older binary added/removed evidence rows during rollback (causing `seen_mismatch`), recovery freezes a conservative legacy group via `entry.LegacyClaims(e, entry.ClaimBirthChannel(e))` (`refrozen`) and logs the count.
   - If `entry.LegacyClaims` rejects an entry because its legacy validity date is outside the key date domain, `Claims` remains `nil` (`refused`) so future readers fall back to entry-level fields.
5. **Persistence**: When `rebuilt > 0` or `refrozen > 0`, `state.json` is saved immediately and the summary (`rebuilt`, `refrozen`, `refused`, `archive_truncated`) is logged.

## Operator Checklist

### Before Rolling Back to an Older Binary
1. Stop the extension cleanly so `state.json` and `events.jsonl` are flushed.
2. Take a timestamped backup copy of `state.json`, `events.jsonl`, `events-archive/`, and `claims-written.marker`.
3. Deploy and start the older binary. Existing readers are unaffected.

### When Upgrading Back to a Claims-Aware Binary
1. Stop the extension cleanly.
2. Start the claims-aware binary and check startup logs for:
   ```text
   enkeep-memory: claims rollback recovery: rebuilt=<N> refrozen=<M> refused=<K> archive_truncated=<T>
   ```
3. If `rebuilt > 0` and `refrozen == 0`, all hot per-group claims were restored losslessly.
4. If `refrozen > 0` or `archive_truncated > 0`:
   - Entries counted in `refrozen` hold conservative `ss=legacy` groups (matching pre-claims read behavior without widening).
   - If finer per-group fidelity is needed for specific days, queue targeted day re-reads (`enkeep_rerun`), which execute the authoritative forget-then-insert day re-read contract.
5. Before rollout, run `memprof -mode claims` on an offline copy of a state directory to record offline-copy claims heap and round-open footprint measurements:
   ```text
   enkeep-memory memprof -state-dir <copied-state-dir> -mode claims
   ```

## Known Limitations

- **Bounded archive retention**: Event archives older than 12 months or exceeding 256 MiB compressed are pruned; recovery past that window falls back to conservative legacy freezing (`refrozen`).
- **Hot entries only**: Automatic rollback recovery reconstructs hot entries in `state.json` only. Cold-tier archive segments rewritten by an older binary are not reconstructed by startup recovery and fall back to legacy freezing when faulted in or read. If every claims-bearing entry later migrates to the cold tier leaving zero hot claims while `claims-written.marker` remains present, startup runs the harmless two-pass scan and finds no hot claims to rebuild.
- **History lane standalone entries**: Entries committed directly by the history lane (`historyStateSink`) are standalone all-history entries (`era=history`) stored without pre-populated `Claims`; future claims readers freeze them conservatively on read with equivalent semantics.
- **Mid-rollback evidence edits**: Evidence rows added or removed by an older binary cause `seen_mismatch` against replayed claims, triggering conservative legacy freezing (`refrozen`).
- **Out-of-domain legacy dates**: Entries whose legacy `ValidFrom`/`ValidTo`/`Vt` strings are not valid `YYYY`, `YYYY-MM`, or `YYYY-MM-DD` dates cannot be frozen (`refused`) and stay on entry-level fallback.
- **Degraded flag after partial-refusal restore**: When a partial model refusal restores a pre-round legacy group (`ss=legacy`), that restored legacy group retains `dg=true` (reading semantics are unchanged, and the next full successful read would set `dg=true` as well).
- **Same-day manual daily pass window**: When manually running a daily pass for *today*, fast-path observations from new messages arriving after a unit finishes digesting and before the daily pass publishes are suppressed by the round's authoritative-read epoch (their evidence rows are still retained) and are picked up by the next nightly authoritative read.
