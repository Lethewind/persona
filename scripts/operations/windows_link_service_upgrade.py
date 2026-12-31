#!/usr/bin/env python3
"""Safe backup, replacement, health verification, and automatic rollback for persona-link-service.exe.

This tool upgrades the Windows scheduled-task supervisor binary (`persona-link-service.exe`)
without touching Windows system power state, WSL instances, or unrelated files:

1. Validates the candidate PE executable (architecture, size limit, GUI subsystem or optional
   console-to-GUI conversion matching `server/cmd/persona-link/guicopy.go`).
2. Backs up the existing `persona-link-service.exe` and verifies its SHA-256 digest before
   stopping the scheduled task or modifying the installed binary.
3. Stops the `Persona Link` scheduled task, atomically moves the old executable aside, installs
   the new executable, verifies its SHA-256 digest, and restarts the scheduled task.
4. Verifies that the new supervisor starts cleanly, exposes `JOB_OBJECT_LIMIT_BREAKAWAY_OK`
   (`0x0800`) alongside `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` (`0x2000`), and that the node
   automatically reconnects (`link.status.json` reaches `state=connected` and `node=online` with
   a fresh timestamp or PID).
5. Automatically rolls back to the verified backup executable and confirms recovery + node
   reconnection whenever any step fails.

Hard safety invariants enforced in code:
- Never reboots or shuts down Windows.
- Never runs `wsl --shutdown`, `wsl -t`, or `wsl --terminate`.
- Never writes large staging/backup payloads to `C:\\` (enforces size limits and supports placing
  backups/journals on a non-system volume via `--backup-dir`).
- Never reads or prints hub/link/auth credential files.
"""

from __future__ import annotations

import argparse
from dataclasses import asdict, dataclass, field
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import struct
import subprocess
import sys
import tempfile
import time
from typing import Any, Callable, Mapping, Optional, Sequence


PE_MACHINE_AMD64 = 0x8664
PE_MACHINE_ARM64 = 0xAA64
PE_MAGIC_PE32 = 0x010B
PE_MAGIC_PE32PLUS = 0x020B
PE_SUBSYSTEM_GUI = 2
PE_SUBSYSTEM_CONSOLE = 3

JOB_OBJECT_LIMIT_BREAKAWAY_OK = 0x00000800
JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE = 0x00002000
REQUIRED_JOB_LIMIT_FLAGS = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | JOB_OBJECT_LIMIT_BREAKAWAY_OK

# Keep binary and system-drive staging sizes bounded.
MAX_SERVICE_BINARY_BYTES = 64 * 1024 * 1024
MAX_C_DRIVE_BACKUP_BYTES = 32 * 1024 * 1024

DEFAULT_TASK_NAME = "Persona Link"
DEFAULT_STOP_TIMEOUT_S = 15.0
DEFAULT_START_TIMEOUT_S = 30.0
DEFAULT_RECONNECT_TIMEOUT_S = 45.0
DEFAULT_POLL_INTERVAL_S = 0.25

FORBIDDEN_SECRET_NAMES = frozenset({
    "hub.json",
    "link.json",
    "launch.key",
    "auth.json",
    "secret.key",
    "model-settings.key",
})

FORBIDDEN_EXECUTABLES = frozenset({
    "shutdown",
    "shutdown.exe",
    "reboot",
    "restart-computer",
    "stop-computer",
})

FORBIDDEN_WSL_FLAGS = frozenset({
    "--shutdown",
    "-t",
    "--terminate",
    "--unregister",
})

FORBIDDEN_SHELL_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("restart-computer/stop-computer", re.compile(r"\b(?:restart-computer|stop-computer)\b")),
    ("shutdown /r|/s", re.compile(r"\bshutdown(?:\.exe)?['\"]?[^;&|\r\n]*?\s+[/-][rs](?:\s|$|[;&|\"'])")),
    ("wsl lifecycle", re.compile(r"\bwsl(?:\.exe)?['\"]?[^;&|\r\n]*?\s+(?:--shutdown|-t|--terminate|--unregister)(?:[=\s]|$|[;&|\"'])")),
)


class UpgradeError(RuntimeError):
    """Structured upgrade failure with no credential data."""


class SafetyRedlineError(UpgradeError):
    """Raised when an operation violates a hard operational safety invariant."""


@dataclass(frozen=True)
class PEInfo:
    arch: str
    subsystem: int
    size: int
    sha256: str


@dataclass(frozen=True)
class LinkStatusSnapshot:
    state: str
    node: str
    pid: int
    updated_at: str


@dataclass
class UpgradeReport:
    mode: str
    outcome: str
    target: str
    candidate: str
    backup_path: str = ""
    journal_path: str = ""
    old_sha256: str = ""
    candidate_sha256: str = ""
    final_sha256: str = ""
    task_name: str = DEFAULT_TASK_NAME
    job_limit_flags: Optional[int] = None
    breakaway_ok: Optional[bool] = None
    node_reconnected: Optional[bool] = None
    rollback_performed: bool = False
    rollback_verified: Optional[bool] = None
    error: str = ""
    rollback_error: str = ""
    steps: list[str] = field(default_factory=list)


def validate_command(argv: Sequence[str]) -> None:
    """Reject any command that could reboot Windows or shut down/terminate WSL."""
    if not argv:
        raise SafetyRedlineError("Refusing to run an empty command")
    exe = re.split(r"[/\\]", argv[0].strip().strip("\"'"))[-1].lower()
    if not exe:
        raise SafetyRedlineError("Refusing to run an empty command")
    if exe in FORBIDDEN_EXECUTABLES:
        raise SafetyRedlineError(f"Forbidden command blocked by safety guard: {argv[0]}")
    lower_args = [arg.lower() for arg in argv[1:]]
    if exe in {"wsl", "wsl.exe"}:
        for arg in lower_args:
            if arg in FORBIDDEN_WSL_FLAGS or arg.split("=", 1)[0] in FORBIDDEN_WSL_FLAGS:
                raise SafetyRedlineError(f"Forbidden WSL lifecycle command blocked: {' '.join(argv)}")
    if exe in {"powershell", "powershell.exe", "pwsh", "pwsh.exe", "cmd", "cmd.exe"}:
        joined = " ".join(lower_args)
        for label, pattern in FORBIDDEN_SHELL_PATTERNS:
            if pattern.search(joined):
                raise SafetyRedlineError(f"Forbidden shell command blocked by safety guard: {label}")


def is_c_drive_path(path: Path) -> bool:
    """Return True if path resolves to Windows C: drive."""
    normalized = str(path).replace("\\", "/").lower()
    for prefix in ("//?/", "//./"):
        if normalized.startswith(prefix):
            normalized = normalized[len(prefix):]
            break
    if len(normalized) >= 2 and normalized[1] == ":":
        return normalized[0] == "c"
    return normalized.startswith("/mnt/c/") or normalized == "/mnt/c"


def validate_backup_dir_safety(backup_dir: Path, estimated_bytes: int, allow_c_drive_backup: bool = False) -> None:
    """Enforce the limit on large staging files on the system drive."""
    if estimated_bytes < 0 or estimated_bytes > MAX_SERVICE_BINARY_BYTES:
        raise SafetyRedlineError(
            f"Payload size {estimated_bytes} exceeds limit {MAX_SERVICE_BINARY_BYTES} bytes"
        )
    if is_c_drive_path(backup_dir):
        if not allow_c_drive_backup:
            raise SafetyRedlineError(
                f"Backup directory {backup_dir} is on C:; pass a non-C: --backup-dir or --allow-c-drive-backup for small backups"
            )
        if estimated_bytes > MAX_C_DRIVE_BACKUP_BYTES:
            raise SafetyRedlineError(
                f"Refusing to write {estimated_bytes} bytes to C: backup directory (limit {MAX_C_DRIVE_BACKUP_BYTES})"
            )


def sha256_file(path: Path) -> tuple[str, int]:
    digest = hashlib.sha256()
    size = 0
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            size += len(chunk)
            if size > MAX_SERVICE_BINARY_BYTES:
                raise UpgradeError(f"{path} exceeds maximum service binary size ({MAX_SERVICE_BINARY_BYTES} bytes)")
            digest.update(chunk)
    return digest.hexdigest(), size


def inspect_pe(path: Path, expected_arch: Optional[str] = None) -> PEInfo:
    """Validate a Windows PE executable and return architecture, subsystem, size, and SHA-256."""
    if not path.is_file():
        raise UpgradeError(f"Executable does not exist: {path}")
    digest, size = sha256_file(path)
    if size < 0x80:
        raise UpgradeError(f"{path} is too small to be a Windows PE executable")
    with path.open("rb") as stream:
        header = stream.read(min(size, 4096))
    if len(header) < 0x40 or header[:2] != b"MZ":
        raise UpgradeError(f"{path} has no MZ header")
    pe_offset = struct.unpack_from("<I", header, 0x3C)[0]
    opt_offset = pe_offset + 4 + 20
    if pe_offset <= 0 or opt_offset + 70 > len(header):
        with path.open("rb") as stream:
            stream.seek(pe_offset)
            pe_chunk = stream.read(4 + 20 + 70)
        if len(pe_chunk) < 4 + 20 + 70:
            raise UpgradeError(f"{path} has a truncated PE header")
        pe_sig = pe_chunk[:4]
        coff = pe_chunk[4:24]
        opt = pe_chunk[24:94]
    else:
        pe_sig = header[pe_offset:pe_offset + 4]
        coff = header[pe_offset + 4:pe_offset + 24]
        opt = header[opt_offset:opt_offset + 70]
    if pe_sig != b"PE\x00\x00":
        raise UpgradeError(f"{path} has no PE signature")
    machine = struct.unpack_from("<H", coff, 0)[0]
    opt_size = struct.unpack_from("<H", coff, 16)[0]
    if opt_size < 70:
        raise UpgradeError(f"{path} optional header too short ({opt_size} bytes)")
    magic = struct.unpack_from("<H", opt, 0)[0]
    if magic not in (PE_MAGIC_PE32, PE_MAGIC_PE32PLUS):
        raise UpgradeError(f"{path} has unsupported PE optional header magic 0x{magic:x}")
    arch_map = {PE_MACHINE_AMD64: "amd64", PE_MACHINE_ARM64: "arm64"}
    arch = arch_map.get(machine)
    if arch is None:
        raise UpgradeError(f"{path} has unsupported PE machine 0x{machine:x}")
    if expected_arch and arch != expected_arch:
        raise UpgradeError(f"{path} architecture is {arch}, expected {expected_arch}")
    subsystem = struct.unpack_from("<H", opt, 68)[0]
    return PEInfo(arch=arch, subsystem=subsystem, size=size, sha256=digest)


def convert_console_to_gui_pe(src: Path, dst: Path) -> PEInfo:
    """Create a Windows GUI-subsystem copy matching server/cmd/persona-link/guicopy.go."""
    info = inspect_pe(src)
    tmp = dst.with_name(dst.name + ".tmp")
    if info.subsystem == PE_SUBSYSTEM_GUI:
        try:
            shutil.copy2(src, tmp)
            os.replace(tmp, dst)
        except BaseException:
            try:
                tmp.unlink(missing_ok=True)
            except OSError:
                pass
            raise
        return inspect_pe(dst)
    if info.subsystem != PE_SUBSYSTEM_CONSOLE:
        raise UpgradeError(f"{src} subsystem is {info.subsystem}, want GUI (2) or console (3)")
    raw = bytearray(src.read_bytes())
    pe_offset = struct.unpack_from("<I", raw, 0x3C)[0]
    subsys_offset = pe_offset + 4 + 20 + 68
    struct.pack_into("<H", raw, subsys_offset, PE_SUBSYSTEM_GUI)
    try:
        tmp.write_bytes(raw)
        os.replace(tmp, dst)
    except BaseException:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass
        raise
    return inspect_pe(dst)


def read_link_status(status_path: Path) -> Optional[LinkStatusSnapshot]:
    """Read only non-secret status fields from link.status.json."""
    if status_path.name.lower() in FORBIDDEN_SECRET_NAMES:
        raise SafetyRedlineError(f"Refusing to read credential file: {status_path.name}")
    if not status_path.is_file():
        return None
    try:
        data = json.loads(status_path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if not isinstance(data, dict):
        return None
    pid_raw = data.get("pid", 0)
    pid = pid_raw if isinstance(pid_raw, int) and not isinstance(pid_raw, bool) else 0
    return LinkStatusSnapshot(
        state=str(data.get("state", "")),
        node=str(data.get("node", "")),
        pid=pid,
        updated_at=str(data.get("updated_at", "")),
    )


def parse_rfc3339(value: str) -> Optional[datetime]:
    if not value:
        return None
    text = value.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        dt = datetime.fromisoformat(text)
    except ValueError:
        return None
    if dt.tzinfo is None:
        return dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def has_breakaway_flags(limit_flags: Optional[int]) -> bool:
    if limit_flags is None:
        return False
    return (limit_flags & REQUIRED_JOB_LIMIT_FLAGS) == REQUIRED_JOB_LIMIT_FLAGS


class ServiceController:
    """Abstracts Windows scheduled task, process, Job Object, and node status probes for testability."""

    def stop_task(self, task_name: str, timeout_s: float) -> None:
        raise NotImplementedError

    def start_task(self, task_name: str) -> None:
        raise NotImplementedError

    def is_service_running(self, task_name: str, target_exe: Path) -> bool:
        raise NotImplementedError

    def query_job_limit_flags(self, target_exe: Path) -> Optional[int]:
        raise NotImplementedError

    def read_status(self, status_path: Path) -> Optional[LinkStatusSnapshot]:
        return read_link_status(status_path)

    def now(self) -> float:
        return time.monotonic()

    def wall_now(self) -> datetime:
        return datetime.now(timezone.utc)

    def sleep(self, seconds: float) -> None:
        time.sleep(seconds)


class WindowsServiceController(ServiceController):
    """Real Windows Task Scheduler controller guarded by validate_command()."""

    def __init__(self, breakaway_probe_cmd: Optional[Sequence[str]] = None) -> None:
        self.breakaway_probe_cmd = list(breakaway_probe_cmd) if breakaway_probe_cmd else None

    def _run(self, argv: Sequence[str], timeout_s: float = 20.0) -> subprocess.CompletedProcess:
        validate_command(argv)
        return subprocess.run(argv, capture_output=True, text=True, timeout=timeout_s, check=False)

    def stop_task(self, task_name: str, timeout_s: float) -> None:
        self._run(["schtasks", "/End", "/TN", task_name], timeout_s=timeout_s)
        deadline = self.now() + timeout_s
        while self.now() < deadline:
            if not self._task_running(task_name):
                return
            self.sleep(DEFAULT_POLL_INTERVAL_S)
        raise UpgradeError(f"Scheduled task {task_name!r} did not stop within {timeout_s:.1f}s")

    def start_task(self, task_name: str) -> None:
        proc = self._run(["schtasks", "/Run", "/TN", task_name], timeout_s=20.0)
        if proc.returncode != 0:
            detail = (proc.stderr or proc.stdout or "").strip()
            raise UpgradeError(f"schtasks /Run failed (rc={proc.returncode}): {detail}")

    def _task_running(self, task_name: str) -> bool:
        proc = self._run(["schtasks", "/Query", "/TN", task_name, "/FO", "CSV", "/NH"], timeout_s=15.0)
        if proc.returncode != 0:
            return False
        text = (proc.stdout or "").lower()
        return "running" in text or "\u6b63\u5728\u8fd0\u884c" in text

    def is_service_running(self, task_name: str, target_exe: Path) -> bool:
        return self._task_running(task_name)

    def query_job_limit_flags(self, target_exe: Path) -> Optional[int]:
        if not self.breakaway_probe_cmd:
            return None
        proc = self._run(self.breakaway_probe_cmd, timeout_s=15.0)
        if proc.returncode != 0:
            return None
        raw = (proc.stdout or "").strip()
        try:
            data = json.loads(raw)
            if isinstance(data, dict):
                flags = data.get("limit_flags")
                if isinstance(flags, int) and not isinstance(flags, bool):
                    return flags
        except ValueError:
            pass
        try:
            return int(raw, 0)
        except ValueError:
            return None


def swap_binary_with_retire(src: Path, dst: Path) -> str:
    """Replace dst with src, moving a possibly-busy dst aside first (Windows rename semantics)."""
    retired = dst.with_name(f".{dst.name}.retired-{os.getpid()}-{int(time.time() * 1000)}")
    staged = dst.with_name(f".{dst.name}.stage-{os.getpid()}")
    moved_old = False
    try:
        shutil.copy2(src, staged)
        if dst.exists():
            os.replace(dst, retired)
            moved_old = True
        os.replace(staged, dst)
    except BaseException:
        try:
            staged.unlink(missing_ok=True)
        except OSError:
            pass
        if moved_old and retired.exists() and not dst.exists():
            try:
                os.replace(retired, dst)
            except OSError:
                pass
        raise
    if moved_old:
        try:
            retired.unlink()
        except OSError:
            pass
    actual_sha, _ = sha256_file(dst)
    return actual_sha


def write_journal(journal_path: Path, payload: Mapping[str, Any]) -> None:
    journal_path.parent.mkdir(parents=True, exist_ok=True)
    tmp = journal_path.with_name(journal_path.name + ".tmp")
    try:
        tmp.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        os.replace(tmp, journal_path)
    except BaseException:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass
        raise


def wait_for_health_and_reconnect(
    controller: ServiceController,
    task_name: str,
    target_exe: Path,
    status_path: Path,
    pre_status: Optional[LinkStatusSnapshot],
    started_at: datetime,
    start_timeout_s: float,
    reconnect_timeout_s: float,
    require_breakaway: bool,
    poll_interval_s: float = DEFAULT_POLL_INTERVAL_S,
    prior_statuses: Sequence[Optional[LinkStatusSnapshot]] = (),
) -> tuple[Optional[int], bool]:
    """Wait for service start, optional Job breakaway verification, and node auto-reconnect."""
    start_deadline = controller.now() + start_timeout_s
    while not controller.is_service_running(task_name, target_exe):
        if controller.now() >= start_deadline:
            raise UpgradeError(f"Service did not become running within {start_timeout_s:.1f}s")
        controller.sleep(poll_interval_s)

    limit_flags = controller.query_job_limit_flags(target_exe)
    if require_breakaway:
        while not has_breakaway_flags(limit_flags):
            if controller.now() >= start_deadline:
                rendered = "unknown" if limit_flags is None else f"0x{limit_flags:08x}"
                raise UpgradeError(
                    f"Supervisor Job LimitFlags={rendered} lacks required KILL_ON_JOB_CLOSE|BREAKAWAY_OK (0x{REQUIRED_JOB_LIMIT_FLAGS:08x})"
                )
            controller.sleep(poll_interval_s)
            if not controller.is_service_running(task_name, target_exe):
                raise UpgradeError("Service exited before Job breakaway verification completed")
            limit_flags = controller.query_job_limit_flags(target_exe)

    reconnect_deadline = controller.now() + reconnect_timeout_s
    prior = [s for s in (pre_status, *prior_statuses) if s is not None]
    prior_pids = {s.pid for s in prior if s.pid > 0}
    while True:
        if not controller.is_service_running(task_name, target_exe):
            raise UpgradeError("Service exited before node reconnected")
        st = controller.read_status(status_path)
        if st is not None and st.state == "connected" and st.node == "online" and st not in prior:
            ts = parse_rfc3339(st.updated_at)
            fresh_time = ts is not None and ts >= started_at
            fresh_pid = st.pid > 0 and (not prior_pids or st.pid not in prior_pids)
            if fresh_time or fresh_pid:
                return limit_flags, True
        if controller.now() >= reconnect_deadline:
            raise UpgradeError(
                f"Node did not reconnect (state=connected, node=online) within {reconnect_timeout_s:.1f}s"
            )
        controller.sleep(poll_interval_s)


def perform_upgrade(
    target_exe: Path,
    candidate_exe: Path,
    backup_dir: Path,
    status_path: Path,
    controller: ServiceController,
    *,
    task_name: str = DEFAULT_TASK_NAME,
    expected_arch: Optional[str] = None,
    convert_gui: bool = False,
    dry_run: bool = False,
    allow_c_drive_backup: bool = False,
    require_breakaway: bool = True,
    stop_timeout_s: float = DEFAULT_STOP_TIMEOUT_S,
    start_timeout_s: float = DEFAULT_START_TIMEOUT_S,
    reconnect_timeout_s: float = DEFAULT_RECONNECT_TIMEOUT_S,
    poll_interval_s: float = DEFAULT_POLL_INTERVAL_S,
) -> UpgradeReport:
    """Execute the guarded backup -> swap -> verify -> auto-rollback upgrade workflow."""
    report = UpgradeReport(
        mode="dry_run" if dry_run else "upgrade",
        outcome="failed",
        target=str(target_exe),
        candidate=str(candidate_exe),
        task_name=task_name,
    )

    # 1. Validate target and candidate binaries before touching any service state.
    old_info = inspect_pe(target_exe, expected_arch=expected_arch)
    if old_info.subsystem != PE_SUBSYSTEM_GUI and not (
        convert_gui and old_info.subsystem == PE_SUBSYSTEM_CONSOLE
    ):
        raise UpgradeError(
            f"Current target {target_exe} is not a GUI-subsystem service executable (subsystem={old_info.subsystem})"
            + ("; pass --convert-gui to repair a console-subsystem copy" if convert_gui else "")
        )
    cand_info = inspect_pe(candidate_exe, expected_arch=expected_arch or old_info.arch)
    if cand_info.subsystem != PE_SUBSYSTEM_GUI and not (convert_gui and cand_info.subsystem == PE_SUBSYSTEM_CONSOLE):
        raise UpgradeError(
            f"Candidate {candidate_exe} subsystem is {cand_info.subsystem}, want GUI (2); pass --convert-gui for console persona-link.exe"
        )
    validate_backup_dir_safety(backup_dir, old_info.size + cand_info.size, allow_c_drive_backup=allow_c_drive_backup)

    report.old_sha256 = old_info.sha256
    report.candidate_sha256 = cand_info.sha256
    report.steps.append(f"validated target ({old_info.arch}, sha256={old_info.sha256[:12]}) and candidate ({cand_info.arch}, sha256={cand_info.sha256[:12]})")

    pre_status = controller.read_status(status_path)
    if dry_run:
        report.outcome = "dry_run_ok"
        report.final_sha256 = old_info.sha256
        report.steps.append("dry-run complete: no service stopped and no files modified")
        return report

    # 2. Prepare candidate (GUI conversion if requested) and back up the existing binary first.
    backup_dir.mkdir(parents=True, exist_ok=True)
    stamp = controller.wall_now().strftime("%Y%m%dT%H%M%SZ")
    backup_path = backup_dir / f"persona-link-service.{stamp}.{old_info.sha256[:12]}.bak.exe"
    journal_path = backup_dir / f"persona-link-service.{stamp}.journal.json"
    report.backup_path = str(backup_path)
    report.journal_path = str(journal_path)

    shutil.copy2(target_exe, backup_path)
    backup_sha, _ = sha256_file(backup_path)
    if backup_sha != old_info.sha256:
        raise UpgradeError("Backup verification failed: backup SHA-256 differs from live binary")
    report.steps.append(f"backed up existing executable to {backup_path} (verified sha256={backup_sha[:12]})")

    install_source = candidate_exe
    if convert_gui and cand_info.subsystem == PE_SUBSYSTEM_CONSOLE:
        staged_gui = backup_dir / f"persona-link-service.{stamp}.candidate-gui.exe"
        gui_info = convert_console_to_gui_pe(candidate_exe, staged_gui)
        install_source = staged_gui
        report.candidate_sha256 = gui_info.sha256
        report.steps.append(f"converted console candidate to GUI subsystem (sha256={gui_info.sha256[:12]})")
    elif convert_gui and old_info.subsystem == PE_SUBSYSTEM_CONSOLE:
        report.steps.append("target was a console-subsystem service copy; backed it up before GUI repair")

    journal_data: dict[str, Any] = {
        "schema": 1,
        "state": "backed_up",
        "task_name": task_name,
        "target": str(target_exe),
        "backup_path": str(backup_path),
        "old_sha256": report.old_sha256,
        "candidate_sha256": report.candidate_sha256,
        "created_at": controller.wall_now().isoformat(),
    }
    write_journal(journal_path, journal_data)

    # 3. Stop, swap, restart, and verify health + Job breakaway + node auto-reconnect.
    try:
        controller.stop_task(task_name, stop_timeout_s)
        report.steps.append(f"stopped scheduled task {task_name!r}")

        installed_sha = swap_binary_with_retire(install_source, target_exe)
        if installed_sha != report.candidate_sha256:
            raise UpgradeError(
                f"Installed binary SHA-256 {installed_sha[:12]} does not match candidate {report.candidate_sha256[:12]}"
            )
        journal_data["state"] = "swapped"
        write_journal(journal_path, journal_data)
        report.steps.append(f"replaced {target_exe} (verified sha256={installed_sha[:12]})")

        restarted_at = controller.wall_now()
        controller.start_task(task_name)
        report.steps.append(f"started scheduled task {task_name!r}")

        limit_flags, reconnected = wait_for_health_and_reconnect(
            controller,
            task_name,
            target_exe,
            status_path,
            pre_status,
            restarted_at,
            start_timeout_s,
            reconnect_timeout_s,
            require_breakaway=require_breakaway,
            poll_interval_s=poll_interval_s,
        )
        report.job_limit_flags = limit_flags
        report.breakaway_ok = has_breakaway_flags(limit_flags)
        report.node_reconnected = reconnected
        report.final_sha256 = installed_sha
        report.outcome = "upgraded"
        journal_data["state"] = "upgraded"
        journal_data["job_limit_flags"] = limit_flags
        write_journal(journal_path, journal_data)
        report.steps.append("verified service health, Job BREAKAWAY_OK, and node auto-reconnect")
        return report
    except Exception as exc:
        report.error = str(exc)
        report.rollback_performed = True
        report.steps.append(f"upgrade verification failed ({exc}); starting automatic rollback")

        # 4. Automatic rollback: restore backup binary and verify old service + node auto-reconnect.
        try:
            try:
                controller.stop_task(task_name, stop_timeout_s)
            except Exception:
                # Service may already be stopped after startup failure; continue restoring the backup.
                pass
            restored_sha = swap_binary_with_retire(backup_path, target_exe)
            if restored_sha != report.old_sha256:
                raise UpgradeError(
                    f"Restored binary SHA-256 {restored_sha[:12]} does not match backup {report.old_sha256[:12]}"
                )
            report.final_sha256 = restored_sha
            report.steps.append(f"restored backup executable to {target_exe} (verified sha256={restored_sha[:12]})")

            pre_rollback_status = controller.read_status(status_path)
            rollback_started_at = controller.wall_now()
            controller.start_task(task_name)
            _, reconnected = wait_for_health_and_reconnect(
                controller,
                task_name,
                target_exe,
                status_path,
                pre_rollback_status,
                rollback_started_at,
                start_timeout_s,
                reconnect_timeout_s,
                require_breakaway=False,  # old binary may predate BREAKAWAY_OK
                poll_interval_s=poll_interval_s,
                prior_statuses=(pre_status,),
            )
            report.rollback_verified = reconnected
            report.node_reconnected = reconnected
            report.outcome = "rolled_back"
            journal_data["state"] = "rolled_back"
            journal_data["error"] = report.error
            write_journal(journal_path, journal_data)
            report.steps.append("automatic rollback completed and node reconnection confirmed")
        except Exception as rb_exc:
            report.rollback_verified = False
            report.rollback_error = str(rb_exc)
            report.outcome = "rollback_failed"
            journal_data["state"] = "rollback_failed"
            journal_data["error"] = report.error
            journal_data["rollback_error"] = report.rollback_error
            write_journal(journal_path, journal_data)
            report.steps.append(f"automatic rollback failed: {rb_exc}")
        return report


def build_synthetic_pe(payload: bytes, *, arch: str = "amd64", subsystem: int = PE_SUBSYSTEM_GUI) -> bytes:
    """Build a minimal valid PE header + payload for offline drills and unit tests."""
    pe_offset = 0x80
    machine = PE_MACHINE_AMD64 if arch == "amd64" else PE_MACHINE_ARM64
    buf = bytearray(pe_offset + 4 + 20 + 96)
    buf[0:2] = b"MZ"
    struct.pack_into("<I", buf, 0x3C, pe_offset)
    buf[pe_offset:pe_offset + 4] = b"PE\x00\x00"
    struct.pack_into("<H", buf, pe_offset + 4, machine)
    struct.pack_into("<H", buf, pe_offset + 4 + 16, 96)
    opt_offset = pe_offset + 4 + 20
    struct.pack_into("<H", buf, opt_offset, PE_MAGIC_PE32PLUS)
    struct.pack_into("<H", buf, opt_offset + 68, subsystem)
    return bytes(buf) + payload


class SimulatedServiceController(ServiceController):
    """Deterministic in-memory simulator for automated --drill rehearsals and unit tests."""

    def __init__(
        self,
        target_exe: Path,
        status_path: Path,
        behavior_by_sha: Mapping[str, Mapping[str, Any]],
    ) -> None:
        self.target_exe = target_exe
        self.status_path = status_path
        self.behavior_by_sha = dict(behavior_by_sha)
        self.running = True
        self.pid = 1000
        self.clock = 0.0
        self.current_sha, _ = sha256_file(target_exe)
        self.start_count = 0
        self.stop_count = 0
        self._polls_since_start = 0

    def _behavior(self) -> Mapping[str, Any]:
        return self.behavior_by_sha.get(self.current_sha, {})

    def stop_task(self, task_name: str, timeout_s: float) -> None:
        self.stop_count += 1
        self.running = False
        self.status_path.write_text(
            json.dumps({
                "state": "disconnected",
                "node": "offline",
                "pid": self.pid,
                "updated_at": self.wall_now().isoformat(),
            }),
            encoding="utf-8",
        )

    def start_task(self, task_name: str) -> None:
        self.start_count += 1
        self._polls_since_start = 0
        self.current_sha, _ = sha256_file(self.target_exe)
        beh = self._behavior()
        if beh.get("fail_start"):
            self.running = False
            raise UpgradeError("simulated service failed to start")
        if beh.get("crash_immediately"):
            self.running = False
            return
        self.running = True
        self.pid += 1

    def is_service_running(self, task_name: str, target_exe: Path) -> bool:
        return self.running

    def query_job_limit_flags(self, target_exe: Path) -> Optional[int]:
        if not self.running:
            return None
        return self._behavior().get("job_limit_flags")

    def read_status(self, status_path: Path) -> Optional[LinkStatusSnapshot]:
        beh = self._behavior()
        if self.running and not beh.get("never_reconnect"):
            self._polls_since_start += 1
            reconnect_after = int(beh.get("reconnect_after_polls", 2))
            if self._polls_since_start >= reconnect_after:
                status_path.write_text(
                    json.dumps({
                        "state": "connected",
                        "node": "online",
                        "pid": self.pid,
                        "updated_at": self.wall_now().isoformat(),
                    }),
                    encoding="utf-8",
                )
        return read_link_status(status_path)

    def now(self) -> float:
        return self.clock

    def sleep(self, seconds: float) -> None:
        self.clock += seconds


def run_automated_drill(work_dir: Optional[Path] = None) -> dict[str, Any]:
    """Run an isolated multi-scenario rehearsal without touching any live Windows service."""
    root_ctx: Optional[tempfile.TemporaryDirectory] = None
    if work_dir is not None:
        validate_backup_dir_safety(work_dir, 4 * 1024 * 1024, allow_c_drive_backup=False)
        work_dir.mkdir(parents=True, exist_ok=True)
        root = Path(tempfile.mkdtemp(prefix="persona-link-upgrade-drill-", dir=str(work_dir)))
        cleanup_root = True
    else:
        root_ctx = tempfile.TemporaryDirectory(prefix="persona-link-upgrade-drill-")
        root = Path(root_ctx.name)
        cleanup_root = False

    scenarios: dict[str, Any] = {}
    try:
        old_bytes = build_synthetic_pe(b"old-persona-link-service-v0", subsystem=PE_SUBSYSTEM_GUI)
        old_sha = hashlib.sha256(old_bytes).hexdigest()

        def run_case(name: str, cand_bytes: bytes, cand_behavior: Mapping[str, Any], *, convert_gui: bool = False) -> UpgradeReport:
            case_dir = root / name
            bin_dir = case_dir / "bin"
            backup_dir = case_dir / "backups"
            bin_dir.mkdir(parents=True, exist_ok=True)
            target = bin_dir / "persona-link-service.exe"
            candidate = case_dir / "candidate.exe"
            status_path = case_dir / "link.status.json"
            target.write_bytes(old_bytes)
            candidate.write_bytes(cand_bytes)
            status_path.write_text(
                json.dumps({"state": "connected", "node": "online", "pid": 1000, "updated_at": "2026-12-01T00:00:00Z"}),
                encoding="utf-8",
            )
            effective_cand_sha = hashlib.sha256(cand_bytes).hexdigest()
            if convert_gui:
                tmp_gui = case_dir / "probe-gui.exe"
                effective_cand_sha = convert_console_to_gui_pe(candidate, tmp_gui).sha256
                tmp_gui.unlink()
            sim = SimulatedServiceController(
                target,
                status_path,
                {
                    old_sha: {"job_limit_flags": JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, "reconnect_after_polls": 1},
                    effective_cand_sha: dict(cand_behavior),
                },
            )
            return perform_upgrade(
                target,
                candidate,
                backup_dir,
                status_path,
                sim,
                convert_gui=convert_gui,
                allow_c_drive_backup=True,  # drill temp dir only; the system-drive limit is verified explicitly below
                stop_timeout_s=2.0,
                start_timeout_s=2.0,
                reconnect_timeout_s=2.0,
                poll_interval_s=0.2,
            )

        happy = run_case(
            "happy_path",
            build_synthetic_pe(b"new-persona-link-service-v1", subsystem=PE_SUBSYSTEM_CONSOLE),
            {"job_limit_flags": REQUIRED_JOB_LIMIT_FLAGS, "reconnect_after_polls": 2},
            convert_gui=True,
        )
        scenarios["happy_path"] = asdict(happy)

        startup_fail = run_case(
            "startup_failure_rollback",
            build_synthetic_pe(b"bad-startup-service", subsystem=PE_SUBSYSTEM_GUI),
            {"fail_start": True},
        )
        scenarios["startup_failure_rollback"] = asdict(startup_fail)

        missing_breakaway = run_case(
            "missing_breakaway_rollback",
            build_synthetic_pe(b"no-breakaway-service", subsystem=PE_SUBSYSTEM_GUI),
            {"job_limit_flags": JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, "reconnect_after_polls": 1},
        )
        scenarios["missing_breakaway_rollback"] = asdict(missing_breakaway)

        reconnect_timeout = run_case(
            "reconnect_timeout_rollback",
            build_synthetic_pe(b"offline-node-service", subsystem=PE_SUBSYSTEM_GUI),
            {"job_limit_flags": REQUIRED_JOB_LIMIT_FLAGS, "never_reconnect": True},
        )
        scenarios["reconnect_timeout_rollback"] = asdict(reconnect_timeout)

        # Verify the safety guards block dangerous commands and large system-drive writes.
        blocked_commands: list[str] = []
        for cmd in (
            ["shutdown", "/r", "/t", "0"],
            ["powershell.exe", "-Command", "Restart-Computer -Force"],
            ["wsl.exe", "--shutdown"],
            ["wsl", "-t", "Ubuntu-24.04"],
        ):
            try:
                validate_command(cmd)
                raise AssertionError(f"Expected SafetyRedlineError for {cmd}")
            except SafetyRedlineError:
                blocked_commands.append(" ".join(cmd))

        c_drive_blocked = False
        try:
            validate_backup_dir_safety(Path("C:/temp/persona-backup"), 1024, allow_c_drive_backup=False)
        except SafetyRedlineError:
            c_drive_blocked = True

        scenarios["redline_guards"] = {
            "blocked_commands": blocked_commands,
            "c_drive_staging_blocked": c_drive_blocked,
        }

        all_ok = (
            happy.outcome == "upgraded"
            and happy.breakaway_ok is True
            and happy.node_reconnected is True
            and startup_fail.outcome == "rolled_back"
            and startup_fail.rollback_verified is True
            and startup_fail.final_sha256 == old_sha
            and missing_breakaway.outcome == "rolled_back"
            and missing_breakaway.rollback_verified is True
            and missing_breakaway.final_sha256 == old_sha
            and reconnect_timeout.outcome == "rolled_back"
            and reconnect_timeout.rollback_verified is True
            and reconnect_timeout.final_sha256 == old_sha
            and len(blocked_commands) == 4
            and c_drive_blocked
        )
        return {"ok": all_ok, "scenarios": scenarios}
    finally:
        if cleanup_root:
            shutil.rmtree(root, ignore_errors=True)
        if root_ctx is not None:
            root_ctx.cleanup()


def rollback_from_journal(
    journal_path: Path,
    status_path: Path,
    controller: ServiceController,
    *,
    stop_timeout_s: float = DEFAULT_STOP_TIMEOUT_S,
    start_timeout_s: float = DEFAULT_START_TIMEOUT_S,
    reconnect_timeout_s: float = DEFAULT_RECONNECT_TIMEOUT_S,
    poll_interval_s: float = DEFAULT_POLL_INTERVAL_S,
) -> UpgradeReport:
    """Restore a previously backed-up persona-link-service.exe using its saved upgrade journal."""
    if not journal_path.is_file():
        raise UpgradeError(f"Upgrade journal does not exist: {journal_path}")
    data = json.loads(journal_path.read_text(encoding="utf-8"))
    if not isinstance(data, dict) or data.get("schema") != 1:
        raise UpgradeError(f"Unsupported upgrade journal format: {journal_path}")
    target_exe = Path(str(data.get("target", "")))
    backup_path = Path(str(data.get("backup_path", "")))
    old_sha256 = str(data.get("old_sha256", ""))
    task_name = str(data.get("task_name", DEFAULT_TASK_NAME))
    if not target_exe.name or not backup_path.is_file() or len(old_sha256) != 64:
        raise UpgradeError("Upgrade journal is missing a verified backup binary")
    backup_sha, _ = sha256_file(backup_path)
    if backup_sha != old_sha256:
        raise UpgradeError(
            f"Backup binary SHA-256 {backup_sha[:12]} differs from journal old_sha256 {old_sha256[:12]}"
        )
    report = UpgradeReport(
        mode="rollback",
        outcome="rollback_failed",
        target=str(target_exe),
        candidate=str(backup_path),
        backup_path=str(backup_path),
        journal_path=str(journal_path),
        old_sha256=old_sha256,
        task_name=task_name,
        rollback_performed=True,
    )
    pre_status = controller.read_status(status_path)
    try:
        try:
            controller.stop_task(task_name, stop_timeout_s)
        except Exception:
            pass
        restored_sha = swap_binary_with_retire(backup_path, target_exe)
        if restored_sha != old_sha256:
            raise UpgradeError(f"Restored SHA-256 {restored_sha[:12]} does not match backup {old_sha256[:12]}")
        report.final_sha256 = restored_sha
        post_stop_status = controller.read_status(status_path)
        started_at = controller.wall_now()
        controller.start_task(task_name)
        _, reconnected = wait_for_health_and_reconnect(
            controller,
            task_name,
            target_exe,
            status_path,
            post_stop_status,
            started_at,
            start_timeout_s,
            reconnect_timeout_s,
            require_breakaway=False,
            poll_interval_s=poll_interval_s,
            prior_statuses=(pre_status,),
        )
        report.rollback_verified = reconnected
        report.node_reconnected = reconnected
        report.outcome = "rolled_back"
        data["state"] = "rolled_back_manual"
        write_journal(journal_path, data)
        report.steps.append(f"restored {target_exe} from journal backup and confirmed node reconnection")
    except Exception as exc:
        report.rollback_verified = False
        report.rollback_error = str(exc)
        report.outcome = "rollback_failed"
        report.steps.append(f"manual rollback failed: {exc}")
    return report


def parse_args(argv: Optional[Sequence[str]] = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Safe backup, replacement, health check, and automatic rollback for persona-link-service.exe."
    )
    parser.add_argument("--drill", action="store_true", help="Run isolated multi-scenario upgrade/rollback rehearsal.")
    parser.add_argument("--work-dir", type=Path, help="Isolated scratch root for --drill (use a non-C: volume on Windows).")
    parser.add_argument("--rollback", action="store_true", help="Restore persona-link-service.exe from --journal.")
    parser.add_argument("--journal", type=Path, help="Upgrade journal path written by a previous upgrade attempt.")
    parser.add_argument("--target", type=Path, help="Path to installed persona-link-service.exe.")
    parser.add_argument("--candidate", type=Path, help="Path to candidate persona-link-service.exe or persona-link.exe.")
    parser.add_argument("--backup-dir", type=Path, help="Directory for pre-replacement backup and journal (prefer non-C:).")
    parser.add_argument("--status-file", type=Path, help="Path to link.status.json for reconnect verification.")
    parser.add_argument("--task-name", default=DEFAULT_TASK_NAME, help="Windows scheduled task name.")
    parser.add_argument("--arch", choices=("amd64", "arm64"), help="Expected Windows PE architecture.")
    parser.add_argument("--convert-gui", action="store_true", help="Patch console-subsystem persona-link.exe to GUI subsystem.")
    parser.add_argument("--dry-run", action="store_true", help="Validate files and plan steps without stopping or changing anything.")
    parser.add_argument("--confirm-live", action="store_true", help="Required for live replacement or rollback on a real Windows host.")
    parser.add_argument("--allow-c-drive-backup", action="store_true", help="Permit small backups on C: (under 32 MiB).")
    parser.add_argument("--skip-breakaway-probe", action="store_true", help="Skip live Job Object probe when verified externally.")
    return parser.parse_args(argv)


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = parse_args(argv)
    if args.drill:
        result = run_automated_drill(work_dir=args.work_dir)
        print(json.dumps(result, indent=2, sort_keys=True))
        return 0 if result["ok"] else 1

    if args.rollback:
        if not args.journal:
            raise SystemExit("--rollback requires --journal")
        if not args.confirm_live:
            raise SystemExit("Refusing to roll back a live Windows service without --confirm-live")
        if platform.system().lower() != "windows":
            raise SystemExit("Live rollback can only run on Windows")
        data = json.loads(args.journal.read_text(encoding="utf-8"))
        target_exe = Path(str(data.get("target", "")))
        status_path = args.status_file or (target_exe.parent.parent / "link.status.json")
        report = rollback_from_journal(args.journal, status_path, WindowsServiceController())
        print(json.dumps(asdict(report), indent=2, sort_keys=True))
        return 0 if report.outcome == "rolled_back" else 1

    if not args.target or not args.candidate or not args.backup_dir:
        raise SystemExit("Live or --dry-run mode requires --target, --candidate, and --backup-dir (or use --drill)")
    if not args.dry_run and not args.confirm_live:
        raise SystemExit("Refusing to modify a live Windows service without --confirm-live (use --dry-run or --drill first)")
    if not args.dry_run and platform.system().lower() != "windows":
        raise SystemExit("Live replacement can only run on Windows (use --drill or --dry-run on non-Windows hosts)")

    status_path = args.status_file or (args.target.parent.parent / "link.status.json")
    controller = WindowsServiceController()
    report = perform_upgrade(
        args.target,
        args.candidate,
        args.backup_dir,
        status_path,
        controller,
        task_name=args.task_name,
        expected_arch=args.arch,
        convert_gui=args.convert_gui,
        dry_run=args.dry_run,
        allow_c_drive_backup=args.allow_c_drive_backup,
        require_breakaway=not args.skip_breakaway_probe,
    )
    print(json.dumps(asdict(report), indent=2, sort_keys=True))
    return 0 if report.outcome in ("upgraded", "dry_run_ok") else 1


if __name__ == "__main__":
    raise SystemExit(main())
