#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
lane="${1:-all}"
usage='Usage: scripts/ci/server.sh [all|compile|build|build-compile|build-vet-1|build-vet-2|build-vet-3|build-vet-4|build-vet-5|build-vet-6|build-windows|build-windows-vet-1|build-windows-vet-2|build-windows-vet-3|build-windows-vet-4|build-windows-vet-5|build-windows-vet-6|build-tags|build-modules-1|build-modules-2|build-modules-3|build-modules-4|build-modules-5|build-modules-6|build-modules-7|build-modules-8|build-modules-9|build-modules-10|build-modules-test-1|build-modules-test-2|build-modules-test-3|build-modules-test-4|build-modules-test-5|build-modules-test-6|build-modules-test-7|build-modules-test-8|build-modules-test-9|build-modules-test-10|build-archguard|build-smoke|build-core-sample|build-schedule-sample|build-n1|node|managers|managers-large|other|core-node|core-managers|core-managers-large|core-other]'
[ "$#" -le 1 ] || { printf '%s\n' "$usage" >&2; exit 2; }
case "$lane" in all|compile|build|build-compile|build-vet-[1-6]|build-windows|build-windows-vet-[1-6]|build-tags|build-modules-[1-9]|build-modules-10|build-modules-test-[1-9]|build-modules-test-10|build-archguard|build-smoke|build-core-sample|build-schedule-sample|build-n1|node|managers|managers-large|other|core-node|core-managers|core-managers-large|core-other) ;; *) printf 'Unknown server lane: %s\n%s\n' "$lane" "$usage" >&2; exit 2 ;; esac
# Go's build cache key holds each package's directory unless -trimpath is set: add it, so checkouts and worktrees
# share compiled packages (#10614). The helper keeps the caller's GOFLAGS; vet clears -ldflags on its command line.
GOFLAGS=$(sh scripts/test/go_trimpath.sh)
export GOFLAGS

# The first-stage compile precheck: build/vet for the current Go target and windows/amd64, formatting. The
# function is shared by compile, build and all so the two lanes cannot drift. `compile` exits before Postgres and the
# test shards; it is NOT a substitute for `build`'s build-tag, tunnel, core-only, module-omission, schema/SDK and
# sample-extension steps, or for any test, privacy, guard or ratchet acceptance (docs/operations/testing.md).
# CI_VET_SECONDS: the two vet steps' budget (600 s unless set). With no cache on a hosted runner, Server vet took
# 248-373 s and Windows node build and vet 256-387 s in three runs of 2026-12-10 (#28437); before #28554 a cold vet
# took 576 s or more and the compile-only job had 1800 s (#28111).
compile_host_steps() {
  local vet_seconds="${CI_VET_SECONDS:-600}"
  ci_run 'Server vet' "$vet_seconds" bash -c 'cd server && go vet -ldflags= ./...'
  # Throwaway compile check (binaries are discarded); -ldflags=-w skips DWARF generation without invalidating GOCACHE.
  ci_run 'Server build' 600 bash -c 'cd server && go build -ldflags=-w ./...'
}

compile_host_build_step() {
  # Throwaway compile check (binaries are discarded); -ldflags=-w skips DWARF generation without invalidating GOCACHE.
  # Hosted CI runs this separately from build-vet-1..6 so the shared `build` GOCACHE stays ~786 MB zstd (build-only)
  # instead of ~2.22 GB (test-variant .a archives written by `go vet ./...`), speeding up every shard's cache restore.
  ci_run 'Server build' 600 bash -c 'cd server && go build -ldflags=-w ./...'
}

compile_windows_step() {
  local vet_seconds="${CI_VET_SECONDS:-600}"
  # Run go vet before go build (matching compile_host_steps): go vet compiles packages and test variants in one action
  # graph and populates GOCACHE, so the subsequent go build hits cache and only links ./cmd/... binaries (skipping DWARF
  # generation with -ldflags=-w since this check discards output binaries).
  ci_run 'Windows node build and vet' "$vet_seconds" bash -c 'cd server && GOOS=windows GOARCH=amd64 go vet -ldflags= ./... && GOOS=windows GOARCH=amd64 go build -ldflags=-w ./...'
}

compile_windows_build_step() {
  # Hosted CI splits Windows cross-compile from build-windows-vet-1..6 so each lane finishes under 2m and the
  # shared `build-windows` GOCACHE stays slim (~800 MB zstd instead of ~2.21 GB).
  ci_run 'Windows node build' 600 bash -c 'cd server && GOOS=windows GOARCH=amd64 go build -ldflags=-w ./...'
}

compile_gofmt_step() {
  # Last: an unformatted file ends the lane, and before the compile it left the hosted cache with nothing to save.
  ci_run 'Go formatting' 120 python3 scripts/ci/gofmt.py server sdk/go
}

compile_steps() {
  compile_host_steps
  compile_windows_step
  compile_gofmt_step
}

build_tags_steps() {
  # Build release-tagged programs for the current Go target and darwin/arm64 concurrently, then run the tunnel tests
  # exercising the tailscale.com subset selected by server/build-tags.txt.
  ci_run 'Server programs with build-tags.txt' 600 bash -ec 'cd server; t="$(cat build-tags.txt)"; go build -tags "$t" ./cmd/... & p1=$!; GOOS=darwin GOARCH=arm64 go build -tags "$t" ./cmd/... & p2=$!; rc=0; wait "$p1" || rc=$?; wait "$p2" || rc=$?; exit "$rc"'
  ci_run 'Tunnel tests with build-tags.txt' 300 bash -c 'cd server && go test -tags "$(cat build-tags.txt)" -count=1 -timeout=4m ./internal/buildtags/... ./internal/tunnel/...'
}

build_smoke_steps() {
  # The core alone runs (#13978): a persona_core_only hub and manager start against a disposable Postgres, the manager
  # loads no module, every module's program, extension and route is absent, and both stop cleanly.
  # Run the three fast, independent schema/SDK/sample checks concurrently with the core-only hub smoke so they finish
  # before the hub smoke completes instead of adding ~20-50s serially at the end of build-smoke.
  if [ "$lane" = build-smoke ]; then
    local log_schema log_sdk log_samples p_schema p_sdk p_samples rc=0
    log_schema=$(mktemp "${TMPDIR:-/tmp}/persona-smoke-schema.XXXXXX")
    log_sdk=$(mktemp "${TMPDIR:-/tmp}/persona-smoke-sdk.XXXXXX")
    log_samples=$(mktemp "${TMPDIR:-/tmp}/persona-smoke-samples.XXXXXX")
    trap 'rm -f "${log_schema:-}" "${log_sdk:-}" "${log_samples:-}"' RETURN
    ci_run 'Extension schema and SDK bundle' 300 bash -c 'python3 scripts/test/test_extension_schema.py && python3 scripts/test/test_module_schema.py && python3 scripts/test/test_template_schema.py && python3 scripts/test/test_sdk_bundle.py' >"$log_schema" 2>&1 &
    p_schema=$!
    ci_run 'Go SDK tests' 300 bash -c 'cd sdk/go && go test -ldflags=-w -count=1 -timeout=4m ./...' >"$log_sdk" 2>&1 &
    p_sdk=$!
    ci_run 'Sample extension tests' 300 bash -c 'test -z "$(gofmt -l sdk/examples)" && for d in quicknotes reminders; do (cd "sdk/examples/$d" && go vet ./... && go test -ldflags=-w -count=1 -timeout=4m ./...) || exit 1; done' >"$log_samples" 2>&1 &
    p_samples=$!
    ci_run 'Core-only hub smoke' 900 python3 scripts/ci/core-only-smoke.py || rc=$?
    wait "$p_schema" || rc=$?
    cat "$log_schema"
    wait "$p_sdk" || rc=$?
    cat "$log_sdk"
    wait "$p_samples" || rc=$?
    cat "$log_samples"
    return "$rc"
  fi
  ci_run 'Core-only hub smoke' 900 python3 scripts/ci/core-only-smoke.py
  ci_run 'Extension schema and SDK bundle' 300 bash -c 'python3 scripts/test/test_extension_schema.py && python3 scripts/test/test_module_schema.py && python3 scripts/test/test_template_schema.py && python3 scripts/test/test_sdk_bundle.py'
  ci_run 'Go SDK tests' 300 bash -c 'cd sdk/go && go test -ldflags=-w -count=1 -timeout=4m ./...'
  # The sample extensions' own tests: gofmt over every sample, then go vet and go test in each sample module
  # (quicknotes: a page/route/flag sample; reminders: scheduled jobs and a switchable alert category, #13402).
  ci_run 'Sample extension tests' 300 bash -c 'test -z "$(gofmt -l sdk/examples)" && for d in quicknotes reminders; do (cd "sdk/examples/$d" && go vet ./... && go test -ldflags=-w -count=1 -timeout=4m ./...) || exit 1; done'
}

build_modules_steps() {
  # Each module left out on its own (server/internal/modules/<id>/module.json, so a module that moves is covered with no
  # edit here; a "-" in the id is "_" in its tag): the server builds and the module list passes with bounded concurrency
  # (CI_SERVER_MODULE_JOBS, default 2 workers x -p 4, ordered output replay, strict failure aggregation). The guards
  # (internal/archguard) pass once, untagged, after the parallel module builds: no tag changes them (#30089).
  ci_run 'Builds without each module' 900 python3 scripts/ci/server-module-builds.py
}

build_core_sample_steps() {
  # The Quick notes sample on a persona_core_only hub with a disposable Postgres: absent, installed (flag, navigation
  # entry, route, stored value), switched off (entry points gone, stored file unchanged), on again and uninstalled.
  ci_run 'Core-only sample extension' 900 python3 scripts/ci/core-sample.py
}

build_schedule_sample_steps() {
  # The Reminders sample's scheduled jobs and alert categories (#13402): the stretch job runs once per forced
  # occurrence across a blue-green hub switch and a SIGKILL restart with no duplicate run, the durable check retries
  # an interrupted mid-run occurrence at attempt 2 with the same run id, a switched-off category answers muted,
  # uninstall deletes the schedule rows, and start delay / run time / alert handoff are measured into evidence.
  ci_run 'Scheduled job sample' 900 python3 scripts/ci/schedule-sample.py
}

build_n1_steps() {
  # The previous stable release opens and reads a database migrated by this checkout (docs/operations/n1-compatibility.md).
  ci_run 'N-1 compatibility' 1200 python3 scripts/ci/n1_compat.py
}

if [ "$lane" = all ] || [ "$lane" = build ] || [ "$lane" = compile ]; then
  compile_steps
fi
if [ "$lane" = compile ]; then exit 0; fi

if [ "$lane" = build-compile ]; then
  compile_host_build_step
  compile_gofmt_step
  exit 0
fi
case "$lane" in
  build-vet-[1-6])
    vet_shard="${lane#build-vet-}"
    ci_run "Server vet (${vet_shard}/6)" "${CI_VET_SECONDS:-600}" python3 scripts/ci/server-vet.py --shard "${vet_shard}/6"
    exit 0
    ;;
esac
if [ "$lane" = build-windows ]; then
  compile_windows_build_step
  exit 0
fi
case "$lane" in
  build-windows-vet-[1-6])
    vet_shard="${lane#build-windows-vet-}"
    ci_run "Windows node vet (${vet_shard}/6)" "${CI_VET_SECONDS:-600}" python3 scripts/ci/server-vet.py --goos windows --goarch amd64 --shard "${vet_shard}/6"
    exit 0
    ;;
esac
if [ "$lane" = build-tags ]; then
  build_tags_steps
  exit 0
fi
case "$lane" in
  build-modules-[1-9]|build-modules-10)
    shard_idx="${lane#build-modules-}"
    ci_run "Builds without each module (${shard_idx}/10, build)" 900 python3 scripts/ci/server-module-builds.py --shard "${shard_idx}/10" --phase build --skip-archguard
    exit 0
    ;;
  build-modules-test-[1-9]|build-modules-test-10)
    shard_idx="${lane#build-modules-test-}"
    ci_run "Builds without each module (${shard_idx}/10, test)" 900 python3 scripts/ci/server-module-builds.py --shard "${shard_idx}/10" --phase test --skip-archguard
    exit 0
    ;;
esac
if [ "$lane" = build-archguard ]; then
  ci_run 'Untagged server archguard' 600 python3 scripts/ci/server-module-builds.py --archguard-only
  exit 0
fi
if [ "$lane" = build-smoke ]; then
  build_smoke_steps
  exit 0
fi
if [ "$lane" = build-core-sample ]; then
  build_core_sample_steps
  exit 0
fi
if [ "$lane" = build-schedule-sample ]; then
  build_schedule_sample_steps
  exit 0
fi
if [ "$lane" = build-n1 ]; then
  build_n1_steps
  exit 0
fi

if [ "$lane" = all ] || [ "$lane" = build ]; then
  build_tags_steps
  build_smoke_steps
  build_modules_steps
  build_core_sample_steps
  build_schedule_sample_steps
  build_n1_steps
fi
if [ "$lane" = build ]; then exit 0; fi
# From here, the steps that build internal/assistant's test binary (the five below that test it with a
# persona_without_* tag) and every shard leave out DWARF debug information: TEST_GOFLAGS is GOFLAGS plus
# scripts/test/go_trimpath.sh --test's two flags (#26136). go build, go vet and the steps that build programs as a
# release does keep GOFLAGS. docs/operations/testing.md, "Test binaries without debug information".
TEST_GOFLAGS=$(sh scripts/test/go_trimpath.sh --test)

# CI_SERVER_TESTS: 0 runs a lane's checks (from here to its test fixture) without its shard, `only` the shard without
# the checks, anything else both. The hosted workflow runs the two in separate jobs, so that a check that fails or runs
# out of time does not keep the shard's tests from running.
shard_lane=$lane
if [ "${CI_SERVER_TESTS:-1}" = only ]; then lane=tests-only; fi

# Spread the module-omission checks across node, core-node and managers. Local `all` runs every group.
# Each step runs only what nothing else runs (#14412): `go build -tags persona_without_<id> ./...` and the module list
# tests per tag, then the guard tests once, are 'Builds without each module' (build lane), and every package's tests
# with persona_core_only are the core-* lanes'. A step's own tag round recompiled
# internal/assistant's and internal/node's test binaries, about two minutes each on a hosted runner, for tests those
# lanes already ran in full.
if [ "$lane" = all ] || [ "$lane" = node ]; then
  ci_run 'Builds without the node modules' 900 bash -c 'cd server && go build -tags persona_core_only ./... && GOOS=windows go build -tags persona_core_only ./cmd/persona-node ./cmd/personad && for t in persona_without_screen_share persona_without_phone_extra persona_without_engines_extra persona_without_computer_use; do GOOS=windows go build -tags "$t" ./cmd/persona-node ./cmd/personad && go test -tags "$t" -count=1 -timeout=6m ./internal/nodecmd/commandport/... ./internal/node/screenport/... ./internal/node/iphoneport/... ./internal/node/engineport/... ./internal/modules/all/node/... ./cmd/persona-node/... && go test -tags "$t" -count=1 -timeout=8m -run "Builtin|IPhone|PortDial|Link|EnginesExtra|Ego|ComputerUse" ./internal/node/ || exit 1; done && go test -tags persona_without_computer_use -count=1 -timeout=6m -run "TestComputerUseProgram" ./internal/modules/all/'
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
  # tests of where it meets the extension pass (routes, capabilities and room tools absent; Core KB history reads stay).
  if [ -d server/extensions/recording ]; then
    ci_run 'Server build without the recording module' 600 bash -c 'cd server && go build -tags persona_without_recording ./...'
    GOFLAGS="$TEST_GOFLAGS" ci_run 'Builds without the recording module' 900 bash -c 'cd server && for t in persona_without_recording; do go test -tags "$t" -count=1 -timeout=6m ./internal/modules/all/... ./internal/assistant/meetingbook/... && go test -tags "$t" -count=1 -timeout=8m -run "Recording|Meeting|DayRecap|Evening|Minutes|Transcription|JustMe|Attendee|Bus|StartPath" ./internal/assistant/ ./internal/assistant/exttranscribe/ || exit 1; done'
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

# With tests disabled, core-other stops here before its test fixture and Go shard. The build lane exits earlier.
# The smoke and install checks above still start their own disposable Postgres instances.
if [ "${CI_SERVER_TESTS:-1}" = 0 ]; then exit 0; fi
lane=$shard_lane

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
# fails it on a vet failure; the hosted workflow sets it for the same reason (.github/workflows/server-test.yml). Then
# the plain shards' go test skips its own vet: server-shards.py --vetted passes -vet=off (PERSONA_GO_TEST_VET=1 keeps
# it). A shard lane run alone has no vet of its own, and core only compiles files its tag selects, which that vet has not
# read: both keep go test's vet.
# docs/operations/testing.md, "Test steps without go test's vet".
vetted=()
if [ "$lane" = all ] || [ "${PERSONA_CI_SERVER_VETTED:-0}" = 1 ]; then vetted=(--vetted); fi
# One bound for every shard's warm, listing and test phases together, inside the hosted job's 60 minutes (#28119). Each Go
# test process keeps its own -timeout=10m.
shard_budget=3300
for shard in node managers managers-large other; do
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
