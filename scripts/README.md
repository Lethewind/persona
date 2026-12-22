# Scripts

Scripts are grouped by purpose and resolve their own repository root. Build/deploy configuration is read only from `PERSONA_CONFIG` or `~/.config/persona/config.json`; runtime state uses `PERSONA_HOME` or `~/.persona`. No previous-brand aliases, fallback configuration reads or dual environment exports are supported. See [configuration](../docs/operations/config.md), [the naming contract](../docs/operations/rename.md) and [the approval-gated cutover](../docs/operations/persona-cutover.md).

| Directory | Purpose | Common entry points |
| --- | --- | --- |
| `ci/` | Portable hosted-runner checks and path/result aggregation | `ci/server.sh`, `ci/web.sh`, `ci/android.sh`, `ci/apple.sh`, `ci/core.sh`, `ci/scripts.sh`, `ci/runtimes.sh`, `ci/hub-image.sh`; the module e2e gate `ci/module-e2e.py` |
| `app/` | Apple / Android builds, simulator control and screenshots | `app/sim-boot.sh`, `app/sim.sh`, `app/android.sh`, `app/personactl.py`, `app/mac-link.sh` |
| `deploy/` | Hub / node installation and service definitions | `deploy/deploy.sh`, `deploy/install.sh`, `deploy/link-systemd.sh` |
| `dev/` | Local development synchronization with isolated output and cache directories | `dev/sync-bundled-extensions.sh` |
| `release/` | App / binary releases, signing and artifact checks | `release/release.sh`, `release/publish.sh`, `release/asc_testflight.py`, `release/entitlements.py` |
| `migrate/` | One-shot, explicitly approved offline maintenance | `migrate/persona-cutover.py` (plan only by default; never starts a service) |
| `mock/` | Synthetic hub and screenshot/demo fixtures | `mock/mock_hub.py`, `mock/mock_scenarios.py`, `mock/make_demo_data.py` |
| `assets/` | Icons, avatar packages and the website's generated assets | `assets/make_icon.py`, `assets/make_alt_icons.py`, `assets/make_persona.py`, `assets/make_site_assets.py` |
| `diag/` | Push replay, client traffic, redacted transcript, assistant token use and memory diagnostics, the live screen's encoding bench | `diag/assistant_token_report.py`, `diag/hub_traffic_report.py`, `diag/agentsync_replay.py`, `diag/pane_probe.py`, `diag/redact_transcript.py`, `diag/relay_body_rss.py`, `diag/core_size.py` (Persona Core lines and binary sizes), `diag/screenbench/` (`swift run -c release --package-path scripts/diag/screenbench screenbench`) |
| `test/` | Server, protocol, source and script regression checks | `test/check-fast.sh`, `test/test-server.sh`, `test/test_doc_paths.py`, `test/isolation-lint.sh` (blocking calls on the main actor in `apple/`; its SwiftSyntax package is `test/isolation-lint/`) |
| `hooks/` | Privacy hooks, the trusted Deno adapter check and PR merging | `hooks/merge-pr.sh`, `hooks/check-deno-adapter.sh` |
| `operations/` | Maintainer automation, including semantic PR review and exact-head merging | `operations/pr_watch.py`, `operations/pr_watch_merge.py`; [configuration](../docs/operations/pr-review-automation.md) |
| `gen/` | Generated extension and hub wire types (`schema/extension`, `schema/wire`), SDK bundles and the domain and component scaffolds | `gen/extension_schema.py` (the command; the generator is `gen/wiregen/`, one module per language), `gen/sdk_bundle.py`, `gen/sync-sdk.sh`, `gen/new_domain_slice.py`, `gen/new_component.py` |
| `i18n/` | Localization checks and catalog synchronization | `i18n/apple_l10n.py`, `i18n/apple_l10n.py check` |

## Shared tools

- `mock/turn_folding_hub.py` serves isolated synthetic Apple chats for running/completed execution and compaction with a failed tool. Run it on an unused loopback port and point `AppleTurnFoldingTests` at it; never use a production hub for this suite.
- `mock/mock_domains.py` is the mock hub's domain registry: a new made-up area of the hub is a module with `register(d)` and one line in its `DOMAINS`, not another edit of `mock/mock_hub.py` (`docs/operations/testing.md` "Mock hub domains"). A block moved out of `mock/mock_hub.py` lists the names it took in `mock/test_mock_domains.py`'s `MOVED`, so a branch that brings it back fails. `mock/mock_hub.py` takes no new `MOCK_*` switch, nor a new value on one: the names it may read are in `mock/mock_hub_switches.txt`, held by `mock/test_mock_hub.py`, and `mock/mock_hub_switches.py pending` lists the names open PRs add; with `--write`, run the day the freeze lands, it rewrites the list (#12737).
- `test/name_freezes.py pending` lists the names open PRs add to the server's frozen central lists (`assistantwire.Routes`, `prompts/assistant.go`, `proto.Features`), whose check is `server/internal/archguard/central_lists_test.go`; `--write` rewrites their files the day a freeze lands, and only prunes a list `main` has already, reporting a name `main` has that the list lacks as an error rather than adding it (`docs/server/architecture.md` "Registering a domain's entries"). The mock hub's switch freeze takes its list format and its reading of open PRs from the same module (#12844). It also freezes the server packages that declare no layer (`server/internal/archguard/testdata/domain_layers/undeclared.txt`, `docs/server/architecture.md` "Domain model"), reading their names from the whole tree; `--only` limits a run to some lists.
- `gen/new_domain_slice.py go <dir under server/internal> --doc "<one sentence>" [flags]` starts a server domain package that follows the domain rules from its first line: value objects, closed sets with visitors, its failure family, an entity with a staged builder, a decider and an adapter, with black-box tests and the `rules_test.go` hook (`docs/server/architecture.md` "Domain model"). It refuses a directory that exists; `--help` says what each flag writes. Its golden, `server/internal/archguard/testdata/scaffold`, is checked by `test/test_new_domain_slice.py`. Swift, Kotlin and web flavours arrive with each platform's first domain module.
- `gen/new_component.py <name> --doc "<one sentence>" [--hooks]` starts one component of the assistant that builds and passes its own tests on the first run: the component on its `Host` over `platform.Base`, a test on a `platformtest` fake `Host`, the root's adapter and accessor, the `Service` field that accessor reads, and the list entries a new package needs (`docs/server/architecture.md` "The assistant root package"). A new feature goes into a component by default; the root package only shrinks. It refuses a name the tree already uses, and `--help` says what each flag writes. Its golden, `server/internal/archguard/testdata/component`, is checked by `test/test_new_component.py`, which also builds what it writes.
- `persona_config.py` reads private build/deploy configuration and generates Xcode settings without changing registered app IDs.
- `persona_identity.py --service hub|node|link` resolves only a matching canonical service's root. It honors unit resets, ordered drop-ins, XDG paths, HOME-only environment files and unset rules; it never executes configuration or exposes other credentials. `--prepare` creates only the selected directory, with no directory aliases. `--prefix` resolves remote paths using the remote HOME.
- `privacy_check.py` scans repository/staged content. Git hooks, web builds and CI use it.
- `host_bash.py` names the bash a Python script starts: plain `bash` on macOS and Linux, Git for Windows' `bin\bash.exe` on Windows (`PERSONA_BASH`, else beside the `git.exe` on PATH, else `%ProgramFiles%\Git`), never WSL's `System32\bash.exe` that a bare `bash` or `shutil.which("bash")` reaches there. Start bash as `host_bash.bash()`; `scripts/test/test_host_bash.py` rejects a bare one ([Windows lessons](../docs/lessons/windows.md)).
- `heavy_slot.py run --kind xcode|gradle|go|web -- <command>` runs a heavy build in one of a few machine-wide slots of its kind, so parallel worktrees queue instead of thrashing; `sim.sh`, `android.sh` and `check-fast.sh` use it, and `PERSONA_HEAVY_SLOTS=0` turns it off ([heavy build slots](../docs/operations/testing.md#heavy-build-slots)).
- Existing non-brand shell shortcuts (`sim.sh`, `android.sh`, `deploy.sh`, `release.sh` and others) only forward arguments/environment/stdin/exit status to their grouped implementation. Repository examples use grouped paths. Python tools have only their canonical entry points.

## Verification

Use synthetic fixtures and an isolated outer HOME for script tests. Server tests need a real **test** Postgres database under `PERSONA_TEST_DATABASE_URL`; never let a failed environment override select live configuration. Test modules may import neighboring helpers, so run each in its own directory rather than assuming one top-level discovery covers every suite.

```sh
n=0 failed=""
for f in $(find scripts -name 'test_*.py' -not -path '*/node_modules/*' | sort); do
  grep -q unittest "$f" || continue  # a verification script, not a suite: CI skips it too (scripts/ci/python-tests.py)
  n=$((n + 1))
  (cd "$(dirname "$f")" && python3 -B -m unittest -q "$(basename "$f" .py)") || failed="$failed $f"
done
printf '%s suites, failed:%s\n' "$n" "${failed:- none}"
[ -z "$failed" ]
node scripts/test/pr_needs_issue_test.mjs
python3 scripts/privacy_check.py
python3 scripts/gen/extension_schema.py --check
```

The doc/source checks verify current paths, top-level docs registration, shell syntax, Python 3.9 syntax/annotations and real mock startup. Do not raise token baselines or remove checks to pass a rename. macOS's Python 3.9 needs postponed annotations for `X | None`. Actual deployments/releases require separate approval; a passing synthetic test is not permission to operate live services.
