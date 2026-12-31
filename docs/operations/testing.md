# Testing

## Commands

```sh
cd server && go test ./... && go vet ./...                    # server
SIM=$(scripts/app/sim-boot.sh "Persona Tests <issue number>")              # your own simulator, slim boot ("Simulators")
cd apple && xcodegen generate -q && xcodebuild -project Persona.xcodeproj -scheme Persona \
  -destination "id=$SIM" test   # iOS unit tests (ChatStore, ScreenParser, phone tool registry)
./scripts/app/sim.sh [--with-watch] [-openSession <machine>/<id>]     # run in simulator, pair automatically to the real hub ("Development builds")
cd apple/Packages/PersonaKit && swift test                             # PersonaKit unit tests: directly on Mac, no App build or simulator
cd apple/Packages/PersonaWire && swift test -Xswiftc -warnings-as-errors # PersonaWire unit tests, warnings as errors as CI runs them
cd apple/Packages/PersonaModuleAPI && swift test -Xswiftc -warnings-as-errors # module contract and registry (#13432, docs/apple/ios.md "Modules")
python3 -B scripts/test/test_sim_boot.py                               # sim-boot.sh (fake xcrun / simslim, no simulator)
(cd web && npm run build && npm run test:e2e)                          # P0 Playwright UI suite against local vite preview
n=0 failed=""; for f in $(find scripts -name 'test_*.py' -not -path '*/node_modules/*' | sort); do grep -q unittest "$f" || continue; n=$((n + 1)); (cd "$(dirname "$f")" && python3 -B -m unittest -q "$(basename "$f" .py)") || failed="$failed $f"; done; echo "$n suites, failed:${failed:- none}"; [ -z "$failed" ]   # all Python suites in scripts/, like CI (it skips files that never mention unittest); any failure exits nonzero
```

## Hosted CI

**PR Fast Guards** (`.github/workflows/pr-fast-guards.yml`) is the hosted workflow that runs on every PR's synthetic
merge (`HEAD^1` + `HEAD^2`). It compares against `HEAD^1` and checks that `HEAD^2` is the PR head. The first parent
supplies the guard scripts and Core path rules. The static job (`Python Static Delta Guards`) checks the privacy diff,
changed ratchets, changed Go files, affected migrations and Agent guides. Copy, review-round names and enum-like column
guesses give warnings. Raising a baseline still fails. Core-path metadata is advisory in `core-change-check.py`. Adding
a label or editing the PR reruns the checks. Local merge checks (`scripts/hooks/merge-pr.sh`) retain their own rules.

When a PR changes Go, schema, SDK, fixture or guard-read doc inputs, two Go delta jobs run in parallel without Postgres
and report into the **`Go archguard Delta Gate`** aggregate job:

- **`Go archguard Checks`** (`server/**`, `schema/**`): runs `./internal/archguard/...`.
- **`Go Cross-Cutting Guard Delta Gate`** (`server/**`, `schema/**`, `sdk/go/**`, `sdk/ts/**`,
  `spec/fixtures/token-count/**`, `spec/fixtures/injected/**`, `docs/assistant/prompts.md`, `docs/extensions/**`,
  `web/src/lib/kb-map.ts`, `apple/Persona/Views/Knowledge/KBTopics.swift`,
  `android/module/knowledge-ui/src/main/kotlin/persona/module/knowledge/KnowledgeMap.kt`,
  `harmony/entry/src/main/ets/core/KnowledgeMapOutline.ts`, `scripts/ci/wire_types_baseline.json`,
  `scripts/ci/archguard_delta.py`, `.github/workflows/pr-fast-guards.yml`): runs the cross-cutting Go guards that break
  in packages a PR did not touch — whole-package guards (`internal/i18n`, `internal/lazyre`, `internal/tzguard`,
  `internal/hub/storeguard`, `plugins`, `internal/prompts`, `internal/mcptoolgolden`, `internal/extension/conformance`,
  `internal/assistant/tooltelemetry`), binary link and policy guards (`cmd/persona-hub`, `cmd/persona-manager`,
  `cmd/persona-node`, `cmd/personad`, `internal/update`, `internal/upgrade`, `internal/hubcli`), the Lark migration
  inventory (`internal/modules/lark -run '^TestLarkMigrationInventory$'`), hub architecture and MCP tool golden guards
  (`internal/hub` with `-dwarf=false -ldflags=-w`), and the shard-tagged assistant prompt size/budget/golden guards
  (`internal/assistant` with `-tags assistant_shard,assistant_tools_prompts,assistant_supervise,assistant_approvals_asks`
  and `-dwarf=false -ldflags=-w` so the test binary stays well within the 16 GiB hosted runner). Docs-only PRs that do
  not touch a guard-read doc skip both Go jobs.

Both Go jobs use delta semantics (`scripts/ci/archguard_delta.py`): a passing run needs no second checkout, and every
`-run` alternative and whole-package target must execute at least one top-level test on HEAD or fail closed. On failure,
only non-panicking failing packages and tests rerun in a temporary checkout of the first parent. A test ending in a
panic on HEAD is never inherited (remaining unrun tests in the panicked package are listed with `go test -list` and
executed in fresh follow-up processes, or the gate fails closed). Package-level runtime crashes outside any test (such
as a `TestMain` teardown `panic:` or runtime `fatal error:`) are likewise never inherited from the base, so while
`main` has a package-level crash every triggered lane run fails closed until `main` is fixed. A non-panic failure with
identical or non-increasing diagnostics already present on the base prints a warning, while any new failing test, extra
error or continuation line (such as multi-line diagnostics in `TestHardcodedChineseBaseline`,
`TestHardcodedTerminalBaseline`, and `TestDefaultIdentityPromptsUnchanged`), raised count, panic, missing `-run` match,
or build/incomplete failure fails the job and fails `Go archguard Delta Gate` (even when `Python Static Delta Guards`
also failed). Run these from a checkout of the merge to reproduce the delta checks:

```sh
python3 scripts/ci/changed_ratchets.py --pr-static --base origin/main --head HEAD
python3 scripts/ci/archguard_delta.py --base origin/main
python3 scripts/ci/archguard_delta.py --suite cross-cutting --base origin/main
```

`scripts/ci/affected.sh` is a local and dedicated-runner entry point, not a hosted GitHub PR workflow. The active
`main` ruleset currently requires only `All available release-PR checks passed` (skipped on non-release PRs); once
`Python Static Delta Guards` and `Go archguard Delta Gate` are added as required checks there, any failure in either
the archguard or cross-cutting guard lane blocks merges through `Go archguard Delta Gate`.

**Core UI Governance** runs on every PR, independently of full CI. Maintainers can also dispatch
`.github/workflows/ui-governance.yml` with an open PR number. A depth-two checkout contains the synthetic merge and its
parents. The job requires exactly two parents. On PR events the second must match the PR head. The first is the
base used for the merge, which can be newer than the event's base. With `blob:none` and non-cone sparse checkout
of `/scripts/ci/`, the job archives the first parent's guards and reads the merge as Git objects. No client or Go build runs.
The merge hook runs the same gate as part of the full changed ratchets; `pr_watch_verify.py` uses `--ui-only` in
`semantic_only`. From a trusted checkout containing both commits, reproduce it with:

```sh
python3 -I -B scripts/ci/changed_ratchets.py --ui-only --base origin/main --head HEAD
```

The [incremental checks](../architecture/core-ui-governance.md#incremental-enforcement) cover shared shell and
action slots, placement parity and hidden defaults across nine device scopes, legacy default exposure, top-level
Settings categories and navigation ownership. Existing debt is not credit for another entry. Register new
optional entries as `hidden` in each supported scope. Moving from `hidden` to `more` or `pinned`, or from `more` to
`pinned`, fails even if client and server agree. Preserve protected defaults. For changes to existing entries, keep
their identities and bindings, and follow the [maintenance steps](../architecture/core-ui-governance.md#maintaining-a-change).

Only the Web header, its placement inputs, local children and action suppliers need Node.js. CI sets
`PERSONA_UI_FETCH_TYPESCRIPT=1` so the trusted guard downloads just TypeScript at the base `web/package-lock.json`
version, verifies the tarball's SHA-512 integrity and extracts only the compiler to a temporary directory. It never
runs npm, lifecycle scripts or candidate code. Locally, the guard uses the trusted checkout's `web/node_modules/typescript`
and checks its version. If needed, run `npm ci --ignore-scripts` in that trusted `web/` directory or point
`PERSONA_UI_TYPESCRIPT` at the absolute path of a trusted `lib/typescript.js`. Native-only and unrelated changes
neither start Node nor download dependencies. Native checks read only affected builders and placement definitions.

Guard edits are named in the log, must preserve the guard files, and trigger parity under the trusted rules. Python edits
are syntax-checked, not executed. Exit 1 means a violation; exit 2 means verification was impossible. Resolve merge
conflicts, restore missing tools or inputs, or fix invalid host syntax and retry. Neither result is approval.

**Android release compile** (`.github/workflows/android-release-compile.yml`, #27133) runs the release APK's Kotlin
compile on PRs that change Android. Before it, that compile first ran in the release workflow's signed build: #26488
merged a break that `android-release.yml` hit about two hours later. A selection job reads the synthetic merge's diff
against its first parent, as Git objects only. When `android/`, `scripts/ci/android.sh`, the `scripts/ci/common.sh` it
sources or the workflow changed, the compile job runs `scripts/ci/android.sh --lane compile-release`:
`:app:compileReleaseKotlin`, the Kotlin `:app:assembleRelease` compiles,
with the CI lanes' placeholder application id. It installs no NDK or Rust targets and runs no native build, lint, tests or
signing, and it only restores Gradle caches. `native/app-core` is not an input: the Rust core's Kotlin binding and its
generated codecs live under `android/`. The workflow runs on every PR so that `Android release Kotlin compile` can be a
required check (branch protection is an administrator's setting): GitHub counts a job its condition skipped as passed,
whereas a path filter on the trigger would leave the check pending on other PRs. Only an explicit "no Android change"
skips it; a selection that fails or finds no two-parent merge compiles. Reproduce it locally with the same command
(JDK 21 and the SDK platform and build tools only); on Windows it runs in Git Bash from a `subst` drive
(`docs/android/android.md`, "Windows host").

Before merging a PR, run the relevant
commands in `docs/operations/development-workflow.md` ("Build and verify") locally, inspect required screenshots and run `scripts/privacy_check.py`. The `CI required` check is
not a PR gate. A scheduler explicitly dispatches full CI on the latest `main`; a failure is fixed separately. Local PR verification
and scheduled post-merge CI are both required operational checks, not substitutes for one another. The independent
`main-verify-fix-loop` (`docs/operations/main-verification.md`) also checks new main commits for Go build/vet and repository-rule
failures and opens a bounded repair PR; the PR semantic-review/merge watcher does not repeat those full checks or own main repairs.

`ci.yml` runs automatically on `pull_request` (`opened`, `synchronize`, `reopened`, `ready_for_review`) and `push` to `main`,
and also accepts `workflow_dispatch`. Automatic runs select lanes from the diff (`lanes=auto`), exclude the `apple` (macOS) lane,
pass `linux_only: true` to `desktop-test.yml` (skipping macOS, Windows and the multi-OS update matrix), and keep `server` on its
compile/core-only checks (`server_tests: false`) so only self-hosted Linux lanes run automatically. On `pull_request`, `paths.py`
compares against the synthetic merge's first parent (falling back to `pull_request.base.sha`); on `push` to `main`, it compares
against `event.before` (falling back to `HEAD~1` for an all-zero SHA). Manual `workflow_dispatch` keeps `full` defaulting to **true**,
so a plain dispatch runs every platform lane (including `apple` and full Desktop) even on unchanged `main`; path filtering cannot
silently turn a default manual run into a collection of skipped jobs. Set `full=false` to use `lanes`: `all`, `auto` (diff against
`origin/main`), or comma-separated `server,web,android,apple,core,runtimes,desktop,scripts`. `base` overrides the comparison for
`auto`. Unknown lane names fail. Inspect selection locally with `python3 scripts/ci/paths.py --all` or
`python3 scripts/ci/paths.py --base origin/main`.

```sh
gh workflow run ci.yml --ref main -f full=true                       # full suite (the default)
gh workflow run ci.yml --ref main -f lanes=all -f full=false         # equivalent explicit lane choice
gh workflow run ci.yml --ref <branch> -f full=false -f lanes=server,web
gh workflow run ci.yml --ref <branch> -f full=false -f lanes=auto -f base=<commit>
gh workflow run web-ui-e2e.yml --ref <branch>                        # P0 Playwright Web UI suite (manual only, never runs on PRs)
gh workflow run apple-test.yml --ref main -f lane=ios                # iOS and embedded Watch
gh workflow run apple-test.yml --ref main -f lane=macos
gh workflow run pr-needs-issue.yml --ref main -f pr_number=<number>  # metadata enforcement
```

Each lane has its own reusable workflow. **CI required** is `scripts/ci/required.py` (tests in `scripts/ci/test_ci.py`): it fails
unless path selection and guards succeeded, every selected lane succeeded and every unselected one was skipped.
All workflows except the image publisher accept only `workflow_dispatch` and, for reusable platform workflows, `workflow_call`.
The image and Release publisher additionally retains `push` for **`v*` release tags**: Docker installations use its version and `latest` images, and the same tag gets a GitHub Release.
No branch push or PR starts it. The issue-link Action also requires explicit dispatch from the default branch with a PR number.

The `changes`, `guards` and scripts jobs avoid `fetch-depth: 0` (which would download every remote branch and tag, including
every screenshot branch). `changes` (**Manual path selection**) uses a shallow `fetch-depth: 2` treeless (`filter: tree:0`)
non-cone sparse checkout of `/scripts/ci/` and `/scripts/mock/mock_domains.py` and fetches only the comparison base on demand
via `scripts/ci/paths.py --fetch-base` (expanding sparse-checkout to `/web/` and `/schema/` only when auto-selection needs
`web_inputs()`). `guards` (**Manual repository guards**) uses a shallow `fetch-depth: 20` checkout plus
`paths.py --fetch-base --fetch-full-range`, while the scripts shards use `fetch-depth: 20` plus a
targeted `paths.py --print-base --fetch-base --base origin/main` step so standalone branch dispatches still resolve
`git merge-base HEAD origin/main` (#11489, #12753, #50730, #51342). Orchestration-only jobs (`CI required` and
`android / Android exact-source result`) use single-file treeless shallow sparse checkouts (`fetch-depth: 1`, `filter: tree:0`)
for `/scripts/ci/required.py` and `/scripts/ci/android_result.py`, and the Android result job downloads run-bound lane receipts
concurrently with `actions/download-artifact@v4`. Git fetches a blob a check reads at the base when it asks for it, without a token (checkout has dropped it by then; the
repository is public). One such fetch is quick; a new check there that reads many old files one at a time (`git blame`, `git log -p`
over a long range) would wait on each, so it belongs in a job with a full checkout. A fetch can also fail, and then `git show` and
`git cat-file -e` fail just as they do for a file the base does not have. So a check that reads a file at the base decides whether
the file is there from the tree (`git ls-tree <base> -- <path>`, which needs no fetch) and fails when a listed file cannot be read;
counting a failed read as "not at the base" would skip a never-raise comparison and pass. The migration freeze, the sleep and
prompt-language ratchets and the counts table's base read work this way.

The `guards` job (**Manual repository guards**) runs `scripts/ci/guards.sh`, which runs every guard and lists the ones that failed at the end: repository/commit privacy and path safety, migration freeze, the sleep, web font, prompt-language, prompt-English, Core extension-name and wire types ratchets ("Count ratchets" below; the wire types ratchet uses the runner's Go, which fetches the toolchain `server/go.mod` names, so every run counts it whatever lanes were selected) and the no-CallKit source guard (`docs/operations/release.md`, "No CallKit").
It checks against the base the `changes` job (**Manual path selection**) resolved, so one run has one base. No platform lane needs it:
a failing guard says nothing about the platforms, so their results still come out, and **CI required**, which needs both
jobs, fails and names the guards. Before #12725 the guards ran inside `changes` and a guard failure skipped every lane.
An edit, deletion or rename of a `.sql` file already on the base under `server/internal/db/migrations/hub` or
`server/internal/db/migrations/manager` fails that check. Comment-only and whitespace-only edits pass; add a new migration instead.
A new file is named by the UTC second it is written, `YYYYMMDDHHMMSS_<name>.sql` in lower case (`$(date -u +%Y%m%d%H%M%S)_<name>.sql`),
a real time from 2026-11-18 00:00:00 UTC to a day after the check runs; a numbered `NNNN_<name>.sql` outside the frozen numbered
files (up to `0561`) fails, whatever the base. Of two files of one set that share a version on the base, one may be renamed
(`docs/server/server.md`, "Migrations").
The sleep (`scripts/ci/sleep_ratchet.py`; escape `// sleep-ok: <reason>`) and web font (`scripts/ci/web_font_ratchet.py`; use the
named sizes of `docs/design/task-cards.md` section 4.1) ratchets are in "Count ratchets" below; their docstrings say what counts.
Both ratchets, and the docs English-only one (#23256), also run when a PR merges (#7977): `scripts/hooks/merge-pr.sh` runs `scripts/ci/changed_ratchets.py --base <base sha> --head <head sha>`.
It reads only the Go test files and `web/src` sources the PR changes and the baseline entries it edits, from Git objects and as the
squash merge leaves them (`git merge-file` where `main` changed a file too), without a checkout. Each ratchet's own counting and
messages apply, the sleep ratchet's never-raise check included, and the merge is refused only when a file ends further above its
baseline than `main` has it; a file the PR leaves under its baseline merges, as the checkers pass it. A file `main` already fails is
left to its own fix unless the PR moves it further; a file both sides change in conflicting ways is left to the merge, which refuses
it. It does not hold a changed file to its count at the base the way the checkers' `--base` mode does. A new per-file ratchet goes
into that script's `RATCHETS` too. A PR that changes a Markdown file under `docs/`, a `CLAUDE.md` or an `AGENTS.md` also gets the checks that read the docs as a whole on its merge (`scripts/ci/merge_docs_checks.py`: `scripts/test/test_doc_paths.py`, `test_doc_sections.py`, `test_doc_go_paths.py`, `scripts/ci/claude_md_size_ratchet.py`; a check `main` already fails is left to its own fix). The Go files a PR adds or changes under `server/` and `sdk/go/` must be gofmt-formatted as the PR has them (`scripts/ci/merge_gofmt.py`, #23824: only CI's server lane checked formatting, after the merge). It also refuses a merge that raises any count baseline the PR edits (#22564; its docstring has
the reading of each format, moves and new ratchets): no count may rise and no entry, line or list item may be added.
With `lanes=auto`, the base defaults to `origin/main`; an explicit `base` is resolved to a commit once, in `changes`, and the guards use that commit.

Dispatched code runs with `contents: read`, without persisted checkout credentials, private config or new secrets. The issue-link
workflow uses metadata-only write permissions and runs only from the default branch. Image and GitHub Release publishing have `packages: write` and `contents: write` only in the publish job. CI concurrency keys isolate `pull_request` (by PR number, cancelling stale pushes), `push` (by branch, non-cancelling so
`main` push runs finish cleanly without colliding with manual dispatches), and `workflow_dispatch` (by branch plus `full`/`lanes`
selection); dispatches in the same group cancel stale pending/running work, while different selections stay independent. Reusable workflows retain their file-specific lane groups: deriving
a caller and callee's group only from `github.workflow` would let a called workflow cancel its caller.

Manual server matrices run all shards concurrently on self-hosted `persona-linux-heavy` runners (8 test shards and 6 check lanes); Android runs 4 lanes concurrently; the full scripts matrix keeps its own concurrency cap. All shards
still execute with `fail-fast: false`. Hosted queue time is outside
repository control and must be reported separately from test execution. Do not change repository settings/rulesets or procure paid or
self-hosted capacity as part of these controls.

With tests enabled (the default for a direct dispatch), `.github/workflows/server-test.yml` runs two matrices
side by side, so that a check that fails or runs out of time does not keep any test from running:

- **Test shards** ("Server \<shard>", `CI_SERVER_TESTS=only`): `node`, `managers`, `managers-large` and `other`, and
  `core-node`, `core-managers`, `core-managers-large` and `core-other`, the same four with `persona_core_only`. Each
  package belongs to one shard per configuration. `managers-large` has the partitioned `internal/assistant`,
  `internal/hub` and `internal/modules/voice`; `managers` has the packages under them.
- **Checks** ("Server \<lane> (no tests)", `CI_SERVER_TESTS=0`): what `scripts/ci/server.sh` runs in the `build`, `node`,
  `managers`, `other`, `core-node` and `core-other` lanes before the test fixture. `build` covers formatting, builds,
  vet, SDK checks and smoke tests; the others the builds without a module, the extension container and the core-only
  install.

By default `.github/workflows/ci.yml` passes `server_tests: false`. Then only the `build` and `core-other` checks run.
The core-only hub smoke test and package install check still use their own disposable Postgres databases.
Locally, `scripts/ci/server.sh all` runs the groups in sequence. The narrower `compile` check exits before any database setup.

Browser tests remain isolated from other packages. `internal/node` runs its roughly 4,300 serial tests in concurrent `go test -run '^(…)$'` partitions, split round-robin from `go test -list`: six on CI's runners, and as many as the usable CPUs up to twelve elsewhere (`internal/assistant` eight up to sixteen; `GO_PARTITION_CPUS` overrides the CPU count, and `scripts/test/test-server.sh` sets 4 so the hub keeps eight and six against its live Postgres, #26368). Every test runs in exactly one, and each partition keeps the shard's `-p` and `-timeout=10m`. Its two partitions reached about 569 and 572 seconds of test time before the unchanged 600-second lane stopped them with subtests still advancing (#12256); its tests mostly wait (about 1,060 s of test time on under a core and a half), and on the CI machine three partitions took 360 s where six take 186 s, without removing a test or lengthening a timeout. `internal/assistant` (about 4,100 serial tests, 570 s in one process on the hub machine, #7644; about 7,300 by 2026-11-22) runs the same way in eight partitions in the managers-large shard beside `internal/hub` and `internal/modules/voice`: its tests wait on timers and Postgres, not the CPU, and with the test database's `fsync` off eight finished within 165 s where three took up to 500 s. `internal/hub` (about 2,000 tests, 283 s in one process beside them) runs in three (112 s). In the other shard `internal/devices` (about 580 tests, 260 s in one process) and `internal/extmgr` (about 1,040 tests, 145 s) run in three partitions each (106 s and 59 s), beside the shard's other packages at `-p 4`. `scripts/test/go_partitions.py` holds the packages and their split for the shards, the release build (`scripts/release/build_hub_release.py`) and `scripts/test/test-server.sh` on the hub machine and `scripts/test/check-fast.sh`'s Go checks (through `scripts/test/go_test_partitioned.py`, which runs the partitions beside the other packages with the caller's flags and prints each partition's output whole when it ends; it also expands a `./<dir>/...` that covers `internal/assistant` with `go list`, leaving `internal/node` found there to its own split, #12765), so they cannot drift; each serial run had outgrown the ten-minute limits (#5328, #5594, #7644). A plain `go test ./internal/node`, as a PR verifier runs it (no `-run`, `-list`, `-bench`, `-fuzz`, `-v`, `-json`, coverage or profiles), splits itself the same way: its `TestMain` lists the tests and runs them round-robin in concurrent processes of the test binary, half the CPUs, at least three and at most six by default, prints each one's output whole when it ends, keeps go test's cache log, and fails when any partition does (`server/internal/node/partition_test.go`, #5734). A run with `-run` (the partitions above, a helper process) or with `NODE_TEST_PARTITIONS=1` runs in one process; `NODE_TEST_PARTITIONS=n` sets how many share the tests. Go module/build caches are keyed by exact Go version, the lane that saves them, dependency sums and
source inputs, with fallback keys to that lane's last one ("Server Go cache" below); `-count=1` keeps test execution uncached. Test-event summaries report the slowest real
tests, rather than inferring runtime from `Sleep` inside fake-clock tests, and end by repeating each failed test with its first lines
(from its panic, if any; a timeout's names the test still running) so an excerpt that keeps only a log's head and tail, like the
PR watcher's report, still says what failed (`scripts/ci/server-shards.py`). The full scripts suite splits complete sorted discovery
across two independently isolated jobs, scheduled one at a time; each has its own synthetic HOME and mock ports.

The shard's pre-compile warms only the non-partitioned packages (`go list -export -test` over the `rest` set, which compiles the
packages and their tests and links nothing: Go never caches a test binary, so the test runs link it again): the partitioned giant
packages (`internal/assistant`, `internal/hub`, `internal/modules/voice`, `internal/node`, `internal/devices`, `internal/extmgr`,
`internal/db`) are compiled by their own serial `go test -list .*` listing calls through the same `server_test_env.py` wrapper
and flags, so each giant test binary is compiled once in the warm/listing phase instead of once by the warm mega-process and again
by listing. The warm and listing budgets default to 1200 s and 900 s (`WARM_TIMEOUT_SECONDS` / `LISTING_TIMEOUT_SECONDS` in
`scripts/ci/server-shards.py`) and accept validated positive-integer overrides `PERSONA_SERVER_WARM_TIMEOUT_SECONDS` and
`PERSONA_SERVER_LISTING_TIMEOUT_SECONDS`; a timeout reaps the whole process group and prints a redacted, length-bounded tail of the
phase output (and the package whose listing timed out), so a kill at 124 names the stuck package instead of ending bare. The outer
`ci_run` limit in `scripts/ci/server.sh` is 3300 s for each shard in both configurations. The Go test timeout is
10 minutes per partition. The hosted job limit is 60 minutes.
The first applicable deadline wins. The core-only sample gate
(`scripts/ci/core-sample.py`) derives its expected `dist/<id>-<version>.tar.gz` name from `sdk/examples/quicknotes/persona-extension.json`
rather than pinning a version, matching `personad extension pack`'s manifest-derived filename.

The Web suite's default file-worker count is `min(8, max(availableParallelism() - 1, 1))` (`web/test-scheduling.ts`, #12458). Vitest otherwise starts one fork per host CPU; under a CPU quota that can leave dozens of processes initializing isolated module graphs at once. On main `c866b5a377`, Node 24.22.3 under a four-CPU quota and 8 GiB memory limit, the complete suite took 79.06 seconds with two concurrency-sensitive assertion failures at the default 63 workers, 448.08 seconds with three workers, and 175.31 seconds with eight workers. Eight preserved all 1,542 files / 17,295 assertions (one skip in each count) and reduced CPU time from 2,301.7 to 1,660.4 seconds. The cap does not remove or reuse isolated test environments, and explicit project or command-line `maxWorkers` settings still override it for diagnosis. Measure wall time, test counts and failures together when changing it; the 600-second Web test deadline stays unchanged.

Each Web test file runs in a fresh worker process that loads jsdom, React and Vitest's own runtime again. The workers run with Node's compile cache (`NODE_COMPILE_CACHE`, set by `testCompileCacheEnv` in `web/test-scheduling.ts` to `node-compile-cache` in the web package's `node_modules/.cache` unless the caller chose a directory), so a file reuses the bytecode V8 compiled for those files in an earlier one instead of compiling it again. Node writes the cache when a process exits, but Vitest stops each worker with `SIGTERM`, so `web/src/test-compile-cache.ts` (a setup file) writes it as each file's tests end. The cache changes no code that runs, only how it is compiled; `NODE_DISABLE_COMPILE_CACHE=1` turns it off. Importing jsdom, which every jsdom file does, took about 370 ms in a fresh process and about 260 ms from the cache (#23131).

`npm test` and check-fast's `vitest related` path run through `web/scripts/process-group.mjs`, which gives the test command a new process group on POSIX (an owned process tree on Windows) and starts an independent watchdog outside that group. The watchdog reaps the group after normal completion, on a deadline, or if the supervising parent disconnects, including after the parent's `SIGKILL`; the session also kills its own group if its watchdog disappears. The default deadline is 600,000 ms, 1,800,000 ms on Windows, and `PERSONA_WEB_TEST_TIMEOUT_MS` or `--timeout-ms` changes it (zero disables only the deadline, not exit cleanup); a run that reaches it says so and names the variable. Cleanup escalates from `SIGTERM` to `SIGKILL` after 250 ms and reports failure unless the owned group is empty. `web/scripts/process-group.node-test.mjs` creates its own worker and control fixtures for normal exit, timeout and abrupt parent death; it never selects processes by command name or by an existing terminal, bot or Agent session.

The deadline only reclaims a run that hangs, so it has to outlast a whole normal run. On Windows each file's worker costs several times what it does on Linux (#32596): on a 16-thread Windows 11 machine with Node 24.11.1 and the default eight workers, all 2,827 files at main 6d3b97926f took 1,155 s (`environment 4435.25s`, about 1.6 s of jsdom setup per file), and `npm test` stopped at the 600 s deadline; one Linux CI shard ran 1,413 files in 745 s with `environment 416.00s` (about 0.3 s per file). The gap is the cost of each file's fresh worker on Windows, measured with the same Node 24.11.1 on Windows and on Linux (WSL2): starting `node` takes 90 ms against 19 ms, reading each of the 837 files that importing jsdom loads 0.5–1.1 ms against 0.015 ms, importing jsdom 1.4–2.3 s against 0.17–0.2 s, and a zero-delay `setTimeout` waits 15.2 ms (the system timer tick) against 1.1 ms. Turning the compile cache off on Windows made importing jsdom alone about 0.4 s faster, but a single-worker A/B of 30 jsdom files showed no difference in wall or setup time beyond the noise, and one file timed out without the cache, so the cache stays on. Real-time antivirus scanning of `node_modules` may add to the file-access cost; checking whether the working tree is excluded needs administrator rights, so this was not measured.

**Why tests stay uncached.** check-fast, the CI shards, `scripts/test/test-server.sh` and the bounded runner's
commands below all pass `-count=1`, so no Go test result comes from Go's test cache; the build cache still serves
compilation. The test cache reuses a result while the test binary, its flags and the environment variables and files
the test process itself consulted are unchanged, and it checks those files only inside the module root, `server/`
(`go help test`). Server tests read inputs outside it (`spec/fixtures/` alone in 19 packages; `schema/`, `sdk/go/`,
`docs/`, `apple/` and `android/` sources), which are exactly the paths check-fast routes to the packages that read
them, and guards such as `internal/archguard` read the module through a child `go list`, whose reads are never
recorded. A cached run then repeats an old `ok` for a change that breaks the test, while a hit saves only seconds per
package, and only on packages the change did not reach
(`docs/lessons/testing.md`, "Go's test cache can repeat a pass the change broke").
A plain `go test` while editing is fine; a result reported as verification comes from `-count=1`.

Android runs twenty-three independently isolated lanes at once: five disjoint Android lint lanes (`lint-core-module` for `:core:*` and `:module:*`, `lint-feature-heavy` for `:feature:chat` and `:feature:settings`, `lint-feature-other` for the remaining `:feature:*` modules, `lint-app` for `:app`, and `lint-platform-spacepro` for `:platform:*`, `:spacepro`, and fallback Android modules), split build/guard lanes (`build-apk` for the debug APK and `:app:moduleGuard`, and `build-guards` for parallelized checker tests, i18n/token/motion/Compose/domain guards, and `build-logic :convention:test`), twelve disjoint unit-test lanes (`test-feature-chat-shots` and `test-feature-chat-core` splitting `:feature:chat` by complementary `**/*Shots*.class` include/exclude patterns, `test-feature-settings` for `:feature:settings`, `test-feature-assistant` for `:feature:assistant`, `test-feature-agents` for `:feature:agents`, `test-feature-other` for the remaining `:feature:*` modules, `test-core-hub` for `:core:hub`, `test-core-other` for the remaining `:core:*` modules, `test-modules` for `:module:*`, `test-app-debug` and `test-app-release` splitting `:app`'s Debug and Release unit tests in parallel, and `test-platform-spacepro` for `:platform:*`, `:spacepro`, and any fallback modules), split empty-module-list lanes (`core-alone-test` and `core-alone-lint` with `-Ppersona.modules=`), and two parallel disposable real-hub client lanes (`hub-edition-core-only` and `hub-edition-full`).
The parts are balanced by measured task time, and each lane runs its parts in one Gradle invocation, so the upstream compilation they
share runs once per lane rather than once per part (#3056, #50336, #50612, #50718, #50768, #50900, #51244, #51345, #51464). Module declarations are dynamically partitioned; unknown module prefixes
use a fallback part, while unsupported declarations fail rather than skip coverage. Every module's complete test selector retains all
variants. Gradle workers, intra-module test forks/recycling/heap, explicit Android Lint worker heap, and Terminal VT native build jobs remain bounded (`ANDROID_CI_MAX_WORKERS`, optional `ANDROID_CI_TEST_FORKS` via `-Ppersona.testMaxParallelForks`, optional `ANDROID_CI_TEST_FORK_EVERY` via `-Ppersona.testForkEvery` while preserving per-class `forkEvery = 1` isolation, optional `ANDROID_CI_TEST_MAX_HEAP` via `-Ppersona.testMaxHeapSize`, optional `ANDROID_CI_LINT_HEAP_SIZE` via `-Pandroid.experimental.lint.heapSize`, `PERSONA_TERMINAL_VT_JOBS` 1..16 defaulting to 2, and optional `ANDROID_CI_GRADLE_JVMARGS` / `ANDROID_CI_KOTLIN_JVMARGS` overrides on high-memory runners while keeping 16 GB local defaults in `android/gradle.properties`); build, content-addressed Terminal VT static archive (`~/.cache/persona/terminal-vt/artifacts`), split Go hub-edition caches (reusing the shared `server-go-mod-v2` module cache plus per-edition `android-hub-go-build-v2` caches trimmed via `scripts/ci/trim-go-cache.sh --prepare` and post-run trim), and public Robolectric dependency caches do not contain private config. Only APK-producing lanes (`full`, `build-apk`) or explicit `PERSONA_BUILD_COMMIT` runs embed per-commit `GITHUB_SHA` into `persona_build_commit`, keeping `:app` remote HTTP Gradle Build Cache keys commit-invariant on lint/test lanes, and `hub-edition-*` lanes overlap stripped `persona-hub`/`persona-manager` compilation (`-ldflags=-w`), disposable Postgres startup, and Gradle `:app` test-input warm-up. Preinstalled runner toolchains/caches skip redundant download steps with full fallback while replacing heavy full-home `setup-gradle` packing with a lightweight `modules-2` (JARs plus Maven `metadata-*`) and `generated-gradle-jars` cache (including a Space Pro cache variant populated by `test-platform-spacepro` for PICO Spatial BOM artifacts) backed by the cluster remote HTTP Gradle Build Cache (with deterministic `ThreadConstraint` partial-result canonicalization in `build-logic` so downstream `lintAnalyzeDebug` tasks hit remote cache reliably). Per-lane Gradle
profiles and test/lint reports are uploaded for diagnosis. An independent exact-source result job then verifies run-bound receipts from
all twenty-three lanes and publishes one aggregate artifact even when a lane fails or disappears; missing receipts are recorded as unavailable rather
than as passes or ordinary test failures, and release signing consumes only a verified aggregate. Local entry points without lane
options still run complete verification.
The Robolectric-heavy feature modules (`:feature:chat`, `:feature:agents`, `:feature:inbox`, `:feature:settings`) run unit tests
with a `1536m` heap, `forkEvery = 40`, and `-XX:+ExitOnOutOfMemoryError` so accumulated Robolectric resource/theme tables and
Compose state are periodically reclaimed instead of stalling in Full GC. A two-worker lane runs at most two test JVMs at once
(3 GB combined test-heap cap); the 4 GB Gradle daemon and non-heap allocations are separate.

| Platform / reusable workflow | Local entry | Checks | Hosted runner | Planning duration (warm / cold) |
| --- | --- | --- | --- | --- |
| Server / `.github/workflows/server-test.yml` | `scripts/ci/server.sh` | parallel `gofmt`, 6-way test-weighted LPT-sharded host and Windows `go vet` (`scripts/ci/server-vet.py`), complete Go tests against disposable Postgres 18, stripped throwaway builds (`-ldflags=-w`), Windows cross-build, the programs and tunnel tests with `server/build-tags.txt`, phase-split module-omission builds (`build-modules-1..10`) and tmpfs-backed `go test` shards (`build-modules-test-1..10`) (`scripts/ci/server-module-builds.py`), overlapped core-only hub smoke / Postgres / extension schema / SDK / sample tests sharing a `build-core` `persona_core_only` Go cache; hub route/architecture, prompts and hub i18n guards are Go tests; CI's routine dispatch runs the parallel build sub-lanes (`build-compile`, `build-vet-1`..`6`, `build-windows`, `build-windows-vet-1`..`6`, `build-tags`, `build-modules-1`..`10`, `build-modules-test-1`..`10`, `build-archguard`, `build-smoke`, `build-core-sample`, `build-schedule-sample`, `build-n1`) and `core-other` (core-only install from packages) without the test shards (`ci.yml`'s `server_tests`, off by default; a direct dispatch of `server-test.yml` runs everything across 8 parallel test shards and 45 parallel check lanes) | persona-linux-heavy | 1.5–2.5 min (PR warm) / 8–15 min (full warm) |
| Web / `.github/workflows/web-test.yml` | `scripts/ci/web.sh` | npm ci, dedicated lint/TypeScript/production/core-only build job, and complete Vitest in twenty disjoint LPT-balanced file shards (ordinary + staggered core-only) | persona-linux-heavy (build) + persona-linux-fast, twenty test shards | 1.5–2.5 min (warm) |
| Android / `.github/workflows/android-test.yml` | `scripts/ci/android.sh` | i18n/token/motion/Compose-budget/nested-exception checker tests, translations/literals, token, motion and Compose budget ratchets, nested exception name rules, all-module lint and unit-test variants, debug APK, empty-module-list and parallel real-hub checks | persona-linux-heavy, twenty-three lanes | ~1.5–3.2 min across twenty-three balanced lanes with remote HTTP Gradle build cache, complementary `:feature:chat` Shots/Core unit-test shards, split `:feature:assistant` / `:feature:agents` test lanes, deterministic lint partial results, explicit lint worker heap sizing, commit-invariant non-APK cache keys, cached Terminal VT static archives, split/trimmed Go hub-edition caches with overlapped Gradle warm-up, lightweight `modules-2` (JARs + Maven metadata, with a Space Pro variant) & `generated-gradle-jars` cache, and tuned parallel test forks (#50768, #50900, #51244, #51345, #51464); each shard's job timeout is 90 minutes, while individual checks retain their own timeout and final verdict |
| Apple / `.github/workflows/apple-test.yml` | `scripts/ci/apple.sh ios` and `scripts/ci/apple.sh macos` | PersonaKit/iOS/Watch/HTML and Mac build/unit tests, and in the iOS lane the isolation lint with its own tests (`scripts/test/isolation-lint.sh`; `docs/apple/performance.md`, "Isolation lint") and the no-CallKit check of the device and simulator apps (`scripts/release/check_no_callkit.py`; `docs/operations/release.md`, "No CallKit"); synthetic configuration, no distribution signing; real results remain visible | macos-26 runners, Xcode 26.0.1 (Swift 6.2) | queue and execution measured separately |
| iOS 18.6 compatibility / `.github/workflows/apple-test.yml` | `scripts/ci/apple.sh ios18` | offline `PersonaTests` at the deployment floor, with iPhone 16 Pro and iPad layout coverage, separate HTML batches and a test-host restart check | macos-15 (arm64), Xcode 26.3 | one runner for up to 150 minutes per manual dispatch, about 8.86 GB to download a missing runtime |
| Scripts/docs / `.github/workflows/scripts-tests.yml` | `scripts/ci/scripts.sh` | every Python script test in eight size-balanced disjoint shards, doc/code paths and index, layout/shell/Python compatibility, privacy-rule regression, catalog/translation/token checks, actionlint, issue-link logic, website worker | persona-linux-heavy, eight lanes | 2–3.5 min (warm) |
| Rust core / `.github/workflows/core-test.yml` | `scripts/ci/core.sh` | rustfmt, clippy, the shared core's unit tests and the fixtures it implements (directly and through its runtime), generated codecs up to date, the HarmonyOS NAPI binding linted for `aarch64-unknown-linux-ohos` with its `ohos` feature (the Rust target only, no SDK and nothing linked) and its notices, the HarmonyOS host and domain suites, including the generated ArkTS codec against the real runtime (`scripts/ci/harmony-host.sh`, Node.js from the workflow), release library, an independently compiled C11 client and dynamic-export check on Linux (not Swift/Apple ABI); the Android lane also builds it for `:core:rustcore`'s binding tests | persona-linux-heavy | 2–3.5 min (warm) |
| Runtimes / `.github/workflows/runtimes-test.yml` | `scripts/ci/runtimes.sh` | Six parallel matrix shards (`antigravity-1`, `antigravity-2`, `antigravity-3`, `opencode-1`, `opencode-2`, `sdk-and-integrations`): duration-weighted LPT-split Antigravity tests (with `queue-handoff.test.js` split across all three shards via `scripts/ci/node-test-shard-hook.mjs`), per-version pinned OpenCode native contracts (`1.19.6` and `2.5.1`), TypeScript SDK typecheck/test/portability, and the remaining runtime integrations with bounded concurrency (`CI_RUNTIMES_JOBS`, `CI_RUNTIMES_TEST_CONCURRENCY`); local unsharded `scripts/ci/runtimes.sh` runs everything | persona-linux-heavy + persona-linux-fast, six lanes | 1.5–2.5 min (warm) |
| Container and Release / `.github/workflows/release.yml` | `scripts/ci/hub-image.sh` | amd64 build; isolated Compose Postgres, HTTP/TLS health, pairing, web, admin isolation, file ownership/0600; publication remains amd64+arm64, then a version-tag run creates the GitHub Release | ubuntu-latest | 8–15 / 15–30 min |

Web's hosted workflow runs a dedicated `Web typecheck and build` job (`PERSONA_WEB_MODE=build-only`, `PERSONA_TYPECHECK_JOBS=8`, `PERSONA_WEB_LINT_CONCURRENCY=6` on `persona-linux-heavy`, restoring/saving the `web-tsc-v1` `web/node_modules/.cache/tsc` incremental cache on `main` and overlapping scoped ESLint, `typecheck`, and `prebuild` followed by full + `build:core-only` Vite bundles) in parallel with twenty Vitest shards (`PERSONA_WEB_TEST_SHARD=1/20`..`20/20`, `max-parallel: 20`, `fail-fast: false`, `PERSONA_WEB_SKIP_BUILD_ON_SHARD=1`).
Vitest partitions both the ordinary and core-only test files through the deterministic LPT `WeightedShardSequencer` (`web/test-scheduling.ts`), reversing bucket mapping in the core-only pass and biasing shard 1 for its Node regression scripts so their shard union is the complete suite, the partitions do not overlap, and no runner runs the heaviest suites twice. Shard 1 (`1/20`) runs the small Node regression wrapper plus its Vitest slices; all twenty shards execute their disjoint full and core-only Vitest partitions without contending against ESLint, `tsc`, or production builds. Local `npm test`, `npm run test:core-only`, and `scripts/ci/web.sh` leave the variables unset and still run everything. An explicitly requested local shard uses the same contract (#14907, #50336, #50611, #50716, #51593).

`scripts/ci/server.sh compile` is the optional first-stage compile precheck: it runs only the same Go formatting, server vet,
server build and Windows build/vet steps that `build` and `all` run, then exits before Postgres and the test shards. It is not
a separate hosted matrix shard or a `full.sh` lane, because `server-build` already includes those steps. It must never be
treated as a replacement for `server-build`: the build-tag programs and tunnel tests, core-only smoke, module-omission
builds, extension schema/SDK bundle, Go SDK tests, sample extensions and scheduled-job sample remain in `build` and `all`,
and no test, privacy, repository guard or ratchet acceptance is moved into or out of the precheck.

These planning estimates predate sharding and are not measured success claims; use job timestamps and each script's PASS/FAIL/TIMEOUT
durations for an actual run. Parallelism reduces wall-clock latency but can increase total runner minutes through repeated setup and
compilation. Cancellation reduces wasted old runs, not already-used minutes. Public-repository standard hosted runners do not consume
private Actions minutes; billing multipliers and plans may change. Measure actual queue and runner time before budgeting.
With `full=false` and `lanes=auto`, Apple is selected by Apple/shared schema/spec/simulator/localization inputs,
not by a plain docs/web/server edit. The default `full=true` always includes it. Go/npm/Gradle/SPM download/build caches are used;
caches on dispatched branches are read-only except for the cache-writing paths explicitly restricted to `main`, and no credentials
are stored. Server Go caches restore with `actions/cache/restore` and save on `main` pushes and `workflow_dispatch` runs (`scripts/ci/test_shards.py`), while Robolectric caches save on `workflow_dispatch` of `main` (`scripts/ci/test_android_shards.py`), so branch runs cannot push main's entries out of the repository cache.

**Server Go cache.** Module sources (`~/go/pkg/mod`, key prefix `server-go-mod-v2-`) are cached separately by Go version and `go.sum` hashes, restored by every Server CI shard and `pr-fast-guards.yml`, and saved once per `go.sum` change on `main` by `build-compile`. Build caches (`~/.cache/go-build`, key prefix `server-go-build-v2-`) have five writers on `main` (`push` and `workflow_dispatch`): `build-compile` (key `build`, build-only so it stays ~786 MB zstd instead of ~2.22 GB with vet's test-variant `.a` files), which `build-vet-1..6`, `build-modules-1..10`, `build-modules-test-1..10`, every test shard, the other Linux checks and the Go guard job of `pr-fast-guards.yml` restore; `build-smoke` (key `build-core`, Linux `persona_core_only` cache), which `build-smoke`, `build-core-sample` and `build-schedule-sample` restore (falling back to `build` before the first `main` save); `build-windows` (key `build-windows`, Windows build-only cache), which `build-windows-vet-1..6` restore; `build-tags` (key `build-tags`), which holds the release-tagged Linux and macOS cross-build cache; and `core-other` (key `core-other`), whose `CGO_ENABLED=0` release programs share little with the rest. They save
whatever their checks said, a timeout included: Go names each entry after its inputs, so what a failed run compiled is
as good as any. Until 2026-12-28 they saved after a pass only. From nothing, `build`'s vet outlasts its 600 s, so no cache was
ever saved and every run started from nothing again. Right after restoring `~/.cache/go-build` and before `Server checks`, each writer rewinds restored entry mtimes past Go's 1-hour `mtimeInterval` (`scripts/ci/trim-go-cache.sh --prepare`); before saving, `scripts/ci/trim-go-cache.sh` drops every entry the run neither hit nor wrote, preventing high-frequency `main` pushes from snowballing the cache. A run that compiled nothing keeps every restored entry.
`build-compile` checks formatting after it compiles, so that an unformatted file does not leave it with nothing to save.

 The initial SPM/runtime download makes a cold Apple run materially slower.
Cache and parallelization work remains tracked in #1214; cache-based test substitution is not allowed.

To check the iOS deployment floor (#10261), dispatch **Apple CI** with lane **ios18**
(`gh workflow run apple-test.yml -f lane=ios18`). The regular CI workflow continues to select `ios`.
For a focused terminal runtime check, dispatch `gh workflow run apple-test.yml --ref <branch> -f lane=ios-terminal`.
The manual lane uses Xcode 26.3 and an owned iOS 18.6 iPhone 16 Pro simulator. It builds the real Persona test host
and runs the five `PersonaTests/TerminalFeedTests` cases. The job checks the selected device, the exact passing cases
and the test-host log. Download the `apple-ios-terminal-results-*` artifact for the xcresult and console log.
Selecting `lane=ios` runs the main `apple` job (`scripts/ci/apple.sh ios`, 120-minute limit) and two parallel jobs under
the same `apple` workflow call, so a failure in any of them blocks **CI required**: `ios-core-only`
(`scripts/ci/apple.sh ios-core-only`, 60-minute limit, building `PERSONA_CORE_ONLY=YES` without feature modules, #14496)
and `ios-build` (`scripts/ci/apple.sh ios-build`, 60-minute limit: the unsigned iphoneos build of the app with its Watch
app and extensions, and the no-CallKit, stack-frame and AppleDomain checks on it, #11828). The `ios` lane itself no longer
runs the device build; the local `all` lane runs everything. `gh workflow run apple-test.yml -f lane=ios-core-only` or
`-f lane=ios-build` runs one of them on its own. The offline unit-test build passes CI-only settings (no debug info, no
index store, `-driver-batch-size-limit 100`) that `apple/project.yml`, local and release builds do not use.
The compatibility job uses the runner's installed iOS 18.6 image, or requests that exact version from Xcode.
Each dispatch resolves packages, builds the ad-hoc test host, and runs the offline suites with the regular iOS fixture exclusions.
The About version comparisons use their English visual configuration and disposable screenshot directories. The compact suite
runs on the iPhone, and the regular-width suite runs on a stock 10th-generation iPad with the same 18.6 runtime.
On Apple silicon with Xcode 27.2, the runtime installed and dependency caches warm, one local run took 28 minutes,
including 9 minutes 52 seconds for the build and 10 minutes 53 seconds for the main iPhone test batch.
The step summary records each dispatch's build and test time separately from queue time.
Each xcresult must identify the selected iOS 18.6 device. The job scans each xcodebuild test log for host restarts and fails when a restart is unexpected or unattributed,
even when Xcode reports passing totals.
The two known `PersonaCoreContinuityTests` restarts in `testEveryContinuityFixtureAgainstNativeChatStore`
and `testNativeAndCoreShadowReplayMatchesFoldAndReloadRules` are reported individually.
Some Xcode versions record the known aborts as failed cases and exit 65. The result check reports them as crashes
when the case, allocator diagnostic, restart and xcresult signal agree. An assertion failure in either test still fails
the job. Failure artifacts include the batch logs and xcresults.

Local prerequisites: Go from `server/go.mod`, Node from `web/.nvmrc`, Python 3.9+ (CI uses 3.11), Docker/Compose for server/image,
`pip install -r scripts/ci/requirements.txt` and `go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.12` for scripts (on Windows
`tzdata` there gives the mock hub its IANA time zones; install it into the Python the mock suites start as `python3 -I`, not with `--user`), Bun 1.4.2 for
TypeScript SDK. Android needs JDK 21 and SDK `platforms;android-37.0` / `build-tools;37.0.0` plus GNU timeout.
Both Apple lanes need XcodeGen and rsync. The regular lane needs macOS 26 and Xcode 26.0.1. For the iOS 18.6 lane use
Xcode 26.3 on macOS 15, or set `DEVELOPER_DIR` to a newer local Xcode with the same 18.6 simulator image.
Local scripts fail on missing required tools rather than claim success. They do not deploy or publish.
Python suites write a fake tool with `scripts/test/fake_exe.py`'s `write()`, not as a `#!` file and a chmod: on Windows it makes a program that Python and Git Bash both start (a launcher built once with the .NET Framework's `csc.exe`, part of Windows), elsewhere the same script as before (#32687).
Go tests write one with `fakeexe.Write` (`server/internal/testkit/fakeexe`): on Windows a program that Go, PowerShell and Git Bash start (a Go launcher built once with the go tool, running the script in Git Bash's `sh`), so no test hands PowerShell an extensionless script, which opens Windows' "Choose an app" dialog (#32726); elsewhere the script itself.
Android also needs NDK `29.0.14206865` and the pinned Rust `aarch64-linux-android` / `x86_64-linux-android` targets to package
`:core:rustcore-android` (its setup, ABI/size report and owned-device fixture replay: `android/core/rustcore-android/README.md`).
The retired native-Mac offline-test entitlement preparation was removed with that target. iOS keeps its shipping entitlements and local ad-hoc test signing; no legacy profile-stripping helper is run.
On Apple failure, collect the simulator UDID log, boot command/status log, installed runtime metadata, `xcrun simctl list --json`, available
disk space, and any xcresult bundles before deleting the owned simulator. The workflow uploads the allowlisted diagnostics as
`apple-<lane>-diagnostics-<run id>-<attempt>` artifacts for seven days. Source/configuration files, keys and result-bundle symlink targets
are excluded. Do not infer a simulator boot timeout's cause without its diagnostics, add automatic retries, or extend the boot deadline.
The app-hosted readiness probes also have a bounded live observer. On both the ordinary iPhone probe and the separate
regular-iPad TypeScaleTests probe it samples only an app executable under that probe's owned UDID, checks the disposable
app/test-bundle architecture and ad-hoc signature, and captures scoped launchd/runtime-mount events before Xcode timeout
cleanup can shut down the device. The iPad has its own `regular-readiness-context.json` and `live-regular-readiness/`
artifact directory; neither scope nor host samples can be borrowed from the iPhone. NDJSON is filtered while it is read;
the observer starts a bounded live stream before xcodebuild and records its `live-launch.json` / `live-launch.status.txt`
separately from the final `log show`. The first host PID/stack observation precedes the serial product checks; a process
query's completion, failure and timeout are distinct from a successful empty PID set. Launch-service events may use an
observed host PID in a structured field or explicit `pid` text; an unrelated number is not an anchor. Unmatched candidates
are bounded and reconsidered when a later host observation supplies a PID. Runtime events require the owned UDID, and
secret/environment text is never exported. The stream drains stdout/stderr and owns a separate process group so its stop
can reap descendants without signalling the watcher or xcodebuild. A separately bounded watchdog holds only the validated
log PGID and the watcher PID; if the watcher is killed before its `finally`, it closes that registered group. Launchd lines
need not contain both the UDID and bundle ID. An absent process, missing log, Shutdown during cleanup,
valid signature, or runtime mount alone is not a launch-cause verdict. The observer does not change signing, test selection,
runtime or the 900-second deadlines. The iPad observer starts with deterministic unavailable status/host/product records,
then replaces them atomically as bounded collection completes. Its separate process group gets a short bounded stop drain;
if collection still cannot finish, the group is reaped without leaking its detached collectors. Probe and result-inspection
deadline regressions require status and evidence to exist and every recorded watcher PID to be gone.
Each host sample (`host-first.json`, `host-detected.json`, `host-after-30s.json`, `host-final.json`) also records a
`simulator` object from `launchctl print system` on the owned simulator. It keeps only the CI app's PID and last exit token.
`service_state` is `absent` only after a completed query. A failed, timed-out or unrecognized query is `unknown` with
its exit code and a fixed failure reason. While no host process is visible, `host-polls.json` keeps poll counts and the
last 16 host and service observations; the service is queried every 30 seconds.
`apple_simulator_logs.py` runs `log show` inside the owned simulator for Persona and bundle-associated SpringBoard events
in the probe's readiness interval. Records are clipped on read for any offset style, and Apple's leading
`Filtering the log data using` notice is skipped. `simulator-log-live.json` is written 30 seconds before polling ends.
`simulator-log-postmortem.json` is written by the failure collector. Each keeps per-process counts, levels, categories
and 12 bounded recent and notable messages. Otherwise it records the query status (`not-run`, `exit-error`, `timeout`
and so on) and `complete: false`. `readiness-context/` in the failure artifact keeps each started probe's validated
context, or a fixed unavailable reason, independently of every log query.
The ordinary build remains 1800 seconds and each readiness probe remains 900 seconds.
A maintainer-approved `gh run rerun --failed` runs the original commit; it cannot acquire diagnostic code added by a later commit.

Deliberate boundaries: web `compatibility.live.test.ts` needs an isolated live hub/token and explicitly skips its one probe without them.
The offline web tests still run completely. Apple explicitly excludes five fixture/watchdog-dependent iOS cases (`OldHubCompatibilityIntegrationTests`,
`NotificationServiceTests/opensWhatTheRelayDelivered`, `VideoFileTests/nativeVideoPlaysSeeksAndCleansUp`,
`VideoFileResourceTests/realHTTPReadsMiddleTailAndRejectsChangedRevision`, `AssistantHTMLSecurityTests/aRealInfiniteLoopCanBeDiscardedWithoutBlockingANewCard`).
Apple result parsing rejects any unexpected skip and
requires the four design-system suites. PersonaSSH's native package integration tests run before the app builds, using a temporary
loopback SSH server and mock hub; their failure fails the lane. UI suites, visionOS and Persona Link remain outside this lane.
Full simulator screenshots, device/instrumentation/UI suites, real Agent/phone integrations, release entitlements,
production signing and publication need devices, explicit lab inputs or secrets; retain the manual checks below.
The stock iOS unit-test simulator is granted Reminders access for the synthetic CI app, and `TEST_RUNNER_PERSONA_EVENTKIT_ROUNDTRIP=1`
runs the existing EventKit create/list/update/delete round-trip against its disposable store. This does not use a personal device or account.
Platform-gated and explicitly opt-in tests still report their own skips; they are not evidence of device/live integration coverage.
UI test runs (#24082): a UI test class finds its mock hub through one environment variable (`PERSONA_MOCK_HUB`, or the
class's own in older classes) and skips every test without it, while `xcodebuild` still prints `TEST SUCCEEDED`. Read such a
run with `python3 scripts/ci/apple_ui_result.py <bundle.xcresult> [--allow-skip Class/test …]`: it passes only when every test
ran and passed, and names each skipped one. Classes that read their hub through `UITestHub` (`apple/PersonaUITests/UITestHub.swift`)
fail instead of skipping under `TEST_RUNNER_PERSONA_UI_STRICT=1`, for runs that must not pass on skips (a nightly run).
A class that reads two or more hub variables of its own (each a mock with its own `MOCK_*` flags) declares each one's flags,
through `UITestHub.url("<VAR>", flags: "…")` or a `"<VAR>": "<flags>"` table its helper reads, so a run that starts the mocks
itself can serve it; `scripts/test/test_apple_ui_hub_flags.py` fails one that does not (#26548). A variable no mock can serve says
so in its file: `// hub-undeclared: <VAR> <why>`.
On Linux, `test_hub_restart_mac.py` skips its three Mac-only cases; `test_persona_cutover.py` has six optional database/container cases
without dedicated cutover inputs. The complete manual Python lane still discovers and runs every suite; no failing suite is excluded.
Manual server CI's Postgres does run ordinary database tests (unlike the old database-free workflow). Specialized offline cutover fixtures requiring extra
container/migration inputs are not supplied. Private-value scanning of commits and PR metadata remains in `scripts/hooks/merge-pr.sh` on
the merge machine; CI runs the generic privacy rules without those values. No baseline is raised to make a gate green.

`release` uses only public dependencies, the GitHub CLI preinstalled on hosted runners, and the existing `GITHUB_TOKEN`; no private registry or machine service is required. Its
repository enablement is a separate setting: enable only after confirming the hosted build/smoke result. Do not dispatch publication just
to test workflow dispatch. Runner migration removes workflow label variables; after green CI, delete unused repository variables and unregister
repository runners if present. Do not uninstall machine services or delete their files; organization-provided runners require their owner.


A test binary never touches the developer's real `~/.persona`: the packages that start Persona processes (`internal/hub`, `internal/assistant`) run through `testhome.Main` in their `TestMain`, with `HOME` set to an empty directory and `PERSONA_HOME` unset, and the run fails if anything created `<HOME>/.persona`. A test that needs state sets `PERSONA_HOME` (`t.Setenv`) to a directory of its own, as the two assistant-process tests in `internal/hub` do. A test started by hand with `go test` used to rewrite the real hub's assistant `manager.json` and `secret.key` (the next run's assistant then never came up); `scripts/test/test-server.sh` runs with a throw-away `HOME` already. Go tools a test starts keep the developer's Go settings and caches: `testhome` pins `GOENV`, `GOPATH`, `GOMODCACHE` and `GOCACHE` to their values under the real home (#5191).

Nor does `internal/node` reach the developer's herdr or herdr-core: its `TestMain` points `HERDR_SOCKET_PATH` and `HC_SOCKET` at sockets that do not exist and unsets `HERDR_SESSION` / `HC_SESSION`, as it does for Orca and the other engines. Tests run from a herdr pane inherit the live server's `HERDR_SOCKET_PATH`, and the tests that build a node's default hosts pinged it and subscribed to its events (#13549); a test that wants a herdr gives its client the fake's socket.

Server packages with database tests call `dbtest.Main` in their `TestMain`: the binary gets a database of its own next to `PERSONA_TEST_DATABASE_URL` and drops it at the end (`docs/lessons/workflow.md`). The databases `dbtest` makes commit asynchronously (`synchronous_commit = off`): a commit is visible to other sessions at once, and only a crash of that Postgres could lose the last ones, so a migration does not wait for a WAL flush per transaction. In `internal/db`, a test that needs a new database with the current schema calls `migratedDatabase(t, sets)`, which copies a template the binary migrated once per set (`dbtest.Template`, `dbtest.Clone`); a test that starts from an older state uses `freshDatabase` and migrates. `open(t)` and `db.TruncateForTest` empty everything their `TRUNCATE ... CASCADE` reaches, but truncate only the tables that have a row (`docs/lessons/testing.md`, "Test database setup"). The CI Postgres and hub databases keep their own settings.

A hung test stops at a limit of its own, not at the binary's `-timeout`: `internal/assistant`'s `TestMain` calls `testkit.LimitEachTest` (`server/internal/testkit/limit.go`), which reads every goroutine's stack every few seconds and, once a top-level test has run past the limit, panics as `-timeout` does, with the test's name and every goroutine's stack (#24464). Before it, one test that deadlocked on its own fake held the whole run for 40 minutes and no test after it ran (#24233). A test paused in `t.Parallel` is timed from when it resumes. The package's limit is five minutes, against 31 seconds for its slowest test on 2026-12-06 (11,921 tests): a test that needs longer is split, not given a larger limit.

## Affected checks

This is the PR's gate. On your own machine use `scripts/check-fast.sh` ("Fast local checks" below): the gate needs Docker,
reads committed changes only, tests every importer and takes no build slot.

A PR does not need every lane: `scripts/ci/affected.sh` runs only what its diff against the merge base with
`origin/main` reaches, and `scripts/ci/full.sh` runs every portable Linux lane for `main` after a merge and the
nightly run. Each lane keeps about eight CPUs busy, so full.sh runs one lane per eight CPUs it may use at a time
(`PERSONA_CI_FULL_JOBS` overrides): on eight CPUs, six lanes at once took each two to three times as long and timed
out the tests that measure their own deadlines. `PERSONA_CI_FULL_EXCLUDE` leaves lanes out for a runner that runs them
elsewhere (the gate runs web on a second slot when one is free).

- **Go**: `scripts/ci/affected.py` takes the server and `sdk/go` packages with a changed file (a non-Go file counts for
  the package whose directory holds it), every server package that imports one of them directly or through others, and
  every package whose tests import any of those (`go list` in `server/`, under a second). check-fast's plan adds the
  packages whose tests read a changed fixture, schema, doc or client source, and the repo-wide guard tests. They run
  against a disposable Postgres the way a server shard does (`scripts/ci/server-shards.py affected`, the partitioned
  packages in their partitions), with `go vet` for the current Go target. The step labeled Linux inherits
  `GOOS` and `GOARCH` (Linux on the hosted Ubuntu runners). A second pass selects packages with buildable Go files
  for `windows/amd64` and vets them for that target. A change in an assistant or node component
  package reaches its root this way, so this gate runs the root package's tests that check-fast's component rules
  leave out ("Fast local checks" below, #22548 and #33387).
- **Everything else** is check-fast's own plan for the same diff (`scripts/test/check-fast.sh --base <ref> --no-server-go`):
  the privacy scan, the scripts suites a path selects, the web tests `vitest related` picks, site, sdk/ts, integrations,
  the ratchets.
- **Full lanes instead**: a change to what selects or runs the checks (`affected.py`'s `FULL`: `scripts/ci/`, the
  workflows, `go.mod`/`go.sum`, `build-tags.txt`, the test environment helpers) or one check-fast cannot plan. Planning
  uncertainty also fails closed: an unmapped source/build-manifest path that no non-scripts CI lane owns, a `server/`
  path the current Go package graph cannot own (a deleted or unlisted package), a Go graph/list failure, an unreadable
  plan, or check-fast's planning exit `2` selects the full lanes or explicitly invokes `full.sh`. Images, documents and
  plain data that are not executable or build inputs may remain INFO. None of these paths removes the privacy scan, the
  repository guards or the ratchets.

```sh
python3 scripts/ci/affected.py plan                     # what this branch would run
python3 scripts/ci/affected.py gates                    # the whole-lane gate groups that cover it
git diff --name-only origin/main... | python3 scripts/ci/affected.py plan --changed-from -
bash scripts/ci/affected.sh                             # run it (Docker for Postgres)
bash scripts/ci/full.sh [server-node web ...]           # every lane, or some, one per eight CPUs at a time
```

`gates` names the existing lanes (`server-build`, `server-managers`, `server-managers-large`, `server-node`, `server-other`, `web`, `scripts`,
`runtimes`) for a runner that takes whole lanes: the server shards holding an affected package, `web` and `runtimes`
when the lane selection picks them, and `scripts` when check-fast plans more than the server's Go checks; `all` for a
full run. The test Postgres runs with `max_connections=500` and with `fsync`, `synchronous_commit` and
`full_page_writes` off: a disposable database needs no durability, and on a busy disk every commit waiting for the disk
made the database the slowest part of the server shards. The affected Go test's outer budget is 900 s for a small
package set and 1800 s when the run reaches a partitioned package, the large-rest warm threshold or the repository guard
tests; vet gets 300 s or 600 s respectively, and a heavy run caps vet at two package builds while the shard warms and
lists its large test binaries. `scripts/ci/server-shards.py` owns those thresholds from the same partition data as the
test run; the inner Go test timeout remains 10 m.

### Opt-in scale benchmarks for four read paths

The to-do projection/filter, conversation index/catalog projection, tray poll and KB scan/cache/stat paths have
deterministic synthetic benchmarks under their owning packages (`BenchmarkHotPathScale*`, #40352). They use only
in-memory rows or files under `t.TempDir()`, with English-only generated text. Ordinary `go test` runs the small
`TestHotPathScaleSmoke` cases and never constructs the large fixtures; `-short` makes those smoke cases smaller. The
benchmarks report allocations and do not assert an absolute wall-clock threshold.

They are deliberately **not** part of `full.sh`, `all`, the affected Go shards or an unrelated PR's checks. Run them
explicitly, through the same bounded Go runner used for other targeted verification, after changing one of the paths:

```sh
python3 scripts/test/hot_path_benchmarks.py plan                 # groups selected by this branch's diff
python3 scripts/test/hot_path_benchmarks.py plan --group kb      # one group, without running Go
python3 scripts/test/hot_path_benchmarks.py run --scale small    # selected groups at the small benchmark scale
python3 scripts/test/hot_path_benchmarks.py run --group todo --benchtime=10x
python3 scripts/test/hot_path_benchmarks.py run --group kb --kb-entries=200000 --benchtime=1x
```

The default benchmark scale is 10,000 rows or documents (KB also has a 1,000-row small scale). Per-path overrides are
`PERSONA_TODO_BENCH_ITEMS`, `PERSONA_CATALOG_BENCH_SESSIONS`, `PERSONA_TRAY_BENCH_TODOS` and
`PERSONA_KB_BENCH_ENTRIES`; each accepts 1–200,000. The KB upper bound is explicit because creating and scanning that
many files costs time and disk; use the small scale for a quick before/after comparison. `plan` prints the exact
`go test -run '^TestHotPathScaleSmoke$' -bench '^BenchmarkHotPathScale' -benchmem` command for the selected packages.
A changed adapter in a controlled root package can name the group explicitly when its owning subpackage benchmark is
the useful comparison.

## Count ratchets

A count ratchet keeps a committed number per file or entry and fails only when a count **rises** (#12785). Before, most of them also
failed when a count fell below its baseline, so a change that took out a sleep had to lower the baseline in the same PR, and one that
forgot broke `main` for everyone (#2761, #5635, #6676, #10045, #11808). From 2026-11-07 to 2026-11-22, 110 of the 185 commits on
`main` that edited the portable baselines below only lowered them, each a chance to conflict with another PR. Main verification's
repair worker may not edit baselines (`docs/operations/main-verification.md`), so such a failure was never repaired automatically.

| Ratchet | Counts | Baseline | Check | Lowered by |
| --- | --- | --- | --- | --- |
| Fixed sleeps | `time.Sleep` calls per Go test file under `server/` and `sdk/go/` | `scripts/ci/sleep_baseline.json` | `scripts/ci/sleep_ratchet.py` (guards, check-fast, merge) | `--update` |
| Core extension names | how often non-test Go code under `server/internal` names an official extension id as an exact string literal, per id over all of Core; ids are the `extensions/<id>/` directories (minus the ordinary-word exclusions listed in the script), and only `server/internal` is in scope (`extensions/`, `server/cmd`, `sdk/go` are not), with `modules/all`, `testdata`, `_test.go` and generated files excluded; a Go lexer skips comments and runes | none: the merge base and the change are counted with the same ids and each id's total may only fall (#45033) | `scripts/ci/extension_name_ratchet.py` (PR gate `pr-fast-guards.yml` archguard-checks, guards, check-fast) | remove the mention; an ordinary-word exclusion must be added in a **separate PR that merges first**, because CI runs the merge-base copy of the checker and an edit in the blocked PR does not take effect for that PR |
| Web font sizes | hard-coded px font sizes per `web/src` file; also sizes under 11 px and `rem` font sizes, and no undefined `text-*` class (#51485) | `scripts/ci/web_font_baseline.json`, `scripts/ci/web_font_strict_baseline.json` | `scripts/ci/web_font_ratchet.py` (guards, merge) | `--update` |
| Core UI placements | Legacy sidebar, Overview and manifest defaults | `scripts/ci/ui_placement_baseline.json` | `scripts/ci/ui_placement_ratchet.py` (guards, merge) | `--update` |
| Web design tokens | per `web/src` file and kind (token files exempt): hex colors, `rounded-[…]`, `shadow-[…]`, `duration-` / `delay-` / `ease-` / `animate-[…]`, and `sticky` beside `overflow-hidden` in one class list | `scripts/ci/web_token_baseline.json` | `scripts/ci/web_token_ratchet.py` (guards) | `--update` |
| Web e2e waits | `networkidle` per browser end-to-end script (`scripts/test/*_e2e.py`, `web/e2e/`) | `scripts/ci/web_e2e_wait_baseline.json` | `scripts/ci/web_e2e_wait_ratchet.py` (guards) | `--update` |
| Prompt language | CJK prompt templates without language handling | `scripts/ci/prompt_language_baseline.json` | `scripts/ci/prompt_language_ratchet.py` (guards) | `--update` |
| Prompt English | CJK-bearing prompt templates (localized or not) per directory, and CJK in built-in skill Markdown (zero allowed) | `scripts/ci/prompt_english_baseline.json` | `scripts/ci/prompt_english_ratchet.py` (guards, merge) | `--update` |
| Migration enums | columns the migrations leave unchecked, named `table.column` per set: a text column named `*status`, `*kind`, `*state`, `*role`, `*phase` or `*outcome` with no CHECK on it (one a later migration adds, `NOT VALID` included, counts), and a `json` / `jsonb` column with neither a CHECK on it nor an `opaque: <reason>` comment on its line, the lines just before it or `COMMENT ON COLUMN`; replayed from the SQL with no database, generated columns left out, no ignore marker (`docs/plans/plan-typed-core.md`, step P9) | `scripts/ci/migration_enum_baseline.json` | `scripts/ci/migration_enum_check.py` (guards) | `--update` |
| Docs English only | lines with Chinese, Japanese or Korean text per Markdown file under `docs/` (`docs/archive/` excluded; a quoted string that must match real data carries `<!-- i18n-ignore -->` on its line) | `scripts/ci/docs_english_baseline.json` | `scripts/ci/docs_english_ratchet.py` (guards, merge) | `--update` |
| CLAUDE.md size | CLAUDE.md's lines and the bullets in `docs/lessons/common.md` "Most common pitfalls" | `scripts/ci/claude_md_size_baseline.json` | `scripts/ci/claude_md_size_ratchet.py` (guards) | `--update` |
| Hub hard-coded text | CJK string literals per hub and command-line file | `server/internal/i18n/hardcoded-baseline.json`, `server/internal/i18n/hardcoded-terminal-baseline.json` | `TestHardcodedChineseBaseline`, `TestHardcodedTerminalBaseline` (server lane) | `UPDATE_I18N_BASELINE=1` |
| Web hard-coded text | CJK strings per `web/src` file | `web/src/i18n/hardcoded-baseline.json` | `web/src/i18n/catalog.test.ts` (web lane) | `UPDATE_I18N_BASELINE=1` |
| Prompt sizes | bytes per instruction section, tool description and supervision event | `server/internal/assistant/testdata/prompt_sizes.json` | `TestPromptSizeRatchet` (server lane) | `PROMPT_SIZE_UPDATE=1` |
| Inbox book readers | places per file that reach the Inbox's in-memory book | `inboxBookReaders` in `server/internal/archguard/inbox_slice_test.go` | `TestInboxBookStaysInTheInbox` (server lane) | by hand |
| Domain rules | the domain rules' findings per package in server code that predates them, and the application and library packages' exported-field records, named primitive types (adapters' too), `DoneAt` / `DoneBy` writes and uses of an adapter's `Wire` (`docs/server/architecture.md` "Domain model"; its strict rule `contract-bare-id` takes no count and reads the Wire types row's baseline instead: a bare `*ID` field of a contract package fails unless its name is in `scripts/ci/wire_types_baseline.json`) | `server/internal/archguard/testdata/domain_layers/baseline.txt` | `TestDomainLayers` (server lane; check-fast, with its merge base) and each declared package's `rules_test.go` | `DOMAIN_LAYERS_UPDATE=1`, which also takes an allowance whose type landed into its count; `scripts/test/name_freezes.py pending --write --only domain_layers_baseline`, on a checkout of `main`, drops one whose PRs closed; `scripts/test/name_freezes.py moves` carries a moved package's lines |
| Wire types | weak types in the contract packages (`server/internal/archguard/testdata/contracts.txt`) and the hub's handlers: bare `string` enum and `*ID` fields, `map[string]any`, `json.RawMessage`, `*time.Time` / `*bool` / `*string` `*Error` fields, inline `map[string]any{"type": ...}` events, `writeJSON(map...)` calls, `.Call(ctx, "literal", ...)`; counted with `go/parser` by `server/internal/archguard/wirecount`, as names with an occurrence count and no package, so a type that moves between packages is neutral; the baseline's `wide` counts (the same field names over every non-test package under `server/internal`, modules included) also make a field lifted into a contract package from a Core package or a module neutral, while a field written anew raises both and fails; a rename is a new name (lower the old, add an exception) | `scripts/ci/wire_types_baseline.json` | `scripts/ci/wire_types_ratchet.py` (guards job); `scripts/hooks/merge-pr.sh` counts the merge result with `scripts/ci/merge_wire_types.py` and refuses a weak name the base does not already fail; with a base, both refuse an exception that adds room (an exception may only replace a name the change removed). The default count backend runs the Go counter with `go test -run ^TestEmit$`; `--counts-file` (or the `WIRE_COUNTS_FILE` environment variable) instead reads the JSON document `wirecount.TestEmit` writes to `WIRE_COUNTS_OUT`, validates it and runs the same comparison without spawning Go, so the count can be produced on a Go-capable gate runner and consumed on a machine that never compiles Go; CI, `guards.sh` and the merge gate keep the Go default (#23480) | `--update`; an exception that must stay goes in the baseline's `exceptions` with a PR reference and a reason; `--counts-file <counts.json>` for the artifact backend |
| Apple design rules | per Swift file: `SecureField(` outside `SecretEntry.swift`, `AppStyle.current` outside `apple/Shared/Design` and `apple/Persona/DesignSystem`, `.launchPersona(` in the UI tests; the same file holds the zero-count rules (no direct glass, no branch on `AppStyle`, every UI-test launch pins a style) | `scripts/test/apple_design_rules_baseline.json` | `scripts/test/test_apple_design_rules.py` (scripts lane) | `--update` |
| Assistant root package | source files, test files, the fields declared in `Service`, and source and test lines of the root package `server/internal/assistant` (hard; the lines since the platform base and the knowledge component landed, #22547), and its `Service` methods (printed only), counted from the source; the files and fields open PRs were adding the day it landed have a row each in `assistant_root_pending.txt` beside the baseline (`docs/server/architecture.md` "The assistant root package") | `server/internal/archguard/testdata/assistant_root.txt` | `TestAssistantRootOnlyShrinks` (server lane; check-fast, with its merge base; `scripts/hooks/merge-pr.sh` on the merge result through `scripts/ci/merge_assistant_root.py`, with the base's copy, `TestAssistantRootMerge`) | `ASSISTANT_ROOT_UPDATE=1`; `scripts/test/assistant_root_pending.py fold --write`, on a checkout of `main`, takes a landed row into the baseline and drops a closed one |
| Relay state access | the functions of the assistant root package that touch a field of `relayState` or `relayBook`, resolved by type (exact; the number of accesses only falls, from the merge base's list) | `server/internal/archguard/testdata/relay_access.txt` | `TestRelayStateAccess` (server lane; check-fast, with its merge base) | `RELAY_ACCESS_UPDATE=1` takes accesses that are gone off the list |
| Assistant component `Host` width | methods each `type Host interface` under `server/internal/assistant` declares itself, and `platform.Base` and every exported interface the `platform` package declares; the interfaces a `Host` embeds are named beside its number, not folded in, and one no line caps fails; a component no line knows takes at most 30, `knowledge`'s width (`docs/server/architecture.md` "The assistant root package") | `server/internal/archguard/testdata/assistant_host_width.txt` | `TestAssistantHostWidthOnlyShrinks` (server lane; check-fast, with its merge base) | `ASSISTANT_HOST_WIDTH_UPDATE=1`, which also drops the line of an interface that is gone |
| Android text | hard-coded Chinese / Japanese and English UI text per Kotlin file | each module's `i18n-baseline.json` and `i18n-english-baseline.json` | `scripts/app/android_i18n_check.py` (Android lane, check-fast) | `--update` |
| Android tokens | hard-coded values and Material 3 components per file | `android/core/designsystem/tools/token-baseline.json` | `scripts/app/android_token_baseline.py` (Android lane, check-fast) | `--update-baseline` |
| Android motion | literal animation specs per file | `android/core/designsystem/tools/motion-baseline.json` | `scripts/app/android_motion_baseline.py` (Android lane, check-fast) | `--update-baseline` |
| Android slot order | design-system components that end after their slot | `android/core/designsystem/tools/slot-order-baseline.json` | `scripts/app/android_slot_order.py` (Android lane, check-fast) | `--update-baseline` |
| Android Compose budget | per `@Composable` function, its code lines, `remember*` calls and effects over the caps (400, 30, 12); a count the baseline does not list is held to its cap | `scripts/app/android_compose_budget_baseline.json` | `scripts/app/android_compose_budget.py` (Android lane, scripts lane, check-fast) | `--update-baseline` |
| Android nested exception names | nested Throwables whose outer class no `-keepnames` / `-keep` rule names, so R8 drops their simple name (`docs/android/android.md`, "Release shrinking") | `scripts/app/android_nested_throwables_baseline.json` | `scripts/app/android_nested_throwables.py` (Android lane, scripts lane, check-fast) | `--update-baseline` |

- **Only a rise fails.** A count at or under its baseline passes; under it, the check says so and how to lower the baseline.
  A change that takes sleeps, font sizes or hard-coded text out need not touch the baseline at all, which keeps baseline files out
  of most PRs and out of their conflicts. A file or entry the baseline does not have starts at zero, so a new file cannot bring any.
- **With a base, a changed file is held to the lower of its baseline and its count at the merge base.** The sleep, web font,
  prompt-language and prompt-English ratchets take `--base` (default `CI_BASE_SHA`; a base that does not resolve is an error) and read the merge base
  through `scripts/ci/ratchet_base.py`. A file the change touches may not rise above its count there, even where the baseline still
  has room, so the slack a fall leaves under a baseline cannot be spent by the next change. An entry the merge base's baseline does
  not have yet is the change's own (a file the web font's `--update` let take sizes that moved to it, or a raise the sleep ratchet
  refuses anyway), and only the baseline holds it. check-fast's diff mode runs the sleep ratchet with `--base` (it does not run
  the other two), and hosted CI sets `CI_BASE_SHA` for its guards job. archguard's `TestDomainLayers` reads `CI_BASE_SHA`
  itself and holds the domain counts more strictly: every count, one the merge base's baseline lacks included, may not
  rise above its count at the merge base, and a name or allowance its lists add over the merge base's, or a count line
  raised or added so that it gives more room than there, fails unless it followed code that moved
  (`scripts/test/name_freezes.py moves`; `docs/server/architecture.md` "The rules and their checks"). A record a move
  exports, a struct type with an unexported name or no exported field that moved into another of those packages, moves
  with its code, less the records the move unexported; a new record does not.
  check-fast's diff mode sets it to its merge base for the repo-wide guards, while the hosted server lane, a shallow
  clone without it, holds them to the baseline only. At merge time `changed_ratchets.py` holds the domain baseline to
  the same carry, counted on the merge by `merge-pr.sh`'s own copy of archguard (`TestDomainCarry`), when the change
  moved .go files between packages and raises or adds one of their record lines: those lines may rise together by what
  the moves carried and no more, the records the merge's code counts there may not pass the base's count and that
  carry, and they take no allowance the base's lines do not give them. Every other line still never rises.
- **With no base, only the baseline holds**, so a full-tree run on `main` checks only `count > baseline`. There is no fallback to
  the clone's `origin/main`: it is only as fresh as the last fetch, and main verification pins `HEAD` by SHA without moving it
  (`docs/operations/main-verification.md`), so right after a merge it usually names the parent and would hold the merged files to
  the parent's counts, a limit `merge-pr.sh` does not apply. A hosted run on `main` gets `origin/main` of its own fresh clone, so
  its merge base is `HEAD`. The never-raise checks on the baseline files themselves keep their defaults (the clone's default
  branch for the sleep ratchet, `origin/main` for the prompt-language and prompt-English ratchets). The other ratchets inside `go test`, vitest and the
  Android scripts know no base and check only the baseline, as does `changed_ratchets.py` at merge time but for the
  records of packages a change moved .go files between (above).
- **Merge time does not hold a file to its merge-base count.** `scripts/hooks/merge-pr.sh` (through `changed_ratchets.py`, which
  covers the sleep and web font ratchets) refuses a merge that raises a count above its baseline, but one that raises a count back
  into the room a fall left merges. check-fast's diff mode refuses that for the sleep ratchet; for the web font, prompt-language and
  prompt-English ratchets only a hosted run on the branch or a run with `--base` does. A merge-time refusal is a separate change. The one
  exception is the domain record count of packages a change moved .go files between, held at merge time to the base's count and
  the carry when their lines rise (above).
- **Lowering is tidying anyone can run.** `python3 scripts/ci/lower_baselines.py` runs each ratchet's own update (all of the table
  but the Inbox book readers, a Go literal lowered by hand) and keeps the result only if it lowered: no raised number, no new entry, no new file (a removed entry or file is a count gone to zero). A ratchet whose
  update fails, or would raise or add (a count above its baseline, the web font's moved file, a prompt-size move between pieces), is
  put back and reported, and the run exits 1 (the assistant root ratchet keeps what its failed update lowered, the other
  counts, and reports it partly lowered, still exit 1); one whose tools are missing here (`go`, or the web's installed packages) is skipped. `--dry-run`
  writes nothing, `--only sleep,web-font` picks ratchets and `--list` names them. Run it on an up-to-date `main`, weekly or whenever
  you like, and send the result as a PR of its own; nothing depends on it running.
- **Not count ratchets.** The permission allowlists stay strict, because a stale line there is a standing permission:
  `server/internal/hub/testdata/hub_routes_allowed.txt`, `server/internal/hub/testdata/hub_store_methods.txt`, the
  `server/internal/hub/testdata/route_scopes.txt` golden, `TestMovedClustersStayOut`'s names, `inboxBookBridge`, and the
  defect sites, `server/internal/archguard/testdata/recover_sites.txt` and
  `server/internal/archguard/testdata/catch_sites.txt` (`docs/server/architecture.md` "Validated and sealed"). Name lists
  such as `scripts/test/doc_sections_known.txt` and `scripts/test/committed_screenshots_baseline.txt` keep their own rules.
- **Release-only budgets.** `TestDistBudget` (the runtime packages' size) is not a count ratchet and not part of
  `go test ./...`: it builds only with the `releasecheck` tag and runs per release (`docs/operations/release.md`
  "Publishing personad"), so a change that grows `integrations/` no longer edits it.
- **Apple's ratchets** (`TokenRatchetTests` and the other PersonaTests baselines, `scripts/test/apple_perf_baseline.json`,
  `scripts/test/apple_state_initial_values_baseline.json`, `scripts/test/apple_isolation_baseline.json`) still fail when a count falls
  below its baseline; they change in a separate PR verified on a Mac.

## Test files by feature

A Go test goes into the test file of the feature it covers, not a file named for the review round that asked for it
(#22918). One file per round (`*_review8_test.go`, `*_adversarial_r4_test.go`, `*_r6_fix_test.go`,
`*_final_audit_test.go`, `*_hardening_test.go`, `*_regression_test.go`, `*_gaps_test.go`) left the same scenario tested
in several places: in December 2026, 73 such files with 394 tests were folded back into their features' files, each
overlap told from real coverage by a mutation check. `scripts/ci/changed_ratchets.py` (run by `scripts/hooks/merge-pr.sh`)
refuses a `_test.go` file that a change adds, or renames to, under such a name: a segment `reviewN`, `roundN`, `rN_fix`,
`adversarial` (with `_rN`), `final_audit` / `final_review` / `final_round`, `hardening`, `regression`, `gaps` or `fix`.
The files the tree already has stay until someone folds them in. A feature's own name (`project_review`,
`supervise_review_cards`) is no round.

## Slow server tests

A server test that spends seconds of real time (it waits out a production timeout, plays audio at its real pace,
walks or compiles a large tree) and guards neither a never-allowed failure nor an everyday path leaves the per-run
suite: it runs per release and on the test machine instead. Mark it on its first line, with one line saying what
makes it slow:

```go
func TestRepliesAcrossLongAudio(t *testing.T) {
	testkit.Slow(t, "plays 20 s of audio in real time") // server/internal/testkit
```

The test skips unless `PERSONA_SLOW_TESTS=1`, and the skip message carries the reason. A module's tests may not import
`testkit` (archguard's `TestModulesUseOnlyTheSPI`): they read the same switch through the module's own `slow(t, reason)`
(`server/internal/modules/voice/main_test.go`).

- **Who runs them**: the hub's whole suite (`scripts/test/test-server.sh`, which deploys run) by default: its remote
  command sets `PERSONA_SLOW_TESTS=${PERSONA_SLOW_TESTS:-1}`, written into the command because a local variable does not
  travel over ssh, so a deploy needs no change and still runs everything (`PERSONA_SLOW_TESTS=0` leaves them out). The
  release build sets it for every server test it runs (`scripts/release/build_hub_release.py`), and the test machine's
  canary sets it too. `scripts/test/server_test_env.py` lets this one `PERSONA_*` variable through. Only `go test` run
  directly (lanes, check-fast, CI shards) skips them.
- **Running them yourself**: `PERSONA_SLOW_TESTS=1 go test -count=1 -run '<Test>' ./internal/<pkg>`, before merging
  a change to what a marked test covers.
- **What stays in every run**: tests of a never-allowed failure (leaks, lost data, double sends, approval bypass) and
  the tests listed for each everyday path. Make those fast instead (fake time, smaller inputs).
- **A test of a real-time budget** (a deadline longer than an old one, a stream slower than a limit) need not leave
  the per-run suite: make the budget a package variable and divide it, and the test's own times, by
  `testkit.Scale(n)`. Every run checks the proportions in 1/n of the time; with `PERSONA_SLOW_TESTS=1` the scale is 1
  and the test runs at full size (`TestInfoTagSettledTurnWaitsForSlowResponse`, #26136).

## Bounded server package verification

Since #6286, a plain `go -C server test` uses the node package's own partitions (see "Hosted CI" above).
Diagnostic runs with `-json` or `-v` keep their normal event stream and do not use that automatic split.
The existing runner also supports those diagnostic flags and can verify either reported package set under one
600-second outer deadline:

```sh
cd server
timeout --kill-after=5s 600s python3 ../scripts/test/go_test_partitioned.py go test -count=1 \
  ./internal/assistant ./internal/assistantskills ./internal/assistantwire ./internal/hub ./internal/node
timeout --kill-after=5s 600s python3 ../scripts/test/go_test_partitioned.py go test -count=1 \
  ./internal/apierr ./internal/assistant ./internal/assistantskills ./internal/assistantwire \
  ./internal/hub ./internal/i18n ./internal/node ./internal/prompts
```

Use an isolated test environment, with a disposable database when database coverage is required (the server CI lane
prepares Postgres 18). The deadline includes discovery, compilation and execution. Exit 124 is a timeout; another
nonzero exit is a failure, even when every partition finishes. Report existing opt-in/platform skips separately.
The runner preserves caller flags, including `-skip` and `-race`; a caller's `-run` keeps the command unpartitioned.
Compare like commands: an explicit runner result does not establish that direct `go test` passed. A verifier
needs a maintainer change only to adopt this explicit entrypoint or diagnostic flags; the plain node split is
part of the test binary. Earlier measurements from before #6286 describe the serial plain command.

Shared node fixtures declare their scripted shell ready immediately; shell-readiness tests use `watchShell` to
exercise observation instead. Scripted Claude and Codex hosts poll every 20 ms; timing-sensitive start tests use
`withStartWaits` to keep the production 500 ms cadence. Virtual-time tests pin both cadences and the requirement
for two consecutive ready frames, including reset after a working frame, and exact Codex rollout matching, launcher failure and cancellation. At fixture teardown,
pending first-message checks are cancelled and joined before
the fake socket closes or shared settings are restored. Tests of delivery/recovery still await `firstWait` before
their assertions. The normal node keeps its detached delivery lifetime and all production wait limits.

The Codex app-server fixture registers a reply waiter before sending each request and wakes it on the matching
JSON-RPC response. Its five-second request budget, approval assertions and recorded responses remain intact;
cancellation, transport errors and EOF remove pending waiters without leaving its reader blocked.

### Shard tags for the assistant root package's tests (#22546, #22704)

Compiling the test binary of `server/internal/assistant` builds every test file of the package, whatever `-run`
selects. While the package is being split into components, the test files of fourteen clusters carry an opt-in,
exclusive build tag: todo, fleet, inbox, task, supervise, conversation (#22546), models, schedule, channels_ext,
approvals_asks, cards_views, repo_pr, launcher and tools_prompts (#22704). The knowledge-base files (`kb_*`), the
plumbing files (store, settings, service, hub…) and files that match no cluster stay untagged, so every shard
compiles them.

```go
//go:build !assistant_shard || assistant_todo
```

A build without tags (the pre-merge run, gopls, the default `go vet ./...` build and a plain `go test`) compiles every
file, as before. The hosted managers, affected and core-only test shards instead compile the root package in tag
groups, described below. A change that only touches one cluster's tests can compile the package's sources, the
untagged tests and that cluster's tests only; the tag to use is on the first line of the test file being changed:

```sh
cd server
go test -tags assistant_shard,assistant_todo -run 'TestTodo' ./internal/assistant
```

Helpers that tests outside a cluster also use live in `testkit_<cluster>_test.go` (and `fake_test.go`,
`helpers_test.go`), which carry no tag, so every shard compiles them. `TestAssistantShardTags`
(`server/internal/archguard/assistant_shard_test.go`) keeps testkit files untagged and free of Test, Benchmark,
Fuzz and Example functions, and accepts only the clusters above in that form (after another constraint as
`<constraint> && (!assistant_shard || assistant_<cluster>)`). A cluster is a set of file-name prefixes, not one
prefix: `workspace_`, `decision_` and `plan_` files are todo tests, and some prefixes (`agent_`, `owner_`) are
split between clusters. For a new test file, copy the tag of the existing test files that share the longest name
prefix with it, or leave it untagged: every shard then compiles it, slower but complete. A shard build that fails because a test uses a helper from another
cluster's file fails loudly at compile time; move the helper into that cluster's testkit file.

Hosted CI compiles six groups in sequence. Group 0 uses `-tags assistant_shard` and runs the untagged tests.
Compile measurements confirmed the split of the fourteen clusters into five tagged groups. Groups 1–5 each add a set of
`assistant_<cluster>` tags and run only the test names in that listing that were not in group 0, so untagged tests
run once and the exact `-run` sets are disjoint. `scripts/test/go_partitions.py` parses `assistantShardClusters` and
requires the configured groups to contain every cluster exactly once; a missing, extra or repeated cluster stops the
shard with an error instead of silently falling back to a full-package compile. The total partition budget is
divided among the non-empty groups in proportion to their effective test counts, after reserving the partitions
needed to keep each exact `-run` list below the per-argument size limit. In a non-race run this total never exceeds
the previous assistant partition count at the same CPU count. In `-race` mode an implicit budget below the number
of non-empty groups is raised to that group and argument-size minimum because each tag group is a separate test
binary; `--max-procs` still bounds concurrent test processes. An explicit partition budget and non-race runs remain
fail-closed. Existing `-tags` values, including `persona_core_only` supplied
through `GOFLAGS`, are merged with the group tags rather than replaced. Tagged test files must not declare
`func init()` or `func TestMain()`; a Python static guard in `scripts/ci/test_shards.py` checks that as well.
`TestAssistantShardRefs` (`server/internal/archguard/assistant_shard_refs_test.go`) still checks every file from
source with go/parser in check-fast, independently of the tags a test lane compiles: an untagged test file, or one
of cluster X, that names a function,
type, variable, constant, or unexported field or method only test files of other clusters declare. One mistake
does not fail to compile: an exported method that a tagged file declares on a type every shard compiles (the fake store
`memStore`, a source type, another cluster's type). The code type-asserts the store to optional interfaces at run
time (`s.store().(placementAuditStore)`), so the other shards would run without the method and take another
branch; such a method belongs in a testkit file, and `TestAssistantShardTags` refuses it in a tagged file. The tags
are temporary: remove them once the root package's tests are under 250,000 lines.

### Shard tags for the node root package's tests (#33387)

The `server/internal/node` root package is split with the same opt-in shard mechanism. W10-1e0 piloted two
disjoint clusters, `cursoracp` (the eight `cursoracp*_test.go` files) and `t3codebridge` (the eleven
`t3codebridge*_test.go` files). W10-1e1 adds four re-integrated C-class clusters: `agy` (`agy*_test.go`),
`claude` (`claude*_test.go`, `claudedesktop*_test.go`, `ccplugin*_test.go`), `larkgate` (`larkgate*_test.go`)
and `host` (`hostorca*_test.go`, `hostherdrcore*_test.go`, `herdr*_test.go`). W10-1e2 adds two more
clusters: `runtime` (the `runtime*_test.go`, `runtimes*_test.go`, `modelrun*_test.go` and
`model*_test.go` globs, 66 files / 23,930 lines at the final W10-1e2 merge base; 65 carry the
`node_runtime` clause) and `extgate` (the `external*_test.go`, `gateproxy*_test.go` and `worktree*_test.go`
globs, 26 files / 10,444 lines; 23 carry the `node_extgate` clause). The runtime line total moved from
24,096 at the original assignment base to 23,930 at the merge base because an upstream change extracted the
`runtimeHub`/`runtimeNode*` harness into the universal `testkit_runtime_test.go`, which is outside these globs;
the file count is unchanged. The `usagewindows*_test.go` prefix set
stays untagged because an in-flight change edits it; note `runtime_usagewindows_test.go` does match the
`runtime*` glob and is tagged `node_runtime` (it is a different file from the `usagewindows*` prefix
set). Each tagged file carries the
exclusive clause below (alone, or after its existing platform/live constraint); every other node test file stays
untagged. Four W10-1e2 glob files stay untagged as package-wide fixtures for the same fake-tool ratchet:
`modelrun_test.go`, `gateproxy_test.go` and `gateproxy_health_test.go` keep their pinned hand-written
`#!` scripts (`fakeModelRunCLIHome`, `gateNode`, `fakeCodexHome` and `spaceRig.skillIn`) and are
called by untagged `launchercheck_*` / `assistant_*` tests that compile in the empty shard, so the
helpers must stay universal and their `#!` literals must stay in the exact file names the baseline
pins; `external_assistant_test.go` keeps its native `!windows` constraint with no shard clause because
its POSIX shell constants and `externalAssistantFixture` are shared by the universal testkit helper
and the `!windows` external tests (a shard clause would drop them from the other clusters and break the
Windows build of testkit). None of these needs a baseline edit.

W10-1e3 adds the `assistant` cluster for the `assistant*_test.go` and `guest*_test.go` globs: 173 candidate
files (168 `assistant*`, five `guest*`), of which 169 carry the `node_assistant` clause. Four stay untagged.
`assistant_codex_test.go`, `assistant_context_rows_test.go` and `assistant_send_list_test.go` are left for the
in-flight change that edits them (#36051); `assistant_runtime_env_test.go` is a pinned hand-written fake-tool
fixture (four `#!` scripts in `testdata/node_hand_written_fakes.txt`) whose environment helpers
(`prepareRuntimeAssistantEnvironment`, `runtimeAssistantEnvironment`) are consumed by universal tests, so it
stays universal like the W10-1e2 fixture files and keeps every `#!` literal in its pinned file name; this needs
no baseline edit and puts no `#!` in testkit. The 169 tagged files hold 52,221 lines at the assignment base and
846 top-level `Test*` functions (plus one benchmark); after the shared helpers below move out they hold 51,371
lines. Across every cluster the shard-tagged share rises from 301/1,361 files (93,555 lines, 23.1% of test lines)
to 470/1,362 files (144,926 lines, 35.7%).

W10-1e4 adds the `session` cluster for the `session*_test.go`, `sessions*_test.go`, `task*_test.go` and
`inbox*_test.go` globs (74 distinct files after the `session*`/`sessions*` prefix overlap; 72 carry the
`node_session` clause) and the `launcher` cluster for the `launcher*_test.go` prefix (which also matches the
`launchers*_test.go` files), `usagewindows*_test.go` and `engine*_test.go` globs (54 distinct files; 50 carry
the `node_launcher` clause). Two session-glob files stay universal because they are `-test.run=` child entries
(re-exec section below): `task_terminal_test.go` (`TestTaskTerminalFixtureProcess`, launched by the universal
`idleTerminalTestProcess` helper) and `inbox_agy_attestation_test.go` (`TestAgyInboxWorkerHelper`, launched by the
universal `spawnTestWorkerChild` helper and by parent tests in the same file). In the launcher set,
`launcher_models_test.go` stays universal: it defines `fakeCLIHome`/`claudeInitAnswer` with the pinned hand-written
`#!` fake CLI scripts (`launcher_models_test.go 2` in `testdata/node_hand_written_fakes.txt`) and those helpers are
consumed by untagged tests (`agent_dispatch_guard_test.go`, `omp_start_model_test.go`) and by the Windows-only
universal `desktop_seed_windows_test.go`; moving the helpers would both drop them from the empty shard and move
the pinned `#!` literals out of their baseline file name. `usagewindows_test.go` stays untagged because it has a
package-level `init()` and two pinned `#!` scripts, and both `usagewindows_test.go` and
`usagewindows_agy_cli_test.go` are left byte-for-byte untouched for the in-flight external change that edits the
usage-windows suite (#36051). `usagewindows_agy_afteruse_test.go` already carries `node_agy` from W10-1e1 and is
not retagged. At the W10-1e4 assignment base the prior nine clusters cover 470/1,363 files (145,357 lines, 35.7%
of test lines); after this wave the eleven clusters cover 592/1,363 files (179,467 lines, 44.1% of test lines,
43.4% of files). The small line-count difference from the W10-1e3 figure above is upstream node-test growth
between the two merge bases; the node test tree is unchanged between the W10-1e4 branch point and the current
`main`.

Ninety-three shared declarations referenced from untagged or other-cluster tests move, not copied, into the
universal helper-only testkit (roughly 1.16k lines of helper blocks; the 157 header-less tagged files gain the
two-line shard header, so the tagged files' net total falls from 52,221 to 51,371). Eighty-seven go to
`testkit_node_shard_test.go`; six Unix-only
helpers (`connectionEndProcs`, `allExited`, `resultText`, `killPidFileAtCleanup`, `keptShell`,
`shortenKeeperStop`), moved from `!windows` origin files, go to a new sibling
`testkit_node_shard_unix_test.go` carrying `//go:build !windows`, so the Windows build never sees Unix process
helpers while every Unix shard still links them. Both testkit files hold no `Test`/`Benchmark`/`Fuzz`/`Example`
function and remain inside the root-size exemption.

W10-1e4 moves another 107 top-level declaration nodes (functions, methods, types and grouped var/const blocks;
about 1.57k lines, taking `testkit_node_shard_test.go` from 6,465 to 8,033 lines) out of 35 session/launcher
source files into the same universal testkit, so the workspace fixtures (`workspaceCall`/`workspaceGit`/
`workspacePlan`/`workspaceJournal`, `reclaimWorkspace`, `seedLegacyWorkspace` and the local-workspace plan/source
helpers), the `setHost`/`renameHost` test hosts with all their methods, the `manualDeadlineContext` and
`lockedLogBuffer` types with their methods, and the launcher/engine switch and inbox-attestation helpers are
linked into every shard. The declarations move rather than copy (an AST diff of the testkit shows exactly these
107 nodes added and none removed), and the testkit stays helper-only with no `Test`/`Benchmark`/`Fuzz`/`Example`.
None of the W10-1e4 helpers is Unix-only, so the Windows cross-compiles of the empty, session and launcher
shards pass without adding anything to `testkit_node_shard_unix_test.go`.

W10-1e5 adds the `codex` cluster for the `codex*_test.go` prefix: 134 files / 40,616 lines at the W10-1e5
merge base, of which 129 carry the `node_codex` clause (36,814 lines in the tagged files after the shared
declarations below move out). Five stay untagged. Three are left byte-for-byte untouched for in-flight changes
that edit them (#36489: `codex_desktop_test.go`, `codex_desktop_windows_test.go`; #36051:
`codex_global_state_sqlite_test.go`). `codex_start_test.go` stays universal because it defines
`TestCodexStartHelper`, the `-test.run=^TestCodexStartHelper$` child entry reached from the launcher
(`engine_switch_test.go`), runtime (`model_source_codex_test.go`) and untagged Windows
(`readonly_launch_windows_test.go`) tests plus its own re-exec parents. `codex_start_effort_cli_test.go` stays
universal as a pinned hand-written fake-tool fixture: it defines the cross-cluster `writeExecutable` writer
(used by the assistant, larkgate, launcher, managed and usage-windows clusters) whose `strings.HasPrefix(body,
"#!")` detection token is one of the six `#!` scripts the baseline pins to that exact file name, so the writer
and its token cannot move into the zero-`#!` universal testkit. The other cross-cluster codex-app fixture,
`codexAppNode`, is consumed by the untagged `desktop_start_test.go`, so it moves whole into
`testkit_node_shard_test.go`; its one inline `#!/bin/sh` CLI stub now goes through the sanctioned
`writeExecutable` writer instead of a hand-written `os.WriteFile`, which routes the literal through
`fakeexe.Write` and lowers the `codexapp_new_test.go` baseline from 4 to 3 (the ratchet only goes down). At the
W10-1e5 merge base the prior eleven clusters cover 592/1,362 files (179,467 lines, 44.1% of test lines); after
this wave the twelve clusters cover 721/1,363 files (216,281 lines, 53.1% of test lines).

The codex wave adds 102 top-level declaration nodes (functions, methods, types and grouped constants; 121
named symbols once grouped blocks are expanded) to the universal `testkit_node_shard_test.go`, which grows from
8,033 to 9,276 lines, including the `remoteFixture` remote-server harness with its methods, the codex app/bus and
catalog fixtures, and the rollout/seed helpers the other clusters and the empty shard link. The Unix-only
`listenFakeCodexBus`/`noFakeCodexBus` pair (32 lines with imports) joins
`testkit_node_shard_unix_test.go` (`!windows`, 112 to 144 lines), and the Windows-only live-console rig
(`liveConsole` with `openLiveArgv` and its `screen`/`keys`/`wait`/`alive`/`close` methods, plus `envBlock` and
`liveKeys`) moves to a new `testkit_node_shard_windows_test.go` (`//go:build windows`, 171 lines) so the
Windows build never sees the Unix bus twins and vice versa. As in the earlier waves, the declarations move, not
copy; an AST reconciliation of every `Test*`/`Benchmark*`/`Fuzz*` function against the merge base reports the
same 7,220 functions with zero added, missing or body-modified. Both the empty and the codex shard cross-compile
for `GOOS=windows GOARCH=amd64 CGO_ENABLED=0`.

Four pure platform-variant helper files, `herdrcorefake_{other,windows}_test.go` and
`claudepeer_fake_{other,windows}_test.go`, keep their native `!windows` / `_windows` platform constraint and no
shard clause: they define the platform-specific `listenHCTest` / `listenFakeInbox` socket implementations that
the universal testkit calls, so they must compile in every shard on their own platform (Go cannot give one file
two platform-specific definitions of the same symbol). Two more files stay untagged for the hand-written fake-tool
ratchet (`TestNodeTestsWriteFakeToolsWithFakeexe`, `testdata/node_hand_written_fakes.txt`):
`herdragent_shell_test.go` (`fakeProgram`, one `#!` script) and `claudedesktop_new_test.go`
(`fakeClaudeOnPath` plus two inline seed scripts, three in total). Their `#!` literals are pinned to those exact
file names and their helpers are called by untagged tests outside the host/claude clusters, so moving the helpers
into testkit would both leave the empty shard unable to resolve them and make the per-file counts fall below the
committed baseline; keeping the files universal preserves the counts and needs no baseline edit. The ratchet only
goes down, so a future conversion to `fakeexe.Write` may lower those entries.

Process-wide hooks are a third class of universal file. The root package has exactly one `TestMain`, in
`hostorca_test.go`; it installs the throw-away `HOME` isolation and dispatches the test binary's child modes
(runner, preflight, plugin, fake CLI, partitioned re-execution). Tagging that file `node_host` would leave
`TestMain` out of the empty shard and every other cluster shard, so those binaries would run without HOME
isolation and child-mode handling; `hostorca_test.go` therefore carries no shard clause and compiles in every
shard. The same rule applies to package-level `init()` defaults that must hold in every binary: the no-real-herdr
`launchHerdr` stub and `herdr.ReportSeq` default (formerly `herdrstart_test.go`) and the no-probe
`claudeStartAuthOf` unknown-answer stub (formerly `claude_start_signin_test.go`) live in the untagged
testkit (now `testkit_shard_boot_test.go`), which every shard compiles. W10-1e2 moves two more package-level hooks
there: the `codex.exe` child-process dispatcher from `modelrun_native_windows_test.go` (a no-op unless
the test binary is renamed `codex.exe`) and the Windows-only `makePrivateDir = EnsurePrivateDir` wiring
from `runtimepipe_windows_test.go`, expressed through the cross-platform `prepareNodeSocketDir` helper so
the universal init compiles on every GOOS. Neither is a `Test`/`Benchmark`/`Fuzz`/`Example`
function, so adding these hooks keeps testkit helper-only and inside the root-size exemption; `TestMain` does
match the test-function rule, which is why it stays in the universal harness file rather than testkit.
`TestNodeShardTags` rejects any `func TestMain(` or top-level `func init()` in a shard-tagged file, with planted
self-tests for both the tagged rejection and the untagged allowance.

```go
//go:build !node_shard || node_cursoracp
```

A build without `node_shard` is unchanged and compiles every file. `-tags node_shard` alone compiles the sources,
the untagged tests and the shared testkit with no cluster; add one cluster tag to compile that cluster's tests too:

```sh
cd server
go test -tags node_shard,node_cursoracp -run '^TestCursorACP' ./internal/node
go test -tags node_shard,node_t3codebridge -run 'TestT3Code' ./internal/node
go test -tags node_shard,node_agy -run 'TestAgy' ./internal/node
go test -tags node_shard,node_claude -run 'TestClaude' ./internal/node
go test -tags node_shard,node_larkgate -run 'TestLarkGate' ./internal/node
go test -tags node_shard,node_host -run 'TestHerdr' ./internal/node
go test -tags node_shard,node_runtime -run 'TestModel' ./internal/node
go test -tags node_shard,node_extgate -run 'TestGateProxy' ./internal/node
go test -tags node_shard,node_assistant -run 'Test(Assistant|Guest)' ./internal/node
go test -tags node_shard,node_session -run 'Test(Session|Sessions|Task|Inbox)' ./internal/node
go test -tags node_shard,node_launcher -run 'Test(Launcher|Launchers|UsageWindows|Engine)' ./internal/node
go test -tags node_shard,node_codex -run 'TestCodex' ./internal/node
```

Every shard is compile-checked together with the empty shard (`-tags node_shard`) and the default build:

```sh
for s in node_cursoracp node_t3codebridge node_agy node_claude node_larkgate node_host node_runtime node_extgate node_assistant node_session node_launcher node_codex; do
  go test -tags "node_shard,$s" -c -o /dev/null ./internal/node
done
```

Helpers shared by a cluster and an untagged test (the fake cursor ACP server and its trace/queue/peer helpers;
the herdr/orca and Claude peer fakes and their closures; the agy clock/scale fixtures; the larkgate policy
helpers) live in untagged `testkit_shard_<domain>_test.go` files, which every shard compiles and which must hold
no Test, Benchmark, Fuzz or Example function. Phase 0 (#33387) split the former 9,276-line
`testkit_node_shard_test.go` mechanically into domain-owned files (`cursor`, `herdr`, `orca`, `host`, `agy`,
`claude`, `desktop`, `inbox`, `policy`, `assistant`, `launcher`, `runtime`, `workspace`, `history`, `codex`,
`codexapp`, `remote`, `node`, `misc`, and `boot` for the process-wide `init` hooks and package variables); the
largest is 1,006 lines and the old filename is only a pointer comment. New shared helpers belong in the real
consuming domain's file or a secondary domain's `//persona:layer testkit` subpackage, not in a new catch-all
monolith. W10-1e2 adds the runtime dial and call helpers and the extgate/gate
proxy fixtures to their owning domain files: the `fakeRuntime` dial/tap family (`dialRuntime`, `dialRuntimeAt`, `runtimeOn`,
`dshHello`, `nodeCall`/`nodeCallRaw`/`nodeCallWithoutAttestation`, `listed`) and the test runtime host/listener
rigs, the `fakeAPI`/`ledgerNode` gate fixtures, the `worktreeFixture`
repository helpers and the cross-cluster model-run helpers (`runModelWithNode`, `mustAgyWarmRun`,
`spawnedBy`, `runtimeGone`, `setModel` and the test-only helpers `openGate`/`grantGate`,
`Node.runtimeWorkspaces`, `scriptHub.lastCard`, `agyModelRunPool.workerPIDs`). The `gateNode`,
`fakeCodexHome`, `fakeModelRunCLIHome` and `spaceRig.skillIn` fixtures stay in their untagged
origin files (above) because the fake-tool baseline pins their `#!` literals to those file names. The
`runtimeHub`/`runtimeNode`/`runtimeNodeOn`/`runtimeNodeTapped`/`lastList`/`listCount` harness is owned by the
upstream untagged `testkit_runtime_test.go` (added independently of this shard change); W10-1e2 reuses it rather
than declaring a second copy. The
declarations that move into testkit are moved,
not copied, so no symbol is duplicated;
`TestNodeShardRefs` is the authoritative work list for that move. `TestNodeShardTags` and `TestNodeShardRefs`
(`server/internal/archguard/node_shard_test.go`, `node_shard_refs_test.go`), with planted self-tests, enforce the
clause form/cluster list, the helper-only testkit, the source-level cross-shard reference rule and the ban on
`TestMain`/`init` in shard-tagged files. The root-package size ratchet does not count the gofmt-mandated shard
header/blank separator in the historical totals. It also excludes a helper-only `testkit_*_test.go` file from
`test_files`/`test_lines`, but records those files' raw total independently as `testkit_lines` in
`node_root.txt` and `hub_root.txt`, so the exemption can no longer hide unbounded fixture growth. The tags are
temporary, like the assistant ones.

#### Re-exec -test.run child helpers must be untagged

A harness that re-runs the current test binary as a fake child passes `-test.run=^TestFoo$`; that names `TestFoo`
inside a string literal, so the symbol-level `TestNodeShardRefs` guard cannot see the reference. The child entry
must be linked into every shard binary that can launch it. Keep the `TestFoo` declaration in a shard-untagged file
(remove its `!node_shard || node_<cluster>` clause while preserving any pre-existing platform constraint), or move
the entry and the small shared helper closure it needs into an untagged file. An entry hidden behind one cluster
tag is absent from every other shard's binary, so the parent re-exec test fails or times out: this is the P2 review
note on #36390 (`TestAgyWarmFakeACPHelper` under `node_agy`, and `TestCursorACPHelperProcess` reached from the
untagged cursor launcher check). W10-1e4 hits the same rule for two session-cluster entries:
`TestTaskTerminalFixtureProcess` in `task_terminal_test.go` (reached via `-test.run=^TestTaskTerminalFixtureProcess$`
from the universal `idleTerminalTestProcess` helper) and `TestAgyInboxWorkerHelper` in
`inbox_agy_attestation_test.go` (reached via `-test.run=^TestAgyInboxWorkerHelper$` from the universal
`spawnTestWorkerChild` helper and from parent tests in the same file). Both files therefore keep no shard clause
and carry a one-line `Universal re-exec child entry ...` comment above `package node`. W10-1e5 hits the same rule
for the codex cluster: `TestCodexStartHelper` in `codex_start_test.go` is reached by `-test.run=^TestCodexStartHelper$`
from codex parents in the same universal file, from the launcher `engine_switch_test.go` and the runtime
`model_source_codex_test.go`, and from the untagged Windows `readonly_launch_windows_test.go`, so
`codex_start_test.go` keeps no shard clause and stays linked into every shard binary. `TestNodeShardTags` scans every string literal for `-test.run=^?Test...` and
reports when an untagged or different-cluster caller points at a shard-tagged entry; `TestNodeShardReexecRunPlanted`
and the `TestNodeShardTagsPlanted` re-exec cases pin the red (cross-shard/testkit reference) and green (universal
helper) shapes (Refs #33387).

#### Feedback-time baseline and the migration gate (#33387)

`node_shard` is a transitional facility, not the default direction for every slow node test. Mechanical addition
of clusters is paused: propose another cluster only when a same-host measurement shows at least a **20%** reduction
in the target feedback command's wall time (compile or focused test), and prefer extracting a single-domain package
that compiles without constructing `*Node` first. The measurements below show why. A first shard-variant build
avoids much of the default test-file compilation, but a warm `go test -c` still spends about eight seconds linking
each of these binaries, so tagging alone does not shorten the warm edit-test loop.

Conditions: AMD EPYC 9Y24 (32 logical CPUs), 123 GiB RAM, Linux 6.8, Go 1.27.3, `GOMAXPROCS=8`,
`GOMEMLIMIT=12GiB`, `nice -n 10`, the machine's inherited `GOFLAGS=-p=4`, and GNU `time -v`. This was a shared
development host with light other activity; the numbers are single-run indications, not controlled benchmarks.
"First" means a new empty `GOCACHE`: the leaf ran first, then default and the shard variants, so shared
dependencies were already partly built. "Warm" repeats the same command with that cache. Roots use
`go test -c -o /dev/null`; the leaf uses `go test -count=1 -run '^$' ./internal/node/agentexec/codex/codexhistory`.
Entries are wall seconds and GNU time Maximum RSS in MiB.

| Target | First normal compile s / MiB | Warm normal compile s / MiB | First race build s / MiB | Focused `-race` go test s / MiB |
| --- | ---: | ---: | ---: | ---: |
| `codexhistory` leaf | 23.54 / 331 | 0.64 / 301 | 51.75 / 1725 (full package race run) | 1.86 / 335 |
| node default root | 173.69 / 6689 | 8.36 / 3219 | 261.53 / 6086 | 9.89 / 3034 |
| node empty shard | 32.46 / 4515 | 7.91 / 3108 | 78.04 / 4212 | 9.12 / 2875 |
| `node_codex` | 34.60 / 4773 | 8.41 / 3101 | 77.26 / 4445 | 9.48 / 2898 |
| `node_assistant` | 36.02 / 5019 | 7.88 / 3127 | 74.12 / 4649 | 21.69 / 2905 |

The race column is `go test -race -c -o /dev/null` for the roots; for the leaf it is the first
`go test -race -count=1 ./internal/node/agentexec/codex/codexhistory`, including its initial race dependency build and
all 13 tests. Focused runs use `-race -count=1 -run '^TestOpaqueTranscriptCacheOracleEqualMtimeTieBreak$'` for the
leaf, `^TestShellFirstWord$` for default and the empty shard, `^TestCodexCatalogLogNamesOnlyThePath$` for
`node_codex`, and `^TestAssistantBypassShellNames$` for `node_assistant`. Their wall time includes the cached go
build/link and the test process, not the test body alone.

Every A/B test-migration slice must explicitly list:

1. the original scenario: file, test and user-visible behavior;
2. the production entry point exercised after the move, never a copied parallel production state machine;
3. the assertion mapping from old to new, including negative and error paths;
4. platform coverage: Linux, macOS and Windows where applicable, build constraints, and universal `-test.run`
   re-exec child entries.

A semantic migration also supplies one directed counterexample or mutation self-proof: temporarily break the
targeted production condition (or restore the old bug), show that the migrated test fails for that reason, then
revert the mutation. Function-name totals, tag coverage and root line counts are supporting inventory checks, not
acceptance by themselves. A pure move uses a stronger and cheaper check: AST declaration bodies and the
package-wide `Test`/`Benchmark`/`Fuzz`/`Example` multiset (names and body hashes) match the base exactly. This
Phase 0 split moved all 679 testkit declarations and preserved all 7,218 matching test functions unchanged.

### Node test placement and fixture layering (#33387)

Prefer unit tests beside the domain code they exercise. A test that needs a shared production fixture moves with its
consumer into a second-level domain package, `server/internal/node/<domain>/<pkg>test`, declaring
`//persona:layer testkit`, or into `server/internal/testkit/*`. Do not add another first-level `internal/node/*test`
package containing production Go: `codexapptest` is the only registered historical exception and that list may only
shrink. `TestNodeTestLayerGuard` and its planted cases enforce this.

A first-level directory containing only `*_test.go` is a black-box test cluster, not a production package. Such
directories, for example `internal/node/agytranscripttest`, and zero-production
`internal/node/integration/<cluster>` suites stay outside the package admission inventory and do not consume the 45
canonical domain-group ceiling. Keep those clusters free of non-test `.go` files; reusable production helpers belong
in a domain testkit package instead.

The node root's white-box export surface is bounded: `export_test.go` and `export_*_test.go` under
`server/internal/node` may total at most 150 lines across all such files (`TestNodeExportTestLineLimit`). When a
cross-package test needs internal diagnostic state, prefer a production read-only snapshot and RPC type in
`internal/nodeproto` over widening that export surface. The `agytranscripttest` harness is the local lifecycle
pattern: each fixture gets a throw-away `HOME` and a controlled `PATH`, and cleanup cancels the RPC context, closes both
pipe ends and waits for the node and manager Serve goroutines before the environment is restored.

### Shard tags for the hub root package's tests (#34788)

The `server/internal/hub` root package uses the same opt-in mechanism for its first three clusters. At the first
cut, 46 `push*_test.go` files carry `hub_push`, 36 update files (34 `selfupdate*` files plus
`update_failure_delivery_test.go` and `hello_shutdown_test.go`, whose controlled-shutdown test uses the update
recovery fixture) carry `hub_update`, and nine artifact files (`artifacts*` and
`config_artifacts_test.go`) carry `hub_artifacts`. A tagged file starts with `!hub_shard || hub_<cluster>` or keeps
its existing platform constraint as `<constraint> && (!hub_shard || hub_<cluster>)`. The default build still compiles
every test; `-tags hub_shard` compiles only the untagged universal tests, and `-tags hub_shard,hub_<cluster>` adds
one cluster.

Shared fixtures move (not copied) into the untagged, helper-only `hub_shard_helpers_test.go`. Its name deliberately
does not start with `testkit_`: the hub's `testkit_lines` budget is already at its 191-line cap, so this pure move
stays in the ordinary `test_lines` total where those declarations were counted before; deleting the emptied
`push_helpers_test.go` offsets the added file in `test_files`. The Hub shard guard still requires this file to be
untagged and helper-only. `push_relay_test.go` and `push_mac_test.go` stay untagged because their shared wait helpers
contain `time.Sleep` calls pinned to those file names by `scripts/ci/sleep_baseline.json`, and
`selfupdate_cutover_reference_test.go` stays untagged because `TestMain` calls `runCutoverFixture`.
Helpers that import `internal/upgrade` stay in a `selfupdate_*` update file: the upgrade-import guard does not
exempt the shared helper file, and an untagged caller of such a helper (such as `hello_shutdown_test.go`) joins
`hub_update`.
`TestHubShardTags` and `TestHubShardRefs` (`server/internal/archguard/hub_shard_test.go`,
`hub_shard_refs_test.go`), including planted red/green cases, enforce the clause form and cluster list, the
helper-only shared file, process-wide hooks, exported methods on shared types, `-test.run=` child entries and
cross-shard symbol references. CI does not run the three shards separately yet; the default suite remains the
authoritative full run while the clusters and universal-test share are being measured.

### Assistant and Hub test placement and fixture layering (#34788)

Plan F applies to the assistant and hub roots as well as the node root: **mechanical growth of the
`assistant_shard` and `hub_shard` clusters is frozen**. New tests go to the layer that owns the behavior instead of
adding another root-package cluster or file-name prefix. The target has four layers:

1. A business or component domain owns its implementation and the fast unit tests beside it.
2. When several implementations share one contract, the owning domain keeps a small contract suite that each
   implementation runs, rather than copying the scenarios into every root test file.
3. Cross-domain black-box suites live in subpackages with **zero production `.go` files**, for example
   `internal/assistant/<domain>/integration`, `internal/hub/integration/<cluster>`, `internal/hub/swarmhttptest`
   and `internal/hub/storeguard`. Such directories are ordinary test clusters and need no exception.
4. The root package keeps white-box composition and wiring plus only its narrow assembly tests. Shared fixtures
   move with their consumers into a second-level domain testkit or `server/internal/testkit/*`, not into a new
   root-level catch-all.

Do not add a first-level `internal/assistant/*test` or `internal/hub/*test` package containing production Go, and
do not add one whose production files declare `//persona:layer testkit` under another name. The historical exception
list is now empty: `modeleval` lives under `assistant/models/`, `upgradetest` under `hub/updateprogram/`,
`tunneltest` under `hub/federation/` and `setuproutestest` under `hub/routeowner/`. The allowlist may only shrink,
and a new entry does not help because the guard compares it with the merge-base inventory.
`TestAssistantHubTestLayerGuard` and its planted cases enforce this.

The root white-box export surface is bounded separately: `export_test.go` and `export_*_test.go` directly under
`internal/assistant` and under `internal/hub` may each total at most 150 lines across all matching files
(`TestAssistantHubExportTestLineLimit`). Prefer a domain testkit or a typed production read-only snapshot over
widening that surface.

`testdata/assistant_hub_globals.txt` locks the remaining root-package bulk with the same AST rule as
`node_globals.txt`: `hub_fields` (the fields of `type Hub`), `hub_mutable_globals`,
`assistant_mutable_globals` (non-test package-level `var` names; `Service` fields stay in `assistant_root.txt`) and
`assistant_testkit_lines` (the raw total of helper-only `testkit_*_test.go` files). All four only shrink and are
compared with the merge base. Lower them with:

```sh
cd server
ASSISTANT_HUB_GLOBALS_UPDATE=1 go test -count=1 -run '^TestAssistantHubGlobalsOnlyShrinks$' ./internal/archguard
# or: python3 scripts/ci/lower_baselines.py --only assistant-hub-globals
```

An A/B test extraction or split has four acceptance red lines:

1. **No assertion loss and a mutation proof.** Map every original assertion, including negative and error paths,
   to the migrated test. For a semantic move, temporarily break the exact production condition under test (a
   one-line mutation is enough), show that the migrated test fails for that reason, then revert the mutation and
   rerun; name the mutation and the observed failure in the PR. A pure move may instead prove exact preservation by
   comparing declaration bodies and the package-wide `Test`/`Benchmark`/`Fuzz`/`Example` multiset with the base.
2. **No copied state machine.** Exercise the real production entry point and state transitions. A parallel fake
   implementation of the logic under test does not count as a migration.
3. **Re-exec helpers stay untagged.** A child entry named by `-test.run=^Test...$` in a string literal must be
   linked into every shard binary that can launch it; keep its declaration (and the closure it needs) free of the
   cluster tag, preserving any platform constraint.
4. **Isolated, joined fixtures.** Give each fixture a throw-away `HOME` and controlled `PATH`, restore changed
   environment and settings, cancel contexts, close pipes and listeners, and wait for spawned goroutines and
   servers before cleanup returns.

See `server/internal/archguard/assistant_hub_test_layer_guard_test.go` and
`assistant_hub_globals_ratchet_test.go` for the exact diagnostics and planted red/green cases.

## Go build cache across worktrees

Unless `-trimpath` is set, Go's build cache key for a package includes the package's absolute directory. The same
package at the same commit is then compiled and cached once per checkout: a machine with dozens of worktrees keeps a
copy of every package for each, and every new worktree starts cold. With `-trimpath` all checkouts share one entry
(#10614).

The scripts that build and test Go for verification add `-trimpath` to `GOFLAGS`: `scripts/check-fast.sh`,
`scripts/ci/server.sh`, `scripts/test/server_test_env.py` (so `scripts/test/test-server.sh` on the hub machine and the
CI server shards), `scripts/test/relay_sim_e2e.sh` and the PR watcher's verification environment. Each keeps its base
value and adds `-trimpath` unless that value already sets the flag; `-trimpath=false` opts out. All but the watcher
start from the effective `GOFLAGS` (the environment, else `go env -w`). The watcher starts from the `GOFLAGS` in its
own environment, else its default (`docs/operations/pr-review-automation.md`); either one overrides a
`go env -w GOFLAGS`, so opt out there by setting `GOFLAGS` in the watcher's environment. `scripts/test/go_trimpath.sh`
holds the rule for the shell scripts. Their steps that change one flag do it on the command line (`go vet -ldflags=`,
`go build -mod=readonly`), never by replacing `GOFLAGS` (the test steps in the next section extend it instead). The
server test launcher passes the value on explicitly: the temporary `HOME` it gives the tests would hide a
`go env -w` setting.

Tests find repository files from the working directory (`go test` runs in the package directory), never through
`runtime.Caller`: under `-trimpath` its file names are module paths (#1133).

On a machine with many worktrees, set it for every Go command:

```sh
go env -w GOFLAGS=-trimpath
```

The trade-off: binaries and stack traces then name source files by module path
(`github.com/nwverse/persona/server/...`) instead of the local directory, so a debugger (Delve, an IDE) needs a
source path mapping to open them. Release builds already use `-trimpath` (`docs/operations/release.md`). Most server
test binaries that the CI scripts and `scripts/check-fast.sh` build leave out DWARF; see the next section.

## Test binaries without debug information

The CI server shards, `scripts/ci/affected.sh`'s affected Go tests, check-fast's `go test` runs in `server/` and the CI tag steps
that test `internal/assistant` build their test binaries without DWARF debug information (#26136), as listed below.
`scripts/test/go_trimpath.sh --test` prints their `GOFLAGS`: the value above plus two flags.

- `-gcflags=github.com/nwverse/persona/server/internal/assistant=-dwarf=false`: the compiler writes no DWARF for the
  assistant root package, the module's largest compile, or for its test variant.
- `-ldflags=-w`: the linker writes none into each test binary the command names.

Where it applies:

- `scripts/ci/server.sh`: every shard (plain and core only) and the five steps that test `internal/assistant` with a
  `persona_without_*` tag.
- `scripts/ci/affected.sh`: the affected Go tests.
- `scripts/check-fast.sh`: its `go test` runs in `server/` (the package groups and the repo-wide guards).

Where it does not: `go build` and `go vet` everywhere; the `sdk/go` and sample extension tests; the build lane and the
other tag steps of `scripts/ci/server.sh`, which do not build the assistant's test binary; the steps that build
programs as a release does (`scripts/ci/core-install.py`, `scripts/ci/core-only-smoke.py`); every release and
production build (`scripts/release/`); `scripts/test/test-server.sh`; `scripts/test/relay_sim_e2e.sh`; the
prompt-sizes ratchet of `scripts/ci/lower_baselines.py`; and the reruns of check-fast's `--compare-main`, which take
its plain `GOFLAGS`. The PR watcher's default `GOFLAGS` already leaves DWARF out of every package; it sets `-gcflags`
and `-ldflags`, so the helper passes it through unchanged (`docs/operations/pr-review-automation.md`).

Measured on one machine (32 CPUs), three interleaved uncached `go test -c` builds of `./internal/assistant` with its
dependencies cached: wall time 41.1-41.7 s became 39.1-39.3 s (median 41.4 to 39.2 s, 5% less), user CPU 245-254 s
became 216-222 s (mean 249 to 220 s, 12% less), and peak memory 12.9-13.4 GiB became 11.0-11.4 GiB (median 13.2 to
11.2 GiB, 15% less). CI builds that test binary about nine times per run.

The cost: a debugger (Delve, gdb, an IDE) cannot read these test binaries or their core dumps. Panic and race stack
traces, `runtime.Caller`, profiles and build information keep working: they come from the line table and the build
information section, which both flags keep (`-w` drops DWARF only, unlike `-s`). The build information also records
the `-gcflags` setting.

The pattern names one package. With `all=`, every package would compile one way for these steps and another for
`go build` and `go vet` on the same build cache. Even with one package, the non-test `internal/assistant` that
`go vet` and `go build` compile is a different cache entry from the one the tests of its importers compile. A run that
does both (`scripts/check-fast.sh`, `scripts/ci/full.sh` on one machine) compiles it, and the packages that import it
directly, once each way.

The flags are added only when `GOFLAGS` (the environment, else `go env -w`) sets neither `-gcflags` nor `-ldflags`:
a caller's own flags win and pass through unchanged.

To keep the debug information, set `PERSONA_GO_TEST_DWARF=1` (any value but empty or `0`). `--test` then prints the
same as the helper without `--test`:

```sh
PERSONA_GO_TEST_DWARF=1 scripts/check-fast.sh
PERSONA_GO_TEST_DWARF=1 bash scripts/ci/server.sh managers
```

These scripts set `GOFLAGS` only for their own steps, so a `dlv test` or `go test` you start yourself keeps DWARF,
including a rerun line that check-fast prints. If your own `GOFLAGS` carries `-ldflags=-w`, a debugger cannot read the
binary even when it passes its own `-gcflags`: pass `-ldflags=` on its command line, as in
`dlv test --build-flags=-ldflags=`, or set `GOFLAGS` to a value without it. An empty `GOFLAGS` does not help when the
value comes from `go env -w`: Go then reads that one. The PR watcher does not pass the switch on: to keep DWARF there,
give it a `GOFLAGS` with its own `-gcflags` or `-ldflags` (`-ldflags=`, for example).

## Test steps without go test's vet

`go test` runs a subset of `go vet`'s checks on each package it tests (`-vet` in `go help testflag`). It starts when
the package has compiled, and the package's tests wait for it. For `internal/assistant` that is on the test build's
critical path. The runs below also run a full `go vet` over the same packages, and no such run passes unless that vet
passed. There, `scripts/ci/server-shards.py --vetted` adds `-vet=off` to the `go test` commands of those packages:
the listing and test runs.

Where it applies:

- `scripts/ci/affected.sh`: the affected Go tests. 'Go vet (affected packages, Linux)' vets the same `packages.txt`
  beside them, and its failure fails the script. The repo-wide guard packages outside `packages.txt` keep go test's
  vet.
- `scripts/ci/server.sh` with every lane (no argument, or `all`): the plain shards. 'Server vet'
  (`go vet ./...` in `server/`) runs before them in the same run, and its failure ends the run.
- `scripts/ci/full.sh`: the same shards, when the server-build lane is in the same run. That lane runs
  'Server vet', and its failure fails the run. full.sh tells the shard lanes with `PERSONA_CI_SERVER_VETTED=1`.
- `.github/workflows/server-test.yml`: the same shards. The `build` checks job of the same run runs 'Server vet', and the
  workflow sets `PERSONA_CI_SERVER_VETTED=1` for the shards.

Where it does not:

- A shard lane run alone, and a `full.sh` run without server-build (`PERSONA_CI_FULL_INCLUDE`, `PERSONA_CI_FULL_EXCLUDE`).
- The core-only shards and the steps with a build tag (`persona_core_only`, `persona_without_*`, `build-tags.txt`)
  compile files their tag selects, which the untagged vet has not read. `--race` keeps it for the same reason: the
  race tag adds the `race_test.go` files.
- `scripts/check-fast.sh`, `scripts/test/test-server.sh`, the `sdk/go` and sample extension tests, and every other
  `go test` in the CI scripts.

Nothing is checked less:

- go test's checks are all in `go vet`'s default set, which runs every analyzer `go tool vet help` lists. With Go
  1.27, go test runs atomic, bools, buildtag, directive, errorsas, ifaceassert, nilfunc, printf, slog, stdversion,
  stringintconv and tests (`defaultVetFlags` in `cmd/go/internal/test/test.go`).
- `go vet` checks each package with its test files, as go test does.
- The assistant root package's shard tags only leave test files out ("Shard tags for the assistant root package's
  tests" above). In each tag group, every package of the root's test build compiles some of the files it compiles with
  no tag, and no other package comes in.

Measured on one machine (32 CPUs) with CI's test flags (`scripts/test/go_trimpath.sh --test`), interleaved, each
build recompiling only the test builds it names, with their dependencies cached:

- `go test -c` of `./internal/assistant` with no tag, the build `go test ./internal/assistant` makes, four builds each
  way: wall time 40.0-40.6 s became 36.6-37.0 s (mean 40.4 to 36.8 s, 9% less) and user CPU 200-210 s became
  182-190 s (mean 204 to 186 s, 9% less). Peak memory stayed at 9.8-10.6 GiB. No go test that passes `-vet=off` here
  makes this build.
- The same package with each of its six tag groups' tags, two builds each way per group: the builds those make.
  A shard that tests this package, and `affected.sh` when it does, builds the six groups one after another while it
  lists their tests. Each group's mean wall time fell by 0.65-1.3 s (4-6%) and its user CPU by 9-11%. Summed over
  the six groups, the mean wall time went from 127.70 s to 121.55 s (6.15 s, 5% less) and the mean user CPU from
  629 s to 568 s (10% less). Peak memory stayed at 4.2-5.8 GiB.
- One `go test -c` of the 352 other packages under `internal/assistant/` that have tests, three builds with vet and
  four without: user CPU 683-692 s became 636-660 s (mean 688 to 646 s, 6% less). Wall time 29.5-32.2 s became
  27.4-30.0 s; the two ranges overlap. A fourth build with vet, the first of the series (37.7 s, 813 s user), is left
  out.

To keep go test's vet, set `PERSONA_GO_TEST_VET=1` (any value but empty or `0`):

```sh
PERSONA_GO_TEST_VET=1 bash scripts/ci/affected.sh
PERSONA_GO_TEST_VET=1 bash scripts/ci/server.sh
PERSONA_GO_TEST_VET=1 bash scripts/ci/full.sh
```

## Heavy build slots

Many worktrees share one machine, and xcodebuild, Gradle or a large `go test` started together slow each other down
until tests time out. `scripts/heavy_slot.py` gives each kind of heavy build a few machine-wide slots, so they queue
instead (#10714):

```sh
python3 scripts/heavy_slot.py run --kind xcode|gradle|go|web -- <command> [<argument>...]
python3 scripts/heavy_slot.py status    # every kind's slots, who holds them and who waits, for how long
python3 scripts/heavy_slot.py count --kind go    # that kind's slot count (0: no limit)
```

- **Who takes one**: `scripts/app/sim.sh` for its xcodebuild (`xcode`), `scripts/app/android.sh` for every Gradle build
  (`gradle`), and `scripts/check-fast.sh` for each `go test` / `go build` / `go vet` (`go`) and vitest (`web`) step; its
  gofmt step compiles nothing and takes none. `scripts/test/test-server.sh` takes a `go` slot of the machine it runs
  the tests on, for the whole run; a local `PERSONA_HEAVY_SLOTS` travels with it, so `0` skips that queue. check-fast
  takes the slot outside the step's timeout, so time in the queue is not a hung check; a wait past the slot timeout is
  a TIMEOUT that says the check never ran. While a step waits, check-fast prints the helper's waiting line on stderr at
  once, and its line when the slot comes free (`check-fast: go test ./...: waiting for a go slot (3 busy, up to 45m)`);
  the summary counts the wait apart from the check's own time (`PASS     server go test ./... (95s, plus 140s waiting
  for a go slot)`). With `PERSONA_HEAVY_SLOTS=0`, or without `python3`, check-fast and `android.sh` run the command directly,
  without the helper.
- **check-fast keeps its queue short**: at most as many of its go checks run or queue at a time as there are go slots
  when it starts. The rest wait inside check-fast and start as those end, so a change with hundreds of packages does not
  put hundreds of calls ahead of the next command. The summary's times leave that wait out. It also means that one
  check-fast run by itself does not go above the go count in load mode; several together do.
- **A slot** is an exclusive `fcntl.flock` on a lock file in a per-user cache directory
  (`~/Library/Caches/persona/slots` on macOS, else `$XDG_CACHE_HOME/persona/slots` or `~/.cache/persona/slots`;
  `PERSONA_HEAVY_SLOT_DIR` moves it). The helper holds the lock and runs the command as its child. The lock is not
  inherited, so a daemon the build leaves running (Gradle's, Xcode's build service) never keeps a slot, and a helper
  that dies, even by SIGKILL, frees its own.
- **How many**: the core count divided by 7 for `xcode` and `gradle` and by 4 for `go` and `web`, at least 1 (14 cores:
  2, 2, 3, 3). `PERSONA_HEAVY_SLOTS_<KIND>=<n>` sets one kind's count (`PERSONA_HEAVY_SLOTS_GO=1`; `0` is no limit).
  `PERSONA_HEAVY_SLOTS_TOTAL=<n>` also limits all kinds together (default `0`, no limit). A build then takes a slot of
  its kind and one of the total, both or neither; a kind without a limit of its own still counts towards the total.
- **By load beyond the counts** (`PERSONA_HEAVY_SLOTS_LOAD=1`, off by default): `go` and `web` commands start when the
  machine has room, however many run. They share one queue, and only its first call looks at the machine. It never
  starts while available memory is under `PERSONA_HEAVY_SLOTS_LOAD_MEMORY` GiB (default a quarter of the machine's
  memory). With enough memory it starts at once where the fixed counts would let it: fewer of its kind run than its
  count, and fewer of all kinds than the total, if there is one. A batch of short commands is therefore no slower than
  with the counts, and other programs keeping the CPU busy cannot hold up every test. Above the counts it starts when:
  - the last heavy build still running started at least 20 seconds ago. A Go test compiles first and takes its memory
    after that, so a shorter gap would let several in before the first one shows;
  - the CPU, measured over two seconds from `/proc/stat`, is at most `PERSONA_HEAVY_SLOTS_LOAD_CPU` percent busy
    (default 75). The load average is not used: it lags by a minute.

  The waiting line ends in the reason (`…, up to 45m): CPU 91% busy, over the 75% ceiling`), and `status` shows the
  readings and limits. Nothing that runs is paused or ended, so a test that grows later can still pass a limit.
  A count of 0 (no limit) leaves only the memory to hold that kind up. `xcode` and `gradle` keep their counts, and
  `PERSONA_HEAVY_SLOTS=0` still turns everything off. A worktree whose script is older, or a caller without the setting,
  goes by its count on top of what runs by load, so set the variables where every shell and Agent on the machine gets
  them. Without `/proc` (macOS) the counts apply.
- **This machine's defaults**: `config.json` in the slot directory holds the counts for callers whose `PERSONA_*`
  variables were stripped on the way. Every field is optional, and a variable that is set wins. A file that is not
  valid stops the helper with exit 125. The first call in line reads the file again before each try, so a changed count
  applies to calls that already wait. After a lowered one, what already runs finishes, and new calls take only the
  slots below it. A call that reads the file while it is being written goes on with the counts it had.

  ```json
  {"total": 4, "go": 2, "web": 2, "gradle": 1, "xcode": 1, "go_partitions_max": 6}
  ```

- **Go partitions**: `PERSONA_GO_TEST_PARTITIONS_MAX=<n>` caps how many processes one large package's tests split into
  (`scripts/test/go_partitions.py`, with `-race` too, and `internal/node`'s own split unless `NODE_TEST_PARTITIONS` is
  set). A command in a `go` slot gets `go_partitions_max` as that variable. A package whose test names do not fit in
  that many `-run` arguments keeps the fewest partitions that hold them. A lower cap makes
  each process run longer, and matching a longer `-run` list costs CPU for every test, so keep each partition well
  inside Go's ten-minute timeout.
- **Waiting**: one line on stderr when it starts to wait and one when it gets a slot. After `PERSONA_HEAVY_SLOT_TIMEOUT`
  seconds (default 2700, 45 minutes) it gives up with one line and exit 124, without running the command.
- **Order**: calls of one kind get their slots first come, first served. A call takes the kind's next number, a
  `<kind>.ticket.<n>` file in the slot directory that it keeps locked until it has a slot or gives up, and tries for a
  slot only when no lower number is locked. A waiter that dies, even by SIGKILL, loses its lock and so its place. A
  suspended one (Ctrl-Z) keeps it and holds up those behind it. With a total, the first in line of each kind compete for
  it. A worktree whose script is older than the tickets still takes any slot it finds free, ahead of the queue; the slot
  counts hold for both, the order only among newer ones, so merge `main` into a worktree that builds often.
  Callers whose variables set different counts share the queue too: a first call with a lower count waits until one of
  its own slots comes free, and those behind it wait with it even when their higher count has room. Set the counts in
  `config.json`, which every caller reads, and not in some shells only.
- **Nested calls never wait or queue**: the command's environment names the slot it holds (`PERSONA_HEAVY_SLOT_HELD`).
  A call of the same kind inside it runs at once; one of another kind takes a free slot or runs without one, and never
  counts towards the total again. Nothing waits for a slot while it holds one, so slots cannot deadlock.
- **Signals and exit status**: TERM, HUP, INT, QUIT, USR1 and USR2 sent to the helper reach the command, a signal the
  caller ignores stays ignored, and the helper exits with the command's status (dying by the same signal when it did).
- **Off**: `PERSONA_HEAVY_SLOTS=0` makes the helper exec the command, which then runs exactly as without it: the same
  process, stdio, environment and exit status. On Windows, which has no `fcntl`, it says so in one line and runs the
  command without a slot.

CI and the PR and main watchers never wait for a slot. A runner has one job, where a slot would only make that job's
own steps wait for each other, so a hosted lane (`.github/workflows/`, `scripts/ci/`) or a watcher step that runs a
script taking a slot sets `PERSONA_HEAVY_SLOTS=0` for it. One does today: `scripts/ci/affected_drift.py`, which the
Scripts tests job runs through its test, starts `check-fast.sh --dry-run`. `scripts/test/test_heavy_slot.py` fails for
one that does not; it reads the files git tracks among the CI lanes, `scripts/operations/` (the watchers' scripts,
example configs and services) and both watcher skills under `.claude/skills/`. The `xcode-slot` runner that
`scripts/release/release.sh` and `sim.sh`'s Rust core build use when it is installed (`PERSONA_XCODE_RUNNER`,
`docs/operations/release.md`) is a separate lock.

## Development builds

### Shared Xcode compilation cache

For developers moving between worktrees, `scripts/app/xcode_cache.py` reuses compiled Swift and Clang outputs without
sharing DerivedData. `sim.sh`, `ui-test.sh`, `share-from-apps.sh`, `island_peer.sh`, the watch check below, the build
step of `perf-test.sh` and local `mac-link.sh` menu app builds use it. It never changes the project or Xcode preferences.
The CI and archive scripts, Link release signing and `test-without-building` keep their existing commands.

- The helper checks `xcodebuild -version` with the build's `DEVELOPER_DIR`. Only Xcode 27 and later get compilation
  caching and prefix mapping. The mapping covers the worktree's real path and any external `-derivedDataPath` and
  `-clonedSourcePackagesDirPath`. Keep separate build directories: the cache shares compiler results, not writable
  build state. Only these cached commands turn off the index store; `SWIFT_EMIT_LOC_STRINGS=YES` still produces the
  `.stringsdata` that `python3 scripts/i18n/apple_l10n.py sync <DerivedData>` reads.
- Set `PERSONA_XCODE_CAS=0` for one invocation to use the original settings, including indexing. The same fallback
  applies on older Xcodes, on CI, if the version probe fails or if the cache directory cannot be prepared.
- The per-user cache defaults to `~/Library/Caches/persona/xcode-cas.noindex`. Set `PERSONA_XCODE_CAS_PATH` to a
  dedicated directory to move it or isolate an experiment. Allow a few GB per clean build (about 2.4 GB in one
  measurement); toolchain and source changes can grow it further. Check `du -sh ~/Library/Caches/persona/xcode-cas.noindex`
  or your override. When **no builds using it are running**, move just that cache directory to the Trash. The next
  build recreates it. No size scan or cleanup runs on the build path.

To measure reuse, run `python3 scripts/app/xcode_cache.py xcodebuild … build COMPILATION_CACHE_ENABLE_DIAGNOSTIC_REMARKS=YES`
under an `xcode` slot in two worktrees of the same revision with the same SDK, architecture, configuration and cache,
but fresh DerivedData in each. Compare the cache remarks and elapsed times, not incremental builds in one directory.
The wrapper uses `PERSONA_XCODE_RUNNER` (default `~/.local/bin/xcode-slot`) when installed; the performance script
already holds that lock outside its timeout.

### Lean simulator builds

`scripts/app/sim.sh` builds for a development loop, not for shipping (#10713). The lean switch does not reach CI
(`scripts/ci/apple.sh`), release (`scripts/release/release.sh`) or the UI tests (`scripts/app/ui-test.sh`):

- **No watch app or share extension.** It generates the project with `PERSONA_LEAN_DEV_BUILD=YES`, so
  `apple/lean-dev-build.yml` takes the watch app (with its widgets and watchOS packages) and the share extension
  out of the iPhone app's dependencies, which `apple/watch-and-share.yml` adds; `Shared/` is then compiled for the iPhone
  app and its other extensions only. The app needs neither: WatchConnectivity finds no watch app, and Share › Persona is
  not offered. `--with-watch` builds and embeds both, for anything on the watch or in the share sheet
  (`./scripts/app/sim.sh --with-watch -openSession <machine>/<id>`); a later build without it first takes them out of the
  app again, since Xcode leaves in place the watch app it no longer embeds. Nothing else sets the switch, so
  `xcodegen generate` alone builds the whole project, and every other script that generates it (CI, release, the UI,
  share-sheet and performance tests) clears it first, whatever the shell exported; `scripts/test/test_apple_dev_build.py`
  finds them by searching. After `sim.sh`, the project Xcode opens is the lean one until the next `xcodegen generate`,
  and its Rust core has the simulator slice only (the last item).
- **The offline hosted test host has its own graph, not the development switch.** `scripts/ci/apple.sh` first generates
  the unchanged whole `Persona.xcodeproj` for package resolution and the unsigned device build, which still covers the
  embedded Watch app, Watch widgets and Share extension. Before `build-for-testing`, it resolves that whole spec once
  with `xcodegen dump`, and `scripts/ci/apple_offline_project.py` creates a separate `PersonaOfflineUnitTests.xcodeproj`
  in the disposable snapshot. Only this project omits targets the unit-test host cannot reach: Watch/Share, Vision,
  UI tests and the separate About accessibility host. It retains the real `Persona` host, Widgets, Notify, all package
  dependencies, and the exact `TEST_HOST` / `BUNDLE_LOADER`. The ordinary `ios`, `ios18` and regression lanes compile
  every `PersonaTests` source. The explicitly focused `ios-focused` and `ios-ipad-diagnostic` lanes instead pass a
  named source profile: `-only-testing` restricts execution, not Swift target membership, so the generator validates
  and includes their executed suites, the TypeScale/regular-About probes, About shared source and `FakeHub` helper.
  The iPad diagnostic profile also retains its two later HTML batches. The `ios-terminal` profile compiles only
  `TerminalGridTests.swift` in the test target and runs its `TerminalFeedTests` suite. Missing files or moved suite declarations fail
  generation; a reduced project is never produced silently. No profile sets `PERSONA_LEAN_DEV_BUILD`, changes a test
  selector or alters the default, UI-test or About schemes. Device and simulator DerivedData remain separate because
  their SDK, signing, graph and testability settings differ. `scripts/test/test_apple_offline_project.py` checks both
  profiles and generates and inspects the full project when `xcodegen` is installed; the ordinary project still
  embeds all four targets.
- **A lean build says when it skipped what the branch changed.** The watch app compiles `apple/Shared/`, `PersonaWire`
  and `PersonaClientInfo` for watchOS 10. The share extension builds them as an app extension. A lean build alone
  cannot catch an unavailable watch API or an extension-unsafe call. When the branch, against its merge base with
  `origin/main` and with uncommitted and new files counted, changes `apple/Shared/`, `apple/Packages/PersonaWire/`,
  `apple/Packages/PersonaClientInfo/`, `apple/PersonaWatch/`, `apple/PersonaWatchWidgets/` or `apple/PersonaShare/`,
  `sim.sh` prints one line naming the check (`scripts/app/lean-build-note.sh`):
  `./scripts/app/sim.sh --with-watch` when `Shared/`, either shared package or the share extension changed (the extension has
  no scheme of its own), and for the watch alone the cheaper build of its scheme, which works on the lean project too,
  with the config's Xcode and in an `xcode` slot as `sim.sh` builds:
  `(eval "$(python3 scripts/persona_config.py env)" && python3 scripts/heavy_slot.py run --kind xcode -- python3 scripts/app/xcode_cache.py xcodebuild -project apple/Persona.xcodeproj -scheme PersonaWatch -destination 'generic/platform=watchOS Simulator' -derivedDataPath build/DerivedData build)`.
- **The commit stamp is Release only.** "Stamp the commit" (`apple/project.yml`, the iPhone and Vision apps) does nothing
  in Debug. A Debug iPhone build gets "Stamp the debug build info" instead (#12926, `scripts/app/stamp_debug_build_info.sh`):
  the `PersonaBuildInfo` dictionary (commit, branch, dirty, build time, build machine, Xcode, Swift, configuration) that
  Settings › About › Build (`3518b00185-dirty · 11-22 15:00`) and its Debug Info section read through `BuildInfo`. It
  writes only when the code was linked again (`Persona.debug.dylib`), the Info.plist was written again or HEAD moved
  since its marker, and never fails a build (no git: Unknown). `PERSONA_BUILD_MACHINE` names the build machine for
  captures shown in public. A build with nothing changed writes no Info.plist
  and signs nothing again, unless the opt-in Siri calls (`apple/siri-calls.yml`) or Meta glasses
  (`apple/meta-wearables.yml`) include is on: their build phases rewrite the built Info.plist on every build, so the app
  is signed again each time. Every Release build, and so every TestFlight build, is stamped as before; a Debug build that
  must name its commit (the README's captures, `scripts/assets/make_readme_assets.py`) passes the build setting
  `PERSONA_STAMP_COMMIT=YES`.
- **Generated files are written only when they change.** `scripts/persona_config.py xcconfig` leaves `apple/Config.xcconfig`
  and the opt-in entitlements file alone when their content is the same: a new modification time alone makes Xcode take
  every target's settings, or the app's signature, as changed.
- **The Rust core's simulator slice, shared between worktrees.** `native/app-core/scripts/build-apple.sh --simulator`
  builds only the slice the simulator runs; without it (release, CI, `swift test` on the Mac) it builds the device,
  simulator and macOS slices. A built framework is kept in `~/Library/Caches/persona/app-core/<key>/`, keyed by the
  inputs' content and their paths in the checkout (never the checkout's own path), the Mac's architecture, the Apple SDKs
  and the caller's `RUSTFLAGS` and deployment targets: another worktree at the same Rust inputs copies it instead of
  building, and a full entry also serves a simulator request. The newest three keys stay (`PERSONA_APP_CORE_CACHE_KEEP`);
  `PERSONA_APP_CORE_CACHE=<directory>` moves the cache and `PERSONA_APP_CORE_CACHE=0` turns it off. The cache is best
  effort: an entry that cannot be read is built again, and a cache that cannot be written keeps the framework in the
  worktree only, each with one line on stderr. **Before a phone or "My Mac (Designed for iPad)" build in
  Xcode after `sim.sh`, run `native/app-core/scripts/build-apple.sh` with no flag:** a simulator-only framework has no
  device slice, so Xcode stops with "no library for this platform was found", which looks like a broken build. The
  script prints the same reminder whenever it leaves the simulator slice only.
- **The Rust core on Linux, for a Linux Apple toolchain** (one that builds the iOS app without Xcode, #16944). The same
  `native/app-core/scripts/build-apple.sh` (with or without `--simulator`) needs no Xcode there: it builds the device
  and arm64 simulator slices as static libraries whatever the machine's architecture, writes the XCFramework in the
  layout `xcodebuild -create-xcframework` produces, and builds no macOS slice (it says so in one line: macOS
  `swift test` needs a Mac). The cache sits under `${XDG_CACHE_HOME:-~/.cache}/persona/app-core` and works as on a
  Mac; the key takes each SDK's build version from the toolchain's copy of the Xcode SDKs (`APPLE_BUILD_SDK_ROOT`, else
  `sdk_root` in apple-build's `config.json`), or `none` when it cannot be read.

## Fast local checks (`scripts/check-fast.sh`, #2849)

The one local entry for the tests a change affects: run it once before pushing (#42752). It picks checks from the git
changes, uncommitted ones included, and runs independent checks in parallel. Script checks take seconds. Go steps take
minutes when `main` has moved since the last run, because they compile first.

```sh
./scripts/check-fast.sh                  # compare changes from git merge-base HEAD <default branch> to worktree, select by path
./scripts/check-fast.sh --base main      # choose a comparison baseline
./scripts/check-fast.sh --all            # all fast local checks except full iOS/macOS and server Postgres tests
./scripts/check-fast.sh --dry-run        # print the plan (queued checks, SKIP and INFO notes) and run nothing
./scripts/check-fast.sh --dry-run --changed-from <file|->         # plan the listed paths instead of the diff
./scripts/check-fast.sh --dry-run --changed-from <file|-> --each  # plan each listed path on its own
./scripts/check-fast.sh --compare-main   # after a failure, rerun only what failed at the merge base and say whose it is
./scripts/check-fast.sh --compare-tip    # --compare-main, and what the base fails too also at the base ref's tip
./scripts/check-fast.sh --assistant-root-tests  # also run the assistant root package's tests for a component-only change
```

After the plan, an `INFO` line names the CI lanes the change selects that check-fast runs no part of (for example `android`, `core`, `desktop`, or `apple` for a shared fixture), read from `python3 scripts/ci/paths.py --lanes-for`, the selection CI and the PR watcher use; run `bash scripts/ci/<lane>.sh` for one of them before pushing. See "What a change affects" below for how the three selections are kept in step.

Without `--base`, the base is the clone's default branch, read from local refs only (it works offline): `origin/HEAD` if it points at a commit, else `origin/main`, else `origin/master`. With none of them it stops with exit 2 and says how to fix it (`git fetch origin` then `git remote set-head origin --auto`, or `--base <ref>`).

`--all` also runs all `scripts/**/test_*.py` like CI’s Scripts tests job (the same `find`; it skips only tests already covered by dedicated checks: `test_external_service_refs.py`, `test_sdk_bundle.py`, `test_extension_schema.py`, and the four `scripts/app/test_android_*` suites the Android check runs (`test_android_i18n_check.py`, `test_android_token_baseline.py`, `test_android_motion_baseline.py`, `test_android_slot_order.py`), see `script_test_add`; update this skip list when renaming or removing dedicated checks). They run sequentially in one check, each suite from its own directory with its own `CHECK_FAST_TIMEOUT_OTHER`. One failure does not stop the rest; the final summary lists failed and timed-out files. A `test_*.py` that never mentions `unittest`, or mentions it without `TestCase` or `unittest.main` (a helper that only imports `unittest.mock`), is a verification script or helper, not a suite: like CI (`scripts/ci/python-tests.py`), check-fast prints `SKIP <path> (not a unittest suite)` for it instead of running it, in diff mode too (`python -m unittest` runs no tests there and exits 5, "NO TESTS RAN", from Python 3.12); `scripts/test/test_check_fast.py` compares the `--all` selection with CI's.

Path mapping (a new mapping is a rule in check-fast's per-path table, `scripts/ci/check_fast_map.py`; `scripts/test/check-fast.sh` adds only what it finds at run time, such as the Go tests that read a changed fixture, and the frozen-migration and fixed-sleep checks, which also follow a rename):

| Changed path | Checks |
| --- | --- |
| `web/**` | `npm ci` (only if `node_modules` missing or `package.json` / `package-lock.json` changed) + `npm run check:deps` (fails, naming the packages and saying to run `npm ci`, when an installed direct dependency isn't the version `package-lock.json` pins: a lock bump merged from `main` leaves the old packages in place, #4776) + `npm run typecheck` (incremental, state kept in web's `node_modules/.cache/tsc/`: a second run only checks what changed, and a type error fails every run) + the tests `python3 scripts/ci/paths.py --web-plan` picks (#10619, see "Web tests a change reaches" below): `npx vitest related --run` from the changed files and every test that reads files from disk; `npm test`, the whole suite, instead when a change reaches every test: a file in `web/` outside `web/src`, `web/src/lib/store.ts`, `web/src/lib/api.ts`, `web/src/ui/atoms.tsx`, `web/src/i18n/**`, a `web/src` module the Vite configs import, or anything the vitest setup files reach |
| Files outside `web/` that `web/src` and its tests read (`spec/fixtures/<case>/…`, `schema/extension/…`, `scripts/mock/…`; `python3 scripts/ci/paths.py --web-inputs` lists them) | In addition to other checks in this table, the `web/**` checks, with the related tests (the whole suite for a file the vitest setup files read). The list is derived, never written down: the same scan gives CI's web lane its inputs outside `web/` |
| `integrations/<pkg>/**` | Package `node --test test/*.test.{js,mjs}` (skip packages without tests) |
| `site/**` | `node --test site/worker.test.mjs` |
| `sdk/ts/**` | `bun test` (skip with reason if bun absent) |
| `sdk/ts/src/**` | In addition to the `sdk/ts/**` check, `go test ./internal/extension/denohost/...`: the trusted Deno adapter `server/internal/extension/denohost/adapter.mjs` bundles these sources, and `TestTrustedAdapterMatchesOfficialSDK` fails while the committed one is stale (#4221; regenerate it with `scripts/gen/deno_adapter.sh` and the Bun version `.github/workflows/server-test.yml` pins). Skipped with a reason when bun is absent; `pre-push` is not (see "Trusted Deno adapter" below). CI's server lane runs on these paths too (`scripts/ci/paths.py`) |
| `sdk/go/**` | `go test ./...` in sdk/go module |
| `server/internal/foo/**`, `server/cmd/bar/**`, `server/scripts/tool/**` | Affected packages, e.g. `go test ./internal/foo/...`, through `scripts/test/go_test_partitioned.py` (#12765): `./internal/assistant/...` runs `internal/assistant` in its partitions beside its subpackages, inside the same 300 s, since its serial run alone takes longer; `internal/node/...` and every other group run exactly as given (`internal/node`'s `TestMain` splits itself). Unmappable server changes fall back to `go build ./...` |
| `server/internal/assistant/<component>/**`, and no other `server/` or `sdk/go/` path (no path in the root package `server/internal/assistant` itself) | The assistant component rule (#22548), in place of `./internal/assistant/...`: `go test` on the subtree of each changed component package and of each package under `internal/assistant` whose tests link one: it imports one directly or through other packages of the server module, inside `internal/assistant` or not (`kblark`'s tests reach `assistant/kernel` through `internal/modules/all`), never through the root package, which imports them all. The importers are found at run time with one `git grep` of the module's import path over `server/`, `//` comment lines, `testdata/`, `.*` and `_*` left out; a package only a `_test.go` imports it from runs, but its own importers are not followed. A component directory the diff deleted or moved away is not tested (its importers are). Then `go build ./internal/assistant` (about 12 s and 4 GiB against about 50 s and 17 GiB to compile the root package's test binary; a build failure fails check-fast). The root package's tests, the named guard and contract tests the repo-wide guard job runs there included, are left to `scripts/ci/affected.sh` (local/dedicated-runner affected verification, whose Go packages are every importer of a changed package, the root package among them; "Affected checks" above), the hosted cross-cutting guard delta lane in `PR Fast Guards` (for the shard-tagged prompt size, budget and golden guards), and CI on `main`; packages outside `internal/assistant` that import the component are not run here, as before. The whole subtree runs as before when any changed path counts for the root package (a file directly in `server/internal/assistant/`, its `testdata/`, or a directory without Go files there, such as one the root package embeds), when the diff also changes a `server/` or `sdk/go/` path outside `internal/assistant` (the root package's guard and contract tests check such a change; its own rows apply too), when a root package test reads a changed input (the `spec/fixtures/**` row below), when `server/go.mod` names no module, or with `CHECK_FAST_ASSISTANT_ROOT_TESTS=1` or `--assistant-root-tests`. An `INFO  assistant:` line names the rule that applied. Changed inputs outside `server/` and `sdk/go/` keep their own rows |
| `server/internal/node/<component>/**`, and no other `server/` or `sdk/go/` path (no path in the root package `server/internal/node` itself) | The node component rule (#33387), using the assistant rule's package and importer graph: in place of `./internal/node/...`, `go test` each changed component's subtree and each package under `internal/node` whose tests link it, following non-test importers through packages outside the root but not testing those outside packages, then `go build ./internal/node`. The repo-wide guards and `go vet` still run. A root-package path (including `testdata/` and a directory without Go files), another `server/` or `sdk/go/` path, or a root test reading a changed input keeps the whole subtree; the root package's tests are otherwise left to affected verification and CI. An `INFO  node:` line names the decision |
| `server/**`, `sdk/go/**` | In addition to other checks in this table, the server's repo-wide guards (`job_go_guards` in `scripts/test/check-fast.sh`): `go test` on `internal/lazyre`, `internal/archguard`, `internal/tzguard`, `internal/i18n`, `internal/prompts` and `internal/hub/storeguard` (left out when this plan already tests it with the hub group, where it runs the same tests), and named tests of `internal/hub`, `internal/assistant` (left out under the assistant component rule above), `internal/update`, `cmd/persona-hub`, `cmd/persona-manager` and `cmd/persona-node`: the hub's and the assistant's architecture guards, `TestOneBuild`, each program's link guard, and the cross-package contract tests (the prompt and MCP tool goldens `TestGolden.*`, `TestNoWholeListMCPToolGoldens`, `TestWireSamples`, `TestRouteScopes`, `TestEveryExtensionRouteIsBounded`, the prompt and instruction size budgets, and the model purpose and repository guidance contracts; the start path contract is an `internal/archguard` test since #28601, so it runs with that package). They read other packages' source, `go list` output, the migrations or `sdk/go`, or pin what other packages render, so they fail on code outside their own package (#1936); a change otherwise tests only its own group's subtree, and the Go breakages that reached `main` past a correct check-fast run were, besides gofmt and Windows vet (the next two rows), failures of tests like these outside the touched group (#12842, #10615). All run with `-count=1`. The list is curated: not every `*guard*_test.go` is repo-wide. `scripts/test/test_check_fast_guards.py` fails when an entry of `GO_GUARD_TESTS` names no `func Test…` of the listed packages, since `go test -run` silently matches nothing after a rename. `--all` runs them within `go test ./...` |
| `server/**`, `sdk/go/**` (vet) | Also `go vet` in a job of its own (`job_go_vet`, #12894): `go vet -ldflags= ./...` over the whole server module, then `GOOS=windows GOARCH=amd64 go vet -ldflags=` on each changed package group (`./internal/foo/...`), or on `./...` for a change outside every group (`server/go.mod`, `sdk/go/**`, which the server module imports). CI's server lane vets the module for both (`scripts/ci/server.sh`: "Server vet", "Windows node build and vet"), and Windows vet failures were among the breakages check-fast missed (#10615). The Windows step runs also when the first one failed, and its rerun line keeps its environment (`env GOOS=windows GOARCH=amd64 go vet …`). A group with no package that builds for Windows (every file of `server/scripts/fleetsoak` is `//go:build unix`, `server/cmd/password-wasm` is `js && wasm`), or whose directory is gone, is left out of the Windows step: given only such groups `go vet` says `no packages to vet` and exits 1, where CI's `./...` passes over them. It is left out only when `GOOS=windows go list` says its pattern matched no packages; any other answer, an error included, keeps it in. The PASS line names it (`PASS     server go vet (52s; windows vet left out ./scripts/fleetsoak/...: no package there builds for windows)`), and with no group left the Windows step does not run. Being a separate job, a vet that runs past its timeout on a cold build cache is a `TIMEOUT` of this job alone: in the guard job it would have made that job a `TIMEOUT` and hidden a contract test's `FAIL`. `--all` vets the whole module on both platforms |
| `server/**/*.go`, `sdk/go/**/*.go` | `python3 scripts/ci/gofmt.py` on the changed `.go` files that still exist (`job_go_fmt`, #12894): the trees CI's Go formatting step covers, `testdata/` included; other `.go` files (`web/e2e/`, `sdk/templates/go/`) are not checked, as in CI. It takes no go slot, since gofmt compiles nothing, so it reports in seconds while the go slots are busy; without `gofmt` on `PATH` it is a `SKIP` line. `--all` checks both trees whole, as CI does |
| `server/internal/db/migrations/**`, `scripts/ci/migration_freeze.py` | `python3 scripts/ci/migration_freeze.py`: a migration already on the base cannot be edited, deleted or renamed (comment-only and whitespace-only edits pass; a new file may be added, named `YYYYMMDDHHMMSS_<name>.sql` by the UTC second it is written, from 2026-11-18 to a day ahead; a numbered file outside the frozen ones up to `0561` fails). A rename out of the directory counts. `--all` runs it when the script is present |
| `server/**/*_test.go`, `sdk/go/**/*_test.go`, `scripts/ci/sleep_ratchet.py`, `scripts/ci/sleep_baseline.json` | `python3 scripts/ci/sleep_ratchet.py`: the number of `time.Sleep` calls in each Go test file may stay or fall, never rise (comments, string literals and a `// sleep-ok: <reason>` line do not count; a new file starts at zero). `--update` only lowers the baseline. A rename out of those trees counts; a file git sees as moved within them keeps its entry under its new path, so moving a package is no raise (#13431). `--all` runs it when the script is present |
| `spec/fixtures/**`, `schema/<dir>/**` (each schema family: `extension`, `wire`, `configuration`), `integrations/**`, `docs/<file>`, `scripts/test/server_test_env.py` | In addition to other checks in this table, `go test ./internal/<package>/...` for server packages reading these files (repository inputs covered by `server-test.yml` filters). At runtime, `git grep` finds packages referencing the path in `server/**/*_test.go` (strings or `filepath.Join` components; `//` comment lines excluded), so new readers need no script changes; other `spec/` files remain unmapped |
| `apple/**`, `android/**` | In addition to other checks in this table, `go test` on the server packages whose tests name the changed file whole, in quotes (`internal/proto` reads `"apple/Shared/Models.swift"` for its Swift contract checks; a longer string such as a wire sample's `"apple/Shared/Models.swift: Fold"` does not count). One search lists every client path the server tests name, and the changed paths are matched against it, so a change of thousands of client files costs the same (#11250). CI's server lane covers these client sources too (`SERVER_CLIENT_INPUTS` in `scripts/ci/paths.py`) |
| `spec/**`, `schema/**` read by a runtime package | In addition to other checks in this table, the tests of each `integrations/<pkg>` and of `sdk/ts` whose files name the changed path or a directory it is in, outside a comment line (`integrations/runtime-sdk` reads `spec/fixtures/input-clip/cases.json`, `sdk/ts` reads `schema/extension/examples/`). Found at run time with `git grep`; CI's runtimes lane runs for all of `spec/` and `schema/` |
| `android/**`, `scripts/app/*android*` (including the `test_android_*` self-tests) | `scripts/app/android_i18n_check.py`, the token, motion, slot order, Compose budget and nested exception name checks, and Android checker unittests (i18n, token and motion baselines; no Gradle build) |
| `.github/**` | `scripts/test/pr_needs_issue_test.mjs` |
| `.github/workflows/*.yml`, `scripts/ci/*.sh`, `scripts/ci/*.py`, `scripts/operations/*.py`, `scripts/operations/*watch*.json`, `scripts/operations/*watch*.service`, `.claude/skills/pr-review-merge-loop/**`, `.claude/skills/main-verify-fix-loop/**` (not `test_*` files) | Also `scripts/test/test_heavy_slot.py`: a CI lane or a watcher step that names a script taking a heavy slot must set `PERSONA_HEAVY_SLOTS=0` ("Heavy build slots" above). A new lane script once broke it with nothing local running it (#11026) |
| `schema/**` | `scripts/test/test_extension_schema.py`, `scripts/test/test_sdk_bundle.py`, plus `go test ./...` in sdk/go (the same three checks as CI's Extension schema job) |
| `schema/wire/**`, `spec/fixtures/**`, `scripts/gen/extension_schema.py`, `scripts/gen/wiregen/**`, `scripts/test/test_extension_schema.py` | Also `scripts/test/test_wire_schema.py`: every sample the shared fixtures keep for a wire schema holds to it at any depth, and the generated wire types are current (it imports the extension test's validator). CI's guards step always runs it |
| `spec/fixtures/todo-detail/**`, `spec/fixtures/todo-layout/**`, `spec/fixtures/todo-view/README.md`, `spec/fixtures/agent-names/**`, `schema/wire/todo-view.schema.json`, `server/internal/assistant/todos.go`, `server/internal/assistant/todo_ask.go`, `scripts/test/test_wire_schema.py`, `scripts/test/test_extension_schema.py` | Also `scripts/test/test_todo_fixtures.py`: the to-do page and window fixtures hold to their READMEs' rules, the view schema, the todo-view line keys, the agent names and the fields the hub writes on a listed to-do (it imports the wire and extension schema tests) |
| `scripts/test/test_external_service_refs.py`, `scripts/{gen,test}/sdk_bundle*` | The scripts' own tests |
| `scripts/**` | Select second-scale privacy / PR / schema / refs / bundle / i18n checks by path; when uncertain run PR and schema. Also run changed `scripts/<subdirectory>/test_*.py`, and `test_<name>.py` for changed `<name>.py` / `<name>.sh` scripts (`-`→`_`; `.sh` also checks `test_<name>_sh.py`), from the test directory like CI (#3968). `scripts/hooks/**` also runs `scripts/test/test_privacy_check.py` and `scripts/test/test_check_deno_adapter_sh.py` (they run the hooks in their temp repositories; the latter also for `scripts/gen/deno_adapter.sh`); `scripts/privacy_check.py` also runs `scripts/release/test_check_bundle_privacy.py` (it imports `privacy_check`) and `scripts/test/test_merge_pr_sh.py`; `scripts/ci/web_privacy_check.py` also runs `scripts/test/test_privacy_check.py`; `scripts/operations/pr_watch_merge.py`, `scripts/ci/changed_ratchets.py`, `scripts/ci/sleep_ratchet.py`, `scripts/ci/web_font_ratchet.py` and `scripts/ci/ratchet_base.py` also run `scripts/test/test_merge_pr_sh.py` (it copies the scripts into its temp repositories, where `merge-pr.sh` runs them, and checks the watcher's merge lock), and the two ratchets and `ratchet_base.py` also `scripts/ci/test_changed_ratchets.py` (it imports the ratchets, which import `ratchet_base.py`); `ratchet_base.py` also runs the sleep, web font, prompt-language and prompt-English ratchets' own suites, which load it through their ratchets or copy it, `scripts/ci/prompt_language_ratchet.py` runs `scripts/test/test_prompt_language_ratchet.py`, which loads it by path, and `scripts/ci/prompt_english_ratchet.py` runs `scripts/test/test_prompt_english_ratchet.py`, which copies it; `scripts/test/go_trimpath.sh` also runs `scripts/ci/test_ci.py` and `scripts/test/test_check_fast_inputs.py` (they run `scripts/ci/server.sh` and `scripts/test/check-fast.sh`, whose `GOFLAGS` it composes); `scripts/heavy_slot.py` also runs `scripts/test/test_check_fast_inputs.py` and `scripts/test/test_android_sh.py` (they run `check-fast.sh` and `android.sh` with it); `check-fast.sh` and `scripts/test/test_check_fast.py` also run `scripts/test/test_check_fast_guards.py`, `scripts/test/test_check_fast_inputs.py`, `scripts/test/test_check_fast_base.py`, `scripts/test/test_check_fast_reports.py` and `scripts/test/test_check_fast_callers.py` (check-fast's tests are six files, split so each stays well under the per-suite limit; the other five import `test_check_fast.py`'s fixtures), and `scripts/ci/check_fast_compare.py`, `scripts/test/go_test_partitioned.py` and `scripts/test/go_partitions.py` all three (they copy them into their temp repositories, where every Go group runs through the partitioned runner); `scripts/release/debug_switches.txt`, `scripts/release/debug_switches.py` and `scripts/release/release.sh` also run `scripts/release/test_debug_switches.py`, `scripts/release/test_release_debug_guard.py` and `scripts/test/test_apple_release_switch_names.py`; `scripts/ci/paths.py` also runs `scripts/ci/test_ci.py`, `scripts/test/test_check_fast_inputs.py` and `scripts/ci/test_affected_drift.py`, `scripts/test/check-fast.sh`, `scripts/ci/affected_drift.py` and `scripts/operations/pr_watch_verify.py` also `scripts/ci/test_affected_drift.py`, and each `scripts/operations/pr_watch_*.py` also `scripts/operations/test_pr_watch.py`. A changed `scripts/**/<name>.py` also runs every `scripts/**/test_*.py` that imports it (`import <name>` or `from <name> import` at the start of a line) from its own directory or from a directory it names, found at run time with `git grep`; a suite a dedicated check runs (refs, bundle, extension schema, four Android checker suites) schedules that check instead |
| `spec/tokens/**`, `apple/Shared/Design/**`, `android/core/designsystem/src/main/kotlin/persona/core/designsystem/Tokens.kt` | `scripts/assets/test_gen_tokens.py`: the token sources against the iOS values and the committed Android `Tokens.kt` |
| `spec/icons/**`, `apple/Shared/Design/Icons.swift`, `android/core/designsystem/src/main/kotlin/persona/core/designsystem/icons/**` | `scripts/assets/test_gen_icon_meanings.py`: the icon meanings against `Theme.Icon`, the Phosphor glyphs and `PersonaIcons.kt` |
| `docs/**`, any `*.md` | `scripts/test/test_doc_paths.py`, `scripts/test/test_doc_go_paths.py` (quoted paths and the `docs/README.md` documentation index; test_doc_paths.py also fails a table that a blank line splits), `scripts/test/test_doc_sections.py` (section names quoted after a doc path match a heading, a **bold** label, an `<a id>` or a list item's opening phrase of that doc; `scripts/test/doc_sections_known.txt` lists the ones left for now and only shrinks), `scripts/test/test_doc_wire.py` (protocol.md and extensions.md list every WebSocket type, feature flag, extension point and manifest field the code has) |
| `server/internal/{proto,hub,extension}/**`, `schema/extension/manifest.schema.json` | Also `scripts/test/test_doc_wire.py`: these hold the code side of the lists it compares with the docs |
| `AGENTS.md`, `CLAUDE.md` | Also `scripts/test/test_agents_md.py`: git records `AGENTS.md` as a symlink (mode 120000) whose target is exactly `CLAUDE.md`, and `CLAUDE.md` as a regular file; it reads the index, so a checkout without symlinks passes too |
| `server/**`, `web/src/**`, `web/e2e/**`, `scripts/**`, `sdk/**`, `apple/**`, `android/**`, `integrations/**`, `spec/**`, `schema/**` | Also `scripts/test/test_doc_sections.py`: most of the section names it checks are in code comments there |
| `apple/**` | `scripts/test/test_apple_l10n.py` (complete String Catalogs and Swift Chinese literals included in catalogs) and `scripts/test/test_apple_no_callkit.py` (no CallKit import or link setting; also run for `scripts/persona_config.py`); iOS / macOS builds and tests need a Mac and are reported as skipped |
| `apple/project.yml` and the includes its tests turn on (`apple/app-entitlements.yml`, `apple/watch-and-share.yml`, `apple/lean-dev-build.yml`, `apple/siri-calls.yml`), `scripts/app/sim.sh`, `scripts/app/ui-test.sh`, `scripts/app/perf-test.sh`, `scripts/app/share-from-apps.sh`, `scripts/app/lean-build-note.sh`, `scripts/app/island_peer.sh`, `scripts/diag/stream-scroll/run-ios.sh`, `scripts/release/release.sh`, `scripts/ci/apple.sh`, `native/iphone-bridge/build.sh` | Also `scripts/test/test_apple_dev_build.py`: the switch that leaves the watch app and the share extension out of a development build, that only `sim.sh` sets it and every other script that generates a project clears it, which slices of the Rust core each build takes, the line a lean build prints, and the Release-only commit stamp ("Development builds"; the project checks need xcodegen). Its searches of the whole tree also catch a new caller, which no row maps |
| `native/app-core/scripts/build-apple.sh` | `scripts/test/test_app_core_apple_build.py`: the simulator-only build and the XCFramework cache shared between worktrees, with fake cargo and Xcode tools, and the Linux path with no Xcode tool on PATH ("Development builds") |
| `deploy/docker/**`, `docs/operations/docker.md`, root `Dockerfile` | `scripts/test/test_docker_entrypoint.py` (also checks root `Dockerfile`’s `EXPOSE`) |
| Other paths | No code checks; list unmapped paths individually |

A search the plan depends on (the `git grep` runs above) that fails, rather than finding nothing, stops check-fast with exit 2 before anything runs: the checks it would have found would otherwise be left out without a word (#11250). So does a diff without `python3` or the table, or a table that fails or names a check the script does not know (#11535).

Any changes always run `scripts/privacy_check.py`: local-only, no network, but it reads every tracked file. Every check has a timeout (npm ci 600 s, vitest 300 s, one go test group or go vet step 1200 s, the privacy scan 600 s, others 120 s; override with `CHECK_FAST_TIMEOUT_NPM_CI` / `CHECK_FAST_TIMEOUT_WEB_TEST` / `CHECK_FAST_TIMEOUT_GO_TEST` / `CHECK_FAST_TIMEOUT_PRIVACY` / `CHECK_FAST_TIMEOUT_OTHER`). Without `PERSONA_TEST_DATABASE_URL` the Go tests that need Postgres skip, and an `INFO` line says so. The go and vitest steps first wait for a heavy build slot, outside their timeout ("Heavy build slots" above); gofmt takes none. Success/failure/timeout each prints a result and duration; the final summary lists passed/skipped (with reasons)/failed/timed-out checks and log directory. Exit: 0 if all pass or none needed; 1 for failure; 124 for timeout without failures (timeouts aren't passes; run full checks to confirm). Ctrl-C, SIGTERM and SIGHUP, sent to the script or to its whole process group (a closed terminal or tmux pane), stop every running check (and its child processes) before exiting with 130, 143 or 129, and keep the log directory. Missing toolchains skip relevant checks with reasons by default; under `--all`, missing core tools (node ≥ 22, go, python3) fail; bun is always optional. Requires GNU `timeout` (coreutils on macOS).

**Rerun lines and `--compare-main`** (#12733). Each failed or timed-out check in the summary ends with a `rerun:` line per failure, the command that reruns just that: the failing Go tests of each package (`(cd server && go test -count=1 -run '^(TestA|TestB)$' ./internal/assistant)`), the failing unittest ids (`(cd scripts/test && python3 -B -m unittest -q test_x.T.test_y)`), or the step's own command for anything else, such as the privacy scan or a ratchet. A timed-out check reruns whole.

With `--compare-main`, a run that failed then reruns only those failures at the merge base, in a detached worktree under its log directory (`<log dir>/compare/base`, removed afterwards by that path, also when the run is interrupted), and prints one line per failing test, suite or command:

- `ALREADY`: also fails at the merge base. Main has it, so it is not this change's (on any change under `internal/assistant` while #12596 was red, for example). Like the watcher's, the comparison is by name: the same test fails there, not necessarily the same way.
- `NEW`: passes at the merge base and fails again when rerun here on its own, so likely caused by this change.
- `FLAKY`: passes at the merge base and when rerun here on its own: it failed only in the full run (under load, a timing test, or after another test), so the change is not shown to cause it. A failure that passes at the base is always rerun here once before it is called `NEW`.
- `EDITED`: not attributable, because the change edits that test's files: a `_test.go` or `testdata/` file of its package, the suite or a test module it imports, or a file the command names. The base runs the old test, which says nothing about the new one.
- `UNKNOWN`: not compared, and why: no named test failed (a build failure), a web step needs its own `npm ci` at the base, the rerun timed out, the base has no such test, or the base has none of the packages a go command checks (packages the change adds).

`--compare-tip` also reruns the `ALREADY` ones at the base ref's tip: `TIP-PASS` means main fixed it after the merge base (merge it), `TIP-FAIL` that it still fails, `TIP-?` that the tip gave no answer (a timeout, no such test there). The rules are the PR watcher's (only named tests are compared; no attribution when the change edits the test), kept in `scripts/ci/check_fast_compare.py`, which does not import the watcher. A guard command is compared by its exit code, and its line names the output lines the base's run does not have, since a change can add to a failure main already has. A go command's package patterns whose directory the base does not have (`./internal/<new>/...`) are left out of its rerun there, since go fails on such a pattern before it checks anything: the Windows vet of a new package and an existing group compares the existing group alone. Go tests rerun with `-count=1` in a go slot, each rerun under its check's timeout. Nothing is decided from hosted CI, whose main runs are hours old. The exit code stays the run's: a failure main already has is still a failure, and the verdict is what to say about it in the PR. `--all --compare-main` finds the merge base and the changed files as diff mode does.

Independent packages, suites and guard commands such as `go vet` can rerun together (#50408). Each comparison uses at
most one worker per four available CPUs, with a minimum of one. A smaller positive Go or total slot count limits it
further. Each Go command still takes its own slot. Inside a held slot the comparison runs serially.
`PERSONA_HEAVY_SLOTS=0` leaves the CPU bound in place. Results and numbered logs follow the original order within
each group of cached answers or reruns. When parallel checks in the working tree leave a possible `NEW`, including
an inconclusive rerun, the helper waits for all of them to finish and retries just those subjects one command at a time.

**Answers at a commit are shared between worktrees** (#42752, `scripts/ci/base_results.py`). A commit never changes, so the
worktrees of one machine run the same named Go tests at the same commit once. To ask about tests you ran by hand, without
a check-fast run:

```sh
python3 scripts/ci/check_fast_compare.py tests ./internal/hub TestName [TestOther...]   # same verdicts as --compare-main
```

- **Where**: one file per answer in `base-results`, beside the heavy-build slots' directory (`~/.cache/persona/base-results`
  on Linux). It holds the result lines, not the test's output. The newest 500 stay, and the directory can be deleted at any time.
- **What must match**: the full commit, the whole command (`-race`, `-tags` and `-timeout` included), the Go version and
  build settings, and the environment variables tests read from their caller, among them the database address,
  `CI_BASE_SHA`, any name with `UPDATE` in it (such a switch writes the golden file and passes) and the ones that turn
  on live tests. Any difference is a new run. A test that reads a new switch without `PERSONA_` or `UPDATE` in its name
  adds it to `NAMES` or `PREFIXES` there. The comparison sorts the names in its `-run` argument so the same set of
  tests shares one answer even when parallel tests finish in a different order.
- **What is kept**: a pass, or a failure that repeats at once in a second run. A timeout, an interruption, a build
  failure, a panic or a skip is never kept.
- **Flaky tests**: a failure that does not repeat is not kept, and every answer expires after 24 hours. A pass at the base
  still needs the failure to repeat in your worktree before it is called `NEW`. `CHECK_FAST_BASE_RESULTS=0` asks again
  without reading or keeping answers.
- **At the same time**: the first caller runs the command and the others wait for its answer. If it dies, the next one runs it.
- Only named Go tests are shared. Python suites and guards rerun, because they also read local configuration and refs.

**Web tests a change reaches** (#10619). In diff mode the web check runs `npx vitest related --run` from the changed files, so a change to one view runs the tests whose imports reach it (about 56 for `web/src/views/shell/chat/ChatView.tsx`) instead of all ~1,360 test files. `python3 scripts/ci/paths.py --web-plan` makes the plan from one scan of `web/src` and every web test, done at run time, nothing listed by hand:

- Every related run also includes each test that reads files from disk (`fs`, `node:fs`, `fs/promises`, `node:fs/promises`, `readFileSync`, `import.meta.glob`, a `?raw` or other query import; about 85): vitest related follows only imports whose id is a file on disk, so it never sees what they read. So does each test that builds or serves through a Vite config (it imports `vite` or `vitest/node`): `web/scripts/public-share-build.test.mjs` builds the public viewer, whose config reads `web/src/styles.css` with `readFileSync`. A `web/src` module that reads through `fs` brings the tests that import it, and a module that reads through Vite joins when a file it names changes (`web/src/lib/html-runtime/host.ts` for its `frame.js`).
- The whole suite (`npm test`) runs instead for a change to `web/src/lib/store.ts`, `web/src/lib/api.ts`, `web/src/ui/atoms.tsx` or `web/src/i18n/` (most tests import them: about 825, 1,040, 930 and 1,190), to a `web/src` module the Vite configs import, to anything the vitest setup files reach, or to anything in `web/` outside `web/src` (the Vite and TypeScript configs, `package.json`, `package-lock.json`, `scripts/`, `e2e/`), and always with `--all`. The setup files are the `setupFiles` and `globalSetup` the Vite configs name; what they reach is each of them, what it reads, and each module it imports, followed to the end (`web/src/i18n/test-setup.ts` loads `web/src/admin/catalog.ts`). Every test runs them first, but vitest related follows only a test's own imports. When the scan fails, a `web/` change runs the whole suite.
- Files outside `web/`: every path a scanned file names relative to itself that leads out of `web/` (`"../../../spec/fixtures/forward/cases.json"`, `` new URL(`../../../schema/extension/examples/View.v8-${name}.json`, import.meta.url) ``, `join(__dirname, "..", "..", "..", "spec", …)`) is an input. A file counts as itself; a directory, a glob or a path with a `${…}` part as everything under its literal part; a JSON Schema also brings the files its `$ref`s name. A path built from the working directory or from a variable root is not seen. `python3 scripts/ci/paths.py --web-inputs` prints the list; CI's web lane takes the same one, so the two agree by construction. `scripts/test/test_check_fast_inputs.py` holds the scan to a sample tree in each form and to the real reads.

Not covered:

- iOS / macOS / watchOS builds, simulator screenshots and UI tests still run on Mac with `scripts/app/sim.sh`, `scripts/app/ui-test.sh`; PersonaKit uses `swift test`.
- Full server tests against real Postgres still use `scripts/test/test-server.sh` (`internal/db`, etc. skip without `PERSONA_TEST_DATABASE_URL`; full `internal/node`, `internal/hub`, etc. assume a hub-machine environment. Fast-check timeouts aren't failures; test-server.sh is authoritative).
- Android Gradle builds/screenshots use `scripts/app/android.sh`.

**PersonaKit** (`apple/Packages/PersonaKit`, #2095): non-UI App logic moves into this package. Tests run with `swift test` on Mac: about 10 seconds cold,
2 seconds after one file change (the same tests through `PersonaTests` took about 140 seconds cold, 45 after one file change, building the whole App and starting a simulator). Run `swift test` before merging package changes;
it isn't in `PersonaTests`; the Apple CI script runs its SwiftPM tests separately. iOS / Mac / visionOS Apps depend on it, watch/widgets do not.

- Currently included: `Notebook`, `HTMLResources`, `ChatFollow`, `PathRefs` (with `PathRef`, `PathLinkURL`, `PathMarkdown`); batch 2 `DocumentText` (with `TextCompare`), `TableParsing` (`ZipArchive`, `XLSXReader`, `DelimitedParser`, `TableSheet`), `MathMarkdown`, `Links`; pure functions extracted from views: `ConversationTitle`, `DirectoryPath`, `StreamChunks`, `StreamRepair`, `MarkdownHTML`, `APIErrorInfo`, `ZoomMath`, `LarkChangeGate` (views now just call them); batch 3 `AgentSyncPacing` (`AgentSync` fetch timing; `AgentSync.heldUntil` / `workingGap` delegate to it), `ConnectorPrompt` (with `cannotDrawNote`); `VoiceRoute` (the voice call's audio route, #3015); `LineDiff` (the chat's Edit / Write diff, #2915).
  Don't move `OpRetry`, `BrowserCookies`, `MachineMetrics` yet: `Shared/APIClient.swift` uses them, so moving would make the watch depend on this package (watchOS 10); assess separately. `Links` and `ConversationTitle` were in `apple/Shared`, but unused by watch/widgets, so moving them didn't add a watch dependency.
- Moved types and App-used members must be `public` (structs need `public init`); App files using them add `import PersonaKit`. Package tests still use `@testable import PersonaKit`.
- Assertions needing App types (views, `FilePaths`) stay in `PersonaTests`, also adding `import PersonaKit`.
- Package code must build with Foundation only: no SwiftUI / UIKit imports, App `Theme` or `AppModel`. Design-system source checks (`TokenRatchetTests`, etc.) don't scan it.
- The package declares macOS 15, so its test bundle also loads on a macOS 15 host without a target override. To check that deployment target from a newer Apple-silicon Mac, use a separate build folder: `swift test --scratch-path /tmp/personakit-macos15 -Xswiftc -target -Xswiftc arm64-apple-macosx15.0` (use `x86_64-apple-macosx15.0` on Intel). `scripts/test/test_apple_ci.py` guards the macOS floors of all tracked local Swift packages.

**PersonaSettings** (`apple/Packages/PersonaSettings`, #49264, #50042): the iOS and visionOS hosts pass the page's time zone
and day into the Foundation-only field conversions. Chart geometry uses the `PersonaExtensionWire` product from `PersonaWire`.
Run `swift test --package-path apple/Packages/PersonaSettings -Xswiftc -warnings-as-errors` on macOS or Linux for field values,
chart scales, stacks, gaps and category coordinates. The lean build includes this package; Watch, widgets and share extensions
do not use it. `ExtensionFormV18Tests` and `DataChartSelectionTests` exercise bindings and selection in the iOS host.

**PersonaChat** (`apple/Packages/PersonaChat`, #49348): the iOS and visionOS composer hosts pass values to the banner
coordinator. The package has no dependencies. Run `swift test --package-path apple/Packages/PersonaChat -Xswiftc
-warnings-as-errors` on Linux or Mac for the priority and critical prompt tests. They no longer run in `PersonaTests`.
The lean build still compiles the package; Watch, widgets and share extensions do not link it.

**PersonaWire** (`apple/Packages/PersonaWire`, #7895): the Foundation-only wire layer every app target links, the watch,
widgets and extensions included. Its tests run with `xcrun swift test --package-path apple/Packages/PersonaWire -Xswiftc
-warnings-as-errors`, as the `packages` lane of `scripts/ci/apple.sh` runs them (#12734). The flag on the command line also
applies to a package's dependencies, so PersonaWire must build without warnings for any package that depends on it to pass
the same flag; a file inside the package never imports `PersonaWire` itself.

**PersonaAppCore** (`apple/Packages/PersonaAppCore`, #49263): the iOS and Vision apps share refresh scheduling. The lean
build includes it; the watch and extensions do not. Run `swift test --package-path apple/Packages/PersonaAppCore -Xswiftc
-warnings-as-errors` for the pure tests. Run `SessionRefreshTests` and `SessionHintsInSightTests` in `PersonaTests` for
list integration and `TodoCacheTests` for publication after writes and hub changes.

**PersonaCore** (`apple/Packages/PersonaCore`, #6871): the iOS-only binding of the shared Rust continuity core. Run
`native/app-core/scripts/build-apple.sh` before XcodeGen / package resolution, then `xcrun swift test --package-path
apple/Packages/PersonaCore -Xswiftc -warnings-as-errors` (after `sim.sh`, whose `--simulator` build has no macOS slice,
the builder without it adds the other slices; "Development builds"). The XCFramework and Cargo output stay ignored; generated Swift
codecs are committed and `cargo run -p persona-core-typegen -- --check` checks both Swift and Kotlin. The package uses
Swift 6 strict concurrency. The real-C replay and native `ChatStore` comparison are in
`PersonaTests/PersonaCoreContinuityTests.swift`; the package and fixtures alone are not a physical-device performance,
launch, memory or download-size result. Watch, widgets, Vision, Persona Link and the frozen Mac app do not link it.

Transcript parsing uses real-sample golden tests (`server/internal/transcript/testdata/`, `fixtures_test.go`): each sample's parse result,
"incremental read while writing = one full read", and "backward paging has no gaps/duplicates". After parsing changes run `go test ./internal/transcript -run Fixture -update` and review the golden diff.
Before adding samples, redact with `scripts/diag/redact_transcript.py`, then manually review (`testdata/README.md`). Use
`scripts/diag/transcript_stats.py` to see observed record kinds and a local sample path for each. To compare two scans,
save the baseline before changing the runtime, then scan again after the change with the same roots:

```sh
python3 scripts/diag/transcript_stats.py --json > before-upgrade.json
python3 scripts/diag/transcript_stats.py --compare before-upgrade.json
```

The versioned JSON snapshot contains file and line totals and counts by record kind and runtime version. It omits
sample paths and message bodies. The comparison marks kinds and versions as added (`+`), missing (`-`) or changed
(`~`). An added kind is newly observed in the selected transcripts. Check its local sample before deciding whether
the parser needs a new fixture or handling. By default the Codex scan reads `$CODEX_HOME/sessions`, falling back
to `~/.codex/sessions` when `CODEX_HOME` is unset or empty. Pass transcript directories to either command to
override discovery.

To compare scans saved on different machines or review them later, create both snapshots with `--json`. Compare the
saved counts without copying the transcripts or passing transcript directories:

```sh
python3 scripts/diag/transcript_stats.py --compare before-upgrade.json --against after-upgrade.json
```

The offline command validates both snapshots, leaves them unchanged and reads no transcript directories.
When scanning, each directory passed explicitly must exist. An existing empty directory is valid, and default runtime
directories can be absent when a runtime is not installed.

API smoke tests: `curl -H "Authorization: Bearer $TOKEN" …/api/v1/machines`, `…/api/v1/sessions?machine_id=<machine>`.

### What a change affects: CI lanes, check-fast and the watcher (#11026)

Three selections decide what a change affects: `scripts/ci/paths.py` picks CI's lanes, `scripts/test/check-fast.sh` picks the local fast checks, and the PR watcher runs the lanes `paths.py` picks (`watcher_lanes` in `scripts/operations/pr_watch_verify.py`: CI's wildcard scripts lane only for a change under `scripts/` or `.github/`, a test-only test/fix PR's changed tests instead of its web, scripts and server lanes, no image or apple lane). check-fast keeps its own table (`scripts/ci/check_fast_map.py`), because it picks single packages and suites where CI picks whole lanes, and asks `paths.py` for its web plan and for the lanes it names but does not run. The table is a module of its own because importing `paths.py` scans `web/`.

`python3 scripts/ci/affected_drift.py` compares the three for each tracked file (`--table <file>` writes the per-path table; paths as arguments compare only those). It checks two things:

- **Lanes.** A check-fast check counts for a lane when it runs a fast part of that lane's work: the web check for web, Go tests and builds for server, the integration and `sdk/ts` tests for runtimes. Every difference must be listed in its `ALLOWED` table with the reason: check-fast never runs Gradle, cargo, Electron, Xcode or the image build; CI runs the server and runtimes lanes for whole directories of client contract sources, fixtures, schemas and protocol docs where check-fast runs only the tests that read the changed file; check-fast's doc search also runs Go tests that only mention a doc; a lane's own runner and workflow. A CI lane check-fast runs no part of must also be named in its plan (the `INFO` line, or the apple `SKIP` line).
- **Readers.** Where CI runs a whole lane and check-fast runs only what reads the changed file, the readers are worked out in Python from the tests themselves (`Readers`), not from check-fast's rules, and each must be in check-fast's plan: the Go packages whose `_test.go` files name a file of the server lane's inputs outside `server/` (or anywhere under `apple/` and `android/`) as a string, as `filepath.Join` elements or as a directory it is in; the `integrations/<pkg>` and `sdk/ts` packages that name a fixture or schema; the `scripts/**/test_*.py` suites that import a scripts module from their own directory or from one they name. CI must select the lane of each Go reader too. These have no `ALLOWED` rows, apart from the two client files `internal/hub`'s wire samples name as consumers.

`scripts/ci/test_affected_drift.py` runs the comparison on a derived probe set (two files per CI lane pattern, the first file of each directory and of each one below it, every path check-fast names, every path that has a reader) and fails on an unlisted difference. It also takes the line each fix of #11026 added out of a real plan and checks that the comparison then fails: the Go tests reading client sources, a schema family's Go reader, a runtime package reading a fixture, a suite importing a watcher module, and the `INFO` line.

What it does not see: a suite that runs or reads a script by its path instead of importing it (the suite rules of check-fast's table cover those); a Go test that builds a path from variables; and a file outside the server lane's inputs and `apple/`, `android/` that a Go test reads, such as `web/src/i18n/locales/` (`internal/kb`), which neither CI's server lane nor check-fast runs today.

## Module e2e gate

A module move (#13430) merges only after `scripts/ci/module-e2e.py` passes on its branch on the hub machine (#14417):
unit tests and the core-only smoke test show each half alone, this shows the switch end to end on a real hub with the
real web app.

```bash
DOCKER=<docker client> python3 scripts/ci/module-e2e.py --modules voice,recording \
    [--checkout <dir>] [--shots ~/persona-pr-shots/<pr>] [--evidence <file>] [--strict-before-hello]

# The core alone against a client: build with -tags persona_core_only and check every module is off (#16243).
DOCKER=<docker client> python3 scripts/ci/module-e2e.py --core-only [--no-build-web] [--shots <dir>]
```

- **Start-up**: builds `personad`, `persona-hub`, `persona-manager` and `persona-node` (a default build) and the web app
  (`npm run build`; `--no-build-web` serves the existing `web/dist`, `--npm-ci` installs first) from the checkout, then
  starts a disposable `postgres:18-alpine` container on a private port and `persona-hub run` in a temporary home with
  its own `hub.json` and token and a clean environment, as `scripts/ci/core-only-smoke.py` does (its helpers are
  reused). The hub serves that web build. Nothing of this machine's own hub is read or touched. `DOCKER` names a wrapper
  where the shell is not in the `docker` group (`sg docker -c "docker …"`).
- **Phases**: `on` (default), `off` (the `modules` row `{"disabled": [ids]}` written into the disposable manager
  database, `persona_manager.settings`, and the hub restarted), `back-on` (the row deleted, restarted), then
  `older-hub` and `mock-flags-off`: the same web build (`vite preview`) against `scripts/mock/mock_hub.py` without the
  `modules` marker (everything on) and with the marker and every flag but the modules' (them off). The mock hub has
  conversations, so the composer's voice button is checked there; the test hub has no computer or model.
- **Checks**, in each phase: the core (health, `/api/v1/managers`, the hello's `modules` marker, the main chat's
  composer and the Agents page in Chrome, no page or console error); per module, the hello flag, the manager's
  `modules: loaded …` line, its server-side parts (extensions, connectors, routes; table `SERVER`) and its web entry
  (table `WEB`: a selector or text on a page, what clicking it opens, an address of its own that answers like a removed
  page while off; an entry that is data the user already has carries an `off` block instead of "absent while off",
  below) in light and dark, and its chunks: none may be requested once the app has the hello. A chunk an off
  module's page fetches during a reload, before the hello is applied, is a `WARN` (#14431); `--strict-before-hello`
  makes it a failure.
- **What the user already has stays** (#13430, `docs/architecture/core-and-modules.md` "A module that is off keeps
  what the user has"): for `recording`, two recordings written by the knowledge base and the recording module's writers
  (`TestWriteRecordingFixture` in `server/internal/modules/all`, run with `PERSONA_RECORDING_FIXTURE_DIR`) are in the temporary
  home's knowledge base before the hub first starts: a meeting with its transcript and minutes, and one whose minutes
  were still to be written. In every phase they are listed, opened and found by search through the knowledge base's
  own routes; while off, the opened recording's detail equals the `on` phase's, the one in flight says
  `paused: "module_off"`, and every file under `recordings/` is byte for byte what it was when the phase began.
  `scripts/ci/core-only-smoke.py` checks the same on a core-only hub and with `--switched-off recording`. The web row
  asserts the same rule in the browser (the `off` block of the `recording` entry in `WEB`, #15530): while the module
  is off the recording uploaded during the `on` phase and the seeded meeting with minutes are still listed under
  Knowledge › Meetings, each opens in the default panel's read-only detail and shows its transcript (the seeded one
  its minutes too), none of the module's controls is on that page (rename, make or regenerate minutes, hand to an Agent, the private
  mark, the questions asked in the meeting), and none of the module's chunks is requested, the detail opened inside
  the app included. `on` and `back-on` are as for every entry: present, opens, its chunk loads.
  Mail has the same kind of row against the mock hub (#15995, the `Inbox mail item` entry): with `module.mail` off the
  mock answers 404 on `/api/v1/mail/…` as the hub does and keeps the item's stored text on `GET /api/v1/inbox/{id}`
  (`scripts/mock/mail_mock.py`, with `mail_body_truncated` as the text is: `MOCK_MAIL_STORED_TEXT=clipped` makes every
  stored mail a long one cut at 3,000 characters, `=unknown` leaves the key out); the mail is still listed in the Inbox, opens with that text and the line saying mail
  is off, and shows no reply, AI draft reply, attachment or error. On the older hub it opens the whole message.
- **Output**: a `PASS` / `WARN` / `FAIL` line per phase, module and check, the evidence JSON (`--evidence`, default
  `<shots>/evidence.json`: commit, the settings row, the manager line, the hello's module flags, what the browser got and
  requested), and screenshots `<phase>-<scheme>-<name>.png` in `--shots` (this machine's name is masked; never commit
  or push them). The last line is the verdict (`PASS`, `FAIL` or `TIMEOUT` after `--timeout`, default 40 minutes); the
  exit code is non-zero unless it is `PASS`. A run takes about four to six minutes after the builds.
- **A module the tables lack** is still checked for its hello flag and the manager line, and the run says so: the PR
  that moves a module adds its rows (what the hub has of it, what the web app shows of it). A module with nothing of its
  own on a hub (only its flag and the manager line) gets the honest empty `SERVER` row `{}`, not a missing one; a module
  the web gates nothing on may have no `WEB` row (only a `NOTE`), or a chunks-only one (its chunks must not be requested
  while it is off).
- **Row forms that are not "on or absent"**: `off_stays` is a page the default panel keeps for existing data while the
  module is off (`health`'s `/health` is the read-only archive, #15704): it stays and shows what it stores, with none of
  the module's controls. `needs_on` on a kept item is data only the `on` phase makes (the recording the gate uploads),
  skipped in a run with no `on` phase.
- **The core-only mode** (`--core-only`, #16243) is the one check that runs a client against a hub built with
  `-tags persona_core_only` instead of a default build with modules switched off. It builds the four programs with the
  tag (its own `persona_core_only` build, `--no-build-web` serving the existing `web/dist`), starts a disposable hub the
  same way, and runs the browser half with **every** module expected off: the hello carries the `modules` marker and no
  built-in flag, the manager says `modules: loaded none`, the core's pages render with no page or console error, no
  module's entry, address or chunk is there, and stored recordings stay readable. `--modules` is optional (every module
  by default). It has no `on`/`off`/`back-on` and no mock phases; the full gate above covers those.

## Relay crash drill

Run this drill when a change touches how the assistant's manager queues, sends or retires messages. It needs a local
PostgreSQL server (`initdb`, `postgres`) and nothing of a running Persona. The cases that kill the real program run on
Linux only and are skipped elsewhere.

```sh
python3 scripts/test/relay_crash_drill.py            # every drill, about 20 minutes
python3 scripts/test/relay_crash_drill.py --short    # the part the ordinary Go tests run, about a minute
python3 scripts/test/relay_crash_drill.py --prove    # takes safeguards out of a compiled copy; the drill must notice
```

It stops managers at chosen moments of a delivery and counts what each conversation received. The table `today` in
`server/internal/assistant/relayfold/integration/judge_test.go` holds the counts of the current code, known faults
included. A `CHANGED` line means that a count is no longer the recorded one: fix the code, or correct the table in the
pull request that changes the behavior on purpose.

## Controlled upgrade cutover drill

Run this drill when a pull request introduces a controlled breaking migration unit. Run it by hand from the
checkout as a non-root Linux user with Python 3.11+, the repository's Go toolchain, Bubblewrap with user namespaces,
and PostgreSQL server and client tools under `/usr` (`pg_config --bindir`, `initdb`, `postgres`, `psql`,
`pg_dump` and `pg_restore`).

```sh
python3 scripts/test/upgrade_cutover_drill.py --scenario all
python3 scripts/test/upgrade_cutover_drill.py --scenario history
python3 -m unittest discover -s scripts/test -p test_upgrade_cutover_drill.py
```

The driver builds release-stamped `personad` binaries from the checkout and uses a temporary Go build overlay for
the controlled candidate's split-table fixture. Each run starts fresh PostgreSQL databases, a loopback release feed,
a Hub with its built-in Manager, an independent Manager and a resident Node. Bubblewrap gives runtime processes a
private filesystem, network and process tree. The checkout's Go caches are reused during compilation.

The separate history gate needs curl, awk, the complete Git history and the stable tags in
`HISTORY`. It builds each tag, checks the release rows and legacy ledgers, tests the official installer and
compares each upgraded schema to a fresh one. It refuses binary overrides and skipped Go tests.
A node older than v0.23.0 rejects a `> 256 MiB` program with the size-cliff card; after the Hub upgrade the drill
stops that node, replaces its program with the candidate and restarts it once, then verifies the same data. A node at
v0.23.0 or newer that is still refused fails the drill. `history` covers only v0.16.0–v0.18.0; check later releases one at
a time with `--scenario normal --from-bin <release binary>`.
Run both commands for [Bridge Stable acceptance](hub-update.md#bridge-stable-release-readiness-checklist).
Choose a short, executable `TMPDIR` with room for the binaries, snapshots and databases. Before building, the drill
refuses a folder that would push a Persona socket path over Linux's 107-byte limit, and prints the path and its length.
A herdr installed on the computer is hidden from the sandbox, so the Node runs without a terminal host.

The scenarios verify ordinary upgrade and rollback without controlled backups. `edge-rollback` freezes a candidate
that serves but has not confirmed, and the Edge goes back. `watchdog-rollback` runs without an
Edge and the watchdog goes back from a candidate that cannot start. Both wait for the real three-minute limit. The other
scenarios verify empty-database startup using the
same target schema as a `1→4` cutover, controlled cutover and redacted `hub_update` events, automatic rollback
on a snapshot failure, and recovery after a failed migration assertion beyond `may_commit`. The controlled case
also installs a same-generation release that replaces `.prev`, then recovers the old programs and databases from
the retained snapshots. The plain-package case checks that a failed online preflight leaves the old Manager serving,
then verifies the Manager follows the indexed package with zero HTTP requests to its dedicated release origin.
The recovery cases execute the parked-database and `pg_restore` commands from their manifests. The drill requires
exact seeded rows, expected migration receipts, and healthy handshakes after each applicable switch or recovery. A migration PR should adapt the fixture's seed,
declaration, transform and assertions to cover its own data transition.

Use `--scenario` to run one case at a time, including `fresh-install`, `controlled`, or `plain-packages`.
`--from-bin` and `--to-bin` take trusted local full-edition release builds with an embedded commit, from outside any
live Persona home. A supplied controlled candidate must include the drill fixture and declaration, including the
standalone Manager origin routing used by `plain-packages`. With `--scenario all`,
the supplied candidate is used for the controlled scenarios and the normal candidate is built from the checkout.

Client admission is opt-in, separate from `all`. It needs a checkout whose Hub accepts every client
(`MinClientProtocol` 0) and says so at once on any other: since #34356 main refuses clients below protocol 2, so the
scenario has no bridge there. On such a checkout, fetch `v0.16.0`, run `npm ci` in `web/`, and install Playwright
Chromium or point `CHROME_BIN` at its executable in a dedicated browser installation. Run:

```sh
python3 scripts/test/upgrade_cutover_drill.py --scenario client-compat --from-bin "$V016_PERSONAD"
```

Omit `--from-bin` to build the previous release from the tag. The bridge uses the checkout's zero client floor;
the candidate changes only that constant to 2 through a Go overlay. Both publish and verify their own manifests.
The offline Web development build uses cached binaries and Web assets instead of fetching source or packages;
the Hub's publisher, candidate export, admission and required backup still run. A Chromium tab stays open across
the switch. The drill waits for the real 15-minute confirmation expiry and a separate Watchdog timeout. Allow
about half an hour in addition to uncached builds. Do not pass `--to-bin` for this scenario.

### Raising the client minimum from 2 to 3

`client-protocol-3` is also opt-in and separate from `all`. It has the same `npm ci` and Chromium needs and takes
about ten minutes with cached builds. It changes only `MinClientProtocol`, in a candidate built through a Go overlay.
The checkout's own floor and release policy stay as they are.

```sh
python3 scripts/test/upgrade_cutover_drill.py --scenario client-protocol-3 --from-bin "$STABLE_PERSONAD"
python3 scripts/test/upgrade_cutover_drill.py --scenario client-protocol-3 \
  --from-bin "$STABLE_PERSONAD" --bridge-bin "$BRIDGE_PERSONAD"
```

| Part | What it proves |
| --- | --- |
| `bridge` | Stable release, then bridge, then floor 3. An outdated app pauses automatic updates. After the confirmed switch its reads, writes and socket are refused, and an open Web tab keeps its draft and offers a reload. The kept predecessor then serves the same databases again. |
| `skip` | Stable release straight to floor 3. The stable Hub names every outdated native app and waits for confirmation. Afterwards each app reaches only its recovery routes, cannot steer the Hub's update, and works again under the same credential at protocol 3. Going back readmits protocol 2, and raising the floor again needs a new confirmation. |
| `watchdog` | Floor 3 fails to start, and the Watchdog restores the bridge without help. |

`--from-bin` is the starting release and `--bridge-bin` the bridge. Each must be a stable release built from its own
tag, so fetch tags first. A newer stable release needs no code change. Without `--from-bin` the drill builds the tag
in `STABLE`. Without `--bridge-bin` this checkout stands in for the bridge, which rehearses the procedure but is not
evidence about a published bridge. The `provenance` records say which was used.

The iOS, Mac, Android and HarmonyOS apps are simulated: the drill sends their platform and protocol numbers over
real HTTP and WebSocket connections and runs none of their code. The Web tab runs this checkout's client code in
Chromium with its protocol header lowered to 2. Neither replaces checking the released apps on real devices.

Record the JSON phase timings, assertions and final `PASS` in the PR's Verification section. `FAIL` exits with a
nonzero status. Files and processes are cleaned up at exit, including on interruption and timeout. With
`--keep-on-fail`, a failed run retains its private temporary files for diagnosis. Run the full drill explicitly
when required. The regular Go suite, fast checks and default CI do not start it.

## Tunnels between computers e2e check

`scripts/ci/net-e2e.py` exercises phase 1 of tunnels between computers (`docs/operations/net.md`, #18406) end to end on
a disposable `postgres:18-alpine` container, an isolated hub and built-in manager, and separate isolated node homes
without systemd:

```bash
python3 scripts/ci/net-e2e.py [--checkout <dir>] [--work <dir>] [--keep] [--timeout 900]
```

- **Isolation**: builds `personad`, `persona-hub`, `persona-manager`, `persona-node` and `persona-link` with
  `server/build-tags.txt`, picks unused loopback ports (`ss -ltn`), and runs every process in its own temporary `HOME` /
  `PERSONA_HOME` with a clean environment. Nothing of the host's own hub, node, Persona Link or `~/.persona` is read or
  touched, and every started process is stopped by its own PID on exit, `SIGINT` or timeout.
- **Coverage**: pairs `alpha`, `beta` and `gamma` (`trust: "work"` applied at run time via the manager's machine list
  and a live `devices.config` handover), starts an unprivileged `sshd`, HTTP file server and unexposed listener on
  `beta`'s loopback, then checks `net expose` / `net ls`, `net ssh-proxy` (`ssh` and `scp`), `net forward`, `net socks`
  (`curl --socks5-hostname`), refusals (`net_not_exposed`, local SOCKS5 IPv4/IPv6/non-`.persona` refusals with zero
  manager audit rows, `net_pending` both ways via a fourth unconfirmed node `delta`, and `net_offline`), the work
  computer `gamma` connecting both ways (trust is not a tunnel gate, #18462), `beta` becoming `trust: "work"` at run
  time with no tunnel ended as `net_work` and `beta` reachable right after, a live tunnel cut with its time measured
  on `beta` link credential revocation (`net_credential_revoked`), and audit rows via `GET /api/v1/net/audit` and
  `persona-node net audit`. Before switching each computer's herdr autostart off it waits until the manager knows
  the computer (#18461).

## End-to-end (verified 2026-10-24)

| Scenario | Method | Result |
| --- | --- | --- |
| Create session from phone | `POST /api/v1/sessions`, launch via a launcher in `~/persona-test` on the hub machine | Directory trust accepted automatically; first message delivered |
| Questions | First message asks claude to call AskUserQuestion (one question / two, including multi-select) | question interaction appears on hub; after `resolve`, claude receives answers and continues |
| Plan approval | ExitPlanMode → deny + feedback → revise plan → allow + setMode | Both branches correct (`docs/integrations/claude-integration.md`) |
| Phone tools | claude on hub machine calls `mcp__persona__phone_device_info` | node → hub → simulator App returns iPhone 17 Pro / iOS 26.5 |
| Live stream | App opens a working session on another Mac | Tool steps append live; status bar shows spinner line |
| Watch | Watch simulator `-pairURL` | "Needs you" (waiting Agents + Inbox items), running sessions; `-openInboxFirst YES` opens first item, `-showWatchPet YES` shows the Milk Frog as if chosen on the phone (mock with `MOCK_PERSONAS=builtin`), `-showPetState <state>` forces its state, `-openWatchItem pet` opens its page, `-openWatchItem complication` shows the watch face's frog in every family (a simulator cannot add a complication from the command line), `-openWatchItem question\|plan\|permission\|screen\|session` opens first request of that type / first running session (`running`: hides "Needs you" to screenshot running rows; `inbox`: only Inbox rows under "Needs you"); `-showWatchMissing Work,Home` shows groups missing watch credentials (`""` is default group; no `-pairURL` opens "No watch credentials yet", #1185); recording (`docs/apple/recording.md` "Apple Watch"): `-openRecording YES` opens the recording page, `-showWatchNote YES` with Note picked under Record, `-showRecordingEnd YES` scrolled to its end (the crown can't be turned from the command line), `-showMeetingSample recording` a meeting being recorded (its page open; `running`: the home list in front, its row reading "Recording… Open"), `-showMeetingSample minutes` the meetings' minutes, `-openWatchItem record-complication` the Record complication in every family; all-day recording (`docs/apple/recording.md` "All-day recording (Apple)"): `-showAllDaySample recording\|paused\|interrupted\|stopped\|off\|consent\|deleted` shows it in that state with no microphone (`consent`: before the user agreed on the iPhone; `deleted`: just deleted on the iPhone), `-openWatchItem allday` opens its page, `-openWatchItem allday-complication` shows its complication in every family and state, `-recording.phoneDayHub NO` a phone whose hub can't write the recap, `-showLargeText YES` an accessibility text size from the root (not left to the simulator applying `-UIPreferredContentSizeCategoryName` to a watch app) |

## UI checklist (inspect screenshots after every UI change)

- Chat list: light / dark; pending interactions, no sessions, hub unreachable.
- Chat: long Markdown (tables, code blocks), collapsed tool groups, diffs, to-dos, images; Working bar; question / plan / permission / terminal panels.
- New chat: machine cards (offline grayed out), recent directories, directory browser, launcher search.
- Machines, mail (empty/list/detail/compose/add account), Settings, phone-data permissions.
- Watch: list, interaction details, Inbox details (AI reply), session details.

Simulator limits: computer-use can't click simulators while the screen is locked; use DEBUG launch arguments to open pages directly. Push, real HealthKit data and WatchConnectivity sync need devices.

## iOS real core-only and full hubs

Run `python3 scripts/ci/ios-core-only-hub.py --shots ~/persona-pr-shots/ios-core-only` from the repository root with macOS,
Xcode, Go and Docker (`DOCKER` names another client). This is an opt-in local gate, not a hosted-CI step or a test that runs
in an ordinary suite. The output directory must be empty and outside the checkout.

The driver copies the current tracked and uncommitted source inputs into a disposable source snapshot, builds the **default**
iOS app once (never `PERSONA_CORE_ONLY=YES`), and starts a real core-only hub and then a real full hub. Every hub has a fresh
temporary `HOME` and explicit `PERSONA_HOME`, a generated master token, a free loopback port and a uniquely named disposable
Postgres 18 container. The app uses only the synthetic `org.example.persona.ci` bundle configuration. The driver boots a new
simulator through `scripts/app/sim-boot.sh`, keeps its audio muted where the local audio guard is installed, and shuts down and
deletes only that simulator at the end.

For each edition the app receives a real single-use `jp_…` code from `POST /api/v1/auth/pair-codes` and pairs through
`-openPairLink`, without `-pairURL` (whose presence would skip the credential exchange). The driver reads the fresh sessions,
Inbox and To-dos API responses before pairing, then drives the actual app through the DEBUG Runtime CLI: active pairing, the
real hello's module registry, Agents with its synthetic offline computer, the empty Inbox / To-dos pages, the drawer, Settings home and Advanced, Connectors,
Channels, Extensions, Devices and the main-chat composer. Both Inbox styles check the shared retained-source rule (#17399, #17814):
a fresh core-only hub has no Lark or Mail chip or Lark/mail empty-state wording and uses the generic message, while the full hub keeps
its current chips and wording; @Me / DM / Group filters remain unchanged. The current device must be marked in Devices, a second exchange of
the pair code must answer 401, and the app must still answer at the end. Health, Screen Share, Voice, recording-write,
Mail and Lark entry assertions are checked against the full-hub positive control. The recording archive's read entry remains
available in both editions. Each hub declares only a synthetic offline computer named `Fixture Computer`. After the initial
core-page checks, the driver inserts a clearly marked synthetic idle main-session
record into the real manager's Postgres store and opens it through the app's real assistant route for the composer comparison;
a short-lived real Link/node pair, in its own short-path temporary home and without any service installation, keeps that
computer online while the app reads the session. The node has an independent state root and `PERSONA_NODE_SESSION_DIR`,
`CLAUDE_CONFIG_DIR` and `CODEX_HOME` inside it, so it cannot discover the OS user's other Agent sessions. Before opening
the composer, the driver requires both real projections to contain the synthetic main session and fails if either contains
any additional session. Herdr and botmux autostart are off because the fixture runs no engine; no daemon is left behind.
The driver stops both processes and removes the node home. The composer's
`PersonaUITests/CoreOnlyHubLiveUITests` uses XCTest's real press-and-hold and skips when `PERSONA_IOS_CORE_HUB_FIXTURE` is absent;
a malformed fixture fails. This does not claim model or Agent execution.

Light/dark PNGs, including Settings › Advanced at the largest accessibility text size, per-edition sanitized proofs and
`evidence.json` (commit, Xcode and pre-build local-time / idle readings) are
written below `--shots`; credentials are never included. Each heavy build checks the idle reading again: from 07:00 through
22:59 it starts only when the reading is greater than 900 seconds; below 120 seconds it stops
before that build for a clean retry later; the owner's 23:00–07:00 window remains allowed. A failed app phase also leaves
a screenshot and a credential-free state/accessibility diagnostic there. Inspect every PNG. `--keep` retains the temporary
hub homes and logs for diagnosis; without it the driver removes them. Every run ends with one `PASS`, `FAIL` or `TIMEOUT` line.
A failed build or assertion, a missing proof, or a missing capture is never a pass.

This is simulator UI evidence, not visionOS, physical-device, push, microphone, permission or performance verification.

## Android real core-only and full hubs

Run `python3 scripts/ci/android-core-only-hub.py --evidence /tmp/android-hub-editions.json` from the repository root with
Go, Docker (`DOCKER` names another client), JDK 21 and the Android build toolchain. Lane 0 of `scripts/ci/android.sh`
runs the same check without private configuration.

The driver builds and starts two independent hubs in turn: one with `-tags persona_core_only`, then a default full build.
Each has a temporary `HOME` and explicit `PERSONA_HOME`, a generated pairing token, a free loopback port and its own
uniquely named disposable Postgres 18 container; the driver prints the home and confirmed loopback address before
Android pairs, and removes only its own hub processes and container. It runs
`persona.android.CoreOnlyHubLiveTest` in the default app build with `PERSONA_ANDROID_CORE_HUB_FIXTURE` naming the
phase's 0600 fixture. Ordinary Android test runs skip this test when that variable is absent.

The JVM test uses the production `HubPairingClient` to obtain a device credential (falling back to the pairing token is
a failure), opens `OkHttpHubConnection`, consumes the real WebSocket hello, reads the manager roster, sessions, the
Inbox and To-dos lists, and the current device through the production transports, and applies the live features to
`Modules.carried`, `ModuleRegistry`
and `HubModule`. On the core-only hub every carried module and Recording/Lark/Mail is off, so no module's `navEntries`
runs and every debug page the carried modules expose falls through to the unavailable-page fallback; on the full hub
the same modules and pages are on and registered. The
sanitized evidence contains counts, ids and flags, never either credential. The script bounds each Gradle invocation
(`--gradle-timeout`, default 900 seconds) and prints one `PASS`, `FAIL` or `TIMEOUT` verdict.

This is hub/client integration evidence, not an emulator or device UI test. It does not claim Android screen rendering,
crash freedom across UI flows, microphone or permission behavior, push, or other device-only paths.

## Android Inbox Agent handoff to a named manager

Run `python3 scripts/test/android-named-inbox-handoff.py --report /tmp/persona-handoff.json` from the repository root with Docker, Go and the Android build toolchain available. The fixture creates a loopback hub, two managers with separate PostgreSQL stores, and two controlled target machines. Seed data and credentials live in its temporary directory.

The fixture runs `persona.core.data.NamedManagerInboxHandoffLiveTest` in `:core:data:testDebugUnitTest`. The Android repository reads the merged Inbox and hands the named manager's item to the target session. Each of two attempts uses a fresh Room outbox and reply journal so the same operation crosses HTTP twice. The session-message route names the manager's machine, and the Inbox record request names the manager. The test compares the complete returned handoff, including the original Agent chain entry. The report includes the request and response hashes for each observed route, delivery counts for both machines, and handoff and chain counts from both databases. Ordinary Android test runs skip this fixture unless `PERSONA_ANDROID_HANDOFF_FIXTURE` names its private configuration file.

## Android Inbox Agent handoff to a running engine

Run `python3 scripts/test/android-engine-inbox-handoff.py --model <installed-model> --report /tmp/engine-handoff.json`
with Docker, Go, the Android SDK and JDK, Node 22+, Codex CLI and a local Ollama model that supports the Responses API
on port 11434. Use `--codex <path>` to select a CLI that writes session items Persona can read. Codex CLI 0.169.1
was verified with `gemma4:e4b`. The test creates a disposable Codex profile, thread, loopback hub, default manager and PostgreSQL store.

Android sends one synthetic Inbox instruction through its real outbox. At the injected HTTP 409 the driver inspects
the engine transcript and the Inbox database before allowing the composer to retry. It then checks the single completed
engine turn, the returned reply in Android's session history and the handoff recorded under the original client ID.
The report contains HTTP receipts, counts and SHA-256 digests. The separate named-manager test covers cross-manager routing.

## Android screenshots

`./scripts/app/android.sh shots -s emulator-<port> --out <directory>` installs a separate test package on a dedicated emulator and auto-pairs to anonymized `scripts/mock/mock_hub.py`,
screenshotting the four tabs and main pages in light and dark (`docs/android/android.md` ("Batch screenshots with a mock hub"); code-only refactors use that section's before/after pixel comparison with `scripts/app/android_shots_diff.py`).
UI changes also need all three styles (Glass / Morning / Board, `docs/android/android-design.md`); tablet/foldable screenshots in `docs/lessons/android.md`.
Inspect gestures, keyboards, notifications and real networking on devices or emulators.

## Mock-data screenshots (README / promotional images)

Screenshots must contain no real business data. `scripts/mock/mock_hub.py` returns only made-up data (three machines, Agents in several projects, assistant chat,
one question, one plan approval, Lark + mail Inbox), enough for main pages.

Real-hub Inbox end-to-end tests (triage, event synthesis, AI twin decisions) use `scripts/mock/mock_model.py`: a fake Anthropic Messages endpoint (`POST /v1/messages`),
returning fixed JSON according to prompts (event synthesis merges the batch into the first open item in the input, or creates one; question marks count as Needs you). `POST /_mode` switches to failure, exhausted quota,
or invalid output; `GET /_calls` inspects received calls. Point the manager's `manager.json` `inbox.triage_ai` (also used by event synthesis) and `judge_ai` at it; usage is at the file top, tests in `scripts/mock/test_mock_model.py`.

```sh
python3 scripts/mock/mock_hub.py &                                  # 127.0.0.1:18760
SIM=$(scripts/app/sim-boot.sh "Persona Shots <issue number>")          # create/slim boot ("Simulators"), normal boot if simslim absent
xcrun simctl status_bar $SIM override --time "$(date -u +%Y-%m-%dT%H:%M:%S.000Z)" --batteryState charged --batteryLevel 100 --wifiBars 3 --cellularBars 4
xcrun simctl launch --terminate-running-process $SIM <bundle id> \
  -pairURL "persona://pair?url=http%3A%2F%2F127.0.0.1%3A18760&token=mock" [-tab dev|mail] [-openSession <machine>/<session>]
```

- **Create a new simulator**, not one paired to a real hub: App disk caches (chats/Inbox) can leak real data into screenshots.
- **A system alert over every screenshot** ("Persona Would Like to Send You Notifications", #5089): a notification request the App made earlier on that simulator and nobody answered (a test run, `-showTestNotification`) stays pending, and the alert comes back on every later launch, reinstalled or not, even one that asks for nothing (`-pairURL` already skips the App's own push request, `PushRegistrar`). Only a reboot clears it: `scripts/app/sim-boot.sh --reslim "<name>"` on your own simulator. The slim profile is not the cause (the same build shows no alert on a freshly slimmed boot). If a system alert still covers the screenshots, take them on `--profile stock`.
- Mock item ids are fixed; after changing mock data or ids, uninstall/reinstall the App or old caches merge with new data and duplicate steps.
- Agent chat work is collapsed to one line by default; `-openAllWork YES` expands it. `-tab` has no chat tab and stays on the last tab:
  uninstall/reinstall to photograph the chat tab (the fresh-install default).
- Home greeting follows the simulator's actual time ("Good evening"); status-bar time should be current too, not fixed at 9:41.
- For the shared Inbox showcase, start the mock with `MOCK_INBOX_SHOWCASE=1` and launch with `SIMCTL_CHILD_TZ=UTC xcrun simctl launch … -showClockAt 2026-01-01T12:00:00Z` (DEBUG only) to pin the Inbox display clock to the fixture's `now_clock`.
- Held-push screenshots (#7782): `MOCK_LN` and `/mock/ln` are compatibility identifiers for push grading; the apps read `GET /api/v1/push/grading` (the mock also accepts the legacy `/api/v1/push/ln-mode`). Start the mock with `MOCK_LN=1` so the grading route returns enabled and `GET /api/v1/push/intercepts` returns synthetic rows: two P1 and one P2 of the local day (the first P1 links the /orders investigation to-do through `todo_id`, a source the clients follow; the others have no source) and one P1 of yesterday that clients leave out. Today's rows are hours before the request, or just after midnight when that was another day (wall-clock time, so a DST transition keeps them today), so a mock left running still has them. `GET /mock/ln?on=0|1` switches push grading while the mock runs and `/mock/reset` puts back how it started; the rows are there with push grading off too, as on the hub, and clients don't read them then. Then add `-openPushIntercepts YES` to the launch command. The switch opens the held-push tray once and is removed from `UserDefaults`; no real push content is used.
  UI suite `PushInterceptsUITests` (`TEST_RUNNER_PERSONA_MOCK_HUB`; it switches push grading itself and puts it back) taps the entry, checks P1's rows with P2 folded, checks the tray opens above the action bar's row at the bar's width with Needs You and In Progress on the entry's row (`midY` within 0.5 pt) and that Needs You's tray takes its place, one at a time (#8223), opens P2, follows the linked row to its to-do, and checks there is no entry with push grading off, light and dark; `TEST_RUNNER_PERSONA_SHOTS=<dir>` keeps `held-pushes-<light|dark>-<entry|tray|p2-folded|p2-open|source|ln-off>.png` (`p2-folded` when the folded P2 header is below the tray's fold).
- Main-chat model choice screenshots (#6542, #7857): start the mock with `MOCK_MODEL_PICK=1` so `features` carries `assistant_model_pick` and the main conversation's launchers (`?purpose=assistant`) list Claude Code (Opus on the Main Chat default, with Fable, Sonnet 5.5 and Haiku 5.5 among its models), a launcher that fixes its own model, a direct API and Codex, plus unavailable entries; `PUT`/`DELETE /api/v1/assistant/conversations/<id>/model` keep or drop the conversation's own pick; `GET /mock/model_pick` lists every PUT and DELETE since the mock started, and `?reset=1` also drops every conversation's pick (the list is kept). UI suite `AssistantModelPickerUITests` (`TEST_RUNNER_PERSONA_MOCK_HUB`, `TEST_RUNNER_PERSONA_SHOTS=<dir>`) opens the main conversation, opens the composer menu's Change Model… sheet, picks Haiku and checks the button renames and the hub records the PUT, light and dark; it keeps `model-picker-<1-entry|2-menu|3-sheet|4-picked>-<light|dark>.png`. Without `MOCK_MODEL_PICK` (or `PERSONA_MOCK_HUB`) it skips rather than fails.
- Main-chat Codex Speed (#10244): with the same `MOCK_MODEL_PICK=1`, `GET /mock/model_pick?reset=1&speed=idle|working|no-tier|ack|pending|refusal|timeout` makes the main conversation a Codex chat with its own model pick. Every case except `no-tier` advertises Standard and Fast and starts acknowledged at Standard. `ack` answers a speed POST without changing the session until `GET /mock/model_pick?speed_ack=1`; `pending` holds the POST itself for up to 15 seconds so the menu can show why its actions are disabled, and the same acknowledgment releases it. `refusal` returns 409 and `timeout` an immediate 504 with `code: "timeout"`, neither changing the acknowledged tier. `speed_requests` in the same response records each fixture `/modes` call as `{method, path, body}`, including an effort change; a reset without `speed` restores the ordinary Claude model-picker fixture and clears that log. Summary rows omit both speed fields as the hub's do, exercising detail preservation. `AssistantModelPickerUITests` covers Standard → Fast → Standard, working/effort independence, no tiers, pending and delayed acknowledgment and both failures; `TEST_RUNNER_PERSONA_SHOTS=<dir>` keeps `model-picker-speed-<idle|working>-<light|dark>.png` and, at the largest accessibility text size, `model-picker-speed-<idle|working>-largest-<light|dark>.png`.
- Dark: `xcrun simctl ui $SIM appearance dark`.
- A background task that reports back after a newer answer (#9140): `MOCK_WAKE_AFTER_ANSWER=1` makes Persona's main conversation one where three background checks were started, another question was asked and answered in full, and each check's notification then woke the assistant (three `wake` notices with no message of the user's). The answer to the second question stays on screen and each woken turn follows under its notice, with its own work line.
- `MOCK_TOPBAR=1|3|long`: sub-Agents of the weather-widget session for the chat header's status line (`docs/archive/apple/plan-chat-topbar.md`): `1` one running and one ended (`-openAgent tb1` reads it, with a conversation); `3` three running (`tb3` newest); `long` a sub-Agent title of about 40 characters and a very long tab name (truncation). Add `-holdChromeOpen YES` so the header does not fold before the screenshot.
- An agent's edits as diffs (#2915, the chat's `DiffView` in `docs/apple/ios.md`): `MOCK_EDIT_DIFF=1` adds MacBook's "Rain hours and the dry threshold" (`macbook/a1f3c2d4-0000-4000-8000-0000000c2915`), one turn with an Edit that changes a word in two lines of a block, a MultiEdit of two pieces, a Write and an Edit of a 56-line switch whose unchanged middle folds (Show All 58 Lines), so the BeautifulUI style's chips read "Edit 4 files +20 −6" over four changed files.
- Tool names in words (#2986, `ToolNaming` in `apple/Persona/Views/Chat/ToolNaming.swift`): `MOCK_TOOL_NAMES=1` adds MacBook's "Why the CSV export times out" (`macbook/a1f3c2d4-0000-4000-8000-0000000c2986`), one turn that calls ToolSearch, TaskCreate, TaskUpdate (started, then completed), NotebookEdit, Monitor, SendMessage, ScheduleWakeup, another server's MCP tool (`mcp__github__create_issue`, "GitHub · Create issue") and a tool no table knows with nested arguments (`RenderChart`). The MCP call and the unknown one also have a chat of their own (`…0c2987`, `…0c2988`): open the work (`-openAllWork YES`) and tap the row to see its arguments as a key/value list with Raw Input under it. `…0c2989` is a review whose ReportFindings lists two findings, each with its file and line. `…0c298a` is the Monitor alone, its Background badge on the first screen at the largest text size. `-showAsUnread YES` lands the long turn at its first step.
  The first three also end chats of their own (`…c2916` Edit, `…c2917` MultiEdit, `…c2918` Write), so `-openSession macbook/<id> -openAllWork YES -showToolDetails YES` shows each diff without scrolling; `scripts/app/personactl.py tap --label-prefix "Show All"` opens the long one.
- A reply's Markdown as written (#3863, `CJKEmphasis` in PersonaKit and `MarkdownTable.swift`): `MOCK_REPLY_MARKDOWN=1` adds MacBook's "导出耗时整理" (`macbook/a1f3c2d4-0000-4000-8000-0000000c3863`) and puts the same turn at the end of Persona's conversation: a table whose delimiter row aligns its columns (the seconds right-aligned so the decimals line up, the result centered), headings at levels 4 to 6, and bold labels next to full-width punctuation (`**注意：**后文`, `**「必须」**`), which render bold with no asterisks left over.
- Word lookup (#10977, docs/apple/ios.md "Word lookup (text_lookup)"): `MOCK_TEXT_LOOKUP=1` adds the `text_lookup` feature and an enabled "Relingo" that answers `GET/POST /api/v1/text-lookup…` from a made-up dictionary (context, deploy, latency, review, summary, weather, widget, landscape; forms such as "deployed" give their lemma), an English Inbox row `assistant:tl1`, and announces each save as `text_lookup_changed`; `=off` has the feature with no extension (`available: false`). `MOCK_TEXT_LOOKUP_UNDERLINE=1` sets `underline_saved`, `MOCK_TEXT_LOOKUP_LATENCY=<s>` delays every lookup (default 0.4). `GET /mock/text-lookup?available=0|1&underline=0|1&fail=0|1&latency=<s>&reset=1` changes it live and returns what the app sent (`log`). UI suite `TextLookupUITests` (`TEST_RUNNER_PERSONA_TEXT_LOOKUP_HUB=<mock URL>`, `TEST_RUNNER_PERSONA_SHOTS`, `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE`); mock tests `scripts/mock/test_text_lookup_mock.py`.
- Paths with non-ASCII names in a reply (#8386, `PathRefs` in PersonaKit and `web/src/lib/path-refs.ts`): `MOCK_CJK_PATHS=1` adds MacBook's "报表整理" (`macbook/a1f3c2d4-0000-4000-8000-000000008386`) and puts the same turn at the end of Persona's conversation: bare paths to files with Chinese and Japanese names, which are there (so they link), one glued to the sentence after its extension and one before a full-width full stop.
- Tool outcomes (#4303, `ToolOutcomeText` in `apple/Persona/Views/Chat/ToolOutcomeViews.swift`): `MOCK_TOOL_OUTCOMES=1` adds MacBook's "Why the last export batch goes missing" (`macbook/a1f3c2d4-0000-4000-8000-0000000c4303`), one turn whose tool results carry the node's `outcome`: a test run that failed with exit code 1 and an output the page cut (its last lines in `tail`), an edit the user denied, a write refused before it ran, a command the user interrupted and one that timed out and went on in the background. Only the failed run is red; the others say in gray what stopped them. The failed run and the denied edit also end chats of their own (`…c4304`, `…c4305`): `-openSession macbook/<id> -openAllWork YES -showToolDetails YES` shows "Exit code 1" with "End of output" under the cut output, or "Denied".
- Full access by a restart (#6476, #6513): `MOCK_BYPASS_PENDING=1` gives the widget agent (`macbook/a1f3c2d4-0000-4000-8000-000000000001`, working in Auto-Edit) `bypass_pending`, a restart into Full access that waits for its turn to end, so the clients' pending state can be screenshotted without picking it. Any other mock agent in a pane takes a Full access pick by a restart (`MOCK_BYPASS_RESTART_SECONDS`).
- Permission mode change lines (#10297, `docs/protocol/protocol.md` "Session mode changes"): `GET …/mode-changes` returns what the mock's `/modes` took (from, to, applied `now` or `restart`, by "Phone") and what became of a restart into Full access. `MOCK_MODE_CHANGES=1` starts the widget agent (`macbook/a1f3c2d4-0000-4000-8000-000000000001`) with three: iPhone's pick of Auto-Edit before its exchange, MacBook's pick of Full access by a restart after it, and that restart called off because the session runs in another process now.
- A file tool's change on its permission card (#4621, `PermissionDiff` in `apple/Persona/Views/Interactions/PermissionDiff.swift`): `MOCK_PERMISSION_DIFF=1` adds two MacBook chats that wait on a Claude Code permission card, as a hub sends it: "Keep the last export batch" (`macbook/a1f3c2d4-0000-4000-8000-0000000c4621`), an Edit whose diff is longer than the card shows (Show All 15 Lines), and "Test the last export batch" (`…c4622`), a Write of a short test file. `-openSession macbook/<id>` shows the card under the chat.
- A run with nothing to report (#20495, `docs/assistant/assistant.md` "Nothing to report (#20495)"): `MOCK_QUIET_RUN=1` (`scripts/mock/quiet_run_mock.py`) marks the second-latest 项目巡检 run quiet with a summary; the task's run history shows "Nothing to report · <summary>".
- Inbox channels and scopes (#21259, `docs/assistant/inbox.md` "Channels and scopes"): `MOCK_INBOX_SCOPES=1` (`scripts/mock/inbox_scopes_mock.py`) adds a made-up connector, Example chat, whose items come from a group (Release room), a second group, a direct chat, a webhook without a name and no channel at all, and a second one, Other chat, that reuses Release room's id and name; and an extension's scopes from two providers, Agents (Reviewer, which stands for a made-up Agent session, and Release bot) and Projects (all of Example chat). `=one` lists Agents only, `=empty` no scopes (no switcher), `=channels` the items without scopes (By channel only), `=old` a hub from before scopes (404 on `/api/v1/inbox/scopes`, `?scope=` ignored). `GET /mock/inbox_scopes?state=down|gone|ok&scope=<id>` takes a scope's provider down (every one without `scope`: its scopes answer 503 `scope_unavailable`, and `/api/v1/inbox/scopes` leaves them out and names it under `unavailable`), or makes a scope answer 404 and leave the list, or puts it back, then pushes `inbox`. Web: the switcher beside the Inbox title, a scope's notice and its dimmed pick in the menu (`state=down`) and its empty state; `/inbox?session=macbook/example-reviewer` picks Reviewer. Mock tests: `scripts/mock/test_inbox_scopes_mock.py`.
- Cron scheduled tasks (#4399, `docs/assistant/assistant.md` "Scheduled tasks"): `MOCK_CRON=1` adds the `task_cron` feature and a cron task (every 30 minutes in work hours on weekdays, `rt_cron`), and answers `GET /api/v1/assistant/tasks/cron` for the web editor's examples (anything else gets the hub's kind of refusal). iOS: `-tab assistant -openAssistantPage routines` shows it in the list, `-openAssistantPage cronTask` opens it. Web: `node web/e2e/task-cron.mjs` (`docs/web/web.md`).
- Sentry SDK envelopes (#35649, `docs/apple/ios.md` "Sentry SDK"): `MOCK_TELEMETRY_SDK=<directory>` (`scripts/mock/telemetry_sdk_mock.py`) adds the `telemetry_sdk` feature and answers `POST /api/v1/telemetry/envelope` with `{"enabled": true}`, keeping each envelope the app sends as `<n>.envelope` in that directory (any other non-empty value keeps none), so what the iPhone app's SDK sends can be read (`MOCK_TELEMETRY_RUM=<directory>` adds `telemetry_rum` and answers `POST /api/v1/telemetry/web` with a `trace_ratio` of 1, keeping each batch of the web app's own spans as `<n>.json`; the web app's SDK samples its traces at that ratio, so it sends spans only with both switches on); a DEBUG build launched with `-telemetrySDKCheck YES` also sends one check message when the SDK starts. Without it the route answers `{"enabled": false}`. `GET /mock/telemetry-fail?s=20&wait=10` refuses every envelope for the next 20 seconds with 502 (`status=` for another), each after 10 seconds, as the hub does when it cannot reach its backend (#36531); `s=0` or `/mock/reset` ends it.
- Notification settings that can't load (#1860): `MOCK_PREFS_FAIL=1` makes `GET /api/v1/devices/<id>/prefs` answer 503; `-openNotificationSettings YES` shows "Couldn't load: …" with Retry while the system-settings buttons stay enabled. `GET /mock/prefs_fail?on=0` lets the next read through (Retry, or switching back to the app).
- herdr stopped (#1916): `MOCK_HERDR_STOPPED=macbook` stops classic herdr for mock MacBook; Agents shows "MacBook's herdr isn't running" and "Start" at the top.
  `MOCK_HERDR_START=slow|fail|stale`: startup takes 6 seconds / fails (node's reason) / starts but `GET` still reports stopped (old hub). `GET /mock/herdr?stopped=…&start=…` changes it live,
  `/mock/reset` restores environment settings; `starts` counts requests per machine. `-showHerdrStart YES` auto-taps Start once on the first row (capture "Starting…" and failure).
  UI suite `HerdrNoticeTests` (`TEST_RUNNER_PERSONA_MOCK_HUB`, screenshots in `PERSONA_SHOTS`).
- Personal agents' Remove from list (#138): `MOCK_PERSONAL_AGENTS=1` lists six made-up personal agent conversations and keeps hide / unhide / `GET /agents/hidden` in memory (each write sends `agents`); `GET /mock/personal-agents?reset=1` brings every one back, and `?state=partial` (#3216) keeps them listed while a second source fails (`?state=partial_setup`: isn't set up), for the notice above the list. Preferences are kept in memory too; `?prefs_fail=500` refuses their PUT (#1880), and `?reset=1` clears both the saved fixture and the failure. The page is reached from the shell's **Personal Agents** group heading above the computers (regular-width iPad: toolbar button). UI suite `PersonalAgentRemoveTests` (`TEST_RUNNER_PERSONA_PERSONAL_HUB`, screenshots in `PERSONA_SHOTS`, `PERSONA_SHOTS_SUFFIX` appended to each name).
- Computer control (docs/extensions/computer-use.md): `MOCK_COMPUTER=ready|permissions|both|locked|missing` enables extension `cua` and mock MacBook (ready / missing Screen Recording / missing both permissions / locked / not installed: "Install Cua Driver" advances through download, verification, disabling analytics, authorization and Allow, every `MOCK_COMPUTER_STEP` seconds, default 2). Add `MOCK_WEB=web/dist` (first `npm run build`) to host the web VNC page and forward MacBook's 5900 to this Mac's own Screen Sharing (UI tests only with `TEST_RUNNER_PERSONA_COMPUTER_SCREEN=1`); Mac Studio remains disabled. `=off` enables the extension but no machines. With `MOCK_EXTENSIONS=1`, the extension list includes "Computer control (Cua)"; "Computers it can control" syncs bidirectionally with each Mac's `computer.enabled` (`-tab settings -openExtension cua`). `-tab settings -openMachines YES -openMachineDetail macbook` opens MacBook's machine page. `MOCK_COMPUTER_OPERATING=1` adds a running operation to the assistant's "Calculate 6×7" and the Agent widget chat, showing "Operating MacBook · …" above input (`ScreenDrawerTests`). `MOCK_DEVICE_TOKEN=jd_…` (same `TEST_RUNNER_PERSONA_DEVICE_TOKEN` in UI tests, `UITestToken`) makes mock `/api/` accept only that token (`Authorization` or `?token=`), returning 401 invalid token otherwise, like hub (#1498: VNC page got a double-encoded token). `MOCK_COMPUTER_APPS=1` gives MacBook two assistant-approved apps (Calculator, entire screen), removable on its machine page (`ComputerSectionTests.testAllowedAppsCanBeTakenBack`, `TEST_RUNNER_PERSONA_COMPUTER_APPS=1`). "Don't auto-lock while the extension is on": machine toggle asks first (`ComputerSectionTests.testNoAutoLockAsksFirst`), and per-machine extension toggles honor `x-confirm` (`ExtensionMachineSwitchesTests.testAListWithAConfirmAsksFirst`, `MOCK_EXTENSIONS=1`); mock syncs extension-page `no_auto_lock` to each `computer.no_auto_lock`. `MOCK_SCREEN=fake` replaces forwarding to real Screen Sharing with a mock server (macOS-like ARD login first when openssl exists, then VeNCrypt Plain, account `me`, password `mock-pass`; `GET /mock/screen-password?p=…` changes password, `&clear=1` clears recorded keys; correct password+Return unlocks mock MacBook). It draws one desktop frame, supplies ZRLE when requested, records pointers/clicks/clipboard (node `GET/POST …/computer/clipboard` shares it); `?clip=…` sends clipboard to clients, `&slow=S` delays S seconds (miniwindow "Connecting…"), `&down=1` drops current and future connections (`0` restores). `MOCK_SCREEN_ANIMATE=1` moves a square at about 30 fps (`ScreenPasswordTests`, `VNCTests`, native client; UI tests use `TEST_RUNNER_PERSONA_FAKE_SCREEN=1`). `MOCK_SCREEN_SCROLL=1` fills the mock Mac's window with lines of made-up text that its wheel scrolls (6 pixels a notch, no square), so a screen recording shows a scroll reaching the Mac (`VNCTests.testTwoFingers`, #6196). `MOCK_SCREEN_DISPLAYS=2` gives the mock Mac two 480×300 displays side by side (a 960×300 picture; display 2 green, each numbered) and has its Screen Sharing list them (ExtendedDesktopSize); `=2:node` lists none there and puts them in MacBook's computer status as `displays` instead, as a node reads them (`VNCTests.testOneDisplay` with `TEST_RUNNER_PERSONA_SCREEN_DISPLAYS=2`). `MOCK_SCREEN_BG=black|white|gray|terminal` makes the mock Mac 1920×1080 in one plain color (a terminal: near black with lines of light text); like macOS's, its Screen Sharing sends no pointer (the app draws its own arrow), and `MOCK_SCREEN_CURSOR=1` has it send macOS's 1× arrow (Cursor pseudo-encoding) as other servers do; `?bg=…` switches the background on connected screens (`VNCTests.testThePointerReads`: a second mock with `MOCK_SCREEN_BG`, its address in `TEST_RUNNER_PERSONA_SCREEN_BG`, so one run takes the suite too; screenshots of the pointer over each). The mock also keeps `events`: clipboard writes (`via` node or rfb) and keys in arrival order, cleared with `clear=1` (`VNCTests.testPasteFromIPhone`: ⌘V only after the node's write; then another app's text, Allow Paste answered in SpringBoard: Don't Allow, then Allow). Simulators have no PiP; VNC falls back to a full page, miniwindow needs a device. The live screen's video channel (#3954): `MOCK_SCREEN_VIDEO=1` (with `MOCK_SCREEN=fake`) has MacBook offer `screen_video` and plays `scripts/mock/screen_video/fixture.bin` (a made-up desktop, 3 s of HEVC; `make_fixture.sh` next to it makes it again), or `fixture-h264.bin` when the `start` offers H.264 before HEVC or only H.264 (as the helper picks), for a pair a 5900 connection carried; `=missing` offers it without Screen Recording, before macOS asked; `=denied` without it, after asking. `GET /mock/screen-video` shows what the phone sent; `?drop=1`, `?refuse=1|0`, `?pause=<reason>` and `?resume=1` act as the helper would, and `timing` goes out each second (capture and encode made up, the network half measured from the phone's reports). `MOCK_SCREEN_X264=1` (#8859) adds `screen_video.x264` ("ffmpeg 9.0.2") to it, so MacBook's page offers x264 for the live screen; the machine page's switch and the extension page's `screen_x264` stay in step, as `no_auto_lock` does. `MOCK_PHONE_SCREEN=1` (#9314, with `MOCK_SCREEN=fake`) has MacBook offer `phone_screen`: its picture is 750×510, the 480×300 main display and a 270×510 portrait one beside it showing a terminal-like window (both at 2×, in `displays`), and `POST …/computer/phone-screen` answers `start` (that display), `windows` (five made-up windows, one minimized), `place` and `stop`.
- File browser upload / Save to Files (#4858, `docs/protocol/protocol.md` "Changing files"): `MOCK_FILE_OPS=1` makes the mock take `dest=dir` (files go into the mock tree, a taken name is 409 `exists`, `conflict=keep|replace` as the node does, outside the home `read_only`) and the rename / move / trash / restore routes. `-tab settings -openMachines YES -openMachineDetail macbook -openMachineFiles YES` opens the MacBook's Files directly; `-showFolderUpload <name>` uploads a 24 MB fake file into the current folder (`MOCK_UPLOAD_KBPS=300` makes the progress visible); an existing name (`README.md` in session `macbook/a1f3c2d4-0000-4000-8000-000000000002 -openPane files`) asks first. UI tests `FolderUploadTests` and `FolderEditTests` (rename → move → select → trash → Undo in the MacBook's home; on an iPad also `-showFilesDrop YES`, the outline of a drag over the folder) with `TEST_RUNNER_PERSONA_FILES_HUB`.
- Remote copy / compress progress (#6113): `MOCK_FILE_OP_DELAY=<seconds>` holds copy and zip POSTs open while `GET …/files/operations/{id}` reports synthetic file / byte progress; disconnecting the POST marks the operation cancelled and leaves no output. `python3 scripts/test/test_mock_file_operations.py` checks this over real HTTP. `FolderEditTests/testRemoteCopyProgressLight` and `testRemoteCompressProgressDark` use the same `TEST_RUNNER_PERSONA_FILES_HUB` and `TEST_RUNNER_PERSONA_SHOTS` to inspect the transfer row and Cancel in both appearances; their `…LargestText` variants repeat this at `UICTContentSizeCategoryAccessibilityXXXL`; `testRemoteCopyProgressResumesAfterEarlyReturn` leaves before the first delayed row appears and requires progress and Cancel after returning; `FolderTransfersTests/remoteProgressAndPollingStayWithTheirSession` checks that a retained Chat model does not show or poll another session's operation. `FolderTransfersTests/copyThenUploadQuestionsBothResume`, `uploadThenCopyQuestionsBothResume` and `cancelAndStopAnswerEveryWaitingQuestion` keep concurrent name questions apart; `FilesPaneLifecycleTests` hosts the page in a window and changes its `scenePhase` (an inactive or background scene keeps the download, the open Save to Files and the question; polling resumes when active; leaving the page still stops them), it also presses the question alert's own buttons for two queued questions; `FolderEditTests/testSaveToFilesSurvivesTheAppGoingToTheBackground` sends the app to the background with the system's Save to Files open, then saves into On My iPhone (start with no `notes.txt` under the simulator's `File Provider Storage`, or the picker asks to replace it; check afterwards that the file arrived there). For the real web panel, start Vite with `PERSONA_HUB_URL` pointing at that mock and run `node web/e2e/file-operations.mjs http://127.0.0.1:<web port> --hub http://127.0.0.1:<mock port> --shots <directory>`; add `--large-text` to repeat it with the app's largest text setting. The browser check also leaves and returns to the operation's folder to verify restored progress and Cancel, and completes an operation while away to verify that its workspace notice survives returning. Restart the mock between runs so earlier synthetic outputs cannot contaminate the cancellation assertion.
- Temporary-code pairing (#2766): `MOCK_PAIR_TOKEN=jp_…` behaves like `personad hub pair`: usable everywhere before `POST /api/v1/auth/tokens` exchange, then for `MOCK_PAIR_GRACE` seconds (default 10 instead of hub's 2 minutes); a second exchange returns 401. Exchanged device tokens (`jd_mock_<n>`) remain valid; every 401 logs a line. Paired sockets close after grace like hub; `ws open host=… token=…` identifies handshake tokens. `MOCK_PAIR_TRADE_DELAY=<seconds>` delays exchange, `MOCK_PAIR_DROP=<seconds>` drops the first temporary-token socket once. Add `MOCK_HUB_NAME` and `MOCK_MESH_PEERS` with `center: true`, address `http://localhost:<port>`, to reconnect through the group's center (another address). `-openWelcome YES -openPairLink 'persona://pair?url=http://127.0.0.1:<port>&token=jp_…'` pairs like scanning (`-pairURL` doesn't exchange device tokens; `simctl openurl` prompts system confirmation); `-openPairLinkTimes 2` processes it again after a few seconds. Correct only if no 401 after grace and title isn't "Connecting…".
- Cloudflare Access (#3502): `MOCK_CF_ACCESS=<client id>:<client secret>` puts the mock behind Access: `/api/` requests without those two `CF-Access-Client-*` headers get a `302` to an Access login, wrong ones Access's HTML `403` (each logged). iOS: `-seedCloudflareAccess id:secret` gives the first `-pairURL` hub that token (`-` clears it), `-openCloudflareAccess YES` opens Settings › hub › Cloudflare Access; on the pairing sheet (`-openWelcome YES -openPairSheet other`) `-showPairAccess YES` opens the Cloudflare Access fields (filled from `-seedCloudflareAccess`), and `-showPairAccess '<pairing link>'` also pairs at once, showing the Access error when the token is missing or wrong.
- Browser (docs/plans/plan-ego-browser.md): `MOCK_BROWSER=missing|setup|ready` enables `ego` and MacBook (not installed / installed without first setup / ready, analytics on; `MOCK_BROWSER_ANALYTICS=off` disables analytics); Mac Studio disabled/uninstalled. "Install ego lite" / "Open ego lite" advance every `MOCK_COMPUTER_STEP` seconds. With `MOCK_EXTENSIONS=1`, list includes "Browser (ego lite)" (`-tab settings -openExtension ego`).
- Auto-allow rules (#30587, `docs/protocol/protocol.md` "Auto-allow rules"): `MOCK_AUTO_ALLOW=1` adds an extension write's card to the main conversation offering the hub's "always allow" choices (`auto_allow_options`); with `MOCK_SENT=1` the mock also serves `GET` / `DELETE /api/v1/connectors/sent/auto-allow-rules` with two made-up rules (`GET /mock/sent?mode=1` puts them back), for Settings › Records sent as you.
- Phone control (docs/extensions/iphone.md): `MOCK_IPHONE=one|several|none|pair|off` turns on the extension `iphone` with MacBook switched on. Each Mac lists the iPhones it reaches. `one`: one of them is this simulator, matched on `MOCK_IPHONE_MODEL` (`xcrun simctl getenv <udid> SIMULATOR_MODEL_IDENTIFIER`, default `iPhone18,1`) and `MOCK_IPHONE_IOS` (the runtime's version, default `26.1`); `several`: two look alike and the user picks; `none`: none is this iPhone; `pair`: this iPhone is plugged into MacBook but not paired yet, and Pair runs through Trust to paired in `2 × MOCK_COMPUTER_STEP` seconds; `off`: the extension is off, so no section appears anywhere. `MOCK_IPHONE_CONSENT=1` starts with this iPhone consented; `MOCK_IPHONE_ASK=1` adds an `iphone_do` approval card to Persona's main conversation (`-openSession server/b2e4d6f8-0000-4000-8000-000000000001`). The computer page's section: `-tab settings -openMachines YES -openMachineDetail macbook`; This iPhone's: `-tab settings -openConnectorDevice YES`. Unit tests: `IPhoneControlTests`. The guided setup (#8199): `MOCK_IPHONE=setup MOCK_EXTENSIONS=1` starts from nothing:
  - the extension off, listed as a built-in;
  - MacBook without the bridge (Install takes 2 steps);
  - this simulator on MacBook's cable once MacBook is on (Pair waits for Trust);
  - Developer Mode off until 2 steps after pairing, then the developer disk image missing until Prepare;
  - Mac Studio without Xcode (`ddi_present` false), and the server a Linux computer (listed, without the bridge or the image);
  - Forget unpairs; the install job's step is in `MOCK_LANG` (`en`, `ja`, default `zh-Hans`);
  - Try It answers a screenshot and Weather opened.

  `GET /mock/iphone?reset=1` starts it over. `-tab settings -openIPhoneSetup YES` opens the guide. `IPhoneSetupUITests.testTheWholeGuide` walks it with `TEST_RUNNER_PERSONA_IPHONE_SETUP_HUB`, once per look in `TEST_RUNNER_PERSONA_UI_LOOKS` (`name=args;…`, the mock starting over before each), saving `PERSONA_SHOTS`. Unit tests: `IPhoneSetupTests`.
- Cards on no session (#4059): `MOCK_SCRIPT_ASK=1` adds a question card with an empty `session_id`, like `personad ask` run outside herdr;
  Agents' needs-you list and the inbox both list it, and tapping it opens the card in a sheet (`-tab mail -openInboxAsk ix_script_ask` opens it directly).
- Password card (`secret_run`, #1137, `docs/assistant/assistant.md` "Password card"): `MOCK_SECRET_RUN=pending|ran|withheld|long|env` puts it in Persona's main conversation: `pending` waits for the password (two commands on the Mac Studio); `ran` is answered, every command exited 0; `withheld` the same with the first command's output withheld (it held the password); `long` the second command failed with a long output (the app reads the whole result); `env` waits with explicit non-sudo `delivery: "env"`, two commands using `PERSONA_SECRET` and the encoded-output warning; its mock also refuses approvals that omit `X-Persona-Features: secret_run_env`.
  UI suite `SecretRunUITests` (`TEST_RUNNER_PERSONA_SECRET_RUN_HUB=<mock URL>` with `MOCK_SECRET_RUN=pending`): the commands verbatim, Run only once a password is typed, the answer carrying exactly that password, and no env warning for stdin. Its env case uses `TEST_RUNNER_PERSONA_SECRET_RUN_ENV_HUB=<mock URL>` with `MOCK_SECRET_RUN=env`, checks the warning and one fresh answer, and honors `TEST_RUNNER_PERSONA_SHOTS`, `PERSONA_SHOTS_APPEARANCE=light|dark` and `PERSONA_SHOTS_LARGE=1` for default/largest-text captures.
- Questions the assistant sees first (web #544): `MOCK_DELEGATE=1` marks `ix_tests` and `ix_release_delegate` ("整理发布说明") `delegating`, gives `ix_review_delegate` ("检查 PR #42 的改动") `delegate` context recommending one of its choices, and adds one delegated answer to `GET /interactions/history` in the hub's row shape (`{interaction, status, resolution, resolved_at}`).
  `GET /mock/delegate?answer=<id>` answers a looking card as the assistant (`interaction_resolved` with `answered_by` / `reason` / `answers`, then into history), `?handover=<id>` hands it to you (sent again without `delegating`, with context).
  `POST /interactions/{id}/reanswer` answers like the hub (409 not answered by the assistant, 400 no answers) and broadcasts `interaction_reanswered`; `GET /mock/reanswered` shows what arrived. There is no reset: restart the mock between runs.
  On iOS / Mac, `-showAgentInfo YES` on a session lists its delegated answers in Session Info, and `-openChangeAnswer YES` opens Change Answer on the first answered card.
- Chat search (#6281, `docs/design/proposals/assistant-search.md`): `MOCK_CHAT_SEARCH=1` turns the long Persona conversation (`-openSession server/b2e4d6f8-0000-4000-8000-000000000004`) into one whose marker words each sit in one place only (title, the user's words, a reply, a thought, a tool output folded and not, early history, a quoted context, a card's answer, an injected message) and pages its history by turns, `/mock/reset` included. Web: `node web/e2e/chat-search.mjs`. `GET /api/v1/assistant/search` answers over the mock's items by the same rule as the manager (#6282, `scripts/mock/test_assistant_search_mock.py`); `MOCK_ASSISTANT_SEARCH=0` is a hub from before it (no `assistant_search` feature, 404).
- Unified main-chat entry (docs/assistant/unified-entry.md): `MOCK_TASKS=1` supplies a started plan, three tasks working/waiting/done, one Agent-start failure (red card and receipt, #1077),
  answered questions, receipts, direct task messages and a final unstarted plan. `MOCK_TASKS_AT=<minutes>` cuts newer items so earlier portions sit at the bottom without scrolling.
  `MOCK_TASKS_NO_ASKS=1` suppresses task-Agent questions above input. `MOCK_TASKS_DOCK=2` keeps two working tasks (two dock capsules, then two manual Agents); `=pair` one task + one manual Agent waiting for you; `=many` adds four tasks (dock wider than screen, "All" fixed left); `=multi` keeps only "Fix widget landscape crash" with two Agents (task-title ⌄ switch, `TaskSheetHeaderTests` with `TEST_RUNNER_PERSONA_TASK_MULTI=1` and `MOCK_MANAGERS=1`); `=long` keeps two overlong titles (parallel capsules, no overlapping truncation; `simctl ui <udid> content_size extra-extra-extra-large`, #3010). Default: four unfinished tasks + two manual Agents (#1113). `-showTaskDetail <to-do id>` (e.g. `todo_task_widget`) opens details; `-showTaskBoard YES` opens board.
  `TaskSheetHeaderTests` (a task's sheet has one header, the Agent chat's: ✕, the title button `chat.title`, ⋯, no ‹, no space tabs; #3255) runs on `MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1 MOCK_MANAGERS=1`:
  Start remedies (#10365): add `MOCK_START_REMEDIES=1` to advertise `task_retry_launcher`, `start_continue` and `todo_start_answer`. Three final failed-task fixtures cover terminal `launcher_missing` with `retry_with: [codex]`, `worktree_path_taken` on a to-do without `plan_id`, and a task `shell_waiting` question; Agent `macbook/a1f3c2d4-0000-4000-8000-000000000104` has the session question. Ordinary Retry stays bodyless, the alternative sends only `launcher`, and the two answer routes accept only an offered choice. `GET /mock/start-remedies` records their raw bodies. `MOCK_TOOL_SEARCH=1` independently gives the populated main chat the raw-400 `tool_search_unsupported` turn error for its dedicated Retry card.
  with the default mock's several assistants the MacBook, where the tasks' Agents run, is another assistant's, the app lists only the current one's sessions (#5587),
  and the sheet, with no Agent page to show, draws its own header with the title as text (#10253). The test stops at launch on a hub with several, naming `MOCK_MANAGERS=1`.
  Its newest line is a morning routine's `brief` item (#2320): a waiting card that names its chat and one that doesn't, failed and done rows past what is listed, a deployed to-do and a decision to verify, two questions that can wait and two to-dos in progress. `TEST_RUNNER_PERSONA_MOCK_HUB=<address> xcodebuild test … -only-testing:PersonaUITests/BriefCardUITests` (with `MOCK_TASKS_NO_ASKS=1`) checks the iPhone's folded rows, Accept, Handled and Open; `TEST_RUNNER_PERSONA_SHOTS` / `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE` save the card folded, unfolded and answered.
  Hub-injected messages (#2358, `docs/protocol/protocol.md` ("Messages injected by Persona")): `MOCK_INJECTED=1` adds an unmarked task notification (recognized by text) and a marked scheduled task below receipts;
  `MOCK_TASKS=1 MOCK_INJECTED=1 MOCK_TASKS_NO_ASKS=1 MOCK_TASKS_AT=14` puts them at the bottom. `InjectedLineTests` (`PERSONA_SHOTS` captures both lines and expanded scheduled task) opens scheduled task, then notification to open task.
  Watch: add `MOCK_INJECTED_WATCH=1` (working main chat listed first), `-openWatchItem session` opens it.
  New conversation layout (#1666, `docs/apple/ios.md` "New conversation layout"): `MOCK_TASKS=1 MOCK_TASKS_REPORTS=1 MOCK_INJECTED=1 MOCK_EXCHANGES=1 MOCK_TASKS_NO_ASKS=1 MOCK_TASKS_AT=5.5` puts a long Persona → task message, the task's long report (a link in its words, two evidence links) and a supervision digest at the bottom.
  `NewChatLayoutTests` checks the headers, folding and Expand, no evidence list, baseline conversation presentation with `-ui.newChatLayout NO`, a held slide along the right edge, and a quick swipe there that only scrolls the list (#2615); `PERSONA_SHOTS` saves folded / expanded / off / the navigator (`-showEdgeScrub 3`).
  Markdown in a task's words (#2363): add `MOCK_MARKDOWN=1` to put **bold**, `code` and a heading in that message, that report and the release notes receipt (`MOCK_TASKS_AT=19.9`); they render, with no raw marks, in either layout.
  A renamed task's receipt (#3036): `MOCK_TASK_RENAMED=1` renames the release notes task after its receipt was written; iOS / Mac and Android draw that receipt with the new name ("写本周发布说明"), not the one in the receipt (the web's assistant chats list tasks in the Progress tray, by the to-do's name, and draw no receipts).
  Task answer records (#1231): "Complete network-layer unit tests" has three full question/answer pairs; "Fix widget landscape crash" is an old summary-only record. `MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1 MOCK_TASKS_AT=23` puts them at bottom; `AnsweredLineTests` (`PERSONA_SHOTS`, collapsed/expanded) opens then collapses them.
  Place maps (#5543): `MOCK_TASKS=1 MOCK_PLACE_MAP=1 MOCK_TASKS_NO_ASKS=1` ends the main chat with "where am I" (`phone_location_current`) and a nearby café search (`phone_maps_search_nearby`, four made-up places), each with its map card under the work line, then the walk to the second café worked out as a route (`phone_maps_route`, its line on the card, #5544) and handed to Maps (`phone_maps_navigate`) with the hand-off's card last (#5545).
  What Persona sent to its tasks' agents (#1542): `MOCK_TASKS=1 MOCK_TASKS_SENT=1 MOCK_TASKS_NO_ASKS=1` adds, at the bottom, a task card whose long hand-off it takes in ("1 instruction sent"), a rework to the widget task as a folded line, and the user's own word to the unit-test task as a bubble; `SentToAgentTests` (`PERSONA_SHOTS`: folded, card list open, line open). With `MOCK_TASKS_AT=1559` the bottom is yesterday's blog-migration card, now a line, with its hand-off as a folded line under it (#1668).
  The hub's notice line (#4305): `MOCK_TASKS=1 MOCK_TASKS_NOTICE=1 MOCK_TASKS_NO_ASKS=1` adds "电脑和模型接好了，定时任务恢复运行，这次是「早报」" as the conversation's last line, small and centered.
  What didn't go through overnight on the Today card (#4124): `MOCK_TODAY_FAILED=1` (with `MOCK_TASKS=1`) adds a task whose Agent didn't start, a failed scheduled run and a skipped one, with `failed_total` 5, so the row says how many in all and "2 more"; without it the card is as before.
  Message card states (#4797): `MOCK_TASKS_MESSAGE=filed` marks the card about the widget task as handled elsewhere (`filed_at`): no Send, the draft greyed out with a line saying it wasn't sent. `MOCK_TASKS_MESSAGE=sent` marks it as replied from the card (`sent_at`).
- Question cards over the composer (#9392, #12306): `QuestionCardFoldTests` lists its mock hubs in its class comment. `MOCK_TASK_ASK_LONG=1` (with `MOCK_TASKS=1`) gives the task's question four options with long descriptions; with `MOCK_ASK_LONG=source MOCK_CARD_SOURCE=1` beside it (`TEST_RUNNER_PERSONA_BOTH_LONG_HUB`) the tests check, on the task's question as the pager's second card (#12831), that the grabber makes it taller, shorter, the tallest and the default, the height kept after a relaunch. The iPhone app is portrait only, so the open Duo held sideways is checked on the device. `-ui.questionCardHeight ""` starts the app from the default height.
- The assistant's To Decide pager (#12831): `QuestionDockTests` (UI) runs against one mock hub with `MOCK_AGENTS=1 MOCK_TASKS=1 MOCK_ASK_LONG=source MOCK_CARD_SOURCE=1 MOCK_DOCK=1`: `MOCK_DOCK=1` adds a tool approval on the widget task and a question read off the blog task's terminal, so the pager holds the conversation's own question, the task's question, the approval and the terminal question; `/mock/reset` puts them back. The pager's rules are unit-tested in `PersonaTests/QuestionDockTests`.
- A reply's code block on the iPhone Duo (#8212, `docs/lessons/ios.md` "A sideways scroll view draws into the safe area beside it"): `MOCK_CODE_WIDE=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` adds `macbook/a1f3c2d4-0000-4000-8000-0000000c1e30`, an answer with a code block and a table far wider than any column. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/CodeBlockOverflowUITests` on the Duo simulator, folded or open on its side, checks that no code is drawn past the block's trailing edge; `TEST_RUNNER_PERSONA_SHOTS=<directory>` saves the screen.
- Published pages' sign-in and page data (#26631): `MOCK_WEB_PUBLISHING=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` (`scripts/mock/web_publishing_mock.py`, tested by `scripts/mock/test_web_publishing_mock.py`) is a hub with web publishing whose publishing origin is `http://localhost:<port>` (pair the app with `127.0.0.1`, a separate origin): three made-up pages (Trip checklist also takes visitors' entries and holds four, #28536), the owner API with page data, and pages that show whether they see the owner. `-openPublishedPages YES` with `-showPublishedPageData YES` (the data panel), `-showPublishedPageOpen YES` (a live page opened in the app as its owner) or `-showPublishedPagesSignOut YES` (the sign-out confirmation) opens each screen; `GET /mock/web_publishing` shows the sessions and the headers each claim request carried. Drafts (#26825): uploads of a file or pasted HTML, `draft_id` updating a draft in place, publish, decline and restore (`409 not_active` on a page that is not online), an update confirmation card in Persona's main conversation (`ix_web_publish`, keeping the page's expiry), and `GET /mock/web_publishing?preview_fail=drop|502|off` for a preview that cannot load; the same answer lists the API calls and each draft's state. The row menus' items need real touches (`idb`, `docs/operations/runtime-cli.md`).
- Typing a model ID (#1644, `docs/assistant/model-config.md` "Typing a model ID"): `MOCK_CUSTOM_MODELS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` lists IDs typed before after the Claude Code / Codex lists (`custom: true`), takes Forget (`DELETE …/models/custom?model=`) and remembers a start's or a `…/modes` typed model; `=forgetfail` makes Forget answer 500 (the row comes back), `=empty` gives Claude Code an empty list ("Enter Model ID…"), `=fail` a 502 for every list; `GET /mock/custom_models` shows what is remembered (`?reset=1` puts the first IDs back). `TEST_RUNNER_PERSONA_CUSTOM_MODELS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/CustomModelUITests` walks New Agent (typed IDs, Forget, the reason under a bad ID, the pick in the start), a running session's "Other Model…" (`POST …/modes`, then the menu ticking it with the ID once the session runs it) and the Persona chat's launcher menu (against `=1`), New Agent's "Enter Model ID…" beside a list that couldn't be read and its clear button (against `=fail`), the empty list (`=empty`) and a refused Forget (`=forgetfail`); each test skips the other modes. `TEST_RUNNER_PERSONA_SHOTS` / `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE` save the screenshots. The mock lists `typed_models` in its features in every mode (the chat's "Other Model…" needs it). The web's: `node web/e2e/custom-model.mjs <web URL> --hub <mock URL> [--shots <dir>]` follows the mock's mode: New Agent, a session's model panel (the composer's model pill: the IDs typed before with Forget, "Use “…”" from the search, #5032) and a Persona chat's (#5033) (`=1`), a refused Forget in New Agent and the model panel (`=forgetfail`), New Agent without a list (`=empty`, `=fail`: the group's error and Retry, still the launcher's Default row and "Use “…”" from the search, #5104); light and dark.
- The composer's model button and menu while updates come in (#29052): `LiveUpdateTests/testComposerModelMenuHoldsStillThroughUpdates` (the churn hub above) scrolls the open model menu of a working agent up toward the effort, pushes `/mock/churn` and checks that it stays where it was, that the pushes reached the chat's footer around the composer (`ChatFooter.body` in `-perfCounts`) and that the button is still there once it closes. `MOCK_AGENTS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` (the default managers) with `TEST_RUNNER_PERSONA_COMPOSER_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/ComposerModelButtonTests` checks that the model button (`MenuIsland`) disables and re-enables with `GET /mock/session_send?mid=&sid=&send=0|1` or `GET /mock/manager_online?id=&online=0|1`, and keeps Clay's rounded words. A saved draft keeps the composer open when the chat opens disabled. The view-only case visits the Home Screen before the session can send again. The offline-manager case keeps the chat in the foreground and checks that the button and field become enabled and the offline note disappears (#29387). `TEST_RUNNER_PERSONA_SHOTS=<directory>` keeps the screens.
- A new Persona conversation's model menu (#11472, `docs/apple/ios.md` "New shell"): `MOCK_MODEL_DEFAULTS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` answers `?purpose=assistant` with Main chat's `default`. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/StarterModelMenuUITests` sets Main chat to the mock's `claude` launcher with `sonnet` (`PATCH …/model-config/purposes/assistant`; the launcher's own model is `opus`), then checks, light and dark, that the button names Sonnet, that `claude` lists its models a level down with Sonnet ticked, that picking Fable names the button, and that Follow Main Chat default goes back. `TEST_RUNNER_PERSONA_SHOTS=<directory>` keeps `starter-model-iphone-<look>-<step>.png`. `PersonaTests/AssistantStarterChoiceTests` covers the start request (nothing picked names neither launcher nor model; a model goes with its launcher; a Default entry sends none), the title and the effort levels.
- Main chat already running on the other agent kind (#4662, `docs/assistant/model-config.md` "A conversation's own model"): `MOCK_MAIN_ACTIONS=1 MOCK_MODEL_PICK=otherkind PORT=<dedicated port> python3 scripts/mock/mock_hub.py` keeps Main chat's default on Claude while the current main conversation runs Codex and advertises the existing New main action. `node web/e2e/main-chat-agent-notice.mjs <web URL> --hub <mock URL> [--shots <dir>] [--chromium <executable>]` checks the actual Codex model pill, the notice, the existing New main dialog, and the Main chat editor's draft-dependent explanation. It also selects Codex to suppress the editor notice, selects Claude to restore it, and uses `GET /mock/model_pick?default=codex` / `?default=gone` / `?default=claude` with pushed session revisions to check live same-kind suppression, unknown-default silence, and mismatch restoration without reloading the chat. Runs light and dark at desktop standard text and phone large text; screenshots stay outside git and no live hub is used.
- Claude Code ultracode (#1307, `docs/apple/ios.md` "Claude Code ultracode"): `MOCK_ULTRACODE=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` (the states are listed in the mock's help: on, queued, turned off by a resume, the node's reason, off, offline, Codex at `ultra`, Mac Studio's old Claude Code). `TEST_RUNNER_PERSONA_ULTRACODE_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/UltracodeUITests` checks the model menu's switch and its line, the marks on the model button and the Agents rows, the requests (`GET /mock/ultracode`; each test resets the states with `?reset=1`), the resume line's Turn Back On and ×, a refusal, and New Agent (off each time, grayed for a too-old Claude Code). `TEST_RUNNER_PERSONA_SHOTS=<directory>` and `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save the screenshots; switch the simulator's appearance with `simctl ui`.
- Launcher health in New Agent (#1643, `docs/server/launcher-health.md` "In the App"): `MOCK_LAUNCHER_HEALTH=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` gives every computer's launcher list `work_gw` blocked as not in the terminal and `team_gw` blocked on its key (claude checked fine),
  a start that runs `work_gw` fails with the hub's coded sentence, and `macbook/f1643000-0000-4000-8000-000000000001` is a chat that already failed so. `MOCK_LAUNCHER_HEALTH=default` also makes `work_gw` Model Settings' New Agent default.
  `MOCK_LANG=en|ja` writes the hub's start-failure sentence in that language (from the hub's own catalogs; default zh-Hans), for screenshots in that language. With `MOCK_TERMINAL_PANES=1` the computers have free shells for Run Agent Here.
- Agent folders (#8578, #10053, `docs/protocol/protocol.md` "Agent directory visibility"): every mock serves `GET`/`PUT /api/v1/machines/{mid}/agent-dirs/hidden`; rows whose `cwd` an enabled hide rule matches (a rule without an `action` hides) carry `hidden_by_directory` (bounded lists leave them out unless `include_hidden=1`), rows and cards an enabled block rule matches are left out entirely, as a node that blocks them sends none, and a change pushes that computer's rows and replays its pending cards, which never leave the inventory. `GET /mock/agent_dirs_fail?n=<count>` makes the next reads answer 503. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/HiddenAgentDirsUITests` hides Mac Studio's `~/code/photo-sync` (one Agent with three cards), checks the list and Needs You, the Agents menu's Show hidden sessions / Hide directory matches, a relaunch with the rule on, the settings page (picker, rules, inline error, load failure and Retry), switching the rule off and allowing the returned approval, opens Blocked Config Folders, then blocks the folder (gone even from Show hidden sessions) and switches the rule to Hide from its action picker. It answers that approval, so restart the mock before each run; `TEST_RUNNER_PERSONA_LOOKS=light|dark|ax5` picks the looks (set the simulator's text size with `simctl ui <udid> content_size` for `ax5`) and `TEST_RUNNER_PERSONA_SHOTS=<directory>` keeps `hidden-dirs-<look>-<step>.png`.
- Terminal-only Agent (#6170): `MOCK_TERMINAL_ONLY=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` lists a Kiro CLI in a herdr pane (`macbook/c0de0000-0000-4000-8000-000000000002`, with a `read_only_reason` as the node sets it). `-openSession macbook/c0de0000-0000-4000-8000-000000000002` shows the Terminal button over its composer (`chat.terminalOnly.terminal`).
  iOS / Mac: `-showNewChat YES -openLauncherPicker YES` opens the launcher list once the computer's launchers are in, `-showLauncherHelp <name>` that launcher's help over it (`-openLauncherDetails YES` with Details open); `-openSession macbook/f1643000-…` shows the failed start; with `MOCK_TERMINAL_PANES=1`, `-tab dev -showRunAgentHere macbook` opens Run Agent Here for that computer's first herdr space (`-showRunHereLauncher work_gw` with it picked, since a picker menu's items take no synthesized tap); `-tab dev -showPushAsk macbook` asks that space's Git ▸ Push question (#1883). With `MOCK_GIT_READ_FAIL=1`, `-openPane git -showGitReload YES` refreshes a session's Git tab and loads earlier commits once after the first read, both failing (#1889).
  Web: `node web/e2e/launcher-health.mjs <web URL> --shots <dir> [--locale en-US]` against the same mock (wide / 390 × light / dark: the model panel's groups for blocked launchers with their rows off, their reasons and How to fix, the line under the first message box when what runs this time is blocked (#5104), the chat's coded failure, and, with `MOCK_TERMINAL_PANES=1`, the Run agent here menu).
- A provider its own-service rule leaves out (#8109): `MOCK_OWN_SERVICE_SKIP=1` adds the Persona-managed DeepSeek (`own_service: skip`) and signs the MacBook's Claude Code in: New Agent's list on the MacBook leaves it out and says why in `unavailable` (`launcher_own_service`, the hub's sentence in the request's language), the server and the Mac Studio list it. iOS: `NewAgentUnavailableUITests` (`TEST_RUNNER_PERSONA_OWN_SERVICE_HUB`), or `-showNewChat YES -newChat.machine macbook -openLauncherPicker YES` by hand. `MOCK_OWN_SERVICE_SIGNED_IN=server` (`scripts/mock/own_service_signed_in_mock.py`, with `MOCK_MODEL_DEFAULTS=1`) signs in the server's instead, so the main chat's new-conversation model menu lists DeepSeek under Unavailable here, which `StarterModelMenuUITests` then checks (with `TEST_RUNNER_PERSONA_EXPECT_UNAVAILABLE=1` it requires at least one such row) and keeps in its launcher shots.
- MCP forms and links on iOS (#2322, `docs/apple/ios.md` "MCP forms and links"): `MOCK_ELICITATION=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` puts a form and a link on the PR review chat; `GET /mock/hello` returns the last `client_hello`'s `features` / `platform` / `version` and the `X-Persona-Client` of the last `GET /api/v1/interactions`. `TEST_RUNNER_PERSONA_ELICITATION_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/ElicitationCardTests/testFormAndLink` checks that the hello declares the cards with the header's platform and version, the form's order, a bad value blocking Submit, every kind of field in the answer (`GET /mock/resolved`), and the link's Continue waiting for Open Link and the app's link card. Against `MOCK_ELICITATION=unsupported`, `TEST_RUNNER_PERSONA_ELICITATION_UNSUPPORTED_HUB=… -only-testing:PersonaUITests/ElicitationCardTests/testUnsupportedFormDeclinesAndLinkCancels` checks the hand-back note, Decline and Cancel. Answered cards leave the mock: restart it before another run. `TEST_RUNNER_PERSONA_SHOTS=<directory>` and `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save the screens.
- MCP form pushes on iOS (#2433, `docs/apple/ios.md` "Data flow", interaction pushes): against `MOCK_ELICITATION=1`, `TEST_RUNNER_PERSONA_ELICITATION_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/ElicitationPushTests` posts what the hub's push looks like (`-showTestNotification elicitation -showTestNotificationIn <machine>/<session>`, category `INTERACTION_ELICITATION`), taps it from the background and finds the conversation open with the form; then launches once more without `-pairURL` so the app registers for pushes, and reads the registration's `features` from `GET /mock/devices` (it skips that part when the simulator gives no APNs token). Run on a `--profile stock` simulator: it answers the notification question.
- A retired push registration on iOS (#9612): `TEST_RUNNER_PERSONA_PUSH_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/PushReregisterTests` pairs, launches without `-pairURL` so the app registers, retires that registration in the mock (`GET /mock/devices/retire?on=1`: prefs writes answer 409 `push_registration_required` until the next `POST /api/v1/devices`), switches Quiet Hours in Settings › Notifications and expects exactly one more registration and the switch's new state at the mock. It skips when the simulator gives no APNs token. Run on a `--profile stock` simulator.
- The push-health notice outside Settings (#9612 item 4): `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/PushHealthNoticeUITests` uses `-showPushHealth unreachable` and `direct`, so no APNs token is needed. It checks the main-screen notice, healthy-state silence, plain language, the single action into Settings › Notifications and the ✕ (#12319: remembered on the next launch, shown again for another cause or after a recovery; launches pass `-pushNotice.dismissed {}` to start with none closed), then captures light and dark at default text and the largest accessibility size. `TEST_RUNNER_PERSONA_SHOTS=<directory>` saves those PNGs outside the repository. `PersonaTests/PushNoticeDismissalTests` covers when a closed notice comes back, `PersonaTests/PushHealthTests` the confirmed-missing-route state and `PersonaTests/PushRegistrarTests` the foreground permission refresh.
- Persona's conversation's tasks in the @ list: `MOCK_TASKS=1 MOCK_TASKS_DOCK=mentions PORT=<dedicated port> python3 scripts/mock/mock_hub.py` gives the main conversation forty-six tasks (forty open, six finished, their Agents the mock's own sessions). `TEST_RUNNER_PERSONA_MENTION_TASKS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/TaskMentionMenuTests` checks the compact list (at most about six rows and 40% of the page, over the composer, clear of the header), its ranking, the count row, scrolling inside, a typed word finding a finished task, a pick routing the message, and every way it closes; `TEST_RUNNER_PERSONA_HARDWARE_KEYS=1` adds Escape, ↓ and Return. `TEST_RUNNER_PERSONA_SHOTS=<dir>` with `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` saves `task-mention-*` screenshots. The ranking itself is `PersonaTests/TaskMentionTests`.
- The composer's @ list (#2319, workspaces #2599; `docs/apple/ios.md` "Typing @ offers files, folders, workspaces and sessions"): `MOCK_MENTIONS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` has the review agent (`macbook/a1f3c2d4-0000-4000-8000-000000000006`) read `README.md` and `WeatherWidget/Provider.swift` in calls the hub leaves unfolded, so they are that chat's files; its folder is the mock's file tree. The same mock serves four workspaces, including `weather-app` on `macbook` at `/Users/me/code/weather-app` on `main`. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/MentionMenuTests` checks the rows and their order, filtering, an e-mail address opening nothing, browsing `@Sources/` and picking a folder and then a file, a session quoted and sent with the message, the + menu's @, and a new conversation's workspaces before sessions. It also picks `weather-app` in Persona's main and non-main conversations and a new conversation, then reads `/mock/sent` for a leading `kind="workspace"` block with the raw `machine`, `cwd` and `branch`; an Agent chat has no workspace rows. `PersonaTests/MentionMenuTests` covers matching/ranking/deduplication, the eight-row cap, one read per opening, 404/503 fallback, and XML/Codable attribute round trips. `TEST_RUNNER_PERSONA_SHOTS=<directory>` and `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save the screenshots (iPhone and iPad); `-openMentionMenu YES` opens the list by hand. The mock records the client-authored tag but does not perform the real manager's workspace expansion.
- New Agent's attachments (#2321, `docs/apple/ios.md` "Attachments in New Agent"): `MOCK_UPLOAD_KBPS=96 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` makes an upload take half a minute. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/NewAgentAttachmentsTests` attaches with `-openNewAgentAttachments` (a simulator's photo and file pickers can't be driven) and checks Start Chat waiting for the upload, the add menu, the first message's photo and path (`GET /mock/sent`; `/mock/uploads` also names each upload's computer), another computer taking the files out with its note, a Codex launcher refusing a photo, and a to-do handoff keeping its context block first. With `MOCK_OMP=1` too, the mock lists an `omp` launcher and `testOmpStartsWithItsFirstMessageAndNoOptions` checks that omp gets no Permissions & Thinking and no attachments, and that its start carries the first message and no mode, effort, model or `async` (`docs/integrations/omp.md` "Starting from the apps"); without it that test skips. `TEST_RUNNER_PERSONA_SHOTS=<directory>` and `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save the screenshots; switch the simulator's appearance with `simctl ui`.
- Load that queues while CPU stays moderate (#12519, `docs/server/machines.md` ("What load counts")): `MOCK_LOAD_QUEUE=<id>[,<id>…] PORT=<dedicated port> python3 scripts/mock/mock_hub.py` gives those machines about 1.4 per core of load at about 40 % CPU, the case where load reads as a wrong number: the card says "Load 1.4 per core" under CPU with a High load chip, the machine page the raw value with the per-core figure under it, and both pages say what load counts under their numbers. `-tab settings -openMachines YES` (`-openMachinesFootnote YES` at the page's foot; with `-openMachineDetail <id>` that machine's page, and `-openMachineMonitor top|load` scrolled to its Monitor or to the definition under the charts) opens them for light and dark screenshots; the web's Machines page and the load alert sheet read the same mock.
- An offline machine beside an online one (#11283): `MOCK_OFFLINE_MACHINES=<id>[,<id>…] PORT=<dedicated port> python3 scripts/mock/mock_hub.py` takes those machines offline and keeps what they run (`studio` offline beside the online MacBook, both macOS; `server`, the assistant's own computer, turns the persona's face offline). `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/OfflineFaceShotsTests` holds the face offline (`-showPersonaState offline`), folds the sidebar column where there is one so the top bar shows the face, and saves `offline-face-<device>-<appearance>.png` to `TEST_RUNNER_PERSONA_SHOTS` (`…_SHOTS_DEVICE`, `…_SHOTS_APPEARANCE`; on the open iPhone Duo `TEST_RUNNER_PERSONA_SHOTS_EXTERNAL=1` has the host take it with `simctl io … screenshot` when the test names it in `<dir>/want`). `PersonaTests/OfflineFaceEdgeTests` keeps the dark offline face's edge as clear as the online one's.
- Recent setups in New Agent (#2134, `docs/apple/ios.md` "Recent setups in New Agent"): `MOCK_MACHINES=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_RECENTS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/RecentSetupsUITests` starts three Agents through the form (MacBook in Allow Everything with a model, Codex on Mac Studio, the lab machine after `POST …/machines/lab/reconnect`; `/mock/reset` takes it offline again), reopens New Agent and checks the three cards (the offline one not pickable), a machine card restoring its model, two cards filling every field with nothing started (`GET /mock/started`), Remove from Recent and Clear Recent Setups. `TEST_RUNNER_PERSONA_SHOTS=<directory>` and `TEST_RUNNER_PERSONA_RECENTS_APPEARANCE=light|dark` save the screens; switch the simulator's appearance with `simctl ui`.
- Away recap in message flow (#1360): `MOCK_RECAP_LONG=1` adds eight turns before "Review PR #42 changes", taller than one screen, ending in a recap. `TEST_RUNNER_PERSONA_MOCK_HUB=<address> xcodebuild test … -only-testing:PersonaUITests/RecapInFlowTests` checks expanded recap between reply/input, scrolling away, tap-to-collapse, remaining closed after reopening (`-openRecapsFresh YES` forgets closures). `TEST_RUNNER_PERSONA_SHOTS=<directory>` and `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save expanded/collapsed × bottom/scrolled-up, four shots. `MOCK_RECAPS=1` keeps the earlier two as small bars when three are folded to one line.
- Truncated output: `-openSession macbook/a1f3c2d4-0000-4000-8000-000000000002 -openAllWork YES -showFullOutput card` (expand Run card,
  "Truncated, view full output") or `sheet` (open full-output sheet, mock `/items/{id}/full` returns it).
- Stable content when scrolling up (`ChatView` freeze): `MOCK_STREAM=1` adds a step/reply every 2 seconds after opening first session, 12 times;
  `-openSession macbook/a1f3c2d4-0000-4000-8000-000000000001 -openAllWork YES -showFreezeProbe YES` scrolls up and logs the middle row's position every 2 seconds,
  in App container `Documents/freeze.txt` (`xcrun simctl get_app_container $SIM <bundle id> data`); final `RESULT:` should be 0pt movement.
- The running work line naming its step (#2987, `WorkNow` in `docs/apple/ios.md`): `MOCK_LIVE_STEP=bash|command|reads|parallel|thinking|thinking-folded` puts the weather-widget chat a minute into a new turn whose newest step is still going; `-openSession macbook/a1f3c2d4-0000-4000-8000-000000000001` shows the folded line. `bash` a command Claude described (its description alone, cut at its end), `command` a long command with no description (cut in its middle, the clock whole), `reads` three files read at once ("Reading 3 files"), `parallel` a search with two reads beside it ("+2"), `thinking` a thought after the calls came back, pushed `MOCK_LIVE_STEP_PUSH` seconds (default 3) after the chat's latest page (a page folds finished work, a push never is); `thinking-folded` has that thought in the page from the start, inside the fold (`fold.latest_thinking`).
- New Persona chat (#511): mock pushes session list immediately, transcript starts empty, first sentence appears/pushes after `MOCK_ASSISTANT_TRANSCRIPT_SECONDS` (default 1).
  After sending, chat retains that sentence (never "No messages yet"), selects new sidebar chat with Working spinner. `MOCK_ASSISTANT_START_SECONDS=<seconds>` delays POST;
  inspect bubble and "Persona is getting ready…" while waiting. Covered by `scripts/mock/test_assistant_mock.py`.
- A new chat's first message whose start failed (#1368): `GET /mock/start-fail?n=<count>&code=<code>&delay=<seconds>` cuts the next n starts off (`502`, default `assistant_in_doubt`, delivered unknown) and delays every start by `delay`; `n=0&delay=0` puts it back. UI suite `FirstMessageFailedTests` (`TEST_RUNNER_PERSONA_MOCK_HUB`, screenshots in `PERSONA_SHOTS`, `PERSONA_SHOTS_SUFFIX` appended): failed bubble, its menu, Resend spinning up and opening the conversation once, Delete back to an empty welcome.
- Lark multi-account (#1321): `MOCK_LARK_ACCOUNTS=1` adds "Me", "Work account", one signed-out account to `/api/v1/lark/accounts`; `ol_account=2` reads Work chats, top Inbox item is from Work. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>` runs `LarkAccountsFlowTests` (Messages account switch, Work chat, Settings › Lark accounts; `PERSONA_SHOTS`); web: `scripts/test/web_lark_accounts_e2e.py <web URL> [--shots <directory>]` (usage at top).
- Lark encrypted messages (#689, #1664): `MOCK_LARK_NATIVE_OLK=1`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>` runs `LarkNativeEncryptionFlowTests` (Messages › Design review, choose external display, unlock/send/retry; Inbox can't send encrypted drafts as plain messages; no Save Password after unlock). `PERSONA_SHOTS` stores in an untracked directory outside the repository. Multi-account's second account pins "Quarterly planning", shelf-only (`feishu-pin-w1`), absent from list (#1342).
- Messaging sources (`messaging` extension point, #2138): `MOCK_MESSAGING=1`, `GET /api/v1/messaging` lists `lark` (extension `larkext`); `/api/v1/messaging/lark/…` follows `docs/extensions/extension-messaging.md`. `scripts/mock/lark_messaging.py` reads mock `/api/v1/lark/…` and converts, applying extension display rules for encrypted external/unlocked display, recall/edit history. Settings is full extension UI `POST /api/v1/extensions/larkext/-/ui/display`; hello/health add `messaging` feature, and every `{type: lark}` push also emits `{type: messaging}`. Can combine other fixtures (`MOCK_LARK=1`, `MOCK_LARK_TRAINER=1`, `MOCK_LARK_NATIVE_OLK=1`…). `python3 scripts/mock/test_lark_messaging.py` verifies schemas and processing.
- Hub without Lark gateway extension (#1530): default features include extension-provided `lark`, `lark_moments`; `MOCK_NO_LARK=1` removes them and `lark_attachments`, all `/api/v1/lark/…` return 404, no Lark connector. Messages, Settings › Connectors › Lark, translation's Lark chat option vanish; Lark docs/Moments links open as regular web pages.
- Lark /agent context (#876): `MOCK_LARK_AGENT=1` turns the "Schedule Friday…" request into Lark /agent (instructions + 7 context items in `<persona-context>`, only request outside). `-openSession server/b2e4d6f8-0000-4000-8000-000000000003`, `-showContexts YES` expands context group and first item.
- A Claude Code run outside Persona's terminals waiting on a dialog only its computer can answer (#5889): `MOCK_OUTSIDE_ASK=1` adds a Mac Studio session with `source_kind` `claude_cli`, `terminal: false`, the hub's `attention_reason` and an open AskUserQuestion; the Agents tab's Needs You shows its Waiting on Your Computer row and `-openSession studio/c1a0de00-bbbb-4000-8000-00000000000b` the note with the question's options.
- Conversations an extension opened (#3758): `MOCK_AUTO_CONVERSATIONS=1 MOCK_EXTERNAL=1` gives the Lark /agent auto chat (`-openAssistant server/b2e4d6f8-0000-4000-8000-000000000308`) a first message of context blocks and a request, and adds one opened by another extension (`…000000000310`, origin `extension`). Their rows carry the source mark and their first message "From Lark /agent" / "From an extension". UI suite `ExternalConversationsTests` (`TEST_RUNNER_PERSONA_EXTERNAL_HUB`, screenshots in `PERSONA_SHOTS`). With `MOCK_EXTENSIONS=1 MOCK_OPENER_ICONS=1` too (#10358), the two extensions that opened them are installed with icons on the hub's icon route (`larkext` as a made-up third-party "Chat Bridge" that reuses `lark.agent`, `example-ext` as "Example Docs"), so the apps draw and name the opener; `testTheOpenersIconAndName` checks it with `TEST_RUNNER_PERSONA_OPENER_NAME="Chat Bridge"`, and without the flag that the origin's mark and words stay (light and dark, default and largest text size, `PERSONA_SHOTS_SUFFIX` naming the run).
- Background supervisor (#4927, #5082): `MOCK_BACKGROUND_SUPERVISOR=1` adds the built-in conversation (origin `task`, no `origin_ref`) and names it in `GET /api/v1/assistant` (`background_supervisor`); with `MOCK_TASKS=1` the reviews in the main chat's feed carry `by: "background"` (with `MOCK_TASKS_REPORTS=1` an accepted one and a rework, else one accepted). Without the flag the mock still has the switch (`main_supervises_own_tasks`, saved by `PUT`) and answers `GET/PATCH /api/v1/model-config/purposes/assistant.supervise` (never in the catalog); `MOCK_LEGACY_HUB` has neither. `python3 -I scripts/mock/test_background_supervisor_mock.py` checks it; the web's check and screenshots are `web/e2e/background-supervisor.mjs` (`docs/web/web.md`).
- Availability follow-ups for the clients (#5802 to #5804, #5806): `MOCK_RULE_SUGGESTIONS=1` attaches a suggested standing rule to the PR check's decision (`ask.suggestion`, with `MOCK_TODO_ASKS=1`), to the network tests' question card (`interaction.suggestion`) and, with `MOCK_TASKS=1`, to the open plan (`plans[…].suggestion`, filled in where the plan is read), and answers `POST /api/v1/assistant/rule-suggestions/{id}/always` and `…/not-now` once (then 404, as for an id it never offered); `MOCK_ASK_HELD=1` holds the PR check's decision for the briefing (`ask.for_briefing`, with `MOCK_TODO_ASKS=1`); `MOCK_TODO_ASK_LONG=1` gives that decision a question and a recommendation of several lines and 12 hours of waiting, for checking the Needs you tray's decision card with long text (with `MOCK_TODO_ASKS=1`); `MOCK_BRIEF_SETUP=1` adds the recommended-setup lines to the morning briefing's `brief` item (with `MOCK_TASKS=1`); `MOCK_SUPERVISE_LISTED=1` lists `assistant.supervise` in `GET /api/v1/model-config` as the last built-in purpose and gives the built-in purposes a `description`. Without the flags none of the fields is sent. `python3 -I scripts/mock/test_availability_followups_mock.py` checks them. Always on the decision's suggestion also makes a grant that `GET /api/v1/assistant/standing-authorizations` lists and `DELETE …/{id}` revokes (only with this flag; the web's Settings › Assistant profile reads it). `GET /mock/reset` offers the answered suggestions again and takes back what Always made. The web's check and screenshots are `web/e2e/rule-suggestions.mjs` (`docs/web/web.md`). The suggestion on the question card and the setup lines are in the hub's own English words (`server/internal/i18n/locales/en/assistant-rule_suggest.json`, `assistant-setup_suggest.json`), so a screenshot shows what a real hub's line looks like next to the app's own sentence. iOS: `AvailabilityFollowupsUITests` (`MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1 MOCK_BRIEF_SETUP=1 MOCK_RULE_SUGGESTIONS=1`, `TEST_RUNNER_PERSONA_MOCK_HUB`; `TEST_RUNNER_PERSONA_SHOTS` / `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE` save the setup lines and the plan's line).
- Persona sidebar: `MOCK_ASSISTANT_SIDEBAR=1` adds 36 Recent chats (above displayed 30, showing View All); first three Needs you (blue dot), unread (green dot), Working (spinner).
- Follow latest (`ChatFollowTests`, `MOCK_LONG_HISTORY=1`): long chat opens at bottom; new replies follow when already there (Persona replies first stream via `delta`); scrolling up shows "Back to latest",
  replies don't pull you down; tapping returns to bottom and resumes following. Agent opens tested normally, Unread (`-showAsUnread YES`), saved position (`-chat.read.<session> <row id>`), and cold-start with disk cache far from end (mock `/mock/paging?on=1` mimics hub pagination, `/mock/delay?s=3` shows cache first, #597; `/mock/reset` disables both).
  `GET /mock/say?text=…&user=…&stream=1` pushes replies to all open chats. App `-showScrollState YES` reports list state via accessibility
  `chat.scrollState`: bottom / follows / frozen / arrow / newestShown / withheld… (`visible` draws it). XCUITest misreads inverted-list row positions.
  `testRealHubChats` captures real-hub before/after (`TEST_RUNNER_PERSONA_REAL_PAIR`, etc., skip if absent; only own sessions, opening marks read).
- Half-written Markdown in a streaming reply (#2916, `docs/apple/ios.md` "Streaming"): `GET /mock/say?preset=repair&stream=1&steps=1&ms=0&upto=<n>`
  streams that reply into every open chat only to its first n characters and leaves it open there (no transcript line), so a moment can be
  photographed for as long as needed; the same without `upto` writes it. With the preset as written, `upto` 175 is inside a numbered list
  item's code fence, 277 a table's header row just ended, 333 a half-written row, 443 an open `**` with half a link in it, 524 inside a
  Mermaid code block. Try it in a short Assistant chat with `-tab assistant -openAssistant server/b2e4d6f8-0000-4000-8000-000000000002`.
- Terminal stream: `MOCK_TERMINAL_STREAM=1` (hello `terminal_stream`) sends a fake Claude full frame after subscription, then one frame/second advancing spinner;
  `MOCK_TERMINAL_FIXTURE=apple/PersonaTests/Fixtures/terminal-observe.jsonl` replays real herdr frames (colors, boxed Chinese, emoji, links, 200-character line).
  `-openPane terminal`, `-terminalWrap NO` disables wrapping, `-terminalPages 1` loads one page (mock `/screen/before` gives colored history).
- Full herdr UI (web, `docs/integrations/terminal.md` section 24): `MOCK_TERMINAL_FULL=1` (hello `herdr_client`, `herdr_open` supplies fake sidebar/tab strip/two panes, single column when narrow; Ctrl+Y emits OSC 52; `GET /mock/herdr_client` inspects received `herdr_*`).
- Full-UI focus sync (web, `docs/integrations/terminal.md` section 28): the same mock advertises `herdr_focus` (`MOCK_TERMINAL_FULL_NOFOCUS=1` removes for old hub); page `herdr_focus` echoes with `persona`. `GET /mock/herdr_focus?pane=w1:p2[&session=<id>&source=client|persona|other&mine=1|0&view=<id>]` moves focus like node notifications. `scripts/test/web_herdr_focus_e2e.py` (usage at top, two mocks/two pages). Playwright sync API dispatches page events only during its calls: use `page.wait_for_timeout`, not `time.sleep`.
  `MOCK_TERMINAL_FULL_EXEC="herdr session attach <temporary session>"` runs real client in PTY (only your own temporary session), `MOCK_TERMINAL_FULL_END_AFTER=<seconds>` ends view later, `MOCK_TERMINAL_FULL_REFUSE=forbidden|unsupported|too_many` refuses.
  E2E `scripts/test/web_herdr_full_e2e.py` (four mocks/four Vites, usage at top), real herdr `scripts/test/web_herdr_full_live.py`; full-UI herdr/Persona conflicts (right-click, Ctrl+B, mouse, paste/drop, #2700): `scripts/test/web_herdr_full_conflicts_e2e.py` (one mock/one Vite, usage at top), live temporary session `scripts/test/web_herdr_full_conflicts_live.py`; Go live: `PERSONA_LIVE_FULL_SESSION=<temporary session> go test -tags herdrlive -run 'TestLiveFullClient|TestLiveFocusPane' ./internal/herdr/`.
- Standalone terminal (web, `docs/integrations/terminal.md` section 19): `MOCK_TERMINAL_PANES=1` (hello `terminal_panes`, `GET/POST /api/v1/machines/{mid}/panes` returns fake spaces/tabs/panes; `pane:` opens fake zsh; `panes/agent` in a listed shell adds an idle session bound to it and answers its id, which `/mock/reset` removes).
- Phone terminal takeover: `MOCK_TERMINAL_CONTROL=1` (hello `terminal_control`, fake Claude arranged to App columns × rows, typed text in input,
  `GET /mock/terminal_input` inspects bytes); `MOCK_TERMINAL_BUSY=1` shows "Another program on the computer is using this terminal"; `-terminalSize phone|mirror` selects mode.
  `TerminalTypingTests/testDrivingTheTerminalSendsItsBytes` needs this mock; other terminal UI tests fix `-terminalSize mirror`.
- Attending a meeting (#2981, `docs/assistant/meeting-minutes.md` "Attending a meeting"): `PORT=<dedicated port> python3 scripts/mock/mock_hub.py` lists `meeting_attendance`, has `meeting_attendance_default` in `GET /api/v1/assistant` (`MOCK_MEETING_ATTENDANCE_DEFAULT=listener` starts there; a bad value is 400, an answer-only device 403), takes `attendance` / `attending_session` on uploads (the `200` says the role in effect and `attendance_problem`; `detail.meta` has both) and answers `POST`/`GET …/live` and `POST …/ask` with the contract's errors in its order. The attending session takes every live line at once, and a question gets a made-up answer at once (`speak` for a participant, a heard question from the live lines of the 45 s before `at`, the same answer for the same `id`). `POST /mock/meeting_attendance` with `{"feed": "busy"|"unavailable"|"not_allowed", "answer": "slow"|"fail", "answer_seconds": 3, "kb_read_only": true}` changes that (only the keys sent; `"ok"` puts one back), and `GET /mock/meeting_attendance` shows every recording's role, live log and asks; `POST /mock/recording_minutes` forgets them with the recordings. `MOCK_NO_MEETING_ATTENDANCE=1` is a hub without it (no feature or setting; `…/live` and `…/ask` are 404 without `recording_not_found`). `python3 scripts/mock/test_meeting_attendance_mock.py` checks it.
- Meeting minutes as to-dos (#4062, `docs/apple/recording.md` "Minutes"): `MOCK_RECORDING_MINUTES=ready PORT=<dedicated port> python3 scripts/mock/mock_hub.py` gives a meeting's minutes a `version` and action ids, makes to-dos from `POST …/minutes/todos` (`409 minutes_stale` for an old version), keeps the minutes shown while `POST …/minutes` writes the next version (3 s), and `POST /mock/recording_minutes_rewrite {"id"}` writes it at once. `python3 scripts/mock/test_recording_minutes_todos_mock.py` checks it. The summary card (#6563, `docs/assistant/meeting-minutes.md` "Summary card (#6563)"): `MOCK_RECORDING_MINUTES_SHAPE=legacy|overview|malformed` (default `legacy`; `POST /mock/recording_minutes {"mode": "ready", "shape": "overview"}` switches it with the fresh start, a body without `shape` goes back to the variable's, any other value is `400` and changes nothing) picks the minutes' shape. `legacy` has no `overview`. `overview` cleans every text as the hub does (no `**`, one line, at most 400 characters with a cut's "…"; a sentence left without words is no item, in every shape), makes every sentence that neither decides, assigns nor leaves something open a point and adds `overview` from the same points and decisions, one bullet each: a topic per transcript minute, titled by the subject its first line names before a colon (`Export: …`, `导出：…`) or else its first words (more than 12 minutes share topics), icons in the contract's order, two groups (the meeting's halves) from 4 topics, the first number or 完成 / done in `strong`, the first 4 decisions as the conclusions and the first sentence as the headline. `malformed` keeps the legacy minutes and adds an `overview` that the contract's "Clients" rules clean down to nothing (members that are no objects, topics without a title or bullets, bullets without words). Every shape has `language` and the hub's `markdown` (the legacy layout byte for byte, or the summary card's with no checkboxes), and action ids, confirmation and `409 minutes_stale` are the same in each. `python3 scripts/mock/test_recording_minutes_overview_mock.py` checks it, and the mock's Markdown and a client's reading of every case of the shared fixture `spec/fixtures/minutes-overview/cases.json`; `MOCK_RECORDING_MINUTES_SHAPE=overview` runs the other minutes suites on the summary card's minutes. `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>` runs `MeetingRecordingUITests/testMinutesActionsBecomeTodosAndRegenerate`: Add to To-Dos, Added, Add All and Regenerate → Updating, in light and dark and at the largest text (`TEST_RUNNER_PERSONA_SHOTS` keeps `meeting-<look>-minutes-*.png`). The same hub runs `testMinutesTimeInTheAppsDateStyle` (#4875): the minutes' time from their `start` / `end` in the app's date style, in Chinese and Japanese, light and dark (`meeting-<look>-minutes-when-<language>.png`).
- Meeting conversation (#3862, `docs/assistant/meeting-minutes.md` "Phase 1: the meeting conversation"): the same mock also lists `meeting_conversation`. An upload with `room` makes a room meeting (its `200` carries `room`, at least `{"state": "none"}`; the top-level `attendance` / `attending_session` are ignored beside it, and `private` is taken only while there is no mark); while it attends, its room conversation (an assistant conversation, origin `meeting`, the header first) comes up a moment after the upload, each `POST …/live` with new lines is a batch to it, and `…/ask` goes to it (`via`, `heard`, `spoken`; a made-up reply in the room). Earlier meetings are an answer's material only once marked `private: false`, and the next batch tells the room what the material answered. The first upload with `ended_at` and `complete` sends the end batch and turns the room `ended` (`409 meeting_ended` for asks and for messages into it). `PUT …/private`, `POST …/just-me` (to the main chat) and `POST …/followup` (a conversation of origin `meeting_followup` seeded with the meeting) answer in the contract's order, Just me and the follow-up behind the hub's operation receipts keyed by the body's `id`; `GET …/live` has `revs` and takes `parts`, `detail.meta` has `private`, `room` and `followup`, and a content-free `meeting_live` event goes out at most once a second per recording. `/mock/recording_trim` deletes the room. `POST /mock/meeting_conversation` with `{"room": "slow"|"unavailable", "problem": "node_too_old", "room_seconds": 2, "end_seconds": 180}` changes how rooms come up and how long an upload with `ended_at` alone waits for the end; `GET` shows every meeting's state. `MOCK_NO_MEETING_CONVERSATION=1` is a manager without it (no feature, `room` and `private` ignored, the three routes 404 without a code). `python3 scripts/mock/test_meeting_conversation_mock.py` checks it.
- Meeting live view (#3862, `docs/assistant/meeting-minutes.md` "Phase 2: live view"): beside `meeting_conversation` the same mock lists `meeting_live_view`. `GET …/live?from=<n>` has `lines` (`{n, start, end, text}` from position `n`, at most 500, `more: true` while there are more; no `lines` without `from`, `400` for a `from` that is not a non-negative integer), and every `GET …/live` has `topics` (`[]` before the first) with `topics_at` once they were set. Each batch writes its lines at their clock time (`[HH:MM]`, the upload's `started_at` plus the line's start in the assistant's time zone, as the hub's batches do) and shows the room the topics so far after them in the same context block (`Topics so far:`, then `- state: title` rows), and after a batch with lines the room sets made-up topics from them with a `meeting_topics_set` call in its conversation: the current topic turns `done`, the batch's first line becomes the `current` one and the open ones stay (`Next steps` at first; Chinese for a `zh` recording). `lines` (the live log's length) and `topics` move in `meeting_live` and in `revs` (`?parts=lines` with `from` for the lines, `?parts=topics`), and `/mock/recording_trim` empties the topics. `POST /mock/meeting_live_view` with `{"on": false}` turns the feature off (from the app's next `hello`); `GET` shows every recording's topics. `POST /mock/meeting_topics` with `{"id", "topics"}` is the room calling the tool with those topics (the tool's limits: `400` naming the one broken). `MOCK_NO_MEETING_LIVE_VIEW=1` is a manager without it (no feature, `from` ignored, no `lines` or `topics`). `python3 scripts/mock/test_meeting_live_view_mock.py` checks it.
- Meeting highlights (#3862, `docs/assistant/meeting-minutes.md` "Phase 2b: highlights"): beside `meeting_live_view` the same mock lists `meeting_highlights`. Every `GET …/live` has `highlights` (`[{text, at, end}]`, at most 4, the earliest `at` first; `[]` before the first) with `highlights_at` once they were set; the `200` of `POST …/live` carries neither. Each batch shows the room the highlights so far after the topics in the lines' block (`Highlights so far: none yet.` before the first, then `- [HH:MM] text` rows, never a line starting with `[`, which the apps read as a line of the meeting), and after a batch with lines the room makes a `meeting_highlights_set` call after its `meeting_topics_set` one: the batch's last line becomes a highlight (its words without the speaker's `Name:`, a question as `Open: …`, in Chinese for a `zh` recording, cut to 40 characters) at its minute and the others stay word for word, at most 4 (the earliest go first); a point that is one already sends the list again as it is, and there is no call when the resolved list would not change (a kept minute that gained lines gets the later `end`, which is a change). As on the hub, a `said_at` is the `H:MM` or `HH:MM` of a batch line (hours 0 to 23) in the assistant's time zone at the time of the call: its minute's lines are those with text whose start falls in it (`at` the earliest start, `end` the latest end; placeholders never count; a minute the clock shows twice is its first). The call is checked whole first, then refused on a read-only knowledge base (`kb_read_only`), then each minute resolved, and a refusal is the hub's words. A room started while the feature was off keeps the tools it started with: its batches show no highlights, it makes none, and its call is `unknown tool meeting_highlights_set`. `highlights` moves in `meeting_live` and in `revs` (`?parts=highlights`; `?parts=topics` stays the topics only), and `/mock/recording_trim` empties them (their revision 0 again, no event); the follow-up's seed lists them after the topics, as the hub's (`- [m:ss] text`, each at its place in the transcript). `POST /mock/meeting_highlights` with `{"on": false}` turns the feature off and `{"on": true}` on again (apps see it from their next `hello`, and only rooms that start while it is on get the tool; `/mock/recording_minutes` keeps the switch, so a UI test sets it in its setUp and tearDown), and `{"id", "highlights": [{"text", "said_at"}]}` is the room calling the tool with that list (`400` with the tool's refusal, `404` for an unknown id or with the feature off, else `200` with `highlights` and `highlights_at`); for a test an item may give `"at"` (seconds) instead of `"said_at"`, which names the minute of the line with text that starts last at or before it (the call in the room carries that `said_at`). `GET` shows whether it is on and every recording's highlights. `MOCK_NO_MEETING_HIGHLIGHTS=1` is a manager without it (no feature, and `GET …/live` as phase 2 has it: no `highlights`, no revision, no part). `python3 scripts/mock/test_meeting_highlights_mock.py` checks it.
- Meeting photos (#3862, `docs/assistant/meeting-minutes.md` "Phase 3: photos"): beside `meeting_conversation` the same mock lists `meeting_photos` and answers `POST …/photos`, `GET …/photos`, `GET …/photos/{n}` (the image) and `DELETE …/photos/{n}` with the contract's limits and errors in its order (1 MiB decoded, 4096 px on the long side, `text` 8000 and `caption` 200 characters, the same `id` returns the stored photo and another body under it is `409 op_id_reused`, a deleted photo's `id` is `410 photo_deleted`, `413 photos_full` at 50, `409 transcript_expired` once trimmed, `404 photo_not_found`; deleting a photo already deleted answers `{"deleted": false}`). A photo of a meeting whose room attends goes into the room (once it is `ready`, when it is still coming up; the image and a line from the meeting, both with `client_msg_id` `photo-<id>`; `forwarded: true`), and the room's `note` arrives a moment later as a `meeting_photo_note` call; deleting a forwarded photo sends the room the withdrawn line (`client_msg_id` `photo-withdrawn-<id>`). Minutes cite each photo that has words (`"photo": n`) and are made again when one is added or deleted, `/mock/recording_trim` keeps only the cited photos, the follow-up's seed lists the photos still there (a trimmed recording's has its minutes only), search finds a recording by its photos' words (`photos.md`), and `photos` moves in `meeting_live` and in `GET …/live`'s `revs` (`?parts=photos`). `POST /mock/meeting_photos` with `{"note": "none", "note_seconds": 1, "on": false}` leaves photos without a note, changes how long the note takes, or turns the feature off; `GET` shows every recording's photos. `MOCK_NO_MEETING_PHOTOS=1` is a manager without it (no feature, the routes 404 without a code). `python3 scripts/mock/test_meeting_photos_mock.py` checks it.
- **Meeting transcription (#3862, phase 5)**: the mock advertises `meeting_transcription` only beside `meeting_conversation` and `meeting_live_view`. This is a scripted fixture for the meeting page and start sheet, not a speech recognizer; silence works as test audio and no service is contacted.
  - `GET /api/v1/assistant` returns `meeting_transcription_default` (`device`; `MOCK_MEETING_TRANSCRIPTION_DEFAULT=hub` overrides it), `meeting_glossary` (`[]`), `meeting_transcription_extension` (`""`, or the installed `voice/gpt-live` contribution), and read-only `meeting_transcription_ready` (`MOCK_MEETING_TRANSCRIPTION_READY=0` starts unavailable). `PUT` validates mode, glossary and contribution, requires full credentials, and ignores readiness writes.
  - Uploads accept `transcription` and `timeline`; every meeting upload's `200` names the effective mode, with `transcription_problem: unavailable` when hub mode could not be chosen. The first named mode stays fixed. Non-meetings requesting hub mode get `device` / `not_meeting`. Timeline roles merge by position (latest wins); speaking spans are `{"start", "end", "text"?}` objects (the text cut at 4000 bytes) and merge when they overlap or touch, their texts joined in time order (a span received again counts once); an invalid timeline (a span as a `[from, to]` pair included) is ignored whole.
  - `GET /api/v1/recordings/{id}/audio` upgrades to a WebSocket. Caller and manager refusals are HTTP `403` / `503`; recording refusals are the first fatal `error` frame after upgrade. Send `start` with `at` and `timeline`, wait for `ready {from, gaps, next}`, then send PCM16 LE mono at 16 kHz, at most 64 KiB per frame (a text frame at most 8.5 MiB). `seek`, `role`, `speaking` (on with the answer's `text`) and `end` work on the recording clock; a second socket replaces the first with `replaced`. `ack` comes every five seconds of received audio and on `end`. Per four seconds of audio, growing `interim` captions become one made-up Chinese/English or English `line`, unchanged by the recording's language. Speaking spans hold back the sentences after they began, then mark Persona's echo by the hub's rule (a line overlapping the span widened by 0.5 s whose words are 60% of the answer's character bigrams; a span without text keeps the time rule): an echo sentence stays in the hub's transcript (`detail.segments`, `echo: true`) and never reaches a `line`, the live log or the room, while anything else said during the answer goes out as usual. A `start.timeline` that has the open span closed ends the hold at once, and so does an upload `timeline` once the socket that sent the span's `speaking` on is gone. A span open for 180 seconds of audio is assumed open from then on: what it held and every sentence after it are judged with the answer it carried, no caption goes out, and a late `speaking` off still writes it to the timeline; a `speaking` on at a later time ends the open span there for what it held, and a span open at `end` is judged up to `end.at`. An end the mock assumed is never written to the timeline. Role `off` keeps hub text but emits no live line. `POST …/live` refuses hub meetings with `409 hub_transcribes` after the attendance check. A heard `…/ask` (with `at`) first flushes the scripted sentence the audio is in, cut at `at`, once the audio reaches it, and waits for sentences held for a speaking span; in the fallback it waits for an upload whose segments reach `at` (at most 15 seconds either way).
  - `PUT …/audio?at=<seconds>` fills gaps (whole PCM samples, at most 10 MiB). `GET …/live` and `detail.meta` carry `transcription`; its revision and `?parts=transcription` work, as do `interim` and `?parts=interim`. Content-free `meeting_live` events name the changed parts. After the complete upload, `finishing` waits for the socket to close and gaps to be filled (or the 30-minute deadline), then the scripted final pass takes two seconds; it makes hub text only while the chosen contribution is ready and the upstream works, else it keeps the live sentences, and either way marks what the complete upload's timeline says is Persona's echo (`final` with only echo sentences, `failed` only with none). `detail.segments` use hub text with device text in uncovered spans (`source: hub|device`), echo marks kept; `chars`, the summary and the mock minutes leave Persona's echo out (a meeting of only echo gets none); the held audio spans are then cleared. In the fallback a device segment that is Persona's echo (marked by the phone, or by the rule against the timeline) never joins the live log. The mock does not list `meeting_echo` (nor did it before): a device-mode upload's `echo` marks are kept as sent (left out of `chars` and the minutes), and `spoken` is ignored. The trim keeps transcription mode and state. A fatal upstream error enables device fallback immediately; a disconnected or degraded uplink does so after 30 seconds.
  - `POST /mock/meeting_transcription` changes only the fields supplied: `{"on": true, "ready": true, "upstream": "ok", "fatal": "", "line_seconds": 4, "final_seconds": 2}`. `upstream` also accepts `forbidden`, `busy`, `unavailable`, `failed`, or `no_interim` (the `problem` codes `upstream_forbidden`, `upstream_busy`, `upstream_unavailable`, `upstream_failed`, `no_interim`, #13446); `fatal` injects a fatal error code (empty clears it). A degraded switch shows its `problem` at once; back to `ok`, the standing problem ends (`problem` `null`) only once a hub sentence comes again (a caption, for `no_interim`). `GET` shows the switches and each recording's received frames, byte count, timeline, gaps, held spans, whether a socket is up (`socket`) and transcription state. `POST /mock/recording_minutes` resets recordings and closes their sockets. `MOCK_NO_MEETING_TRANSCRIPTION=1` simulates an older manager: no feature or settings, upload fields ignored, audio routes `404`.
  - A long meeting in the background (#9108): `MeetingBackgroundRecordingUITests` records a real hub-mode room meeting with the
    simulator's microphone (`xcrun simctl privacy <udid> grant microphone <bundle id>` first), sends the app to the background
    for `TEST_RUNNER_PERSONA_LONG_RECORDING_MINUTES` minutes (unset: skipped; 10 or more for a release check) and fails as soon
    as 30 seconds pass without more audio reaching the mock (`GET /mock/meeting_transcription`'s `bytes`), then comes back and
    stops it. It prints a `long-recording:` line per check, to line up with the app's CPU sampled beside it
    (`ps -o %cpu= -p <pid>` of the simulator's `Persona.app/Persona`).
  - Run `python3 scripts/mock/test_meeting_transcription_mock.py` (it also checks the mock's echo rule against `spec/fixtures/meeting-echo`); regress all meeting phases with `python3 -m unittest discover -s scripts/mock -p 'test_meeting_*_mock.py'`.
  - The iPhone: `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>` (a mock with no extra env) runs `MeetingHubTranscriptionUITests`: `-showMeetingSample room-hub` is a room meeting listening in that asked for `hub`, whose recorder's tap gets canned audio, so its upload asks for hub mode with its timeline, its audio socket sends `start`, the role and the audio, the mock's lines reach the app's transcription store (read with `-probes YES` as `probe.meeting-transcription`), and `{"upstream": "failed"}` makes the store fall back to the phone's own lines (`docs/apple/recording.md` "Hub transcription (phase 5)"). The same class checks the UI: the start's Transcription row only while the mock is ready (`{"ready": false}` and `{"on": false}`, the switch behind `MOCK_NO_MEETING_TRANSCRIPTION=1`, take it away), Settings › Meetings saving the default and the glossary (read back from the mock's `GET /api/v1/assistant`), and the meeting page's hub lines, then its fallback notice, with the Lock Screen after each, then after Stop the recording's page saying how it was transcribed; with the highlights (`-showMeetingSample room-hub-highlights`) the hub's lines on the Full Transcript page and the notice on the Highlights card and the transcript. `TEST_RUNNER_PERSONA_SHOTS` keeps `hub-transcription-<appearance>-start|start-row|start-hub|start-not-ready|settings|settings-hub|glossary|page-hub|page-fell-back|lock-hub|lock-fell-back|detail|highlights-transcript-hub|highlights-card-hub|highlights-card-fell-back|highlights-transcript-fell-back.png`; run the start and settings tests again with the simulator at the interface's largest text size, xxxLarge (`xcrun simctl ui <udid> content_size extra-extra-extra-large`; they are interface screens, so not AX5: docs/design/DESIGN_SYSTEM.md "Dynamic Type").
- Voice mode (docs/assistant/voice.md 6.8, #3508): `MOCK_VOICE=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` (`scripts/mock/voice_mock.py`: `/info` at protocol 2 and a scripted socket; a protocol 1 `start` still gets the old Android script; `MOCK_VOICE=setup|p1` for an extension that is not set up / too old; `GET /mock/voice2` shows what the app sent).
  `TEST_RUNNER_PERSONA_VOICE_HUB=http://127.0.0.1:<port>` runs `VoiceModeTests`: four matrix cases shoot eleven `-showVoiceSample <state>` states for Agent / main conversation × standard / AX text (#5904 adds `unprompted`: the line for what the user-speech gate held back, with Send Anyway, `voice-line-anyway`), and `testOpenVoiceWalksTheScript` walks the script with `-openVoice silent`, then the phone icon's fallback (`-showCallFallback YES`) through the background and away from its page and back by its bar (#9887). `testTheBarBackClosesAPictureOverItsConversation` needs the mock started with `MOCK_TURN_IMAGES=many` as well (skipped without): the blog conversation's picture opened full screen over its own voice chat: where the viewer hides the page, the bar over it and its tap closing the viewer, the bar going once the conversation shows; where the page counts as shown under it (iOS 26's zoom presentation: no bar), the viewer closed by its ✕ onto the voice chat's own bar.
  The same hub runs `VoicePickerTests`; its `testTheSpeechGateSwitch` (#5904) opens `-tab settings -openExtension voice`, turns Only Send What I Just Said off and on again, and checks each next call's start through `/mock/voice2` (`speech_gate: false`, then `true`), shooting `picker-<style>-<appearance>-settings-speech-gate-on|off.png`. `GET /mock/voice2?unprompted=1` has the calls going on hand over something nobody asked for (run refused, `unprompted`); the web's `web/e2e/voice.mjs` uses it to shoot `<chat>-<lang>-<theme>-unprompted.png` and click Send anyway.
  `TEST_RUNNER_PERSONA_SHOTS=<dir>` saves screenshots; switch the appearance with `simctl ui <udid> appearance light|dark` (`TEST_RUNNER_PERSONA_VOICE_APPEARANCE` only names the files) and the style with `TEST_RUNNER_PERSONA_UI_STYLE=beautiful`. A simulator's microphone may not work (lessons/voice.md "The iOS voice mode"), which is why the real path uses `silent`.
  The same mock serves the system calls (#9290, `docs/apple/calls.md`): its voice extension lists `hold`, answers `{"type":"hold"}` as the extension does (`link paused`, then `waking` and `live`), and `GET /mock/voice2` keeps each start's `surface` (`"call"` for a system call) and the app's hold frames (`holds`, oldest first). `PersonaUITests/CallScreenTests` shoots every `-showCallSample` state (`call-<state>.png`, the largest text, the app's own text size, the minimised bar, the urgent call's Mute) and walks the real path on the Simulator's stand-in for the system's calls: the main conversation's phone icon (#9887: the one voice entry, `testThePhoneIconIsTheOneVoiceEntry` checks + › More has no voice row), connected, minimised, Home, Settings for 15 s, locked and unlocked, with the mock's audio frames rising throughout, no socket closed, the start saying `surface: "call"`, then End. `testACallFromAnAgentsConversation` does the same from an Agent's conversation (the start's `target` is that session; its title on the call screen and the bar, the bar over the main conversation too, where the phone icon asks "End and Call" naming the Agent's conversation and Cancel keeps the call; `agent-call.json`). `testThePhoneIconIsTheOneVoiceEntry` also shoots each composer's phone icon (`main-composer-phone.png`, `agent-composer-phone.png`) and checks it says Call This Conversation. `testNothingInTheAppEndsTheCall` walks the app with the call on (the bar over the Agents page, an Agent's conversation, the + panel and Settings, the call screen opened over the panel, dictation refused, the phone icon in an Agent's conversation asked "End and Call" and cancelled, a typed line in the main conversation, Home, another app and the lock) and writes the mock's audio count and socket closes at every step to `walk.json`; `testTheAssistantOnTheCallScreen` shoots the assistant in each state; `testTheCallFollowsTheAssistant` needs a mock with `MOCK_PERSONAS=builtin MOCK_LOOK=nwverse` (the frog look) and checks its name and face on the call screen and the bar (skipped without). The three walks (`testACallGoesOnAwayFromTheApp`, `testACallFromAnAgentsConversation`, `testNothingInTheAppEndsTheCall`) record for real, so they need a Mac that lets the Simulator record: an audio input the Simulator may use (lessons/voice.md "The iOS voice mode"). On a Mac without one (a Mac Studio with no microphone attached) the call ends at once on "Something went wrong with the microphone or speaker" and they fail ("no call screen" when it ended before the screen was looked for, else "the call never connected") saying the Simulator cannot record on this Mac: the Mac, not the app (#10553). `testThePhoneIconIsTheOneVoiceEntry` launches with `-showCameraRows YES`, so Take Photo, where its drag starts, is listed without a camera. `PersonaUITests/CallPersonaShortcutTests` runs Call Persona and Talk to Persona from Spotlight with the app in the background, left on Settings or on an Agent's conversation, and once with the microphone refused (no start reaches the mock); the system's answer card ("正在呼叫 Persona", Done) outlives the app and its uninstall and would cover the next suite's top bar (VoiceModeTests' Back tapped it), so the suite taps Done after every test. Both take `TEST_RUNNER_PERSONA_VOICE_HUB` and `TEST_RUNNER_PERSONA_SHOTS`; use a fresh mock and `xcrun simctl uninstall <udid> <bundle id>` before each appearance's run. A fresh install asks for the microphone before a call starts; grant it first with `xcrun simctl privacy <udid> grant microphone <bundle id>` where a run should not see the prompt, before the install (granting it to a running app restarts it under the test), and `grant photos` too: the + panel asks for the photo library, and a prompt left unanswered by a stopped run keeps the scene inactive (no voice probe, no phone icon) until the simulator restarts (the tests tap Allow when it shows, and the refusal test resets it).
  DEBUG switches for calls (all listed in `scripts/release/debug_switches.txt`): `-showCallSample dialing|connecting|connected|muted|held|interrupted|resume|speaker|ended|mutedSpeaker|reconnecting|audioRoute|speaking` (the call screen with no system, audio or hub; `-showCallSampleName`, `-showCallSampleCaption`, `-showCallSampleReason <text>` put long texts in its name, latest words and end reason: `testTheLongTexts` shoots them as `long-<what>[-ax].png`, Call Details opened from the name as `long-details[-ax].png`), `-openOwnerCall YES` (calls Persona once the hub is there; `-openOwnerCallSeconds <n>` hangs up n seconds after it connected), `-showSystemCallService YES` (the Simulator on the real LiveCommunicationKit, which ends every call there with reason 55: `docs/apple/calls.md`), `-showCallFallback YES` (the stand-in refuses every Start, so the phone icon falls back to the voice chat in the app: `VoiceModeTests`), and the existing `-showUrgentCallSample YES` (the answered urgent call's page; `held`: on hold, with Resume; `-showUrgentCallSampleTitle <text>`: its title).
- Meeting voice (#3862, `docs/assistant/meeting-minutes.md` "Phase 4: realtime voice in the meeting"): with `MOCK_VOICE=1` the same mock lists `meeting` in the voice extension's `features` (`/info` and `ready`) and takes meeting calls on its socket (`scripts/mock/voice_meeting_mock.py`). A `start` with `"mode": "meeting"` must be protocol 2 and name a recording whose room is `ready` in the mock's own meeting state, with that room as `target` (the recording id in any case); anything else is the fatal error `not_meeting_room`, and an ordinary protocol 2 `start` bound to a room (origin `meeting`) is the fatal `meeting_room` (both close the socket with 1011). `ready`'s target is the room (`kind: assistant`, `agent_label: Persona`); `echo_cancellation`, `history` and `resume` are logged. Audio frames are counted inside and outside `{"type": "talk", "on": true|false}` spans; after `talk off` with audio in the span the call answers by script (the user's caption partial then final, a run `sending` → `sent` → `working` → `done` whose `voice-<16 hex>` message is the question in the room's thread, the room's answer there and as the call's caption, 24 kHz silence as its audio; Chinese for a `zh` recording), an empty span gets nothing, and a `text` frame gets the same answer from its caption on. A question once the room has ended fails its run with `meeting_ended`. A meeting call never sends `link paused`; talk frames in an ordinary call are ignored. `GET /mock/voice_meeting` shows the meeting calls' starts (the newest as `start`), the refusals, the talk frames and spans, the audio frames inside and outside spans and the questions answered (`?reset=1` forgets them); `?meeting=off` (or `MOCK_VOICE_MEETING=off`) is an extension from before phase 4: no `meeting` feature, and a meeting or room-bound start is an ordinary call. The pace is `MOCK_VOICE_PACE`'s. `python3 scripts/mock/test_meeting_voice_mock.py` checks it.
- Settings › Extensions: `MOCK_EXTENSIONS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py`; `TEST_RUNNER_PERSONA_EXTENSIONS_HUB=http://127.0.0.1:<port>` runs `ExtensionSettingsTests` (list, rejected form, Running after secret), `ExtensionSlotsTests` (Settings home card/entry, usage page, machine section), `ExtensionMotionUITests` (a page drawn again ends on the new values, #37), `ExtensionControlsUITests` (row controls: a switch flips and stays, a confirm cancelled and confirmed, a failure put back, disabled, a slider and a stepper sent; both styles, light and dark, in one run, #827), `ExtensionCodeReviewUITests` (UI version 5's code review on `showcase › snapshots › code-review-v5`: the toolbar, viewed marks and folds, the next open thread, whitespace, hidden lines asked with `context`, a suggestion drawn, a thread to resolve, a comment on picked lines with a suggestion, a rename's similarity; both styles, light and dark; `TEST_RUNNER_PERSONA_REVIEW_BEFORE=1` only takes the screenshots, for an app from before, #827), `ExtensionShowcaseShotsUITests` (screenshots of the showcase pages named in `TEST_RUNNER_PERSONA_SHOWCASE_PAGES`, e.g. `styles,grid`, in both styles, light and dark, top and scrolled, tagged `TEST_RUNNER_PERSONA_SHOWCASE_TAG`; checks only that each opens, so it also runs against an app from before a change, #827), `ExtensionRowActionsUITests` (`showcase › row-actions`: a long press's menu, the swipe's actions, the destructive one asking first; skipped with `TEST_RUNNER_PERSONA_SHOWCASE_TAG=before`, #827).
- Secret references and the hand-off card (#3962, `docs/extensions/secret-providers.md`): `MOCK_EXTENSIONS=1 MOCK_SECRET_HANDOFF=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` adds a made-up provider, Example Vault (its users and one Always rule), an Example Notes secret that holds its reference, and a hand-off card in Persona's main conversation (`-tab assistant`); `TEST_RUNNER_PERSONA_SECRET_REFERENCES_HUB=http://127.0.0.1:<port>` runs `SecretReferencesUITests` (the referenced secret's row and sheet, the confirm before a rule is removed, light and dark; cancelled, so the mock keeps the rule), `TEST_RUNNER_PERSONA_SHOTS=<directory>` saves the screens.
  Machine and launcher pickers, integer steppers (#2385): add `MOCK_EXTENSION_PICKERS=1` (extension "Example 聊天", its auto-reply launcher one the hub no longer has); `TEST_RUNNER_PERSONA_EXTENSIONS_PICKERS=1` with the same hub runs `ExtensionPickerTests` (the /agent switch, a machine and a launcher picked by name, a step, the missing launcher marked, saved).
  Extension packs (#4072, #4122): add `MOCK_EXTENSION_PACK=1` (Example 合集 installed with four members, one not installed; uninstalling it with its members answers 409 `partial_uninstall` and changes nothing; Example 套件 in the catalog to preview); `TEST_RUNNER_PERSONA_EXTENSION_PACK_HUB` runs `ExtensionPackTests` (the pack's page, the uninstall confirmation, the partial uninstall's card and the install preview, members by name, in light, dark and the largest text) and `ExtensionPackUninstallLabelTests` (#5201: the confirmation's two buttons stay on one line, zh-Hans and English, default and largest text). `TEST_RUNNER_PERSONA_PHASE=before` takes the same steps on an older build for before screenshots.
  Restart mock before each round (in-memory state). Screenshots as above: `TEST_RUNNER_PERSONA_SHOTS`, `simctl ui … appearance`, naming `TEST_RUNNER_PERSONA_EXTENSIONS_APPEARANCE`, both styles.
  Extension install progress (#3307): `MOCK_EXTENSIONS=1 MOCK_EXTENSION_OPS=fail PORT=<dedicated port> python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_EXTENSIONS_OPS_HUB=http://127.0.0.1:<port>` runs `ExtensionInstallProgressTests` (background preview steps, auto-opening on approval, stuck at Start, leave/return, cache retry completes directly, uninstall failure/retry).
  Extension CLI/login (#4507): fresh `MOCK_EXTENSIONS=1 MOCK_EXTENSION_OPS=1 MOCK_EXTENSION_AUTH=1 PORT=<port>` mock and old hub `MOCK_EXTENSIONS=1 MOCK_EXTENSION_OPS=1 MOCK_EXTENSION_AUTH=installed MOCK_EXTENSION_AUTH_OLD=1 PORT=<port 2>` each time; `TEST_RUNNER_PERSONA_EXT_AUTH_HUB` / `TEST_RUNNER_PERSONA_EXT_AUTH_OLD_HUB` runs `ExtensionSignInTests` (Install command-line programs in confirmation, Install CLI step/programs, automatic QR sign-in after install, polling success, sign-out, CLI section; old hub only warning + extension's login page, no login section).
  `MOCK_EXTENSION_OPS=1` all succeeds; `MOCK_EXTENSION_OPS_STEP=<seconds>` slows for screenshots. Without OPS, `MOCK_EXTENSION_INSTALL_DELAY=<seconds>` shows old-hub Installing.
  Extension settings Review (#3692): `MOCK_EXTENSIONS=1 MOCK_EXTENSION_OPS=stall MOCK_EXTENSION_OPS_STEP=3 PORT=<port>` (the first preview of each extension stalls half-way through its download; `/mock/reset` arms it again) and an old hub `MOCK_EXTENSIONS=1 MOCK_EXTENSION_PREVIEW_DELAY=8 PORT=<port 2>` (a synchronous preview answers that late); `TEST_RUNNER_PERSONA_EXTENSIONS_REVIEW_HUB` / `TEST_RUNNER_PERSONA_EXTENSIONS_REVIEW_OLD_HUB` run `ExtensionSettingsReviewTests` in light and dark (`TEST_RUNNER_PERSONA_LOOKS`): the operation card under Updates, the stall with Retry, the Update sheet, the upgrade going in, and the card at the largest text on this page and on the market page, with the market page's header (#4058); the old hub's spinner until the sheet.
  First launch on a new simulator asks notification permission; test dismisses it.
- Model fallback after an upstream refusal (#4489): `MOCK_MODEL_FALLBACK=1 MOCK_MAIN_ACTIONS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py`; `TEST_RUNNER_PERSONA_MODEL_FALLBACK_HUB=http://127.0.0.1:<port>` runs `ModelFallbackUITests` (a terminal agent's refusal line and its card with only the /model step and no Continue; the main conversation's Switch Back and New Main Chat, then the pending note), light and dark, and the main conversation at the largest text size in zh-Hans, English and Japanese (the card's buttons stacked). `GET /mock/model-fallback/reset` clears a pending restore.
- Git pull: `MOCK_FILES=1 MOCK_GIT_PULL=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py`; `TEST_RUNNER_PERSONA_GIT_HUB=http://127.0.0.1:<port>` runs `GitPullUITests`, from 28 commits behind through refresh success, recheck, failure/retry.
  `TEST_RUNNER_PERSONA_SHOTS=<directory>`; actually switch `simctl ui <udid> appearance light|dark`, both styles; `TEST_RUNNER_PERSONA_GIT_APPEARANCE` only names files.
  `GitPullTests` with `FakeHub` checks POST, decode, feedback, repeated taps. Server `TestGitPull*` uses temporary local remotes with isolated HOME/Git config to test unfetched latest commits, fast-forward/divergence, modified/staged/untracked files, existing stash, failure; never pulls real worktrees.
- File viewer (`docs/apple/ios.md` ("File viewer")): `MOCK_FILES=1` provides fake `/Users/me/code/weather`: small file per language,
  3 MB JSON, 20K-line Go, 4000+-line README, 5 MB log; `GET …/file` (2 MB/page) and `…/stat` serve it. "Add a Home Screen widget to the weather App"
  final reply links several files and two nonexistent paths; `data/chart.png` is a picture (`testPictureOpensItsViewerOverTheSheet`). `FileViewerUITests` needs this mock. Timing/fps: build `-O`
  (`SWIFT_OPTIMIZATION_LEVEL=-O`, separate DerivedData), run `FileViewerPerfTests` with `PERSONA_FILE_PERF=1`, read App
  `Library/Caches/file-perf.log`. Use App constant-speed scrolling, not XCUITest drags: each gesture captures a main-thread accessibility snapshot, itself a 40–100 ms long frame.
  Uninstall before changing mock message text: item-id caches don't replace old text under the same id.
- Spreadsheet viewer (web #1310): `MOCK_FILES=1 MOCK_SHEETS=1` adds `data/stations.csv` (3000 rows, quotes/newlines/Chinese), `reports/季度报告.xlsx` (quarterly report; three sheets, merged title, widths, numeric/percent formatting); open in file panel. `file?stream=1` returns only binary descriptions; content via `file/download`.
- Office preview (web #1345): add `MOCK_OFFICE=1`; `reports/` gains handmade `季度报告.docx` (quarterly report: headings/tables/images/footer), `季度回顾.pptx` (quarterly review: theme/master/layout placeholders/bullets/images/shapes/tables/charts/notes), `旧版说明.doc` (legacy notes; mock `file/convert` returns PDF), `路线图.pages` (roadmap; returns `no_converter`).
- Mermaid (web #1376): `MOCK_MERMAID=1` adds flowchart, sequence, pie and one invalid diagram to final widget reply.
- Jupyter (web #1407): `MOCK_NOTEBOOK=1`, `notebooks/收入分析.ipynb` (income analysis) has Markdown/math, HTML table, stdout/stderr, PNG and ANSI-colored error.
- HTML preview (web #1413): `MOCK_HTML=1`, `reports/周报.html` (weekly report) has styles, a text-changing script (default "Script did not run"), remote image (blocked), local `chart.png` and `周报.css` (weekly-report stylesheet; loaded, toolbar "Loaded 2").
- Media (web #1422): `MOCK_MEDIA=1` adds WAV, scripted SVG, browser-unrenderable HEIC (`file/thumb` draws stand-in) under `media/`; `MOCK_VIDEO_FILE=<webm/mp4>`, `MOCK_SENT_VIDEO=<same>` show file-page video/chat card (WebM safest for headless Chrome).
- Compare (web #1437): `MOCK_COMPARE=1` adds changed `reports/季度报告.docx` (quarterly report), `reports/季度回顾.pptx` (quarterly review), `assets/banner.png`; `git/blob` serves staged/HEAD versions.
- Images seen this turn (web #1540): `MOCK_TURN_IMAGES_WEB=1`: final collapsed-work turn of Review PR #42 has 9 (Read/screenshots/web/MCP/Codex view_image); release-notes turn 1 card; working widget turn 2.
- A connector tool's pictures (#8484): `MOCK_TOOL_IMAGES=1` adds the assistant conversation "这个早餐视频讲了什么" (`-openAssistant server/b2e4d6f8-0000-4000-8000-0000000000c7`, web `/persona/<that id>`): a connector tool answered with three made-up video frames, each with its `[image N of 3]` line in the result, as the hub gives them to the model; `-openAllWork YES -showToolDetails YES` opens the call.
- A picture that did not load (#182): `MOCK_IMAGES_FAIL=1` (or `GET /mock/images`) makes lazy chat pictures answer 503 until `GET /mock/images?ok=1`; with the variable set, pages also leave the pictures' bytes out (as the hub does for `lazy_images`), so a tool step's picture says "Image didn't load. Tap to retry" too; with `MOCK_TURN_IMAGES=many` and `-openImagesFresh YES` (drops the pictures kept on disk), `ImageViewerTests/testAPictureThatDidNotLoadSaysSoWithRetry` walks fail, tap, Retry and Close in light and dark.
- The image viewer's zoom (#18225): `MOCK_VIEWER_SHAPES=1` adds a last turn to the blog conversation that reads three large made-up pictures (a 1000 × 4800 long page, a 4800 × 1000 banner, a 1932 × 1932 square with a diagram on top and white below), each with a dark top band and a colored mark in every corner; `-openViewedImage 3` opens the square one with the zoom transition. `ImageViewerZoomTests` (with `-showViewerPagingProbe`, the runtime CLI's `viewerZoom`) double taps, pinches, drags to every edge, hides and shows the bars and closes with them hidden, checking each edge against the bars and the status bar; `testZoomScreenshots` writes `zoom-*.png` to `PERSONA_SHOTS`, light and dark. Uninstall the app before running `ImageViewerTests` on the same simulator: its `open()` keeps chats, and the blog conversation then opens on these pictures.
- A tile that did not load (#559): `GET /mock/images?asked=1` reads how many lazy pictures were asked for, changing nothing. With `MOCK_TURN_IMAGES=many`, `ImageViewerTests/testATileThatDidNotLoadRetriesWithoutOpeningTheViewer` checks that a tap on a wide and a narrow viewed-image tile asks the hub again and brings the picture without opening the viewer; run `testASentPhotoThatDidNotLoadRetriesWithoutOpeningTheViewer` alone with `MOCK_CHAT_IMAGES=many MOCK_IMAGES_FAIL=1` added (it skips otherwise; that mock has a second strip of viewed images).
- A sent photo takes taps only on its square (#18234): `MOCK_SENT_SHAPES=1` ends the blog conversation with three photos sent one after another, a tall (1000 × 4800), a wide (4800 × 1000) and a square (1932 × 1932) made-up picture, each a different color at its middle. `SentPhotoHitAreaTests` checks each photo's button is its box (a lone picture keeps its shape between 1:2 and 2:1 in 240 pt, #23286: the tall one 120 × 240, the wide one 240 × 120, the square 240 × 240), taps the middle and corners of every box (the viewer must open on that photo, told by the color at the middle of the screen) and beside them (nothing opens), finding each photo by its box and bringing it on screen in turn (the three no longer fit at once), and shoots the chat, a tap under the tall photo and the wide one opened in the simulator's look (`-ui.scheme system`: run it with `xcrun simctl ui <udid> appearance dark` and `TEST_RUNNER_PERSONA_LOOK=dark` for dark, so no icon alert comes up).
- A message's pictures as one block (#23286): `MOCK_MESSAGE_PICTURES=<n>` ends the blog conversation with one message of yours carrying n made-up pictures (landscape, portrait and square in turn, each its own color), for the block's rows, crops and its "+N" past nine; `MessagePictureLayoutTests` holds the layout to the web's numbers.
- The chat's newest end (#1108, #2016): with `MOCK_TURN_IMAGES=many MOCK_QUEUE=1`, `ChatBottomGapTests` checks that at the end of a conversation the newest message sits `ChatView.newestGap` (48 pt: a row gap and the list's room at its end) above the footer's first row, with the keyboard up, with queued messages and with an upload's bar, light and dark, and that the jump-to-latest arrow stays over the list; it writes `gap-*.png` to `PERSONA_SHOTS`. Run it on an SE too.
- Queued messages (#6088, #4475): `MOCK_QUEUE=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py` runs `PersonaUITests/QueueSteerUITests` for an Agent's Move Down and Send Now. `MOCK_PERSONA_QUEUE=1` runs `PersonaUITests/PersonaQueueUITests`: Persona wording, read-only relayed rows, take-back restoring words and photos without the photo-only stand-in, Move/Delete request bodies, Send Now leaving only relayed messages, and a photo sent from this device getting its mark. Each test starts with `GET /mock/reset`, which restores the two own plus one relayed messages and clears the queue-edit log. The overflow case uses `GET /mock/reset?photos=4` with one photo already in the composer, then checks a refused five-photo send leaves all five in place. Set `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>` and use `TEST_RUNNER_PERSONA_SHOTS` / `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` for the screenshots; run both appearances.
- The review page (#151): with `MOCK_REVIEW=1 MOCK_ECHO_SENT=1`, `ReviewPageTests` opens ⋯ › Review Changes on the widget chat, picks a range of lines, starts a review with a comment, sends it and finds the sent message's `Code comment 1` block (`/mock/sent`) and its card in the chat, light and dark; it also checks the clean and not-a-repository states (`/mock/review?mode=`), and draws the page, a comment and the finish sheet at the largest accessibility text size. `ReviewLogicTests` covers the rows, the picked range, the order, the message and the `Diff:` labels.
- Comment blocks (#151): with `MOCK_COMMENTS=1 MOCK_ECHO_SENT=1`, `CommentBubbleTests` checks that the widget chat's review sent from the web shows its three comment blocks as cards (light and dark, a tap opens one), and that `-showSampleComments YES` puts comments over the box, × drops one and Send writes the rest as the web does; it writes `comments-*.png` to `PERSONA_SHOTS`. The mock also gives Persona's main conversation a quote of words picked in its answer and a comment on others (`-tab assistant -openAssistant server/b2e4d6f8-0000-4000-8000-000000000001`), drawn in the new layout's box (#5204). The format itself is checked by `MessageCommentsTests` and the web's `comments.spec-fixtures.test.ts` against `spec/fixtures/comments`.
- New Chat in the Persona tab (#1749, #2189): with the default mock, `NewChatTopBarTests` taps the middle of the top bar's New Chat (where a finger lands) in the shell from the main conversation and an ordinary one, with the keyboard up, from the history drawer and right after starting conversations, and expects the welcome each time; a miss prints the shell trace (`-probes YES`). The shell on the main conversation runs over several launches (`TEST_RUNNER_NEWCHAT_RUNS`, default 5), since builds 209 and 213 lost about one tap in five: the page drawn while `assistantCurrent`'s observers were told read the old conversation (`AssistantCurrentTests` pins the order). Use a fresh mock for each run of the class: each run starts three conversations, and after two runs the drawer's Recent no longer lists the one the drawer case opens.
- Links in file previews (`FilePreviewLinkTests`): `MOCK_FILES=1 MOCK_FILE_LINKS=1 MOCK_PORTS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_FILE_LINK_HUB=http://127.0.0.1:<port>`. Open README from a chat file block and the shell Files page; use `-openSession` for the target chat rather than relying on a saved tab or an offscreen assistant handling global DEBUG arguments; links clickable immediately before closing file. Closing returns to original file position, reopening same link works, no stale link pops up after closing. Dev preview must actually show webpage text forwarded through hub.
  Run both styles in actual light/dark; `TEST_RUNNER_PERSONA_SHOTS=<directory>` saves images, `TEST_RUNNER_PERSONA_FILE_LINK_APPEARANCE` only names them.
- Video preview: synthesize 120-second >2 MiB H.264/AAC MP4 (e.g. `ffmpeg -f lavfi -i testsrc2=size=640x360:rate=30 -f lavfi -i sine=frequency=440:sample_rate=44100 -t 120 -c:v libx264 -b:v 3M -g 30 -pix_fmt yuv420p -c:a aac -movflags +faststart /tmp/preview.mp4`); `ffmpeg -i /tmp/preview.mp4 -c copy /tmp/preview-tail.mp4` creates tail-index version. `MOCK_FILES=1 MOCK_VIDEO_FILE=/tmp/preview.mp4`, optionally `MOCK_VIDEO_DELAY=0.01` per 32 KiB network chunk. `GET /mock/video-reads` reports Range starts/ends, bytes sent, active/cancelled; `?reset=1` clears. Mock correctly returns 206, Content-Range, ETag, If-Match 412, never counts a full response as Range success.
  `VideoFileUITests` checks chat-file open/close/reopen in same process; `TEST_RUNNER_PERSONA_VIDEO_HUB` dedicated mock. Switch actual `xcrun simctl ui <udid> appearance light|dark`; both styles × both appearances, inspect screenshots; `TEST_RUNNER_PERSONA_VIDEO_APPEARANCE` only names them. `TEST_RUNNER_PERSONA_VIDEO_FIXTURE=/tmp/preview.mp4` enables `VideoFileTests/nativeVideoPlaysSeeksAndCleansUp`: starts without full download, seeks to 90 seconds/resumes, reads only needed later ranges, cleans temporary cache; repeat tail-index version. `ffprobe -select_streams v:0 -show_packets -show_entries packet=pts_time,pos,flags -of json` finds 90-second keyframe `pos`; pass `TEST_RUNNER_PERSONA_VIDEO_SEEK_BYTE` to verify exact byte coverage. Without fixture integration test skips, not passes. `VideoFileResourceTests` covers direct middle/tail reads, chunk reuse, boundaries, version/length errors, cancellation cleanup; `VideoFileHTTPTests` covers auth/Range, ignored ranges, short chunks, old node errors; adding `TEST_RUNNER_PERSONA_VIDEO_HUB` runs real HTTP middle/tail/412 regressions. node/hub `TestDownload*` verifies bounded large-file reads, Range, old nodes, invalid ranges, changed files, cancellation.
- Sending video (#981, docs/protocol/protocol.md ("Sending videos")): AVAssetWriter synthesizes a 6-second H.264 MOV (no ffmpeg required, gradient with sweeping bar, no real video); `xcrun simctl addmedia <udid> <file>` adds to Photos.
  Give another to `MOCK_SENT_VIDEO=<file>` (chat card sent by "another device", file only on computer); uploaded videos are stored by mock and downloadable.
  `VideoSendTests` uses real PHPicker: pick video in Agent and new assistant chats, inspect upload progress/card, check `<persona-file>` in `/mock/sent`, open system player from card;
  another test opens computer-only card, downloading first. `TEST_RUNNER_PERSONA_VIDEO_SEND_HUB`, style via `TEST_RUNNER_PERSONA_UI_STYLE=beautiful`,
  `TEST_RUNNER_PERSONA_SHOTS=<directory>`; `MOCK_UPLOAD_KBPS=640` makes progress visible. `VideoAttachTests` synthesizes one-second video, checks passthrough, H.264 MP4 conversion preserving duration, rejection when too large.
  Final video-fix verification (2026-11-03): 544 iOS unit tests + 4 targeted file/video UI cases per style passed; foreground chat-file video open, close/reopen across four actual light/dark × style combinations, screenshots inspected. Synthetic 4,116,551-byte video fully downloaded, playback advanced, seek to 8 seconds and cleanup passed. Full server suite passed against isolated real Postgres; iOS (including watch/extension dependencies) and Mac built with Xcode 27.1. Exact Xcode 26.0, devices, original user video unverified—not evidence of release or fixing original case. Initial unsigned keychain failure, hidden-shell assistant executing `openFile` breaking old file UI (recorded in #412), merged fixtures displacing file block, and appearance labels disagreeing with screenshots remain invalid/failed records; assertions weren't weakened.
- Large downloads (#37542, docs/apple/ios.md "Large downloads"): `MOCK_BIG_DOWNLOAD=<video>,<another video>` (or `gen:<MB>` for two made-up files of random bytes) puts nine video cards in the widget chat and the file in `~/Movies`, streamed from disk with Range and If-Range as the hub's `ServeContent` answers. `GET /mock/bigdl?rate=<bytes/s>&cut=<bytes>&change=1&down=<s>&reset=1` slows the next answers, cuts the next one, changes the file, or drops answers on the way and refuses connections for a while (a hub restarting); it answers with every answer sent so far. `BigDownloadUITests` (`TEST_RUNNER_PERSONA_MOCK_HUB`) runs a normal download, a cut, a hub restart, a long outage, the app in the background, a killed app, a slow network and a changed file, each printing a `BIGDL` line.
- Avatars (`docs/apple/persona.md`): `MOCK_PERSONAS=demo` uses `scripts/assets/make_persona.py demo` to draw original demo avatar "Mint" on startup;
  `MOCK_PERSONAS=<directory>` lists its packs (other avatars, packs not committed). `PersonaPickerTests` needs `MOCK_PERSONAS=demo,builtin` for custom Mint and Milk Frog alongside Mochi; it checks selection across relaunch. Run in light and dark with `TEST_RUNNER_PERSONA_LOOK_APPEARANCE=light|dark` and the matching simulator appearance; `TEST_RUNNER_PERSONA_LOOK_SHOTS=<directory>` saves captures.
  `LookPickerTests` (independent avatar/theme/style choices) needs directory mock containing a colored pack id `doudou`;
  `PERSONA_LOOK_SHOTS=<directory>` stores theme/style pages under Settings › Appearance and Settings home (actual simulator light/dark). It changes saved `ui.style` / `ui.color`, then restores Liquid Glass + Follow interface style.
  Direct combination: `-ui.style clay -ui.color persona -openPersona doudou`.
- Hub version/update (`docs/operations/hub-update.md` ("In the App")): `MOCK_HUB_UPDATE=available|waiting|notice|docker|docker-pinned`: new version with auto-update off,
  waiting on two busy Agents, first "Automatic updates enabled" notice, Docker new image (`:latest` or pinned tag). Unset: `GET /api/v1/hub/update` 404, old hub, absent everywhere.
  `GET /mock/hub_update?mode=…` changes/restarts live. `-tab settings -openHubUpdate YES`, `-openSkills YES` opens pages; notice in Agents.
  `HubNoticeUITests` (independent notice buttons, Update now asks confirmation) needs `TEST_RUNNER_PERSONA_HUB_UPDATE_HUB=<mock URL>`.
- Real takeover without deployment: build darwin personad on hub machine, run local test hub (fake HOME, `HERDR_SOCKET_PATH` real herdr socket,
  dedicated `persona_termlab` database over SSH tunnel, `machines` only one `kind: local`), pair simulator, open lab pane terminal (measurements in `docs/integrations/terminal.md` section 11 used this).
- Terminal disconnect: `MOCK_SCREEN_FAIL_AFTER=3:14` returns 503 after 3 seconds of terminal reads, recovers 14 seconds later;
  `-openSession macbook/a1f3c2d4-0000-4000-8000-000000000001 -openPane terminal`; red "Last updated N seconds ago · Retry" should appear, then disappear on recovery.
  Timing starts at first request, not mock startup; if old App polls during build, start App before mock.
- Gap healing (`docs/protocol/protocol.md` ("Continuity of items")): `MOCK_GAP=1`, uninstall/reinstall App, `-openSession macbook/a1f3c2d4-0000-4000-8000-000000000001`.
  Starts with 8 rows; writes 6 more after 2 seconds but pushes only last 2 (`from_seq` 12); log should show `items after_seq=8` about 1.5 seconds later,
  work shows "Tool 5". Use timeout-bounded waits, not success-only `until grep`.
- Hand-off write-back card (#5932): `MOCK_TASKS=1 MOCK_HANDOFF_CARD=1` puts an item handed to the main conversation, with that conversation's reply suggestion, into the Inbox and its write-back card into the main conversation's feed, so the chat draws the card and "Wrap up: 示例客户" over the composer; confirming the card files the item as replied. `MOCK_HANDOFF_CARD=sent` starts with the reply sent.
- Hand to AI per source (#2121): `MOCK_INBOX_EVENTS=1 MOCK_EVENT_MUTES=1` gives three events their mute options. The two mail notifications ("构建失败：主分支" and "会议室变更通知") share one sender, so handing one off preselects that target, marked Last time, on the other (`InboxHandOffBarTests`). With `MOCK_INBOX_EVENTS=legacy MOCK_EVENT_MUTES=1` the same two open as plain item pages, and `InboxHandOffSheetTests` checks the Hand to AI sheet the same way.
- Try again on failed handling (#19152): with `MOCK_INBOX_EVENTS=1`, `POST /api/v1/inbox/{id}/retry` puts the failed event `lark:oc_demo6:600` back to looking with "请 AI 分身再试一次" in its chain, and answers 409 `inbox_retry_stale` with the item for anything not failed; `GET /mock/inbox_retry` lists the requests. `MOCK_INBOX_RETRY=old` answers 404, as a hub from before the route; the apps then send "请再试一次。" as an instruction at `version: 0`, which the mock's `/suggestion` takes on an event with no suggestion, as the hub does. UI suite `InboxDetailTimelineUITests/testTryAgainAsksTheHubToRetryTheHandling` taps Try again and checks one retry request and no instruction in `/mock/sent`.
- GitHub thread page (#1055): `MOCK_GITHUB_INBOX=1`, `-tab mail -openInboxItem github:review12` opens fictional example-org/example-repo#12:
  header (status/branches/three labels), Markdown description, request-changes/approve reviews, inline comment/reply, three checks (failed test logs), events.
  Comments are in `/mock/sent` and appended to timeline. `github:ci7` (CI failure) isn't a PR, opens hub-collected text. Data: `gh_thread_page` in `scripts/mock/github_mock.py`.
- Lark via lark-cli (飞书 · 我的消息): `MOCK_LARKCLI_INBOX=1`, `-tab mail -openInboxItem larkcli:example_oncall` opens a mention in a made-up on-call group as its conversation: a post's Markdown with a picture by image key, an interactive message's `<card title=…>` and an untitled one, plain text. `MOCK_LARKCLI_INBOX=legacy` gives the page as an older hub did (empty kind and name), which the apps still draw as a chat. Data: `larkcli_thread_page` in `mock_hub.py`.
- Lark conversation page: `-tab mail -openInboxItem lark:f3:300` (Weekend hiking group) opens full chat: three days/date separators, over a page before first unread (scroll up, `has_older`),
  images, quoted/emoji replies, bots, 75-reply thread with paged sheet; 12 unread from message 300, read through 299 (`read_position`).
  `MOCK_LARK_LOGGED_OUT=1` makes lists/chats/threads return 502 "Lark gateway isn't signed in to Lark" (`code: lark_not_logged_in`, like hub), testing errors. Fictional `_lark_f3` in `mock_hub.py`.
  Read receipts (`POST …/read-states`): own f3 messages 282 all read, 296 partly, 306 none; DM f1 "Han Meimei" (`-openInboxItem lark:f1:100`) has own read/unread (103)/no receipt (104); live new mock messages are unread.
  Avatars: Tom's f3 loads, weather assistant returns 404 (initial fallback), others none.
  Mentions: f2/f3 members (`GET …/members`, Tom/Mia avatars, Ajie's group nickname "Jay"); sends/replies with `mentions` store `@name` text as `at` segments.
  Thread group (#1087): `MOCK_LARK_TOPIC=1`, `-tab mail -openInboxItem lark:f4:405` opens Release group (also in Messages): bot posts three topics two minutes apart (individual cards), long >320 pt collapsible card, own topic, linked topic, 0/1/2/6 replies, recalled topics (gateway retained and unretained), edited topic (latest reply recalled), for the "Fengling Yueying" style. Like gateway, replies return topic first then latest `limit`. With `MOCK_LARK=1` as well (the perf `inbox` suite), the Feishu page lists Release too and its threads come from the topic group.

### Mock hub domains (`scripts/mock/mock_domains.py`, #11016)

`mock_hub.py` is one long file that most mock changes edit, so a new made-up area of the hub goes into a module of its own
(a *domain*) instead. The module has a `register(d)` function and gets one line in `DOMAINS` in `scripts/mock/mock_domains.py`;
`mock_hub.py` does not change. `register(d)` declares what the domain needs:

- `d.route("GET" | "POST" | "PUT" | "PATCH" | "DELETE" | [...], r"<path regex>", handler)`: `handler(h, req)` answers with
  `h.send_json(obj, status)`; `req` has `method`, `path`, `query`, `match` (the regex's groups), `body` and `json()`. Routes run
  after the token check (and a GET's hit count) and before the route chains of `H.do_GET` and `H.do_POST`; a handler that returns
  `False` hands the request on. A route outside `/mock/` gets the simulated network faults first, as the built-in `/api` routes
  do: `/mock/down` closes the connection unanswered and `/mock/delay` (or `MOCK_DELAY`) waits, once a request even when the
  route hands it on; `/mock/reject` and the token checks come before the routes, and a lost receipt (`POST /mock/fault`)
  reaches them through `h.send_json`.
- `d.ws("<message type>", handler)` and `d.on_ws_close(handler)`: `handler(ws, msg)` and `handler(ws)`, where `ws` has `connection`,
  `send(obj)`, `client` (its role and declared features) and `asked`. Messages reach the domains before the built-in handlers. A
  close handler that raises is logged on stderr; the other domains' close handlers and the hub's own cleanup of the socket still run.
- `d.feature(*names, when=None)` and `d.drop_feature(*names, when=None)`: the hello's and `/api/v1/health`'s `features`, applied after
  the built-in ones (`drop_feature` plays an older hub); `when` is asked each time. A block moved out of `mock_hub.py` into a domain
  can so move its features later in the list (with `MOCK_DESKTOPS=1` and `MOCK_AGENT_ARCHIVES=1`, `desktops` and
  `desktop_unregister` now follow `agent_session_archives` and `agent_session_archive_close`); the clients read the list as a set.
- `d.help("MOCK_X=1  what it does")` for `mock_hub.py --help`, and `d.on_reset(hook)` for `GET /mock/reset`, after the built-in
  reset, so a hook can put back a fixture the reset rebuilt.
- `d.hub.<NAME>`: `mock_hub.py`'s globals, read when used (`SESSIONS`, `ITEMS`, `CLIENTS`, `broadcast(msg)`, `push_machine(id)`, …).

Domains load in list order after every built-in switch has built its fixtures, and before the To-dos view
(`todo_view_mock.py`), which replaces the to-dos. A process that loads `mock_hub.py` again (`runpy` in a test) runs each domain
module again too, so its module-level state starts over as `mock_hub.py`'s globals do. A domain reads its `MOCK_*` switch from
`os.environ`; what exists only with the switch is registered only when it is on (the help line always), so with it off the hub
answers as before. The domains on the registry are desktop registration (`scripts/mock/desktops_mock.py`, #11053), GitHub's
sign-ins and thread page (`scripts/mock/github_mock.py`), Settings › Knowledge selection (`scripts/mock/kb_selection_mock.py`)
and mail's accounts and write paths (`scripts/mock/mail_mock.py`), moved out of `mock_hub.py` in #11543, and the hub's own
update (`scripts/mock/hub_update_mock.py`), Messages' reader (`scripts/mock/imessage_mock.py`; its connector stays in
`mock_hub.py`) and Settings › Saved Prompts (`scripts/mock/saved_prompts_mock.py`), moved in #11649, and a project's lessons from
finished tasks (`scripts/mock/project_lessons_mock.py`, #12295; `MOCK_PROJECT_LESSONS=none|missing`, driven by
`scripts/mock/test_project_lessons_mock.py` and `web/e2e/project-lessons.mjs`). The opt-in SSH → Persona
Link scenarios live in `scripts/mock/link_switch_mock.py` (#10671): `MOCK_LINK_SWITCH=1` makes `server` an eligible Linux SSH
computer, and `GET /mock/link_switch?state=available|checking|installing|connecting|rolling_back|succeeded|failed|unconfirmed|unavailable|refused|forbidden|uncertain|hold|old`
changes the fixture and pushes the machine list. `hold` keeps the POST answer out until `?release=1`; the no-query response reports
the state and start-attempt count. With the switch off, existing mock screens do not change. Connector items with channels
and an extension's Inbox scopes (#21259) are `scripts/mock/inbox_scopes_mock.py` (`MOCK_INBOX_SCOPES=1|one|empty|old|channels`,
`GET /mock/inbox_scopes`; "Mock-data screenshots" above lists what each shows).
`scripts/mock/test_mock_domains.py` checks every hook against a running mock. A block that moves out of `mock_hub.py` lists
the names it took in that test's `MOVED`: a branch from before the move that kept the old block when it resolved its conflict
then fails there, with the module to edit instead
(`docs/lessons/testing.md`, "A moved file or block needs a test that fails when the old copy comes back").

`MOCK_OUTSIDE_DIRECTIONS=1` (`scripts/mock/outside_directions_mock.py`, #8236) is a read-only, three-row direction
fixture: one existing conversation, one outside direction bound to an existing coding Agent, and one targetless outside
direction with a long name. The two outside ids are not Persona conversations; `/assistant`, `/leaders` and
`/directions/tree` keep the same order and metadata. The bound Agent's own to-do stays under Secretary and its idle state
does not drive the direction's running mark. It is off by default and composes with `MOCK_LEGACY_HUB=1` by leaving the
legacy 404 intact. `python3 -I scripts/mock/test_direction_tree_mock.py` checks the fixture and its reset behavior.
`OutsideDirectionsUITests` uses it through `PERSONA_OUTSIDE_DIRECTIONS_HUB` for the mixed sidebar's interactions and for
sidebar / To-dos / Agents captures in light and dark, at default and AX5 text (`PERSONA_SHOTS` saves them).

`MOCK_DASHBOARDS=1|off|empty|removed|pinned|watch` (`scripts/mock/dashboards_mock.py`, #15017, #13020, #24378) plays the default manager's
Dashboards for the clients: the `assistant_pages` feature, the `dashboards` switch in `GET`/`PUT /api/v1/assistant`, the
`-pages` places appended to `GET /api/v1/extensions/-/ui` (the index while a page is kept or one waits in Recently
removed, then up to three pinned pages, plus `g_…` Overview cards with `?pages_overview=1`) and their pages over
`POST /api/v1/extensions/-pages/-/ui/{index|pg_…|g_…}`. A tap on
the running page's Done today answers the toast and a footer line "Received"; `GET /mock/dashboards?advance=1` moves it
on to delivered, working and the page's update. Pinning, removing and the switch push `assistant_pages` and
`extension_ui {invalidate}`. `off` keeps the pages with the switch off and `empty` has the switch on with nothing kept:
both list nothing, for before / after captures; `removed` lists the index alone; `pinned` three pinned pages; `watch`
the four fixture watch pages plus Morning run. **Show on Overview** works for watch and non-watch pages; non-watch
cards exercise the bounded read-only root projection, fallback and timestamp. Without
`MOCK_EXTENSIONS=1` it also announces UI slots and lists only its own places. `python3 scripts/mock/test_dashboards_mock.py`
checks it.

**No new switch in `mock_hub.py` (#12737).** Most of what `mock_hub.py` gains comes with a new `MOCK_*` switch (89 of the 195
commits that changed it from 2026-11-14 to 2026-11-22 added one, with 72% of its net added lines), so its switch names are
frozen. It may read only the names in `scripts/mock/mock_hub_switches.txt`: the ones it read when the freeze landed, then the
ones the PRs open that day were adding, each with its PR. Both parts are written on the day the freeze lands, after
`origin/main` is merged in, by `python3 scripts/mock/mock_hub_switches.py pending --write`: the names `origin/main` reads,
including a pending one whose PR has merged by then, and the names open PRs add, keeping a listed one while its PR is open.
Once the list is on `main` the command writes nothing, so it is not how a later PR gets a name on the list.
`scripts/mock/test_mock_hub.py` parses the file and fails on any other
`MOCK_*` name it reads through `os.environ.get`, `os.environ[...]`, `os.getenv` or `in os.environ`, or has as a whole string
anywhere (a copy of the environment read later, a helper given the name), and on an environment read whose name is not a
literal; a listed name the file no longer reads is a notice. Check-fast runs the test for every change to `mock_hub.py`.

A new switch is therefore a domain module, and so is **a new value on an existing switch**: `MOCK_INBOX=rules` next to
`MOCK_INBOX=empty` is as new as `MOCK_INBOX_RULES` would be. The domain module reads the switch itself, registers its routes
only for that value, and answers there first; a handler that returns `False` for a request it leaves alone hands it on to
`mock_hub.py`, which keeps serving the switch's other values:

```python
# scripts/mock/inbox_rules_mock.py, with one line in DOMAINS
import os

RULES = os.environ.get("MOCK_INBOX") == "rules"


def register(d):
    d.help("MOCK_INBOX=rules  the Inbox with filing rules (#<issue>)")
    if not RULES:
        return  # any other value: mock_hub.py answers as before
    d.route("GET", "/api/v1/inbox/policies", policies)  # policies(h, req): h.send_json({...})
    d.route("GET", "/api/v1/inbox", page)               # page(h, req): False for a request it does not change
```

(`policies` and `page` are the module's own functions.)

Editing an existing switch's code in `mock_hub.py` is fine; the freeze is on names, not lines. A block that moves into a
domain module takes its names off the list in the same change (the notice says which). A line ceiling is worth another look
only if the file keeps growing by more than about 150 lines a week without new switches.

### Readiness scenarios (`MOCK_READINESS`, #287)

New-user onboarding states ([onboarding.md](../assistant/onboarding.md) 4.4–4.6, section 5) share these fixtures across web Playwright, Android and iOS / Mac screenshots. Start with `MOCK_READINESS=<scenario>`:
adds `assistant_readiness`, `machines_add`, `machine_trust`, `builtin_presets`, `launcher_auto_name` to `features`; `GET /api/v1/assistant/readiness[?probe=1]`, `POST …/readiness/dismiss`,
`POST /api/v1/assistant/warm` (with `readiness`) return hub-shaped data/text (read `server/internal/i18n/locales`, using `Accept-Language`, Chinese if absent).
`POST /api/v1/assistant/conversations` rejects with scenario codes; `GET /api/v1/launchers/presets` lists built-in providers (directly from `server/internal/assistant/models/presets_builtin.json`), then mock plugin presets.
Add/confirm computer (`MOCK_ADD_COMPUTER`) is enabled too; readiness follows machines: in `zero`, add, wait for connection, confirm, then `computer` becomes `ok`.

| Scenario | Computer | Readiness | Start chat |
| --- | --- | --- | --- |
| `zero` | None | `computer` todo `no_machine`, others `unknown` | 409 `no_machine` |
| `offline` | Demo MacBook (`mbp`) offline (`error_code: link_offline`) | `computer` problem `node_unreachable` | 503 `node_unreachable` |
| `pending` | `mbp` online, pending (`trust: pending`) | Same as `zero`: hub doesn't give pending computers to assistant | 409 `no_machine`; Agent start there (`POST /api/v1/sessions`) 409 `machine_pending` |
| `no_claude` | `mbp`, no `claude_version` | `claude` problem `claude_missing` | 409 `claude_missing` |
| `not_logged_in` | `mbp` | `model`, `first_message` problem `not_logged_in`; sole main-chat turn "Not logged in · Please run /login" (`turn_error_code`) | Normal |
| `not_logged_in_desktop` | `mbp` | As `not_logged_in`, with the model step's words for a Mac that offers the Claude desktop app's launcher: an Agent started with `claude-desktop` runs in the app on the app's own sign-in (#9366) | Normal |
| `bad_key` | `mbp` | As above, `auth_failed` ("Invalid API key"), button `edit_provider` | Normal |
| `full` | `mbp` | All `ok`, one main-chat reply | Normal |
| `demo` | Usual three mock machines | All `ok` (assistant on `server`), other data unchanged, for "after getting started" screenshots | Normal |
| `unverified` | `mbp` | `model` unknown `model_unverified` (`mode` still `full`); `?probe=1` makes it `ok` | Normal |
| `launcher_missing` | `mbp`, launcher `cc_glm` gone | `claude` problem `launcher_missing` | 409 `launcher_missing` |
| `model_route` / `rate_limited` | `mbp` | `model` problem (`rate_limited` doesn't block, `mode` is `full`) | Normal |
| `node_outdated` | `mbp` node too old (`error_code: node_outdated`) | `computer` problem, no button | Normal (without configured model; with model real hub returns 409 `node_outdated`, screenshot via `MOCK_START_ERROR=node_outdated`) |
| `assistant_offline` | `mbp` | Readiness/warm/start all 503 `assistant_offline` | 503 |

Except `demo`, only `mbp`, no Agents or other assistant chats (new-user state). `MOCK_START_ERROR=<code>` overrides scenario and rejects every start
(`no_machine`, `machine_pending`, `claude_missing`, `launcher_missing`, `node_unreachable`, `node_outdated`, `assistant_offline`) for each error card;
`MOCK_BUILTIN_PRESETS=1` only adds built-in providers, `builtin_presets` and `launcher_auto_name`. `MOCK_PROVIDERS=1` also advertises `launcher_auto_name`: a custom provider added with no startup ID gets one by the hub's rule (#5029), and New Agent lists the managed providers with their display names. It also advertises `launcher_import_parse` (#5193): `POST /api/v1/launchers/import/parse` (answered in every mode, like the alias import) reads shell aliases and exports, `settings.json`, a `curl` line and a cindy `custom` provider with a small parser, matching drafts against the managed providers' addresses (`gw_full`'s fake key is `sk-example-gw`, so pasting it gives a same-key match and any other key a replace-key one), and the alias import takes `alias`; `scripts/test/web_provider_paste_e2e.py` drives both new ways in against a fresh mock. It also advertises `launcher_import_link` (#5420): the parse route reads provider import links (cindy's `cindy://provider/import` and the web's `#import=`) with the hub's link rules, refusing a bad one with one `link_*` note; `scripts/test/web_provider_link_e2e.py` opens a link, checks the address bar is clean and the wizard filled in, and copies a link from a provider. It also advertises `launcher_auth_auto` (#5329): a typed gateway's test and fetch take `auth` like the hub, the fake gateway accepting only `x-api-key` when its address contains `xapikey`, only Bearer when it contains `bearer-only`, and both otherwise (the test's `auto` answers the first accepted, Bearer then `x-api-key`; a method it does not accept gets the hub's 401 words). In these cases, `MOCK_PROVIDERS=1` Test Connection returns Anthropic's region-block message and `code: "region_blocked"` for keys containing `region` (#4482, text from hub). Like hub, at most 3 pending computers (fourth 429 `too_many_pending`).
`MOCK_INBOX_SOURCES=none` leaves no Inbox sources (no items/mail accounts, Lark unconfigured, GitHub signed out); combine `zero` for zero-computer/zero-source empty states (#4485, #4480). `mock_scenarios.py` names them `readiness-<scenario>` for live switching.
For the probe's client boundaries (#1892), `MOCK_READINESS_PROBE_DELAY=<seconds>` delays only `?probe=1`, and `MOCK_READINESS_PROBE_ERROR=<HTTP status>` refuses it with a localized reason. With `MOCK_READINESS=not_logged_in`, run `ReadinessUITests/testTryMessageWaitsForAnAnswerOrShowsFailure` using `TEST_RUNNER_PERSONA_PROBE_EXPECT=slow` and a 35-second delay: the failed probe appears after the old 30-second client timeout, its reason remains beside an enabled Try a message button, and the test checks the elapsed time. Use `TEST_RUNNER_PERSONA_PROBE_EXPECT=error` with `MOCK_READINESS_PROBE_ERROR=502` to check the HTTP failure reason. With `MOCK_READINESS=bad_key`, `TEST_RUNNER_PERSONA_PROBE_EXPECT=model_error` clicks the model row's alternative Try button and requires the 502 reason on that row, not the first-message row. The usual mock-hub and screenshot runner variables apply.
For the iPhone rate-limit card (#5658), start `mock_scenarios.py --scenario readiness-rate_limited` and set `TEST_RUNNER_PERSONA_READINESS=rate_limited`, `TEST_RUNNER_PERSONA_MAIN=<main session key>` and `TEST_RUNNER_PERSONA_READINESS_CONTROL=http://127.0.0.1:<control port>` in addition to the usual hub / screenshot variables. `ReadinessUITests/testUsageLimitDismissalSurvivesPollingAndRecovery` chooses Codex and `GPT-5.5-Codex`, sends synthetic content, checks the recorded launcher/model and that Claude remains limited, then exercises Later across a real polling refresh, a `readiness-full` recovery and a subsequent `readiness-rate_limited` failure observed by a foreground revisit (full stops the poller; the app process and its dismissal / draft / launcher pick stay alive). Both refresh checkpoints use `/mock/hits` to prove a request actually landed rather than passing during a fixed sleep. The mock's fixed `occurrence` keeps the failure identity stable; the Apple and Go suites separately cover a later identity with identical words and repeated health checks within one reset window. Run it once in light and once in dark; `TEST_RUNNER_PERSONA_SHOTS` saves the initial, scoped, answered, dismissed and new-failure screens.
Gmail sign-in (#2442): `GET /api/v1/mail/oauth/google/config` says `configured: false` and `google/start` answers 400 `google_not_configured` (text contains "not configured"), so the add-Gmail page offers the app-password form; `MOCK_GOOGLE=1` says `configured: true` and `start` answers with a made-up URL, so the page shows Sign In with Google.

The iPhone Add Provider tests (`ProviderPasteUITests`, #5219) use a local `scripts/mock/mock_hub.py` with
`MOCK_PROVIDERS=1 MOCK_MANAGERS=1` so the current assistant owns the fixture computer. Set
`TEST_RUNNER_PERSONA_PROVIDER_PASTE_HUB=http://127.0.0.1:<port>` for the UI tests.
`TEST_RUNNER_PERSONA_SHOTS=<directory>` saves the chooser, selected alias and paste review in light and dark at both text sizes.
`ProviderPasteTests` uses an in-memory hub for the parser answer, editor and import request bodies.

iOS add-computer (`AddComputerTests`, #4196): `python3 scripts/mock/mock_scenarios.py --port <port> --control <control port>`,
`TEST_RUNNER_PERSONA_ADD_HUB=http://127.0.0.1:<port> TEST_RUNNER_PERSONA_ADD_CONTROL=http://127.0.0.1:<control port>`. Tests switch `MOCK_READINESS=zero` / `MOCK_ADD_COMPUTER=seed`,
`MOCK_PAIR_SECONDS` as needed: zero → add → wait → confirm → online, Linux row, expiry/regeneration, pending/error_code in list, rejection removes row, Agents zero-computer state; `TEST_RUNNER_PERSONA_SHOTS=<directory>` saves light/dark.

Built-in preset wizard (`ProviderPresetWizardTests`, #4197): with a scenario or `MOCK_BUILTIN_PRESETS=1`, Test requests carrying built-in `preset` return hub text according to words in the key (`bad` 401, `forbid` 403, `nopath` 404, `busy` 429, `slow` timeout, `region` region block).
Adding with `preset` follows hub naming (`deepseek`, duplicate `-2`) and display names; with `assign`, returns `assigned` / `kept`. `MOCK_ASSIGN_KEPT=assistant:customized,…` retains listed purposes for the supplied reasons.
Start `mock_scenarios.py` as above, set `TEST_RUNNER_PERSONA_PRESET_HUB=…`, `TEST_RUNNER_PERSONA_PRESET_CONTROL=…`: A, already using Claude Code (`full` test message succeeds, `not_logged_in` fails); B, only a key (401 → replace key → test passes → save, main chat `kept`); C, where to get a model (sign up → link card → close to key entry), plus disabled Advanced import with zero computers; D, Grok's Responses direct API (tested key, no assign switch, direct-API note on key and done). `TEST_RUNNER_PERSONA_SHOTS=<directory>` saves screenshots.

Drift guard: `server/internal/assistant/readiness_scenarios_test.go` builds the same fake-hub scenarios and saves real readiness responses (three languages) and start refusals in
`testdata/readiness_scenarios/<scenario>.json`; `scripts/mock/test_readiness_mock.py` compares each mock response. After readiness/text changes: `UPDATE_GOLDEN=1 go test ./internal/assistant -run TestReadinessScenariosGolden`,
review diff, update `scripts/mock/readiness_mock.py`.

## UI tests (`scripts/app/ui-test.sh`)

`apple/PersonaUITests` drives the real App in a simulator against the configured hub (not part of default unit tests):
`SIM=<udid or name> ./scripts/app/ui-test.sh [machine/session]` (slim boot through `sim-boot.sh`, see "Simulators" below). Currently tests edge-swipe back with expanded/collapsed top bar.
Long-press message toolbar (`MessageMenuTests`: release after 0.4 / 0.8 / 1.5 / 2.5 seconds leaves it open; tap list/scroll closes) uses `scripts/mock/mock_hub.py`, not real hub:
`TEST_RUNNER_PERSONA_MOCK_URL=http://127.0.0.1:18760 xcodebuild test … -only-testing:PersonaUITests/MessageMenuTests`. `testBarAtTheLargestText` (#5019) opens your own message's actions and a reply's as the bar at the default size (Chinese, English and Japanese) and as the list at AX5 (Chinese, English and Japanese, light and dark), and checks every action is on the screen by its whole name (`TEST_RUNNER_PERSONA_SHOTS` keeps `message-bar-<size>-<language>-<look>-<whose>.png`).
Select Text copies only a segment (`SelectTextTests`: Agent reply with code block, main-chat reply with bold/list; `MOCK_SELECT_TEXT` has a user message with `__init__.py`, `2*3*4`, `# …`, and a reply with fences/math/indented code/separator; double-tap first word, clipboard exactly that word; `testQuoteThePickedWords` picks a word, taps Quote first in the edit menu, and checks the composer quote and the sent bubble carry only that word). Use `MOCK_CHAT_READ=1 MOCK_SELECT_TEXT=1 MOCK_ECHO_SENT=1`,
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>`, style `TEST_RUNNER_PERSONA_UI_STYLE=beautiful`, `TEST_RUNNER_PERSONA_SHOTS=<directory>` (named by simulator appearance).
Run a new UI test against unfixed code first to confirm it fails, then apply the fix.

Settings navigation and its assistant switcher (`SettingsNavigationUITests`) use `PERSONA_SETTINGS_HUB`, passed to `xcodebuild` as
`TEST_RUNNER_PERSONA_SETTINGS_HUB=http://127.0.0.1:<dedicated port>` with an ordinary isolated `mock_hub.py`. The single-assistant
case reads `PERSONA_SETTINGS_SINGLE_HUB` (`TEST_RUNNER_PERSONA_SETTINGS_SINGLE_HUB` in the command) and skips without it; point it to a
second mock started with `MOCK_MANAGERS=1 PORT=<other dedicated port> python3 scripts/mock/mock_hub.py`. Select the suite with
`-only-testing:PersonaUITests/SettingsNavigationUITests`. Run the suite on an iPad simulator as well (#12035): there Settings is a sheet split into
the list and the page, where a page the list opens must open its own pages and a page a launch switch opens must stay (`testLegacySettingsPathsStillOpen`);
`testAppearancePagesOpenAndComeBack` runs in portrait, then in landscape.

Agents tab navigation (#5641): `AgentsTabNavigationTests/testDispatchBackThenAgentsAlwaysShowsList` opens a dispatched
Agent from Assistant, goes Back, and selects Agents five times; it checks the list's visible control, navigation root
and absence of an Agent detail. `testNativeTabReselectionAndSwitchBackShowList` runs on iPad's native tabs and checks
reselection from a detail and three Assistant/Agents round trips. Use
`PORT=<dedicated port> python3 apple/PersonaUITests/Fixtures/dispatch_hub.py` (defaults to a single assistant),
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>`, and `TEST_RUNNER_PERSONA_SHOTS=<directory>`;
`TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=<name>` names evidence and `TEST_RUNNER_PERSONA_UI_TEXT_SIZE=UICTContentSizeCategoryAccessibilityXXXL`
checks the largest text. Set actual appearance with `xcrun simctl ui <udid> appearance light|dark`.
Run `PersonaTests/AgentsTabNavigationTests` too: explicit selection cancels restoration, reselection returns to the list,
notification/link targets are preserved, and a consumed newer target invalidates an older deferred list reset.

### Live Activities a run leaves (#10109)

`xcodebuild test-without-building` installs the app again at the start of every run. A Live Activity the last run left up
(a meeting still recording when its test ended) is stopped by that install, and liveactivitiesd wakes the app in the
background to deliver it (`OpenApplication … ForRequester(liveactivitiesd)` in SpringBoard's log), a few milliseconds
before the test's own launch. The test's launch then lands in that process, started without its arguments: the page
in the simulator's language, none of `-openShellPage` / `-showMeetingSample` / `-AppleLanguages`. It shows when classes
run one by one on one simulator (the lanes' scripts), after a class that ended mid-meeting.

A Debug build ends every Live Activity on SIGTERM before it exits (`TerminationActivities`, `apple/Persona/Debug/`):
the runner's SIGTERM between runs takes them with the app, and a launch that isn't recording ends a recording's
activity it finds (`RecordingActivity`). If a test lands on a page in English with nothing it asked for, look for that
`OpenApplication … liveactivitiesd` line before its launch.

### Simulators: always `scripts/app/sim-boot.sh`, slim by default (simslim, #2287, #2801)

**Create, reuse and boot simulators through `scripts/app/sim-boot.sh`**; `scripts/test/test_banned_commands.py` fails any other script that runs `simctl create` / `simctl boot` or `-destination name=`.
It reuses/creates by name, disables unused services with [simslim](https://github.com/mobai-app/simslim) purpose-specific profiles, verifies (`simslim verify`),
checks required capabilities (`simslim doctor --requires …`), prints udid to stdout. `sim.sh`, `ui-test.sh`, `relay_sim_e2e.sh`, `diag/stream-scroll/run-ios.sh` already use it.

```sh
SIM=$(scripts/app/sim-boot.sh "Persona Shots <issue number>")       # create if absent (iPhone 17 Pro, latest compatible runtime)
SIM=$(scripts/app/sim-boot.sh --profile watch --device-type "Apple Watch Series 11 (46mm)" "Persona Watch <issue number>")
SIM_PROFILE=stock SIM=<udid> ./scripts/app/ui-test.sh           # scripts select profile from environment
```

Local measurements (2026-11-05, same iPhone 17 Pro / iOS 27.0, reboot then idle 90 s, `simslim measure`, machine load 300–1000):

| | Processes | Memory (phys_footprint) |
| --- | --- | --- |
| Stock | 244 | 10.87 GB |
| `default` | 86 | 2.34 GB |
| `default` with widgets (Live Activities) also disabled | 88 | 2.77 GB (no saving, so default keeps them) |

Profiles (`apple/simslim/<name>.json`, reasons in each `description`):

| profile | Purpose | Kept beyond disabling everything |
| --- | --- | --- |
| `default` | UI tests, screenshots, ordinary App use | widgets (Live Activities, Dynamic Island, widgets), photos (picker/save), `com.apple.apsd` (push), `com.apple.linkd` (App Intents: Live Activity buttons, Shortcuts) |
| `watch` | Paired iPhone + Apple Watch (both use it) | All default + connectivity (pairing/WatchConnectivity), messaging (identityservicesd), health (HealthKit/phone health tools) |
| `live-activity` | Real APNs Live Activities (push-to-start, `TestManualLiveActivityPush`; not yet run against real APNs) | All default + store (App Store/push/media) |
| `stock` | No slimming: "no system prompt" assertions, keyboard-height screenshots, Siri / Spotlight / dictation, or ruling out slimming effects | Everything |

Persona has no Universal Links (no associated domains), so web isn't kept; no in-app purchases, so no storekit.

- **Never reboot an already-running simulator** (another Agent may use it): verify slim ones; unslimmed/profile-mismatched ones remain unchanged with warning and `in-use-not-slim`.
  Only use `--reslim` if it's yours (reboots). Don't `simslim on / off` others' devices, or use `simslim watch` (changes all local simulators).
- Without simslim, normal `simctl boot`, install hint, `stock-no-simslim`. Install: `brew install mobai-app/tap/simslim`,
  or `go install github.com/mobai-app/simslim/cmd/simslim@v0.14.0` (pinned; version reports dev). Outside PATH, use `SIMSLIM=<path>`.
- Last stderr line: `sim-boot: slim|stock|stock-no-simslim|in-use-not-slim|failed→stock <profile> <udid>`; include in reports.
  Slimming failure runs `simslim off` to restore stock, then continues (`failed→stock`); tests still run. Usage errors (missing profile/udid, duplicate names) exit 2 without changes.
- Actual slimming: `scripts/app/slim-sim.sh <udid> [profile JSON]` (one boot for shut-down devices; running mismatched devices reboot), usually not called directly.
- Creation, `simctl erase`, runtime changes lose per-device slimming; rerun sim-boot.sh. Afterwards `xcrun simctl shutdown <udid>`, task end `xcrun simctl delete <udid>`.
- **At most 3 simulators booted per Mac, reuse first, shut down when done (#17089)**: every simulator costs roughly 1-2 GB slim and
  4-6 GB stock, and Agents share the Mac. `sim-boot.sh` counts the Booted and Booting simulators; a boot (or create plus boot) that would
  exceed `SIM_MAX_BOOTED` (default 3) waits up to `SIM_SLOT_WAIT` seconds (default 1200) for a slot, then exits 75 and lists the booted
  ones, so shut down one you own (`xcrun simctl shutdown <udid>`) or wait. Using an already booted simulator is never blocked.
  Boots take a machine-wide lock (`SIM_BOOT_LOCK_DIR`, default `$TMPDIR/persona-sim-boot.lock`; a dead holder's lock is taken over), so two
  Agents cannot both pass the check.
  - **Reuse before creating**: a new name adopts a shut-down `Persona …` simulator with the same device type and runtime (it is renamed;
    `SIM_REUSE=0` creates a new one instead). So don't keep a udid across tasks: once shut down, a simulator may become someone else's.
    Keep one name per task (`Persona Shots <issue>`) and rerun `sim-boot.sh` with it; it finds the same device.
  - **Clean up**: `simctl shutdown` as soon as the run or screenshots are done, not at the end of the day; `simctl delete <udid>` when the
    task ends, with a udid you checked is not empty (`docs/lessons/testing.md`).
  - `--create-only` and `--start-only` (hosted CI, which owns its deadline) skip the limit, the lock and the adoption.
  - `scripts/test/test_sim_boot.py` covers the limit, the wait, the lock and the adoption.
- If a test fails only slimmed, rerun on a new `--profile stock` device (or `simslim off <udid>` on yours) before blaming code.
- Temporarily enable services: `simslim enable <udid> <category or launchd name>` on running device, no reboot, lasts until next `on` or reboot.
  Permanent: add to profile (`simslim enable … --save apple/simslim/<name>.json`), then `--reslim`. `on --no-reboot` only disables more, never reenables. Categories: `simslim profiles`; features: `simslim doctor --list`.

| Test / feature | Profile or extra services |
| --- | --- |
| `LiveActivityActionTests`, `LiveActivityShots` | stock first. iOS 27.0 (2026-11-05, #2801): stock 1/2 passed (first after reboot failed, no activity on lock screen), default 1/5. Unknown slimming versus load instability; don't draw conclusions from slim results yet |
| `PhotoSaveTests`, `VideoSendTests`, `LarkAttachmentTests` | default (photos enabled) |
| `NotificationActionTests`, `relay_sim_e2e.sh` (local notifications / `simctl push`) | default (apsd kept) |
| `TestManualLiveActivityPush` (real APNs) | live-activity |
| `QuickLookFileTests` share sheet stuck/slow | `--keep com.apple.peopled,com.apple.suggestd` |
| Manual Spotlight, file-picker Recent | search |
| Manual dictation, recording transcription, Shortcuts | siri + `--keep com.apple.mobileassetd` (linkd already kept) |
| "No system prompt" tests (`PasswordPrompt.assertNone`: `SecretFieldTests`, `ChannelSettingsTests`, `EngineChoiceTests`, `ExtensionMarketTests`, `ExtensionSettingsTests`, `LarkNativeEncryptionFlowTests`, `PermissionInputUITests`), keyboard-height screenshots | stock. Disabling web/icloud/siri may prevent Save Password prompts entirely or alter candidates; slim passes aren't regression evidence |
| Manual health tools/watch pairing | watch |

Pitfalls:
- First boot after create is slow (high load: slim including first boot 439 s, stock 167–285 s; later boots 12–28 s); `--reslim` on running stock takes 12 minutes at load 300+.
  For repeated creation, first make a slim template, `simslim clone <template udid> <name>` (keeps profile; `simctl clone` doesn't, rerun sim-boot.sh).
- Under high load, newly opened Apps (even system Settings) may be white for a minute, stock too; wait before screenshotting, not a broken slim profile.
- iOS 27.1 runtime lacks device types like iPhone 17 Pro; `simctl create` reports Incompatible device. sim-boot.sh picks latest compatible runtime; override with `--runtime`.

Chat composer (#2200): confirm port free, then `PORT=<dedicated port> python3 scripts/mock/composer_hub.py`.
This separate entry reuses fictional data, only changes main/Agent chat models to short/long GPT IDs, never other lanes' fixtures,
and echoes each send into its chat's transcript (`MOCK_ECHO_SENT`): without that copy the app keeps a message sent to the working Agent
chat queued for up to 16 minutes, across launches, and on an iPhone its queue strip left the next test no chat to drag (#7683).
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<dedicated port> xcodebuild test … -only-testing:PersonaUITests/ComposerKeyboardTests`
checks no App keyboard-dismiss button in compact and regular-width iOS navigation, input/newlines, gesture dismissal retaining draft, sending, sidebar-header collapse, model-label/menu consistency.
Style `TEST_RUNNER_PERSONA_UI_STYLE=beautiful`; actual `simctl ui <udid> appearance light|dark`,
`TEST_RUNNER_PERSONA_SHOTS=<directory>` saves, `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE` only names files.
Fresh dedicated simulator paired only to this mock; never target real main chat. Fixture regression:
`python3 -B -m unittest discover -s scripts/mock -p 'test_composer_hub.py'`.
The iPad's floating keyboard (#2565): the same mock, `-only-testing:PersonaUITests/FloatingKeyboardTests` on an iPad simulator
(skipped on iPhone) with `sim-boot.sh --profile stock`. A pinch on the keyboard floats it and dragging its grabber to the bottom
of the screen docks it; the keyboard stays floating for later runs, so the test docks it again however it ends. If a run was
killed half way, the next one docks it first.

Composer expansion (the previous tracker's #5685): against the same isolated mock, run `ComposerExpandTests` and `ComposerGrowthTests`. Prefix every `xcodebuild` with `~/.local/bin/xcode-slot`, use `-parallel-testing-enabled NO`, and verify small and large screens in turn; do not start two simulators at once. `testAdaptiveThresholdAndFourStates` finds the threshold in real input and verifies that below the threshold there is no button, at the threshold the top-right button appears, growth stops, expanding and collapsing does not change the text, the cursor is restored, and the button disappears after deletion. `TEST_RUNNER_PERSONA_UI_LANGUAGE=zh-Hans|en|ja` checks the accessibility labels of the two buttons; `TEST_RUNNER_PERSONA_EXPECTED_LINES=<line count>` can assert the actual threshold for a given device. Export the four attachments `01-below-threshold`, `02-at-threshold`, `03-expanded` and `04-collapsed` with `xcrun xcresulttool export attachments --path <result.xcresult> --output-path <screenshot directory>`, then inspect them by hand. Switch light and dark with `simctl ui <udid> appearance light|dark`. Keyboard screenshots use `sim-boot.sh --profile stock`; shut each simulator down when its run finishes and delete the self-created simulators when the task ends. For real landscape use an iPad that supports landscape; the current iPhone `Info.plist` allows portrait only, so setting `PERSONA_ORIENTATION=landscape` must not be treated as the device having rotated. The test asserts the App window is wider than tall. On some simulator runtimes `app.screenshot()` after rotation comes out misoriented or with black bars; a passing functional test does not mean the screenshot is usable, so do not use such screenshots for visual acceptance.

Notification buttons (`NotificationActionTests`) use mock, not real hub:
`PORT=18791 python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18791 xcodebuild test … -only-testing:PersonaUITests/NotificationActionTests`.
Long-press SpringBoard banner, tap Deny, inspect mock `GET /mock/resolved` for resolve.
`LiveActivityActionTests` also uses mock: start sample activity, lock, tap Deny. English system authorization button is Allow;
authorization persists, so schedule notification only once App goes background or it appears while test still waits for permission.

Direct terminal typing (`TerminalTypingTests`: tap opens keyboard, text/Return sent in order and coalesced into few requests, key-bar ctrl applies to next typed character, keyboard button dismisses) also uses mock.
`MOCK_TERMINAL_INTERVAL=0.02` replays recorded frames rapidly (default one/second), with `MOCK_TERMINAL_FIXTURE=apple/PersonaTests/Fixtures/terminal-observe-mixed.jsonl`
(long mixed Chinese/English reply) or `-permission.jsonl` (permission dialog) for terminal shots.
Terminal keys/selection (`TerminalKeysTests`: tap/double-lock/hold ctrl/alt/shift, typed ctrl text, ⌃C, key names/order, long-press Copy, double-tap shortcut sends, input completion) also uses mock:
`PORT=18792 python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18792 xcodebuild test … -only-testing:PersonaUITests/TerminalKeysTests`
(mock `GET /mock/keys` returns recorded keys).

Search results open chats with only one title line, remain after return, and find/open Agents inside collapsed spaces (`SearchOpenTests`, with non-search control and edge-swipe back;
`-openAgentsFresh YES` avoids old collapse state) against a mock with one assistant (the default mock's MacBook, where weather runs, is another assistant's and not listed):
`MOCK_MANAGERS=1 PORT=18793 python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18793 xcodebuild test … -only-testing:PersonaUITests/SearchOpenTests`.

Assistant `ask_user` renders as Question (`AskUserRowTests`, #677): tool row says Question + first question, not raw name; expanded questions/options check user choices (including multi-select),
unanswered says No answer. `-openAllWork YES -showToolDetails YES` expands work/tool rows (inverted-list taps unreliable):
`MOCK_ASK_USER=1 PORT=18797 python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18797 xcodebuild test … -only-testing:PersonaUITests/AskUserRowTests`,
shots `/tmp/persona-ask-user-*` (`TEST_RUNNER_SHOT_SUFFIX` distinguishes appearance/style).

To-do details No Agent currently (#1110): `MOCK_TODO_OFFLINE=1` adds backup project on disconnected NAS to Weather App 1.3 release, session unknown;
`-openSession macbook/a1f3c2d4-0000-4000-8000-000000000002 -openTodoDetail YES`; backup says No Agent currently, weather doesn't.

To-do details Decisions (#1618): the mock always serves `GET/POST /api/v1/todos/{id}/decisions` and `PATCH …/decisions/{did}` as the hub does (every to-do empty: the empty state).
`MOCK_TODO_DECISIONS=1` gives Weather App 1.3 release a decision answered in an Agent's question, one revised and the one that revised it; `-openSession macbook/a1f3c2d4-0000-4000-8000-000000000002 -openTodoDetail YES -showDecisionHistory YES`
opens it with the revised one shown struck through; `-openSession studio/a1f3c2d4-0000-4000-8000-000000000003 -openTodoDetail YES` opens the blog to-do (none recorded).
`MOCK_REQUEST_GRAPH=1` (with `MOCK_TASKS=1`) adds requests in pieces (to-dos with `part_of` / `after`) for the To-dos page's "By request" grouping: the search page in six pieces shaped like a diamond (one done, the back end working on Codex with a helper Agent beside it, the front end asking a decision, the end-to-end tests waiting for both, the docs waiting for the tests, the tracking ready with nobody on it), an open plan of three tasks waiting for Start, and a finished request of two pieces (`docs/web/web.md` "Todos").
Record / Revise / the row's ⋯ write into the mock (the to-do's `updated_at` moves, `todos` is pushed); `MOCK_LEGACY_HUB=1` answers the route-level 404 and the section is hidden. `python3 -I scripts/mock/test_todo_decisions_mock.py` checks the routes.

To-dos view (#10465, `scripts/mock/todo_view_mock.py`): `MOCK_TODO_VIEW=1` replaces the mock's to-dos with the design prototype's (`docs/design/prototypes/todos/data/todos.js`, T01 to T14; the steps of T01, T02 and T12 as to-dos of their own; the Weather App runs' sessions on the MacBook, the Widget run's plan as a card) and serves them as a hub with the view does: the features `todo_view` and `todo_places`; every row of `GET /api/v1/todos` with its `view`, the list's `counts` and the hub's ETag (304 while nothing changed); `GET /api/v1/todos/{id}`; `GET /api/v1/todos/places`; `PUT`/`DELETE …/someday` and `PUT …/restored`. Today's answers work on these to-dos whatever `MOCK_TASKS` says: `POST …/accept` takes T01's decision (an option or the plain press: Persona books it, as the prototype draws it answered; `explain_first` keeps the round waiting; the other fixed answers end it; a stale `asked_at` is 409), `…/decision-dismiss` and `…/decision-undo-dismiss` put its review round aside and back, `…/retry` starts T03's failed start again on the MacBook, and answering the Widget's plan card sets that run working. Ticks, edits, deletes and seen stay the mock's own routes, with the hub's rules applied once a PATCH is taken (a tick on a failed start closes it now; a reopen leaves Someday and the start error), and the views follow every write (a tick goes to Just finished, a seen one to Done, Someday and back, a parent led by its steps). The mock's start plays the prototype's now (Wednesday 10:14), so a row's age matches its V1 frame when the screenshot is taken right after the start; launch with `-AppleLanguages "(en)"` to compare. `MOCK_TODO_VIEW=old` is a hub from before the view: no `view`, `counts`, `someday_until` or `restored_at`, 405 for the item and places routes, 404 for Someday and restore. `MOCK_TODO_VIEW=late` names the view in the hello only after a reconnect: once an app connects, the mock closes its socket three times, `MOCK_TODO_VIEW_LATE_SECONDS` (default 5) apart, and the hellos lack, have, lack and have `todo_view` and `todo_places`, while the routes answer as under 1; `/mock/reset` starts the sequence again. `MOCK_TODO_MANAGERS=2` makes the Weather App's to-dos the second manager's (every row stamped, the counts added up, the places merged as the hub merges them). `GET /mock/churn?todos=1&n=20&ms=3000` moves the newsletter's working line and pushes `todos` each round, for measuring a push's cost on the list; `GET /mock/todo-view` says the mode, the late phase and the managers. Under `MOCK_TODO_VIEW`, send receipts (`docs/protocol/protocol.md` "Message feedback (#5258)"): the hello carries `message_send_state: 1`, and `todo_send_state: 1` except under `old`; a session's message with a `client_msg_id` says `message_send_state` `processing` to the session's subscribers before it is relayed, then `delivered`, `kept`, `failed` or `unknown` as the hub reads its answer, once per id that was taken; a message on a to-do's conversation route (served with `MOCK_TASKS=1`) under `X-Persona-Op-Id` says `todo_send_state` the same way to the full devices that declared it. As on the hub, only the request that claimed the id says anything: the same op id waits up to 10 s for the first answer and gets it back (then `202 {"state":"pending"}`), the same `client_msg_id` in flight waits for the first answer, and what the hub refuses before claiming the id (an op id that is not a UUID, a read-only device's message to a to-do) says nothing. `MOCK_SEND_DELAY_MS` holds the to-do's message as long as a session's, so Processing shows. The hello also lists `todo_asks` (unless `MOCK_TODO_VIEW_ASKS=0`, a hub whose managers answer only through today's routes, which answers the route 404) and `POST /api/v1/todos/{id}/asks/{ask}/answer` answers the asks the views list as the hub does: T01's decision (an option, a fixed answer, `later`, `decline` with a receipt and its `undo`; 400 for no answer at all, as the hub's `errAnswerNeeded`) and T03's retry; 409 `ask_stale` with the row once an ask no longer waits, `answer_in_session` for a run's ask, 404 `ask_not_found` or `todo_not_found`; under `X-Persona-Op-Id` it says `todo_send_state` and answers a repeat with the first reply, as the conversation route does. Each ask in a view says its `risk` and `lockscreen` (T01's decision and T03's retry safe, the Widget's plan open, with its card's id as `interaction`). Where it is not a hub: the churn pushes on a line-only change, which a hub never does (a worst case; the hub pushes when a row is filed elsewhere, #10528), nothing is pushed when a row's `next_change_at` passes, and ranks keep the prototype's order, not the hub's (`server/internal/assistant/todo/projection/list.go`), so never hold an app's order against this mock as the hub's. `MOCK_TODO_VIEW` answers as one manager whatever the roster lists, and the mock's default roster lists several, so an app counts the to-dos from its rows; `MOCK_MANAGERS=1` gives the one-manager path, which reads the hub's counts as sent and counts each project's part of N from the rows. Its knowledge base has the projects Kyoto trip, Weather App, Home and Garden; Garden has no to-dos, an empty project's place. `python3 -B scripts/mock/test_todo_view_mock.py` holds every answer to `schema/wire/todo-view.schema.json`, the counts to the rows and to the prototype's own numbers (read with Node), and checks the writes, the three modes, two managers, the send receipts and the asks route.

Move To… and a direction's page (#11516, `scripts/mock/direction_sessions_mock.py`, a mock domain): with `MOCK_LEADERS=1`, `MOCK_DIRECTION_SESSIONS=1` lists `direction_sessions`, answers `PUT /api/v1/assistant/sessions/{mid}/{sid}/direction` (with its refusals in the request's language and Undo's `null`) and `GET /api/v1/assistant/directions/{id}`, and adds the live filed sessions to the tree. The first leader starts with a session of every standing (two chats, an Agent the owner filed, one its leader opened, one stopped, and `computer_offline`, `list_unknown`, `not_listed`, `computer_removed`), nine in all. It answers as the hub does: placed sessions by computer, then session id; refusals with the hub's own sentences in the request's language (read from `server/internal/i18n/locales`); a null write decided before any check; Undo putting back the replaced entry with its title and filing time; On Its Own without the row for a session already filed, every other write but an Undo needing its row; the background supervisor refused (with `MOCK_BACKGROUND_SUPERVISOR=1`); a listed session filed with its row's title; an ended direction refused with 409 `direction_ended` (an Undo into it excepted); `directions` pushed when a write changed the book, as the hub publishes. With it on, the mock gives the second manager (工作) one conversation of its own in `GET /api/v1/assistant`, which the app does not show on 工作's page, before #11516 and after it, so that page's one conversation row is its Main Chat. `DirectionScreensUITests`' "manager" off case (`PERSONA_OFF_CASE=manager`) compares that page's sidebar, its Main Chat row (whose long press opens the chat; it has no menu), the title menu and an Agent's ⋯ menu. It runs on a second mock started with `MOCK_LEADERS=1 MOCK_DIRECTION_SESSIONS=1 MOCK_SESSIONS_LIST=1`, named by `PERSONA_OFF_MANAGER_HUB`, and fails saying so without it. The paged list brings nothing to that page; the second mock keeps the case on the setup its main-vs-branch pairs were taken with (#12603), so a later run compares like with like. `PERSONA_SHOT_NAV` pins the layout of its runs (`sidebar`, `separate`; `auto` leaves the app's default, Merged on an iPad). An unpin made in the app (`POST …/directions/{id}/end`) ends the direction for the mock's writes and reads as `ended=<id>` does; `…/make` takes it back. `MOCK_DIRECTION_SESSIONS=missing` lists the feature but answers the routes 404 without their codes; unset, the hub has neither route. `GET /mock/direction_sessions?routes=missing|on&feature=off|on&refuse=<code>&read=fail|gone|ok&delay=<s>&put_delay=<s>&sessions_unavailable=1&ended=<id>` changes how it answers until `/mock/reset` (`ended` unpins: out of the leaders and the tree, `directions` pushed, the single read with `ended_at`, writes into it 409 `direction_ended` but an Undo); a lost answer is `POST /mock/fault {"fault":"lost_receipt"}`. `DirectionRowsUITests` turns the feature on and off this way (`PERSONA_LEADERS_HUB`); `python3 -m unittest scripts/mock/test_direction_tree_mock.py` checks the mock.

A direction's OKR board (#42208): `MOCK_LEADERS=1 MOCK_DIRECTION_SESSIONS=1 MOCK_CORE_TASKS=1 MOCK_MANAGERS=1 MOCK_DIRECTION_OKR=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_LEADERS_HUB=http://127.0.0.1:<port>`. `DirectionRowsUITests/testTheOKRBoardLoadsOnThePageAndOnTheTaskBoard` opens the direction's page, then the task board with that direction picked, and checks on each that the app read the board (`GET /mock/direction_okr` counts the reads) and that a metric is on screen under its own identifier. It also checks a value just short of its target, the spoken percentage of one past it, and that Custom Details takes taps above and below its line, 44 pt apart. A view that never asks for its data looks like a direction without OKRs, so the count is part of the check. The answers are `scripts/mock/direction_okr_mock.py`'s.

Port forwarding (`PortForwardTests`, `docs/operations/ports.md`): `:<port>` badges in chat header/replies include page titles; stopped gray. Open loads mock's page through
`…/ports/{port}/connect` (`GET /mock/ports` records connections); gray says No longer listening:
`MOCK_PORTS=1 PORT=18791 python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18791 xcodebuild test … -only-testing:PersonaUITests/PortForwardTests`;
light/dark × compact shell / regular-width sidebar, `TEST_RUNNER_SHOT_SUFFIX`, shots `/tmp/persona-ports-*`.

Dev server preview on the iPhone (`PreviewUITests`, #150, `docs/web/preview.md` "iPhone"): ⋯ › Preview lists the mock's launch.json servers and the
Agent's Storybook port; web opens in the link card (the mock forwards a running preview port to its own page server), the bar goes back, attaches a
screenshot, and picks the Save button into an Element comment card; api's Start… shows `env 'PORT=8080' go run ./cmd/api` and opens once its port answers:
`MOCK_PREVIEW=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/PreviewUITests`,
`TEST_RUNNER_PERSONA_SHOTS=<dir>` keeps each screen, `TEST_RUNNER_PERSONA_LOOKS=light,dark` runs it in both appearances in one go, and `ax` in that list adds a pass at the largest text size (the list, the page, picking and the comment panel, #5114). `-openPreviewServers YES` opens the list as the chat appears, `-showPreviewPicking YES` starts picking in a forwarded page (screenshots).

Own-hub links open in App (`HubPageLinkUITests`, #2696): mock `/s/…?at=…` opens Agent chat with target message visible, `/todos?id=…` opens to-do details;
external links remain web cards. `MOCK_HUB_LINKS=1 PORT=18796 python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_HUB_LINKS_HUB=http://127.0.0.1:18796 xcodebuild test … -only-testing:PersonaUITests/HubPageLinkUITests`;
`TEST_RUNNER_PERSONA_SHOTS=<directory>`, `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save shots. URL unit tests `PersonaTests/HubPageLinkTests`.

A link tapped again opens its own page (`LinkSheetReopenTests`, #4074): Persona's main chat links 示例页面 (example.com); in the sheet the page's link leads on to iana.org
and the sheet is closed there; tapping 示例页面 again shows example.com. Needs the internet. A synthesized edge swipe does not start WebKit's back gesture in the simulator,
so that the reopened page has no history is checked by the unit tests.
`MOCK_LINKS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_LINKS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/LinkSheetReopenTests`;
`TEST_RUNNER_PERSONA_SHOTS=<directory>`, `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark` save each step. Pool unit tests `PersonaTests/WebViewPoolTests`.

Telegram reply box (`ConnectorThreadReplyTests`, #1190): sent replies appear immediately; no confirmation-card notice or Allow:
`MOCK_TELEGRAM=signed_in MOCK_TELEGRAM_INBOX=1 PORT=18857 python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_MOCK_HUB_TELEGRAM_THREAD=http://127.0.0.1:18857 xcodebuild test … -only-testing:PersonaUITests/ConnectorThreadReplyTests`.

QR login (`QRSignInTests`, #1351): `MOCK_WECHAT=signed_out PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_MOCK_HUB_QR=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/QRSignInTests`: Settings › WeChat › Sign In shows QR and Save QR Code,
mock confirms sixth poll, auto-switches to connected. Restart mock before another round (e.g. dark), state in process; `MOCK_WECHAT_WAIT=1` stays QR for shots. `MOCK_WECHAT_QR=link` removes matrix only, `none` removes link too (unrenderable step, #1693). `testAStepItCannotDrawSaysSo` uses another `MOCK_WECHAT=signed_out MOCK_WECHAT_QR=none`, `TEST_RUNNER_PERSONA_MOCK_HUB_QR_NONE=http://127.0.0.1:<port>`; page explains inability, Restart, no Next.
Hub decides own-device replies need no cards (mock doesn't distinguish devices); `TestConnectorThreadReplyFromTheUsersDevice`.

Secret fields never prompt Save Password (`SecretFieldTests`, #1598): `MOCK_EXTENSIONS=1 MOCK_BOT=off MOCK_SCREEN_SECRET=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_SECRETS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/SecretFieldTests`: provider API keys (manual/extension), Lark bot App Secret,
mail password/app code, terminal password; after entry/navigation no system Save Password (`PasswordPrompt.assertNone`), values reach mock. Terminal card disappears after answer; restart for rerun.

Channels (`ChannelSettingsTests`, #1529, #2195, `docs/extensions/channels.md` ("UI")): `MOCK_CHANNELS=1 MOCK_EXTENSIONS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_CHANNELS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/ChannelSettingsTests`: Channels row/summary before Connectors, no channels in extensions, About only version/build with assistant settings accessible,
three sections (Persona / Connected / Available to install), WeChat account/destination/features, token binding (invalid inline error), Lark bot unbind/re-pair six-digit code,
From WeChat below first main-chat message. Restart mock for dark (binding state in process); `-openChannels YES` / `-openChannel <id>` direct opens.

Sent as You (`SentModelTests`, `SentAsYouTests`, #5278, `docs/extensions/connectors.md` ("Sent as the user")): `MOCK_SENT=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/SentAsYouTests`: the row after Connectors, how each send was let through, a row's details and a text of exactly 4000 characters,
the chat that asked, Load Earlier, the connector chips and a chip with nothing recorded (Show All), and the empty / no database / no full access / older hub / unreachable states. Each test first puts the mock back to its rows
(`GET /mock/sent?mode=1`, which also forgets recalls), then switches it with `mode=empty|nodb|forbidden|old`. Recall (#3219, `testRecallAsksThenTakesTheMessageBack`): row 66 has **Recall…** and the mock takes it back,
row 60's recall is refused (502 `recall_refused`, the red text under the button) and row 54 carries the **Recalled** tag; shots `sent-qa-recall` and `sent-qa-recall-refused`. `TEST_RUNNER_PERSONA_SHOTS=<dir>` writes `ios-sent-as-you-light.png` and `-dark.png` (`testScreenshots`). `-tab settings -openSentAsYou YES` opens the page directly.

Browser logins (#1304): `MOCK_BROWSER=ready PORT=<dedicated port> python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port>` runs `BrowserLoginsTests`: machine websites, pick cookies.txt (`-openCookieFile <path>` replaces file picker), none selected by default, expired disabled, import/clear; `TEST_RUNNER_PERSONA_SHOTS=<directory>`.

Send/terminal-dialog safety (`SendSafetyTests`) uses mock:
`PORT=18771 MOCK_SCREEN_DIALOG=1 MOCK_PROMPT_CHANGED=1 MOCK_SEND_REFUSE=input_draft MOCK_RESTART=1 python3 scripts/mock/mock_hub.py &` (`MOCK_RESTART=1`: op receipts, a repeated id gets its first answer),
`TEST_RUNNER_PERSONA_SAFETY_HUB=http://127.0.0.1:18771 xcodebuild test … -only-testing:PersonaUITests/SendSafetyTests`:
tap dialog option, hub gets `option` not keys and Dialog changed notice; existing computer draft, Clear and send retry carries
`clear_draft` under a new `client_msg_id`, and Resend after Not Now reaches the computer again under a new one (#6425; `GET /mock/resolved`, `GET /mock/sent`). Screenshot `-openSendMessage <text>` sends after 3 seconds (`-openSendDelay <seconds>` overrides).

Long assistant question cards (#4839): `MOCK_AGENTS=1 MOCK_ASK_LONG=actions PORT=<dedicated port> python3 scripts/mock/mock_hub.py` gives Persona's main conversation one multi-select question with eight described options. Also run `MOCK_ASK_LONG=swipe` (a short single-select card) and `MOCK_ASK_LONG=review` (six single-select questions with a long review) on two more dedicated ports, then set `TEST_RUNNER_PERSONA_MOCK_HUB` and `TEST_RUNNER_PERSONA_LONG_ASK_HUB` to the actions mock's URL (the class setup reads `PERSONA_MOCK_HUB`; the actions test reads its own `PERSONA_LONG_ASK_HUB`), and `TEST_RUNNER_PERSONA_SWIPE_HUB` and `TEST_RUNNER_PERSONA_REVIEW_HUB` to the swipe and review URLs. `xcodebuild test … -only-testing:PersonaUITests/PendingCardsTests` checks real Submit and review-Submit resolutions with the actions wholly inside the card and tapped without scrolling in light, dark and the largest accessibility text, a short single-select drag that neither picks nor auto-sends, and the existing keyboard / single-card / multi-card behavior. Run once in each interface style (`TEST_RUNNER_PERSONA_UI_STYLE=beautiful` for the second) and repeat on a small iPhone; `PERSONA_SHOTS` keeps the screenshots. The original `MOCK_ASK_LONG=1` two-question fixture remains unchanged for #3112.

A question answer on its way (#6279): `MOCK_RESOLVE=slow` holds every answer to a card for 6 seconds before it goes through, `=fail` refuses it with a 400 (nothing is resolved); `GET /mock/resolve-mode?mode=ok|slow|fail` switches it while the mock runs. With `MOCK_AGENTS=1 MOCK_ASK_LONG=swipe`, `TEST_RUNNER_PERSONA_SENDING_HUB=http://127.0.0.1:<port>` (and `PERSONA_MOCK_HUB`) `xcodebuild test … -only-testing:PersonaUITests/PendingCardsTests/testQuestionShowsSendingAndFailure` checks that the card stays with "Sending…" on the picked row until the hub answers, and that a failed answer keeps the card with its error and Retry; `TEST_RUNNER_PERSONA_SHOTS` saves both states.

Question-only cancellation (#6278): add `MOCK_QUESTION_CANCEL=1` to a `MOCK_AGENTS=1` mock with `MOCK_ASK_LONG=1|actions|swipe|review` to give the main `ask_user` and the network tests' Agent question `can_cancel:true`; `/mock/resolved` records the exact body until `/mock/reset` restores both unanswered exactly once and clears those records together with their interaction history (the UI test below uses `MOCK_ASK_LONG=actions`). Set `TEST_RUNNER_PERSONA_QUESTION_CANCEL_HUB` to that mock and `TEST_RUNNER_PERSONA_MOCK_HUB` to a plain `MOCK_ASK_LONG=swipe` mock, then run `PersonaUITests/QuestionSkipTests` in each interface style. It checks the leading 44 pt Skip, the exact `{"cancel":true}` body and receipt, no Skip without `can_cancel`, main versus Agent terminal handoff, and a failed Skip keeping the selected option. Every launch starts from a clean app (`-openWelcome YES` before `-pairURL`): both mocks have cards of the same ids, so lists left by the test before would draw the other hub's cards (#24527). `GET /mock/ask-again?id=<interaction>` (`scripts/mock/card_again_mock.py`) pushes a pending card again with a later `created_at`, as the hub does when it asks again; `testSkipActsOnTheCardTheHubAskedAgain` checks that Skip in the title row then closes the card shown.

Small controls hit as a finger-sized area (`SmallTapTargetsTests`, #6577): `MOCK_PREVIEW=1 MOCK_TERMINAL_PANES=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/SmallTapTargetsTests` checks that full-screen search's clear ×, a waiting comment's ×, a forwarded page's server chooser (`link-servers`), the Terminals header's ⋯ (`terminals.more`) and Back on a chat's folded slim bar (#9699, held folded with `-showCompactChrome YES`) are each at least 44 × 44 pt, and that a tap off the glyph or the text, inside that area, still clears, drops, lists the servers, opens the menu or leaves the chat; in light and dark. Search covers the window only on an open iPhone Duo, so its test opens it with `-openFullSearch YES` (DEBUG: Search over any phone's window). `TEST_RUNNER_PERSONA_SHOTS=<dir>` writes `targets-*.png`.

Terminal questions of several (`ScreenStepsCardTests`, #2970): `MOCK_SCREEN_STEPS=1 PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_STEPS_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/ScreenStepsCardTests -only-testing:PersonaUITests/ScreenStepsCardBeautifulTests`
(the second runs the same in BeautifulUI, whatever the run's style). The mock's three-question dialog moves as the terminal does
(← / →, an answer moves on, the node submits the review tab after an answer that names its option): Previous back to the first question with its answer marked, Next on,
the last answer as keys and the review card before Submit, in light and dark; a review with a question left (`GET /mock/screen-steps?reset=review`) whose button goes back to it;
and that review at the largest accessibility text size, its stacked buttons and the card's last row reachable above the message box. Every button checked sits above the message box.
`GET /mock/screen-steps` shows where the dialog is, the answers and every resolution; `TEST_RUNNER_PERSONA_SHOTS=<dir>` writes `steps-<style>-*.png`.
Hook cards of several questions (#2970) are checked on Codex's two questions (`MOCK_CODEX=1`, `TEST_RUNNER_PERSONA_CODEX_HUB`): `CodexCardsTests/testApprovalThenQuestion` reads the
capsules and answers through the review; `testBeautifulUIReviewsASkippedQuestion` skips one with ↓, finds it Not answered in the review, goes back to it and submits.

A terminal question's View Terminal outlasting its card (`CardTerminalStaysOpenTests`, #38698): `GET /mock/card-churn?id=<card>&how=withdraw|swap|rev|nodialog|blink`
(`scripts/mock/card_churn_mock.py`, every mock) changes a pending card as the hub does while its terminal is open on a phone: withdrawn, back under
another id, the same id with another revision, its dialog not read, gone and back after `ms`; `/mock/reset` takes the cards it made away. Against
`MOCK_SCREEN_PLUGIN=after` (`TEST_RUNNER_PERSONA_CARD_TERMINAL_HUB`) the review agent's card opens its terminal, each change in turn, in the default
style and Beautiful UI, and the terminal stays until its ✕; the chat's own terminal (`-openTerminalPane YES`) too. Against `MOCK_AGENTS=1 MOCK_TASKS=1
MOCK_DOCK=1` (`TEST_RUNNER_PERSONA_CARD_TERMINAL_DOCK_HUB`) the blog task's terminal question in the assistant's pager does the same while the pager
moves on. `TEST_RUNNER_PERSONA_SHOTS=<dir>` keeps `card-terminal-<step>-<light|dark>.png` from `testShots`.

New Persona chat from elsewhere (`NewConversationEntryTests`, #527): Inbox Hand to AI immediately shows sent message, not No messages yet;
late transcript shows it once. `PORT=18927 MOCK_SOURCES=1 MOCK_TODO_OFFLINE=1 MOCK_ASSISTANT_TRANSCRIPT_SECONDS=8 python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18927 xcodebuild test … -only-testing:PersonaUITests/NewConversationEntryTests` (main chat and new chat in supported navigation; Agent targets require those two fixture flags, and the test checks they are present).
The main chat goes through the mock's `POST /api/v1/inbox/{id}/handoff` (#1194; what went is in `/mock/sent_to`, its transcript copy carries the `client_id`); `MOCK_HANDOFF=old` makes
the mock a hub without that route (404). A hand-off whose answer got lost (`POST /mock/fault` lost_receipt) keeps the sheet and says to look in the chat first; sending again goes under
the same `client_id` (one hand-off in `/mock/sent_to`) and adds how to send it anyway (`testAHandOffThatMayHaveGoneSaysToLookFirst`, light and dark shots in `PERSONA_SHOTS`).

Weak/offline network (`ConnectionTests`, `docs/apple/ios.md` ("Connection status")): `PORT=18760 python3 scripts/mock/mock_hub.py &`,
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18760 xcodebuild test … -only-testing:PersonaUITests/ConnectionTests`: 16-second outage, title unchanged first 8-second grace (`docs/operations/hub-restart.md`), then Connecting,
restored on return; 0.2-second outage (~1-second reconnect) never changes title. Offline send says Auto-send when connected, received once after recovery,
even further drops/background (no background reconnect/send until foreground)/App relaunch (disk outbox). Server restart dedup: `TestSendRetryAfterRestartAndRefusal`.
Planned restart (#1634): `MOCK_RESTART=1`, `GET /mock/restart?gap_ms=1500&missed=todos,inbox` emits `hub_restarting`, closes all WS with 1001;
new connections queue during gap like socket activation backlog, sequenced `missed` broadcasts replay after hello. `&drop_post=1` executes next op-id write without reply; retry same id returns first result.
`GET /mock/restart` shows restart count, resume per connection, op-id requests/GET counts (no extra `GET /api/v1/interactions`, etc. after resume).
Controls: `GET /mock/down?s=<seconds>` drops WS and closes unanswered new connections; `GET /mock/delay?s=<seconds>` delays all requests/pongs, 0 disables,
also startup `MOCK_DELAY=<seconds>`. Kill only listener: `kill $(lsof -i TCP:18760 -sTCP:LISTEN -t)`—
`lsof -i :18760` also lists connected simulator App, killing both loses App. Shots `-showConnection …` (`docs/apple/ios.md`).

File sending (`FileUploadTests`: Files in + menu, progress/cancel above input, finished path appended after typed text without sending) uses mock:
`PORT=18771 MOCK_UPLOAD_KBPS=1024 python3 scripts/mock/mock_hub.py &`, `TEST_RUNNER_PERSONA_UPLOAD_HUB=http://127.0.0.1:18771 xcodebuild test … -only-testing:PersonaUITests/FileUploadTests`
(`GET /mock/uploads` lists received files; `MOCK_UPLOAD_OLD_NODE=1` old node). `-openUploadDemo <filename>` uploads fake 24 MB file after 3 seconds.
System file-picker selection isn't automated; XCUITest unreliable there.

### Machine pages (`MachinePagesTests`, `MachinePagesLiveTests`)

Actually tap every machine entry: Settings › Machines (list, pull-refresh, card→details, Agent→chat, Show All for 36 Agents, offline explanation, reconnect),
Agents top-left menu (group/filter by machine, all), project machine name→machine projects (project→page, ⓘ→details, offline empty state),
new chat (offline disabled, directory browser/recent/launchers, POST contents, errors above start button; models: `/model` list/search, only supported effort after selection, hardcoded `--model` launcher locked, Codex model selection no effort; mock `…/launchers/{name}/models` via `MOCK_MODELS_SECONDS`).

- Mock: `PORT=18773 MOCK_MACHINES=1 python3 scripts/mock/mock_hub.py &` (extra offline Lab host, `POST …/reconnect` makes online;
  Mac Studio 36 Agents; `GET /mock/hits`, `/mock/reconnects`, `/mock/started`, `/mock/reset`; cwd ending `/broken` starts return 502),
  `TEST_RUNNER_PERSONA_MACHINES_HUB=http://127.0.0.1:18773 TEST_RUNNER_PERSONA_SHOTS=<directory> TEST_RUNNER_PERSONA_STYLE=light xcodebuild test … -only-testing:PersonaUITests/MachinePagesTests`,
  repeat dark (`simctl ui <udid> appearance dark`, `PERSONA_STYLE=dark`), every-step shots in `PERSONA_SHOTS`, failures attach image/tree.
- Real API: local test hub; **don't reconnect/create/close on production hub**. Build personad `GOOS=darwin` on hub machine, copy back;
  `docker exec persona-postgres createdb -U persona <own database>`, tunnel `ssh -L <local port>:127.0.0.1:18661`; fake HOME `~/.persona/hub.json`
  (0600) only `listen`, `token`, `database_url`, two machines: local and unreachable ssh. `herdr --session <name> server` creates isolated herdr,
  `HERDR_SOCKET_PATH` points to it, not active one. Create `code/demo` in fake HOME, then
  `TEST_RUNNER_PERSONA_LIVE_MACHINES_HUB=… TEST_RUNNER_PERSONA_LIVE_MACHINES_TOKEN=… TEST_RUNNER_PERSONA_LIVE_MACHINES_CODE=<fake HOME>/code xcodebuild test … -only-testing:PersonaUITests/MachinePagesLiveTests`.
  Recent directories come from actual local Claude records, so `-cwd.<machine id>` sets browser origin. Afterwards stop hub/tunnel/herdr and drop database.
- Other lanes may `pkill -f mock_hub.py` during cleanup: copy long-running mock under another name (`/tmp/<lane>_fakehub.py`), wrap while loop to restart if killed.
- XCTest failure terminates App, cancels requests; hub logs that `POST /api/v1/sessions` as 502 even though node started session (node doesn't follow hub cancellation).
  For isolated 502, first check if test killed App.
- What this computer can do (`MachineHealthTests`, #3018): `MOCK_DOCTOR=stale PORT=<dedicated port> python3 scripts/mock/mock_hub.py &`,
  `TEST_RUNNER_PERSONA_DOCTOR_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/MachineHealthTests`: MacBook machine page Two features need attention→Fix→confirm→All good→expand checks;
  `TEST_RUNNER_PERSONA_SHOTS=<directory>`, `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark`, three images. Restart mock before rerun (remembers repairs).

### Agents list (`AgentsListTests`)

Idle-space ordering (`QuietSpaceOrderTests`, #2443): `MOCK_QUIET=order PORT=<port>`,
`TEST_RUNNER_PERSONA_QUIET_ORDER_HUB=<mock URL>`, `-only-testing:PersonaUITests/QuietSpaceOrderTests`.
Fixture tab order 41 / 52 / 1 minutes ago must expand as 1 / 41 / 52; cards, compact list, collapse/reopen covered.
`TEST_RUNNER_PERSONA_UI_STYLE=glass|beautiful` plus actual light/dark covers ordinary cards/capsules; `TEST_RUNNER_PERSONA_SHOTS=<directory>`, `TEST_RUNNER_PERSONA_STYLE` filename-only.

The hub's space order (#19276, `scripts/mock/space_order_mock.py`): `MOCK_SESSIONS_LIST=1 MOCK_SPACE_ORDER=1 PORT=<port>`
gives one computer a space that needs you, one finished and unseen, one working, two idle and a pinned Agent that needs
you in one of the idle ones, and the hub's `sessions_space_order` (a pin's PUT sends the `sessions_list` hint with
`space_order`); `=old` is the same fixture from an older hub, `=reverse` sends the order backwards so a shot shows the
app drawing the hub's order, and `GET /mock/space_order` says how many pages asked for it. Pair with `-pairURL`, then
`-tab dev -dev.grouping space`. Unit tests: `AgentSpaceOrderTests`.

Idle spaces' long press and Agents outside any terminal (`IdleSpaceMenuUITests`, #19119): `MOCK_LOOSE=1 PORT=<port>` puts on
Mac Studio an idle herdr space "course", an Agent with no space in its folder and two in folders of their own;
`TEST_RUNNER_PERSONA_IDLE_SPACES_HUB=<mock URL>`, `-only-testing:PersonaUITests/IdleSpaceMenuUITests`. By Project lists one
"course" with 2 Agents and a group each for notes and drafts; the long press on an idle row, a folder group and a space
header opens the space's menu (on an iPad only the idle row's: the sidebar's foot covers the last rows).
`TEST_RUNNER_PERSONA_SHOTS=<directory>` keeps the screens, `TEST_RUNNER_PERSONA_SHOT_TAG` names them.

Close Space… and Archived Agents (`CloseSpaceUITests`, #19202): `MOCK_LOOSE=1 MOCK_AGENT_ARCHIVES=1 MOCK_SPACE_DIRTY=2 PORT=<port>`,
`TEST_RUNNER_PERSONA_CLOSE_SPACE_HUB=<mock URL>`, `-only-testing:PersonaUITests/CloseSpaceUITests`: the "course" space's long press,
the sheet from the mock's preview (two Agents, two uncommitted files), the close, its Undo, a second close, and one Agent restored from
Agents › ⋯ › Archived Agents. Same `TEST_RUNNER_PERSONA_SHOTS` / `TEST_RUNNER_PERSONA_SHOT_TAG`.

Quick filters (All / Needs you / Unread / Working, counts follow machine filter), compact list (≥2.5× card rows, persisted across restart), space-title collapse (state counts remain,
persisted; collapse/expand all; collapsed-space ⋯ Open Space), space ⋯ Mark All as Seen (N), browsing Unread keeps seen entries until reselecting filter,
confirmed Mark All as Seen empties filter, phone filter bar scrolls as first row (`testFilterBarHugsTheTop`: search collapsed initially, pull opens, no fixed duplicate after scrolling;
no blurred gap at bottom/pull-refresh/chat-return/background-return/tab switch/search-return-to-top; `testFilterBarHugsTheTopBehindARestoredChat`: cold restored chat→back→pull search→scroll).
At rest, frames check filter bar touches navigation/search, **and screenshot pixels verify actual drawing**: UIKit can move contents without changing XCUITest frame,
so frame-only checks missed TestFlight 35 / 38 gaps. Search tests first pull open drawer, not mistake collapsed search for absent list.
Long-scroll uses `XCTOSSignpostMetric`; simulator reports duration, not dropped frames; inspect device too.

- Mock: `PORT=18775 MOCK_AGENTS=1 MOCK_MANAGERS=1 python3 scripts/mock/mock_hub.py &` (one manager, #13155: without `MOCK_MANAGERS=1` the MacBook belongs to a second manager and the default assistant does not list it; ~130 sessions: platform 3 Needs you / 35 Unread / 12 Working,
  plus mostly/all-idle spaces; `seen` WS or POST changes Unread→Seen, `GET /mock/seen`, `/mock/reset`),
  `TEST_RUNNER_PERSONA_AGENTS_HUB=http://127.0.0.1:18775 TEST_RUNNER_PERSONA_SHOTS=<directory> TEST_RUNNER_PERSONA_STYLE=light … -only-testing:PersonaUITests/AgentsListTests`, repeat dark.
- `-openDraftsFresh YES` empties every chat's saved draft at launch: `SelectTextTests` read a copy by pasting it into the composer (the runner may not read the app's pasteboard), and a long draft left behind makes the composer tall and moves the chat.
- `-openAgentsFresh YES` clears remembered filter/grouping/compact/collapse at launch. Tests must change these via UI, not fixed launch args which override saved values.
- Grouping menu and long-run cap (`AgentsGroupingTests`, #5766): `PORT=<port> MOCK_AGENTS=1 MOCK_MANAGERS=1 python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_GROUPING_HUB=<mock URL>`; each grouping from the capsule beside the quick filters, By Status kept after a restart, Unread's Show all; `TEST_RUNNER_PERSONA_SHOTS=<directory>` + `TEST_RUNNER_PERSONA_SCHEME=light|dark` + `TEST_RUNNER_PERSONA_STYLE=<name>` for the shots.
- Touch targets (`AgentsTouchTargetUITests`, #3753): `PORT=<port> MOCK_AGENTS=1 MOCK_MANAGERS=1 MOCK_WORKTREES=1 MOCK_ORCA_CHILDREN=1 MOCK_DESKTOP_APPS=1 python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_TOUCH_HUB=<mock URL>`; every grouping in every display, scrolled from the top, checks that each row, heading and fold control is at least 44 pt tall (the fold chevron 44 pt wide too) and prints the heights it found; a second test taps 3 pt inside the top and bottom edges of a repository header, the machine heading, a state's heading, a Codex chat's Subtasks row and N more idle. `TEST_RUNNER_PERSONA_TOUCH_GROUPINGS=repo,state` and `TEST_RUNNER_PERSONA_TOUCH_DISPLAYS=avatar,list` narrow the matrix (28 lists, 7 groupings × 4 displays, take about 15 minutes); it launches in English.
- Inbox title targets (`InboxTitleTargetUITests`, #6576): `PORT=<port> MOCK_MANAGERS=0 python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_MOCK_HUB=<mock URL>`; from the top of the inbox to the end of Done, checks that each section title, Mark All Seen / Clear All, group title, Done's title and Jump To is at least 44 pt tall, and each group's tick while selecting (also at least 44 pt wide, #6658); a second test taps 20 pt from the middle of Needs You's, FYI's, Done's and a group's titles, Jump To and a group's tick (and 18 pt left of the tick's middle), and checks that a tap on Jump To opens its menu without folding Done. It undoes the folds it makes. `TEST_RUNNER_PERSONA_UI_SCHEME=dark`, `TEST_RUNNER_PERSONA_TEXT_SIZE=<UIContentSizeCategory name>` and `TEST_RUNNER_PERSONA_SHOTS=<dir>` for screenshots; about 2 minutes.
- Inbox Jump To races (`InboxJumpToRaceUITests`, #6661): `PORT=<port> MOCK_MANAGERS=0 MOCK_INBOX_HISTORY=busy python3 scripts/mock/mock_hub.py`, `TEST_RUNNER_PERSONA_MOCK_HUB=<mock URL>`. `GET /mock/inbox_done_hold` makes the mock hold every Done page asked with `before` (a group's page) until `GET /mock/inbox_done_release` (at most 60 s), and the app waits that long for it with the DEBUG `-inboxJumpWait <seconds>` (5 s otherwise). It jumps to Done's oldest group with its page held, then jumps to the newest group, drags the list or opens an item over it, lets the page go, and checks the list stayed where it was sent last; about 5 minutes.
- Recent flat mode (`RecentAgentsTests`): ordinary mock (no `MOCK_AGENTS`), `TEST_RUNNER_PERSONA_RECENT_HUB=<mock URL>`,
  `-only-testing:PersonaUITests/RecentAgentsTests`. Real menu switch; cross-project activity order, persistence, read/return, idle/offline history, live reorder, machine filter/search.
  Light/dark on default navigation; per-step `TEST_RUNNER_PERSONA_SHOTS=<directory>`, `TEST_RUNNER_PERSONA_STYLE=light|dark` names.
- `NavigationLink` row accessibility identifiers appear twice (cell/button); count/select nth with `app.buttons.matching(identifier:)`.
- `SearchOpenTests` formerly omitted `-dev.openChat ""`: previous open chat restored, swipe-back couldn't reach list; both failed on master too.
- Both `SearchOpenTests` couldn't find weather header/Add weather row on master (#1051): five pending requests filled first screen, lazy list hadn't built rows. `bringAboveTabBar` scroll to them, back to top before search; after return use row to verify list (original scroll position, filter absent from tree).
- All three `SearchOpenTests` failed against the default mock (#10164): its several assistants give the MacBook to another one, and the Agents list shows only the current assistant's computers (#5587), so no weather row or space was listed and the search found nothing. They run on `MOCK_MANAGERS=1` and fail at launch, naming it, on a hub with several. The folded-space case then cleared the search with the at-rest field's clear button, which that field no longer exposes (it is one element now): it taps the field and ends the search with ✕.
- `ShellAvatarTests` also omitted `-dev.openChat ""`: prior Agents chat restored, no list header/avatar, also failed on master.
- Compact-list shots (`CompactListShots`, demo not mock): All (many spaces), Mac Studio (many unread/idle spaces), Unread, Needs you, Mac mini (all idle),
  by-state, card comparison; all three text sizes (`-ui.textSize small|standard|large`; `TEST_RUNNER_PERSONA_TEXT_SIZES=standard` one only).
  `TEST_RUNNER_PERSONA_SHOTS=<directory> TEST_RUNNER_PERSONA_STYLE=light … -only-testing:PersonaUITests/CompactListShots`, repeat dark.
  Before/after: put same test file in `git worktree add --detach <directory> origin/main`, same data both sides.
- Computer sections (#2108, `AgentsByMachineTests`): default three-computer mock (`TEST_RUNNER_PERSONA_MOCK_HUB`), repository/project modes section by computer, hub order,
  no computer name repeated in group headers, computer title collapses whole section, machine filter removes headers. Repository/worktree inference: `AgentRepoTreeTests`.
  `MOCK_WORKTREES=1`: weather widget Agent in `.worktrees/widget` (idle peer),
  idle in `.claude/worktrees/fix-crash`, all-idle notes repo on MacBook. Both groupings, light/dark, all three renderings (default, `-ui.style beautiful`, compact).
  `MOCK_SHARED_FOLDER=1` (#5715): Mac Studio's `atlas` folder is claimed by two repositories, its own three Agents' and a
  Codex App chat's that names `/Users/me/code`; each worktree line's count matches the Agents under it.
  `-openWelcome YES` removes prior pairing (Keychain hub beats demo); `-demo.on YES` enters demo.
  All `launchPersona()` / `launchPinned()` launches auto-add `-openWelcome YES` when demo on without `-pairURL`, never reuse previous mock pairing.

### Stopping/closing space tabs (`SiblingTabsTests`)

- Ordinary mock, dedicated port/simulator: `PORT=<port> python3 scripts/mock/mock_hub.py`, then
  `TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/SiblingTabsTests`.
  xcodebuild variables need `TEST_RUNNER_`; test process reads stripped `PERSONA_MOCK_HUB`. Passing only the latter skips the suite.
- Verify swipe actions, long-press menu, Working cancellation, failed close retaining tab/confirmation, current close switches neighbor, other close doesn't switch, last close returns.
  Run existing create/switch regressions too; inspect light/dark. `sibling-*` attachments in `.xcresult`,
  export `xcrun xcresulttool export attachments --path <result> --output-path <directory>`; don't swallow failures writing directly from test process to host `/tmp`.
- `GET /mock/session_close` returns attempts/closed targets; `?fail=1` returns 503 unchanged; `?occupied=agent|command|shell` refuses a close with what the stopped Agent's terminal holds now and a `close_token`, and closes it once that token comes back as `terminal_token` (#22965). `/mock/reset` resets.
  `python3 -I scripts/mock/test_session_close_mock.py` checks retained history, other Agents unchanged, failure/reset.
- Never close real-hub sessions for tests; command exit 0 doesn't replace checking actual run/skip counts.

### Live updates don't interrupt interaction (`LiveUpdateTests`)

Constant hub updates must preserve ongoing actions: Agents ⋯ menu scrolled to machine stays open without jumping, long-press menu remains, mid-list rows stay,
search text/keyboard remain, a row's ⋯ menu stays open (#1244: rows no longer swipe); expanded work card and full-screen screenshot in working chat remain open.
Each case records body counts/main-thread time per push (`PERF` logs/attachments, before/after in `docs/archive/apple/live-updates.md`).

- Mock: `PORT=18797 MOCK_AGENTS=1 MOCK_CHURN=1 MOCK_MANAGERS=1 python3 scripts/mock/mock_hub.py &`.
  One manager keeps the MacBook on the default assistant's Agents list (#13574, #22027).
  `GET /mock/churn?n=12&ms=400` pushes n rounds (each machine's session list—working text changes,
  two working Agents alternate newest—machine list, one new step per open chat, reply every 4 rounds). `&steps=N` steps/chat/round; `&final=1` ends turn after pushes (final reply, Working→done); `/mock/churned` progress. `MOCK_CHURN=1` adds first-chat screenshot +5 machines (menu scroll). `&inbox=1` changes Inbox/pending items each round; `&waiting=1` adds waiting Agent,
  answered next round (badge changes; real hub pushes these continually, session-only tests miss badge-driven rebuilds, `docs/archive/apple/live-updates.md` ("It came back")).
- `TEST_RUNNER_PERSONA_CHURN_HUB=http://127.0.0.1:18797 xcodebuild test … -only-testing:PersonaUITests/LiveUpdateTests`.
- Run the default navigation: compact iPhone uses the shell; regular-width iPad keeps its sidebar. `launchPersona()` does not choose navigation.
  `LiveUpdateTests`, `ChatFollowTests`, `ScrollUnderPushTests` must preserve these defaults in both styles.

### Pushes while scrolling (`ScrollUnderPushTests`)

During finger drag/inertia, content only follows finger/inertia despite pushes (`docs/archive/apple/live-updates.md` ("Forced refreshes while scrolling")).
Drag/fling Agents, Agent chat, Persona chat ~20 seconds while mock follows real cadence: `/mock/churn?n=10&ms=2000&inbox=1&waiting=1&real=1`,
every 2 seconds. `&real=1` alternates working text between one/two lines and finishes/restarts one Agent every third round (space reorders).

- With `-perfCounts YES`, `PerfScroll` inspects scrolling views per frame.
  - `List` cells, `ScrollView` SwiftUI row layers.
  - Records whole jumps (`jumps`, ≥100 pt also `big`), relative row movements (`moved`), onscreen removal/redraw (`replaced`),
    interrupted inertia (`stopped`), content-height changes (`resized`).
  - Attributes each anomaly to push types arriving within previous 0.6 seconds (`causes`).
  - Anomalies within 0.3 seconds of releasing held updates (after 0.5-second rest or immediate critical update) are `landed`: designed at-rest updates,
    UIKit may defer layout until next touch, not scrolling interruption.
  - Bodies evaluated during scrolling in `bodies`; all under `perf.counts.scroll`.
- Assert `big`, `replaced`, `stopped`, `defaults` = 0; Agents `moved` = 0. Both layouts/styles (`TEST_RUNNER_PERSONA_UI_STYLE=beautiful`).
  - <100 pt jumps happen without pushes (lazy row sizing/synthetic drags), excluded.
  - Glass-card pages like Machines continuously increase `moved` without pushes (effect layers move relative to content); only inspect it on lists.
- Mock: `PORT=18797 MOCK_AGENTS=1 MOCK_CHURN=1 MOCK_LONG_HISTORY=1 python3 scripts/mock/mock_hub.py &` (both chats long enough to scroll),
  `TEST_RUNNER_PERSONA_CHURN_HUB=http://127.0.0.1:18797`.
- First pair once/quit, then launch target page: changed hub pairing restarts App on assistant, ignores `-app.tab`, `-dev.openChat`.

### Stable return from chats (`AgentsReturnTests`)

- Demo mode, `-probes YES`, read `probe.agents-scroll` (`docs/apple/ios-state.md` ("Probes")).
- Cover compact shell and regular-width sidebar, four trips each: search collapsed/expanded × Back/edge swipe.
- Every return frame through 1 second afterwards must satisfy:
  - First row/navigation bar stable (range and adjacent-frame jumps ≤1pt), same as before leaving;
  - Search retains collapsed/expanded state;
  - Navigation-container y and top safe area unchanged.
- Both styles (`TEST_RUNNER_PERSONA_UI_STYLE=beautiful`). #340: shell return previously slid list down, auto-expanded search, bounced up 52pt.

### Truth and timeliness (`ScreenTruthTests`)

Displayed state must match hub promptly (`docs/apple/ios-state.md` ("Truth and timeliness")).

- `-probes YES`; `probe.agents-list` exports each visible Agent state/last line/questions; `probe.connection` header connection state.
  Each has `at` (last change), compared to push time.
- Mock:
  - `/mock/truth` current authoritative data;
  - `/mock/bump?what=rev|last|needs|ask|resolve|heartbeat` changes one thing, pushes whole-machine sessions/question like hub (`heartbeat`: only the machines' `last_seen`, as a `machines` push).
- Cases/limits:
  - Consistent at rest;
  - During touch, Needs you/questions visible ≤1 s;
  - Last line lands ≤0.5 s after release (assert 0.8 s including probe read);
  - Sustained touch still lands ≤5 s (assert 5.5 s);
  - Seeded random sequence (scroll/push/churn/chat navigation/foreground-background/offline pushes) converges ≤8 s; replay `TEST_RUNNER_PERSONA_SEED`;
  - Tap right after fling opens the Agent actually seen;
  - Offline title after 8-second grace (≤11 s), disappears ≤25 s after reconnect: backoff 1,2,4…max 20 s (±20%).
- Both layouts/styles, seeds 7,21,42 each.

### Demo mode (`DemoModeTests`, `DemoHubTests`)

No mock: `TEST_RUNNER_PERSONA_SHOTS=<directory> TEST_RUNNER_PERSONA_STYLE=light xcodebuild test … -only-testing:PersonaUITests/DemoModeTests`, repeat dark.
`testWalkThroughAndLeave` enters demo from pairing (`-openWelcome YES`), walks Agents (filters, compact, Claude send/demo reply, terminal, question answers,
plan, Codex, tables/links), Machines/24-hour charts, Persona (main/sidebar/scheduled tasks), Inbox (Lark/mail),
asserts no "This data isn't available in demo mode" on every page, exits via Settings, still pairing after relaunch. `testStaysAcrossLaunches` verifies demo persists.
Inspect simulator logs for missing `DemoHub` APIs:
`xcrun simctl spawn <udid> log show --last 10m --predicate 'eventMessage CONTAINS "DemoHub miss"'` (empty).
`DemoHubTests` decodes each API via `APIClient`, checks side effects rejected and messages echoed/replied.

- XCUITest still reports `isHittable` for rows covered by filter `safeAreaBar`, taps filter instead (Needs you selected). Scroll below filter/above tabs first,
  drag only one-third screen per step (`swipeUp` overshoots).
- Two Terminal buttons (expanded header under clock, compact header); choose hittable `frame.minY > 40`.

### Assistant live-card snapshots/events (`AssistantLiveViewTests`, #2024)

Dedicated loopback mock: `python3 scripts/mock/assistant_views_hub.py --port 0 --port-file /tmp/view-hub.port`, system-assigned port; read/pass
`TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/AssistantLiveViewTests`.
Fixtures `schema/extension/examples/assistant/progress.json`, `progress-updated.json`: initial version 1, `POST /mock/views/update` pushes 2,
`POST /mock/views/stale` pushes 1 without changing latest snapshot, `POST /mock/views/pin` pushes 2 pinned to the top, with a leading status line, counts and `entry_count` 3, `POST /mock/views/pin-look` the same with `needs_look`, `POST /mock/views/pin-old` without `entry_count` (an older hub), `POST /mock/views/pin-long` the same with its steps listed five times, and `POST /mock/views/pin-new` a newer card that takes the pin. The card's `opened` action (`POST …/views/view_progress/actions`) is counted and clears `needs_look`, as the hub does; `GET /mock/views/opened` reads the count (`AssistantSummaryEntryTests`, #25535, #25581). Actual App checks progress updates in place, one feed row, stale cannot overwrite; light/dark with inspected shots.

`AssistantViewsStoreTests` checks hub-group/chat isolation, monotonic versions, create/snapshot reorder, invalid ownership, reconnect, stale requests after switch, old hub without views.
`AssistantViewActionStateTests` checks revision ordering of `view_actions`/`assistant_view_action`, preserving selected content/answered state, old formats/other-event action fields, reconnect send recovery.
`AssistantViewModelTests`, `AssistantViewAPITests`: pinned confirmation version, one send per choice, unknown retries original CID, other-device records win, no auto-version-change/retry after 409 `view_changed`, ordinary actions can't override with reply. `AssistantActionSourceTests` strictly parses final source tag; code examples/bad tags/extra fields retained verbatim. `WatchAssistantFeedTests`: new fallback remains at creation location, stale can't overwrite, HTML never executes.

### Main-chat rich UI interactions/shared samples (`AssistantRichCardTests`, #2024)

`python3 scripts/mock/assistant_rich_ui_hub.py --port 0 --port-file /tmp/rich-ui-hub.port` runs an isolated loopback fixture, never real main chats/accounts. Pass port through `TEST_RUNNER_PERSONA_MOCK_HUB`. Watch shots use another instance with `--watch`, only synthetic assistant session; pass its `-pairURL`, `-openWatchItem session`, never alter running iOS fixture.

- Forms: fill, native confirmation, submit once, selected/source display, feed restores submitted values after restart.
- Body cards: shared fence parsing creates item id/ordinal key; another-device selection event prevents resubmission.
- Confirmation race: server version changes without event; stale confirmation returns `view_changed`, no reply sent; draft retained, new confirmation submits new version.
- `testAllSharedSamplesAreVisibleAndCaptured` reads decision/comparison/progress/form/chart/HTML samples individually. Pin each `AppStyle` via `TEST_RUNNER_PERSONA_UI_STYLE`, run light/dark and inspect. HTML without execution-security acceptance must use fallback; API feature isn't permission to execute.

### Assistant HTML cards (`HTMLCardTests`, `AssistantHTMLCardTests`, #2025)

No hub: `-showSampleHTMLCard YES` opens two samples (manual Run, auto-run when visible), inspect light/dark. `-showSampleHTMLCard open` link-confirmation sample.
`xcodebuild test … -only-testing:PersonaUITests/HTMLCardTests` clicks Choose B: native confirmation shows exact outgoing text, no second prompt after send (one reply/card); Run/Stop switch correctly.
Links also confirm first; cancellation suppresses further prompts in that run, rerun may ask again. Selected cards still open links; links don't consume the one reply choice.
`AssistantHTMLCardTests` uses real sandbox WKWebView: local listener receives no fetch/XHR/images/styles/iframe/WebSocket/beacon/`window.open`/navigation;
`document.cookie` empty, `window.persona` immutable, only current instance's main-frame `reply` / `open` to `persona` accepted. Unsandboxed same-page positive control reaches port.
Controlled rule-list compilation proves stale completion can't replace newer page, destroyed view doesn't load late compilation. No rules, no assistant HTML. Visibility/tab/foreground lifecycle releases WebViews; `onAppear` doesn't establish continued visibility.

### Mac HTML sandbox normal matrix (#2025)

First `eval "$(python3 scripts/persona_config.py env)"`, then `python3 scripts/test/mac_html_security.py --output /tmp/<new acceptance directory>`. Directory must not exist; never overwrite success/failure evidence. Driver extracts request types/Coordinator unchanged from current `AssistantHTMLCard.swift`, records full-file/extraction/test hashes; reuses security tests, replacing UIKit window with hidden nonactivating AppKit window, adding idle listener, five resource-probe rounds, bounded Mac network positive controls.

Build/tests use `~/.local/bin/xcode-slot`, temporary HOME/cache. Queue budget 3600 seconds separate from run budget (125 queue timeout, 124 execution timeout). Worker detaches once from Agent process tree to avoid port-discovery interference; no User-Agent filtering or stopping real node. Listener/JS callbacks have deadlines; outer harness records/cleans actual PID/PGID, prints success/failure/timeout terminal states. Afterwards removes only this `.build`, HOME/cache; source/manifest/log/XML retained.

Normal matrix proves exact Coordinator networking/navigation/bridge/public termination-callback recovery only, not full SwiftUI/`NSViewRepresentable` wiring, actual OS process killing, immediate CPU/physical-memory recovery or hard quotas. Shared login sessions never run literal loops; that needs a disposable Mac VM/dedicated login externally destroyable. Passing normal matrix doesn't enable Mac execution gate, change production or trigger TestFlight.

### Multiple hubs (`MultiHubTests`, [multi-hub.md](../protocol/multi-hub.md))

Three mock hubs model two groups, one with two hubs: A alone (Home), B/C linked (Work), C owns MacBook. Both groups reuse machine/session/interaction ids,
so wrong-hub routing is obvious. Mesh fields (`MOCK_HUB_ID`, `MOCK_HUB_NAME`, `MOCK_MESH_PEERS`, `MOCK_MACHINE_OWNER`,
`MOCK_MACHINE_NAMES`, `MOCK_MACHINES_KEEP`, `GET /mock/mesh`) documented at file top; unset output unchanged (`scripts/mock/test_mock_hub_mesh.py`).

```sh
PORT=18760 MOCK_HUB_ID=hub-a MOCK_HUB_NAME=Home MOCK_TURN_IMAGES=many python3 scripts/mock/mock_hub.py &
PORT=18761 MOCK_HUB_ID=hub-b MOCK_HUB_NAME=Work \
  MOCK_MESH_PEERS='[{"hub_id":"hub-c","name":"Work 2","endpoints":["http://127.0.0.1:18762"]}]' \
  MOCK_MACHINE_OWNER='{"macbook":"hub-c"}' MOCK_MACHINES_KEEP=server,macbook \
  MOCK_MACHINE_NAMES='{"server":"Work server","macbook":"Work MacBook"}' python3 scripts/mock/mock_hub.py &
PORT=18762 MOCK_HUB_ID=hub-c MOCK_HUB_NAME="Work 2" \
  MOCK_MESH_PEERS='[{"hub_id":"hub-b","name":"Work","endpoints":["http://127.0.0.1:18761"]}]' \
  MOCK_MACHINE_OWNER='{"server":"hub-b"}' MOCK_MACHINES_KEEP=server,macbook \
  MOCK_MACHINE_NAMES='{"server":"Work server","macbook":"Work MacBook"}' python3 scripts/mock/mock_hub.py &
TEST_RUNNER_PERSONA_HUB_A=http://127.0.0.1:18760 TEST_RUNNER_PERSONA_HUB_B=http://127.0.0.1:18761 \
  TEST_RUNNER_PERSONA_HUB_C=http://127.0.0.1:18762 TEST_RUNNER_PERSONA_HUB_A_TURN_IMAGES=1 \
  xcodebuild test … -only-testing:PersonaUITests/MultiHubTests
```

- Shots: `-pairURL <A> -pairURL2 <B> -pairURL3 <C>` (DEBUG; same address/credentials retains group id across restart), plus
  `-tab dev` merged Agents, `-tab settings -openHubs YES`, `-tab settings -openMachines YES` grouped Machines,
  `-openHub <group id or index>` current hub. `-openSession` accepts `group id|machine/session`, otherwise finds by session.
  On Xcode 27.2 put `--` before direct `simctl launch` DEBUG arguments so they reach `UserDefaults`; `MultiHubTests` uses the same separator.
- Same-group failover: Settings › Hub Connection shows In use; `GET /mock/down?s=40` or stop by port. Within ~10+ seconds another group member becomes In use, title unchanged.
- Rejected group: `GET /mock/reject?s=30` on every member drops its sockets and answers 401 to API handshakes (`s=0` clears). Apply it to every member so the group cannot fail over. `testRevokedGroupSaysPairingExpiredAndOffersPairAgain` verifies the caution dot, reason, Pair Again, and the other group staying In use; screenshots wait for the system icon-change alert to finish disappearing.
- Member-only pairing (`testPairThroughMemberOnlyRoute`, #19592): start two fresh `mock_hub.py` instances for every run (the pairing token trades once) using the `mesh_pair_mock` domain (`scripts/mock/mesh_pair_mock.py`) and pass `TEST_RUNNER_PERSONA_PAIR_CENTER` and `TEST_RUNNER_PERSONA_PAIR_MEMBER`:
  - Center: `PORT=18771 MOCK_HUB_ID=hub-center MOCK_HUB_NAME=Center MOCK_PAIR_TOKEN=jp_mockpair MOCK_MESH_CENTER=hub-center MOCK_MACHINE_NAMES='{"server":"中心服务器"}' python3 scripts/mock/mock_hub.py &`
  - Member: `PORT=18772 MOCK_HUB_ID=hub-member MOCK_HUB_NAME=Member MOCK_MESH_CENTER=hub-center MOCK_MESH_FORWARD=http://127.0.0.1:18771 python3 scripts/mock/mock_hub.py &`
  - Run `TEST_RUNNER_PERSONA_PAIR_CENTER=http://127.0.0.1:18771 TEST_RUNNER_PERSONA_PAIR_MEMBER=http://127.0.0.1:18772 xcodebuild test … -only-testing:PersonaUITests/MultiHubTests/testPairThroughMemberOnlyRoute` (the test marks direct center access down with `/mock/down?s=180` while `X-Mock-Via-Member: 1` forwarded traffic succeeds; confirms the engine step, which names the center's hub machine and saves with a `PUT` the member relays; checks the member's `/mock/hits` for the token trade, the WebSocket and that `PUT`; verifies cold relaunch via the member, then clears `/mock/down?s=0`, makes the member's answers two seconds late with `/mock/delay?s=2` and verifies that the next connection, when the app comes back to the front, takes the center: routing is RTT-first since #25245, so on loopback, where both answer alike, the app would rightly stay on the member). The mock center does not list its member in `hello.mesh`, so the test exercises the member candidate the app learns from `via`; once back on the center, the Member row is gone from Settings › Hub Connection, where a real center, which lists its members, keeps it.
- One-group zero change: build DEBUG before in detached worktree, same mock/group args/status bar/clock, 14 pages × light/dark;
  repeat after, pixel compare. Repeated shots from same build identify noise (system spinner/Liquid Glass highlights vary per launch); exclude noise, inspect remaining differences.
  Only allowed change: hub row added to Settings Server section.

### Switching hubs (`HubSwitchSidebarTests`, #11657)

Two mock hubs, each a group of its own with data of its own, check that the iPhone's sidebar follows the current hub in both layouts: Persona's chats
(Home's mock titles, Work's `MOCK_TITLES=1` titles) and the Agents list narrowed to one hub (`服务器 · Home`, `Work server · Work`).
The hub is switched in the sidebar's assistant switcher (its hub group, #12594), and the conversation's menu is checked to have no hub section.

```sh
PORT=18870 MOCK_HUB_ID=hub-home MOCK_HUB_NAME=Home python3 scripts/mock/mock_hub.py &
PORT=18871 MOCK_HUB_ID=hub-work MOCK_HUB_NAME=Work MOCK_TITLES=1 \
  MOCK_MACHINE_NAMES='{"server":"Work server","macbook":"Work MacBook"}' python3 scripts/mock/mock_hub.py &
TEST_RUNNER_PERSONA_HUB_A=http://127.0.0.1:18870 TEST_RUNNER_PERSONA_HUB_B=http://127.0.0.1:18871 TEST_RUNNER_PERSONA_HUB_B_TITLES=1 \
  TEST_RUNNER_PERSONA_SCHEME=light TEST_RUNNER_PERSONA_SHOTS=<directory> \
  xcodebuild test … -only-testing:PersonaUITests/HubSwitchSidebarTests
```

Both hubs also run with `MOCK_SESSIONS_LIST=1` (bounded lists, as current hubs have them); the test is the same.

### All-day recording (`RecordingDayUITests`)

The phone's side of all-day recording (`docs/apple/recording.md` "All-day recording (Apple)") against the mock hub, with made-up days standing in for the watch: a simulator pair can't record a day or deliver its files.

```sh
PORT=<dedicated port> python3 scripts/mock/mock_hub.py &
TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> TEST_RUNNER_PERSONA_SHOTS=<directory> TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light \
  xcodebuild test … -only-testing:PersonaUITests/RecordingDayUITests
```

- The mock lists `recording_day` and writes recaps by default (`MOCK_NO_RECORDING_DAY=1` turns the flag off, `MOCK_DAY_RECAP=ready|pending|failed|none` sets the recap). `POST /mock/recording_day {"on", "recap"}` switches either before a launch (`GET` reads it back); each test starts with it and with `POST /mock/recording_minutes`, which forgets the stored recordings. The test reads what the phone uploaded from `/mock/recordings` (`next`, `coverage`, `complete`, the segments) and the recap's version from `GET /api/v1/kb/recordings/{id}`. `python3 scripts/mock/test_recording_day_mock.py` checks the mock against the contract.
- Launch: `-pairURL <the mock's pair link> -tab assistant -openShellPage recordings` with `-showDaySample today|paused|recap|pending|failed|consent` (yesterday's day in Recent Recordings and today's in Today, transcribed and stored as the watch would send them, so the phone uploads them as real days; `consent`: a user who hasn't agreed), `-openDayRecap YES` to open the past day's page. `-openDayCatchUp YES` runs the background catch-up at launch, which the simulator never schedules.
- Covered: the Today section's switch mirroring the watch and today's day listed once, paused by a call, the consent sheet before the first start (Not Now, the switch asking first, Agree), Erase Last 10 Minutes reaching the hub as an erased gap, the recap ready (a time chip opening the transcript at its line), being written and failed with Retry, the largest text size, a page without all-day recording unchanged, and a hub without the flag. Screenshots go to `TEST_RUNNER_PERSONA_SHOTS` as `allday-<appearance>-<name>.png`; run once per appearance (switch it with `simctl ui`).
- The watch's side has no UI test: screenshot it with the watch arguments in the End-to-end table's Watch row. `RecordingDayStreamTests` (unit tests) runs the watch-to-phone stream in process.

## SSH tunnels (`apple/Packages/PersonaSSH`, [network.md](network.md#connecting-to-hub-through-ssh-fallback-when-direct-access-fails))

**Package tests** (real sshd + mock hub, no root, no local SSH-config changes):

Apple CI runs this complete suite in `scripts/ci/apple.sh`'s `all`, `ios` and `packages` lanes before the app builds (#11671),
from its disposable source snapshot with a separate SwiftPM scratch directory. No integration case is skipped or allowed to fail.

```sh
cd apple/Packages/PersonaSSH
DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer swift test   # Command Line Tools lacks Testing module
```

Each case starts `/usr/sbin/sshd -D` in a temporary directory (current user, random loopback port, own host key/authorized_keys with `restrict,port-forwarding,permitopen=`),
plus mock hub (`PORT=0`). Covers success/20 concurrent requests, first-use fingerprint confirmation matching `ssh-keygen -lf`, changed fingerprint rejection/no autoretry,
unauthorized key, unreachable target, denied permitopen, unreachable server, automatic redial after killed session, server restart/backoff recovery with same local port, WS hello/ping/pong, no listener after stop.
About 7 seconds. `swift test` output arrives at end; `PERSONA_SSH_TRACE=<file>` logs fixture starts/stops live.

**End-to-end** (real hub): dedicated local sshd as above, `ListenAddress 127.0.0.1`, authorized_keys only `permitopen="<hub address>:18660"`;
simulator DEBUG args:

```sh
# base64 SSHRoute JSON (Shared/HubTransport.swift); raw JSON would be parsed as plist
SEED=$(python3 -c 'import base64,json;print(base64.b64encode(json.dumps({"host":"127.0.0.1","port":<sshd port>,"user":"<user>",
  "target_host":"<hub address>","target_port":18660,"host_key":"SHA256:…","always":False}).encode()).decode())')
scripts/app/personactl.py launch -- -pairURL "persona://pair?url=<unreachable direct address>&token=<token>" -seedSSHTunnel "$SEED" -tab settings -openSSHTunnel YES
```

Read App-generated public key via `personactl.py find --id ssh.publicKey` (or test key `-seedSSHKey`). Unreachable pairing URL (e.g. `http://hub.invalid:18660`) tests fallback; `"always": true` with real hub URL tests Always use SSH.
Kill sshd session (`pgrep -P <sshd>` plus descendants; privilege-separation socket in child) for reconnect; replace host key for rejection.

**Tunnel-pairing UI** (`SSHTunnelPairingTests`, skips without env below): pairing address/token→Connect via SSH tunnel/server→system fingerprint confirmation/Trust and Save→Connect.

```sh
TEST_RUNNER_PERSONA_SSH_HOST=127.0.0.1 TEST_RUNNER_PERSONA_SSH_PORT=<sshd port> TEST_RUNNER_PERSONA_SSH_USER=<user> \
TEST_RUNNER_PERSONA_SSH_TARGET_HOST=<hub address> TEST_RUNNER_PERSONA_SSH_TARGET_PORT=18660 TEST_RUNNER_PERSONA_SSH_FP=SHA256:… \
TEST_RUNNER_PERSONA_SSH_KEY=<test key seed base64> TEST_RUNNER_PERSONA_SSH_HUB_URL=http://hub.invalid:18660 TEST_RUNNER_PERSONA_SSH_HUB_TOKEN=<token> \
xcodebuild test … -only-testing:PersonaUITests/SSHTunnelPairingTests
```

## iOS compatibility verification (unchanged App, hub changes)

After hub pairing/auth/WebSocket changes, connect current unchanged iOS App to local test hub (used for 2026-10-31 P0, `docs/operations/testing.md`):

- Build by simulator id (`-destination id=<udid>`, like `scripts/app/sim.sh`). Don't `-sdk iphonesimulator`: it builds watch target as iPhone too,
  both products `Persona.app`, Multiple commands produce. Without team use `CODE_SIGN_STYLE=Manual CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=`.
- DEBUG `-pairURL` skips pairing-token/device-token exchange (`DeviceCredentials.swift`). Verify upgrade by launching with `-pairURL` once
  (Keychain config), then cold-launch no arguments for real `upgradeCredentials()`; inspect new `device_tokens` row and `pair_tokens.used_at`.
- iOS 27 `simctl openurl persona://pair?...` prompts Open in Persona, not script-clickable; don't pair this way.
- Simulator Keychain survives uninstall: second pairing may use old credentials; use new simulator or disconnect in App first.

## herdr integration

`./scripts/test/test-herdr.sh` starts independent headless `herdr --session persona-test-<pid> server`, unrelated to active herdr,
stopped by name afterwards. `herdrlive` tests compare socket/CLI, events; launch claude in new temporary directory,
verify trust dialog detected (`dialog_open` refusal), option answers (rev check, keys from current screen), empty input allowed, draft refused
(`input_draft`), unrelated text not cleared, clearing seen draft allows send. Without local Go, cross-build test binary on hub/copy back.
Requires herdr/claude locally (claude starts but receives no message).

First-prompt image delivery has a separate opt-in real-Agent test (`server/internal/node/firstprompt_live_test.go`,
#4794). Start your own named `herdr --session persona-firstprompt-<unique> server`; set `HERDR_SESSION` to that
name and `HERDR_SOCKET_PATH` to its socket, never the active server's. Then, from `server/`, run:

```sh
PERSONA_LIVE_FIRST_PROMPT=1 PERSONA_LIVE_LAUNCHER=<launcher> \
  go test -tags herdrlive -run '^TestLiveFirstPrompt$' ./internal/node -v -timeout 6m
```

It starts disposable Claude Agents in temporary directories/profiles, with no Persona hooks or hub/node service
changes, and sends a synthetic 768×768 PNG plus multiline text through `firstPrompt`. A launcher's first Bypass
Permissions confirmation is accepted only in its disposable test profile. The normal case uses real
`agent.prompt`; the fault-injected case pastes into the real terminal but omits initial Enter and swallows one
recovery Enter. Both require exactly one user prompt and image in the transcript, a model reply, and an empty
input box. `PERSONA_LIVE_ARTIFACTS=<existing directory outside the repo>` keeps redacted ANSI captures and JSON
receipts. Stop the test server by its exact session name afterwards. A fault-injected pass proves recovery, not
that the normal case reproduced the original timing race.

### Throwaway hubs and herdr (#10114)

A throwaway hub (`personad hub run` under an isolated `HOME` / `PERSONA_HOME`) whose machine is `kind: local` starts a
node, and that node starts herdr's headless server under the test `HOME` when none answers there (`herdr_autostart`).
Give such a machine `"herdr_autostart": false` (and `"botmux": false`) unless the check needs herdr, as
`scripts/test/node_reload_lab.py` does. Since #10114 a stdio node stops, as it exits, a herdr server it started itself
that has no panes (`StopUnusedHerdr`, `server/internal/node/herdrstart.go`); a server with panes stays. A cleanup
still ends by checking `ps eww` for processes whose `HOME` is the test's, and stops any it finds through their own
socket (`HERDR_SOCKET_PATH=<test socket> herdr server stop`), never the user's herdr.

### Switching an ssh computer to Persona Link (#10662)

`scripts/test/link_switch_e2e.py --bin <dir> --scenario success|rollback|linger_off` runs a switch end to end, as in
[link.md](link.md) "Switching from SSH". `<dir>` holds linux/amd64 `personad` and `persona-link` of one version. Each run is
disposable:

- a throwaway hub and its manager under an isolated `HOME` / `PERSONA_HOME`, with TLS on the docker bridge address;
- a Postgres container;
- a systemd container as the computer, which runs `--privileged --cgroupns=private` because systemd needs a writable cgroup.
  Without that flag it exits at once.

The hub reaches the computer over ssh only through a wrapper with its own config, key and known_hosts, so the user's `~/.ssh` is
never read. The containers (`--prefix`), the network and the key are removed at the end.

- `rollback` cuts the computer's route to the hub (`ip route add prohibit`). It sits on a network of its own, so ssh replies still
  get through. The run checks the switch fails, the kind is ssh again, nothing it installed is left, and the computer answers over
  ssh.
- `linger_off` leaves linger off and expects a refusal at the check, with nothing changed on the computer.
- `--node-service` gives the computer its own resident node service first. A switch must leave it as it was, and so
  must a rollback.
- `hub_pause` is `rollback` with the hub's slot process stopped (SIGSTOP) right after its begin, for `--pause` seconds
  (150). Until the hub is running again, Persona Link must stay on the computer; the rollback must then finish and be
  confirmed.
- Every scenario checks the pairing secret is not in the hub's log or the manager's record.
- `--hold <seconds>` keeps it all up afterwards, for screenshots of the web app (`--web web/dist`).

## Codex integration

`./scripts/test/test-codex.sh` tests real Codex question/approval cards (`docs/integrations/codex.md` ("Questions and approvals")), independent `persona-codex-<pid>` herdr
(stopped by name), temporary git repo, same node `codexAnswer` code, checks rollout/screens per case:
async questions (empty input/draft/0.163 expanded panel/already answered on computer), approvals (direct/scrolled/other tab foreground/transcript pager
with denial reason/already answered), question then approval, two Plan questions (option/free text).

- `PERSONA_CODEX_BINS="codex /path/to/other/codex"` versions, e.g. temporary npm `@openai/codex@0.163.0`;
  `PERSONA_CODEX_ARGS="-m <model>"` usable authenticated model (ChatGPT login not all models); `PERSONA_CODEX_ROUNDS` default 2;
  `PERSONA_CODEX_COLS=64` also narrow-window runs (`stty cols`, headless splits don't narrow); `PERSONA_CODEX_CASES=a,b` selected cases.
- Uses own `~/.codex` login, real tiny model calls. Trust writes `~/.codex/config.toml`, rollouts in `~/.codex/sessions`;
  both cleaned on exit. No local Go: cross-build on hub/copy back.
- `PERSONA_CODEX_DAEMON_BINS="<0.163 codex>"` daemon route (`docs/integrations/codex.md` ("Sessions on the daemon")): tests own
  `codex app-server --listen unix://<temporary directory>/app.sock`, restartable child, never active daemon. TUI `--remote … -C <directory> -s read-only`,
  node discovery disabled, only this app-server, fake hub answers/withdraws cards. Async/blocking questions, command/edit/permission approvals, denial reasons,
  computer-first/phone-first/simultaneous answers, restart, draft send; first `PERSONA_CODEX_BINS` (e.g. 0.153) alongside confirms terminal route.
  Permission tests enable `features.request_permissions_tool` in test app-server.
- Phone start (`TestLiveCodexStart`, `docs/integrations/codex.md` ("Starting from the phone")): real `session.start`, first message quotes/newlines/`$`/backticks/Chinese/thousands of characters.
  Each daemon binary via `--remote` on own server (app-server route), same with `-c` (terminal route, Connection explanation), first BINS (0.153).
  Each round: reply ≤60 s, correct thread, exact rollout first message, one session/pane,
  correct route, second phone message received after first reply; missing-command launcher errors immediately. Needs local personad (`codex-start`), built by script.
  Don't run no-argument 0.163; it joins/starts active daemon. `PERSONA_CODEX_TESTS="cards daemon start"` selects, default all.
- Each round/case prints `LIVE <version> round <n> <case>: ok in <seconds>`, failure screen; final `RESULT all: passed|FAILED`.
  Codex model-service errors (e.g. Selected model is at capacity, not Persona) log `SERVICE-RETRY` and rerun once;
  each RESULT reports retry count—include in stability reports, not pretend absent.

## Isolated Orca runtime (#17058)

Orca's writes are tested against the fake runtime (`server/internal/orcart/orcarttest`, which checks every request
against Orca's schema), and the `orcalive` test only reads the Orca that runs on the computer. The `orcaiso` tests
write to a real Orca without touching the user's: each starts its own headless Orca server with a temporary HOME,
profile and loopback port, and drives Persona's own Orca host and client against it
(`server/internal/node/hostorca_iso_test.go`):

- **Start, type, keys, close**: open a terminal for a start in a throwaway Git repository Orca holds (`repo.add`),
  check that a shell at rest takes no typed text and that a second start in the terminal is refused, start `cat`, type
  a line and press Enter (the screen shows it twice), ctrl+c back to the shell, and close the terminal.
- **Split, rename, close tab**: split a pane and close the new one, rename the tab (Orca's tab model has the new name),
  open a second tab and close it whole, and rename the worktree.
- **Worktree**: make a worktree through Orca (New worktree…), then remove it as an Agent's worktree is removed
  (`worktree.rm`, the branch kept).
- **Phone's size** (#19324): fit a shell's terminal to 60 × 20 through the node (the window size of its tty follows,
  the fit is on disk), let go (the computer's size and no record back), fit again and take it back with Orca's own
  restore (`terminal.restoreFit`): noticed as taken back, with nothing of Persona's left to give back.
- **Folder project's worktree** (#13363): a Git repository Orca holds as a folder project gets its task worktree from
  Git, listed under the folder project's workspace and with no directory-level workspace made; a terminal opens in it
  by its id, and removing it as an Agent's worktree removes the checkout with git and has Orca forget its project
  (`repo.rm`), the branch and the source folder kept.
- **Antigravity CLI (#16531)**: start the installed `agy` in a terminal, fresh in the temporary HOME (signed out, so it
  stops at its sign-in screen: nothing signs in, no model is called, its self-update is off), holding a conversation's
  `presence/<conversation>.lock` as an agy with that conversation open does. Check that the process scan finds the
  agy binary in front, the node reads the conversation from the lock (`/proc/<pid>/fd`, `/proc/locks`), the
  companion's `agy-<conversation>` row merges into the pane's, a message for it goes to the pane (refused there as
  `dialog_open` while Orca reads the sign-in as waiting on the user, nothing typed) instead of `agy_in_terminal`, and
  closing the terminal frees the lock for the companion. A signed-out agy takes no message, so a stand-in Persona sees
  as agy (`exec -a agy cat`, holding the same lock) gets one in a second terminal: it shows on the screen, and the
  send is confirmed once the conversation records it. Skipped without `agy` (`PERSONA_ORCA_ISO_AGY`, else `PATH`) or
  `flock`.
- **A chat's waiting messages** (#41192, `TestOrcaIsolatedChatQueue` in
  `server/internal/node/agentexec/termhost/orcahost/bridge_queue_iso_test.go`): a chat whose agent is a stand-in the test
  binary plays (`orcaisotest.ChatAgent`: no model, no account, no network), once as an agent that takes a message into its
  running turn and once as one that does not. Through the Orca bridge, messages sent while it works wait and are listed;
  one is taken back with its picture, two change places, the next is sent now, one is sent for the running turn, and a
  queue held by a stop goes on. Each message reaches the agent once, also one sent again, and shows once. Run it with the
  command below and `./internal/node/agentexec/termhost/orcahost/` for the package.
- **Inline visuals** (#41194, `TestOrcaIsolatedVisual` in
  `server/internal/node/agentexec/termhost/orcahost/visual_iso_test.go`): a chat made without an agent, a page and
  pictures written into its folder. Orca gives the page and the pictures of that folder, for the chat closed too, and
  refuses a picture elsewhere, a link to one, a page that is gone and a chat it does not have. Run it with the command
  below and `./internal/node/agentexec/termhost/orcahost/` for the package.
- **Real bots** (#41200, `TestOrcaIsolatedBots` in
  `server/internal/node/agentexec/termhost/orcahost/bots_iso_test.go`): seeds two bots with non-Latin names (folders
  `bot` and `bot-2`, both Home Chats titled `"Home"`, one paused) into the throwaway profile before Orca's first start
  (`orcaisotest.WithBots`), with a stand-in playing each bot's agent (`orcaisotest.ChatAgent`: no model, no account, no
  network). Through the Orca bridge it proves: Home Chats and folder workspaces take each bot's name, the roster
  reports states and needs, a turn's tool call and output appear in the journal, a chunked `NO_REPLY` written while the
  chat is watched (`session.watch`) leaves neither `"NO"` nor `"NO_REPLY"` in the open chat, row or roster once the
  turn ends, and a bot question raises one card whose answer leaves the bot's row at once (while Orca still lists the
  item as `needs-you`), reaches the bot's chat once, and lets the next question raise its own card. Run it with the
  command below and `./internal/node/agentexec/termhost/orcahost/` for the package.
- **Rewinding with files** (#41573, `TestOrcaIsolatedRewindFiles` in
  `server/internal/node/agentexec/termhost/orcahost/bridge_rewind_iso_test.go`): a chat running `orcaisotest.ChatAgent`
  edits files across turns in the throwaway Git repository. Through the bridge, `session.rewind` with
  `code_and_conversation` restores both the conversation and the files (removing a file added in a later turn); while a
  second chat works in the same folder, a file rewind is refused as `rewind_busy` while a `conversation`-only rewind
  succeeds and leaves the files untouched. Run it with the command below and
  `./internal/node/agentexec/termhost/orcahost/` for the package.
- **Refusal**: metadata of another profile, a socket outside the temporary root, no local socket, or a process with
  another HOME is refused before anything is written (needs no server).
- **Claude's box probe** (#17042, `server/internal/node/hostorca_iso_claude_test.go`), only with
  `PERSONA_ORCA_ISO_CLAUDE=<Claude Code binary>`: Claude Code runs in a terminal of the isolated runtime against a
  stand-in Messages API on loopback with a placeholder key (no model, no account, nothing of your `~/.claude`), answers
  two turns so its grey suggestion shows, and the box probe must read the suggestion as one, leave a typed draft (one
  line, ending in spaces, two lines) exactly as it was, submit nothing, and let `/effort` in after it. The send check
  (#19340, `TestOrcaIsolatedClaudeSend`) goes through the node's check and the host's paste: a message goes in over the
  suggestion, a typed draft refuses it (`input_draft`, `clearable` for one row) and is left exactly as it was, Clear and
  Send clears it and the model gets the message alone, and drafts of several rows (pasted lines, a long line wrapped)
  are neither offered for clearing nor cleared; it logs the check's time (`latency:`) with an empty box and with the
  suggestion.

Run them, Linux only, with an Orca server install (the directory holding `orcad/orcad-server.js` and
`runtimes/node-*/bin/node`; Orca 1.4.277, 1.4.284 and 1.4.322 checked, the `orcahost` bridge tests on 1.4.322), from
`server/`:

```sh
PERSONA_ORCA_ISO_SERVER=<Orca server install> go test -tags orcaiso -run OrcaIsolated ./internal/node/ ./internal/node/agentexec/termhost/orcahost/... -v -timeout 10m
```

Without the variable the tests skip. Safety:

- The server gets an environment of its own (no `ORCA_*` variable, HOME or XDG directory of yours), binds to
  `127.0.0.1` with pairing off (`--no-pairing --refuse-public`), and keeps its metadata in the temporary HOME.
- The client is pinned to that metadata, and the tests refuse to write unless it is under the temporary root and not
  in your home, every local socket it lists is under the temporary root, a process it names has the temporary HOME,
  and the runtime that answers is the one it names. The test process points `ORCA_USER_DATA_PATH` there too, and the
  host's process scan keeps only processes with the temporary HOME, so your agents are never looked at.
- Run it with the `ORCA_*` variables of the shell it starts from unset when that shell is itself in an Orca terminal
  (`for v in $(env | grep -o '^ORCA_[A-Z_]*'); do unset $v; done`): the server and git get environments of their own
  anyway, but nothing else in the test process should see the user's Orca.
- At the end the tests stop the server they started and every process whose `/proc/<pid>/environ` holds the temporary
  HOME (the terminal daemon, its shells, what ran in them), each by PID after checking, never by name, and fail if one
  is left; then they remove the temporary root. A failed run prints the server's log tail.

## New-user copy guard (`scripts/test/test_onboarding_copy.py`, #287)

Beginner-facing copy may not name setup internals ([onboarding.md](../assistant/onboarding.md) 8.1). The banned words and
`SCOPES` / `ALLOW` / `PENDING` are in the test's docstring; run `cd scripts/test && python3 -m unittest -v test_onboarding_copy`.

## Privacy scan

`python3 scripts/privacy_check.py`: repository contents/paths must not contain this machine's private values from `~/.config/persona/config.json`:
hosts, hub addresses, machine names, Apple IDs, emails; `~/.config/persona/private-words.txt` (one per line: internal projects/people/tools,
maintained locally); backtick values in `CLAUDE.local.md`. Also any private IPv4 (except documentation ranges like 192.0.2.0/24) and real-domain emails
(except `example.*`, public mailboxes, public `site/` contact). Reports type and origin only, never value:
`private value (5 chars) from config machines.id, config machines.ssh`, `from private-words.txt`, `from CLAUDE.local.md`, `from the home directory`;
a key that is not a snake_case word or is itself a private value shows as `*` (`config app_store.provisioning_profiles.*`).
Staged and range scans read the files' Git objects in one `git cat-file --batch`, NUL-separated with `-z`; Git before 2.36 has no `-z` there,
and the same requests then go one per line (#3224).
**Ordinary-word config values** (#1065): a machine id like a room's name matches every variable, comment and environment variable of that name
(`_` is a word boundary), blocking whole PRs on that machine. If such a value names nobody, add a `!<word>` line to `private-words.txt`
(case-insensitive); the hint after the hits appears only when one of them can be taken back this way. The waiver goes by value, so it also covers
an ssh alias or URL host spelled the same; it only takes back a config value made of ASCII letters. Anything with a dot, digit, hyphen, `@`, `/` or space
(hosts with a domain, addresses, emails, paths, ids), a word listed plainly in either `private-words.txt`, and the home directory stay private.
A `!` line that is not ASCII letters only is searched as written, with a warning naming its line, not its value. The waiver lives where the values are
read, so every scan that takes them from `privacy_check.py` honours it (the hooks, `merge-pr.sh`, `release.sh`, `scripts/release/check_bundle_privacy.py`).
**App identifiers** (#9461): a reverse-DNS value held only under a `bundle_id`, `application_id` or `app_group` key (`app.bundle_id`, `app.watch_widget_bundle_id`,
`android.application_id`, `app.app_group`, …) matches as a whole identifier, not continued by a letter, digit, `_` or `-`. Everything derived from it
with dots (`group.<id>`, `<id>.watchkitapp.widgets`, `<TEAM ID>.<id>`) still matches; a longer identifier that only starts the same way (`<id>d`,
`<id>-node`, a public default committed on purpose) does not, where a substring match failed every whole-repo scan on that machine. The same value
also held under another key, or listed in `private-words.txt`, keeps the substring match; `scripts/release/check_bundle_privacy.py` keeps its own matching.
**Names blocked on every machine** (#4967): specific vendor and internal-repository names never enter the repo, in any spelling (case, hyphens, underscores, spaces, camel case). Rules live in `BANNED_NAMES` in the script, their only location in the repo.
CI enforces them without private config. Needed capabilities belong in extensions that supply their own names; the main repo uses generic wording ("relay", "extension-provided IM connector"). Test examples concatenate pieces to avoid matching themselves.
A word listed only lowercase/uppercase/titlecase isn't matched across an internal lowercase→uppercase camel boundary (`fooBar`): ordinary-word identifiers (tokens/SF Symbols) can accidentally contain sensitive words, falsely blocking repo scans/web `prebuild` (#3819). To block camelcase too, list a boundary-bearing form (`FooBar`).
**Only tracked files** (`git ls-files`): `git add` new files first or they're missed (2026-11-05, a new design doc's machine id escaped to PR). Every mode reads what Git records: a symlink is its link text, never the file it points to; `--staged`, `--unstaged` and `--range` include type changes (a file turned into a symlink); a tracked file the worktree lacks (sparse checkout, skip-worktree, deleted but not staged) is read from the index.
**Web prebuild scope:** `npm run build` keeps the full tracked-tree scan unless a range is selected. `PRIVACY_CHECK_RANGE=<base>..<head>` (or `CI_BASE_SHA`, forwarded by `scripts/ci/web.sh`) scans that committed range and then the staged and unstaged edits separately. `PRIVACY_GATE=pass` selects `PRIVACY_GATE_RANGE` or the first resolvable main ref; without a known range it conservatively keeps the full scan. Untouched historical files therefore cannot stop Vite and the startup budgets, while every current committed, staged or unstaged change still fails closed.
**Public license attribution emails:** generic email-pattern matches are exempt only for exact notice files, the two SSH license inventories, and the generated offline HTML bundle pinned by `harmony/native/ssh/licenses/public-attribution.json`. The scanner validates that manifest, its inventory-derived notice list, and matching SHA-256 bytes from the same worktree, index, or commit snapshot it scans. A changed, unlisted, malformed, or symlinked file gets the normal email check; configured private values, private words, banned names, and private IPs remain checked in every file. Regenerate the manifest with the offline bundle using `python3 harmony/native/ssh/package-notices.py`.
Not private: loopback (`127.0.0.0/8`, `::1`, `localhost`, including protocol/ports, even configured, e.g. `http://127.0.0.1:<port>` or database `127.0.0.1:<port>`; private addresses with ports still reported), documentation/IETF protocol reserved ranges (`192.0.0.0/24`, SDK uses `192.0.0.192` as cloud metadata), configured Xcode under `/Applications` (same on Macs), defaults already in `config.example.json` (e.g. external group), repo Go module path (GitHub username included),
backtick paths/commands/config keys in `CLAUDE.local.md` (only ID/host/email/IP-like values count), and `site/` contact/site domain
(`app_store.feedback_email`, `privacy_url`, already public for App Store/OAuth). Docs say hub machine/another Mac;
example machine ids `server` / `laptop`. `release.sh` scans before packaging;
precommit hooks: `git config core.hooksPath scripts/hooks` (`pre-commit` staged content, plus `scripts/assets/gen_tokens.py --check` and the token drift tests when `spec/tokens`, `apple/Shared/Design` or the generated Android tokens are staged; `commit-msg` commit message, `pre-push` changed files/messages against the first of `origin/HEAD`, `origin/main`, `origin/master` that shares history with the pushed commit, every file and message of an orphan branch; `pre-push` also checks the trusted Deno adapter, see "Trusted Deno adapter", and refuses a branch under `artifacts/` or `pr-assets/`, see `docs/operations/collaboration.md`, "Screenshots in PRs").
**Message lines** (#1107): `--message <file>` checks every line, Markdown headings included (a PR's title and body become the squash commit's message as they are).
`commit-msg` passes `--commit-msg`, which checks only what `git commit` records: when git opened an editor it skips the comment lines (hints, branch, paths) and everything from the scissors line down (the `commit -v` diff);
a `-m` / `-F` message keeps its `#` lines, so they are checked. It follows git's comment string and `commit.cleanup` (`commit_msg_lines`), but cannot see `--cleanup` or `-v` on the command line; `pre-push` still reads every recorded line.
**Block again before merge** (#3696): `scripts/hooks/merge-pr.sh <PR number>` reads the PR once (`gh pr view --json`), fetches its base and head, runs `privacy_check.py --range <fetched base sha>..<head> --message <file>` on the squash message (`<title> (#N)`, blank line, body)
and `scripts/ci/changed_ratchets.py` on the files the PR changes ("Hosted CI" above), then only passes to `gh pr merge --squash --match-head-commit <head> --subject <title> (#N) --body-file <body>` (exact scanned head and message merge; an edit after the scan does not reach `main`) and deletes a same-repository branch through the API. `--range <base>..<head>` checks changed head-file contents and commit messages, not worktree, in seconds. Tests: `scripts/test/test_merge_pr_sh.py` (fake `gh`).
Why not CI: private values come from local configs unavailable to CI, which only checks generic private-IP/email/npm rules; merge machine must possess values to block them.
2026-11-05–06 six scheduled releases failed initial repo scan because machine-name docs had already been merged directly with `gh pr merge`.

### npm registry guard

Parse full JSON in every `package-lock.json` / `npm-shrinkwrap.json`, checking v1 nested `dependencies` and v2/v3
`packages` `resolved` entries. Remote downloads only official public npm (`https://registry.npmjs.org`, default port/443);
reject other hosts, HTTP, credentials, query/fragment, control characters, backslashes. Valid relative `file:` dependencies/workspace links allowed;
absolute paths, remote authorities, encoded disguised remote paths rejected. Broken JSON, duplicate keys, nonstring `resolved` error; NUL can't make lockfiles skipped as binary.
Independent of local config/private words, reports file/line/type only, never URL. `.invalid` placeholders in rejection tests, no real internal domains.

- Web manual: `cd web && npm run check:privacy`.
- Build `prebuild` automatically scans repo, used for web deployment/public publishing.
- External repository refs: `python3 -B scripts/test/test_external_service_refs.py` (CI privacy job too). Tracked text cannot contain `nwverse/<other repo>` (including `#n`/links) or placeholder paths into another checkout's integration or test-fixture directories. External services connected through APIs only reference public contracts (OpenAPI/docs/error codes). Public dependencies in `ALLOWED_REPOS` with reasons; organization alone (`"publisher": "nwverse"`) doesn't count.
- Python regressions: `python3 -B -m unittest discover -s scripts/release -p 'test*privacy*.py' && python3 -B -m unittest discover -s scripts/test -p 'test_privacy*.py'`; not in `npm test`.
  Includes public Go dependency constants/classification, verification/replace/tool-failure refusal, personal values not hidden by public constants.
  Isolated HOME/Git-config temporary repos test real hooks/staged-worktree differences, never main worktree index/history.
- hooksPath is clone-local; new clones must run `git config`; files existing doesn't mean enabled.

## Trusted Deno adapter

`server/internal/extension/denohost/adapter.mjs` is generated from `adapter.ts`, which bundles `sdk/ts/src`, and is
embedded in `personad`; `TestTrustedAdapterMatchesOfficialSDK` fails while the committed one is not what the sources
build. It went stale on `main` five times (#2171, #2416, #4217, #5862, #5971), each after an `sdk/ts/src` change pushed
without Bun. Two things keep it current (#6001):

- **No identifier minification.** `scripts/gen/deno_adapter.sh` and the test build with `--minify-syntax
  --minify-whitespace`, not `--minify`. Bun's identifier minifier renamed symbols whenever the SDK's set of symbols
  changed, so a type-only edit (#5834, #5934) changed the adapter's bytes but not its code. Now only a change to code
  the adapter bundles changes it (24.9 KB instead of 19.0 KB).
- **`pre-push` checks it.** When the pushed commits change `sdk/ts/src`, `denohost/adapter.ts`, `adapter.mjs` or the
  generator (compared with the same base as the privacy scan; an orphan branch is skipped),
  `scripts/hooks/check-deno-adapter.sh <commit>` builds the adapter from that commit's files, never the worktree, with
  that commit's generator, and compares it with the committed one. A mismatch refuses the push and names the
  regenerate command.
- **Only the pinned Bun counts**: the version `.github/workflows/server-test.yml` pins (1.4.2). Without identifier
  minification another version builds other bytes (1.4.0 renames a shadowed `out` to `out2`). The check uses
  `~/.bun-<version>/node_modules/.bin/bun` or `~/.bun-<version>/bin/bun` when there, else `bun` on PATH.
  **Without Bun it refuses**, and so does another version whose build differs; both name the pinned version and an
  install that leaves the global Bun alone: `npm install --prefix ~/.bun-1.4.2 bun@1.4.2`.
- Fix a refusal: `PATH=~/.bun-1.4.2/node_modules/.bin:$PATH scripts/gen/deno_adapter.sh`, commit `adapter.mjs`, push
  again.
- By hand: `scripts/hooks/check-deno-adapter.sh HEAD`. Tests: `scripts/test/test_check_deno_adapter_sh.py` (a fake
  `bun`, no real Bun needed). `git push --no-verify` skips every hook, the privacy scan included; don't.
- CI does not run this check. `merge-pr.sh` does not either; the test on the hub machine still catches what a push
  without the hooks lets through.

## Expand / collapse (`UnfoldTests`, #1123)

DEBUG `-unfoldTrace YES` measures each unfold/fold (`UnfoldTrace`, `toggleInPlace`, work `toggleWork` / `toggleRun`): for 3 s after tap (a folded work line's steps come from the hub in that time, #3757),
per-frame tapped-row position (`ChatPin`), late frames, longest frame, and drawn views with `-perfCounts YES`, in `probe.unfold`.
Cases toggle work at latest/middle, thinking/tools/BeautifulUI tool capsules inside work; logs `UNFOLD <scenario> <what>: moved … step …`.
At 6 s after launch also measures untapped `idle` control. Mock `MOCK_LONG_HISTORY=1 MOCK_AGENTS=1`.
Each measurement also has the list's content height per frame (`heights`): the frame what opened or closed went in or out.
`ToolFoldTests` (#3005, mock `MOCK_TOOL_TURN=1`, `GET /mock/tool_turn?step=call|result|answer|next|reset` pushes one step of a running agent's turn
at a time; twelve finished exchanges, each with a work line, before it) opens the last turn's tool rows and checks they stay open as a step, the
answer and the next turn arrive, the row tapped last never going down or past the top bar (at the newest end it rises with what comes in, #3757),
and that a closed row's space goes within two frames of the tap.
Each measurement also says where the row was at the tap (`from`), the list's distance from its newest end when it ended (`gap`) and how high a
row there may rise (`top`, `ChatPin.riseTop`). `KeepTappedRowTests` (#3757, docs/design/DESIGN_SYSTEM.md 4.7.1) checks the rule in Persona's chat
(`PERSONA_FOLDS_HUB`: `MOCK_LONG_ASSISTANT=1 MOCK_FOLD_DELAY=2`, its work folded by the hub and fetched when opened, after a 1.5 s hold would be over) and an Agent's
(`PERSONA_MOCK_HUB` at the newest end, as `UnfoldTests`; `PERSONA_TOOL_TURN_HUB` in the middle and at the oldest end, where the long history has
no work line): in the middle and at the oldest end the tapped row stays within 2 pt; at the newest end one opened only
rises, at most to the top bar, the newest end on screen until it gets there, and one closed takes the list back to the newest end.
Run it on an iPhone and on an iPad (the chat beside the sidebar): it finds its rows above the composer, not at a share of the window, and the oldest
end by which messages the list shows, not only where its headers are (#8619).

- Don't query App during measurement: each XCUITest accessibility snapshot occupies main thread; polling 0.1 s makes taps "drop" 15–20 frames, quiet 2.2 s then reading gives 0–3.
  Disable `probe.chat-rows` 10 Hz too (`-unfoldTrace` only draws `probe.unfold`).
- Video frames authoritative (`scripts/diag/stream-scroll/vidpick.swift`); App positions can differ by one frame.
- Measure frame times optimized ("Jank measurement" below); default Debug numbers only relative comparisons.
- Mac no UI tests: `-unfoldTrace YES -showUnfoldLab YES` auto-toggles newest work twice, moves 40 pt into history, twice again;
  `UNFOLD …` to console (`NSUnbufferedIO=YES` or process kill loses buffered output). Same mock, `-openSession` Agent chat.

## First message in new chats (`FirstMessageTests`)

After sending, every 50 ms measure message→input distance (`FIRST <case> <seconds> <distance>`), assert stable (#1911): new assistant chat (New Chat page→chat takeover),
new Agent session (first send while empty, Claude starts after `MOCK_START_SECONDS`), then streamed reply. Mock `MOCK_ASSISTANT_START_SECONDS=2 MOCK_ECHO_SENT=1`.
Video `simctl io recordVideo`, extract `scripts/diag/stream-scroll/vidpick.swift`.

## Scrolling during streaming (`StreamingScrollTests`, frame-by-frame video)

Screenshots/probes aren't enough for streaming stability (probes read SwiftUI positions one beat off screen, docs/lessons/ios.md); record simulator and measure frames.
`SIM=<udid> OUT=/tmp/stream-shots scripts/diag/stream-scroll/run-ios.sh [cases…]` starts mock per case, records video, retrieves `-scrollTrace`;
`scripts/diag/stream-scroll/analyze.sh /tmp/stream-shots` measures displacement/backward jumps/large one-frame changes (reply disappears), plus last-row/input distance in following cases;
`vidpick.swift` extracts timestamps. Cases: long streaming follow, clear→final message, history during stream, ↓, upward drag during stream, running turn, working Agents. Historical native Mac scroll experiments: docs/archive/apple/mac.md ("Scroll experiments").

## Jank measurement (dropped frames)

App measures frame intervals (Time Profiler for attribution, simulator attach requires `--device`, see Agents structural pushes). DEBUG `-showAutoScroll YES` starts after 12 seconds,
scrolls four history segments then four back at fast-swipe speed (3000pt / 2.5s). `FrameStats` writes
`Documents/frames.json`: hitches (>half-frame late), hitch ms/second (ratio), p50/p95/p99, longest frame.

- Optimized Debug (`SWIFT_OPTIMIZATION_LEVEL=-O SWIFT_COMPILATION_MODE=wholemodule`, separate derivedData),
  default -Onone numbers meaningless; same instrumentation on old commit in worktree for control.
- Long chat, `-loadAll YES`; ≥3 runs/version (simulator variance).
- Main-thread attribution: `sample <pid> 18 1 -file out.txt` (built-in, no Instruments authorization), aggregate Main Thread.

2026-10-26 optimization, long "Codex requirements leader" chat, 3 runs: hitch 149–245ms/s→156–171ms/s, longest 0.5–2.4s→0.5–0.9s,
own main-thread samples ~1,900→~400; remaining SwiftUI/CoreText text measurement/glyph drawing for new rows.

### Persona page (long main chat)

`MOCK_LONG_ASSISTANT=1`: 60 turns, each tools + long headed/list/table/code reply; `-app.tab assistant -showAutoScroll YES -perfCounts YES`.
Five segments, `Documents/frames-<segment>.json`: intervals, main-thread `busy_*`,
>50 ms frame times `long`, view `bodies`, push main-thread `push_ms`:

| Segment | Action | Script coordination |
| --- | --- | --- |
| idle | Wait 8 s | `GET /mock/churn?n=14&ms=500`, 14 rounds |
| type | Add one draft character/120 ms, 40 total | — |
| stream | 6 s | When `frames-type.json` appears, `GET /mock/say?stream=1&steps=60&ms=80&text=<long reply>` (hub delta every 80 ms) |
| sweep | Original 8 animated jumps (`scrollTo(point:)`, SwiftUI estimates many row heights at first frame, 50–200 ms, unlike finger scrolling) | — |
| glide | Move list `UIScrollView` per display frame, 2000 pt/s, history 4 s/back 4 s, closest to finger scrolling | — |

2026-11-01 before (master e51a1a8)/after, iPhone 17 Pro iOS 26.5 simulator, 3–4 runs each:

| Segment | Metric | Before | After |
| --- | --- | --- | --- |
| idle (14 pushes) | Total push main-thread time | 190–228 ms | 43–67 ms |
| idle | Main-thread frames >16 ms | 7–14 | 1–4 |
| idle | Reply/bubble bodies | 638 / 603 | ~30 / 12 |
| stream | Frames >16 ms | 21–40 | 7–12 |
| stream | `ChatView` bodies | 33 | 1 |
| glide | Dropped frames (>1.5 frames) | — | 0 |
| type | Main-thread frames >8 ms per character (40 chars) | 24–35 | 2–3 (after `LayoutIsland`) |

Changes: Equatable user bubbles/replies/work/input (previously all visible/lazy-buffer rows recalculated every push);
closed sidebar avoids `assistantConversations` (all sessions/machines); independent header status dot (header/menu no push rebuild);
`StreamChunks` splits streaming reply so finished blocks aren't reparsed/laid out, theme margins restore spacing; already-latest follow stops writing `ScrollPosition`.
Typing formerly relaid whole page/root per character (input/list same VStack, lazy list remeasures). Input now has separate
hosting controller for compatible desktop composers (`LayoutIsland`, `DesignSystem/LayoutIsland.swift`; BeautifulUI's externally attached input menu becomes untappable there; pass environments by value, replacing the whole environment removes accessibility controls, `ComposerAccessibilityTests`), whole page only relayouts when height changes (wrap/new notice).
iOS shell and regular-width card inputs retain their original tree: single-line→key-bar card, separate hosting controller makes long-text accessibility snapshots hang, so this isolation optimization does not apply.
`ComposerGrowTests` verifies multiline growth, above keyboard, shrink to one line, compact and regular-width iOS navigation.

<a id="全页面性能-ui-测试5730"></a>

### Performance UI tests for every page (the previous tracker's #5730)

`./scripts/app/perf-test.sh [launch|agents|assistant|composer|inbox|settings|machines|quotas|sidebar …]` runs with an optimized Debug build, an independent mock per suite and a shared simulator lock. Point `PERF_SIM` at an existing dedicated simulator; `PERF_ONLY=PerfMachinesTests/testMachineDetailScroll` runs a single case; use `PERF_SKIP_BUILD=1` only after confirming DerivedData matches the current source. Both compilation and execution go through `xcode-slot`; the script refuses to overwrite an existing output directory.

| Test file (`apple/PersonaUITests/`) | Entry points and main navigation |
| --- | --- |
| `PerfLaunchTests.swift` | Fresh-state cold and restored-snapshot warm process launches to the first frame; large Agents / Assistant / history mock, no frame probe |
| `PerfAgentsTests.swift` | Agents list, filters, opening a conversation, long history/images/input, Work-line detail, sub-Agent round trips, scrolling after a question card, terminal, files/code, image paging, link cards |
| `PerfAssistantTests.swift` | Main conversation scroll/streaming/input/idle under live pushes, sidebar, switching/archiving conversations, tab round trips, task dock, welcome page, assistant profile/scheduled tasks, knowledge base, to-dos |
| `PerfInboxTests.swift` | Inbox scroll/search/idle under live pushes, Lark and mail detail round trips, group chat/topic/thread/message pages |
| `PerfSettingsTests.swift` | Settings scroll and push/pop, extensions/market/details/search, scheduled tasks and run history |
| `PerfMachinesTests.swift` | Machines grid, detail push/pop, full-history scroll, point scrubbing and range switching, idle under live pushes on both pages and metric polling |
| `PerfQuotasTests.swift` | Resources › Subscription Quotas with `MOCK_USAGE=pool MOCK_USAGE_ACCOUNTS=300`, idle across countdown ticks and a verified scroll glide |

`PerfTestCase.swift` centralizes `launchPinned()`, pairing, handling simulator system prompts, raw frame attachments and the measurement entry points. Performance tests that need a mock are skipped in ordinary UI test runs; a skip does not count as a successful measurement. The current list covers the main scenarios in this review pass and does not mean every Settings leaf page of the App already has its own performance measurement.

The `launch` lane uses `XCTApplicationLaunchMetric(waitUntilResponsive: false)` and never passes `-showFrameProbe`. Cold
resets the pairing and deletes the development snapshot before every launch; the lane installs the built app after boot,
then the host-side test runner uses the assigned simulator's data container (`PERSONA_PERF_SIM` / `PERSONA_PERF_BUNDLE`,
supplied by the runner) as a pre-launch deletion barrier rather than changing the app's asynchronous cleanup. The runner
re-resolves that container after the seed because installation and the first launch can replace its UUID. Warm starts
from fresh pairing state and waits for all 183 folded long-Assistant items (61 user / work / answer triples), with screen
probes enabled only in the unmeasured seed. It then backgrounds the app and requires a complete `dev.json` with at least
one machine and 120 sessions before measuring with the saved pairing and no repeated `adopt()`. XCTest discards its own
warm-up: cold means fresh pairing/snapshot state with warm OS caches, not a post-reboot device launch. Other persisted
launch inputs (transcripts, drafts, outbox and personas) are left as they are; this measurement lane does not change their
loading. Use a fresh `PERF_OUT` for each run; `PERF_ITERATIONS` is the retained sample count, and
`PERF_ONLY=PerfLaunchTests/testColdLaunch` or `…/testWarmLaunch` selects one case.

Every frame-probe measured run also has `main_thread_blocks`: the DEBUG watchdog's count, longest duration and five longest sampled
main-thread stacks (#4264). `PerfAssistantTests/testWelcomePageIdle` fails when this count is not zero; the other scenarios
attach the evidence without enforcing the 100 ms budget. A missing report fails that assertion rather than passing as no blocks.

The machines and Inbox `measureVerifiedGlide()` pins a genuinely scrollable UIKit list inside the App to keep XCUITest element-position queries from drifting as the tree changes; it runs one explicit warm-up round plus N formal sample rounds and verifies sample attribution, frame count, duration and actual displacement. Other gesture, input and navigation entry points remain diagnostic measurements: XCUITest query/gesture overhead is mixed into the window, so the report labels them `legacy_unverified` and they cannot serve as evidence of pure-App 60 FPS.
In a chat the glide tells the list a finger is on it (`PagePerf.touch`, as `-showPagePerf` does), so the chat stops following its newest end and the list really moves (`PerfLongInputTests`, #5676).

`scripts/app/perf_report.py` prefers the raw frame attachments exported from the xcresult (log summaries are only a fallback) and keeps each round and its source; missing samples, failures and tool errors are not written as passes. FPS is the CADisplayLink callback cadence, not the GPU presentation frame rate; hitch is a custom lateness measure, and run-loop busy is not CPU time. Look at the lowest cadence, the worst hitch and the longest frame, not only the median. `--final-acceptance` only checks sample completeness and does not prove stable 60 FPS. Regression test: `python3 scripts/app/test_perf_report.py`.

Launch entries use their XCTest metric instead of `frames.json`: the report retains the raw values and units and adds median,
minimum / maximum and spread in milliseconds for cold and warm tests. Missing, invalid or incomplete launch measurements fail
the diagnostic report. Simulator values are not gated on the 400 ms recent-iPhone budget. `--final-acceptance` remains scoped
to tagged glide integrity: launch-only reports are diagnostically complete but not final-acceptance eligible; combined reports
still require a valid glide.

### Whole App (any page)

DEBUG `-showPagePerf YES`: after 10 s measures 8 s idle (`frames-page-idle.json`; writes `Documents/page-idle-started`,
then script `GET /mock/churn?n=12&ms=500` keeps pushes in segment), largest visible scroll view glides down 3 s/back 3 s at 2000 pt/s,
`frames-page-glide.json`. Target args: Work `-tab dev -app.tab chats`, Inbox/Machines `-openShellPage inbox|machines`,
Agent chat `-openSession <machine>/<session>`. `MOCK_AGENTS=1` ~130 Agents reveals list cost.
The first 10 s are measured too (`frames-page-open.json`: launch, the page opening, its first layout). `-showPagePerfSpeed <pt/s>` and
`-showPagePerfSeconds <s>` change the glide, `-showPagePerfRepeat <n>` glides n times (`frames-page-glide-2.json`, …: the first pass lays rows
out, later ones come back to them). `-showListOffset <pt>` puts the main scroll view that far from its start 8 s after launch and writes
`Documents/list-offset-set` (screenshots of one place in two builds). A chat is told a finger is on its list for both (`PagePerf.touchers`);
without that it keeps following its newest end and the list does not move (#4970): check moves with `-scrollTrace YES`.

2026-11-01 iPhone 17 Pro simulator, 2 runs/page:

| Page | Total main-thread time for 12 pushes | Frames >16 ms (idle/glide) |
| --- | --- | --- |
| Work (130 Agents) | ~375 ms→82–88 ms | 15→1–4 / 1–2 |
| Inbox | 19 ms | 6 / 8 |
| Machines | 44 ms | 2 / 7 |
| Long Agent chat (`MOCK_LONG_HISTORY=1`) | 37 ms | 6 / 6 |

Work change: hub pushes sessions separately per machine, previously each recalculated session-reading pages. Coalesce arrivals within 25 ms
(`AppModel.applyPendingSessions`), ~4 SwiftUI updates→1 per round.

### Long Agent answer (#4970)

`MOCK_LONG_REPORT=1`: an Agent chat (`-openSession macbook/a1f3c2d4-0000-4000-8000-000000000090`) ending in one ~33,000-character report
(nine tables of 115 rows, a dozen code blocks, headings, lists, a quote) after 120 folded tool calls and eight subagent cards, the shape of a
real planning session that scrolled badly. `MOCK_LONG_REPORT=<items.json>` serves a transcript's items instead (kept outside the repository; long
tool outputs cut to the page's 4 KB as the hub does). DEBUG `-showAnswerWhole YES` draws every answer as one row, as before #4970, so one
optimized build measures before and after; `-showAnswerPartLines <n>` changes the part size. Measure with `-showPagePerf` (open, first glide,
glide back) and the chat's own `-showAutoScroll` (its sweep is programmatic animated jumps, its glide moves the chat's list).

`MOCK_LONG_REPORT=cjk` (#5076) serves the same chat with a report as varied in its Chinese characters as a real one (about 10,900 of them,
some 800 distinct; `MOCK_LONG_REPORT=1` repeats one sentence and has about 100): what CoreGraphics' 1 MB glyph cache has to hold. The chat's
animated jumps to the newest end and `-showAutoScroll`'s sweep run on its list (`ChatJumpRun`); DEBUG `-showSwiftUIJumps YES` animates
SwiftUI's scroll position instead, as before #5076, so one build measures both (jumps to a line animate SwiftUI's either way). `-showAutoScroll` has a `hop` segment after the sweep (eight jumps of 600 pt, `frames-hop.json`), and
`-showJumpPerf YES` measures the jumps a user makes, three of each (`frames-jump-<end|send|quote|call|near>-<n>.json`, and
`jump-perf.txt` with where each left the list): ↓ and sending from 8000 pt into the history, and from the newest end to a quote of the longest
answer, to the oldest tool call (`MOCK_LONG_REPORT=cjk` has a plain call before its subagents) and to the oldest line on screen.

2026-11-12, iPhone 17 Pro simulator (iOS 27), optimized Debug build, one build measured both ways (`-showAnswerWhole YES` is
before); median / worst. Opening was measured under the heavy-job lock, scrolling was not (other builds ran, load 18–105; runs interleaved).

| Scenario | Metric | Before (one row) | After (parts) |
| --- | --- | --- | --- |
| Opening the chat, synthetic (6 runs) | longest frame | 1266 / 1757 ms | 448 / 1053 ms (launch's own frame) |
| Opening the chat, synthetic | hitch time | 193 / 225 ms/s | 79 / 133 ms/s |
| Opening the chat, real report (1 run locked, 3 not) | longest frame | 2229 ms; 2040–3156 ms | 551 ms; 590–663 ms |
| Glide 2000 pt/s, real report (3 runs) | hitch time | 347 / 393 ms/s | 12 / 27 ms/s |
| Glide, real report | longest frame; frames > 50 ms; blocks ≥ 100 ms | 262 ms; 12; 12 | 33 ms; 0; 0 |
| Glide, synthetic | hitch time; p95 frame | 205 ms/s; 50 ms | 2 ms/s; 16.7 ms |
| Sweep (8 animated jumps), real report | hitch time; longest frame; blocks ≥ 100 ms | 538 ms/s; 1459 ms; 21 | 434 ms/s; 374 ms; 6 |
| Sweep, synthetic | hitch time; longest frame | 184 ms/s; 567 ms | 62 ms/s; 244 ms |

The glide is `-showAutoScroll`'s, after its sweep. The sweep is the first pass over parts not laid out yet; there drawing many distinct CJK
glyphs the first time is about 55% of the main thread (#5076).

### Lark pages (chat/Inbox, #674)

`-showPagePerf YES -perfCounts YES`; `MOCK_LARK_RICH=1` makes every third f3 history message a card/image/rich text, like busy work group.
Chat `-tab mail -openInboxItem lark:f3:300`, Inbox `-tab mail`. After `page-idle-started`,
`GET /mock/lark_churn?feed=f3&n=14&ms=500&new=1`: hub-like `{"type":"lark"}`, new other-person message each round; Inbox add `&inbox=1`.
`GET /mock/lark_churned` round count.
`MOCK_INBOX_DELAY_MS=<milliseconds>` delays `/api/v1/inbox` like slow hub; background refresh during pushes mustn't jump list (#1947).

2026-11-03 P-19 (every chat push refetched latest page, decoded 40 messages on main). iPhone 17 simulator, before/after 3 runs in same period:

| Segment | Metric | Before | After |
| --- | --- | --- | --- |
| idle (14 pushes/new messages) | Main-thread frames >16 ms | 2 / 4 / 0 | 0 / 1 / 0 |
| idle | Main-thread frames >8 ms | 16 / 13 / 12 | 4 / 8 / 7 |
| idle | Dropped frames (>1.5 frames) | 3 / 0 / 0 | 0 / 1 / 0 |
| idle | Main-thread `LarkMessages` decode samples (`sample`, 1 ms) | 43 | 0 |
| glide | Dropped frames | 8 / 7 / 13 | 7 / 9 / 8 (scroll unchanged) |

Changes: chat/thread pages decode off-main (`APIClient.getDecodedOffMain`);
open chat receives own change at most once/second (`LarkSync.chatGap`, `LarkChangeGate`), bursts coalesce, first after quiet immediate.

2026-11-03 P-20 (appearing/disappearing rows wrote page `@State`, recalculating whole body). master `995e33a5` (after #777),
2 alternating rounds ×3 runs each, load 16–60:

| Segment | Metric | Before | After |
| --- | --- | --- | --- |
| glide | Dropped frames | 17 / 10 / 21, 8 / 10 / 13 | 6 / 4 / 5, 3 / 3 / 5 |
| glide | Main-thread frames >16 ms (6 total) | 48 | 11 |
| glide | Main-thread busy p95 | 10.6–15.4 ms | 6.9–7.8 ms |
| idle (14 pushes) | Dropped frames | 1 / 0 / 0, 0 / 1 / 0 | All 0 |

Changes: seen records, read-report timing, receipt bookkeeping in `@State` class `LarkChatBook`, mutation doesn't invalidate view;
visible new-message count/receipts remain state, written only on change. Mock read reports identical in both measurements.
Remaining drops mainly SwiftUI layout of new card rows: cards-only 5–7, image/rich-text-only 0–4.

### Agents structural pushes (#343)

2026-11-05 master `870b0873f`, iPhone 17 Pro, `MOCK_AGENTS=1` (140 Agents, 19 Working), `-showPagePerf YES`,
11 alternating before/after rounds (each churn changes space order/list structure), medians, high load 60–79.
Another 11 rounds at load 25–60 had extra `.equatable()` around constructed rows (lessons/ios.md); parenthesized:

| Segment | Metric | Before | After |
| --- | --- | --- | --- |
| idle (12 pushes) | Hitch time (ms/s) | 27.6 (26.6) | 18.9 (10.4) |
| idle | Dropped frames | 12 (11) | 9 (5) |
| idle | Longest-frame main-thread time | 32.4 ms (33.6) | 25.0 ms (23.5) |
| glide | Hitch time (ms/s) | 13.8 (10.2) | 16.7 (11.3), unchanged scrolling, within noise |
| 40 pushes (Time Profiler, one each) | Main-thread total | 1234 ms | 825 ms |

Changes: structural list body rebuilt row modifier chains (swipe/menu/link), one-fifth of each push;
`KeyedRow` keeps unchanged `SlotRowKey` chains (row `FeedRow` still reads live last line/time).
Compute filtered Agents once (invisible phone filter was constructed and filtered all Agents twice), no `@StoredValue` reads inside each Agent closure;
`AppModel.siblings(of:)` sorts only observed spaces, not all per push.
Contemporaneous long/streaming chats, Inbox, Knowledge measured near 0 (chat sweep artificial large jumps), unchanged.

Time Profiler works: `xcrun xctrace record --template 'Time Profiler' --device <udid>
--attach <pid> --time-limit 20s`, pid from simctl launch; simulator attach needs `--device`.
`xcrun xctrace export --xpath '…/table[@schema="time-profile"]'` XML, aggregate main-thread stacks containing `UIApplicationMain`; without device says process not found.

## Sidebar dragging (Persona tab)

Per-frame main-thread timing without Instruments (local xctrace stuck on authorization): DEBUG `DrawerProbe` (`-showDrawerProbe YES`), drag start through
0.6 s after release, run-loop afterWaiting/beforeWaiting (after Core Animation commit) measures busy time + CADisplayLink intervals,
separate drag/post-release stats in `Documents/drawer-probe.jsonl`; `DrawerPan` logs rejected/dropped touches and reasons.

- Gestures: `DrawerSwipeTests`, `MOCK_DRAWER=1` adds wider-than-screen code block, diagonal/bubble/after fling/code-block drags.
- Don't benchmark under XCUITest: accessibility adds per-frame SwiftUI work. `-showDrawerAutoDrag <rounds>`, simctl launch without XCUITest:
  each round open/release, close, halfway release/bounce, fling, tap close, same `AssistantDrawer.dragBegan / drag / letGo` per display frame.
  Optimized Debug (`SWIFT_OPTIMIZATION_LEVEL=-O SWIFT_COMPILATION_MODE=wholemodule`, separate derivedData); old worktree
  same `DrawerProbe.swift` and three named methods.
- Sidebar contrast (#4496): `SidebarContrastTests` measures left-half Inbox-row luminance difference (normally >0.9, white-on-light only a few percent), repeated toggles/home-return,
  `-showLookBlink 3` switches window appearance/layout/back every 3 seconds like background snapshots. `testRowsFollowALookChange` needs `TEST_RUNNER_PERSONA_FLIP_LOOK=<file>`;
  test writes light/dark, harness `simctl ui <udid> appearance` switches/deletes (skip if absent). `TEST_RUNNER_PERSONA_SCHEME=light|dark` adds `-ui.scheme`.
  Deterministic `DrawerSidebarLookTests`: window appearance wins over mismatched page environment.
- Main-thread sample `sample <pid> 30 1`; locate own simulator `pgrep -f "Devices/<udid>/.*Persona.app/Persona"` (other lanes run App too).

2026-10-31 before master e4fca3b/after, iPhone 18 Pro Max 60 Hz, long chat, 10 per action (5 rounds ×2 launches):

| Action | Version | Count | Drag main-thread p50/frame | Drag p95 | First frame | Longest drag | Longest after release | Drops (drag/after) |
|---|---|---|---|---|---|---|---|---|
| Open | Before | 10 | 6.6 ms | 27.6 ms | 28.5 ms | 107.3 ms | 13.8 ms | 14 / 0 |
| Open | After | 10 | 3.8 ms | 5.2 ms | 2.5 ms | 28.8 ms | 30.7 ms | 2 / 2 |
| Close | Before | 10 | 6.7 ms | 9.1 ms | 4.3 ms | 15.2 ms | 29.8 ms | 0 / 18 |
| Close | After | 10 | 4.0 ms | 4.8 ms | 3.8 ms | 15.1 ms | 21.5 ms | 1 / 2 |
| Halfway release | Before | 10 | 6.4 ms | 24.0 ms | 24.3 ms | 35.5 ms | 23.3 ms | 12 / 20 |
| Halfway release | After | 10 | 3.8 ms | 5.0 ms | 2.2 ms | 14 ms | 8.1 ms | 0 / 0 |
| Fling | Before | 10 | 10.8 ms | 25.9 ms | 23.2 ms | 35.6 ms | 8.7 ms | 12 / 0 |
| Fling | After | 10 | 3.8 ms | 12.8 ms | 2.2 ms | 15.2 ms | 15.1 ms | 1 / 1 |

First frame = drag start, formerly builds sidebar/hides tab bar (safe-area whole-page relayout); longest post-release formerly final close frame restoring tabs.
Total drops (>1.5 frames) 76→9.
Real XCUITest drag (`testMeasureDrags`, `PERSONA_DRAWER_MEASURE=4`): after, 16 drags main-thread p50 ~4 ms, max 15, all flings open;
before first fling failed (495pt/s below old 600 threshold), first frame 18.6 ms, close 40–50 ms.
Simulator runs Mac CPU, absolute times smaller than device; compare relative changes. 120 Hz device has 8.3 ms/frame.

## Push replay (`TestPushReplay`)

Compare same real pushes before/after hub session-list/Live Activity timing changes:

1. Record on hub: `cd server && go run ./scripts/pushrec 20m ~/push.jsonl`. App-like hub connection (token from `~/.persona/hub.json`, never printed; `listen` address, `PERSONA_LISTEN` / `PERSONA_LISTEN` override),
   no phone/desktop registration or chat opening, `{"t": milliseconds, "msg": original}` per message. Contains real session titles/last lines, 0600, **stays on that machine**, never copied/committed.
2. Replay `PERSONA_PUSH_RECORDING=~/push.jsonl go test ./internal/hub -run TestPushReplay -v`: before-recorded/after-generated
   counts/bytes per minute; timestamped Live Activity changes pass through coalescing/throttling, report notifications/hour with App closed and longest island/hub mismatch, fail beyond limits.
3. Real `broadcastSessions` decides sends, matches byte-comparison results (decode retains fields); parallel incremental App (`sessions_delta`) counted.
4. Background `AgentSync` fetches: `python3 scripts/diag/agentsync_replay.py ~/push.jsonl`, recorded rev/state (45/min→9/min, `docs/apple/ios.md` ("Information architecture")).
   The replay uses recorded session state and falls back to status for older recordings. A session that stops working
   releases its pending pull without adding a transcript change to the rate window.

19-minute recording 2026-11-02 (battery investigation, `docs/apple/live-activity.md` ("Push cadence"), `docs/server/server.md` ("Traffic pushed to the app")):

| | Before | After |
| --- | --- | --- |
| `sessions` (old App, whole list, unchanged skipped) | 36.9/min, 2605 KB/min | 29.7, 2452 KB |
| `sessions` (new App, incremental) | Same | 29.7, 79 KB |
| All messages (new App) | 104.9/min, 2616 KB/min | 97.7, 90 KB |
| Connection session snapshot | 602 KB | 227 KB (no Codex history) |
| Live Activity (App closed) | 188/hour, mismatch max 2.5 s | 115, max 29.2 s (60-second throttle: 60, 58.8 s) |
| Live Activity (App open) | Same | 0 |

## Session list reads (#3759)

How often a client reads `GET /api/v1/sessions`, and what kind of read, while it sits open on a paging hub.

- The mock in paging mode with a list about the size of a busy hub: `MOCK_SESSIONS_LIST=1 MOCK_AGENTS=2 PORT=<port> python3 scripts/mock/mock_hub.py`
  (266 sessions, a 207 KB complete list). Its `since` answers from a journal of the last 128 revisions (changed, added and
  removed rows, rows entering or leaving a filter; an older one is `409 revision_expired`), and each `sessions_list` hint
  carries the list's current revision, once per change. `MOCK_SUMMARY_STRICT=1` writes `summary=1` rows as the hub's
  `runtimeSummary` does (no `background`, `subagents` or `workflows`, only their counts and `workflow_progress`; #5888);
  without it the mock's summary rows keep the complete arrays.
- `GET /mock/sessions_reads` counts the reads by client (the `X-Persona-Client` platform: `web`, `ios-app`) and kind: `full`
  (no paging query), `baseline` (a page without `since`), `since`, `counts`, `lookup`, with bytes, plus the hints sent;
  `?reset=1` starts again.
- `GET /mock/churn?n=120&ms=500&rows=1`: a minute in which one working agent changes every half second (a real hub changes a
  row or two a second); without `rows` every working agent changes every round.
- Web: `node web/e2e/session-list-reads.mjs <web URL> --hub <mock URL> [--max-full 0]` (the mock's default pins keep the
  sidebar on its complete fallback): a quiet minute, then a churn minute; fails when the churn minute has more than
  `--max-full` complete lists.
- iOS: launch with `-pairURL persona://pair?url=<mock>&token=mock -app.tab chats -openAgentsFresh YES` (the Agents tab in the
  default By Repository grouping, which needs every row), then read the counters around the same two minutes.
- A real hub's `traffic` journal lines count by route template, not query: there a complete list and a delta are told
  apart only by `body_bytes / count`.

## Slow link soak (`server/internal/slowlinksoak`, #13677)

Whether a computer on Persona Link stays online behind a slow, long link while a chat opens a large session of it:
a transcript of several MB, mostly screenshots, that grew while nobody looked. For a change to the node connection,
the session's pushes or the heartbeats, run it on the base and on the change and put both results in the PR.

```sh
cd server
go build -o <dir>/personad ./cmd/personad && go build -o <dir>/persona-link ./cmd/persona-link
go run ./internal/slowlinksoak -bin <dir> -pg <directory with initdb, pg_ctl and postgres> -label after
go run ./internal/slowlinksoak -bin <base dir> -node-bin <a release's dir> -pg <…> -label before
```

- Everything is throwaway and local: a hub with its built-in manager under a home directory of its own, a Postgres
  cluster of its own (`initdb` into the working directory, trust on loopback), a resident node (`personad node
  --attach`) and `persona-link run` under a second home directory. Ports: `-port-base` (18871) for the hub's HTTP,
  +1 its TLS, +2 the shaping proxy, +3 Postgres. Every process gets an environment made by the soak; the machine's own
  installation is neither read nor written.
- The hub advertises its TLS port only through the proxy, and the link's only candidate is the proxy: every
  connection Persona Link opens goes through a link of its own shaped by `netshape` each way: `-rate` (100 KB/s),
  `-rtt` (300 ms) and `-queue` (256 KiB the path buffers before a writer waits, the sockets' share). Loss and
  retransmits are not played, nor one bottleneck shared by the link's connections.
- An app connection opens the session while it is small and one more line comes (the hub then knows how far it has
  read), closes it, the transcript grows to `-session-mb` (5) with `-shots` screenshots (20, random bytes), and the
  app opens it again and reads `items?after_seq=` every 3 s, as the web app does, for `-watch` (3 minutes).
- `-node-bin` runs the computer's side from other binaries, such as a release, to play a computer that has not been
  updated.
- It prints and writes `report.json` (offline transitions and their reasons, dropped connections, timed-out watches,
  how long until the app had every item, image bytes it was pushed, the reads' outcomes and the slowest, the bytes the
  computer sent through the proxy) and keeps the logs in the working directory. It ends with one `RESULT` line.

## Fleet soak (`server/scripts/fleetsoak`, #3197)

What a fleet's churn costs the hub and its manager, per minute: bytes and objects allocated, CPU time, live heap.
For a change that claims to make the manager or the hub cheaper under load, run it on the base and on the change and
put both in the PR.

```sh
cd server
go run ./scripts/fleetsoak -label head -minutes 20 -out <directory>
go run ./scripts/fleetsoak -label base -minutes 20 -out <directory> -tree <a worktree of the base commit>/server
go run ./scripts/fleetsoak -compare <base directory>/report.json <head directory>/report.json
```

For the mixed profile, use the same driver for both trees and add
`-mixed -clients 3 -interval 2s -warmup 15s -minutes 3` to both runs. This profile uses five simulated computers
with 885 sessions, 1,086 archive records, 43 logical conversations including eight offline heads, 648 tasks and
208 generated histories. Four active conversations append 26 items per list change on the first node.
The driver reads a logical conversation, and the manager persists new items through its regular history path.
The baseline schedules 213 HTTP reads per minute and maintains 24 tool discovery watches.
Each watcher sends its own revision back after the first list. Polls start at second 2 and every 32 seconds
thereafter, allowing for the manager's 30-second heartbeat. A watch taking 30 seconds can be healthy.
HTTP rates are based on aggregate counts. Node intervals and arrival times are synthetic.
The driver skips the market refresh and sets GOMAXPROCS to two for the service. This alone does not limit
the host to two CPUs. Use a two-vCPU Linux VM for the whole service and database when testing contention.

Add `-ramp -minutes 30` for five equal stages (0.5×, 1×, 1.5×, 2×, recovery). Minutes must be a multiple of five.
The rate multiplier applies to HTTP and node traffic. Recovery keeps only history, model, task and direction
tree reads at the baseline rate. For a separate overload experiment, a positive `-tool-bursts` replaces
the watches with that many bursts per minute at 1×, each requesting 24 full lists without a revision.
These bursts scale with the ramp and bypass the node's cache and request coalescing.
Keep the profile, `-tool-bursts`, `-interval`, duration and client count unchanged between builds.
Check `requests.csv` and `stats/tools.csv` for scheduled offsets, routes or caller indexes, milliseconds from the scheduled
start and success. Each node records scheduled and actual send times in `stats/soakNN.csv`. Missing sends,
missing tool replies, empty full lists and failed requests fail the run. Check the manager goroutine profiles
in `stats/*.stacks` every 15 seconds for waiting comparisons and check that queues drain during recovery.
A send receipt alone does not establish that the manager processed the change.

- It builds `personad` from `-tree` and runs a throwaway hub with its manager: a home directory of its own under
  `/tmp`, a free loopback port, and a `persona-ci-db-fleetsoak-<pid>` Postgres 18 container, all removed when it ends
  (it needs Docker and the `postgres:18-alpine` image). Every process gets an environment made by the soak, so the
  machine's own installation is neither read nor written.
- The computers are played by the soak itself: it puts itself on the manager's `PATH` as `ssh`, and started that way
  it is the node of the host asked for (`node.go`): 10 computers with 50 sessions each by default, one of them starting
  or ending a turn every 2 s on each computer (`-machines`, `-sessions`, `-interval`). 20 WebSocket connections play
  apps left open (`-clients`). Nodes answer every other call with `{}`: transcripts, screens and cards are not played.
- The measured programs are the ones that ship, plus a sampler laid over `cmd/personad` at build time
  (`go build -overlay`, `sampler.go`): every five seconds it appends the runtime's allocation and GC counters and the
  process's CPU time to `<out>/stats/<role>-<pid>.jsonl`. The window starts after `-warmup` (a minute) and is cut into
  whole minutes; steady numbers have their min and max close to the median.
- The manager refreshes the official market first, as a hub in use has it (the report says how many catalog entries
  it got; without the network the catalog is empty and the channel list cheaper than in use).
- `<out>` also has `report.md` and `report.json`, the hub's log, CPU and allocation profiles of the window
  (`stats/*.pprof`) and what `go tool pprof -top` says of them (`manager-alloc-cum.txt`, `manager-cpu-cum.txt`, the
  hub's beside them).
- Allocation per minute repeats within about a percent from run to run, so base and head can run one after the
  other. CPU time cannot be compared that way: it follows what else the machine does and which cores the processes
  get, by a factor of two on a laptop. For CPU, run base and head at the same time (each in its own terminal, they
  share nothing): every minute is then the same machine for both, and `-compare` adds the head's CPU time over the
  base's in the same minute, for the manager and for the hub. When the change leaves the hub's work as it was, the
  hub's row shows how much is noise.
- It ends with one line: `PASS`, `FAIL` or `TIMEOUT`.

## A relayed upload's memory (`scripts/diag/relay_body_rss.py`, #3199)

What a large request body costs the hub's slot and the manager it is relayed to, and how long they keep it.

- `python3 scripts/diag/relay_body_rss.py --binary base=<personad built from main> --binary head=<personad built from the branch> --rounds 3`
  starts, for every run, a throwaway hub (`<binary> hub run`: edge, slot and built-in manager) on a free loopback port,
  with its own directory under `/tmp` as `HOME` and `PERSONA_HOME` and its own database in a `postgres:18-alpine`
  container named `persona-ci-db-relay-rss-<random>`; it removes all of them at the end. It never reads the real
  `~/.persona`, whatever the caller's environment says. Docker is the only thing it needs besides the binaries.
  With `--database-url <server>` it uses that Postgres server instead of a container (each run gets a database of
  its own there when `psql` is installed): that is how it runs inside a Linux container, next to a Postgres one
  (`docker run --network container:<postgres container> … python3 relay_body_rss.py --database-url …`, with
  linux binaries mounted in).
- Each run posts a 22.4 MB JSON body (16 MiB as one image's base64, `--body-mib`) to
  `POST /api/v1/assistant/conversations` for a machine that does not exist: the hub relays the whole body, the manager
  decodes the whole body and answers 400, and no conversation starts. It reads each process's RSS just before the
  post, at its peak, 10 s and `--settle` (60) seconds after the answer. Binaries alternate from round to round; the
  tables give the median and the range. `--posts 2 --gap 5` sends a second body inside the trim's 30 s window,
  `--chunked` one without a Content-Length, `--env GODEBUG=gctrace=1 --logs <dir>` keeps each hub's log with its
  collections.
- On Linux the peak is the kernel's (`VmHWM`). On macOS it is the highest of the samples (every 50 ms), and the
  script also prints the physical footprint: when the Mac is short of memory it compresses the pages of an idle
  process, RSS falls though the process gave nothing back, and only the footprint still counts them. Compare builds
  by the footprint there.
- Since #6574 the hub sends a body of 1 MiB or more to a manager that names `http_body_stream` on a relay stream
  of its own, so this post does not go through the bus's line any more. To measure the line (what a manager that
  takes no body stream gets, and every other line of megabytes: a large answer, a file's 1 MiB chunks to and from a
  computer), build both trees once more with `assistantwire.CapabilityHTTPBodyStream` left out of the hello in
  `server/internal/assistant/bus.go`, and compare those builds: the hub then sends the body inline, as
  `http.request`.
- The micro benchmarks behind it: `go test -run '^$' -bench 'Relay|ReadRelayed' -benchmem ./internal/hub`,
  `-bench 'Decode(22MB|1K)' ./internal/assistant`, `-bench 'CallLarge|Serve(Large|Lines)' ./internal/rpc`
  (`ServeLarge`: the reading side of a 30 MB line; `ServeLines`: streams of lines from 200 bytes to 4 MiB); compare
  two builds' test binaries in alternating rounds with `benchstat`.

## Hub transcription live check

Hub transcription (`docs/assistant/meeting-minutes.md`, "Phase 5: hub transcription") against a real service, for what
the tests' scripted contribution cannot tell: how well the words come back, how soon, and what it costs.
`server/scripts/transcribelive` plays the phone against a running test hub whose voice extension is set up with a
GPT-Live-compatible upstream (the contribution chosen for transcription, `meeting_transcription_ready` true; it also
reads the meeting aloud through that extension's speech). Run it on the hub machine, from `server/`:

```sh
cd server
go run ./scripts/transcribelive -hub <hub address> -token-file <file> -kb <PERSONA_HOME>/data -lang zh-CN -out <directory>
```

- Without `-hub` and `-token-file` it takes `public_url` and `token` from `$PERSONA_HOME/hub.json` (`-kb` defaults to
  `$PERSONA_HOME/data`, where it reads the meeting's files). Never point it at a hub in use: it also sets the hub's
  `meeting_glossary` to the script's terms.
- The meeting is made up (`server/scripts/transcribelive/testdata/mixed_meeting.json`): a third Chinese, a third
  English, a third both in one sentence, and one line said by "Persona". The hub reads each line aloud
  (`POST /api/v1/extensions/voice/speak`, `-voices F=<id>,M=<id>,E=<id>,P=<id>` picks the voices); the audio and the
  script with each line's times go to `<out>/meeting.pcm` and `<out>/script.json`, which a later run reuses
  (`-synth-only` stops there).
- It uploads the meeting in hub mode, marked private, with the room in `-role` (`listener` by default), streams the
  audio over the audio socket in real time (100 ms frames, `speaking` on and off around Persona's line, an upload with
  the timeline every 15 seconds), sends `end` and the `complete: true` upload, then waits for the final pass and the
  minutes. At the end it deletes the recording (`-keep` keeps it).
- It prints `<out>/report.json`: the live lines and the final transcript against the script (character error rate per
  line and in all, the Latin words kept as said); the latency of each `line` frame after its sentence ended, of the
  first caption after each sentence began, of the final pass after the complete upload and of the minutes after it;
  Persona's echo (marked in the hub's transcript, never a live line); the minutes' share of Han letters against
  `-lang`; `meeting_transcription_extension` (from `GET /api/v1/assistant`, with a warning when it is not `""`); the
  upstream's billed seconds (`-price-per-minute` adds the cost) and whether the hub deleted the audio.
  `<out>/frames.json` has every socket frame with when it came, `<out>/detail.json` the recording as the API returns it,
  and `<out>/hub_segments.json` is copied from the knowledge base before the recording is deleted.
- Sentence-time and speaker-label scoring (`timing` and `labels` in `<out>/report.json`):
  - **Text-only matching (`timing.match`)**: hub sentences (live `line` frames ordered by `n`; `hub_segments.json` in
    stored order) are aligned monotonically to non-echo script lines by normalized text alone, with no timestamps in the
    cost (1:1, up to 1:3 / 3:1 merges and splits, and skips on either side; Persona's echo lines and segments are left
    out).
  - **Start and end errors (`timing.live`, `timing.final`, `timing.final_replay`)**: for each matched group
    (`H1…Hk`, `L1…Lm`), start error is `H1.start - L1.start` and end error is `Hk.end - Lm.end`, reported as `{n, min,
    p50, p90, max}` of the absolute error in seconds plus `start_signed_p50` and `end_signed_p50` (`null` when a group
    is empty). `final_replay` is the subset of `final` written by the final pass rather than kept from live: a non-echo
    final segment counts as `live_kept` when a live `line` frame has the same normalized text and both `start` and `end`
    within 0.01 s, and `replay` otherwise (`timing.final_split`).
  - **Perfect-timeline speaker labels (`labels.rule`, `labels.<group>`)**: using the non-echo script lines as a perfect
    turn timeline, each matched hub sentence is labelled by overlap with each voice's turns (no overlap: `unlabelled`;
    otherwise the voice with the most overlap is sure when it has at least 70% of the sentence's total overlap, at least
    1 s of overlap, and at least 20 s of total speech in the timeline, else `unsure`; a sentence matched to lines from
    more than one voice is `mixed`). The rule runs once with hub times and once with the matched lines' true span, and
    reports `time_caused_wrong_pts` and `time_caused_unsure_unlabelled_pts` (in percentage points), both over all matched
    sentences and under `substantive` (true span >= 2 s, or >= 8 Han characters in the normalized text; English counts by
    duration only).
- **Result line and fail-fast checks**: the last line on stdout is `RESULT ...` on success (naming a `failed` minutes
  state without stopping scoring), `TIMEOUT ...` when the final pass does not finish within 40 minutes, or `FAIL ...` on
  any fatal error (including a `failed` final pass, or `<kb>/recordings/<id>/meta.json` not appearing within 60 s of the
  first upload, which reports a bad `-kb`). Once the recording exists, every `FAIL` and `TIMEOUT` deletes it first,
  unless `-keep`; `report.json`'s `gone_after_delete` says whether the hub answered 404 or 410 afterwards.
- **Offline rescoring (`-rescore <dir>`)**: recomputes `timing` and `labels` from `<dir>/script.json`,
  `<dir>/frames.json` and `<dir>/hub_segments.json` with no hub and no network, writing `<dir>/rescore.json` and the
  `RESULT` line.
- **Reusing a longer meeting**: place `<out>/meeting.pcm` (raw signed 16-bit little-endian mono 16 kHz, no header) and
  `<out>/script.json` (JSON array with all six keys `{voice, lang, text, echo, start, end}` on every line, with
  `"echo": false` written explicitly on non-echo lines; times in seconds on that PCM's clock). A `meeting.pcm` whose
  `script.json` is missing or does not parse stops the run with `FAIL`; neither file is ever overwritten. A script of
  its own (not the embedded meeting's lines) runs without the embedded meeting's glossary, so the hub's meeting
  glossary is left as it is.
- **Zero-cost dry run**: configure the voice extension with the `fake` dialect (`manager.json` only,
  `server/internal/modules/voice/transcribe_fake.go`) and set `PERSONA_VOICE_FAKE_TRANSCRIPT` in its environment to the
  script's `[{start, end, text}]` JSON file. With `<out>/meeting.pcm` and `<out>/script.json` pre-populated, no speech
  is synthesized and no upstream is called; timing errors and time-caused label shifts should be about 0 (and
  `final_replay` empty, since the fake emits identical live and replay times).
- **Running against a real upstream (manual only, never in CI)**:
  - Use a throwaway test hub (`docs/lessons/workflow.md`, "Temporary test hubs") with its own `HOME`, `PERSONA_HOME`,
    port and Postgres, never a hub in use. Pass `-hub`, `-token-file` (full device token) and `-kb` explicitly with
    `PERSONA_HOME` pointing at the test hub so the tool cannot fall back to `~/.persona/hub.json`.
  - Enable the knowledge base, recording module and built-in `voice` extension with a `live`-dialect upstream
    (`meeting_transcription_extension` `""` and `meeting_transcription_ready` true). Keep upstream keys only in the
    test hub's own settings or secret provider, never in issues or PRs. Without a minutes model, every run waits the
    full 30-minute minutes timeout and audio stays until the final `DELETE`.
  - Expect roughly 5× the meeting duration in billed upstream minutes (live multi-session pass plus 4× replay), plus
    one-time speech synthesis (not in `usage_seconds`), minutes model calls and any listener-role room conversation. Run
    the short embedded script first and extrapolate from its `usage_seconds` before running a 20+ minute script.

### Speakers from the final pass

After a hub with #23507 is deployed, this checks, with public meetings of several people, that a meeting Volcengine
transcribes gets its speakers from the final pass without losing text ([meeting-minutes.md](../assistant/meeting-minutes.md)
"Speakers from the final pass"). The owner runs it; nothing in it reads or needs the Volcengine key, which stays in the
hub's extension.

- **The hub**: a test hub as under "Running against a real upstream", with the built-in Volcengine speech extension set up
  with a 2.0 model and turned on for meeting transcription ([volcengine-speech.md](../extensions/volcengine-speech.md)),
  and a minutes model. The report's `meeting_transcription_extension` then names the Volcengine contribution, and the
  warning about it is expected.
- **On a hub in use**, with the owner's go-ahead and a budget: run on the hub machine itself, since the transcript's
  timing (`hub_segments.json`), the billed seconds (`meeting.json`) and the audio's deletion are read from its
  knowledge base directory and its log; `-remote` reads a hub on another machine over the API but leaves those three
  out, so criteria 1 and 5 cannot be judged. Use a temporary full device (`personad hub pair`, traded for a device
  credential and revoked afterwards), `-role off` (Persona stays out of the meeting: no room conversation) and a
  `-title` that names the recording a test. An imported meeting never changes the hub's meeting glossary, and every
  run deletes its recording at the end, failed ones too. Waiting for the minutes (the default), each meeting sends the
  owner one "minutes ready" push, card and channel post; `-no-minutes` deletes the recording as soon as its final pass
  is final, before its minutes, and then criterion 5's minutes and audio checks are skipped.
- **The meetings**: three sessions with 2, 3 and 4 speakers from AliMeeting's far-field Test or Eval set (OpenSLR 119,
  CC BY-SA 4.0) or AISHELL-4's test set (OpenSLR 111, CC BY-SA 4.0): each has a multichannel WAV and a Praat TextGrid with
  one tier per speaker. Nothing from them is committed, posted or kept after the check.
- **Steps**, from `server/`, for each session:
  1. `go run ./scripts/transcribelive -import-wav <session>.wav -import-textgrid <session>.TextGrid -import-minutes 15 -lang zh-CN -out <dir>/<session>`
     makes `meeting.pcm` (the first channel at 16 kHz, its first 15 minutes) and `script.json` (each interval a line by
     its tier's speaker) and prints `RESULT import: …`. 16-bit PCM WAVs only: convert others first.
  2. `go run ./scripts/transcribelive -hub <hub address> -token-file <file> -kb <PERSONA_HOME>/data -lang zh-CN -out <dir>/<session>`
     streams it in real time (15 minutes), waits for the final pass and the minutes, and writes `report.json`. Its
     `speakers` scores the hub's own labels (`detail.json`): each hub speaker is named after the script voice that
     speaks most in its turns, and each final sentence matched to the script is right, wrong, unsure, unlabelled or
     mixed by #16726's rule, over all sentences and the substantive ones. It also has the speaker count against the
     voices with at least 20 s of speech, the voices over a minute that name no speaker (`merged_voices`), `quality`
     and `covered_seconds`. The `RESULT` line ends with the substantive shares. `-rescore <dir>/<session>` scores
     again offline. On a hub in use, add `-role off -title "Speaker check <session> (test, deleted afterwards)"`.
  3. In the hub's log, the replay job's `transcription <n>:` lines start with `replay at …, model …, speakers` and end
     with `done after …: 1 sessions, …, speakers`: one session for the whole pass (more only after a `dropped` line),
     never `no speakers (…)`.
- **It passes** when every session has:
  1. the final pass `final` with `timing` `exact` in `<dir>/<session>/hub_segments.json`, and `cer_final` at most
     `cer_live` + 0.02. `cer_live` comes from the `line` frames; with `-role off` the hub sends none, and the tool keeps
     the live pass's own transcript instead (`hub_segments_live.json`, read from the knowledge base every 2 s until
     the final pass replaces it). `report.json`'s `live_from` names which; `none` means the live text was not
     measured, and the criterion fails;
  2. `speakers.state` `ready`, `quality` `ok`, and `covered_seconds` at least 90% of `duration`;
  3. among substantive sentences, `wrong` at most 10% (the 90% target in "Aligning lines to speakers") and
     `unsure` + `unlabelled` at most 20% (the low-quality line);
  4. `speakers.speakers` within one of `speakers.voices`, and `merged_voices` empty;
  5. `usage_seconds` at most 2.5 times the meeting's seconds (the live pass and one final pass), `minutes_state`
     `ready` and `audio_deleted` true.
- **Reporting**: post the `RESULT` lines and each report's `speakers` on #23507, never a transcript line. Criteria 1
  and 5 failing are regressions to fix first. With only 3 or 4 failing, speakers still work as designed (a low
  `quality` keeps them off the minutes), and the numbers decide whether to tune or drop them.

## Live Activity screenshots (`LiveActivityShots`)

`simctl io screenshot` doesn't capture Dynamic Island/lock-screen activities. `LiveActivityShots` uses `-showFleetSample` for fictional activity,
home compact state (two shots 0.4 s apart for animation), long-press expanded (sometimes retry `expanded2`), lock/wake screenshot (first Allow Live Activities prompt handled), then unlock:

```sh
TEST_RUNNER_PERSONA_FLEET_SAMPLE=needsYou TEST_RUNNER_PERSONA_FLEET_DETAILS=YES TEST_RUNNER_PERSONA_FLEET_ISLAND=custom:assistant,load xcodebuild test … -only-testing:PersonaUITests/LiveActivityShots \
  -resultBundlePath /tmp/shots.xcresult
xcrun xcresulttool export attachments --path /tmp/shots.xcresult --output-path /tmp/shots
```

`PERSONA_FLEET_SAMPLE=current` doesn't launch App, captures current activity (real APNs, `docs/apple/live-activity.md` verification).
Shared island: `scripts/app/island_peer.sh <simulator udid>` installs sample `apple/IslandPeer` (one "8 min" activity),
add `TEST_RUNNER_PERSONA_ISLAND_PEER=dev.example.islandpeer`, extra `-shared` coexistence and `-landscape` (sample foreground landscape, Persona alone on island);
`TEST_RUNNER_PERSONA_FLEET_COUNT=12` changes fake counts to 12 for two/three digits. iPhone 18 Pro/17 Pro differ, screenshot both (`docs/apple/live-activity.md` ("Sharing the Dynamic Island with other apps")).
