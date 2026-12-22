from __future__ import annotations

import hashlib
import json
from pathlib import Path
import sys
import tempfile
import unittest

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


if __name__ == "__main__":
    unittest.main()
