#!/bin/bash
# Merge a PR only after the privacy scan passes on what it changes (docs/operations/development-workflow.md "Development workflow"):
#   scripts/hooks/merge-pr.sh <PR number>
# Reads the PR once, scans its commits on top of its base and the squash commit's message (`<title> (#N)` and the body)
# with this machine's private values (docs/operations/testing.md "Privacy scan"), then squash-merges exactly the head
# and the message it scanned and deletes the branch. CI cannot do this: it does not have the values.
# It also refuses a merge that would leave the fixed-sleep or web font ratchet failing on main for a file the PR changes
# (scripts/ci/changed_ratchets.py, #7977): CI runs those on main only on a schedule. A PR that changes Persona Core gets
# strict Core review instead of a required label (scripts/hooks/core-change-check.py, advisory since #17195), and one that
# adds a weak type to the contract packages or the hub's handlers is refused, counted on the merge result
# (scripts/ci/merge_wire_types.py). It refuses a description that links no issue and a title or description that is not
# English (scripts/hooks/pr_text_check.py, #22564), and a merge that raises any ratchet baseline (changed_ratchets.py)
# or adds assistant root package files or Service fields without allowance rows (scripts/ci/merge_assistant_root.py).
# A PR that changes a doc also gets the docs checks on its merge (scripts/ci/merge_docs_checks.py, #23256).
# The Go files it changes must be gofmt-formatted (scripts/ci/merge_gofmt.py).
# Before merging, it also creates a detached temporary worktree at the latest fetched base, merges the PR head into it,
# and builds and tests what the PR touches (scripts/ci/merge_verify.py; emergency opt-out: PERSONA_MERGE_SKIP_VERIFY=1).
set -euo pipefail
# The Python it starts (the gate scripts, the heredocs below, a fake gh in tests) prints, reads and writes UTF-8, as on
# macOS and Linux, not Windows' ANSI code page, so a refused title is not garbled (#32853). `python3 -I` ignores this:
# merge_docs_checks.py passes -X utf8 to the checks it runs that way.
export PYTHONUTF8=1
expect_head="${PR_WATCH_EXPECT_HEAD:-}"
expect_base="${PR_WATCH_EXPECT_BASE:-}"
if [ "${1:-}" = "--expect-head" ]; then
  expect_head="${2:?--expect-head requires a full SHA}"
  expect_base="${4:?--expect-head requires --expect-base and a full SHA}"
  [ "${3:-}" = "--expect-base" ] || { echo "merge-pr: --expect-head requires --expect-base" >&2; exit 2; }
  shift 4
fi
if [ -n "$expect_head" ] && { [ "${#expect_head}" -ne 40 ] || [[ "$expect_head" = *[!0-9a-f]* ]]; }; then
  echo "merge-pr: invalid expected head" >&2
  exit 2
fi
if [ -n "$expect_base" ] && { [ "${#expect_base}" -ne 40 ] || [[ "$expect_base" = *[!0-9a-f]* ]]; }; then
  echo "merge-pr: invalid expected base" >&2
  exit 2
fi
if [ -z "${PR_WATCH_MERGE_LOCKED:-}" ]; then
  export PR_WATCH_MERGE_LOCKED=1
  export PR_WATCH_EXPECT_HEAD="$expect_head"
  export PR_WATCH_EXPECT_BASE="$expect_base"
  root="$(git rev-parse --show-toplevel)"
  # Not --path-format=absolute: git before 2.31 echoes that option back as a line of output.
  git_common="$(cd "$root" && cd "$(git rev-parse --git-common-dir)" && pwd -P)"
  python3 - "$git_common/persona-pr-merge.lock" "$root/scripts/hooks/merge-pr.sh" "$@" <<'PY'
import os, signal, subprocess, sys, time
fd = os.open(sys.argv[1], os.O_RDWR | os.O_CREAT, 0o600)
bash = "bash"
if os.name == "nt":  # Windows Python has no fcntl: lock the file's first byte, trying again each second while held.
    import msvcrt, shutil
    while True:
        try:
            msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
            break
        except PermissionError:
            time.sleep(1)
    # Through PATH (Git Bash puts its own bash first): a bare name would find WSL's bash.exe in System32 first.
    bash = shutil.which("bash") or bash
else:
    import fcntl
    fcntl.flock(fd, fcntl.LOCK_EX)
with open(sys.argv[2], "rb") as source:
    proc = subprocess.Popen([bash, "-s", "--"] + sys.argv[3:], stdin=source, env=os.environ)
if os.name != "nt":
    def _forward(signum, _frame):
        try:
            proc.send_signal(signum)
        except OSError:
            pass
    signal.signal(signal.SIGTERM, _forward)
    signal.signal(signal.SIGINT, _forward)
raise SystemExit(proc.wait())
PY
  exit "$?"
fi
pr="${1:?usage: scripts/hooks/merge-pr.sh <PR number>}"
case "$pr" in *[!0-9]*) echo "merge-pr: not a PR number: $pr" >&2; exit 2 ;; esac
root="$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/merge-pr.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
# The snapshot and all later writes run while holding persona-pr-merge.lock.
# One snapshot, so every field comes from the same moment. The squash message is passed to the merge instead of being
# left to GitHub, which would take the title and body as they are when it merges, edits after the scan included.
gh pr view "$pr" --json headRefOid,headRefName,isCrossRepository,baseRefName,title,body,labels,author > "$tmp/pr.json"
# Every read of the snapshot goes through this one step, with the directory as an argument: Git Bash converts an MSYS
# path in a program's arguments, never inside a `python3 -c` string, and the file is read as UTF-8 whatever the locale.
# A failed read stops the merge here; an empty title would have skipped the release gate below (#20658).
python3 - "$tmp" "$pr" <<'PY'
import json, re, sys
tmp, pr = sys.argv[1:]
v = json.load(open(tmp + "/pr.json", encoding="utf-8"))
head, branch, base, title, body = (v.get(k) for k in ("headRefOid", "headRefName", "baseRefName", "title", "body"))
if not (all(isinstance(r, str) and re.fullmatch(r"\S+", r) for r in (head, branch, base))
        and isinstance(title, str) and isinstance(body, str) and isinstance(v.get("isCrossRepository"), bool)):
    sys.exit("merge-pr: unexpected PR fields from gh pr view")
subject = "%s (#%s)" % (title, pr)
same_repo = "" if v["isCrossRepository"] else "yes"
author = v.get("author") or {}
bot = "yes" if author.get("is_bot") or str(author.get("login") or "").endswith("[bot]") else ""
files = {"fields": "".join(line + "\n" for line in (head, branch, same_repo, base, bot)), "subject": subject, "body": body,
         "message": subject + "\n\n" + body, "title": title}  # what the squash commit records; the release check
for name, text in files.items():
    with open(tmp + "/" + name, "w", encoding="utf-8", newline="") as out:
        out.write(text)
PY
{ IFS= read -r head; IFS= read -r branch; IFS= read -r same_repo; IFS= read -r base; IFS= read -r bot; } < "$tmp/fields"
subject="$(<"$tmp/subject")"
title="$(<"$tmp/title")"
[ -z "$expect_head" ] || [ "$head" = "$expect_head" ] || { echo "merge-pr: the PR head differs from the reviewed head" >&2; exit 1; }
# A release PR is not mergeable on privacy checks alone: all its platform jobs must have verified the proposed
# merge result. Ordinary PRs retain the existing exact-head/privacy path.
if [[ "$title" == release:* ]]; then
  python3 "$root/scripts/operations/release_merge_gate.py" "$pr" "$head" "$title"
fi
# The fetched sha, not origin/<base>: that ref only moves when the clone's fetch refspec maps it. Each fetch lands in
# its own per-PR ref, never FETCH_HEAD, which belongs to the whole checkout: another fetch in it (the watcher preparing
# a worktree in the same clone, #16759) would replace the value between these two lines.
base_ref="refs/merge-pr/$pr/base"
head_ref="refs/merge-pr/$pr/head"
git -C "$root" fetch -q origin "+refs/heads/$base:$base_ref"
base_sha="$(git -C "$root" rev-parse "$base_ref")"
[ -z "$expect_base" ] || [ "$base_sha" = "$expect_base" ] || { echo "merge-pr: the PR base differs from the reviewed base" >&2; exit 1; }
git -C "$root" fetch -q origin "+pull/$pr/head:$head_ref"
[ "$(git -C "$root" rev-parse "$head_ref")" = "$head" ] || { echo "merge-pr: the PR moved while fetching; run it again" >&2; exit 1; }
python3 "$root/scripts/privacy_check.py" --range "$base_sha..$head" --message "$tmp/message" \
  || { echo "merge-pr: #$pr not merged: fix the hits above in the PR first" >&2; exit 1; }
# The description links an issue and title and description are English (docs/operations/development-workflow.md, step 6).
repo="$(gh repo view --json nameWithOwner -q .nameWithOwner)"
text_flags=()
[ -z "$bot" ] || text_flags+=(--bot)
[[ "$title" != release:* ]] || text_flags+=(--release)
python3 "$root/scripts/hooks/pr_text_check.py" --repo "$repo" --title-file "$tmp/title" --body-file "$tmp/body" ${text_flags[@]+"${text_flags[@]}"} \
  || { echo "merge-pr: #$pr not merged: edit the PR title or description as above first" >&2; exit 1; }
# Only the files the PR changes, as the merge leaves them: a file main already fails is left to its own fix.
python3 "$root/scripts/ci/changed_ratchets.py" --root "$root" --base "$base_sha" --head "$head" \
  || { echo "merge-pr: #$pr not merged: fix the ratchet failures above in the PR first" >&2; exit 1; }
# A PR that changes a doc gets the docs checks on its merge (#23256): quoted paths and sections, Go paths, CLAUDE.md size.
python3 "$root/scripts/ci/merge_docs_checks.py" --root "$root" --base "$base_sha" --head "$head" \
  || { echo "merge-pr: #$pr not merged: fix the docs check failures above in the PR first" >&2; exit 1; }
# The Go files the PR changes are gofmt-formatted (scripts/ci/merge_gofmt.py): only CI's server lane checked formatting,
# after the merge, and main collected unformatted files (#23824). Seconds; gofmt comes with Go, as the checks below need.
python3 "$root/scripts/ci/merge_gofmt.py" --root "$root" --base "$base_sha" --head "$head" \
  || { echo "merge-pr: #$pr not merged: run gofmt -w on the files above in the PR first" >&2; exit 1; }
# A change to the voice module's code raises the official voice package version it records (#28665): hubs run their
# built-in voice in place of an older package, so the version must say which port carries the change. Exit 1: the
# record (or a conflict) as its lines say; anything else: the check itself failed, and its line says how.
voice_record=0
python3 "$root/scripts/ci/voice_package_record.py" --root "$root" --base "$base_sha" --head "$head" || voice_record=$?
if [ "$voice_record" -eq 1 ]; then
  echo "merge-pr: #$pr not merged: fix server/internal/modules/voice/official_package.json (or the conflict) as above first" >&2; exit 1
elif [ "$voice_record" -ne 0 ]; then
  echo "merge-pr: #$pr not merged: the voice package record check could not run (above); fix that and run merge-pr.sh again" >&2; exit 1
fi
# A PR that changes Persona Core gets strict Core review instead of a required label (#17195). The core-change check
# is advisory: it reports which core files changed and whether a label / reason section is present, but does not block
# the merge. The label and description come from the snapshot above; the changed files from the diff of the verified
# head itself (no renames: a moved file lists both names), never from the PR files API, which follows the PR if it moves.
# Module-only, docs-only and tests-only PRs pass untouched.
git -C "$root" diff --no-renames --name-only -z "$base_sha...$head" > "$tmp/changed-files" \
  || { echo "merge-pr: could not list the files #$pr changes" >&2; exit 1; }
if python3 -c 'import sys; sys.exit(0 if any(p.startswith(b"integrations/antigravity/") for p in open(sys.argv[1], "rb").read().split(b"\0")) else 1)' "$tmp/changed-files"; then
  python3 -B "$root/scripts/hooks/check_antigravity_manifest.py" --root "$root" --commit "$head" \
    || { echo "merge-pr: #$pr not merged: rebuild integrations/antigravity TypeScript outputs first" >&2; exit 1; }
fi
# A web PR's final build line is part of its evidence (docs/web/web.md "Running it"). Re-surface it when the room it
# reports is below FIRST_SCREEN_LOW_ROOM at this head. This is deliberately advisory: no second build, no new failure,
# and non-web PRs return before reading either the source or the body. The last such line is the final build's.
python3 - "$root" "$head" "$tmp/changed-files" "$tmp/body" <<'PY' || echo "merge-pr: first-screen advisory unavailable; merge continues" >&2
import re, subprocess, sys
root, head, files_path, body_path = sys.argv[1:]
files = open(files_path, "rb").read().split(b"\0")
if not any(path.startswith(b"web/") for path in files):
    raise SystemExit(0)
body = open(body_path, encoding="utf-8").read()
lines = list(re.finditer(r"startup-preload: first screen[^\n]*?;\s*(-?[\d,]+) B left under FIRST_SCREEN_BUDGET \([A-Za-z0-9-]+\)[^\n]*", body))
if not lines:
    raise SystemExit(0)
source = subprocess.run(["git", "-C", root, "show", f"{head}:web/src/startup-preload.ts"], capture_output=True,
                        encoding="utf-8").stdout
threshold = re.search(r"export const FIRST_SCREEN_LOW_ROOM = ([\d_]+);", source)
if not threshold:
    raise SystemExit(0)
reported = lines[-1]
room = int(reported.group(1).replace(",", ""))
if room < int(threshold.group(1).replace("_", "")):
    print("merge-pr: web first-screen advisory: " + reported.group(0).strip().strip("`"))
PY
python3 "$root/scripts/hooks/core-change-check.py" --snapshot "$tmp/pr.json" --files-from "$tmp/changed-files" "$pr"
# The merge as it will land, counted: a weak type the PR adds to the contract packages or the hub's handlers is refused
# here, not found on main later (scripts/ci/merge_wire_types.py, #15397). Needs Go; without it nothing is merged.
python3 "$root/scripts/ci/merge_wire_types.py" --root "$root" --base "$base_sha" --head "$head" \
  || { echo "merge-pr: #$pr not merged: type the weak fields above in the PR first" >&2; exit 1; }
# The assistant root package only shrinks (#22545): the merge may not add root files or Service fields without
# allowance rows (scripts/ci/merge_assistant_root.py counts the merge with the base's copy of the ratchet). Needs Go.
python3 "$root/scripts/ci/merge_assistant_root.py" --root "$root" --base "$base_sha" --head "$head" \
  || { echo "merge-pr: #$pr not merged: fix the assistant root package failures above in the PR first" >&2; exit 1; }
# Build and test what the PR touches on a detached temporary worktree merged onto the latest fetched base
# (scripts/ci/merge_verify.py). Enabled by default; set PERSONA_MERGE_SKIP_VERIFY=1 only for an emergency bypass.
# That bypass covers ONLY this build/test stage. The privacy, issue/text, changed-ratchets (including the full
# Core UI Governance host/page/slot checks), docs, gofmt, wire-type and core gates above always run and refuse the
# merge on failure; nothing in them reads PERSONA_MERGE_SKIP_VERIFY. The local trusted gate is authoritative even
# when the remote Core UI Governance check is pending, red or absent.
if [ "${PERSONA_MERGE_SKIP_VERIFY:-0}" = "1" ]; then
  echo "merge-pr: WARNING: skipping pre-merge build/test verification for #$pr (PERSONA_MERGE_SKIP_VERIFY=1)" >&2
else
  verify_rc=0
  python3 "$root/scripts/ci/merge_verify.py" --root "$root" --base "$base_sha" --head "$head" &
  verify_pid=$!
  trap 'kill -TERM "$verify_pid" 2>/dev/null || true; wait "$verify_pid" 2>/dev/null || true; rm -rf "$tmp"; exit 143' TERM
  trap 'kill -INT "$verify_pid" 2>/dev/null || true; wait "$verify_pid" 2>/dev/null || true; rm -rf "$tmp"; exit 130' INT
  wait "$verify_pid" || verify_rc=$?
  trap - TERM INT
  if [ "$verify_rc" -eq 1 ]; then
    echo "merge-pr: #$pr not merged: pre-merge build/test verification failed on the latest $base (above). Fix in the PR first, or set PERSONA_MERGE_SKIP_VERIFY=1 for an emergency bypass." >&2
    exit 3
  elif [ "$verify_rc" -ne 0 ]; then
    echo "merge-pr: #$pr not merged: pre-merge build/test verification could not complete (exit $verify_rc, above). Fix the environment/timeout or set PERSONA_MERGE_SKIP_VERIFY=1 for an emergency bypass." >&2
    exit "$verify_rc"
  fi
  # Re-check the remote base tip after verification completes: if an out-of-lock merge moved the base branch while
  # verification ran, exit 2 so callers retry against the new base rather than merging unverified.
  live_base_line="$(git -C "$root" ls-remote origin "refs/heads/$base" 2>/dev/null || true)"
  live_base_sha="${live_base_line%%[[:space:]]*}"
  if [ -z "$live_base_sha" ]; then
    echo "merge-pr: #$pr not merged: could not re-read origin/$base after pre-merge verification; retry." >&2
    exit 2
  fi
  if [ "$live_base_sha" != "$base_sha" ]; then
    echo "merge-pr: #$pr not merged: $base moved during pre-merge verification (${base_sha:0:10} -> ${live_base_sha:0:10}); retry against the new base." >&2
    exit 2
  fi
fi
# From outside the repository, by name: gh then only merges on GitHub. (--delete-branch inside a worktree also checks
# out the base branch locally and fails when another worktree holds it; and it fails when GitHub already deleted the
# branch on merge.) The branch is deleted here instead, if it is still there.
(cd / && gh pr merge "$pr" --repo "$repo" --squash --match-head-commit "$head" \
  --subject "$subject" --body-file "$tmp/body")
if [ -n "$same_repo" ] && gh api "repos/$repo/git/ref/heads/$branch" >/dev/null 2>&1; then
  gh api -X DELETE "repos/$repo/git/refs/heads/$branch" >/dev/null 2>&1 || echo "merge-pr: merged; could not delete the branch $branch" >&2
fi
echo "merge-pr: #$pr merged"
