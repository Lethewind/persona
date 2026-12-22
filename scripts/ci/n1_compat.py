#!/usr/bin/env python3
"""N-1 compatibility: the previous stable release can open and read the database this checkout's migrations produce.

Blue-green cutover and rolling upgrades run the previous release (N-1) against the schema this checkout migrates to
(docs/operations/n1-compatibility.md). This job:

1. starts a disposable Postgres (or uses PERSONA_N1_DATABASE_URL);
2. replays the wire corpora and checks the v0.16.0 typed frames against that tag when it is N-1;
3. migrates a fresh database with this checkout's migrations (server/internal/db TestN1CompatMigrate);
4. uses the previous stable tag's temporary worktree, copies server/internal/db/n1_compat_test.go in, and
   runs TestN1CompatProbe there: that release must open the database and read its settings.

It does not run the previous release's full db test suite or a manager start against this schema: see the doc.
The previous release is N1_PREVIOUS_TAG, else the newest vX.Y.Z tag that does not point at HEAD.
"""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "test"))
from server_test_env import clean_environment  # noqa: E402

DOCKER = os.environ.get("DOCKER", "docker")
PROBE = "server/internal/db/n1_compat_test.go"
STABLE_TAG = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
GO_TIMEOUT = 900


class Failed(Exception):
    pass


def choose_previous(tags_newest_first, head_commit):
    """First stable tag, newest first, whose commit is not HEAD. tags: [(tag, commit)]."""
    for tag, commit in tags_newest_first:
        if STABLE_TAG.match(tag) and commit != head_commit:
            return tag
    return None


def git(*args, check=True):
    return subprocess.run(["git", "-C", str(ROOT), *args], capture_output=True, text=True, check=check, timeout=120)


def stable_tags_with_commits():
    tags = git("tag", "--list", "v*", "--sort=-v:refname").stdout.split()
    return [(tag, git("rev-parse", tag + "^{commit}").stdout.strip()) for tag in tags]


def remove_container(name):
    subprocess.run([DOCKER, "rm", "-f", name], capture_output=True, timeout=120)


def start_postgres(name):
    subprocess.run([DOCKER, "run", "--detach", "--name", name, "-e", "POSTGRES_USER=persona",
                    "-e", "POSTGRES_PASSWORD=n1-only", "-e", "POSTGRES_DB=persona", "-p", "127.0.0.1::5432",
                    "postgres:18-alpine", "-c", "fsync=off", "-c", "synchronous_commit=off"],
                   check=True, capture_output=True, text=True, timeout=180)
    try:
        deadline = time.monotonic() + 90
        while subprocess.run([DOCKER, "exec", name, "psql", "-h", "127.0.0.1", "-U", "persona", "-d", "persona",
                              "-c", "select 1"], capture_output=True, timeout=30).returncode != 0:
            if time.monotonic() > deadline:
                raise Failed("Postgres readiness timed out")
            time.sleep(1)
        port = subprocess.run([DOCKER, "port", name, "5432/tcp"], capture_output=True, text=True,
                              check=True, timeout=30).stdout.strip().splitlines()[0].rsplit(":", 1)[1]
        return "postgres://persona:n1-only@127.0.0.1:{0}/persona?sslmode=disable".format(port)
    except BaseException:
        remove_container(name)
        raise


def go_test(server_dir, pattern, env, label, package="db"):
    """Run one test, verbose, and fail unless it passed (a skip would hide a broken probe)."""
    result = subprocess.run(["go", "test", "-count=1", "-v", "-run", pattern, "./internal/" + package],
                            cwd=server_dir, env=env, capture_output=True, text=True, timeout=GO_TIMEOUT)
    sys.stdout.write(result.stdout[-4000:])
    if result.returncode != 0 or "--- PASS: " + pattern.strip("^$") not in result.stdout:
        sys.stderr.write(result.stderr[-4000:])
        raise Failed("{0} did not pass".format(label))


def check_wire(previous, worktree, env):
    probe = Path("server/internal/compatprobe")
    frozen = ROOT / probe / "testdata" / f"wire-corpus-{previous}.json"
    if previous == "v0.16.0":
        recorded = worktree.parent / "wire.json"
        shutil.copyfile(ROOT / probe / "wire_corpus_test.go", worktree / probe / "wire_corpus_test.go")
        go_test(worktree / "server", "^TestRecordWireCorpus$", {**env, "PERSONA_WIRE_CORPUS_OUT": str(recorded)},
                "release wire recorder", "compatprobe")
        expected = json.loads(frozen.read_text())
        if json.loads(recorded.read_text()) != {key: value for key, value in expected.items() if not key.startswith("app.")}:
            raise Failed(f"{previous} wire types or handshake differ from the frozen corpus")
    go_test(ROOT / "server", "^TestWireCorpusReplay$", env, "wire replay", "compatprobe")


def main():
    head = git("rev-parse", "HEAD").stdout.strip()
    previous = os.environ.get("N1_PREVIOUS_TAG") or choose_previous(stable_tags_with_commits(), head)
    if not previous:
        raise Failed("no previous stable release tag: fetch tags (git fetch --tags) or set N1_PREVIOUS_TAG")
    print("n1-compat: previous release {0} at HEAD {1}".format(previous, head[:12]))

    container = None
    temp = None
    worktree = None
    url = os.environ.get("PERSONA_N1_DATABASE_URL")
    try:
        if not url:
            name = "persona-n1-{0}".format(os.getpid())
            url = start_postgres(name)
            container = name
        env = clean_environment(os.environ)
        temp = Path(tempfile.mkdtemp(prefix="persona-n1-"))
        worktree = temp / "previous"
        git("worktree", "add", "--detach", str(worktree), previous)
        check_wire(previous, worktree, env)
        go_test(ROOT / "server", "^TestN1CompatMigrate$", {**env, "PERSONA_N1_MIGRATE_URL": url}, "HEAD migrations")
        shutil.copyfile(ROOT / PROBE, worktree / PROBE)
        go_test(worktree / "server", "^TestN1CompatProbe$", {**env, "PERSONA_N1_DATABASE_URL": url},
                "previous release reading the migrated database")
        print("n1-compat: OK ({0} opens and reads the database migrated by HEAD)".format(previous))
    finally:
        if worktree is not None:
            git("worktree", "remove", "--force", str(worktree), check=False)
        if temp is not None:
            shutil.rmtree(temp, ignore_errors=True)
        if container:
            remove_container(container)


if __name__ == "__main__":
    try:
        main()
    except (Failed, subprocess.SubprocessError, OSError) as error:
        sys.stderr.write("n1-compat: FAIL {0}\n".format(error))
        sys.exit(1)
