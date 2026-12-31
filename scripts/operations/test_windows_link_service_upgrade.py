from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import random
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import windows_link_service_upgrade as upg


class WindowsLinkServiceUpgradeTests(unittest.TestCase):
    def test_automated_drill_passes_all_scenarios(self) -> None:
        result = upg.run_automated_drill()
        self.assertTrue(result["ok"], json.dumps(result, indent=2))
        scenarios = result["scenarios"]
        self.assertEqual(scenarios["happy_path"]["outcome"], "upgraded")
        self.assertTrue(scenarios["happy_path"]["breakaway_ok"])
        self.assertTrue(scenarios["happy_path"]["node_reconnected"])
        self.assertEqual(scenarios["startup_failure_rollback"]["outcome"], "rolled_back")
        self.assertTrue(scenarios["startup_failure_rollback"]["rollback_verified"])
        self.assertEqual(scenarios["missing_breakaway_rollback"]["outcome"], "rolled_back")
        self.assertEqual(scenarios["reconnect_timeout_rollback"]["outcome"], "rolled_back")
        self.assertEqual(len(scenarios["redline_guards"]["blocked_commands"]), 4)
        self.assertTrue(scenarios["redline_guards"]["c_drive_staging_blocked"])

    def test_dry_run_leaves_target_untouched_and_creates_no_backup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-dry-") as tmp:
            root = Path(tmp)
            target = root / "bin" / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            backup_dir = root / "backups"
            status_path = root / "link.status.json"
            target.parent.mkdir(parents=True)
            old_bytes = upg.build_synthetic_pe(b"live-old", subsystem=upg.PE_SUBSYSTEM_GUI)
            cand_bytes = upg.build_synthetic_pe(b"cand-new", subsystem=upg.PE_SUBSYSTEM_GUI)
            target.write_bytes(old_bytes)
            candidate.write_bytes(cand_bytes)
            status_path.write_text(json.dumps({"state": "connected", "node": "online", "pid": 50}), encoding="utf-8")

            sim = upg.SimulatedServiceController(target, status_path, {})
            report = upg.perform_upgrade(
                target,
                candidate,
                backup_dir,
                status_path,
                sim,
                dry_run=True,
                allow_c_drive_backup=True,
            )
            self.assertEqual(report.outcome, "dry_run_ok")
            self.assertEqual(sim.stop_count, 0)
            self.assertEqual(sim.start_count, 0)
            self.assertFalse(backup_dir.exists())
            self.assertEqual(target.read_bytes(), old_bytes)

    def test_rejects_console_candidate_without_convert_gui(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-subsys-") as tmp:
            root = Path(tmp)
            target = root / "persona-link-service.exe"
            candidate = root / "persona-link.exe"
            target.write_bytes(upg.build_synthetic_pe(b"live-gui", subsystem=upg.PE_SUBSYSTEM_GUI))
            candidate.write_bytes(upg.build_synthetic_pe(b"cand-console", subsystem=upg.PE_SUBSYSTEM_CONSOLE))
            sim = upg.SimulatedServiceController(target, root / "link.status.json", {})
            with self.assertRaisesRegex(upg.UpgradeError, "subsystem"):
                upg.perform_upgrade(
                    target,
                    candidate,
                    root / "backups",
                    root / "link.status.json",
                    sim,
                    allow_c_drive_backup=True,
                )

    def test_rejects_arch_mismatch(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-arch-") as tmp:
            root = Path(tmp)
            target = root / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            target.write_bytes(upg.build_synthetic_pe(b"amd64-live", arch="amd64", subsystem=upg.PE_SUBSYSTEM_GUI))
            candidate.write_bytes(upg.build_synthetic_pe(b"arm64-cand", arch="arm64", subsystem=upg.PE_SUBSYSTEM_GUI))
            sim = upg.SimulatedServiceController(target, root / "link.status.json", {})
            with self.assertRaisesRegex(upg.UpgradeError, "architecture"):
                upg.perform_upgrade(
                    target,
                    candidate,
                    root / "backups",
                    root / "link.status.json",
                    sim,
                    allow_c_drive_backup=True,
                )

    def test_safety_redlines_block_reboot_wsl_c_drive_and_credentials(self) -> None:
        for cmd in (
            ["shutdown", "/r", "/t", "0"],
            ["shutdown.exe", "/s"],
            ["Restart-Computer"],
            ["wsl", "--shutdown"],
            ["wsl.exe", "-t", "Ubuntu"],
            ["wsl.exe", "--terminate", "Ubuntu"],
            ["powershell.exe", "-Command", "wsl --shutdown"],
            ["cmd.exe", "/c", "shutdown /r /t 0"],
        ):
            with self.subTest(cmd=cmd), self.assertRaises(upg.SafetyRedlineError):
                upg.validate_command(cmd)

        # Normal schtasks commands are allowed.
        upg.validate_command(["schtasks", "/Query", "/TN", "Persona Link", "/FO", "CSV", "/NH"])
        upg.validate_command(["schtasks", "/End", "/TN", "Persona Link"])
        upg.validate_command(["schtasks", "/Run", "/TN", "Persona Link"])

        # C: drive backups are refused unless explicitly opted in and strictly small.
        with self.assertRaises(upg.SafetyRedlineError):
            upg.validate_backup_dir_safety(Path("C:\\Users\\example\\.persona\\backups"), 1024, allow_c_drive_backup=False)
        with self.assertRaises(upg.SafetyRedlineError):
            upg.validate_backup_dir_safety(
                Path("C:\\Users\\example\\.persona\\backups"),
                upg.MAX_C_DRIVE_BACKUP_BYTES + 1,
                allow_c_drive_backup=True,
            )

    def test_console_service_target_can_be_repaired_with_convert_gui(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-repair-") as tmp:
            root = Path(tmp)
            target = root / "persona-link-service.exe"
            candidate = root / "persona-link.exe"
            target.write_bytes(upg.build_synthetic_pe(b"broken-cui-service", subsystem=upg.PE_SUBSYSTEM_CONSOLE))
            candidate.write_bytes(upg.build_synthetic_pe(b"new-link", subsystem=upg.PE_SUBSYSTEM_CONSOLE))
            status_path = root / "link.status.json"
            status_path.write_text(json.dumps({
                "state": "connected", "node": "online", "pid": 42,
                "updated_at": "2026-12-31T00:00:00Z",
            }), encoding="utf-8")
            gui_info = upg.convert_console_to_gui_pe(candidate, root / "candidate-gui.exe")
            sim = upg.SimulatedServiceController(target, status_path, {
                gui_info.sha256: {
                    "job_limit_flags": upg.REQUIRED_JOB_LIMIT_FLAGS,
                    "reconnect_after_polls": 1,
                },
            })
            report = upg.perform_upgrade(
                target,
                candidate,
                root / "backups",
                status_path,
                sim,
                convert_gui=True,
                allow_c_drive_backup=True,
            )
            self.assertEqual(report.outcome, "upgraded")
            self.assertEqual(upg.inspect_pe(target).subsystem, upg.PE_SUBSYSTEM_GUI)
        # Non-C: backups within binary cap pass.
        upg.validate_backup_dir_safety(Path("E:\\temp\\persona-backup"), 16 * 1024 * 1024, allow_c_drive_backup=False)

        # Credential files must never be read.
        for secret in ("hub.json", "link.json", "launch.key", "auth.json", "secret.key"):
            with self.subTest(secret=secret), self.assertRaises(upg.SafetyRedlineError):
                upg.read_link_status(Path("/tmp") / secret)

    def test_rollback_failure_is_reported_explicitly(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-rbfail-") as tmp:
            root = Path(tmp)
            target = root / "bin" / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            backup_dir = root / "backups"
            status_path = root / "link.status.json"
            target.parent.mkdir(parents=True)
            old_bytes = upg.build_synthetic_pe(b"old-broken-on-restart", subsystem=upg.PE_SUBSYSTEM_GUI)
            cand_bytes = upg.build_synthetic_pe(b"new-broken", subsystem=upg.PE_SUBSYSTEM_GUI)
            target.write_bytes(old_bytes)
            candidate.write_bytes(cand_bytes)
            old_sha = hashlib.sha256(old_bytes).hexdigest()
            cand_sha = hashlib.sha256(cand_bytes).hexdigest()

            sim = upg.SimulatedServiceController(
                target,
                status_path,
                {
                    old_sha: {"fail_start": True},
                    cand_sha: {"fail_start": True},
                },
            )
            report = upg.perform_upgrade(
                target,
                candidate,
                backup_dir,
                status_path,
                sim,
                allow_c_drive_backup=True,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=1.0,
                poll_interval_s=0.1,
            )
            self.assertEqual(report.outcome, "rollback_failed")
            self.assertTrue(report.rollback_performed)
            self.assertFalse(report.rollback_verified)
            self.assertEqual(report.final_sha256, old_sha)
            self.assertTrue(report.rollback_error)

    def test_rollback_does_not_accept_failed_candidate_stale_status_as_reconnect(self) -> None:
        class RealStopController(upg.SimulatedServiceController):
            """Models WindowsServiceController.stop_task(), which ends the task without rewriting link.status.json."""

            def stop_task(self, task_name: str, timeout_s: float) -> None:
                self.stop_count += 1
                self.running = False

            def start_task(self, task_name: str) -> None:
                super().start_task(task_name)
                if self.running and self._behavior().get("write_connected_on_start"):
                    self.status_path.write_text(
                        json.dumps({
                            "state": "connected",
                            "node": "online",
                            "pid": self.pid,
                            "updated_at": "2026-12-01T00:01:00Z",
                        }),
                        encoding="utf-8",
                    )

        with tempfile.TemporaryDirectory(prefix="win-link-stale-rb-") as tmp:
            root = Path(tmp)
            target = root / "bin" / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            backup_dir = root / "backups"
            status_path = root / "link.status.json"
            target.parent.mkdir(parents=True)
            old_bytes = upg.build_synthetic_pe(b"old-never-reconnects", subsystem=upg.PE_SUBSYSTEM_GUI)
            cand_bytes = upg.build_synthetic_pe(b"cand-no-breakaway", subsystem=upg.PE_SUBSYSTEM_GUI)
            target.write_bytes(old_bytes)
            candidate.write_bytes(cand_bytes)
            status_path.write_text(
                json.dumps({"state": "connected", "node": "online", "pid": 1000, "updated_at": "2026-12-01T00:00:00Z"}),
                encoding="utf-8",
            )
            old_sha = hashlib.sha256(old_bytes).hexdigest()
            cand_sha = hashlib.sha256(cand_bytes).hexdigest()

            sim = RealStopController(
                target,
                status_path,
                {
                    old_sha: {"never_reconnect": True},
                    cand_sha: {
                        "job_limit_flags": upg.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
                        "write_connected_on_start": True,
                    },
                },
            )
            report = upg.perform_upgrade(
                target,
                candidate,
                backup_dir,
                status_path,
                sim,
                allow_c_drive_backup=True,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=0.5,
                poll_interval_s=0.1,
            )
            self.assertEqual(report.outcome, "rollback_failed")
            self.assertTrue(report.rollback_performed)
            self.assertFalse(report.rollback_verified)
            self.assertEqual(report.final_sha256, old_sha)
            self.assertIn("reconnect", report.rollback_error.lower())

            # When the restored binary genuinely reconnects with a new PID/timestamp, rollback still succeeds.
            status_path.write_text(
                json.dumps({"state": "connected", "node": "online", "pid": 1000, "updated_at": "2026-12-01T00:00:00Z"}),
                encoding="utf-8",
            )
            sim_ok = RealStopController(
                target,
                status_path,
                {
                    old_sha: {"reconnect_after_polls": 1},
                    cand_sha: {
                        "job_limit_flags": upg.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
                        "write_connected_on_start": True,
                    },
                },
            )
            ok_report = upg.perform_upgrade(
                target,
                candidate,
                root / "backups-ok",
                status_path,
                sim_ok,
                allow_c_drive_backup=True,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=1.0,
                poll_interval_s=0.1,
            )
            self.assertEqual(ok_report.outcome, "rolled_back")
            self.assertTrue(ok_report.rollback_verified)
            self.assertEqual(ok_report.final_sha256, old_sha)

    def test_manual_rollback_from_journal_restores_verified_backup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-journal-") as tmp:
            root = Path(tmp)
            target = root / "bin" / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            backup_dir = root / "backups"
            status_path = root / "link.status.json"
            target.parent.mkdir(parents=True)
            old_bytes = upg.build_synthetic_pe(b"old-v0", subsystem=upg.PE_SUBSYSTEM_GUI)
            cand_bytes = upg.build_synthetic_pe(b"new-v1", subsystem=upg.PE_SUBSYSTEM_GUI)
            target.write_bytes(old_bytes)
            candidate.write_bytes(cand_bytes)
            old_sha = hashlib.sha256(old_bytes).hexdigest()
            cand_sha = hashlib.sha256(cand_bytes).hexdigest()

            sim = upg.SimulatedServiceController(
                target,
                status_path,
                {
                    old_sha: {"job_limit_flags": upg.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, "reconnect_after_polls": 1},
                    cand_sha: {"job_limit_flags": upg.REQUIRED_JOB_LIMIT_FLAGS, "reconnect_after_polls": 1},
                },
            )
            upgraded = upg.perform_upgrade(
                target,
                candidate,
                backup_dir,
                status_path,
                sim,
                allow_c_drive_backup=True,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=1.0,
                poll_interval_s=0.1,
            )
            self.assertEqual(upgraded.outcome, "upgraded")
            self.assertEqual(upgraded.final_sha256, cand_sha)

            rolled_back = upg.rollback_from_journal(
                Path(upgraded.journal_path),
                status_path,
                sim,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=1.0,
                poll_interval_s=0.1,
            )
            self.assertEqual(rolled_back.outcome, "rolled_back")
            self.assertTrue(rolled_back.rollback_verified)
            self.assertEqual(rolled_back.final_sha256, old_sha)
            self.assertEqual(target.read_bytes(), old_bytes)

    def test_swap_stages_before_retiring_live_binary_and_cleans_stage_files(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-swap-") as tmp:
            root = Path(tmp)
            target = root / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            target.write_bytes(b"live-binary")
            candidate.write_bytes(b"new-binary")

            # 1. Partial copy failure must leave target untouched (never retired) and unlink staged file.
            replace_calls: list[tuple[Path, Path]] = []
            real_replace = os.replace

            def failing_copy(src: Path, dst: Path) -> None:
                Path(dst).write_bytes(b"partial")
                raise OSError("disk full")

            def recording_replace(src: Path, dst: Path) -> None:
                replace_calls.append((Path(src), Path(dst)))
                real_replace(src, dst)

            with (
                mock.patch.object(upg.shutil, "copy2", side_effect=failing_copy),
                mock.patch.object(upg.os, "replace", side_effect=recording_replace),
                self.assertRaises(OSError),
            ):
                upg.swap_binary_with_retire(candidate, target)

            self.assertEqual(replace_calls, [], "live binary must not be retired before staging finishes")
            self.assertEqual(target.read_bytes(), b"live-binary")
            self.assertEqual([p.name for p in root.iterdir() if ".stage-" in p.name or ".retired-" in p.name], [])

            # 2. Failure during final staged->target replace must restore retired live binary and unlink staged file.
            def fail_final_replace(src: Path, dst: Path) -> None:
                if ".stage-" in Path(src).name and Path(dst) == target:
                    raise OSError("rename blocked")
                real_replace(src, dst)

            with (
                mock.patch.object(upg.os, "replace", side_effect=fail_final_replace),
                self.assertRaises(OSError),
            ):
                upg.swap_binary_with_retire(candidate, target)

            self.assertEqual(target.read_bytes(), b"live-binary")
            self.assertEqual([p.name for p in root.iterdir() if ".stage-" in p.name or ".retired-" in p.name], [])

    def test_convert_gui_and_write_journal_clean_tmp_files_on_replace_error(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-tmp-") as tmp:
            root = Path(tmp)
            console = root / "console.exe"
            gui_out = root / "gui.exe"
            journal = root / "upgrade.journal.json"
            console.write_bytes(upg.build_synthetic_pe(b"console", subsystem=upg.PE_SUBSYSTEM_CONSOLE))

            with mock.patch.object(upg.os, "replace", side_effect=OSError("replace denied")):
                with self.assertRaises(OSError):
                    upg.convert_console_to_gui_pe(console, gui_out)
                with self.assertRaises(OSError):
                    upg.write_journal(journal, {"schema": 1})

            self.assertFalse(gui_out.with_name(gui_out.name + ".tmp").exists())
            self.assertFalse(journal.with_name(journal.name + ".tmp").exists())

    def test_status_and_job_limit_parsers_reject_boolean_ints(self) -> None:
        with tempfile.TemporaryDirectory(prefix="win-link-bool-") as tmp:
            root = Path(tmp)
            status_path = root / "link.status.json"
            status_path.write_text(
                json.dumps({"state": "connected", "node": "online", "pid": True, "updated_at": ""}),
                encoding="utf-8",
            )
            snap = upg.read_link_status(status_path)
            self.assertIsNotNone(snap)
            assert snap is not None
            self.assertEqual(snap.pid, 0)

            ctrl = upg.WindowsServiceController(breakaway_probe_cmd=["probe"])
            fake_proc = subprocess.CompletedProcess(["probe"], 0, stdout='{"limit_flags": true}\n', stderr="")
            with mock.patch.object(ctrl, "_run", return_value=fake_proc):
                self.assertIsNone(ctrl.query_job_limit_flags(root / "persona-link-service.exe"))

    def test_safety_redlines_block_windows_qualified_paths_and_alternate_shell_syntax(self) -> None:
        blocked = (
            [r"C:\Windows\System32\shutdown.exe", "/r", "/t", "0"],
            [r"C:\Windows\System32\wsl.exe", "--shutdown"],
            [r"C:\Windows\System32\wsl.exe", "--terminate=Ubuntu"],
            [r"C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe", "-Command", "Restart-Computer -Force"],
            [r"C:\Windows\System32\cmd.exe", "/c", "shutdown /r /t 0"],
            ["cmd.exe", "/c", "shutdown -r -t 0"],
            ["cmd.exe", "/c", "shutdown.exe /s /t 0"],
            ["cmd.exe", "/c", "shutdown /t 0 /r"],
            ["cmd.exe", "/c", "shutdown   /r /t 0"],
            ["powershell.exe", "-Command", "wsl.exe --shutdown"],
            ["powershell.exe", "-Command", "wsl --unregister Ubuntu"],
            ["powershell.exe", "-Command", "wsl.exe -d Ubuntu --terminate Ubuntu"],
            ["powershell.exe", "-Command", r"C:\Windows\System32\shutdown.exe -s -t 0"],
        )
        for cmd in blocked:
            with self.subTest(cmd=cmd), self.assertRaises(upg.SafetyRedlineError):
                upg.validate_command(cmd)

        # Benign Windows-qualified commands and probe shells stay allowed.
        upg.validate_command([r"C:\Windows\System32\schtasks.exe", "/Query", "/TN", "Persona Link", "/FO", "CSV", "/NH"])
        upg.validate_command(["powershell.exe", "-NoProfile", "-Command", "Get-Process persona-link-service"])

        # Extended-length C: paths must still be blocked by the system-drive guard.
        for path_str in (r"\\?\C:\backups\persona", r"\\.\C:\backups\persona", r"\\?\c:"):
            with self.subTest(path=path_str), self.assertRaises(upg.SafetyRedlineError):
                upg.validate_backup_dir_safety(Path(path_str), 1024, allow_c_drive_backup=False)
        upg.validate_backup_dir_safety(Path(r"\\?\D:\backups\persona"), 1024, allow_c_drive_backup=False)

    def test_wait_for_health_polls_breakaway_flags_until_ready_and_fails_on_exit(self) -> None:
        class DelayedBreakawayController(upg.SimulatedServiceController):
            def __init__(self, *args, breakaway_after_polls: int = 3, crash_on_probe: int = 0, **kwargs) -> None:
                super().__init__(*args, **kwargs)
                self.breakaway_after_polls = breakaway_after_polls
                self.crash_on_probe = crash_on_probe
                self.probe_calls = 0

            def start_task(self, task_name: str) -> None:
                super().start_task(task_name)
                self.probe_calls = 0

            def query_job_limit_flags(self, target_exe: Path) -> int | None:
                self.probe_calls += 1
                if self.crash_on_probe and self.probe_calls >= self.crash_on_probe:
                    self.running = False
                    return None
                if self.probe_calls < self.breakaway_after_polls:
                    return None
                return super().query_job_limit_flags(target_exe)

        with tempfile.TemporaryDirectory(prefix="win-link-breakaway-poll-") as tmp:
            root = Path(tmp)
            target = root / "bin" / "persona-link-service.exe"
            candidate = root / "candidate.exe"
            status_path = root / "link.status.json"
            target.parent.mkdir(parents=True)
            old_bytes = upg.build_synthetic_pe(b"old-v0", subsystem=upg.PE_SUBSYSTEM_GUI)
            cand_bytes = upg.build_synthetic_pe(b"new-v1", subsystem=upg.PE_SUBSYSTEM_GUI)
            target.write_bytes(old_bytes)
            candidate.write_bytes(cand_bytes)
            old_sha = hashlib.sha256(old_bytes).hexdigest()
            cand_sha = hashlib.sha256(cand_bytes).hexdigest()

            sim = DelayedBreakawayController(
                target,
                status_path,
                {
                    old_sha: {"job_limit_flags": upg.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, "reconnect_after_polls": 1},
                    cand_sha: {"job_limit_flags": upg.REQUIRED_JOB_LIMIT_FLAGS, "reconnect_after_polls": 1},
                },
                breakaway_after_polls=3,
            )
            report = upg.perform_upgrade(
                target,
                candidate,
                root / "backups",
                status_path,
                sim,
                allow_c_drive_backup=True,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=1.0,
                poll_interval_s=0.1,
            )
            self.assertEqual(report.outcome, "upgraded")
            self.assertTrue(report.breakaway_ok)
            self.assertEqual(report.job_limit_flags, upg.REQUIRED_JOB_LIMIT_FLAGS)
            self.assertEqual(sim.probe_calls, 3)

            # Fast failure if service exits while Job Object setup is still being polled.
            crash_sim = DelayedBreakawayController(
                target,
                status_path,
                {cand_sha: {"job_limit_flags": upg.REQUIRED_JOB_LIMIT_FLAGS}},
                breakaway_after_polls=10,
                crash_on_probe=2,
            )
            crash_sim.running = True
            with self.assertRaisesRegex(upg.UpgradeError, "exited before"):
                upg.wait_for_health_and_reconnect(
                    crash_sim,
                    upg.DEFAULT_TASK_NAME,
                    target,
                    status_path,
                    None,
                    crash_sim.wall_now(),
                    start_timeout_s=5.0,
                    reconnect_timeout_s=5.0,
                    require_breakaway=True,
                    poll_interval_s=0.1,
                )
            self.assertLess(crash_sim.clock, 1.0)

    def test_wait_for_health_seeded_startup_and_breakaway_interleavings(self) -> None:
        class ScheduleController(upg.ServiceController):
            def __init__(self, start_tick: int, flags_schedule: list[int | None], exit_tick: int | None, reconnect_tick: int | None) -> None:
                self.start_tick = start_tick
                self.flags_schedule = flags_schedule
                self.exit_tick = exit_tick
                self.reconnect_tick = reconnect_tick
                self.ticks = 0
                self.clock = 0.0
                self.probes = 0
                self.started = upg.datetime(2026, 12, 1, 0, 0, 0, tzinfo=upg.timezone.utc)

            def is_service_running(self, task_name: str, target_exe: Path) -> bool:
                if self.exit_tick is not None and self.ticks >= self.exit_tick:
                    return False
                return self.ticks >= self.start_tick

            def query_job_limit_flags(self, target_exe: Path) -> int | None:
                idx = min(self.probes, len(self.flags_schedule) - 1)
                self.probes += 1
                return self.flags_schedule[idx]

            def read_status(self, status_path: Path) -> upg.LinkStatusSnapshot | None:
                if self.reconnect_tick is not None and self.ticks >= self.reconnect_tick:
                    return upg.LinkStatusSnapshot(
                        state="connected",
                        node="online",
                        pid=2001,
                        updated_at="2026-12-01T00:00:05Z",
                    )
                return upg.LinkStatusSnapshot(
                    state="connected",
                    node="online",
                    pid=1000,
                    updated_at="2026-12-01T00:00:00Z",
                )

            def now(self) -> float:
                return self.clock

            def wall_now(self) -> upg.datetime:
                return self.started

            def sleep(self, seconds: float) -> None:
                self.ticks += 1
                self.clock += seconds

        rng = random.Random(20261228)
        pre = upg.LinkStatusSnapshot(state="connected", node="online", pid=1000, updated_at="2026-12-01T00:00:00Z")
        for trial in range(80):
            start_tick = rng.randint(0, 6)
            breakaway_delay = rng.randint(0, 6)
            has_good_flags = rng.choice([True, True, False])
            if has_good_flags:
                flags_schedule = [rng.choice([None, upg.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE]) for _ in range(breakaway_delay)]
                flags_schedule.append(upg.REQUIRED_JOB_LIMIT_FLAGS)
            else:
                flags_schedule = [rng.choice([None, upg.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE])]
            exit_tick = rng.choice([None, None, start_tick + rng.randint(1, 5)])
            reconnect_tick = start_tick + breakaway_delay + rng.randint(0, 4)

            start_ticks_budget = 5
            reconnect_ticks_budget = 5
            ctrl = ScheduleController(start_tick, flags_schedule, exit_tick, reconnect_tick)

            ready_tick = start_tick + breakaway_delay
            expected_ok = (
                start_tick <= start_ticks_budget
                and has_good_flags
                and ready_tick <= start_ticks_budget
                and (exit_tick is None or exit_tick > max(ready_tick, reconnect_tick))
                and reconnect_tick <= ready_tick + reconnect_ticks_budget
            )
            if expected_ok:
                flags, reconnected = upg.wait_for_health_and_reconnect(
                    ctrl,
                    upg.DEFAULT_TASK_NAME,
                    Path("persona-link-service.exe"),
                    Path("link.status.json"),
                    pre,
                    ctrl.started,
                    start_timeout_s=float(start_ticks_budget),
                    reconnect_timeout_s=float(reconnect_ticks_budget),
                    require_breakaway=True,
                    poll_interval_s=1.0,
                )
                self.assertEqual(flags, upg.REQUIRED_JOB_LIMIT_FLAGS, f"trial={trial}")
                self.assertTrue(reconnected, f"trial={trial}")
            else:
                with self.assertRaises(upg.UpgradeError, msg=f"trial={trial}"):
                    upg.wait_for_health_and_reconnect(
                        ctrl,
                        upg.DEFAULT_TASK_NAME,
                        Path("persona-link-service.exe"),
                        Path("link.status.json"),
                        pre,
                        ctrl.started,
                        start_timeout_s=float(start_ticks_budget),
                        reconnect_timeout_s=float(reconnect_ticks_budget),
                        require_breakaway=True,
                        poll_interval_s=1.0,
                    )

    def test_manual_rollback_from_journal_rejects_stale_status_written_during_stop(self) -> None:
        class LateWriteStopController(upg.SimulatedServiceController):
            """Models a running service writing a fresh status just before schtasks /End finishes."""

            def stop_task(self, task_name: str, timeout_s: float) -> None:
                self.stop_count += 1
                self.pid += 1
                self.status_path.write_text(
                    json.dumps({
                        "state": "connected",
                        "node": "online",
                        "pid": self.pid,
                        "updated_at": "2026-12-01T00:02:00Z",
                    }),
                    encoding="utf-8",
                )
                self.running = False

        with tempfile.TemporaryDirectory(prefix="win-link-journal-stale-") as tmp:
            root = Path(tmp)
            target = root / "bin" / "persona-link-service.exe"
            backup = root / "backups" / "backup.exe"
            journal = root / "backups" / "upgrade.journal.json"
            status_path = root / "link.status.json"
            target.parent.mkdir(parents=True)
            backup.parent.mkdir(parents=True)
            old_bytes = upg.build_synthetic_pe(b"old-v0", subsystem=upg.PE_SUBSYSTEM_GUI)
            cand_bytes = upg.build_synthetic_pe(b"new-v1", subsystem=upg.PE_SUBSYSTEM_GUI)
            target.write_bytes(cand_bytes)
            backup.write_bytes(old_bytes)
            old_sha = hashlib.sha256(old_bytes).hexdigest()
            journal.write_text(
                json.dumps({
                    "schema": 1,
                    "state": "upgraded",
                    "task_name": upg.DEFAULT_TASK_NAME,
                    "target": str(target),
                    "backup_path": str(backup),
                    "old_sha256": old_sha,
                }),
                encoding="utf-8",
            )
            status_path.write_text(
                json.dumps({"state": "connected", "node": "online", "pid": 1000, "updated_at": "2026-12-01T00:00:00Z"}),
                encoding="utf-8",
            )

            sim = LateWriteStopController(target, status_path, {old_sha: {"never_reconnect": True}})
            report = upg.rollback_from_journal(
                journal,
                status_path,
                sim,
                stop_timeout_s=1.0,
                start_timeout_s=1.0,
                reconnect_timeout_s=0.5,
                poll_interval_s=0.1,
            )
            self.assertEqual(report.outcome, "rollback_failed")
            self.assertFalse(report.rollback_verified)
            self.assertIn("reconnect", report.rollback_error.lower())


if __name__ == "__main__":
    unittest.main()
