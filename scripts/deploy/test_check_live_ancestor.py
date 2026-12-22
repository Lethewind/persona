import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/deploy/check_live_ancestor.py"
sys.path.insert(0, str(SCRIPT.parent))
import check_live_ancestor as cla  # noqa: E402


class CheckLiveAncestorTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="persona-live-ancestor-")
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        self.remote = self.base / "origin.git"
        self.repo = self.base / "repo"
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_TERMINAL_PROMPT="0")
        self._git(self.base, "init", "-q", "--bare", "--initial-branch=main", str(self.remote))
        self._git(self.base, "init", "-q", "--initial-branch=main", str(self.repo))
        self._git(self.repo, "remote", "add", "origin", str(self.remote))
        self.c_base = self._commit(self.repo, "base.txt", "base\n", "base commit")
        self.c_main = self._commit(self.repo, "main.txt", "main\n", "main advance")
        self._git(self.repo, "push", "-q", "origin", "main")

    def _git(self, cwd, *args):
        res = subprocess.run(
            ["git", "-c", "user.name=Test", "-c", "user.email=test@example.com", *args],
            cwd=cwd,
            env=self.env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=True,
        )
        return res.stdout.strip()

    def _commit(self, cwd, name, body, msg):
        (cwd / name).write_text(body, encoding="utf-8")
        self._git(cwd, "add", name)
        self._git(cwd, "commit", "-q", "-m", msg)
        return self._git(cwd, "rev-parse", "HEAD")

    def _run_cli(self, *args, stdin_text=None, env_extra=None):
        env = dict(self.env)
        env.pop("PERSONA_ALLOW_DROP_LIVE_COMMITS", None)
        if env_extra:
            env.update(env_extra)
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            env=env,
            input=stdin_text,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            timeout=30,
        )

    def test_absent_binary_is_allowed_with_note(self):
        res = self._run_cli("--target", "box-a", "--repo-dir", str(self.repo), "--absent")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("no existing personad binary", res.stderr)

    def test_ancestor_commit_is_allowed(self):
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_unreadable_revision_on_present_binary_fails_closed(self):
        res = self._run_cli("--target", "box-a", "--repo-dir", str(self.repo), "--live-rev", "")
        self.assertEqual(res.returncode, 2)
        self.assertIn("unknown:box-a", res.stderr)
        allowed = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", "",
            "--allow-drop", "unknown:box-a",
        )
        self.assertEqual(allowed.returncode, 0, allowed.stderr)

    def test_diverged_branch_rejected_and_lists_commits_with_truncation(self):
        self._git(self.repo, "checkout", "-q", "-b", "feat-b", self.c_base)
        last = ""
        for i in range(23):
            last = self._commit(self.repo, f"f{i}.txt", f"{i}\n", f"feat-b change {i}")
        self._git(self.repo, "checkout", "-q", "main")

        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", last,
            "--live-modified", "false",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("feat-b change 22", res.stderr)
        self.assertIn("showing first 20 commits", res.stderr)
        self.assertIn(f"PERSONA_ALLOW_DROP_LIVE_COMMITS={last[:12]}", res.stderr)

        # Prefix shorter than 7 hex chars or mismatched SHA is still rejected.
        for bad in (last[:6], "deadbeef1234"):
            denied = self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", last,
                "--live-modified", "false",
                "--allow-drop", bad,
                "--no-fetch",
            )
            self.assertEqual(denied.returncode, 2, f"unexpectedly accepted {bad}")

        # Exact >=7-char SHA prefix override via env allows overwriting.
        ok = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", last,
            "--live-modified", "false",
            "--no-fetch",
            env_extra={"PERSONA_ALLOW_DROP_LIVE_COMMITS": last[:7]},
        )
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIn("allowing overwrite", ok.stderr)

    def test_missing_unpushed_commit_rejected_unless_acknowledged(self):
        missing_sha = "1234567890abcdef1234567890abcdef12345678"
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", missing_sha,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("not present in this clone or on origin", res.stderr)
        ok = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", missing_sha,
            "--live-modified", "false",
            "--allow-drop", missing_sha[:9],
            "--no-fetch",
        )
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_dirty_live_binary_requires_target_token_and_diverged_sha(self):
        self._git(self.repo, "checkout", "-q", "-b", "feat-dirty", self.c_base)
        branch_sha = self._commit(self.repo, "d.txt", "x\n", "branch dirty base")
        self._git(self.repo, "checkout", "-q", "main")

        # Clean ancestor commit built dirty requires dirty:box-a.
        res_anc = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-modified", "true",
        )
        self.assertEqual(res_anc.returncode, 2)
        self.assertIn("PERSONA_ALLOW_DROP_LIVE_COMMITS=dirty:box-a", res_anc.stderr)
        self.assertEqual(
            self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", self.c_base,
                "--live-modified", "true",
                "--allow-drop", "dirty:box-b",
            ).returncode,
            2,
        )
        self.assertEqual(
            self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", self.c_base,
                "--live-modified", "true",
                "--allow-drop", "dirty:box-a",
            ).returncode,
            0,
        )

        # Dirty diverged binary requires both dirty:box-a and the SHA prefix.
        res_both = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", branch_sha,
            "--live-modified", "true",
            "--allow-drop", "dirty:box-a",
            "--no-fetch",
        )
        self.assertEqual(res_both.returncode, 2)
        self.assertEqual(
            self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(self.repo),
                "--live-rev", branch_sha,
                "--live-modified", "true",
                "--allow-drop", f"dirty:box-a,{branch_sha[:10]}",
                "--no-fetch",
            ).returncode,
            0,
        )

    def test_fetches_missing_remote_commit_before_checking(self):
        peer = self.base / "peer"
        self._git(self.base, "clone", "-q", str(self.remote), str(peer))
        self._git(peer, "checkout", "-q", "-b", "side", self.c_base)
        remote_side = self._commit(peer, "side.txt", "s\n", "remote side commit")
        self._git(peer, "push", "-q", "origin", "side")
        self._git(self.remote, "config", "uploadpack.allowAnySHA1InWant", "true")

        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", remote_side,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("remote side commit", res.stderr)

    def test_parse_probe_precedence_and_banner_noise(self):
        self._git(self.repo, "tag", "v1.2.3", self.c_base)
        probe_go = (
            "Welcome to box-a MOTD\n"
            "STATUS=absent\n"
            "PERSONA_LIVE_STATUS=present\n"
            f"PERSONA_LIVE_GO_BUILD=vcs.revision={self.c_main}\n"
            "PERSONA_LIVE_GO_BUILD=vcs.modified=false\n"
            f"PERSONA_LIVE_BIN_VERSION=v1.2.3-0-g{self.c_base[:10]}-202612090100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed = cla.parse_probe(probe_go, str(self.repo))
        self.assertEqual(parsed["live_rev"], self.c_main)
        self.assertEqual(parsed["source"], "go-version-m")
        self.assertEqual(parsed["live_modified"], "false")

        # Mismatched manifest version is ignored; matching release tag resolves commit.
        probe_tag = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v1.2.3-202612090100\n"
            "PERSONA_LIVE_MANIFEST_VERSION=v9.9.9-202612090200\n"
            f"PERSONA_LIVE_MANIFEST_COMMIT={self.c_main}\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed_tag = cla.parse_probe(probe_tag, str(self.repo))
        self.assertEqual(parsed_tag["live_rev"], self.c_base)
        self.assertEqual(parsed_tag["source"], "binary-version-tag")

        # Matching hub API version takes precedence over manifest/describe when go is absent.
        probe_api = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v1.2.3-dirty-202612090100\n"
            "PERSONA_LIVE_HUB_API_VERSION=v1.2.3-dirty-202612090100\n"
            f"PERSONA_LIVE_HUB_API_COMMIT={self.c_main}\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed_api = cla.parse_probe(probe_api, str(self.repo))
        self.assertEqual(parsed_api["live_rev"], self.c_main)
        self.assertEqual(parsed_api["source"], "hub-api")
        self.assertEqual(parsed_api["live_modified"], "true")

        # Incomplete probe without PERSONA_LIVE_PROBE_OK=1 fails closed.
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--probe-stdin",
            stdin_text="PERSONA_LIVE_STATUS=absent\n",
        )
        self.assertEqual(res.returncode, 2)

    def test_bare_official_release_version_resolves_to_tag(self):
        # The GitHub release binary reports the bare "${tag#v}" core with no leading v and no build
        # suffix (the 0.14.0 incident); the tag is v + that core.
        self._git(self.repo, "tag", "v0.14.0", self.c_base)
        for version in ("0.14.0", "v0.14.0", "0.14.0-202612100100", "v0.14.0-202612100100"):
            parsed = cla.parse_probe(
                "PERSONA_LIVE_STATUS=present\n"
                f"PERSONA_LIVE_BIN_VERSION={version}\n"
                "PERSONA_LIVE_PROBE_OK=1\n",
                str(self.repo),
            )
            self.assertEqual(parsed["live_rev"], self.c_base, version)
            self.assertEqual(parsed["source"], "binary-version-tag", version)
            self.assertEqual(parsed["live_version"], version)

    def test_case_dev_build_is_ancestor(self):
        # Case 1: a development build reports git describe's "-g<hash>-<BUILD>" form; the hash is
        # read directly and must be an ancestor of HEAD.
        dev_version = f"v0.14.0-0-g{self.c_base[:10]}-202612100100"
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", dev_version,
            "--live-modified", "false",
        )
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_case_release_ancestor_is_allowed(self):
        # Case 2: an official release (bare version) whose tag commit is contained in HEAD.
        self._git(self.repo, "tag", "v0.14.0", self.c_base)
        probe = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=0.14.0\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        res = self._run_cli("--target", "box-a", "--repo-dir", str(self.repo), "--probe-stdin", stdin_text=probe)
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_case_release_not_ancestor_is_refused(self):
        # Case 3: the release tag points at a commit HEAD does not contain; refuse and name it.
        self._git(self.repo, "checkout", "-q", "-b", "feat-release", self.c_base)
        diverged = self._commit(self.repo, "hotfix.txt", "h\n", "release line diverges")
        self._git(self.repo, "tag", "v9.9.9")
        self._git(self.repo, "checkout", "-q", "main")

        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "9.9.9",
            "--live-modified", "false",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("not an ancestor of HEAD", res.stderr)
        self.assertIn("release line diverges", res.stderr)
        self.assertIn(diverged[:12], res.stderr)

    def test_case_unreadable_commit_fails_closed(self):
        # Case 4: a present binary whose version names no resolvable release and whose revision is
        # absent cannot be verified; refuse with the unknown token unless explicitly acknowledged.
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "dev",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("could not be read", res.stderr)
        self.assertIn("unknown:box-a", res.stderr)
        allowed = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "dev",
            "--no-fetch",
            "--allow-drop", "unknown:box-a",
        )
        self.assertEqual(allowed.returncode, 0, allowed.stderr)

        # A bare release whose tag is absent locally and cannot be fetched is likewise unreadable.
        missing_tag = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "0.99.0",
            "--no-fetch",
        )
        self.assertEqual(missing_tag.returncode, 2)
        self.assertIn("unknown:box-a", missing_tag.stderr)

    def test_bare_release_tag_is_fetched_when_missing_locally(self):
        # The deploy checkout may lack the release tag even though origin has it; the checker fetches
        # that one tag (and honors --no-fetch by failing closed).
        peer = self.base / "peer"
        self._git(self.base, "clone", "-q", str(self.remote), str(peer))
        self._git(peer, "checkout", "-q", "-b", "rel", self.c_base)
        self._commit(peer, "rel.txt", "r\n", "release commit on side")
        self._git(peer, "tag", "v0.15.0")
        self._git(peer, "push", "-q", "origin", "rel")
        self._git(peer, "push", "-q", "origin", "v0.15.0")
        self._git(self.repo, "checkout", "-q", "main")
        absent = subprocess.run(
            ["git", "rev-parse", "--verify", "--quiet", "refs/tags/v0.15.0"],
            cwd=self.repo, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        self.assertNotEqual(absent.returncode, 0, "test setup expected the tag to be absent locally")

        # --no-fetch leaves the missing tag unknown rather than guessing.
        nofetch = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "0.15.0",
            "--no-fetch",
        )
        self.assertEqual(nofetch.returncode, 2)
        self.assertIn("unknown:box-a", nofetch.stderr)

        # The default run fetches that one tag, then verifies ancestry and refuses the diverged tag.
        fetched = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "0.15.0",
        )
        self.assertEqual(fetched.returncode, 2, fetched.stderr)
        self.assertIn("not an ancestor of HEAD", fetched.stderr)
        self.assertIn("release commit on side", fetched.stderr)
        # Fetching a tag must not turn this full checkout into a shallow one.
        self.assertFalse(cla.is_shallow_repository(str(self.repo)))

    def _linear_remote(self, name):
        """A bare remote with c0..c4 linear history, v0.1.0 at c1 (an old ancestor) and a
        divergent v0.1.0-<build> tag. Returns (bare_path, c0, c1, divergent)."""
        bare = self.base / f"{name}.git"
        seed = self.base / f"{name}-seed"
        self._git(self.base, "init", "-q", "--bare", "--initial-branch=main", str(bare))
        self._git(self.base, "init", "-q", "--initial-branch=main", str(seed))
        self._git(seed, "remote", "add", "origin", str(bare))
        commits = []
        for i in range(5):
            commits.append(self._commit(seed, f"l{i}.txt", f"{i}\n", f"linear c{i}"))
        c0, c1 = commits[0], commits[1]
        self._git(seed, "tag", "v0.1.0", c1)
        self._git(seed, "checkout", "-q", "-b", "side", c1)
        divergent = self._commit(seed, "div.txt", "d\n", "divergent release line")
        self._git(seed, "tag", "v0.1.0-202612100100", divergent)
        self._git(seed, "checkout", "-q", "main")
        self._git(seed, "push", "-q", "origin", "main")
        self._git(seed, "push", "-q", "origin", "v0.1.0")
        self._git(seed, "push", "-q", "origin", "v0.1.0-202612100100")
        return bare, c0, c1, divergent

    def _clone_shallow(self, bare, dest, depth):
        # A plain local path ignores --depth; file:// honors it and produces a real shallow clone.
        res = subprocess.run(
            ["git", "clone", "-q", f"--depth={depth}", bare.as_uri(), str(dest)],
            env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        self.assertEqual(res.returncode, 0, res.stderr)
        return dest

    def test_full_clone_tag_fetch_keeps_history_and_ancestry(self):
        # BLOCKER 1 regression: the tag fetch must not write a shallow boundary into a full clone.
        bare, c0, c1, _ = self._linear_remote("fullhist")
        clone = self.base / "fullhist-clone"
        self._git(self.base, "clone", "-q", bare.as_uri(), str(clone))
        self._git(clone, "tag", "-d", "v0.1.0")
        self.assertFalse(cla.is_shallow_repository(str(clone)))
        before = self._git(clone, "rev-list", "--count", "HEAD")

        cla.fetch_tag(str(clone), "v0.1.0")

        self.assertFalse(cla.is_shallow_repository(str(clone)))
        self.assertEqual(self._git(clone, "rev-list", "--count", "HEAD"), before)
        self.assertEqual(
            subprocess.run(
                ["git", "merge-base", "--is-ancestor", c0, "HEAD"], cwd=clone, env=self.env
            ).returncode,
            0,
        )
        self.assertEqual(cla.resolve_tag_commit(str(clone), "v0.1.0"), c1)

    def test_shallow_depth1_and_depth2_ancestor_is_accepted_after_deepen(self):
        # SHOULD-FIX 2: an old ancestor tag outside a shallow window must be connected, not reported
        # as a dropped commit. Both depth=1 and depth=2 clones are accepted once history is deepened.
        bare, _c0, c1, _div = self._linear_remote("shallowhist")
        for depth in (1, 2):
            clone = self._clone_shallow(bare, self.base / f"shallow-{depth}", depth)
            self.assertTrue(cla.is_shallow_repository(str(clone)))
            res = self._run_cli(
                "--target", "box-a",
                "--repo-dir", str(clone),
                "--live-version", "0.1.0",
            )
            self.assertEqual(res.returncode, 0, f"depth={depth}: {res.stderr}")
            self.assertNotIn("would be dropped", res.stderr)
            self.assertFalse(cla.is_shallow_repository(str(clone)), f"depth={depth} not unshallowed")
            self.assertEqual(cla.resolve_tag_commit(str(clone), "v0.1.0"), c1)

    def test_shallow_tag_present_second_run_still_deepens(self):
        # The second run resolves the tag locally inside parse_probe, so evaluate skips the version
        # fetch; it must still deepen before judging ancestry.
        bare, _c0, c1, _div = self._linear_remote("secondrun")
        clone = self._clone_shallow(bare, self.base / "second-run-clone", 1)
        subprocess.run(
            ["git", "fetch", "-q", "--no-tags", "--depth=1", "origin",
             "refs/tags/v0.1.0:refs/tags/v0.1.0"],
            cwd=clone, env=self.env, check=True,
        )
        self.assertTrue(cla.is_shallow_repository(str(clone)))
        probe = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=0.1.0\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        res = self._run_cli("--target", "box-a", "--repo-dir", str(clone), "--probe-stdin", stdin_text=probe)
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertFalse(cla.is_shallow_repository(str(clone)))

    def test_shallow_without_fetch_reports_cannot_determine_not_dropped(self):
        # With --no-fetch a still-shallow clone cannot prove ancestry: fail closed with
        # "cannot be determined", never assert the true ancestor would be dropped.
        bare, _c0, c1, _div = self._linear_remote("shallowunknown")
        clone = self._clone_shallow(bare, self.base / "shallow-unknown-clone", 1)
        subprocess.run(
            ["git", "fetch", "-q", "--no-tags", "--depth=1", "origin",
             "refs/tags/v0.1.0:refs/tags/v0.1.0"],
            cwd=clone, env=self.env, check=True,
        )
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-rev", c1,
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("cannot be determined", res.stderr)
        self.assertNotIn("would be dropped", res.stderr)
        self.assertIn("unknown:box-a", res.stderr)
        # The advertised unknown token is a real acknowledgment even with a readable SHA.
        acknowledged = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-rev", c1,
            "--no-fetch",
            "--allow-drop", "unknown:box-a",
        )
        self.assertEqual(acknowledged.returncode, 0, acknowledged.stderr)

    def test_shallow_unresolved_short_describe_and_full_ancestor_unshallow_and_pass(self):
        # An older ancestor commit outside the shallow window (short describe hash or a 40-char SHA
        # whose direct fetch is unavailable) must unshallow and resolve instead of being rejected as
        # an unpushed commit.
        bare, _c0, c1, _div = self._linear_remote("shallowunresolved")
        for label, extra in (
            ("short-describe", ("--live-version", f"v0.1.0-0-g{c1[:10]}-202612100100")),
            ("full-sha", ("--live-rev", c1)),
        ):
            with self.subTest(label=label):
                clone = self._clone_shallow(bare, self.base / f"shallow-unres-{label}", 1)
                self.assertTrue(cla.is_shallow_repository(str(clone)))
                self.assertIsNone(cla.resolve_commit(str(clone), c1[:10]))
                res = self._run_cli("--target", "box-a", "--repo-dir", str(clone), *extra)
                self.assertEqual(res.returncode, 0, res.stderr)
                self.assertFalse(cla.is_shallow_repository(str(clone)))

    def test_shallow_unresolved_without_fetch_reports_cannot_determine(self):
        bare, _c0, c1, _div = self._linear_remote("shallowunresnofetch")
        clone = self._clone_shallow(bare, self.base / "shallow-unres-nofetch", 1)
        self.assertIsNone(cla.resolve_commit(str(clone), c1))
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-rev", c1,
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("cannot be determined", res.stderr)
        self.assertNotIn("unpushed branch commit", res.stderr)
        self.assertIn("unknown:box-a", res.stderr)
        acknowledged = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-rev", c1,
            "--no-fetch",
            "--allow-drop", "unknown:box-a",
        )
        self.assertEqual(acknowledged.returncode, 0, acknowledged.stderr)

    def test_bare_build_suffix_two_tags_different_commits_fails_closed(self):
        # SHOULD-FIX 3 reviewer repro: bare 0.1.0-<12digits> is both a build-suffixed v0.1.0 and a
        # literal prerelease tag; when both exist and differ, refuse rather than accept the base.
        bare, _c0, c1, divergent = self._linear_remote("ambiguoustags")
        clone = self.base / "ambiguous-clone"
        self._git(self.base, "clone", "-q", bare.as_uri(), str(clone))

        # Both tags local: two distinct present commits -> ambiguity, even with --no-fetch.
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-version", "0.1.0-202612100100",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("multiple release tags", res.stderr)
        self.assertIn("unknown:box-a", res.stderr)

        # Probe path (deploy.sh) with only the base tag local and the exact tag on origin: the
        # strict evaluate pass must fetch/check the exact candidate instead of trusting parse_probe's
        # local base hint and exiting 0.
        self._git(clone, "tag", "-d", "v0.1.0-202612100100")
        probe = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=0.1.0-202612100100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        probe_res = self._run_cli(
            "--target", "box-a", "--repo-dir", str(clone), "--probe-stdin", stdin_text=probe
        )
        self.assertEqual(probe_res.returncode, 2, probe_res.stderr)
        self.assertIn("multiple release tags", probe_res.stderr)
        self.assertIn(divergent[:12], probe_res.stderr)

        # --no-fetch with only the base local cannot rule the exact tag out -> unknown, not accept.
        # The probe run above re-fetched the exact tag, so remove it locally again.
        self._git(clone, "tag", "-d", "v0.1.0-202612100100")
        nofetch = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-version", "0.1.0-202612100100",
            "--no-fetch",
        )
        self.assertEqual(nofetch.returncode, 2)
        self.assertIn("unknown:box-a", nofetch.stderr)

        # Offline (fetch enabled but origin unreachable) is likewise unconfirmable -> unknown.
        self._git(clone, "remote", "set-url", "origin", str(self.base / "does-not-exist.git"))
        offline = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-version", "0.1.0-202612100100",
        )
        self.assertEqual(offline.returncode, 2)
        self.assertIn("unknown:box-a", offline.stderr)

    def test_bare_build_suffix_confirmed_absence_accepts_base(self):
        # When the exact candidate is positively absent on a reachable origin, the stripped base
        # tag (an ancestor) is accepted.
        exact = "v0.1.0-202612100100"
        bare, _c0, _c1, _div = self._linear_remote("ambiguityabsent")
        self._git(bare, "tag", "-d", exact)
        clone = self.base / "amb-absent-clone"
        self._git(self.base, "clone", "-q", bare.as_uri(), str(clone))
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-version", "0.1.0-202612100100",
        )
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_bare_build_suffix_exact_only_is_definite_non_ancestor(self):
        # With the base tag gone from origin, the exact literal tag is the divergent commit and is
        # refused as a definite non-ancestor (not "cannot determine").
        bare, _c0, _c1, divergent = self._linear_remote("ambiguityexact")
        self._git(bare, "tag", "-d", "v0.1.0")
        clone = self.base / "amb-exact-clone"
        self._git(self.base, "clone", "-q", bare.as_uri(), str(clone))
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-version", "0.1.0-202612100100",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("not an ancestor of HEAD", res.stderr)
        self.assertIn(divergent[:12], res.stderr)
        self.assertNotIn("cannot be determined", res.stderr)

    def test_non_release_bare_strings_produce_no_tag_candidates(self):
        # SHOULD-FIX 2: dev/garbage/short versions must not become arbitrary v<token> tags.
        self.assertEqual(cla.version_tag_candidates("dev"), [])
        self.assertEqual(cla.version_tag_candidates("garbage"), [])
        self.assertEqual(cla.version_tag_candidates("0.14"), [])
        # A leading-v custom tag still follows the legacy rule only when v is followed by a digit.
        self.assertEqual(cla.version_tag_candidates("v1-202612100100"), ["v1"])
        self.assertEqual(cla.version_tag_candidates("vdev-202612100100"), [])
        # A local vdev tag must not make --live-version dev resolve.
        self._git(self.repo, "tag", "vdev", self.c_base)
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", "dev",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("unknown:box-a", res.stderr)

    def test_bare_always_describe_hash_resolves(self):
        # SHOULD-FIX 3: deploy.sh's git describe --always fallback prints "<hash>-<build>" with no
        # -g prefix; it must resolve as a commit rather than be rejected as unknown.
        ver = f"{self.c_base[:10]}-202612100100"
        out = cla.resolve_version(ver, str(self.repo), allow_fetch=False)
        self.assertEqual(out["status"], "hash")
        self.assertEqual(out["sha"], self.c_base[:10])
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-version", ver,
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_shallow_recent_live_commit_does_not_unshallow(self):
        # NIT 4: a positive containment answer must avoid the bounded unshallow fetch.
        bare, _c0, _c1, _div = self._linear_remote("recenthead")
        clone = self._clone_shallow(bare, self.base / "recent-head-clone", 1)
        head = self._git(clone, "rev-parse", "HEAD")
        self.assertTrue(cla.is_shallow_repository(str(clone)))
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(clone),
            "--live-rev", head,
        )
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertTrue(cla.is_shallow_repository(str(clone)), "positive path must not unshallow")

    def test_bare_dirty_version_requires_token_even_with_rev(self):
        # NIT 4: --live-rev plus a bare --live-version 0.1.0-dirty must require dirty:<target>.
        self._git(self.repo, "tag", "v0.1.0", self.c_base)
        res = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-version", "0.1.0-dirty",
            "--live-modified", "false",
            "--no-fetch",
        )
        self.assertEqual(res.returncode, 2)
        self.assertIn("dirty:box-a", res.stderr)

    def test_parse_release_version_rejects_describe_and_accepts_forms(self):
        # NIT 5: the parser honors its None-for-describe contract.
        self.assertIsNone(cla.parse_release_version("v0.14.0-3-gabcdef1234-202612100100"))
        self.assertIsNone(cla.parse_release_version("dev"))
        self.assertEqual(cla.parse_release_version("0.14.0"), ("v0.14.0", False))
        self.assertEqual(cla.parse_release_version("v0.14.0-beta.2"), ("v0.14.0-beta.2", False))
        self.assertEqual(cla.parse_release_version("0.1.0-dirty"), ("v0.1.0", True))
        self.assertEqual(
            cla.parse_release_version("v0.1.0-dirty-202612100100"), ("v0.1.0", True)
        )

    def test_legacy_non_semver_v_tags_still_resolve(self):
        # NIT 6: the old v...<build> rule keeps resolving custom describe tags.
        for tag in ("v1", "v1.2", "v0.14.0_rc1", "v0.14.0/hotfix"):
            self._git(self.repo, "tag", tag, self.c_base)
            sha, dirty, source, ambiguity = cla.resolve_from_version(
                f"{tag}-202612100100", str(self.repo), allow_fetch=False
            )
            self.assertEqual(sha, self.c_base, tag)
            self.assertEqual(source, "binary-version-tag", tag)
            self.assertEqual(ambiguity, "", tag)

    def test_prerelease_tag_version_and_dirty_live_version_with_rev(self):
        self._git(self.repo, "tag", "v0.7.0-beta.2", self.c_base)

        probe_beta = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v0.7.0-beta.2-202612090100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed = cla.parse_probe(probe_beta, str(self.repo))
        self.assertEqual(parsed["live_rev"], self.c_base)
        self.assertEqual(parsed["source"], "binary-version-tag")
        self.assertEqual(parsed["live_modified"], "unknown")

        res_clean = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--probe-stdin",
            stdin_text=probe_beta,
        )
        self.assertEqual(res_clean.returncode, 0, res_clean.stderr)

        probe_dirty_beta = (
            "PERSONA_LIVE_STATUS=present\n"
            "PERSONA_LIVE_BIN_VERSION=v0.7.0-beta.2-dirty-202612090100\n"
            "PERSONA_LIVE_PROBE_OK=1\n"
        )
        parsed_dirty = cla.parse_probe(probe_dirty_beta, str(self.repo))
        self.assertEqual(parsed_dirty["live_rev"], self.c_base)
        self.assertEqual(parsed_dirty["source"], "binary-version-tag")
        self.assertEqual(parsed_dirty["live_modified"], "true")

        # Passing --live-rev with a dirty --live-version must still require dirty:<target>.
        res_dirty_with_rev = self._run_cli(
            "--target", "box-a",
            "--repo-dir", str(self.repo),
            "--live-rev", self.c_base,
            "--live-version", "v0.7.0-beta.2-dirty-202612090100",
        )
        self.assertEqual(res_dirty_with_rev.returncode, 2)
        self.assertIn("dirty:box-a", res_dirty_with_rev.stderr)


if __name__ == "__main__":
    unittest.main()
