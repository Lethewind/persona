"""Tests for parallel Runtimes CI (scripts/ci/runtimes.sh) and Server module builds (scripts/ci/server-module-builds.py)."""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "test"))  # scripts/test/, for fake_exe
import fake_exe  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


def load_module_builds():
    spec = importlib.util.spec_from_file_location(
        "server_module_builds", ROOT / "scripts/ci/server-module-builds.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


smb = load_module_builds()


class RuntimesParallelTests(unittest.TestCase):
    def make_fixture(self, tmp: Path, *, fail_pkgs=()):
        (tmp / "scripts/ci").mkdir(parents=True)
        (tmp / "sdk/ts").mkdir(parents=True)
        (tmp / "bin").mkdir()
        for name in ("runtimes.sh", "common.sh", "run.py", "node-test-shard-hook.mjs"):
            shutil.copyfile(ROOT / "scripts/ci" / name, tmp / "scripts/ci" / name)
        (tmp / "scripts/ci/opencode-contract.mjs").write_text(
            'import fs from "node:fs";\n'
            'fs.appendFileSync(process.env.MOCK_CALLS, `opencode:${process.argv.slice(2).join(" ")}\\n`);\n'
            'console.log("OPENCODE_CONTRACT_OK");\n',
            encoding="utf-8",
        )
        for pkg in ("antigravity", "alpha", "beta", "gamma"):
            d = tmp / "integrations" / pkg
            d.mkdir(parents=True)
            (d / "package.json").write_text(f'{{"name":"{pkg}"}}\n', encoding="utf-8")
        agy_test_dir = tmp / "integrations/antigravity/test"
        agy_test_dir.mkdir(parents=True)
        (agy_test_dir / "big.test.js").write_text("// line\n" * 100, encoding="utf-8")
        (agy_test_dir / "med1.test.js").write_text("// line\n" * 60, encoding="utf-8")
        (agy_test_dir / "med2.test.js").write_text("// line\n" * 45, encoding="utf-8")
        (agy_test_dir / "small.test.js").write_text("// line\n" * 10, encoding="utf-8")

        fail_list = " ".join(fail_pkgs)
        fake_exe.write(
            tmp / "bin/npm",
            f"""#!/usr/bin/env bash
pkg="$(basename "$PWD")"
printf '%s:%s\\n' "$pkg" "$*" >> "$MOCK_CALLS"
if [ "$1" = "test" ]; then
  for bad in {fail_list}; do
    if [ "$pkg" = "$bad" ]; then
      echo "FAILED_$pkg"
      exit 1
    fi
  done
  sleep 0.1
  echo "PASSED_$pkg"
fi
""",
        )
        fake_exe.write(
            tmp / "bin/bun",
            """#!/usr/bin/env bash
printf 'bun:%s\\n' "$*" >> "$MOCK_CALLS"
echo "BUN_OK"
""",
        )
        env = dict(
            os.environ,
            MOCK_CALLS=str(tmp / "calls.log"),
            PATH=str(tmp / "bin") + os.pathsep + os.environ.get("PATH", ""),
            CI_RUNTIMES_JOBS="4",
        )
        return env

    def test_runs_all_suites_in_parallel_and_replays_logs_deterministically(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-ok-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp)
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh")],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            calls = (tmp / "calls.log").read_text().splitlines()
            # Prerequisites completed before antigravity tests.
            self.assertIn("ts:ci --no-audit --no-fund", calls)
            self.assertIn("antigravity:run check:build", calls)
            agy_test_call = "antigravity:test -- --test-concurrency=3"
            self.assertIn(agy_test_call, calls)
            self.assertLess(calls.index("antigravity:run check:build"), calls.index(agy_test_call))
            for pkg in ("antigravity", "alpha", "beta", "gamma"):
                self.assertIn(f"{pkg}:test -- --test-concurrency=3", calls)
            self.assertIn("bun:test", calls)
            # Replay order is sdk/ts -> sorted integrations/* -> opencode-contract.
            out = proc.stdout
            positions = [
                out.index("::group::TypeScript SDK source authoring"),
                out.index("::group::integrations/alpha tests"),
                out.index("::group::integrations/antigravity tests"),
                out.index("::group::integrations/beta tests"),
                out.index("::group::integrations/gamma tests"),
                out.index("::group::Pinned OpenCode MCP isolation"),
            ]
            self.assertEqual(positions, sorted(positions), out)

    def test_aggregates_all_failures_without_hiding_other_packages(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-fail-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp, fail_pkgs=("alpha", "gamma"))
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh")],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("FAILED_alpha", proc.stdout)
            self.assertIn("PASSED_beta", proc.stdout)
            self.assertIn("FAILED_gamma", proc.stdout)
            self.assertIn("OPENCODE_CONTRACT_OK", proc.stdout)
            self.assertIn("integrations/alpha", proc.stderr)
            self.assertIn("integrations/gamma", proc.stderr)
            self.assertIn("2 suite(s) failed", proc.stderr)

    def test_rejects_invalid_jobs_env(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-bad-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp)
            env["CI_RUNTIMES_JOBS"] = "0"
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh")],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=15,
            )
            self.assertEqual(proc.returncode, 2)
            self.assertIn("CI_RUNTIMES_JOBS must be a positive integer", proc.stderr)

    def test_rejects_unknown_shard(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-badshard-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp)
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh"), "bogus-shard"],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=15,
            )
            self.assertEqual(proc.returncode, 2)
            self.assertIn("unknown shard bogus-shard", proc.stderr)

    def test_sharded_modes_cover_every_suite_disjointly(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-shards-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp)
            # Wrap real node so we can log `node --test` invocations inside antigravity shards while
            # still executing scripts/ci/opencode-contract.mjs directly.
            real_node = shutil.which("node")
            self.assertIsNotNone(real_node)
            fake_exe.write(
                tmp / "bin/node",
                f"""#!/usr/bin/env bash
if [ "$1" = "--test" ]; then
  printf 'node-test:%s:%s\\n' "$(basename "$PWD")" "$*" >> "$MOCK_CALLS"
  exit 0
fi
exec {real_node!r} "$@"
""",
            )
            env["CI_RUNTIMES_TEST_CONCURRENCY"] = "3"
            seen_agy_files = []
            for shard in ("antigravity-1", "antigravity-2", "antigravity-3", "opencode-1", "opencode-2", "sdk-and-integrations"):
                (tmp / "calls.log").write_text("", encoding="utf-8")
                proc = subprocess.run(
                    [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh"), shard],
                    cwd=tmp,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                )
                self.assertEqual(proc.returncode, 0, f"shard={shard}\n{proc.stdout}\n{proc.stderr}")
                calls = (tmp / "calls.log").read_text().splitlines()
                if shard in ("antigravity-1", "antigravity-2", "antigravity-3"):
                    self.assertIn("antigravity:run check:build", calls)
                    self.assertNotIn("ts:ci --no-audit --no-fund", calls)
                    test_calls = [c for c in calls if c.startswith("node-test:antigravity:")]
                    self.assertEqual(len(test_calls), 1, calls)
                    parts = test_calls[0].split(":")[-1].split()
                    self.assertEqual(parts[:2], ["--test", "--test-concurrency=3"])
                    seen_agy_files.extend(parts[2:])
                elif shard == "opencode-1":
                    self.assertEqual(calls, ["opencode:--version 1.19.6"])
                elif shard == "opencode-2":
                    self.assertEqual(calls, ["opencode:--version 2.5.1"])
                elif shard == "sdk-and-integrations":
                    self.assertIn("ts:ci --no-audit --no-fund", calls)
                    self.assertIn("bun:test", calls)
                    self.assertNotIn("antigravity:run check:build", calls)
                    for pkg in ("alpha", "beta", "gamma"):
                        self.assertIn(f"{pkg}:test -- --test-concurrency=3", calls)
                    self.assertFalse(any(c.startswith("antigravity:test") for c in calls), calls)
                    self.assertFalse(any(c.startswith("opencode:") for c in calls), calls)
            expected_agy = [
                "test/big.test.js",
                "test/med1.test.js",
                "test/med2.test.js",
                "test/small.test.js",
            ]
            self.assertEqual(sorted(seen_agy_files), expected_agy)
            self.assertEqual(len(seen_agy_files), len(set(seen_agy_files)))

    def test_node_test_shard_hook_partitions_target_file_disjointly(self):
        with tempfile.TemporaryDirectory(prefix="persona-node-hook-") as tmp_str:
            tmp = Path(tmp_str)
            hook = ROOT / "scripts/ci/node-test-shard-hook.mjs"
            target = tmp / "queue-handoff.test.js"
            other = tmp / "other.test.js"
            target.write_text(
                "import { test } from 'node:test'\n"
                "for (const i of [1, 2, 3, 4, 5, 6, 7]) {\n"
                "  test(`qh-${i}`, () => { console.log(`RAN_QH_${i}`) })\n"
                "}\n",
                encoding="utf-8",
            )
            other.write_text(
                "import { test } from 'node:test'\n"
                "test('other-1', () => { console.log('RAN_OTHER_1') })\n",
                encoding="utf-8",
            )
            seen = []
            for idx in (1, 2, 3):
                env = dict(
                    os.environ,
                    PERSONA_NODE_TEST_SPLIT_FILE="queue-handoff.test.js",
                    PERSONA_NODE_TEST_SPLIT_SHARD=f"{idx}/3",
                )
                proc = subprocess.run(
                    ["node", "--import", str(hook), "--test", str(target), str(other)],
                    cwd=tmp,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                )
                self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                # Non-target file runs in full on every invocation (TAP prefixes console.log with `# `).
                self.assertIn("RAN_OTHER_1", proc.stdout)
                shard_ran = [
                    line.lstrip("# ").strip()
                    for line in proc.stdout.splitlines()
                    if line.lstrip("# ").strip().startswith("RAN_QH_")
                ]
                self.assertTrue(shard_ran, proc.stdout)
                seen.extend(shard_ran)
            self.assertEqual(sorted(seen), [f"RAN_QH_{i}" for i in range(1, 8)])
            self.assertEqual(len(seen), len(set(seen)))

    def test_opencode_contract_rejects_unknown_version_and_invalid_shard(self):
        script = ROOT / "scripts/ci/opencode-contract.mjs"
        for bad_args, needle in (
            (["--version", "9.9.9"], "Unknown OpenCode contract version"),
            (["--shard", "3/2"], "Invalid OpenCode contract shard"),
            (["--shard", "bad"], "Invalid OpenCode contract shard"),
            (["--unknown-flag"], "Unknown opencode-contract argument"),
        ):
            with self.subTest(bad_args=bad_args):
                proc = subprocess.run(
                    ["node", str(script), *bad_args],
                    cwd=ROOT,
                    capture_output=True,
                    text=True,
                    timeout=15,
                )
                self.assertNotEqual(proc.returncode, 0)
                self.assertIn(needle, proc.stderr)


class ServerModuleBuildsTests(unittest.TestCase):
    def test_tag_and_module_discovery(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-") as tmp_str:
            server_dir = Path(tmp_str)
            for mod in ("voice", "computer-use", "screen-share"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")
            (server_dir / "internal/modules/ignored").mkdir(parents=True)
            self.assertEqual(smb.discover_modules(server_dir), ["computer-use", "screen-share", "voice"])
            self.assertEqual(smb.tag_for_module("computer-use"), "persona_without_computer_use")
            self.assertEqual(smb.tag_for_module("voice"), "persona_without_voice")

    def test_parallel_module_builds_and_archguard_order(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-run-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta-one"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None, env=None):
                seen.append(cmd)
                return mock.Mock(returncode=0, stdout=f"OK {' '.join(cmd)}\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run), \
                        mock.patch.dict(os.environ, {"CI_SERVER_MODULE_JOBS": "2", "CI_SERVER_MODULE_GO_PROCS": "3"}):
                    rc = smb.main([])
            finally:
                os.chdir(prev_cwd)

            self.assertEqual(rc, 0)
            self.assertIn(["go", "build", "-p", "3", "-ldflags=-w", "-tags", "persona_without_alpha", "./..."], seen)
            self.assertIn(
                [
                    "go",
                    "test",
                    "-p",
                    "3",
                    "-ldflags=-w",
                    "-tags",
                    "persona_without_beta_one",
                    "-count=1",
                    "-timeout=4m",
                    "./internal/modules/all/...",
                ],
                seen,
            )
            self.assertEqual(seen[-1], ["go", "test", "-count=1", "-timeout=4m", "./internal/archguard"])

    def test_failure_in_any_module_returns_nonzero_and_skips_archguard(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-fail-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None, env=None):
                seen.append(cmd)
                if "persona_without_beta" in cmd and cmd[1] == "build":
                    return mock.Mock(returncode=2, stdout="compile error in beta\n")
                return mock.Mock(returncode=0, stdout="ok\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run), \
                        mock.patch.dict(os.environ, {"CI_SERVER_MODULE_JOBS": "2", "CI_SERVER_MODULE_GO_PROCS": "2"}):
                    rc = smb.main([])
            finally:
                os.chdir(prev_cwd)

        self.assertEqual(rc, 1)
        self.assertFalse(any("./internal/archguard" in cmd for cmd in seen))


class ServerBuildSubLanesTests(unittest.TestCase):
    def test_module_build_sharding_partitions_every_module_once(self):
        modules = [f"mod-{i:02d}" for i in range(10)]
        seen = []
        for idx in range(1, 11):
            slice_i = smb.select_shard(modules, (idx, 10))
            self.assertEqual(len(slice_i), 1)
            seen.extend(slice_i)
        self.assertEqual(sorted(seen), modules)
        self.assertEqual(len(set(seen)), len(modules))

    def test_single_module_shard_uses_higher_default_go_procs(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-single-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []
            seen_envs = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None, env=None):
                seen.append(cmd)
                seen_envs.append((cmd[:2], env))
                return mock.Mock(returncode=0, stdout="ok\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                clean_env = {k: v for k, v in os.environ.items() if not k.startswith("CI_SERVER_MODULE_")}
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run), \
                        mock.patch.dict(os.environ, clean_env, clear=True):
                    self.assertEqual(smb.main(["--shard", "1/2", "--skip-archguard"]), 0)
            finally:
                os.chdir(prev_cwd)

            build_cmd = next(cmd for cmd in seen if cmd[:2] == ["go", "build"])
            test_cmd = next(cmd for cmd in seen if cmd[:2] == ["go", "test"])
            self.assertEqual(build_cmd[build_cmd.index("-p") + 1], str(smb.DEFAULT_SINGLE_MODULE_OVERLAP_GO_PROCS))
            self.assertIn("-ldflags=-w", build_cmd)
            self.assertEqual(test_cmd[test_cmd.index("-p") + 1], str(smb.DEFAULT_SINGLE_MODULE_OVERLAP_GO_PROCS))
            self.assertIn("-ldflags=-w", test_cmd)

    def test_module_build_phase_split_runs_only_requested_step_with_phase_procs(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-phase-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None, env=None):
                seen.append(cmd)
                return mock.Mock(returncode=0, stdout="ok\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                clean_env = {k: v for k, v in os.environ.items() if not k.startswith("CI_SERVER_MODULE_")}
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run), \
                        mock.patch.dict(os.environ, clean_env, clear=True):
                    self.assertEqual(smb.main(["--shard", "1/2", "--phase", "build", "--skip-archguard"]), 0)
                    self.assertEqual(smb.main(["--shard", "1/2", "--phase", "test", "--skip-archguard"]), 0)
            finally:
                os.chdir(prev_cwd)

            self.assertEqual(len(seen), 2)
            self.assertEqual(seen[0][:2], ["go", "build"])
            self.assertEqual(seen[0][seen[0].index("-p") + 1], str(smb.DEFAULT_PHASE_GO_PROCS))
            self.assertEqual(seen[1][:2], ["go", "test"])
            self.assertEqual(seen[1][seen[1].index("-p") + 1], str(smb.DEFAULT_PHASE_GO_PROCS))

    def test_module_build_cli_shard_and_archguard_only_modes(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-shard-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta", "gamma", "delta"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None, env=None):
                seen.append(cmd)
                return mock.Mock(returncode=0, stdout="ok\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run):
                    self.assertEqual(smb.main(["--shard", "1/2", "--skip-archguard"]), 0)
                    self.assertEqual(smb.main(["--shard", "2/2", "--skip-archguard"]), 0)
                    self.assertEqual(smb.main(["--archguard-only"]), 0)
            finally:
                os.chdir(prev_cwd)

            built_tags = [cmd[cmd.index("-tags") + 1] for cmd in seen if cmd[:2] == ["go", "build"]]
            self.assertEqual(
                sorted(built_tags),
                ["persona_without_alpha", "persona_without_beta", "persona_without_delta", "persona_without_gamma"],
            )
            arch_calls = [cmd for cmd in seen if "./internal/archguard" in cmd]
            self.assertEqual(len(arch_calls), 1)

    def test_build_sub_lanes_partition_build_steps_exactly_once(self):
        with tempfile.TemporaryDirectory(prefix="persona-server-sublanes-") as tmp_str:
            root = Path(tmp_str)
            for rel in ("scripts/ci/server.sh", "scripts/test/go_trimpath.sh"):
                (root / rel).parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(ROOT / rel, root / rel)
            steps = root / "steps.log"
            (root / "scripts/ci/common.sh").write_text(
                'ci_run() { printf "%s\\t%s\\t%s\\n" "$1" "$2" "${*:3}" >> "$TEST_STEPS"; }\n',
                encoding="utf-8",
            )
            env = dict(os.environ, TEST_STEPS=str(steps), GOFLAGS="-mod=readonly")

            def trace(lane):
                steps.write_text("", encoding="utf-8")
                proc = subprocess.run(
                    [host_bash.bash(), str(root / "scripts/ci/server.sh"), lane],
                    cwd=root,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                )
                self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                return [line.split("\t", 2) for line in steps.read_text(encoding="utf-8").splitlines()]

            full_build = trace("build")
            non_module_sub_lanes = (
                "build-compile",
                "build-tags",
                "build-smoke",
                "build-core-sample",
                "build-schedule-sample",
                "build-n1",
            )
            split_rows = []
            for sub in non_module_sub_lanes:
                rows = trace(sub)
                self.assertTrue(rows, f"{sub} scheduled no steps")
                split_rows.extend(rows)

            sharded_full_labels = {"Builds without each module", "Server vet", "Windows node build and vet"}
            full_non_module = [row for row in full_build if row[0] not in sharded_full_labels]
            self.assertEqual(sorted(split_rows), sorted(full_non_module))
            self.assertEqual(len({row[0] for row in split_rows}), len(split_rows))

            for idx in range(1, 7):
                vet_rows = trace(f"build-vet-{idx}")
                self.assertEqual(len(vet_rows), 1)
                self.assertEqual(vet_rows[0][0], f"Server vet ({idx}/6)")
                self.assertIn(f"server-vet.py --shard {idx}/6", vet_rows[0][2])

            win_build_rows = trace("build-windows")
            self.assertEqual(len(win_build_rows), 1)
            self.assertEqual(win_build_rows[0][0], "Windows node build")
            self.assertIn("GOOS=windows GOARCH=amd64 go build -ldflags=-w ./...", win_build_rows[0][2])
            for idx in range(1, 7):
                wvet_rows = trace(f"build-windows-vet-{idx}")
                self.assertEqual(len(wvet_rows), 1)
                self.assertEqual(wvet_rows[0][0], f"Windows node vet ({idx}/6)")
                self.assertIn(f"server-vet.py --goos windows --goarch amd64 --shard {idx}/6", wvet_rows[0][2])

            for idx in range(1, 11):
                mod_rows = trace(f"build-modules-{idx}")
                self.assertEqual(len(mod_rows), 1)
                self.assertIn(f"--shard {idx}/10 --phase build --skip-archguard", mod_rows[0][2])
                mod_test_rows = trace(f"build-modules-test-{idx}")
                self.assertEqual(len(mod_test_rows), 1)
                self.assertIn(f"--shard {idx}/10 --phase test --skip-archguard", mod_test_rows[0][2])
            arch_rows = trace("build-archguard")
            self.assertEqual(len(arch_rows), 1)
            self.assertIn("--archguard-only", arch_rows[0][2])

    def test_build_tags_runs_both_concurrent_go_builds_inside_server_dir(self):
        with tempfile.TemporaryDirectory(prefix="persona-build-tags-") as tmp_str:
            root = Path(tmp_str)
            for rel in ("scripts/ci/server.sh", "scripts/ci/common.sh", "scripts/ci/run.py", "scripts/test/go_trimpath.sh"):
                (root / rel).parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(ROOT / rel, root / rel)
            (root / "server").mkdir()
            (root / "server/build-tags.txt").write_text("ts_omit_aws,ts_omit_kube\n", encoding="utf-8")
            (root / "bin").mkdir()
            log = root / "go-calls.log"
            fake_exe.write(
                root / "bin/go",
                '#!/usr/bin/env bash\n'
                'printf "%s|%s|%s|%s\\n" "$PWD" "${GOOS:-host}" "${GOARCH:-host}" "$*" >> "$MOCK_GO_LOG"\n',
            )
            env = dict(
                os.environ,
                MOCK_GO_LOG=str(log),
                PATH=str(root / "bin") + os.pathsep + os.environ.get("PATH", ""),
                GOFLAGS="-mod=readonly",
            )
            env.pop("GOOS", None)
            env.pop("GOARCH", None)
            proc = subprocess.run(
                [host_bash.bash(), str(root / "scripts/ci/server.sh"), "build-tags"],
                cwd=root,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            calls = [
                line.split("|", 3)
                for line in log.read_text(encoding="utf-8").splitlines()
                if not line.endswith("|env GOFLAGS")
            ]
            server_dir = str((root / "server").resolve())
            self.assertEqual(len(calls), 3, calls)
            for pwd, _goos, _goarch, _args in calls:
                self.assertEqual(pwd, server_dir, calls)
            builds = {(goos, goarch, args) for _pwd, goos, goarch, args in calls if args.startswith("build ")}
            self.assertEqual(
                builds,
                {
                    ("host", "host", "build -tags ts_omit_aws,ts_omit_kube ./cmd/..."),
                    ("darwin", "arm64", "build -tags ts_omit_aws,ts_omit_kube ./cmd/..."),
                },
            )

    def test_core_install_uses_parallel_full_build_and_gzip(self):
        text = (ROOT / "scripts/ci/core-install.py").read_text(encoding="utf-8")
        self.assertIn("concurrent.futures.ThreadPoolExecutor", text)
        self.assertIn('*(f"./cmd/{program}" for program in PROGRAMS)', text)
        self.assertIn("warm shared Go package exports", text)
        self.assertIn("_default_gzip_level", text)
        self.assertIn("_gzip_file", text)
        self.assertIn("prepare_containers", text)
        self.assertIn("core_edition.sh", text)
        self.assertIn("_make_work_dir", text)
        self.assertIn("run_core_install_and_checks", text)
        self.assertIn("run_full_install_and_checks", text)
        self.assertIn("client_ip=core.ip", text)
        self.assertIn("client_ip=full.ip", text)

    def test_core_install_stored_gzip_writes_valid_rfc1952_stream(self):
        import gzip
        spec = importlib.util.spec_from_file_location("core_install_gzip_test", ROOT / "scripts/ci/core-install.py")
        ci_mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ci_mod)
        with tempfile.TemporaryDirectory(prefix="persona-core-gz-") as tmp_str:
            src = Path(tmp_str) / "sample-bin"
            payload = b"persona-core-install-stored-gzip-payload" * 1024
            src.write_bytes(payload)
            ci_mod._gzip_file(src, "-0")
            gz_path = Path(str(src) + ".gz")
            self.assertTrue(gz_path.exists())
            with gzip.open(gz_path, "rb") as f:
                self.assertEqual(f.read(), payload)
            with mock.patch.dict(os.environ, {"PERSONA_CI_GZIP_LEVEL": "-9"}):
                self.assertEqual(ci_mod._default_gzip_level(Path(tmp_str)), "-9")

    def test_server_vet_lpt_partition_covers_every_package_disjointly(self):
        spec = importlib.util.spec_from_file_location("server_vet_under_test", ROOT / "scripts/ci/server-vet.py")
        sv = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(sv)

        stream = (
            '{"ImportPath":"example/a","GoFiles":["a.go","b.go"],"TestGoFiles":["a_test.go"]}\n'
            '{"ImportPath":"example/b","GoFiles":["b.go"],"XTestGoFiles":["b1_test.go","b2_test.go","b3_test.go"]}\n'
            '{"ImportPath":"example/c","GoFiles":["c.go"]}\n'
            '{"ImportPath":"example/d","GoFiles":["d1.go","d2.go"]}\n'
            '{"ImportPath":"example/e","GoFiles":["e1.go","e2.go","e3.go","e4.go","e5.go"]}\n'
        )
        pkgs = sv.parse_go_list_json(stream)
        # Weight = src + 2*test so test-heavy packages (which miss the build-only cache) spread evenly.
        self.assertEqual(dict(pkgs), {"example/a": 4, "example/b": 7, "example/c": 1, "example/d": 2, "example/e": 5})

        buckets = sv.partition_packages(pkgs, 3)
        self.assertEqual(len(buckets), 3)
        flat = [p for b in buckets for p in b]
        self.assertEqual(sorted(flat), ["example/a", "example/b", "example/c", "example/d", "example/e"])
        self.assertEqual(len(flat), len(set(flat)))
        # LPT assigns weights 7, 5, 4 -> buckets 0, 1, 2; then 2 -> bucket 2 (6), 1 -> bucket 1 (6).
        weights = dict(pkgs)
        self.assertEqual([sum(weights[p] for p in b) for b in buckets], [7, 6, 6])
        # Determinism check.
        self.assertEqual(buckets, sv.partition_packages(list(reversed(pkgs)), 3))

        with self.assertRaises(ValueError):
            sv.parse_shard("0/3")
        with self.assertRaises(ValueError):
            sv.parse_shard("4/3")
        with self.assertRaises(ValueError):
            sv.parse_shard("bad")

    def test_core_install_site_isolates_requests_by_client_ip(self):
        spec = importlib.util.spec_from_file_location("core_install_under_test", ROOT / "scripts/ci/core-install.py")
        ci_mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ci_mod)

        site = object.__new__(ci_mod.Site)
        site.lock = ci_mod.threading.Lock()
        site.asked = [
            ("172.18.0.3", "/dl/core-personad-linux-amd64.gz"),
            ("172.18.0.4", "/dl/personad-linux-amd64.gz"),
            ("172.18.0.3", "/dl/core-SHA256SUMS"),
            ("172.18.0.4", "/dl/SHA256SUMS"),
        ]
        self.assertEqual(site.since(0, client_ip="172.18.0.3"), ["/dl/core-personad-linux-amd64.gz", "/dl/core-SHA256SUMS"])
        self.assertEqual(site.since(0, client_ip="172.18.0.4"), ["/dl/personad-linux-amd64.gz", "/dl/SHA256SUMS"])
        self.assertEqual(len(site.since(0)), 4)
        self.assertEqual(
            ci_mod.full_names(["/dl/core-latest.json", "/dl/android.json", "/dl/core-SHA256SUMS"]),
            [],
        )
        self.assertEqual(
            ci_mod.full_names(["/dl/android.json", "/dl/personad-linux-amd64.gz"]),
            ["/dl/personad-linux-amd64.gz"],
        )

    def test_core_smoke_and_samples_skip_dwarf_and_overlap_postgres(self):
        smoke_text = (ROOT / "scripts/ci/core-only-smoke.py").read_text(encoding="utf-8")
        self.assertIn('["go", "build", "-ldflags=-w"]', smoke_text)
        self.assertIn('["go", "test", "-ldflags=-w", "-vet=off"', smoke_text)
        self.assertIn("concurrent.futures.ThreadPoolExecutor", smoke_text)
        for sample_name in ("core-sample.py", "schedule-sample.py"):
            text = (ROOT / "scripts/ci" / sample_name).read_text(encoding="utf-8")
            self.assertIn('("personad", "persona-hub", "persona-manager")', text)
            self.assertIn("concurrent.futures.ThreadPoolExecutor", text)

    def test_gofmt_runs_chunks_in_parallel_preserving_sorted_output(self):
        import contextlib
        import io
        spec = importlib.util.spec_from_file_location("gofmt_under_test", ROOT / "scripts/ci/gofmt.py")
        gofmt_mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(gofmt_mod)
        with tempfile.TemporaryDirectory(prefix="persona-gofmt-par-") as tmp_str:
            root = Path(tmp_str)
            files = []
            for idx in range(250):
                p = root / f"f{idx:03d}.go"
                p.write_text("package p\n", encoding="utf-8")
                files.append(str(p))

            def fake_run(argv, **_):
                # Report the first file of each chunk so output order proves deterministic ordering.
                return subprocess.CompletedProcess(argv, 0, argv[2] + "\n", "")

            buf = io.StringIO()
            with mock.patch.object(gofmt_mod, "run_command", side_effect=fake_run), \
                    contextlib.redirect_stdout(buf):
                rc = gofmt_mod.main(files)
            self.assertEqual(rc, 1)
            self.assertEqual(
                buf.getvalue().splitlines(),
                [
                    f"gofmt: needs formatting (run gofmt -w): {files[0]}",
                    f"gofmt: needs formatting (run gofmt -w): {files[100]}",
                    f"gofmt: needs formatting (run gofmt -w): {files[200]}",
                ],
            )


if __name__ == "__main__":
    unittest.main()
