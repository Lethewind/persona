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
                     ("--drain-timeout", "-1"), ("--drain-timeout", "bad")):
            log, _ = self.switch(*args, success=False)
            self.assertFalse(log)


if __name__ == "__main__":
    unittest.main()
