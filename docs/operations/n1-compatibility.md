# N-1 compatibility gates

Blue-green cutover and rolling upgrades run the previous stable release (N-1) against the schema and settings this
checkout writes. Three gates keep that true. Each one states what it does not cover.

## 1. Migration gap rules

`scripts/ci/migration_contract_check.py` and `server/internal/db/migration_contract.go` (`CheckEmbeddedMigrations`) apply
the expand-only rules to every migration. They also apply the gap rules below to every migration that has not shipped:
a migration is gap-checked when the base ref does not have it, whatever its version or timestamp. The rules reject:

| Rule | Form rejected |
| --- | --- |
| `add_constraint_unique_fk_exclude` | `ADD CONSTRAINT ... UNIQUE / FOREIGN KEY / EXCLUDE` on a table N-1 reads |
| `add_check_constraint` | a new `CHECK`, as `ADD CONSTRAINT`, or inline in `ADD COLUMN`, on such a table |
| `create_unique_index` | `CREATE UNIQUE INDEX` on such a table |
| `create_trigger` | `CREATE TRIGGER` on such a table |
| `replace_function`, `drop_function_or_trigger` | `CREATE OR REPLACE FUNCTION/PROCEDURE`, `DROP FUNCTION/TRIGGER` of one an earlier migration created |
| `data_delete` | `DELETE FROM` such a table |
| `data_update` | `UPDATE` of a column the same migration did not add |

"Such a table" is one N-1 may already read. A table is exempt only in the file that creates it: a later migration that
alters it is checked, because the creating migration may have shipped by then.

**What "shipped" means.** The base is the tip of `CI_BASE_SHA` (else the default branch), not the merge-base: a PR from an
older main is judged against the current main. Python takes the shipped set from the base's files. Go has no base at test
time, so it reads `server/internal/db/migration_grandfathered.go`, a generated snapshot of every migration on main when it
was generated (`migrationGrandfathered`). A migration named in that list skips the gap rules; any other migration gets
them. Gap-checking is by membership, so the migration's version or timestamp does not decide it. Out-of-order merges
therefore pass, and a backdated migration cannot dodge the rules by its name. The runner applies unrecorded migrations in
name order and does not refuse late ones, which is why the rules apply to such a migration in full.

**Maintaining the snapshot.** `python3 scripts/ci/migration_contract_check.py --write-grandfathered --base origin/main`
regenerates the file from the base. Nothing in a PR needs it: a migration merged later is simply gap-checked by Go too,
which is harmless because it passed the gap rules on its own PR. Regenerate to keep the Go test's work small.
The check refuses any listed file the base does not have, so a PR cannot exempt its own migration through the list.
`TestGrandfatheredListNamesEmbeddedMigrations` fails if a listed name is not an embedded migration.

The base-dependent checks need a base. The script fails without one (`CI_BASE_SHA`, `--base`, or a fetched default branch).
Without a base, the Python checker falls back to the Go list.

Freshness is per file: a table created in one migration is exempt only in that migration (checked in both Python and Go).
Functions and triggers work the same way. One that no earlier migration created is new to N-1, so `CREATE OR REPLACE` or
`DROP ... IF EXISTS` of it is not a finding, even when the drop comes before its `CREATE` in the same file. Once a
migration has created it, a later migration that replaces or drops it is checked. A trigger is identified by its name and
table. A `DROP` this checker cannot read counts as a drop of an existing object. `create_trigger` does not change: a
trigger on a table N-1 already has is a finding whether or not the trigger is new.

Not covered: an `INSERT ... ON CONFLICT DO UPDATE` (it is an insert to the rules), a `DO` block the parser cannot
read (its DDL is checked as far as it can be split), whether a new constraint's data actually conflicts, and a function
or trigger created outside the migrations (no server code creates one today).

## 2. The N-1 job

`scripts/ci/n1_compat.py` runs in the `build` lane of `scripts/ci/server.sh`:

1. Picks the previous stable release (`N1_PREVIOUS_TAG`, else the newest `vX.Y.Z` tag not at HEAD). Tags must be fetched.
2. Starts a disposable Postgres (or uses `PERSONA_N1_DATABASE_URL`).
3. Replays the frozen wire corpora on this checkout. For `v0.16.0`, it also records the typed messages and node
   handshake in the tag's worktree and compares them with the frozen entries. Live app captures are separate:
   the type recorder cannot reproduce a Web client or a running Hub.
4. This checkout migrates a fresh database (`TestN1CompatMigrate`).
5. The previous release's tree, in a temporary worktree, gets `server/internal/db/n1_compat_test.go` and runs
   `TestN1CompatProbe`: `db.Open` on the migrated database must succeed (the older build keeps running on newer
   migrations) and `SettingsPrefix` must read.

Not covered: the previous release's full `server/internal/db` test suite against this schema (its test runner creates its own
database), the running Hub and Managers, or business writes. Use the opt-in `client-compat` scenario in
`docs/operations/testing.md`, "Controlled upgrade cutover drill", for the live upgrade and rollback checks.

## 3. Settings shapes

Settings values are JSON. An older build that reads a value into a struct and writes it back drops the members it does not
know (`db.Setting` decodes into the caller's type). `server/internal/settingshape` fixes this going forward:
`settingshape.Preserving[T]` keeps the undeclared members verbatim and writes them back.

- Wired so far: `assistant.rule_suggestions` (`ruleSuggestBook`, read and written through `settingshape.Preserving` in
  `rule_suggest.go`, so a read-modify-write keeps members a newer build wrote beside `not_now`).
- `settingshape.CheckRoundTrip[T](fixture)` is the contract check for a registered key: a golden fixture must round-trip
  exactly, and a member the type does not declare must survive. The registry (key, type, fixture) is not in the tree yet:
  the `assistant` root package is at its test-line limit (`archguard` `TestAssistantRootOnlyShrinks`), so its test has to
  live in a component package once `ruleSuggestBook` can move there. That is the next step.
- Not yet wired: the other struct-typed settings in `server/internal/assistant` (outbound identity, task review dismissals,
  agent archives, origins, card ledgers).

Not covered: a build that is already released (N-1 itself) still drops unknown members when it writes a value. That is why
the hot-rollback claim stays off until the N-1 release carries the wrapper. The registry does not run against that
release's types.

### Manager map cutover

1. Deploy the reader to both slots with `PERSONA_SETTING_MAP_WRITES` unset. The migration seeds
   `setting_map_entries`. Complete JSON objects in `settings` remain authoritative and readable by N-1.
2. Only after all serving, draining and rollback processes understand both formats, set
   `PERSONA_SETTING_MAP_WRITES=1` on the manager. The first update of each map reconciles the current
   document under its parent lock. A string header then selects the member rows.

Before returning to an older reader, disable split writes and release the active writer lease.
After a crash, a reader-capable manager with the flag off restores the documents during lease takeover.
Keep old readers stopped until the following query on the manager database returns no rows.

```sql
SELECT key FROM settings
WHERE key IN ('sessions.archived', 'assistant.acceptance', 'assistant.todo_stages')
  AND value = '"setting_map_entries"'::jsonb;
```
