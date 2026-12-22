import os
import subprocess
import tempfile
from pathlib import Path
import re
import unittest


DOCKER = Path(__file__).resolve().parent
COMPOSE = DOCKER / "compose.yaml"
APPARMOR = DOCKER / "compose.apparmor.yaml"


def _strip_comment(line):
    in_single = False
    in_double = False
    for index, ch in enumerate(line):
        if ch == "'" and not in_double:
            in_single = not in_single
        elif ch == '"' and not in_single:
            in_double = not in_double
        elif ch == "#" and not in_single and not in_double:
            if index == 0 or line[index - 1].isspace():
                return line[:index]
    return line


def _parse_security_opts(text):
    """Extract effective security_opt entries per service from compose.yaml / compose.apparmor.yaml.

    Handles top-level extension anchors (`x-*: &anchor`) merged into a service via `<<: *anchor`.
    """
    anchors = {}
    services = {}
    section = None  # ("anchor", name) | ("service", name) | None
    in_services = False
    in_security_opt = False
    security_indent = 0
    service_merges = {}

    for raw in text.splitlines():
        line = _strip_comment(raw).rstrip()
        if not line.strip():
            continue
        indent = len(line) - len(line.lstrip(" "))
        stripped = line.lstrip(" ")

        if indent == 0:
            in_security_opt = False
            in_services = stripped == "services:"
            match = re.match(r"^(x-[A-Za-z0-9_-]+):\s*&([A-Za-z0-9_-]+)\s*$", stripped)
            if match:
                anchor_name = match.group(2)
                anchors.setdefault(anchor_name, [])
                section = ("anchor", anchor_name)
            else:
                section = None
            continue

        if in_services and indent == 2 and stripped.endswith(":"):
            service_name = stripped[:-1].strip()
            services.setdefault(service_name, [])
            service_merges.setdefault(service_name, [])
            section = ("service", service_name)
            in_security_opt = False
            continue

        if section is None:
            continue

        kind, name = section
        target_indent = 2 if kind == "anchor" else 4

        if in_security_opt:
            if indent > security_indent and stripped.startswith("- "):
                value = stripped[2:].strip().strip("'\"")
                if kind == "anchor":
                    anchors[name].append(value)
                else:
                    services[name].append(value)
                continue
            in_security_opt = False

        if indent == target_indent:
            if stripped == "security_opt:":
                in_security_opt = True
                security_indent = indent
                continue
            if kind == "service":
                merge = re.match(r"^<<:\s*\*([A-Za-z0-9_-]+)\s*$", stripped)
                if merge:
                    service_merges[name].append(merge.group(1))

    resolved = {}
    for service_name, direct_opts in services.items():
        merged = []
        for anchor_name in service_merges.get(service_name, ()):
            merged.extend(anchors.get(anchor_name, ()))
        merged.extend(direct_opts)
        resolved[service_name] = merged
    return resolved


class ComposeSecurityOptTests(unittest.TestCase):
    def test_manager_and_apparmor_services_have_extension_sandbox_security_opts(self):
        compose_opts = _parse_security_opts(COMPOSE.read_text(encoding="utf-8"))
        apparmor_opts = _parse_security_opts(APPARMOR.read_text(encoding="utf-8"))

        self.assertIn("manager", compose_opts)
        self.assertTrue((DOCKER / "extension-seccomp.json").is_file())

        expected_extension_services = {"hub-blue", "hub-green", "manager"}
        self.assertEqual(set(apparmor_opts), expected_extension_services)

        for service in sorted(expected_extension_services):
            with self.subTest(service=service):
                opts = compose_opts.get(service, [])
                self.assertIn("no-new-privileges:true", opts)
                self.assertIn("seccomp=./extension-seccomp.json", opts)

        # Edge fronts TCP traffic only and must not receive the wider extension seccomp profile.
        self.assertIn("no-new-privileges:true", compose_opts.get("edge", []))
        self.assertNotIn("seccomp=./extension-seccomp.json", compose_opts.get("edge", []))


class ManagerRollTests(unittest.TestCase):
    def test_grace_and_loopback_entry(self):
        text = COMPOSE.read_text(encoding="utf-8")
        manager = text.split("\n  manager:\n")[1].split("\n  postgres:")[0]
        edge = text.split("\n  edge:\n")[1].split("\n  hub-blue:")[0]
        self.assertIn("image: ${PERSONA_MANAGER_IMAGE:-${PERSONA_IMAGE-${JARVIS_IMAGE:-}}}", manager)
        self.assertIn("PERSONA_IMAGE: ${PERSONA_MANAGER_IMAGE:-${PERSONA_IMAGE-${JARVIS_IMAGE:-}}}", manager)
        self.assertIn("stop_grace_period: ${PERSONA_MANAGER_STOP_GRACE:-30s}", manager)
        self.assertIn("PERSONA_MANAGER_STOP_WAIT_SECONDS:", manager)
        self.assertIn("http://edge:18660", manager)
        self.assertIn(":18660", edge)
        for service in (edge, manager):
            self.assertIn("./data:/home/persona/.persona", service)

    def switch(self, *args, failure="", success=True):
        with tempfile.TemporaryDirectory() as tmp:
            docker = Path(tmp) / "docker"
            log = Path(tmp) / "log"
            docker.write_text("""#!/bin/sh
echo "$* image=$PERSONA_IMAGE" >> "$LOG"
case "$*" in
  *'switch --status') echo 'slot blue serving external_slots=true standby=green=standby' ;;
  *'extension drain'*'--resume') exit 0 ;;
  *'extension drain'*)
    case "$FAIL" in
      old) echo 'unknown extension command "drain"' >&2; exit 1 ;;
      timeout) echo '{"timed_out":true}'; exit 1 ;;
      auth) echo 'HTTP 403 forbidden' >&2; exit 1 ;;
      offline*) echo '503 assistant_offline' >&2; exit 1 ;;
      missing*) echo "The hub doesn't have this endpoint" >&2; exit 1 ;;
      legacy*) echo "The hub doesn’t have this endpoint" >&2; exit 1 ;;
      partial*) echo '{"all_safe":false,"timed_out":false,"detail":"HTTP 403"}'; exit 1 ;;
      outer*) echo 'deadline expired' >&2; exit 124 ;;
      other) echo 'unclassified transport error' >&2; exit 1 ;;
    esac ;;
  *'stop -t '*' manager') case "$FAIL" in *stop) exit 1 ;; esac ;;
  *'--force-recreate manager') if [ "$FAIL" = up ]; then exit 1; fi ;;
esac
""", encoding="utf-8")
            docker.chmod(0o755)
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"], LOG=str(log), FAIL=failure)
            result = subprocess.run(["bash", str(DOCKER / "switch.sh"), *args], cwd=tmp,
                                    env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode == 0, success, result.stderr)
            return log.read_text() if log.exists() else "", result.stderr

    def test_switch_order(self):
        log, _ = self.switch("--with-manager", "example:next")
        calls = ["stop -t 15 hub-blue", "--to green --hub-only",
                 "exec -T edge personad extension drain --timeout 30s --manager assistant",
                 "stop -t 30 manager", "--force-recreate manager image=example:next"]
        offsets = [log.index(call) for call in calls]
        self.assertEqual(offsets, sorted(offsets))
        self.assertNotIn("--resume", log)
        hub, _ = self.switch()
        self.assertNotIn(" manager", hub)
        self.assertNotIn("extension drain", hub)

    def test_manager_only_and_skip(self):
        log, _ = self.switch("--manager-only", "--drain-timeout", "2", "--manager-stop-timeout", "45")
        self.assertIn("extension drain --timeout 2s", log)
        self.assertIn("stop -t 45 manager", log)
        self.assertNotIn("hub", log)
        log, _ = self.switch("--manager-only", "--drain-timeout", "0")
        self.assertNotIn("extension drain", log)
        self.assertIn("stop -t 30 manager", log)

    def test_old_image_and_deadline(self):
        for failure in ("old", "timeout"):
            log, err = self.switch("--manager-only", failure=failure)
            self.assertIn("warning", err)
            self.assertIn("--force-recreate manager", log)
            self.assertNotIn("--resume", log)

    def test_drain_diagnostics_never_block_recovery(self):
        for failure, diagnostic in (("offline", "503 assistant_offline"),
                                    ("partial", '{"all_safe":false,"timed_out":false'),
                                    ("outer", "deadline expired"), ("other", "transport error"),
                                    ("missing", "have this endpoint"), ("legacy", "have this endpoint")):
            with self.subTest(failure=failure):
                log, err = self.switch("--manager-only", failure=failure)
                self.assertIn(diagnostic, err)
                self.assertIn("warning", err)
                self.assertIn("stop -t 30 manager", log)
                self.assertIn("--force-recreate manager", log)
                self.assertNotIn("--resume", log)

    def test_unreachable_endpoint_disarms_resume(self):
        for failure in ("offline-stop", "missing-stop", "legacy-stop"):
            log, _ = self.switch("--manager-only", failure=failure, success=False)
            self.assertIn("stop -t 30 manager", log)
            self.assertNotIn("--resume", log)

    def test_local_authorization_failure(self):
        log, err = self.switch("--manager-only", failure="auth", success=False)
        self.assertIn("HTTP 403", err)
        self.assertNotIn("stop -t", log)
        self.assertNotIn("--resume", log)

    def test_resume_on_abort(self):
        for failure in ("stop", "up", "partial-stop", "outer-stop"):
            log, _ = self.switch("--manager-only", failure=failure, success=False)
            self.assertIn("--manager assistant --resume", log.splitlines()[-1])
            if failure != "up":
                self.assertNotIn("--force-recreate manager", log)

    def test_reject_invalid_flags(self):
        for args in (("--manager-only", "--with-manager"), ("--manager-stop-timeout", "0"),
                     ("--drain-timeout", "-1"), ("--drain-timeout", "bad"),
                     ("--standby-timeout", "0"), ("--standby-timeout", "-5"),
                     ("--standby-timeout", "15s"), ("--standby-timeout", "bad"),
                     ("--stop-timeout", "0"), ("--stop-timeout", "-1"),
                     ("--stop-timeout", "15s"), ("--stop-timeout", "bad")):
            log, _ = self.switch(*args, success=False)
            self.assertFalse(log)

    def test_double_dash_positional_image_and_extra_args(self):
        log, _ = self.switch("--manager-only", "--", "example:next")
        self.assertIn("--force-recreate manager image=example:next", log)
        for args in (("--manager-only", "--image", "example:next", "--", "extra"),
                     ("--manager-only", "--", "example:next", "extra")):
            log, _ = self.switch(*args, success=False)
            self.assertFalse(log)


class MaintenanceLockAndManagerDecoupleTests(unittest.TestCase):
    SWITCH = DOCKER / "switch.sh"

    def _write_mock_docker(self, tmp_dir, *, running_cid="cid-mgr", running_image_id="sha256:v1",
                           running_image_ref="example:v1", running_hash="hash-v1",
                           target_hash="hash-v1", target_image_ids=None, config_manager_image="",
                           config_no_path_fail=False, fail="", trace_file=None,
                           resume_gate_started=None, resume_gate_release=None):
        target_image_ids = target_image_ids if target_image_ids is not None else {
            "example:v1": "sha256:v1", "example:v2": "sha256:v2",
        }
        case_lines = []
        for ref, img_id in target_image_ids.items():
            case_lines.append(f'      "{ref}") echo "{img_id}" ;;')
        image_cases = "\n".join(case_lines)
        trace_cmd = f'echo "docker:$*" >> "{trace_file}"' if trace_file else ":"
        no_path_branch = (
            "    exit 1"
            if config_no_path_fail
            else f'    if [ -n "{config_manager_image}" ]; then\n'
                 f'      printf \'services:\\n  edge:\\n    image: example:edge\\n  manager:\\n    image: %s\\n\' "{config_manager_image}"\n'
                 f'    fi'
        )
        plain_config_branch = (
            f'    if [ -n "{config_manager_image}" ]; then\n'
            f'      printf \'services:\\n  manager:\\n    image: %s\\n\' "{config_manager_image}"\n'
            f'    fi'
        )
        if resume_gate_started and resume_gate_release:
            resume_branch = (
                f'    : > "{resume_gate_started}"\n'
                f'    while [ ! -f "{resume_gate_release}" ]; do sleep 0.05; done\n'
                f'    exit 0'
            )
        else:
            resume_branch = "    exit 0"
        docker = Path(tmp_dir) / "docker"
        log = Path(tmp_dir) / "docker.log"
        docker.write_text(f"""#!/usr/bin/env bash
set -euo pipefail
echo "$* image=${{PERSONA_IMAGE:-}} mgr_image=${{PERSONA_MANAGER_IMAGE:-}}" >> "{log}"
{trace_cmd}
case "$*" in
  *'switch --status')
    echo 'slot blue serving external_slots=true standby=green=standby'
    ;;
  *'ps -q --status running manager')
    [ -n "{running_cid}" ] && echo "{running_cid}" || true
    ;;
  *'ps -q --status running hub-'*)
    echo "cid-hub"
    ;;
  *'config --hash manager')
    [ -n "{target_hash}" ] && echo "manager {target_hash}" || true
    ;;
  *'config --no-path-resolution')
{no_path_branch}
    ;;
  *' config')
{plain_config_branch}
    ;;
  'inspect --format {{{{.Image}}}} '*)
    [ -n "{running_image_id}" ] && echo "{running_image_id}" || true
    ;;
  'inspect --format {{{{.Config.Image}}}} '*)
    [ -n "{running_image_ref}" ] && echo "{running_image_ref}" || true
    ;;
  *'com.docker.compose.config-hash'*)
    [ -n "{running_hash}" ] && echo "{running_hash}" || true
    ;;
  'image inspect --format {{{{.Id}}}} '*)
    ref="${{@: -1}}"
    case "$ref" in
{image_cases}
      *) exit 1 ;;
    esac
    ;;
  *'extension drain'*'--resume')
{resume_branch}
    ;;
  *'extension drain'*)
    exit 0
    ;;
  *'stop -t '*' manager')
    if [ "{fail}" = "stop" ]; then exit 1; fi
    ;;
  *'--force-recreate manager')
    if [ "{fail}" = "up" ]; then exit 1; fi
    ;;
esac
""", encoding="utf-8")
        docker.chmod(0o755)
        return log

    def _run(self, tmp_dir, *args, extra_env=None, strip_env=(), timeout=15):
        env = dict(os.environ, PATH=str(tmp_dir) + os.pathsep + os.environ["PATH"])
        for key in strip_env:
            env.pop(key, None)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            ["bash", str(self.SWITCH), *args],
            cwd=tmp_dir, env=env, capture_output=True, text=True, timeout=timeout,
        )

    def _wait_for_path(self, path, timeout=5.0):
        import time
        deadline = time.monotonic() + timeout
        while not path.exists():
            self.assertLess(time.monotonic(), deadline, f"timed out waiting for {path}")
            time.sleep(0.02)

    def _wait_for_stderr_text(self, path, needle, timeout=5.0):
        import time
        deadline = time.monotonic() + timeout
        while True:
            if path.is_file() and needle in path.read_text(encoding="utf-8", errors="replace"):
                return
            self.assertLess(time.monotonic(), deadline, f"timed out waiting for {needle!r} in {path}")
            time.sleep(0.02)

    def test_manager_if_changed_skips_when_image_and_config_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("--to green --hub-only", calls)
            self.assertNotIn("extension drain", calls)
            self.assertNotIn("stop -t 30 manager", calls)
            self.assertNotIn("--force-recreate manager", calls)
            self.assertIn("skipping manager restart", res.stdout)
            self.assertFalse(lock.exists())

    def test_manager_if_changed_skips_with_decoupled_manager_image(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_image_ref="example:v1",
                running_hash="hash-v1", target_hash="hash-v1",
                target_image_ids={"example:v1": "sha256:v1", "example:v2": "sha256:v2"},
            )
            res = self._run(
                tmp, "--lock-file", str(lock),
                "--manager-if-changed", "--manager-image", "example:v1", "example:v2",
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("up -d --no-deps --force-recreate hub-green", calls)
            self.assertNotIn("extension drain", calls)
            self.assertNotIn("--force-recreate manager", calls)
            self.assertIn("skipping manager restart", res.stdout)

    def test_manager_if_changed_rolls_on_image_digest_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:old", running_image_ref="example:latest",
                running_hash="hash-same", target_hash="hash-same",
                target_image_ids={"example:latest": "sha256:new"},
            )
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:latest")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("manager image changed", res.stdout)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("stop -t 30 manager", calls)
            self.assertIn("--force-recreate manager image=example:latest", calls)

    def test_manager_if_changed_rolls_on_compose_config_hash_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_hash="hash-v1", target_hash="hash-v2",
            )
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("compose configuration changed", res.stdout)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("--force-recreate manager", calls)

    def test_manager_if_changed_rolls_when_manager_not_running(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp, running_cid="")
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("manager container is not running", res.stdout)
            self.assertIn("--force-recreate manager", calls)

    def test_manager_if_changed_fail_closed_on_missing_hash_or_unverified_image(self):
        # 1. Empty compose config hash must fail closed (roll safely instead of skipping).
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp, target_hash="")
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("could not compute manager compose config hash", res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())

        # 2. Unresolved target image ref (no args, no env, empty config) must fail closed
        #    and never fall back to running container's own image ref.
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_image_ref="example:v1",
                running_hash="hash-v1", target_hash="hash-v1", config_manager_image="",
            )
            res = self._run(
                tmp, "--lock-file", str(lock), "--manager-if-changed",
                strip_env=("PERSONA_IMAGE", "PERSONA_MANAGER_IMAGE", "JARVIS_IMAGE"),
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("could not verify target or running manager image", res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())

        # 3. Unpulled target image (docker image inspect fails) must fail closed.
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp, target_image_ids={"example:v1": "sha256:v1"})
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:unpulled")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("could not inspect target manager image", res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())

    def test_manager_if_changed_parses_yaml_config_and_fallbacks(self):
        # 1. Parses quoted image with trailing spaces and inline YAML comment from config --no-path-resolution.
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:env1", running_hash="hash-v1", target_hash="hash-v1",
                config_manager_image="'example:env-pinned'   # pinned in .env",
                target_image_ids={"example:env-pinned": "sha256:env1"},
            )
            res = self._run(
                tmp, "--lock-file", str(lock), "--manager-if-changed",
                strip_env=("PERSONA_IMAGE", "PERSONA_MANAGER_IMAGE", "JARVIS_IMAGE"),
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("skipping manager restart", res.stdout)
            self.assertNotIn("--force-recreate manager", log.read_text())

        # 2. Falls back to plain `docker compose config` when --no-path-resolution fails (Compose < 2.10).
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_hash="hash-v1", target_hash="hash-v1",
                config_manager_image='"example:v2"  # upgraded', config_no_path_fail=True,
                target_image_ids={"example:v2": "sha256:v2"},
            )
            res = self._run(
                tmp, "--lock-file", str(lock), "--manager-if-changed",
                strip_env=("PERSONA_IMAGE", "PERSONA_MANAGER_IMAGE", "JARVIS_IMAGE"),
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("manager image changed", res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())

        # 3. Honors legacy JARVIS_IMAGE env fallback when compose config produces no output.
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_hash="hash-v1", target_hash="hash-v1",
                config_manager_image="", target_image_ids={"example:legacy": "sha256:v1"},
            )
            res = self._run(
                tmp, "--lock-file", str(lock), "--manager-if-changed",
                extra_env={"JARVIS_IMAGE": "example:legacy"},
                strip_env=("PERSONA_IMAGE", "PERSONA_MANAGER_IMAGE"),
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("skipping manager restart", res.stdout)
            self.assertNotIn("--force-recreate manager", log.read_text())

    def test_explicit_with_manager_and_reload_manager_always_roll_when_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            res = self._run(tmp, "--lock-file", str(lock), "--with-manager", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("--to green --hub-only", calls)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("--force-recreate manager image=example:v1", calls)

            log.unlink()
            res = self._run(tmp, "--lock-file", str(lock), "--reload-manager", "--manager-image", "example:v2")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertNotIn("hub-green", calls)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("--force-recreate manager image=example:v2 mgr_image=example:v2", calls)

    def test_lock_contention_queues_and_serializes_concurrent_ops(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            trace = Path(tmp) / "trace.log"
            holder_ready = Path(tmp) / "holder.ready"
            holder_release = Path(tmp) / "holder.release"
            waiter_stderr = Path(tmp) / "waiter.stderr"
            self._write_mock_docker(tmp, trace_file=trace)
            env = dict(os.environ, PATH=str(tmp) + os.pathsep + os.environ["PATH"])

            holder = subprocess.Popen(
                [
                    "bash", str(self.SWITCH), "--lock-file", str(lock),
                    "--lock-label", "ext-hot-reload", "--run-locked", "--",
                    "bash", "-c",
                    f'echo holder:start >> "{trace}"; : > "{holder_ready}"; '
                    f'while [ ! -f "{holder_release}" ]; do sleep 0.02; done; '
                    f'echo holder:end >> "{trace}"',
                ],
                cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            waiter = None
            waiter_err_fh = None
            try:
                self._wait_for_path(lock / "meta")
                self._wait_for_path(holder_ready)

                waiter_err_fh = waiter_stderr.open("w", encoding="utf-8")
                waiter = subprocess.Popen(
                    ["bash", str(self.SWITCH), "--lock-file", str(lock), "--lock-wait", "10", "--reload-manager"],
                    cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=waiter_err_fh, text=True,
                )
                self._wait_for_stderr_text(waiter_stderr, "waiting for maintenance lock")
                holder_release.write_text("go\n", encoding="utf-8")

                waiter_out, _ = waiter.communicate(timeout=10)
                holder_out, holder_err = holder.communicate(timeout=10)
            finally:
                holder_release.write_text("go\n", encoding="utf-8")
                if waiter is not None:
                    if waiter.poll() is None:
                        waiter.kill()
                    waiter.communicate(timeout=5)
                if waiter_err_fh is not None:
                    waiter_err_fh.close()
                if holder.poll() is None:
                    holder.kill()
                holder.communicate(timeout=5)

            waiter_err = waiter_stderr.read_text(encoding="utf-8")
            self.assertEqual(holder.returncode, 0, holder_err + holder_out)
            self.assertEqual(waiter.returncode, 0, waiter_err + waiter_out)
            self.assertIn("waiting for maintenance lock", waiter_err)
            self.assertIn("label=ext-hot-reload", waiter_err)
            self.assertIn("acquired maintenance lock", waiter_err)

            lines = trace.read_text().splitlines()
            idx_start = lines.index("holder:start")
            idx_end = lines.index("holder:end")
            idx_drain = next(i for i, line in enumerate(lines) if "extension drain" in line)
            self.assertLess(idx_start, idx_end)
            self.assertLess(idx_end, idx_drain)
            self.assertFalse(lock.exists())

    def test_lock_timeout_exits_nonzero_without_calling_docker(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            holder_release = Path(tmp) / "holder.release"
            log = self._write_mock_docker(tmp)
            env = dict(os.environ, PATH=str(tmp) + os.pathsep + os.environ["PATH"])

            holder = subprocess.Popen(
                [
                    "bash", str(self.SWITCH), "--lock-file", str(lock),
                    "--lock-label", "active-cutover", "--run-locked", "--",
                    "bash", "-c", f'while [ ! -f "{holder_release}" ]; do sleep 0.02; done',
                ],
                cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            try:
                self._wait_for_path(lock / "meta")

                for wait_sec in ("0", "1"):
                    with self.subTest(lock_wait=wait_sec):
                        res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", wait_sec, "--reload-manager")
                        self.assertNotEqual(res.returncode, 0)
                        self.assertIn("timed out", res.stderr)
                        self.assertIn("label=active-cutover", res.stderr)
                        self.assertIn("op=run-locked", res.stderr)
                        self.assertFalse(log.exists())
                        self.assertTrue((lock / "meta").is_file())
            finally:
                holder_release.write_text("go\n", encoding="utf-8")
                holder.communicate(timeout=5)

            self.assertFalse(lock.exists())

    def test_stale_lock_reclamation_and_safety_guards(self):
        import socket
        import time

        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            self._write_mock_docker(tmp)

            # Produce a guaranteed-dead PID on this host.
            dead = subprocess.Popen(["true"])
            dead.wait()
            dead_pid = dead.pid
            host = socket.gethostname()

            # 1. Dead PID on same host -> reclaimed safely even with --lock-wait 0.
            lock.mkdir()
            (lock / "meta").write_text(
                f"pid={dead_pid}\nhost={host}\nuser=ops\nop=hub-switch\nlabel=crashed-run\ntoken=old-tok\n",
                encoding="utf-8",
            )
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("reclaimed stale maintenance lock", res.stderr)
            self.assertFalse(lock.exists())

            # 2. Incomplete lock dir older than grace -> reclaimed safely.
            lock.mkdir()
            old_ts = time.time() - 30
            os.utime(lock, (old_ts, old_ts))
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("reclaimed incomplete stale maintenance lock", res.stderr)
            self.assertFalse(lock.exists())

            # 3. Brand-new incomplete lock dir -> never stolen.
            lock.mkdir()
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertTrue(lock.is_dir())
            lock.rmdir()

            # 4. Dead PID recorded for a different host -> never stolen.
            lock.mkdir()
            (lock / "meta").write_text(
                f"pid={dead_pid}\nhost=other-host.invalid\nuser=ops\nop=hub-switch\nlabel=remote\ntoken=tok\n",
                encoding="utf-8",
            )
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertTrue((lock / "meta").is_file())
            (lock / "meta").unlink()
            lock.rmdir()

            # 5. Empty host or empty token in metadata -> never stolen (fail-closed).
            for bad_meta in (
                f"pid={dead_pid}\nhost=\nuser=ops\nop=hub-switch\nlabel=empty-host\ntoken=tok\n",
                f"pid={dead_pid}\nhost={host}\nuser=ops\nop=hub-switch\nlabel=empty-token\ntoken=\n",
            ):
                lock.mkdir()
                (lock / "meta").write_text(bad_meta, encoding="utf-8")
                res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
                self.assertNotEqual(res.returncode, 0)
                self.assertTrue((lock / "meta").is_file())
                (lock / "meta").unlink()
                lock.rmdir()

            # 6. Live PID owned by another user (PID 1 -> kill -0 EPERM) -> never stolen.
            if os.geteuid() != 0:
                lock.mkdir()
                (lock / "meta").write_text(
                    f"pid=1\nhost={host}\nuser=root\nop=hub-switch\nlabel=other-user\ntoken=root-tok\n",
                    encoding="utf-8",
                )
                res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("timed out", res.stderr)
                self.assertTrue((lock / "meta").is_file())
                (lock / "meta").unlink()
                lock.rmdir()

            # 7. Concurrent waiters racing to reclaim a dead-PID lock serialize cleanly without stealing live lock.
            trace = Path(tmp) / "race.trace"
            lock.mkdir()
            (lock / "meta").write_text(
                f"pid={dead_pid}\nhost={host}\nuser=ops\nop=hub-switch\nlabel=race-stale\ntoken=race-tok\n",
                encoding="utf-8",
            )
            env = dict(os.environ, PATH=str(tmp) + os.pathsep + os.environ["PATH"])
            procs = [
                subprocess.Popen(
                    [
                        "bash", str(self.SWITCH), "--lock-file", str(lock), "--lock-wait", "10",
                        "--lock-label", f"racer-{idx}", "--run-locked", "--",
                        "bash", "-c", f'echo start:{idx} >> "{trace}"; sleep 0.2; echo end:{idx} >> "{trace}"',
                    ],
                    cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                )
                for idx in (1, 2)
            ]
            outputs = [p.communicate(timeout=10) for p in procs]
            for p, (out, err) in zip(procs, outputs):
                self.assertEqual(p.returncode, 0, err + out)
            events = trace.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(events), 4, events)
            # First winner must complete before second racer starts (no overlapping critical sections).
            first_id = events[0].split(":")[1]
            self.assertEqual(events[1], f"end:{first_id}", events)
            self.assertFalse(lock.exists())

    def test_run_locked_nested_inheritance_cross_stack_isolation_and_symlink_dedup(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lock_dir = root / "locks"
            lock_dir.mkdir()
            stack_a_real = root / "stack-a-real"
            stack_a_real.mkdir()
            stack_a_compose = stack_a_real / "compose.yaml"
            stack_a_compose.write_text("# stack A\n", encoding="utf-8")
            stack_a_link = root / "stack-a-link"
            stack_a_link.symlink_to(stack_a_real)

            stack_b_dir = root / "stack-b"
            stack_b_dir.mkdir()
            stack_b_compose = stack_b_dir / "compose.yaml"
            stack_b_compose.write_text("# stack B\n", encoding="utf-8")

            log = self._write_mock_docker(tmp)
            base_env = {
                "PERSONA_MAINTENANCE_LOCK_DIR": str(lock_dir),
                # Exported CDPATH must not corrupt physical path resolution or lock metadata.
                "CDPATH": f"{root}:/tmp",
            }

            # 1. Explicit --lock-file nested inheritance via PERSONA_MAINTENANCE_LOCK_HELD_PATH.
            custom_lock = root / "custom.lock"
            nested = (
                f'bash "{self.SWITCH}" --lock-file "$PERSONA_MAINTENANCE_LOCK_HELD_PATH" --reload-manager '
                f'&& test -f "$PERSONA_MAINTENANCE_LOCK_HELD_PATH/meta"'
            )
            res = self._run(tmp, "--lock-file", str(custom_lock), "--run-locked", "--", "bash", "-c", nested,
                            extra_env=base_env)
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())
            self.assertFalse(custom_lock.exists())

            # 2. Same-stack nested call via symlinked compose directory inherits seamlessly (same physical lock).
            log.unlink()
            nested_symlink = (
                f'bash "{self.SWITCH}" -f "{stack_a_link / "compose.yaml"}" --lock-wait 0 --reload-manager '
                f'&& test -f "$PERSONA_MAINTENANCE_LOCK_HELD_PATH/meta"'
            )
            res = self._run(
                tmp, "-f", str(stack_a_compose), "--run-locked", "--", "bash", "-c", nested_symlink,
                extra_env=base_env, strip_env=("PERSONA_MAINTENANCE_LOCK_FILE",),
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())
            self.assertEqual(list(lock_dir.iterdir()), [])

            # 3. Cross-stack nested call (-f stack-b inside -f stack-a --run-locked) MUST NOT bypass stack B's lock.
            log.unlink()
            b_ready = root / "b.ready"
            b_release = root / "b.release"
            env_b = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"], **base_env)
            env_b.pop("PERSONA_MAINTENANCE_LOCK_FILE", None)
            holder_b = subprocess.Popen(
                [
                    "bash", str(self.SWITCH), "-f", str(stack_b_compose),
                    "--lock-label", "stack-b-holder", "--run-locked", "--",
                    "bash", "-c", f': > "{b_ready}"; while [ ! -f "{b_release}" ]; do sleep 0.02; done',
                ],
                cwd=tmp, env=env_b, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            try:
                self._wait_for_path(b_ready)
                cross_nested = f'bash "{self.SWITCH}" -f "{stack_b_compose}" --lock-wait 0 --reload-manager'
                res = self._run(
                    tmp, "-f", str(stack_a_compose), "--lock-label", "stack-a-outer",
                    "--run-locked", "--", "bash", "-c", cross_nested,
                    extra_env=base_env, strip_env=("PERSONA_MAINTENANCE_LOCK_FILE",),
                )
                self.assertNotEqual(res.returncode, 0, "cross-stack nested call bypassed stack B lock")
                self.assertIn("timed out", res.stderr)
                self.assertIn("label=stack-b-holder", res.stderr)
                self.assertFalse(log.exists())
            finally:
                b_release.write_text("go\n", encoding="utf-8")
                holder_b.communicate(timeout=5)
            self.assertEqual(list(lock_dir.iterdir()), [])

            # 4. Preserves exact exit status from wrapped command and releases lock.
            res = self._run(tmp, "--lock-file", str(custom_lock), "--run-locked", "--", "bash", "-c", "exit 42")
            self.assertEqual(res.returncode, 42)
            self.assertFalse(custom_lock.exists())

            # 5. Failure after drain triggers --resume AND releases the maintenance lock.
            log = self._write_mock_docker(tmp, fail="stop")
            res = self._run(tmp, "--lock-file", str(custom_lock), "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("--manager assistant --resume", log.read_text().splitlines()[-1])
            self.assertFalse(custom_lock.exists())

    def test_signal_during_cleanup_resume_and_double_signal_on_child_never_leak_or_release_early(self):
        import signal

        # 1. Signal arriving during cleanup_on_exit/resume_manager must not abort lock release.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lock = root / "maint.lock"
            resume_started = root / "resume.started"
            resume_release = root / "resume.release"
            log = self._write_mock_docker(
                tmp, fail="stop",
                resume_gate_started=resume_started, resume_gate_release=resume_release,
            )
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"])
            proc = subprocess.Popen(
                ["bash", str(self.SWITCH), "--lock-file", str(lock), "--reload-manager"],
                cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            try:
                self._wait_for_path(resume_started)
                # Lock is still held during resume; send both SIGINT and SIGTERM during cleanup.
                self.assertTrue((lock / "meta").is_file())
                proc.send_signal(signal.SIGINT)
                proc.send_signal(signal.SIGTERM)
                resume_release.write_text("go\n", encoding="utf-8")
                out, err = proc.communicate(timeout=10)
            finally:
                resume_release.write_text("go\n", encoding="utf-8")
                if proc.poll() is None:
                    proc.kill()
                    proc.communicate(timeout=5)

            self.assertNotEqual(proc.returncode, 0, out + err)
            self.assertIn("--manager assistant --resume", log.read_text())
            self.assertFalse(lock.exists(), "lock leaked when signal arrived during cleanup_on_exit")

        # 2. Double signal (TERM then INT) during --run-locked must wait for child before releasing lock.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lock = root / "maint.lock"
            child_ready = root / "child.ready"
            child_got_term = root / "child.got_term"
            child_release = root / "child.release"
            child_done = root / "child.done"
            self._write_mock_docker(tmp)
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"])

            child_script = (
                f'trap \': > "{child_got_term}"; '
                f'while [ ! -f "{child_release}" ]; do sleep 0.02; done; '
                f'test -f "{lock}/meta" && : > "{child_done}"; exit 0\' TERM; '
                f': > "{child_ready}"; '
                f'while true; do sleep 0.05; done'
            )
            proc = subprocess.Popen(
                ["bash", str(self.SWITCH), "--lock-file", str(lock), "--run-locked", "--", "bash", "-c", child_script],
                cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            try:
                self._wait_for_path(child_ready)
                proc.send_signal(signal.SIGTERM)
                self._wait_for_path(child_got_term)
                # Send a second distinct signal while parent waits on child: lock must stay held.
                proc.send_signal(signal.SIGINT)
                self.assertTrue((lock / "meta").is_file())
                child_release.write_text("go\n", encoding="utf-8")
                proc.communicate(timeout=10)
            finally:
                child_release.write_text("go\n", encoding="utf-8")
                if proc.poll() is None:
                    proc.kill()
                    proc.communicate(timeout=5)

            self.assertEqual(proc.returncode, 143)
            self.assertTrue(child_done.is_file(), "lock was released before child finished exiting")
            self.assertFalse(lock.exists())

    def test_lock_path_fail_fast_on_non_directory_and_unwritable_parent(self):
        import time

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_mock_docker(tmp)

            # 1. Existing regular file at lock path fails immediately (does not spin for --lock-wait).
            bad_file = root / "not-a-dir"
            bad_file.write_text("occupied\n", encoding="utf-8")
            start = time.monotonic()
            res = self._run(tmp, "--lock-file", str(bad_file), "--lock-wait", "30", "--reload-manager")
            elapsed = time.monotonic() - start
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("not a directory", res.stderr)
            self.assertLess(elapsed, 5.0)

            # 2. Unwritable parent directory fails immediately (skip if running as root).
            if os.geteuid() != 0:
                ro_dir = root / "ro-parent"
                ro_dir.mkdir()
                ro_dir.chmod(0o555)
                try:
                    start = time.monotonic()
                    res = self._run(tmp, "--lock-file", str(ro_dir / "maint.lock"), "--lock-wait", "30", "--reload-manager")
                    elapsed = time.monotonic() - start
                    self.assertNotEqual(res.returncode, 0)
                    self.assertIn("not writable", res.stderr)
                    self.assertLess(elapsed, 5.0)
                finally:
                    ro_dir.chmod(0o755)

    def test_reject_invalid_lock_and_manager_flags(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            invalid_cases = (
                ("--with-manager", "--manager-if-changed"),
                ("--manager-only", "--manager-if-changed"),
                ("--reload-manager", "--with-manager"),
                ("--run-locked",),
                ("--run-locked", "--"),
                ("--run-locked", "--with-manager", "--", "true"),
                ("--run-locked", "--image", "example:next", "--", "true"),
                ("--manager-image", "example:mgr"),
                ("--lock-wait", "-1"),
                ("--lock-wait", "3601"),
                ("--lock-wait", "bad"),
                ("--lock-file",),
                ("--lock-label",),
                ("--manager-image",),
            )
            for args in invalid_cases:
                with self.subTest(args=args):
                    res = self._run(tmp, "--lock-file", str(lock), *args)
                    self.assertEqual(res.returncode, 2, res.stderr)
                    self.assertFalse(log.exists())
                    self.assertFalse(lock.exists())

    def test_sigkill_run_locked_wrapper_protects_live_child_until_exit(self):
        import signal

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lock, ready, release = root / "maint.lock", root / "child.ready", root / "child.release"
            protected, acquired, err_path = root / "child.ok", root / "waiter.ok", root / "waiter.err"
            self._write_mock_docker(tmp)
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"])
            child_cmd = (
                f'echo "$$" > "{ready}"; while [ ! -f "{release}" ]; do sleep 0.02; done; '
                f'test -f "{lock}/meta" && : > "{protected}"'
            )
            wrapper = subprocess.Popen(
                ["bash", str(self.SWITCH), "--lock-file", str(lock), "--lock-label", "killed-wrapper",
                 "--run-locked", "--", "bash", "-c", child_cmd],
                cwd=tmp, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            )
            child_pid, waiter, err_f = None, None, None
            try:
                self._wait_for_path(ready)
                self._wait_for_path(lock / "child_pid")
                child_pid = int(ready.read_text(encoding="utf-8").strip())
                self.assertEqual(int((lock / "child_pid").read_text(encoding="utf-8").strip()), child_pid)

                # Abruptly SIGKILL the outer --run-locked shell while its child stays alive.
                wrapper.kill()
                wrapper.wait(timeout=5)

                fast_res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
                self.assertNotEqual(fast_res.returncode, 0)
                self.assertIn("timed out", fast_res.stderr)
                self.assertNotIn("reclaimed", fast_res.stderr)
                self.assertTrue((lock / "meta").is_file())

                err_f = err_path.open("w", encoding="utf-8")
                waiter = subprocess.Popen(
                    ["bash", str(self.SWITCH), "--lock-file", str(lock), "--lock-wait", "10",
                     "--lock-label", "post-kill-waiter", "--run-locked", "--", "bash", "-c", f': > "{acquired}"'],
                    cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=err_f, text=True,
                )
                self._wait_for_stderr_text(err_path, "waiting for maintenance lock")
                self.assertFalse(acquired.exists())
                self.assertTrue((lock / "meta").is_file())

                release.write_text("go\n", encoding="utf-8")
                waiter_out, _ = waiter.communicate(timeout=10)
            finally:
                release.write_text("go\n", encoding="utf-8")
                if wrapper.poll() is None:
                    wrapper.kill()
                    wrapper.wait(timeout=5)
                if waiter is not None and waiter.poll() is None:
                    waiter.kill()
                    waiter.communicate(timeout=5)
                if err_f is not None:
                    err_f.close()
                if child_pid is not None:
                    try:
                        os.kill(child_pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass

            waiter_err = err_path.read_text(encoding="utf-8")
            self.assertEqual(waiter.returncode, 0, waiter_err + waiter_out)
            self.assertTrue(protected.is_file(), "lock was reclaimed before orphaned child exited")
            self.assertTrue(acquired.is_file())
            self.assertIn("reclaimed stale maintenance lock", waiter_err)
            self.assertFalse(lock.exists())

    def test_expired_reclaim_guard_concurrent_waiters_never_double_reclaim(self):
        import socket
        import time

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            lock, guard, trace = root / "maint.lock", root / "maint.lock.reclaim.d", root / "race.trace"
            self._write_mock_docker(tmp)
            dead_proc = subprocess.Popen(["true"])
            dead_proc.wait()

            lock.mkdir()
            (lock / "meta").write_text(
                f"pid={dead_proc.pid}\nhost={socket.gethostname()}\nuser=ops\nop=hub-switch\nlabel=stale\ntoken=tok\n",
                encoding="utf-8",
            )
            guard.mkdir()
            guard_ino = guard.stat().st_ino
            # 1. Fresh .reclaim.d must never be moved, stolen, or polluted with nested directories.
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertEqual(guard.stat().st_ino, guard_ino)
            self.assertEqual(list(guard.iterdir()), [])
            self.assertTrue((lock / "meta").is_file())

            # 2. Expired .reclaim.d with an active fresh takeover latch must yield without touching .reclaim.d.
            old_ts = time.time() - 60
            os.utime(guard, (old_ts, old_ts))
            fresh_tk = root / "maint.lock.reclaim.d.takeover.999999.d"
            fresh_tk.mkdir()
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertEqual(guard.stat().st_ino, guard_ino)
            self.assertEqual(list(guard.iterdir()), [])
            self.assertTrue(fresh_tk.is_dir())
            fresh_tk.rmdir()

            # 3. Expired takeover latch + expired .reclaim.d with 4 concurrent waiters: single reclaim, zero residue.
            stale_tk = root / "maint.lock.reclaim.d.takeover.0.d"
            stale_tk.mkdir()
            os.utime(stale_tk, (old_ts, old_ts))

            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"])
            procs = [
                subprocess.Popen(
                    ["bash", str(self.SWITCH), "--lock-file", str(lock), "--lock-wait", "15",
                     "--lock-label", f"guard-racer-{idx}", "--run-locked", "--",
                     "bash", "-c", f'echo start:{idx} >> "{trace}"; sleep 0.15; echo end:{idx} >> "{trace}"'],
                    cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                )
                for idx in (1, 2, 3, 4)
            ]
            try:
                outputs = [p.communicate(timeout=15) for p in procs]
            finally:
                for p in procs:
                    if p.poll() is None:
                        p.kill()
                        p.communicate(timeout=5)

            reclaims = sum(1 for _, err in outputs if "reclaimed stale maintenance lock" in err)
            for p, (out, err) in zip(procs, outputs):
                self.assertEqual(p.returncode, 0, err + out)
            self.assertEqual(reclaims, 1, f"expected single reclamation across 4 racers, got {reclaims}")

            events = trace.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(events), 8, events)
            for i in range(0, 8, 2):
                kind, wid = events[i].split(":", 1)
                self.assertEqual((kind, events[i + 1]), ("start", f"end:{wid}"), events)
            self.assertEqual(list(root.glob("maint.lock*")), [])


if __name__ == "__main__":
    unittest.main()
