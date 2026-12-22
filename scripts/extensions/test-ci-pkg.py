#!/usr/bin/env python3
"""Tests for the single-extension CI router and ci.sh pkg selection.

Run: python3 -I scripts/test-ci-pkg.py

The ci.sh integration tests build a synthetic repository and put fake go/node/gofmt
tools first on PATH.  No real Go compiler, extension build or network access is used.
"""
import importlib.util
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[2] / "scripts"))
import host_bash  # noqa: E402

spec = importlib.util.spec_from_file_location("ci_pkg", ROOT / "scripts" / "ci-pkg.py")
ci_pkg = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ci_pkg)

PYTHON_STEPS = (
    "test-ci-policy.py",
    "check-docs.py",
    "test-docs.py",
    "check-layout.py",
    "test-layout.py",
    "test-ci-pkg.py",
    "test-source-rebuild.py",
    "source-rebuild.py",
    "test-manifest.py",
    "hub_tools.py",
    "test-hub-tools.py",
    "test-config-form.py",
    "test-icons.py",
    "test-package.py",
    "test-index.py",
    "catalog_l10n.py",
    "test-catalog-l10n.py",
    "test-sign-index.py",
    "test-downloads.py",
    "test-oci.py",
    "test-publish-oci.py",
    "test-publication-regressions.py",
    "test-rename.py",
)


def run(command, cwd, env=None, check=True):
    result = subprocess.run(
        [str(x) for x in command],
        cwd=str(cwd),
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if check and result.returncode != 0:
        raise AssertionError(
            f"command failed ({result.returncode}): {command!r}\n"
            f"stdout:\n{result.stdout}\nstderr:\n{result.stderr}"
        )
    return result


class GitFixture:
    def __init__(self, directory):
        self.root = pathlib.Path(directory)
        self.home = self.root / "home"
        self.home.mkdir()
        self.env = {
            **os.environ,
            "HOME": str(self.home),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_AUTHOR_NAME": "CI Test",
            "GIT_AUTHOR_EMAIL": "ci-test@example.invalid",
            "GIT_COMMITTER_NAME": "CI Test",
            "GIT_COMMITTER_EMAIL": "ci-test@example.invalid",
        }
        run(["git", "init", "-q", "-b", "main", self.root], self.root, self.env)

    def write(self, relative, text=""):
        path = self.root / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        return path

    def commit(self, message="change"):
        run(["git", "add", "-A"], self.root, self.env)
        run(["git", "commit", "-q", "-m", message], self.root, self.env)
        return run(["git", "rev-parse", "HEAD"], self.root, self.env).stdout.strip()

    def origin_main(self, sha):
        run(["git", "update-ref", "refs/remotes/origin/main", sha], self.root, self.env)

    def head(self):
        return run(["git", "rev-parse", "HEAD"], self.root, self.env).stdout.strip()


class WiringTests(unittest.TestCase):
    def test_full_gate_runs_this_suite_and_exposes_the_runner_contract(self):
        pipeline = (ROOT / "scripts" / "ci.sh").read_text(encoding="utf-8")
        self.assertIn("python3 -I scripts/test-ci-pkg.py", pipeline)
        self.assertIn("PERSONA_CI_PKG_SUPPORT=1", pipeline)
        self.assertTrue((ROOT / "scripts" / "ci-pkg.sh").is_file())
        self.assertTrue((ROOT / "scripts" / "ci-pkg.py").is_file())


class IdValidationTests(unittest.TestCase):
    def test_accepts_runner_ids(self):
        for value in ("a", "enkeep-info", "a.b_c-1", "0" * 64):
            with self.subTest(value=value):
                self.assertTrue(ci_pkg.valid_ext_id(value))

    def test_rejects_unsafe_or_oversized_ids(self):
        values = (
            "",
            "../escape",
            "a/b",
            "a\\b",
            "A",
            "-a",
            "a..b",
            "a b",
            "a;rm",
            "a*",
            "0" * 65,
        )
        for value in values:
            with self.subTest(value=value):
                self.assertFalse(ci_pkg.valid_ext_id(value))

    def test_real_entry_rejects_invalid_and_missing_ids_before_git(self):
        for ext_id in ("../escape", "A", "missing-extension-for-ci-pkg-test"):
            with self.subTest(ext_id=ext_id):
                result = subprocess.run(
                    [sys.executable, "-I", str(ROOT / "scripts" / "ci-pkg.py"), ext_id],
                    cwd=str(ROOT),
                    capture_output=True,
                    text=True,
                )
                self.assertEqual(result.returncode, 64, result.stdout + result.stderr)
                self.assertIn("ci-pkg:", result.stderr)


class DecisionTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-pkg-decision-")
        self.addCleanup(self.temp.cleanup)
        self.repo = GitFixture(self.temp.name)
        self.repo.write("scripts/ci.sh", "# baseline\n")
        self.repo.write("extensions/demo/app.go", "package demo\n")
        self.base = self.repo.commit("base")
        self.repo.origin_main(self.base)

    def make_repo(self, prefix):
        directory = tempfile.TemporaryDirectory(prefix=prefix)
        self.addCleanup(directory.cleanup)
        return GitFixture(directory.name)

    def decide(self, base="", environ=None):
        return ci_pkg.decide(self.repo.root, "demo", base, environ or {})

    def commit_change(self, path, text="changed\n"):
        self.repo.write(path, text)
        return self.repo.commit("head")

    def test_extension_only_commit_selects_pkg(self):
        self.commit_change("extensions/demo/app.go")
        self.repo.write("extensions/demo/new_test.go", "package demo\n")
        self.repo.commit("test")
        decision = self.decide()
        self.assertEqual(decision.mode, "pkg", decision.reason)
        self.assertEqual(decision.base, self.base)
        self.assertEqual(set(decision.paths), {"extensions/demo/app.go", "extensions/demo/new_test.go"})

    def test_extension_and_own_guide_commit_selects_pkg(self):
        self.commit_change("extensions/demo/app.go")
        self.commit_change("docs/extensions/demo.md", "# Demo guide\n")
        decision = self.decide()
        self.assertEqual(decision.mode, "pkg", decision.reason)
        self.assertEqual(set(decision.paths), {"extensions/demo/app.go", "docs/extensions/demo.md"})
        self.assertIn("docs/extensions/demo.md", decision.reason)

    def test_own_guide_only_commit_selects_pkg(self):
        self.commit_change("docs/extensions/demo.md", "# Demo guide\n")
        decision = self.decide()
        self.assertEqual(decision.mode, "pkg", decision.reason)
        self.assertEqual(decision.paths, ["docs/extensions/demo.md"])
        self.assertIn("docs/extensions/demo.md", decision.reason)

    def test_other_documentation_paths_fall_back_to_all(self):
        cases = (
            "docs/extensions/other.md",
            "docs/extensions/README.md",
            "docs/extensions/demo/nested.md",
            "docs/extensions/demo.md/nested.md",
            "docs/extensions/demo.markdown",
            "docs/extensions/demo.md.bak",
            "docs/extensions/DEMO.md",
            "docs/demo.md",
            "docs/releases.md",
            "docs/README.md",
        )
        for path in cases:
            with self.subTest(path=path):
                repo = self.make_repo("ci-pkg-docs-shared-")
                repo.write("extensions/demo/app.go", "package demo\n")
                base = repo.commit("base")
                repo.origin_main(base)
                repo.write(path, "changed\n")
                repo.commit("docs")
                decision = ci_pkg.decide(repo.root, "demo", "", {})
                self.assertEqual(decision.mode, "all", path)
                self.assertIn(path, decision.reason)

    def test_own_guide_does_not_excuse_another_documentation_change(self):
        self.commit_change("docs/extensions/demo.md", "# Demo guide\n")
        self.commit_change("docs/extensions/other.md", "# Other guide\n")
        decision = self.decide()
        self.assertEqual(decision.mode, "all")
        self.assertIn("docs/extensions/other.md", decision.reason)
        self.assertIn("shared repository path: docs/extensions/other.md", decision.reason)
        self.assertNotIn("shared repository path: docs/extensions/demo.md", decision.reason)

    def test_shared_paths_always_fall_back_to_all(self):
        cases = (
            "scripts/ci.sh",
            "sdk/go/example.go",
            "pluginkit/rpc.go",
            "tools/check.go",
            "schema/extension.json",
            ".github/workflows/ci.yml",
            "persona-extensions.json",
            "docs/releases.md",
            "extensions/other/app.go",
            "unknown-root-file.txt",
        )
        for path in cases:
            with self.subTest(path=path):
                repo = self.make_repo("ci-pkg-shared-")
                repo.write("extensions/demo/app.go", "package demo\n")
                base = repo.commit("base")
                repo.origin_main(base)
                repo.write(path, "changed\n")
                repo.commit("shared")
                decision = ci_pkg.decide(repo.root, "demo", "", {})
                self.assertEqual(decision.mode, "all", path)
                self.assertIn(path, decision.reason)

    def test_uncommitted_shared_change_falls_back(self):
        self.commit_change("extensions/demo/app.go")
        self.repo.write("scripts/manifest.py", "uncommitted\n")
        decision = self.decide()
        self.assertEqual(decision.mode, "all")
        self.assertIn("scripts/manifest.py", decision.reason)

    def test_untracked_shared_and_private_files_are_classified(self):
        self.commit_change("extensions/demo/app.go")
        self.repo.write("untracked-root.txt", "x\n")
        decision = self.decide()
        self.assertEqual(decision.mode, "all")
        self.assertIn("untracked-root.txt", decision.reason)

        (self.repo.root / "untracked-root.txt").unlink()
        self.repo.write("extensions/demo/untracked_test.go", "package demo\n")
        decision = self.decide()
        self.assertEqual(decision.mode, "pkg", decision.reason)
        self.assertIn("extensions/demo/untracked_test.go", decision.paths)

    def test_invalid_explicit_base_does_not_fall_through_to_origin_main(self):
        self.commit_change("scripts/shared.py")
        decision = self.decide(base="not-a-real-commit")
        self.assertEqual(decision.mode, "all")
        self.assertIn("provided base cannot be resolved", decision.reason)

    def test_environment_base_is_used(self):
        self.commit_change("extensions/demo/app.go")
        head = self.repo.head()
        decision = self.decide(environ={"CI_PKG_BASE": head})
        self.assertEqual(decision.mode, "pkg", decision.reason)
        self.assertEqual(decision.base, head)

    def test_explicit_base_equal_to_head_is_a_valid_empty_range(self):
        self.commit_change("scripts/shared.py")
        head = self.repo.head()
        decision = self.decide(base=head)
        self.assertEqual(decision.mode, "pkg", decision.reason)
        self.assertEqual(decision.paths, [])

    def test_missing_base_ref_fails_closed(self):
        # A fresh repository with no origin/main and no explicit base cannot prove the range.
        repo = self.make_repo("ci-pkg-nobase-")
        repo.write("extensions/demo/app.go", "package demo\n")
        repo.commit("base")
        decision = ci_pkg.decide(repo.root, "demo", "", {})
        self.assertEqual(decision.mode, "all")
        self.assertIn("origin/main is unavailable", decision.reason)

    def test_path_classification_rejects_traversal_and_unknown_shapes(self):
        self.assertEqual(ci_pkg._path_kind("extensions/demo/app.go", "demo"), "private")
        self.assertEqual(ci_pkg._path_kind("extensions/other/app.go", "demo"), "another extension")
        self.assertEqual(ci_pkg._path_kind("scripts/ci.sh", "demo"), "shared repository path")
        for path in ("../escape", "/absolute", "extensions/demo/../other", "extensions//demo"):
            self.assertNotEqual(ci_pkg._path_kind(path, "demo"), "private", path)

    def test_path_classification_allows_only_the_exact_own_guide(self):
        self.assertEqual(ci_pkg._path_kind("docs/extensions/demo.md", "demo"), "private")
        self.assertEqual(ci_pkg._path_kind("docs/extensions/a.b.md", "a.b"), "private")

        shared_docs = (
            ("docs/extensions/other.md", "demo"),
            ("docs/extensions/demo.md", "other"),
            ("docs/extensions/README.md", "demo"),
            ("docs/extensions/demo/nested.md", "demo"),
            ("docs/extensions/demo.md/nested.md", "demo"),
            ("docs/extensions/demo.markdown", "demo"),
            ("docs/extensions/demo.md.bak", "demo"),
            ("docs/extensions/DEMO.md", "demo"),
            ("docs/demo.md", "demo"),
            ("docs/releases.md", "demo"),
            ("docs/README.md", "demo"),
            ("docs/extensions/demo.md/extra", "demo"),
        )
        for path, ext_id in shared_docs:
            with self.subTest(path=path, ext_id=ext_id):
                self.assertEqual(ci_pkg._path_kind(path, ext_id), "shared repository path")

        invalid = (
            "",
            "/absolute",
            ".",
            "..",
            "docs//extensions/demo.md",
            "docs/./extensions/demo.md",
            "docs/../extensions/demo.md",
            "docs/extensions/demo.md/",
        )
        for path in invalid:
            with self.subTest(path=path):
                self.assertEqual(ci_pkg._path_kind(path, "demo"), "invalid path")


class RouterProcessTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-pkg-router-")
        self.addCleanup(self.temp.cleanup)
        self.repo = GitFixture(self.temp.name)
        (self.repo.root / "scripts").mkdir(exist_ok=True)
        shutil.copy2(ROOT / "scripts" / "ci-pkg.py", self.repo.root / "scripts" / "ci-pkg.py")
        shutil.copy2(ROOT / "scripts" / "ci-pkg.sh", self.repo.root / "scripts" / "ci-pkg.sh")
        self.args_dir = tempfile.TemporaryDirectory(prefix="ci-pkg-args-")
        self.addCleanup(self.args_dir.cleanup)
        self.args_file = pathlib.Path(self.args_dir.name) / "ci-args.txt"
        self.fake_ci = self.repo.root / "scripts" / "ci.sh"
        self.fake_ci.write_text(
            "#!/bin/bash\n"
            " : > \"$CI_ARGS_FILE\"\n"
            "for arg in \"$@\"; do printf '%s\\n' \"$arg\" >> \"$CI_ARGS_FILE\"; done\n"
            "echo \"fake ci args: $*\"\n"
            "exit \"${CI_FAKE_EXIT:-0}\"\n",
            encoding="utf-8",
        )
        self.fake_ci.chmod(0o755)
        self.repo.write("extensions/demo/app.go", "package demo\n")
        self.base = self.repo.commit("base")
        self.env = {**os.environ, "CI_ARGS_FILE": str(self.args_file)}

    def invoke(self, *args):
        return run(
            [host_bash.bash(), "scripts/ci-pkg.sh", *args],
            self.repo.root,
            self.env,
            check=False,
        )

    def test_shell_wrapper_execs_ci_sh_pkg_with_one_id(self):
        result = self.invoke("demo", "--base", self.base)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("== pkg scope", result.stdout)
        self.assertEqual(self.args_file.read_text().splitlines(), ["pkg", "demo"])

    def test_own_guide_only_change_execs_ci_sh_pkg(self):
        self.repo.write("docs/extensions/demo.md", "# Demo guide\n")
        self.repo.commit("guide")
        result = self.invoke("demo", "--base", self.base)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("all changed paths are inside extensions/demo or docs/extensions/demo.md", result.stdout)
        self.assertNotIn("full-gate fallback required", result.stdout)
        self.assertEqual(self.args_file.read_text().splitlines(), ["pkg", "demo"])

    def test_other_extension_guide_execs_full_ci(self):
        self.repo.write("docs/extensions/other.md", "# Other guide\n")
        self.repo.commit("other guide")
        result = self.invoke("demo", "--base", self.base)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("full-gate fallback required", result.stdout)
        self.assertIn("docs/extensions/other.md", result.stdout)
        self.assertEqual(self.args_file.read_text(), "")

    def test_shared_change_execs_ci_sh_without_arguments(self):
        self.repo.write("scripts/shared-policy.py", "changed\n")
        self.repo.commit("shared")
        result = self.invoke("demo", "--base", self.base)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("full-gate fallback required", result.stdout)
        self.assertEqual(self.args_file.read_text(), "")

    def test_ci_exit_status_is_preserved(self):
        self.env["CI_FAKE_EXIT"] = "9"
        result = self.invoke("demo", "--base", self.base)
        self.assertEqual(result.returncode, 9)


class CiScriptSelectionTests(unittest.TestCase):
    """Drive the real ci.sh control flow with every external tool stubbed."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-pkg-script-")
        self.addCleanup(self.temp.cleanup)
        self.root = pathlib.Path(self.temp.name)
        self.scripts = self.root / "scripts"
        self.bin = self.root / "fake-bin"
        self.scripts.mkdir()
        self.bin.mkdir()
        self.log = self.root / "commands.log"
        shutil.copy2(ROOT / "scripts" / "ci.sh", self.scripts / "ci.sh")
        shutil.copy2(ROOT / "scripts" / "ci-pkg.py", self.scripts / "ci-pkg.py")
        shutil.copy2(ROOT / "scripts" / "ci-pkg.sh", self.scripts / "ci-pkg.sh")

        for name in PYTHON_STEPS:
            body = (
                "import os, sys\n"
                "with open(os.environ['CI_LOG'], 'a', encoding='utf-8') as log:\n"
                "    log.write('python:' + os.path.basename(sys.argv[0]) + '\\n')\n"
            )
            if name == "check-layout.py":
                body = (
                    "import os, sys\n"
                    "with open(os.environ['CI_LOG'], 'a', encoding='utf-8') as log:\n"
                    "    log.write('python:check-layout.py:' + ' '.join(sys.argv[1:]) + '\\n')\n"
                    "if len(sys.argv) > 1 and sys.argv[1] == 'modules':\n"
                    "    print('pluginkit\\ntools\\nextensions/alpha\\nextensions/beta\\n"
                    "extensions/enkeep-memory')\n"
                )
            (self.scripts / name).write_text(body, encoding="utf-8")

        self._shell_stub(
            "manifest.py",
            "printf 'manifest:%s\\n' \"$*\" >> \"$CI_LOG\"\n"
            "if [ \"$1\" = ids ]; then printf '%s\\n' alpha beta pyext enkeep-memory; fi\n"
            "if [ \"$1\" = version ]; then echo 1.2.3; fi\n",
        )
        self._shell_stub("index.py", "printf 'index:%s\\n' \"$*\" >> \"$CI_LOG\"\n")
        self._shell_stub("sign-index.py", "printf 'signature:%s\\n' \"$*\" >> \"$CI_LOG\"\n")
        self._shell_stub("package.sh", "printf 'package:%s\\n' \"$1\" >> \"$CI_LOG\"\n")

        self._fake(
            "go",
            "{ printf 'go'; printf ' <%s>' \"$@\"; printf '\\n'; } >> \"$CI_LOG\"\n",
        )
        self._fake("gofmt", "printf 'gofmt:%s\\n' \"$*\" >> \"$CI_LOG\"\n")
        self._fake(
            "node",
            "if [ \"$1\" = -p ]; then echo 24.14.0; else echo 24.14.0; fi\n",
        )

        for ext_id in ("alpha", "beta", "enkeep-memory"):
            ext = self.root / "extensions" / ext_id
            ext.mkdir(parents=True)
            (ext / "go.mod").write_text("module example.invalid/" + ext_id + "\n")
        pyext = self.root / "extensions" / "pyext"
        (pyext / "tests").mkdir(parents=True)
        (pyext / "requirements.txt").write_text("# stdlib only\n")
        (pyext / "tests" / "test_probe.py").write_text(
            "import os\n"
            "import unittest\n\n"
            "class SelectedExtensionTest(unittest.TestCase):\n"
            "    def test_runs(self):\n"
            "        with open(os.environ['CI_LOG'], 'a', encoding='utf-8') as log:\n"
            "            log.write('python-extension:pyext\\n')\n",
            encoding="utf-8",
        )

        self.env = {
            **os.environ,
            "PATH": str(self.bin) + ":/usr/bin:/bin",
            "CI_LOG": str(self.log),
        }

    def _shell_stub(self, name, body):
        path = self.scripts / name
        path.write_text("#!/bin/bash\nset -e\n" + body, encoding="utf-8")
        path.chmod(0o755)

    def _fake(self, name, body):
        path = self.bin / name
        path.write_text("#!/bin/bash\nset -e\n" + body, encoding="utf-8")
        path.chmod(0o755)

    def run_ci(self, *args):
        return run([host_bash.bash(), "scripts/ci.sh", *args], self.root, self.env, check=False)

    def lines(self):
        return self.log.read_text(encoding="utf-8").splitlines() if self.log.exists() else []

    def assert_global_checks(self, lines):
        joined = "\n".join(lines)
        for name in PYTHON_STEPS:
            self.assertIn("python:" + name, joined, name)
        self.assertIn("manifest:check", lines)
        self.assertIn("index:check", lines)
        self.assertIn("signature:verify", lines)
        self.assertTrue(any(line.startswith("gofmt:") for line in lines))
        self.assertTrue(any(line.startswith("go <run>") for line in lines))

    def go_lines(self, lines):
        return [line for line in lines if line.startswith("go <")]

    def test_pkg_go_extension_runs_only_its_module_and_package(self):
        result = self.run_ci("pkg", "alpha")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("ci pkg alpha: ok", result.stdout)
        lines = self.lines()
        self.assert_global_checks(lines)

        go = "\n".join(self.go_lines(lines))
        self.assertIn("<-C> <tools> <test> <-race>", go)
        self.assertIn("<-C> <extensions/alpha> <mod> <tidy> <-diff>", go)
        self.assertIn("<-C> <extensions/alpha> <vet> <./...>", go)
        self.assertIn("<-C> <extensions/alpha> <test> <-race> <-timeout=20m> <./...>", go)
        for excluded in ("extensions/beta", "enkeep-memory", "pluginkit", "sdk/go"):
            self.assertNotIn(excluded, go)

        self.assertEqual([x for x in lines if x.startswith("package:")], ["package:alpha"])
        self.assertNotIn("python-extension:pyext", lines)
        self.assertFalse(any("TestFoldNearDuplicates" in x for x in lines))

    def test_guide_only_router_change_still_runs_repository_wide_checks_in_pkg_mode(self):
        git_home = self.root / "git-home"
        git_home.mkdir()
        git_env = {
            **self.env,
            "HOME": str(git_home),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_AUTHOR_NAME": "CI Test",
            "GIT_AUTHOR_EMAIL": "ci-test@example.invalid",
            "GIT_COMMITTER_NAME": "CI Test",
            "GIT_COMMITTER_EMAIL": "ci-test@example.invalid",
        }
        run(["git", "init", "-q", "-b", "main", self.root], self.root, git_env)
        run(["git", "add", "-A"], self.root, git_env)
        run(["git", "commit", "-q", "-m", "base"], self.root, git_env)
        base = run(["git", "rev-parse", "HEAD"], self.root, git_env).stdout.strip()

        guide = self.root / "docs" / "extensions" / "alpha.md"
        guide.parent.mkdir(parents=True)
        guide.write_text("# Alpha guide\n", encoding="utf-8")
        run(["git", "add", "-A"], self.root, git_env)
        run(["git", "commit", "-q", "-m", "guide"], self.root, git_env)

        result = run(
            [host_bash.bash(), "scripts/ci-pkg.sh", "alpha", "--base", base],
            self.root,
            git_env,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("selected extension: alpha", result.stdout)
        self.assertIn("all changed paths are inside extensions/alpha or docs/extensions/alpha.md", result.stdout)
        self.assertIn("== docs", result.stdout)
        self.assertIn("== layout", result.stdout)
        self.assertIn("== manifests", result.stdout)
        self.assertIn("ci pkg alpha: ok", result.stdout)

        lines = self.lines()
        self.assert_global_checks(lines)
        joined = "\n".join(lines)
        for name in (
            "check-docs.py",
            "test-docs.py",
            "check-layout.py",
            "test-layout.py",
            "test-ci-pkg.py",
        ):
            self.assertIn("python:" + name, joined)
        self.assertIn("manifest:check", lines)
        self.assertEqual([x for x in lines if x.startswith("package:")], ["package:alpha"])

    def test_pkg_python_extension_runs_unittest_and_package_only(self):
        result = self.run_ci("pkg", "pyext")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        lines = self.lines()
        self.assert_global_checks(lines)
        self.assertIn("python-extension:pyext", lines)
        self.assertEqual([x for x in lines if x.startswith("package:")], ["package:pyext"])
        go = "\n".join(self.go_lines(lines))
        self.assertIn("<-C> <tools> <test> <-race>", go)
        self.assertNotIn("extensions/pyext", go)
        self.assertNotIn("extensions/alpha", go)

    def test_pkg_enkeep_memory_keeps_limit_tests(self):
        result = self.run_ci("pkg", "enkeep-memory")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        lines = self.lines()
        joined = "\n".join(lines)
        self.assertIn("TestFoldNearDuplicatesAndSupersedeLargePoolParityAndSpeed", joined)
        self.assertIn("TestEncodeStateStreamingNoValueSliceBoxing", joined)
        self.assertIn("<-race>", joined)
        self.assertEqual(
            [x for x in lines if x.startswith("package:")],
            ["package:enkeep-memory"],
        )

    def test_invalid_or_missing_id_is_rejected_before_checks(self):
        for ext_id in ("../escape", "A", "missing-extension"):
            with self.subTest(ext_id=ext_id):
                if self.log.exists():
                    self.log.unlink()
                result = self.run_ci("pkg", ext_id)
                self.assertEqual(result.returncode, 64, result.stdout + result.stderr)
                self.assertEqual(self.lines(), [])

    def test_all_mode_still_runs_every_module_package_and_limit(self):
        result = self.run_ci()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("ci: ok", result.stdout)
        lines = self.lines()
        self.assert_global_checks(lines)
        go = "\n".join(self.go_lines(lines))
        for module in ("sdk/go", "pluginkit", "tools", "extensions/alpha", "extensions/beta"):
            self.assertIn(f"<-C> <{module}>", go)
        self.assertIn("<-race>", go)
        self.assertIn("TestFoldNearDuplicatesAndSupersedeLargePoolParityAndSpeed", go)
        self.assertEqual(
            sorted(x for x in lines if x.startswith("package:")),
            ["package:alpha", "package:beta", "package:enkeep-memory", "package:pyext"],
        )
        self.assertIn("python-extension:pyext", lines)


if __name__ == "__main__":
    unittest.main(verbosity=2)
