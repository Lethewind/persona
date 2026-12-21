#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
lane="${1:-all}"
usage='Usage: scripts/ci/server.sh [all|compile|build|node|managers|other|core-node|core-managers|core-other]'
[ "$#" -le 1 ] || { printf '%s\n' "$usage" >&2; exit 2; }
case "$lane" in all|compile|build|node|managers|other|core-node|core-managers|core-other) ;; *) printf 'Unknown server lane: %s\n%s\n' "$lane" "$usage" >&2; exit 2 ;; esac
# Go's build cache key holds each package's directory unless -trimpath is set: add it, so checkouts and worktrees
# share compiled packages (#10614). The helper keeps the caller's GOFLAGS; vet clears -ldflags on its command line.
GOFLAGS=$(sh scripts/test/go_trimpath.sh)
export GOFLAGS

# The first-stage compile precheck: formatting, production compilation/vet and the Windows cross-build/vet. The
# function is shared by compile, build and all so the two lanes cannot drift. `compile` exits before Postgres and the
# test shards; it is NOT a substitute for `build`'s build-tag, tunnel, core-only, module-omission, schema/SDK and
# sample-extension steps, or for any test, privacy, guard or ratchet acceptance (docs/operations/testing.md).
# CI_VET_SECONDS: the two vet steps' budget (600 s unless set). With no cache on a hosted runner, Server vet took
# 248-373 s and Windows node build and vet 256-387 s in three runs of 2026-12-10 (#28437); before #28554 a cold vet
# took 576 s or more and the compile-only job had 1800 s (#28111).
compile_steps() {
  local vet_seconds="${CI_VET_SECONDS:-600}"
  ci_run 'Go formatting' 120 python3 scripts/ci/gofmt.py server sdk/go
  ci_run 'Server vet' "$vet_seconds" bash -c 'cd server && go vet -ldflags= ./...'
  ci_run 'Server build' 600 bash -c 'cd server && go build ./...'
  ci_run 'Windows node build and vet' "$vet_seconds" bash -c 'cd server && GOOS=windows GOARCH=amd64 go build ./... && GOOS=windows GOARCH=amd64 go vet -ldflags= ./...'
}

if [ "$lane" = all ] || [ "$lane" = build ] || [ "$lane" = compile ]; then
  compile_steps
fi
if [ "$lane" = compile ]; then exit 0; fi

if [ "$lane" = all ] || [ "$lane" = build ]; then
  # The release's tags (server/build-tags.txt, server/internal/buildtags): the programs build with them on Linux and
  # macOS, and the tunnel works with the tailscale.com subset they leave.
  ci_run 'Server programs with build-tags.txt' 600 bash -c 'cd server && t="$(cat build-tags.txt)" && go build -tags "$t" ./cmd/... && GOOS=darwin GOARCH=arm64 go build -tags "$t" ./cmd/...'
  ci_run 'Tunnel tests with build-tags.txt' 300 bash -c 'cd server && go test -tags "$(cat build-tags.txt)" -count=1 -timeout=4m ./internal/buildtags/... ./internal/tunnel/...'
  # The core alone runs (#13978): a persona_core_only hub and manager start against a disposable Postgres, the manager
  # loads no module, every module's program, extension and route is absent, and both stop cleanly.
  ci_run 'Core-only hub smoke' 900 python3 scripts/ci/core-only-smoke.py
  # Each module left out on its own (server/internal/modules/<id>/module.json, so a module that moves is covered with no
  # edit here; a "-" in the id is "_" in its tag): the server builds and the module list passes. The guards
  # (internal/archguard) pass once, untagged, after the loop: no tag changes them (their test binaries hold no file a tag
  # selects, they read the source whatever the build, and their `go list` never gets the tag), so a run per module
  # repeated the same 76-125 s and kept the step past its 900 s with 5-9 of 21 modules done (#30089).
  ci_run 'Builds without each module' 900 bash -c 'cd server && for m in internal/modules/*/module.json; do id="$(basename "$(dirname "$m")")" && t="persona_without_${id//-/_}" && go build -tags "$t" ./... && go test -tags "$t" -count=1 -timeout=4m ./internal/modules/all/... || exit 1; done && go test -count=1 -timeout=4m ./internal/archguard/...'
  ci_run 'Extension schema and SDK bundle' 300 bash -c 'python3 scripts/test/test_extension_schema.py && python3 scripts/test/test_module_schema.py && python3 scripts/test/test_sdk_bundle.py'
  ci_run 'Go SDK tests' 300 bash -c 'cd sdk/go && go test -count=1 -timeout=4m ./...'
  # The sample extensions' own tests: gofmt over every sample, then go vet and go test in each sample module
  # (quicknotes: a page/route/flag sample; reminders: scheduled jobs and a switchable alert category, #13402).
  ci_run 'Sample extension tests' 300 bash -c 'test -z "$(gofmt -l sdk/examples)" && for d in quicknotes reminders; do (cd "sdk/examples/$d" && go vet ./... && go test -count=1 -timeout=4m ./...) || exit 1; done'
  # The Quick notes sample on a persona_core_only hub with a disposable Postgres: absent, installed (flag, navigation
  # entry, route, stored value), switched off (entry points gone, stored file unchanged), on again and uninstalled.
  ci_run 'Core-only sample extension' 900 python3 scripts/ci/core-sample.py
  # The Reminders sample's scheduled jobs and alert categories (#13402): the stretch job runs once per forced
  # occurrence across a blue-green hub switch and a SIGKILL restart with no duplicate run, the durable check retries
  # an interrupted mid-run occurrence at attempt 2 with the same run id, a switched-off category answers muted,
  # uninstall deletes the schedule rows, and start delay / run time / alert handoff are measured into evidence.
  ci_run 'Scheduled job sample' 900 python3 scripts/ci/schedule-sample.py
  # The previous stable release opens and reads a database migrated by this checkout (docs/operations/n1-compatibility.md).
  ci_run 'N-1 compatibility' 1200 python3 scripts/ci/n1_compat.py
fi
if [ "$lane" = build ]; then exit 0; fi
# From here, the steps that build internal/assistant's test binary (the five below that test it with a
# persona_without_* tag) and every shard leave out DWARF debug information: TEST_GOFLAGS is GOFLAGS plus
# scripts/test/go_trimpath.sh --test's two flags (#26136). go build, go vet and the steps that build programs as a
# release does keep GOFLAGS. docs/operations/testing.md, "Test binaries without debug information".
TEST_GOFLAGS=$(sh scripts/test/go_trimpath.sh --test)

# Persona Core without its feature modules, one group of steps per lane so that no hosted job outgrows its 20 minutes
# (the build lane alone ran them all and was cancelled at the limit; two lanes were still too few: core-node reached
# 20 minutes with three of them): four shards carry one or two each. `all` runs every group.
# Each step runs only what nothing else runs (#14412): `go build -tags persona_without_<id> ./...` and the module list
# tests per tag, then the guard tests once, are 'Builds without each module' (build lane), and every package's tests
# with persona_core_only are the core-node, core-managers and core-other lanes'. A step's own tag round recompiled
# internal/assistant's and internal/node's test binaries, about two minutes each on a hosted runner, for tests those
# lanes already ran in full.
if [ "$lane" = all ] || [ "$lane" = node ]; then
  ci_run 'Builds without the node modules' 900 bash -c 'cd server && go build -tags persona_core_only ./... && GOOS=windows go build -tags persona_core_only ./cmd/persona-node ./cmd/personad && for t in persona_without_office persona_without_screen_share persona_without_phone_extra persona_without_engines_extra persona_without_computer_use; do GOOS=windows go build -tags "$t" ./cmd/persona-node ./cmd/personad && go test -tags "$t" -count=1 -timeout=6m ./internal/nodecmd/commandport/... ./internal/node/screenport/... ./internal/node/iphoneport/... ./internal/node/engineport/... ./internal/modules/all/node/... ./cmd/persona-node/... && go test -tags "$t" -count=1 -timeout=8m -run "Builtin|IPhone|PortDial|Link|EnginesExtra|Ego|ComputerUse" ./internal/node/ || exit 1; done && go test -tags persona_without_computer_use -count=1 -timeout=6m -run "TestComputerUseProgram" ./internal/modules/all/'
  # The ego/cua -> computer-use ownership stays registered in every build (tag-free composition root), but the
  # provider is compiled out under persona_without_computer_use; assert that presence is reported absent so extmgr
  # gates the programs off instead of defaulting an unknown module to on. persona_core_only covers the same
  # assertion through the core-other shard, which runs ./internal/modules/all with that tag.
  # Persona Core without its feature modules (docs/architecture/core-and-modules.md "The switch"): the core builds, and
  # the module list, the kernel and the assistant's tests of the briefing's paths (they skip what needs the module and
  # check the core without it) pass with the pilot left out; with every module left out they are the core lanes'. The
  # assistant runs a -run subset: its whole package takes about 9 minutes per tag, too long for this lane.
  GOFLAGS="$TEST_GOFLAGS" ci_run 'Core-only and module-less builds' 900 bash -c 'cd server && for t in persona_without_briefing; do go test -tags "$t" -count=1 -timeout=6m ./internal/modapi/... github.com/nwverse/persona/server/extensions/briefing/... ./cmd/briefing/... ./internal/assistant/briefingadapt/... ./internal/assistant/kernel/... && go test -tags "$t" -count=1 -timeout=6m -run "Brief|Module|Setting|Routine|Facts|ScheduledConfiguration|NorthStar|Accept|Later|Golden" ./internal/assistant/ ./internal/assistant/convattention/ ./internal/assistant/webfonts/ || exit 1; done'
fi
if [ "$lane" = all ] || [ "$lane" = node ]; then
  # Mail metadata lives in the composition root, outside the module.json loop.
  # Build this tag explicitly and check the standard program and the old client routes.
  if [ -d server/extensions/mail ]; then
    ci_run 'Builds without the mail module' 900 bash -ec 'cd server; t=persona_without_mail; go build -tags "$t" ./...; go test -tags "$t" -count=1 -timeout=6m ./internal/modules/all/... ./internal/mailwire/... ./internal/extmgr/mailhost/...; go test -tags "$t" -count=1 -timeout=6m -run "Mail|Inbox|Connector|SelfSettings|Sent|Recall|Golden|SourceMove" ./internal/extmgr/'
  fi
  # Meeting recording (docs/architecture/core-and-modules.md "Recording"): left out, the server builds and the core's
  # tests of where it meets the module pass (the routes, capabilities and room tools are absent, the module's paths
  # skip); its own tests do not depend on the tags and run in the shards.
  if [ -d server/internal/modules/recording ]; then
    GOFLAGS="$TEST_GOFLAGS" ci_run 'Builds without the recording module' 900 bash -c 'cd server && for t in persona_without_recording; do go test -tags "$t" -count=1 -timeout=6m ./internal/recordinghost/... && go test -tags "$t" -count=1 -timeout=8m -run "Recording|Meeting|DayRecap|Evening|Minutes|Transcription|JustMe|Attendee|Bus|StartPath" ./internal/assistant/ ./internal/assistant/exttranscribe/ || exit 1; done'
  fi
  # Quick capture (#35361, docs/architecture/core-and-modules.md "The switch"): with the write module left out the
  # server builds, the captureshost seam and the Core read plane (GET list, BriefLines, storage CHECK hooks) still
  # pass and the module list drops captures; the root's Service/HTTP capture write cases skip because the seam has no
  # provider, while the prompt/golden and briefing cases still run. The module's own engine tests are tag-free and run
  # in the shards.
  if [ -d server/internal/modules/captures ]; then
    GOFLAGS="$TEST_GOFLAGS" ci_run 'Builds without the captures module' 900 bash -c 'cd server && t=persona_without_captures; go build -tags "$t" ./...; go test -tags "$t" -count=1 -timeout=6m ./internal/captureshost/... ./internal/assistant/captures/... ./internal/modules/all/... && go test -tags "$t" -count=1 -timeout=8m -run "Capture|Brief" ./internal/assistant/ || exit 1'
  fi
fi
if [ "$lane" = all ] || [ "$lane" = core-node ]; then
  # The built-in modules that run as extension programs (docs/architecture/core-and-modules.md "Provider seams"): left
  # out, the binaries build without their subcommands and the extension host registers no such extension. The modules'
  # own tests do not depend on the tags: they run in the shards.
  if [ -d server/extensions/volc ] || [ -d server/internal/modules/voice ]; then
    GOFLAGS="$TEST_GOFLAGS" ci_run 'Builds without the speech modules' 900 bash -c 'cd server && for t in persona_without_volc persona_without_voice; do go test -tags "$t" -count=1 -timeout=6m ./internal/builtinext/... ./cmd/personad/... ./cmd/persona-manager/... && go test -tags "$t" -count=1 -timeout=6m -run "Volc|Voice|Transcription|Orphan|ModulesOff" ./internal/extmgr/ && go test -tags "$t" -count=1 -timeout=6m -run "TranscriptionEndToEnd" ./internal/assistant/ || exit 1; done'
  fi
  if [ -d server/internal/modules/lark ]; then
    # The Feishu / Lark module (#13404, docs/architecture/core-and-modules.md "Provider seams"): left out, the binaries
    # build, the extension host has no bot client (internal/botport) and no lark-cli adapter or connector
    # (internal/cliport), and their tests skip; the knowledge base's Lark import (internal/assistant/kblark) skips its
    # runs; the rest of the extension host and the assistant's Feishu paths still pass.
    GOFLAGS="$TEST_GOFLAGS" ci_run 'Builds without the Lark module' 900 bash -c 'cd server && for t in persona_without_lark; do go test -tags "$t" -count=1 -timeout=6m ./internal/botport/... ./internal/botcard/... ./internal/larkhost/... ./internal/cliport/... ./internal/cliwire/... ./internal/assistant/kblark/... ./cmd/personad/... ./cmd/persona-manager/... && go test -tags "$t" -count=1 -timeout=8m -run "Lark|Feishu|Bot|Card|Connector|Inbox|Builtin|SelfSettings|Golden" ./internal/extmgr/ && go test -tags "$t" -count=1 -timeout=6m -run "Feishu|Bot|Card|Golden|KBLark" ./internal/assistant/ ./internal/assistant/convattention/ ./internal/assistant/secrets/ || exit 1; done'
  fi
fi
if [ "$lane" = all ] || [ "$lane" = managers ]; then
  if [ -d server/extensions/github ] || [ -d server/extensions/imessage ]; then
    # Keep the managers lane's Messages check on the same dependency rules as the full archguard run.
    ci_run 'Messages stays out of trimmed commands' 180 bash -ec 'cd server; go test -count=1 -run "^TestTrimmedCommandsExcludeOptionalPackages$/^(persona_without_imessage|persona_core_only)$" ./internal/archguard'
    GOFLAGS="$TEST_GOFLAGS" ci_run 'Builds without the connector modules' 900 bash -c 'cd server && for t in persona_without_github persona_without_imessage; do go test -tags "$t" -count=1 -timeout=6m ./internal/githubwire/... ./internal/imessagewire/... ./internal/connector/... ./cmd/persona-node/... && go test -tags "$t" -count=1 -timeout=6m -run "GitHub|IMessage|Connector|Inbox|Sent|Recall|Golden|Subscription|Market|Audit" ./internal/extmgr/ && go test -tags "$t" -count=1 -timeout=6m -run "TestCI|TestIMessage|Builtin|LocalConnector" ./internal/assistant/ ./internal/assistant/owndb/ ./internal/node/ || exit 1; done'
  fi
fi

if [ "$lane" = all ] || [ "$lane" = other ]; then
  ci_run 'Non-root extension container isolation' 420 python3 scripts/ci/extension-container.py
fi
if [ "$lane" = all ] || [ "$lane" = core-other ]; then
  # The core edition installs from its packages (#16239, docs/operations/core-install.md): this machine's packages of
  # both editions built as a release builds them, the document's commands run in a clean container against a disposable
  # Postgres, the install stays core-only through an update check and a second installer run, and the full edition
  # installs from the same directory unchanged.
  ci_run 'Core-only install from packages' 900 python3 scripts/ci/core-install.py --timeout 840
fi

# CI_SERVER_TESTS=0 (CI's routine dispatch, .github/workflows/server-test.yml's build job): the lane's checks above, without
# Postgres or a test shard. Any other value, or none, runs the lane in full.
if [ "${CI_SERVER_TESTS:-1}" = 0 ]; then exit 0; fi

fixture="$(mktemp -d "${TMPDIR:-/tmp}/persona-ci-db.XXXXXX")"
container="persona-ci-db-$(basename "$fixture" | tr '[:upper:]' '[:lower:]')"
cleanup() {
  docker rm -fv "$container" >/dev/null 2>&1 || true
  rm -f "${fixture:?}/database.json"
  rmdir "$fixture" 2>/dev/null || true
}
trap cleanup EXIT
# A disposable test database needs no durability: with fsync on, every commit waited for a busy CI disk and the
# database became the slowest part of the shards (docs/operations/testing.md, "Affected checks").
ci_run 'Postgres 18 fixture' 180 docker run --detach --name "$container" \
  -e POSTGRES_USER=persona -e POSTGRES_PASSWORD=ci-only -e POSTGRES_DB=persona_test \
  -p 127.0.0.1::5432 postgres:18-alpine \
  -c max_connections=500 -c fsync=off -c synchronous_commit=off -c full_page_writes=off
ci_run 'Postgres readiness' 90 python3 scripts/ci/postgres.py "$container" "$fixture/database.json"
if [ "$lane" = all ] || [ "$lane" = node ] || [ "$lane" = core-node ]; then
  # The real-browser package has its own hosted runner, without build or other-package contention.
  ci_run 'Browser runner resources' 60 bash -e -o pipefail -c 'google-chrome --version; getconf _NPROCESSORS_ONLN; free -m; df -h /dev/shm'
fi
# Every step from here is a shard's go test: they take TEST_GOFLAGS (above); core only adds its tag to it.
GOFLAGS=$TEST_GOFLAGS
# With every lane (all), this run's 'Server vet' (compile_steps, above) has already vetted every package of the module,
# test files included, for this GOOS with no build tag, and a vet failure ended the run there. scripts/ci/full.sh sets
# PERSONA_CI_SERVER_VETTED=1 for a shard lane when its server-build lane, which runs that vet, is in the same run and
# fails it on a vet failure. Then the plain shards' go test skips its own vet: server-shards.py --vetted passes
# -vet=off (PERSONA_GO_TEST_VET=1 keeps it). A shard lane run alone, as each hosted job is, has no vet of its own, and
# core only compiles files its tag selects, which that vet has not read: both keep go test's vet.
# docs/operations/testing.md, "Test steps without go test's vet".
vetted=()
if [ "$lane" = all ] || [ "${PERSONA_CI_SERVER_VETTED:-0}" = 1 ]; then vetted=(--vetted); fi
for shard in node managers other; do
  shard_budget=600
  # The managers shard carries the three largest partitioned packages (internal/assistant, internal/hub and
  # internal/modules/voice) plus the other packages. On a loaded shared runner its warm, listing and
  # partition phases can pass the old outer budget (one run was killed at about
  # 903-917s, exit 124). 3300s is the portable/gate outer bound; the inner per-partition Go -timeout stays 10m and
  # the hosted job's limit is 60 minutes for managers and core-managers (#28119), and this budget stops them within it.
  # The warm phase itself compiles only the non-partitioned packages, so the giant packages are not compiled twice
  # (scripts/ci/server-shards.py).
  # 3300 s to measure them under the hosted 60-minute limit (#28119); the final value follows the measurement.
  if [ "$shard" = managers ]; then shard_budget=3300; fi
  if [ "$lane" = all ] || [ "$lane" = "$shard" ]; then
    ci_run "Server $shard tests with Postgres" "$shard_budget" python3 scripts/ci/server-shards.py "$shard" --database-file "$fixture/database.json" ${vetted[@]+"${vetted[@]}"}
  fi
  # Persona Core alone (#13978): the same shard's every package with every module left out (persona_core_only); tests
  # of a module's own behaviour skip without it (needsBriefingModule, needsVoiceModule, needsVolcModule).
  if [ "$lane" = all ] || [ "$lane" = "core-$shard" ]; then
    GOFLAGS="$GOFLAGS -tags=persona_core_only" ci_run "Server $shard tests with Postgres, core only" "$shard_budget" \
      python3 scripts/ci/server-shards.py "$shard" --database-file "$fixture/database.json"
  fi
done
