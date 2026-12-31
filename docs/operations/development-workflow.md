# Development workflow and local verification

This is the complete change flow and local check reference for people and Agents. Claim commands and PR templates live in
[collaboration.md](collaboration.md); the always-loaded summary is in `CLAUDE.md`, "Development workflow".

## Workflow

- **Every change goes issue → claim → branch → PR → ready for `ma-review` / `ma-merge`** ("Development workflow" below). Code, docs and config alike;
  never commit, push, or merge directly to `main` around `ma-merge` (emergency bypasses are reserved for explicitly authorized maintainers).
- **Persona Core is controlled**: a PR that changes a path in `schema/core-paths.txt` (tests-only changes excepted) carries the
  `core-change` label and falsifiable Q1–Q3 answers under `## Why this must change the core`, enforced in `ma-review` / `ma-merge`
  (`CONTRIBUTING.md`, "Changing Persona Core").
- **Old issue numbers**: `#N` in lines written up to 2026-11-07 (`git blame`) refers to the previous tracker; new text cites current numbers (`docs/operations/collaboration.md`, "Rules").
- **TestFlight feedback**: issues from crash reports or testers' feedback get the `testflight` label (or a `[TestFlight]` title prefix),
  with a scrubbed body and a dedupe marker (`docs/operations/collaboration.md`, "TestFlight feedback").
- **Write lessons down as you go**: pitfalls into `docs/lessons/<topic>.md` (index `docs/lessons/README.md`), design trade-offs into the
  module doc. Only the cross-module pitfalls people hit most get a line in `docs/lessons/common.md`; keep the root file short.
  One-off plans, acceptance reports and audits go to `docs/archive/` when done. New maintained docs go into `docs/README.md`'s Docs index
  (`scripts/test/test_doc_paths.py` checks the index and every quoted path).
- **Quality bar**: a top App Store app. Check every changed screen (watch included) in a simulator screenshot, dark and light, through
  DEBUG launch arguments + `xcrun simctl io <udid> screenshot`, and actually look at it; compiling is not enough (`docs/operations/testing.md`).
- **Screenshots go in the PR, never in the repository**: review evidence (light / dark, before / after, UI test captures) is shown in the
  PR body or a comment, not committed to `main`, docs included, and never pushed on a branch of their own (`artifacts/*`, `pr-assets/*`:
  every clone fetches them; `docs/operations/collaboration.md`, "Screenshots in PRs"). Do not commit images or videos under `docs/`;
  only app resources and website assets live in Git. `scripts/test/test_no_committed_screenshots.py` blocks new ones.

<!-- moved-from: CLAUDE.md "Development workflow" -->
## Development workflow

People and Agents follow the same steps, each with their own GitHub account. Templates and copyable `gh` commands: `docs/operations/collaboration.md`.

1. **Look for duplicates**: `gh issue list --state all --search "<keywords>"` and `gh pr list --state all --search "<keywords>"`, closed
   and merged ones included.
2. **Claim the existing issue, or create one** (`enhancement` for features, `bug` for fixes) saying what and why.
3. **Claim before you start**: comment `Claim:` / `Plan:` / `ETA:`; an Agent adds `Agent: yes (<machine id> / <branch or session>)`,
   using the config's machine id, never the host name. The author of the latest claim owns the work; nobody is assigned.
   Work that touches UI, settings or defaults, or how something is counted adds `Acceptance:`, criteria written against
   `docs/design/PRINCIPLES.md` (which principles, and what evidence shows each is met).
4. **Claimed by someone else**: if the owner updated it in the last 24 hours, leave it alone (adding information is fine). After 24 hours
   without an update, comment `Take over:` with the reason. Renew your own claim with `Progress:`.
5. **Work on your own branch / worktree** named with the issue number (`fix/123-xxx`). Bring it up to date by merging `origin/main`
   (preferred over a rebase; never force-push). Giving up: comment `Abandon:` with how far you got.
6. **Open one PR per issue** with `Fixes #N` / `Closes #N` (or `Refs #N` to link without closing) in the body. Fill in
   `.github/pull_request_template.md`, including the principles self-check when the change touches UI, settings, defaults or counts.
   `merge-pr.sh` refuses a PR that links no issue or whose title or body is not English (`scripts/hooks/pr_text_check.py`).
7. **Verify locally and hand off to `ma-review` / `ma-merge`**: run the checks in "Build and verify" for every affected area, including
   workflow lint for CI changes, and inspect light/dark before-and-after screenshots for UI changes (new optional entries must ship
   hidden by default per `docs/architecture/core-ui-governance.md`). PRs run Core UI Governance, PR Fast Guards and, when they change
   `android/`, the Android release Kotlin compile. A scheduler dispatches full CI
   on `main`; its failures are fixed separately and do not replace the PR's local verification (`docs/operations/testing.md`, "Hosted CI").
   Leave the Ready PR for the managed `ma-review` / `ma-merge` pipeline; direct merges via `scripts/hooks/merge-pr.sh <number>` are
   reserved for explicitly authorized maintainer emergency bypasses (which still run privacy scans, ratchets and exact-head squash).

<!-- moved-from: CLAUDE.md "Build and verify" -->
## Build and verify

- Run commands from the repository root unless a step specifies another directory.
- While developing, run only the affected tests. For example, run
  `(cd server && go test -run '^TestProgramOfMatchesTheCommandDirectory$' ./internal/update)`.
- Before pushing, run `scripts/check-fast.sh` once, in the background if it may queue. It is the one local entry for the
  tests a change affects. It includes uncommitted changes, shares the build cache between worktrees, splits the largest
  packages, waits for a build slot and ends with one result line. Each failure has a `rerun:` command: fix it and run that
  command alone. `--compare-main` checks whether `main` fails the same test. For manual runs, use the comparison helper
  instead of checking out `main` yourself. Worktrees on one machine share results. For the example above, run
  `python3 scripts/ci/check_fast_compare.py tests ./internal/update TestProgramOfMatchesTheCommandDirectory`.
- Use `-race` only when the change touches goroutines, locks, channels or shared state, and only on the tests that reach
  them. Run a whole package by hand only when the change affects all of it, such as a shared test helper. Prefix either
  `go test` command with `python3 scripts/heavy_slot.py run --kind go --`. In `server/`, use `../scripts/heavy_slot.py`.
- `scripts/ci/affected.sh` is the PR's gate, not a local entry: it needs Docker, reads only committed changes and never queues.
- Do not re-run passing checks or benchmark unless asked. Hard-to-reproduce bugs and risky migrations are exempt and may
  be checked as much as needed.
- Portable CI: `scripts/ci/server.sh`, `scripts/ci/web.sh`, `scripts/ci/android.sh`, `scripts/ci/apple.sh`, `scripts/ci/scripts.sh`;
  runtime/SDK checks: `scripts/ci/runtimes.sh`. Same scripts locally and on hosted runners, no private config or signing secrets.
  Dependencies, optional path filters, coverage and cost: `docs/operations/testing.md` ("Hosted CI"). Manual dispatch defaults to all
  platform checks; PRs run the incremental checks described above.
- Server: `scripts/test/test-server.sh` (real Postgres on the hub machine); portable CI creates its own disposable Postgres 18 container.
  Format changed Go files with `gofmt -w` and their paths before pushing. `python3 scripts/ci/gofmt.py server sdk/go`
  only checks formatting (`gofmt -l`). `scripts/check-fast.sh` checks the changed Go files.
  Deploy with `scripts/deploy/deploy.sh [--platforms host|auto|list] [--fast-web|--skip-web] [--go-jobs N] [machine id…]` (see [platform selection](config.md)).
- iOS: `scripts/app/sim.sh [--with-watch] [-openSession <machine>/<session>]` builds, installs on your simulator and pairs it; without
  `--with-watch` it leaves out the watch app and share extension, and it builds only the Rust core's simulator slice
  (`docs/operations/testing.md`, "Development builds"). Before xcodegen / Xcode, run `python3 scripts/persona_config.py xcconfig`, and
  before a phone or Designed-for-iPad build in Xcode, `native/app-core/scripts/build-apple.sh` with no flag; before a manual `xcodebuild`,
  `eval "$(python3 scripts/persona_config.py env)"` or an old Xcode reports errors that look like someone else's breakage.
- Android: `scripts/app/android.sh [install|apk|test|lint|shots]` (`docs/android/android.md`).
- Shared Rust core: `scripts/ci/core.sh` (needs rustup); a change to a wire type regenerates the clients' codecs (`native/app-core/README.md`).
- HarmonyOS: from `harmony/`, run `../scripts/ci/harmony-host.sh` (Node.js 24+, includes the domain suite), then `devecocli build --build-mode release` with the API 26 SDK and locked native SSH core. Return to the repository root. For native device checks and fixture setup, see `docs/harmony/harmony.md` ("Verification").
- Web: run `(cd web && npm test && npm run build)`. After merging the latest `origin/main`, run `(cd web && npm run build)` again.
  The build reports how much of the shared `FIRST_SCREEN_BUDGET` remains. Deploy with `scripts/deploy/deploy.sh web` (`docs/web/web.md`).
- Run `python3 scripts/privacy_check.py` for every change. For docs, this block runs it together with the path, Go path,
  section and wire checks. The section check verifies quoted headings. The wire check verifies the tables for WebSocket types,
  feature flags, extension points and manifest fields.

  ```sh
  python3 scripts/privacy_check.py &&
  python3 scripts/test/test_doc_paths.py &&
  python3 scripts/test/test_doc_go_paths.py &&
  python3 scripts/test/test_doc_sections.py &&
  python3 scripts/test/test_doc_wire.py
  ```

- Portable count ratchets (fixed sleeps, web font sizes, prompt language, hard-coded text, prompt sizes, the Android baselines) fail
  only when a count rises, so a PR need not lower a baseline, and `merge-pr.sh` refuses one that raises any baseline
  (`scripts/ci/changed_ratchets.py`); `python3 scripts/ci/lower_baselines.py` is tidying anyone can run
  (`docs/operations/testing.md`, "Count ratchets"). The Apple ratchets (`TokenRatchetTests`, the perf and isolation baselines) still
  fail on a fall.
- Releases: after upload, follow [Every release](release.md#every-release) with the printed build number.
  Verify Internal access and the external testing and Beta App Review status for that build before reporting the result.
