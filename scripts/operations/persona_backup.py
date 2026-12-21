#!/usr/bin/env python3
"""Scheduled, incremental backups of a Persona hub with restic (docs/operations/hub-backup.md).

Subcommands:

  init [--offsite]     create the restic repository, or the off-site copy of it, once
  run [--dry-run]      hourly: both databases and the runtime files into the repository
  dr-daily             daily: a `personad dr backup` archive for the quarantined restore path
  prune                apply the retention policy and drop data no snapshot uses
  copy-offsite         copy new snapshots to the S3-compatible repository, then apply the same retention there
  daily                dr-daily, prune and copy-offsite in turn
  check [--offsite]    read back a sample of the repository's data, then of the off-site copy (--offsite: only the copy)
  drill [...]          restore the latest snapshots into scratch space and check them (--offsite: from the copy)
  status [--json]      the last results; exits 1 when the hourly backup is stale or failing

restic does the deduplication, compression, encryption and retention. This script decides what goes in, keeps the
commands consistent, serializes them with a lock and records their results. It never prints a password, a key or a
database URL.
"""
from __future__ import annotations

import argparse
import contextlib
import datetime
import errno
import fcntl
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from fnmatch import fnmatchcase
from pathlib import Path
from typing import NamedTuple
from urllib.parse import parse_qs, parse_qsl, unquote, urlencode, urlsplit, urlunsplit

DEFAULT_CONFIG = "~/.config/persona-backup/config.json"
MIN_RESTIC = (0, 17)  # --stdin-from-command
DB_TAG, FILES_TAG, DR_TAG = "persona-db", "persona-files", "persona-dr"
DR_ARCHIVE_NAME = "persona-dr.psdr"
DEFAULT_RETENTION = {"hourly": 24, "daily": 14, "weekly": 8, "monthly": 6}
DEFAULT_DR_RETENTION = {"daily": 7, "weekly": 4}
RESTIC_PARTIAL = 3  # restic backup: the snapshot was made, but some source files could not be read


class Skip(NamedTuple):
    """A registered runtime path this backup leaves out, relative to its root (the runtime home or a knowledge base)."""

    path: str
    reason: str
    scope: str = "runtime"


KEEP = "keep"
REBUILT = "rebuilt, installed again or fetched again"
PROCESS = "a lock, socket, process record or unfinished write"
LOGS = "diagnostics with their own rotation"
EARLIER = "an earlier backup, snapshot, preimage or replay recording with its own retention"
DEVICE = "belongs to the computer that runs it; a replacement signs in, pairs or starts it again"
NODE_WORK = "Agent work on that computer; its repositories and the hub's records hold the result"
QUEUE = "a Node queue that must never be replayed over newer state"
PRIVACY = "deleted once the minutes are written, so no backup may keep it (docs/assistant/meeting-minutes.md)"

# Every path registered in RUNTIME_PATH_SPECS (server/internal/update/webdev.py), by purpose key: KEEP, or the Skip
# that leaves it out. Anything not skipped is backed up, including paths nobody registered, so a forgotten
# registration costs space, never data. test_persona_backup.py keeps this table in step with the registry: a new
# registered path fails that test until it is classified here.
CLASSIFICATION: dict[str, object] = {
    # Configuration, keys and owner data.
    "hub_config": KEEP,
    "hub_secret_key": KEEP,
    "previous_secret_key": KEEP,
    "pending_secret_key": KEEP,
    "hub_tls": KEEP,
    "docker_db_password": KEEP,
    "machines_kept": KEEP,
    "apns_config": KEEP,
    "apns_key": KEEP,
    "legacy_tailcat_hub_key": KEEP,
    "legacy_handles_key": KEEP,
    "legacy_devices": KEEP,
    "legacy_phone_tools": KEEP,
    "legacy_mail_accounts": KEEP,
    "local_managers": KEEP,
    "assistant_workspace": KEEP,
    "manager_assistant_workspace": KEEP,
    "assistant_tracks": KEEP,
    "manager_tracks": KEEP,
    "assistant_settings": KEEP,
    "assistant_hooks": KEEP,
    "node_mcp": KEEP,
    "personas": KEEP,
    "assistant_profiles": KEEP,
    "extensions": KEEP,
    "legacy_extensions": KEEP,
    "user_skills": KEEP,
    "extension_skills": KEEP,
    "knowledge_base": KEEP,
    "uploads": KEEP,
    "published_artifacts": KEEP,
    "health_workspace": KEEP,
    "manager_health_workspace": KEEP,
    # The owner's own settings for the hub machine's Node: small, and not rebuilt from anywhere.
    "node_agent_rules": KEEP,
    "node_agent_mcp_policy": KEEP,
    "node_sandbox_switch": KEEP,
    "node_blocked_dirs": KEEP,
    "node_blocked_sessions": KEEP,
    "node_net_expose": KEEP,
    "claude_desktop_presets": KEEP,
    "todo_bindings": KEEP,
    "agy_hooks_opt_out": KEEP,
    "cursor_hooks_opt_out": KEEP,
    "phone_screen": KEEP,
    "node_daemons": KEEP,
    "managed_agents": KEEP,
    "node_signing": KEEP,
    # A push relay on the hub machine cannot be set up again without them.
    "relay_config": KEEP,
    "relay_secret": KEEP,
    "relay_tunnel_token": KEEP,
    # Programs, caches and generated files.
    "active_web": Skip("web/", REBUILT),
    "installed_program_directory": Skip("bin/", REBUILT),
    "previous_web": Skip("web.prev/", REBUILT),
    "deployed_web_previous": Skip("web.old/", REBUILT),
    "client_apps": Skip("apps/", REBUILT),
    "dependencies": Skip("deps/", REBUILT),
    "release_artifacts": Skip("releases/", REBUILT),
    "docker_other": Skip("docker/*", REBUILT),
    "runtime_cache": Skip("cache/", REBUILT),
    "extension_cache": Skip("extensions/cache/", REBUILT),
    "legacy_extension_cache": Skip("plugins/cache/", REBUILT),
    "health_catalog": Skip("health-assets/catalog/", REBUILT),
    "manager_health_catalog": Skip("managers/*/health-assets/catalog/", REBUILT),
    "manager_cache": Skip("managers/*/cache/", REBUILT),
    "manager_extension_cache": Skip("managers/*/extensions/cache/", REBUILT),
    "manager_legacy_extension_cache": Skip("managers/*/plugins/cache/", REBUILT),
    "node_runtime_packages": Skip("runtime-packages/", REBUILT),
    "assistant_bin": Skip("assistant-bin/", REBUILT),
    "assistant_bins": Skip("assistant-bins/", REBUILT),
    "generated_launcher_settings": Skip("launcher-settings/", REBUILT),
    "agent_plugin": Skip("agent-plugin/", REBUILT),
    "node_mcp_allow_config": Skip("mcp-allow-*.json", REBUILT),
    "agent_claude_hooks": Skip("claude-hooks/", REBUILT),
    "agent_claude_settings": Skip("claude-settings.json", REBUILT),
    "claude_live_replies": Skip("claude-live-replies/", REBUILT),
    "claude_code_plugin": Skip("claude-code-plugin/", REBUILT),
    "claude_plugin_installation": Skip("claude-plugin.*", REBUILT),
    "codex_app_history": Skip("codex-app-history/", REBUILT),
    "task_instructions": Skip("task-instructions/", REBUILT),
    "mail_downloads": Skip("attachments/mail/", REBUILT),
    "lark_read_exports": Skip("lark-read/", REBUILT),
    "knowledge_search_index": Skip(".search/", REBUILT, "knowledge"),
    # Locks, sockets, process records and unfinished writes.
    "extension_run": Skip("extensions/run/", PROCESS),
    "legacy_extension_run": Skip("plugins/run/", PROCESS),
    "manager_extension_run": Skip("managers/*/extensions/run/", PROCESS),
    "manager_legacy_extension_run": Skip("managers/*/plugins/run/", PROCESS),
    "manager_config_staging": Skip("managers/*/manager.json.tmp-*", PROCESS),
    "manager_config_lock": Skip("managers/*/.lock", PROCESS),
    "manager_update_lock": Skip("managers/*/.manager-update.lock", PROCESS),
    "manager_worker_lock": Skip("managers/*/update/development-manager/run.lock", PROCESS),
    "manager_worker_retry": Skip("managers/*/update/development-manager/retry.json", PROCESS),
    "manager_workers": Skip("managers/*/update/development-manager/worker-*", PROCESS),
    "terminal_uploads": Skip("uploads/terminal/", PROCESS),
    "runtime_processes": Skip("run/", PROCESS),
    "sockets": Skip("*.sock", PROCESS),
    "locks": Skip("*.lock", PROCESS),
    "run_markers": Skip("*.run", PROCESS),
    "node_attach": Skip("node-attach.*", PROCESS),
    "runtime_pipe": Skip("runtime.pipe", PROCESS),
    "runtime_pipe_staging": Skip("runtime.pipe.tmp-*", PROCESS),
    "hub_config_staging": Skip("hub.json.tmp-*", PROCESS),
    "container_config_staging": Skip("hub.json.new", PROCESS),
    "portable_backup_staging": Skip(".persona-backup-stage-*/", PROCESS),
    "portable_backup_publication": Skip(".persona-backup-publish-*", PROCESS),
    "node_package_publication": Skip(".node-packages.*/", PROCESS),
    "deployed_web_staging": Skip("web.new/", PROCESS),
    "knowledge_lock": Skip(".lock", PROCESS, "knowledge"),
    # Diagnostics.
    "manager_logs": Skip("managers/*/manager.log*", LOGS),
    "runtime_logs": Skip("logs/", LOGS),
    "service_logs": Skip("*.log", LOGS),
    "rotated_logs": Skip("*.log.*", LOGS),
    "deployed_commit_log": Skip("deployed-commits.txt", LOGS),
    "outbound_compose_telemetry": Skip("outbound_compose.jsonl*", LOGS, "knowledge"),
    "outbound_doc_write_ledger": Skip("outbound_doc_writes.jsonl*", LOGS, "knowledge"),
    # Earlier copies: the backup's own history replaces them.
    "hub_update_files": Skip("update/", EARLIER),
    "controlled_upgrade": Skip("controlled-upgrade/", EARLIER),
    "manager_update_transactions": Skip("managers/*/.manager-updates/", EARLIER),
    "manager_controlled_upgrade": Skip("managers/*/controlled-upgrade/", EARLIER),
    "prior_backups": Skip("backups/", EARLIER),
    "hub_config_backups": Skip("hub.json.bak-*", EARLIER),
    "machines_kept_preimages": Skip("hub.json.machines-kept-*", EARLIER),
    "migrated_devices": Skip("devices.json.migrated", EARLIER),
    "migrated_phone_tools": Skip("phone_tools.json.migrated", EARLIER),
    "migrated_mail_accounts": Skip("mail_accounts.json.migrated", EARLIER),
    "portable_restore_preimage": Skip(".persona-backup-previous-*/", EARLIER),
    "legacy_node_sessions": Skip("sessions.json", EARLIER),
    "migrated_node_sessions": Skip("sessions.json.migrated", EARLIER),
    "mac_service_migration_backup": Skip("migration-backup/", EARLIER),
    "memory_merge": Skip("memory-merge/", EARLIER),
    "memory_dream": Skip("memory-dream/", EARLIER),
    "meeting_tapes": Skip("meeting-tapes/", EARLIER),
    # Identity, sign-ins and runtime state of the computer itself.
    "node_machine_uid": Skip("machine-uid", DEVICE),
    "node_tailcat_key": Skip("tailcat.json", DEVICE),
    "link_files": Skip("link.*", DEVICE),
    "link_service": Skip("link-service.*", DEVICE),
    "link_tls": Skip("link-tls/", DEVICE),
    "link_scheduled_task": Skip("persona-link-task.xml", DEVICE),
    "node_switch": Skip("node-switch.*", DEVICE),
    "node_phone_pairings": Skip("iphone/", DEVICE),
    "node_agy_profiles": Skip("agy-profiles/", DEVICE),
    "node_agy_usage_dirs": Skip("agy-usage/", DEVICE),
    "node_model_settings_key": Skip("model-settings.key", DEVICE),
    "node_plugins": Skip("node-plugins/", DEVICE),
    "node_usage": Skip("usage/", DEVICE),
    "node_sandbox_status": Skip("agent-sandbox-status.json", DEVICE),
    "node_fold_grants": Skip("fold-grants.json", DEVICE),
    "codex_start": Skip("codex-start-*/", DEVICE),
    "desktop_seen": Skip("desktop-seen.json", DEVICE),
    "agy_proxy": Skip("agy-proxy", DEVICE),
    "t3code_waiting": Skip("t3code-waiting.json", DEVICE),
    "kiro_runtime": Skip("kiro-runtime/", DEVICE),
    "traex_runtime": Skip("traex/", DEVICE),
    "browser_downloads": Skip("browser-downloads/", DEVICE),
    # Agent work and Node queues.
    "task_workspaces": Skip("task-workspaces/", NODE_WORK),
    "task_work_stores": Skip("task-workspaces/stores/", NODE_WORK),
    "repository_mirrors": Skip("repos/", NODE_WORK),
    "node_worktrees": Skip("worktrees/", NODE_WORK),
    "node_space_work": Skip("space-work/", NODE_WORK),
    "node_scratch": Skip("scratch/", NODE_WORK),
    "guest_meetings": Skip("guest-meeting/", NODE_WORK),
    "start_requests": Skip("start-requests/", QUEUE),
    "finished_terminal_tails": Skip("finished-terminal-tails/", QUEUE),
    "worker_report_outbox": Skip("report-outbox/", QUEUE),
    "node_spool": Skip("node-spool.jsonl*", QUEUE),
    "node_owner_lines": Skip("owner-lines.json*", QUEUE),
    # Privacy.
    "meeting_audio": Skip("recordings/*/attachments/audio/", PRIVACY, "knowledge"),
}


class BackupError(Exception):
    """A failure with a message that is safe to print and record."""


# ---------------------------------------------------------------------------------------------------------------------
# Configuration


class Offsite(NamedTuple):
    repository: str
    options: tuple[str, ...]
    env: dict[str, str]
    password_file: Path


class Config(NamedTuple):
    path: Path
    repository: str
    password_file: Path
    restic: str
    host: str
    persona_home: Path
    personad: str
    pg_dump: str
    pg_restore: str
    dr_key_file: Path | None
    offsite_env_file: Path | None
    retention: dict[str, int]
    dr_retention: dict[str, int]
    check_subset: str
    stale_after_hours: float
    state_dir: Path
    extra_paths: tuple[Path, ...]
    lock_wait_minutes: float


def expand(value: str) -> Path:
    return Path(os.path.expandvars(os.path.expanduser(value)))


def program(value: str) -> str:
    """A program named in the configuration: a path (expanded) or a bare name looked up on PATH."""
    return str(expand(value)) if "/" in value or value.startswith("~") else value


def require_private(path: Path, what: str) -> None:
    """Refuse a secret file that is missing, not a regular file, or readable by anyone but its owner."""
    try:
        info = path.lstat()
    except FileNotFoundError:
        raise BackupError(f"{what} {path} does not exist") from None
    if not stat.S_ISREG(info.st_mode):
        raise BackupError(f"{what} {path} is not a regular file")
    if info.st_mode & 0o077:
        raise BackupError(f"{what} {path} is readable by others; chmod 600 it")


def retention_policy(raw: object, default: dict[str, int], what: str) -> dict[str, int]:
    if raw is None:
        return dict(default)
    if not isinstance(raw, dict) or not raw:
        raise BackupError(f"{what} must be an object such as {json.dumps(default)}")
    policy = {}
    for key, value in raw.items():
        if key not in ("last", "hourly", "daily", "weekly", "monthly", "yearly"):
            raise BackupError(f"{what} has an unknown period {key!r}")
        if not isinstance(value, int) or isinstance(value, bool) or value < 1:
            raise BackupError(f"{what}.{key} must be a positive whole number")
        policy[key] = value
    return policy


def load_config(path: Path) -> Config:
    require_private(path, "the configuration")
    try:
        raw = json.loads(path.read_text())
    except (OSError, ValueError) as exc:
        raise BackupError(f"cannot read the configuration {path}: {exc}") from None
    if not isinstance(raw, dict):
        raise BackupError("the configuration must be a JSON object")
    for key in ("repository", "password_file"):
        if not isinstance(raw.get(key), str) or not raw[key]:
            raise BackupError(f"the configuration needs {key!r}")
    home = expand(raw.get("persona_home") or os.environ.get("PERSONA_HOME") or "~/.persona")
    dr_key = raw.get("dr_key_file")
    offsite = raw.get("offsite_env_file")
    extra = raw.get("extra_paths") or []
    if not isinstance(extra, list) or not all(isinstance(p, str) and p for p in extra):
        raise BackupError("extra_paths must be a list of paths")
    cfg = Config(
        path=path,
        repository=raw["repository"],
        password_file=expand(raw["password_file"]),
        restic=program(raw.get("restic") or "restic"),
        host=raw.get("host") or "persona-hub",
        persona_home=home,
        personad=program(raw["personad"]) if raw.get("personad") else str(home / "bin" / "personad"),
        pg_dump=program(raw.get("pg_dump") or "pg_dump"),
        pg_restore=program(raw.get("pg_restore") or "pg_restore"),
        dr_key_file=expand(dr_key) if dr_key else None,
        offsite_env_file=expand(offsite) if offsite else None,
        retention=retention_policy(raw.get("retention"), DEFAULT_RETENTION, "retention"),
        dr_retention=retention_policy(raw.get("dr_retention"), DEFAULT_DR_RETENTION, "dr_retention"),
        check_subset=str(raw.get("check_read_data_subset") or "5%"),
        stale_after_hours=float(raw.get("stale_after_hours") or 3),
        state_dir=expand(raw.get("state_dir") or "~/.local/state/persona-backup"),
        extra_paths=tuple(expand(p) for p in extra),
        lock_wait_minutes=float(raw.get("lock_wait_minutes") or 90),
    )
    if not re.fullmatch(r"[A-Za-z0-9._-]+", cfg.host):
        raise BackupError("host must be letters, digits, dots, dashes or underscores")
    if not re.fullmatch(r"\d+(\.\d+)?%|\d+/\d+|\d+[KMGT]?", cfg.check_subset):
        raise BackupError("check_read_data_subset must look like 5%, 1/12 or 2G")
    require_private(cfg.password_file, "the repository password file")
    return cfg


def parse_env_file(path: Path) -> dict[str, str]:
    """KEY=value lines; blank lines and # comments are ignored; values may be wrapped in single or double quotes."""
    values = {}
    for number, line in enumerate(path.read_text().splitlines(), 1):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export "):].lstrip()
        key, sep, value = line.partition("=")
        key = key.strip()
        if not sep or not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key):
            raise BackupError(f"{path} line {number} is not KEY=value")
        value = value.strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "'\"":
            value = value[1:-1]
        values[key] = value
    return values


def load_offsite(cfg: Config) -> Offsite | None:
    """The S3-compatible copy, or None when it is not configured (no file named, or the file sets no endpoint)."""
    if cfg.offsite_env_file is None or not cfg.offsite_env_file.exists():
        return None
    require_private(cfg.offsite_env_file, "the off-site settings file")
    values = parse_env_file(cfg.offsite_env_file)
    endpoint = values.get("S3_ENDPOINT", "").strip()
    if not endpoint:
        return None
    missing = [k for k in ("S3_BUCKET", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY") if not values.get(k)]
    if missing:
        raise BackupError(f"the off-site settings file sets S3_ENDPOINT but not {', '.join(missing)}")
    if not re.match(r"https?://", endpoint):
        raise BackupError("S3_ENDPOINT must start with https:// (or http:// for a local test server)")
    bucket = values["S3_BUCKET"].strip("/")
    prefix = values.get("S3_PREFIX", "").strip("/")
    repository = f"s3:{endpoint.rstrip('/')}/{bucket}" + (f"/{prefix}" if prefix else "")
    options = []
    if values.get("S3_REGION"):
        options += ["-o", f"s3.region={values['S3_REGION']}"]
    if values.get("S3_BUCKET_LOOKUP"):
        options += ["-o", f"s3.bucket-lookup={values['S3_BUCKET_LOOKUP']}"]
    password_file = expand(values["RESTIC_PASSWORD_FILE"]) if values.get("RESTIC_PASSWORD_FILE") else cfg.password_file
    require_private(password_file, "the off-site repository password file")
    env = {k: values[k] for k in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN") if values.get(k)}
    return Offsite(repository, tuple(options), env, password_file)


# ---------------------------------------------------------------------------------------------------------------------
# What goes in


def read_json(path: Path) -> dict | None:
    try:
        data = json.loads(path.read_text())
    except FileNotFoundError:
        return None
    except (OSError, ValueError) as exc:
        raise BackupError(f"cannot read {path.name}: {exc}") from None
    if not isinstance(data, dict):
        raise BackupError(f"{path.name} is not a JSON object")
    return data


def manager_config(home: Path) -> dict:
    return read_json(home / "managers" / "assistant" / "manager.json") or {}


def knowledge_roots(home: Path) -> list[Path]:
    """The built-in manager's knowledge base: manager.json's kb_dir (relative to the manager's directory), else data/."""
    kb_dir = manager_config(home).get("kb_dir")
    if isinstance(kb_dir, str) and kb_dir:
        root = Path(os.path.expanduser(kb_dir))
        if not root.is_absolute():
            root = home / "managers" / "assistant" / root
        return [root]
    return [home / "data"]


def with_database(url: str, name: str) -> str:
    parts = urlsplit(url)
    if parts.scheme not in ("postgres", "postgresql") or not name:
        raise BackupError("the hub database URL is not a postgres:// URL")
    query = urlencode([(k, v) for k, v in parse_qsl(parts.query, keep_blank_values=True) if k not in ("dbname", "database")])
    return urlunsplit((parts.scheme, parts.netloc, "/" + name, query, parts.fragment))


def database_name(url: str) -> str:
    parts = urlsplit(url)
    query = parse_qs(parts.query)
    for key in ("dbname", "database"):
        if query.get(key):
            return query[key][0]
    return unquote(parts.path.lstrip("/"))


def database_targets(home: Path) -> list[tuple[str, str]]:
    """The hub's and the built-in manager's database URLs, resolved as `personad backup` resolves them
    (Discover in server/internal/operations/backup/discover.go): PERSONA_DATABASE_URL or hub.json's database_url for
    the hub; manager.json's database_url, else its database_name (default `<hub database>_manager`) on the hub's
    server. Independently hosted managers are out of scope, as there."""
    hub = read_json(home / "hub.json")
    if hub is None:
        raise BackupError(f"{home / 'hub.json'} does not exist")
    if (hub.get("assistant") or {}).get("external"):
        raise BackupError("the built-in manager is hosted elsewhere; this backup covers only a built-in manager")
    hub_url = os.environ.get("PERSONA_DATABASE_URL") or hub.get("database_url") or ""
    if not hub_url:
        raise BackupError("hub.json has no database_url")
    own = manager_config(home)
    manager_url = own.get("database_url") or ""
    if not manager_url:
        name = own.get("database_name") or database_name(hub_url) + "_manager"
        manager_url = with_database(hub_url, name)
    if database_name(manager_url) == database_name(hub_url) and urlsplit(manager_url).netloc == urlsplit(hub_url).netloc:
        raise BackupError("the hub and the built-in manager share one database; finish the manager's move first")
    return [("hub", hub_url), ("manager", manager_url)]


PG_QUERY_ENV = {
    "sslmode": "PGSSLMODE",
    "sslrootcert": "PGSSLROOTCERT",
    "sslcert": "PGSSLCERT",
    "sslkey": "PGSSLKEY",
    "connect_timeout": "PGCONNECT_TIMEOUT",
    "application_name": "PGAPPNAME",
    "options": "PGOPTIONS",
}


def pgpass_escape(value: str) -> str:
    return value.replace("\\", "\\\\").replace(":", "\\:")


def postgres_env(url: str, private_dir: Path) -> dict[str, str]:
    """libpq settings for one database. The password goes into a 0600 password file inside private_dir, never into
    an argument or an environment variable."""
    parts = urlsplit(url)
    if parts.scheme not in ("postgres", "postgresql"):
        raise BackupError("a database URL is not a postgres:// URL")
    if "," in (parts.netloc.rpartition("@")[2]):
        raise BackupError("a database URL with several hosts is not supported; set PERSONA_DATABASE_URL to one host")
    query = parse_qs(parts.query)
    host = query.get("host", [parts.hostname or ""])[0]
    try:
        port = str(parts.port or query.get("port", ["5432"])[0])
    except ValueError:
        raise BackupError("a database URL has an invalid port") from None
    user = unquote(parts.username or query.get("user", [""])[0])
    password = unquote(parts.password or query.get("password", [""])[0])
    env = {"PGHOST": host or "localhost", "PGPORT": port, "PGDATABASE": database_name(url)}
    if user:
        env["PGUSER"] = user
    for key, name in PG_QUERY_ENV.items():
        if query.get(key):
            env[name] = query[key][0]
    passfile = private_dir / f"pgpass-{env['PGDATABASE']}"
    fd = os.open(passfile, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as handle:
        if password:
            handle.write(":".join(pgpass_escape(v) for v in ("*", "*", "*", user or "*", password)) + "\n")
    env["PGPASSFILE"] = str(passfile)
    return env


def skip_specs() -> list[Skip]:
    return [v for v in CLASSIFICATION.values() if isinstance(v, Skip)]


def exclude_patterns(home: Path, kb_roots: list[Path]) -> list[str]:
    """restic --exclude-file lines: every skipped path anchored at its root."""
    lines = []
    for spec in skip_specs():
        roots = [home] if spec.scope == "runtime" else kb_roots
        for root in roots:
            lines.append(str(root / spec.path.rstrip("/")))
    # A kept file that a skipped glob also matches is taken back in (restic applies "!" lines after the others).
    lines += ["!" + str(home / kept) for kept in KEPT_UNDER_SKIPPED_GLOBS]
    return lines


# Registered paths kept although a skipped glob matches them. test_persona_backup.py derives this list from the
# registry and checks that no kept path lies inside a skipped directory, where a "!" line could not take it back.
KEPT_UNDER_SKIPPED_GLOBS = ("docker/db-password",)


def glob_matches(pattern: str, path: str) -> bool:
    """Whether a registry glob matches a registry path component by component (an asterisk stays in one component)."""
    pattern_parts, path_parts = pattern.rstrip("/").split("/"), path.rstrip("/").split("/")
    return len(pattern_parts) == len(path_parts) and all(fnmatchcase(a, b) for a, b in zip(path_parts, pattern_parts))


def backup_paths(cfg: Config) -> list[Path]:
    paths = [cfg.persona_home]
    for root in knowledge_roots(cfg.persona_home) + list(cfg.extra_paths):
        if not is_within(root, cfg.persona_home) and root.exists() and root not in paths:
            paths.append(root)
    return paths


def is_within(child: Path, parent: Path) -> bool:
    try:
        child.resolve().relative_to(parent.resolve())
        return True
    except ValueError:
        return False


# ---------------------------------------------------------------------------------------------------------------------
# Running restic


class Runner:
    """Runs restic against one repository with its password file and, for S3, its credentials and options."""

    def __init__(self, cfg: Config, offsite: Offsite | None = None):
        self.cfg = cfg
        self.offsite = offsite
        self.secrets = [v for v in (offsite.env.values() if offsite else ()) if len(v) >= 6]

    def env(self, extra: dict[str, str] | None = None) -> dict[str, str]:
        env = {k: v for k, v in os.environ.items() if not k.startswith(("RESTIC_", "AWS_"))}
        if self.offsite:
            env.update(self.offsite.env)
            env["RESTIC_REPOSITORY"] = self.offsite.repository
            env["RESTIC_PASSWORD_FILE"] = str(self.offsite.password_file)
        else:
            env["RESTIC_REPOSITORY"] = self.cfg.repository
            env["RESTIC_PASSWORD_FILE"] = str(self.cfg.password_file)
        env.update(extra or {})
        return env

    def args(self, *rest: str) -> list[str]:
        options = list(self.offsite.options) if self.offsite else []
        return [self.cfg.restic, *options, *rest]

    def redact(self, text: str) -> str:
        for secret in self.secrets:
            text = text.replace(secret, "<redacted>")
        return text

    def run(self, *rest: str, extra_env: dict[str, str] | None = None, capture: bool = True,
            ok: tuple[int, ...] = (0,)) -> subprocess.CompletedProcess:
        proc = subprocess.run(self.args(*rest), env=self.env(extra_env), text=True,
                              stdout=subprocess.PIPE if capture else None,
                              stderr=subprocess.PIPE if capture else None)
        if proc.returncode not in ok:
            detail = self.redact((proc.stderr or "").strip())[-800:]
            raise BackupError(f"restic {rest[0]} exited {proc.returncode}" + (f": {detail}" if detail else ""))
        return proc


def restic_version(cfg: Config) -> tuple[int, int, int]:
    try:
        out = subprocess.run([cfg.restic, "version"], text=True, capture_output=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError) as exc:
        raise BackupError(f"cannot run restic ({cfg.restic}): {exc}") from None
    match = re.search(r"restic (\d+)\.(\d+)\.(\d+)", out)
    if not match:
        raise BackupError("cannot tell the restic version")
    version = tuple(int(x) for x in match.groups())
    if version[:2] < MIN_RESTIC:
        raise BackupError(f"restic {'.'.join(map(str, version))} is too old; {MIN_RESTIC[0]}.{MIN_RESTIC[1]} or newer is needed")
    return version  # type: ignore[return-value]


def summary_of(stdout: str) -> dict:
    """The summary line of `restic backup --json`, reduced to its counts."""
    for line in reversed((stdout or "").splitlines()):
        try:
            data = json.loads(line)
        except ValueError:
            continue
        if isinstance(data, dict) and data.get("message_type") == "summary":
            keys = ("snapshot_id", "files_new", "files_changed", "files_unmodified", "data_added",
                    "data_added_packed", "total_files_processed", "total_bytes_processed", "total_duration")
            return {k: data[k] for k in keys if k in data}
    return {}


def forget_args(policy: dict[str, int]) -> list[str]:
    args = []
    for period, count in policy.items():
        args += [f"--keep-{period}", str(count)]
    return args


# ---------------------------------------------------------------------------------------------------------------------
# State: one lock and one status file


@contextlib.contextmanager
def command_lock(cfg: Config, name: str):
    cfg.state_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd = os.open(cfg.state_dir / "lock", os.O_RDWR | os.O_CREAT, 0o600)
    deadline = time.monotonic() + cfg.lock_wait_minutes * 60
    told = False
    try:
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except OSError as exc:
                if exc.errno not in (errno.EAGAIN, errno.EACCES):
                    raise
                if time.monotonic() > deadline:
                    raise BackupError(f"another persona-backup command held the lock for {cfg.lock_wait_minutes:g} minutes") from None
                if not told:
                    print(f"{name}: waiting for another persona-backup command to finish", flush=True)
                    told = True
                time.sleep(5)
        yield
    finally:
        os.close(fd)


def utc_now() -> str:
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def read_status(cfg: Config) -> dict:
    try:
        data = json.loads((cfg.state_dir / "status.json").read_text())
        return data if isinstance(data, dict) else {}
    except (OSError, ValueError):
        return {}


def write_status(cfg: Config, status: dict) -> None:
    cfg.state_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd, tmp = tempfile.mkstemp(dir=cfg.state_dir, prefix=".status-")
    with os.fdopen(fd, "w") as handle:
        json.dump(status, handle, indent=2, sort_keys=True)
        handle.write("\n")
    os.replace(tmp, cfg.state_dir / "status.json")


def record(cfg: Config, command: str, started: float, error: str | None, details: dict | None = None,
           skipped: bool = False) -> None:
    status = read_status(cfg)
    entry = status.get(command) if isinstance(status.get(command), dict) else {}
    now = utc_now()
    entry["last_end"] = now
    entry["last_seconds"] = round(time.monotonic() - started, 1)
    if skipped:
        entry["last_result"] = "skipped"
    elif error:
        entry["last_result"] = "failed"
        entry["last_failure"] = now
        entry["last_error"] = error[-800:]
        entry["consecutive_failures"] = int(entry.get("consecutive_failures") or 0) + 1
    else:
        entry["last_result"] = "ok"
        entry["last_success"] = now
        entry["consecutive_failures"] = 0
    if details is not None:
        entry["details"] = details
    status[command] = entry
    write_status(cfg, status)


def recorded(name: str):
    """Run a subcommand under the lock and record its result; return its exit code."""

    def wrap(fn):
        def run(cfg: Config, args: argparse.Namespace) -> int:
            started = time.monotonic()
            with command_lock(cfg, name):
                try:
                    details = fn(cfg, args)
                except BackupError as exc:
                    print(f"{name}: failed: {exc}", file=sys.stderr, flush=True)
                    record(cfg, name, started, str(exc))
                    return 1
                skipped = isinstance(details, dict) and details.pop("_skipped", False)
                record(cfg, name, started, None, details if isinstance(details, dict) else None, skipped=bool(skipped))
            print(f"{name}: {'skipped' if skipped else 'ok'} in {time.monotonic() - started:.0f}s", flush=True)
            return 0

        run.__name__ = fn.__name__
        return run

    return wrap


# ---------------------------------------------------------------------------------------------------------------------
# Subcommands


def cmd_init(cfg: Config, args: argparse.Namespace) -> int:
    restic_version(cfg)
    if args.offsite:
        offsite = load_offsite(cfg)
        if offsite is None:
            raise BackupError("the off-site copy is not configured (offsite_env_file with S3_ENDPOINT)")
        Runner(cfg, offsite).run("init", "--from-repo", cfg.repository, "--from-password-file", str(cfg.password_file),
                                 "--copy-chunker-params", capture=False)
    else:
        Runner(cfg).run("init", capture=False)
    return 0


def cmd_run(cfg: Config, args: argparse.Namespace) -> int:
    if not args.dry_run:
        return run_backup(cfg, args)
    for part, url in database_targets(cfg.persona_home):
        print(f"database {part}: {database_name(url)}")
    for path in backup_paths(cfg):
        print(f"files: {path}")
    print(f"excluded patterns: {len(exclude_patterns(cfg.persona_home, knowledge_roots(cfg.persona_home)))}")
    return 0


@recorded("run")
def run_backup(cfg: Config, args: argparse.Namespace) -> dict:
    targets = database_targets(cfg.persona_home)
    paths = backup_paths(cfg)
    patterns = exclude_patterns(cfg.persona_home, knowledge_roots(cfg.persona_home))
    restic_version(cfg)
    runner = Runner(cfg)
    details: dict[str, dict] = {}
    errors = []
    with tempfile.TemporaryDirectory(prefix="run-", dir=private_dir(cfg)) as tmp:
        for part, url in targets:
            try:
                env = postgres_env(url, Path(tmp))
                proc = runner.run(
                    "backup", "--json", "--host", cfg.host, "--tag", DB_TAG, "--tag", part, "--retry-lock", "30m",
                    "--stdin-from-command", "--stdin-filename", f"{part}.pgdump", "--",
                    cfg.pg_dump, "--format=custom", "--compress=0", "--no-owner", "--no-acl", "--no-password",
                    extra_env=env)
                details[part] = summary_of(proc.stdout)
                print(f"run: database {part}: {human(details[part].get('total_bytes_processed'))} dumped, "
                      f"{human(details[part].get('data_added'))} new", flush=True)
            except BackupError as exc:
                errors.append(f"database {part}: {exc}")
        exclude_file = Path(tmp) / "exclude"
        exclude_file.write_text("\n".join(patterns) + "\n")
        try:
            proc = runner.run("backup", "--json", "--host", cfg.host, "--tag", FILES_TAG, "--retry-lock", "30m",
                              "--exclude-file", str(exclude_file), *map(str, paths), ok=(0, RESTIC_PARTIAL))
            details["files"] = summary_of(proc.stdout)
            if proc.returncode == RESTIC_PARTIAL:
                details["files"]["unreadable_files"] = True
                print("run: files: some files could not be read (they changed or vanished during the backup); "
                      "the snapshot was made", flush=True)
            print(f"run: files: {details['files'].get('total_files_processed', '?')} files, "
                  f"{human(details['files'].get('data_added'))} new", flush=True)
        except BackupError as exc:
            errors.append(f"files: {exc}")
    if errors:
        raise BackupError("; ".join(errors))
    return details


def private_dir(cfg: Config) -> Path:
    path = cfg.state_dir / "tmp"
    path.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(path, 0o700)
    return path


def human(value: object) -> str:
    if not isinstance(value, (int, float)):
        return "?"
    size = float(value)
    for unit in ("B", "KiB", "MiB", "GiB", "TiB"):
        if size < 1024 or unit == "TiB":
            return f"{size:.0f} {unit}" if unit == "B" else f"{size:.1f} {unit}"
        size /= 1024
    return f"{size:.1f} TiB"


@recorded("dr-daily")
def cmd_dr_daily(cfg: Config, args: argparse.Namespace) -> dict:
    if cfg.dr_key_file is None:
        raise BackupError("dr_key_file is not configured (create one with `personad dr keygen --output <file>`)")
    require_private(cfg.dr_key_file, "the DR key file")
    restic_version(cfg)
    staging = private_dir(cfg) / "dr"
    shutil.rmtree(staging, ignore_errors=True)
    staging.mkdir(mode=0o700)
    try:
        archive = staging / DR_ARCHIVE_NAME
        proc = subprocess.run([cfg.personad, "dr", "backup", "--home", str(cfg.persona_home), "--output", str(archive),
                               "--key-file", str(cfg.dr_key_file), "--json"], text=True, capture_output=True)
        if proc.returncode != 0:
            raise BackupError(f"personad dr backup exited {proc.returncode}: {(proc.stderr or '').strip()[-800:]}")
        size = archive.stat().st_size
        result = Runner(cfg).run("backup", "--json", "--host", cfg.host, "--tag", DR_TAG, "--retry-lock", "30m",
                                 "--stdin-from-command", "--stdin-filename", DR_ARCHIVE_NAME, "--", "cat", str(archive))
        details = summary_of(result.stdout)
        details["archive_bytes"] = size
        print(f"dr-daily: archive {human(size)}", flush=True)
        return details
    finally:
        shutil.rmtree(staging, ignore_errors=True)


def apply_retention(cfg: Config, runner: Runner) -> dict:
    runner.run("forget", "--host", cfg.host, "--group-by", "host,tags", "--tag", DB_TAG, "--tag", FILES_TAG,
               "--retry-lock", "30m", *forget_args(cfg.retention))
    runner.run("forget", "--host", cfg.host, "--group-by", "host,tags", "--tag", DR_TAG,
               "--retry-lock", "30m", *forget_args(cfg.dr_retention))
    runner.run("prune", "--retry-lock", "30m")
    stats = runner.run("stats", "--mode", "raw-data", "--json", "--retry-lock", "30m")
    try:
        data = json.loads(stats.stdout)
    except ValueError:
        return {}
    return {k: data[k] for k in ("total_size", "total_uncompressed_size", "snapshots_count") if k in data}


@recorded("prune")
def cmd_prune(cfg: Config, args: argparse.Namespace) -> dict:
    restic_version(cfg)
    details = apply_retention(cfg, Runner(cfg))
    print(f"prune: repository {human(details.get('total_size'))} in {details.get('snapshots_count', '?')} snapshots",
          flush=True)
    return details


@recorded("copy-offsite")
def cmd_copy_offsite(cfg: Config, args: argparse.Namespace) -> dict:
    offsite = load_offsite(cfg)
    if offsite is None:
        print("copy-offsite: the off-site copy is not configured", flush=True)
        return {"_skipped": True}
    restic_version(cfg)
    runner = Runner(cfg, offsite)
    runner.run("copy", "--from-repo", cfg.repository, "--from-password-file", str(cfg.password_file),
               "--host", cfg.host, "--retry-lock", "30m")
    details = apply_retention(cfg, runner)
    print(f"copy-offsite: off-site repository {human(details.get('total_size'))} in "
          f"{details.get('snapshots_count', '?')} snapshots", flush=True)
    return details


def cmd_daily(cfg: Config, args: argparse.Namespace) -> int:
    codes = [cmd_dr_daily(cfg, args), cmd_prune(cfg, args), cmd_copy_offsite(cfg, args)]
    return max(codes)


def cmd_check(cfg: Config, args: argparse.Namespace) -> int:
    """The primary repository, then the off-site copy when one is configured; `--offsite` checks only the copy."""
    if args.offsite:
        return check_offsite(cfg, args)
    return max(check_primary(cfg, args), check_offsite(cfg, args))


@recorded("check")
def check_primary(cfg: Config, args: argparse.Namespace) -> dict:
    restic_version(cfg)
    Runner(cfg).run("check", f"--read-data-subset={cfg.check_subset}", "--retry-lock", "30m")
    return {"repository": "primary", "read_data_subset": cfg.check_subset}


@recorded("check-offsite")
def check_offsite(cfg: Config, args: argparse.Namespace) -> dict:
    """Also catches packs that went missing in the bucket (a lifecycle rule, a mistaken delete)."""
    offsite = load_offsite(cfg)
    if offsite is None:
        if args.offsite:
            raise BackupError("the off-site copy is not configured")
        print("check-offsite: the off-site copy is not configured", flush=True)
        return {"_skipped": True}
    restic_version(cfg)
    Runner(cfg, offsite).run("check", f"--read-data-subset={cfg.check_subset}", "--retry-lock", "30m")
    return {"repository": "offsite", "read_data_subset": cfg.check_subset}


@recorded("drill")
def cmd_drill(cfg: Config, args: argparse.Namespace) -> dict:
    restic_version(cfg)
    offsite = load_offsite(cfg) if args.offsite else None
    if args.offsite and offsite is None:
        raise BackupError("the off-site copy is not configured")
    runner = Runner(cfg, offsite)
    details: dict[str, object] = {"repository": "offsite" if offsite else "primary"}
    scratch_parent = expand(args.scratch) if args.scratch else private_dir(cfg)
    scratch_parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    scratch = Path(tempfile.mkdtemp(prefix="drill-", dir=scratch_parent))
    try:
        for part in ("hub", "manager"):
            details[f"{part}_dump_bytes"] = check_dump(cfg, runner, part)
            print(f"drill: database {part}: the latest dump reads back whole ({human(details[f'{part}_dump_bytes'])})",
                  flush=True)
        if not args.no_files:
            need = restore_size(cfg, runner)
            free = shutil.disk_usage(scratch).free
            if free < need * 1.2 + (1 << 30):
                raise BackupError(f"not enough room to restore the files in {scratch_parent}: "
                                  f"{human(need)} needed, {human(free)} free")
            target = scratch / "files"
            runner.run("restore", "latest", "--host", cfg.host, "--tag", FILES_TAG, "--target", str(target),
                       "--verify", "--retry-lock", "30m")
            count, size = 0, 0
            for root, _dirs, files in os.walk(target):
                for name in files:
                    with contextlib.suppress(OSError):
                        size += os.lstat(os.path.join(root, name)).st_size
                        count += 1
            details["files_restored"], details["files_bytes"] = count, size
            print(f"drill: files: {count} files ({human(size)}) restored and verified", flush=True)
            shutil.rmtree(target, ignore_errors=True)
        if args.dr_verify:
            if cfg.dr_key_file is None:
                raise BackupError("dr_key_file is not configured")
            require_private(cfg.dr_key_file, "the DR key file")
            archive = scratch / DR_ARCHIVE_NAME
            with open(os.open(archive, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as out:
                proc = subprocess.run(runner.args("dump", "latest", "--host", cfg.host, "--tag", DR_TAG,
                                                  "/" + DR_ARCHIVE_NAME), env=runner.env(), stdout=out,
                                      stderr=subprocess.PIPE, text=False)
            if proc.returncode != 0:
                raise BackupError(f"restic dump of the DR archive exited {proc.returncode}")
            verify = [cfg.personad, "dr", "verify", "--home", str(cfg.persona_home), "--archive", str(archive),
                      "--key-file", str(cfg.dr_key_file), "--json"]
            if args.record_drill:
                verify += ["--record-drill", "--operator", "persona-backup"]
            result = subprocess.run(verify, text=True, capture_output=True)
            if result.returncode != 0:
                raise BackupError(f"personad dr verify exited {result.returncode}: {(result.stderr or '').strip()[-800:]}")
            details["dr_verify"] = "ok"
            print("drill: personad dr verify passed" + (" and recorded the drill" if args.record_drill else ""), flush=True)
        return details
    finally:
        shutil.rmtree(scratch, ignore_errors=True)


def check_dump(cfg: Config, runner: Runner, part: str) -> int:
    """Stream the latest dump of one database through pg_restore into nothing: every byte is read and decoded."""
    total = 0
    with tempfile.TemporaryFile() as dump_log, tempfile.TemporaryFile() as restore_log:
        dump = subprocess.Popen(runner.args("dump", "latest", "--host", cfg.host, "--tag", f"{DB_TAG},{part}",
                                            f"/{part}.pgdump"), env=runner.env(), stdout=subprocess.PIPE,
                                stderr=dump_log)
        restore = subprocess.Popen([cfg.pg_restore, "--file=/dev/null"], stdin=subprocess.PIPE, stderr=restore_log)
        assert dump.stdout is not None and restore.stdin is not None
        try:
            while True:
                chunk = dump.stdout.read(1 << 20)
                if not chunk:
                    break
                total += len(chunk)
                restore.stdin.write(chunk)
        except BrokenPipeError:
            pass
        finally:
            with contextlib.suppress(BrokenPipeError):
                restore.stdin.close()
            dump.stdout.close()
        dump_rc, restore_rc = dump.wait(), restore.wait()
        dump_log.seek(0)
        restore_log.seek(0)
        dump_err = dump_log.read().decode(errors="replace")
        restore_err = restore_log.read().decode(errors="replace")
    if dump_rc != 0:
        raise BackupError(f"restic dump of the {part} database exited {dump_rc}: {runner.redact(dump_err.strip())[-400:]}")
    if restore_rc != 0:
        raise BackupError(f"pg_restore could not read the {part} dump: {restore_err.strip()[-400:]}")
    if total == 0:
        raise BackupError(f"the latest {part} dump is empty")
    return total


def restore_size(cfg: Config, runner: Runner) -> int:
    proc = runner.run("stats", "latest", "--host", cfg.host, "--tag", FILES_TAG, "--mode", "restore-size", "--json",
                      "--retry-lock", "30m")
    try:
        return int(json.loads(proc.stdout).get("total_size") or 0)
    except (ValueError, TypeError):
        return 0


def cmd_status(cfg: Config, args: argparse.Namespace) -> int:
    status = read_status(cfg)
    problems = status_problems(status, cfg.stale_after_hours, datetime.datetime.now(datetime.timezone.utc))
    if args.json:
        print(json.dumps({"commands": status, "problems": problems}, indent=2, sort_keys=True))
    else:
        for name in ("run", "dr-daily", "prune", "copy-offsite", "check", "check-offsite", "drill"):
            entry = status.get(name) or {}
            line = f"{name}: {entry.get('last_result', 'never run')}"
            if entry.get("last_success"):
                line += f", last success {entry['last_success']}"
            if entry.get("consecutive_failures"):
                line += f", {entry['consecutive_failures']} failures in a row"
            print(line)
        for problem in problems:
            print(f"problem: {problem}")
    return 1 if problems else 0


VERIFYING_COMMANDS = ("check", "check-offsite", "drill")


def status_problems(status: dict, stale_after_hours: float, now: datetime.datetime) -> list[str]:
    problems = []
    run = status.get("run") or {}
    last = run.get("last_success")
    if not last:
        problems.append("the hourly backup has never succeeded")
    else:
        when = datetime.datetime.strptime(last, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc)
        hours = (now - when).total_seconds() / 3600
        if hours > stale_after_hours:
            problems.append(f"the last successful hourly backup was {hours:.1f} hours ago")
    for name, entry in status.items():
        if not isinstance(entry, dict):
            continue
        failures = int(entry.get("consecutive_failures") or 0)
        if failures >= 2:
            problems.append(f"{name} failed {failures} times in a row")
        elif name in VERIFYING_COMMANDS and entry.get("last_result") == "failed":
            # A failed check or drill can mean lost or damaged data, so one failure is enough to report.
            problems.append(f"the last {name} failed: {str(entry.get('last_error') or '')[-300:]}")
    return problems


# ---------------------------------------------------------------------------------------------------------------------


COMMANDS = {
    "init": cmd_init,
    "run": cmd_run,
    "dr-daily": cmd_dr_daily,
    "prune": cmd_prune,
    "copy-offsite": cmd_copy_offsite,
    "daily": cmd_daily,
    "check": cmd_check,
    "drill": cmd_drill,
    "status": cmd_status,
}


def parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(prog="persona-backup", description=__doc__.split("\n\n")[0])
    p.add_argument("--config", default=os.environ.get("PERSONA_BACKUP_CONFIG", DEFAULT_CONFIG),
                   help=f"configuration file (default {DEFAULT_CONFIG})")
    sub = p.add_subparsers(dest="command", required=True)
    sub.add_parser("init", help="create the repository once").add_argument(
        "--offsite", action="store_true", help="create the S3-compatible copy instead, with the same chunking")
    sub.add_parser("run", help="hourly backup").add_argument(
        "--dry-run", action="store_true", help="print what would be backed up (database names, paths) and stop")
    sub.add_parser("dr-daily", help="daily personad dr backup archive")
    sub.add_parser("prune", help="apply the retention policy")
    sub.add_parser("copy-offsite", help="copy snapshots to the S3-compatible repository")
    sub.add_parser("daily", help="dr-daily, prune and copy-offsite")
    sub.add_parser("check", help="read back a sample of the data").add_argument(
        "--offsite", action="store_true", help="check only the S3-compatible copy")
    drill = sub.add_parser("drill", help="restore the latest snapshots into scratch space and check them")
    drill.add_argument("--scratch", help="directory for the temporary restore (default: the state directory)")
    drill.add_argument("--no-files", action="store_true", help="check only the database dumps")
    drill.add_argument("--offsite", action="store_true", help="restore from the S3-compatible copy instead")
    drill.add_argument("--dr-verify", action="store_true",
                       help="also run personad dr verify on the latest DR archive (needs the hub's database server)")
    drill.add_argument("--record-drill", action="store_true",
                       help="with --dr-verify, record the drill so `personad hub doctor` shows its freshness")
    sub.add_parser("status", help="last results").add_argument("--json", action="store_true")
    return p


def main(argv: list[str] | None = None) -> int:
    args = parser().parse_args(argv)
    try:
        cfg = load_config(expand(args.config))
        if args.command == "drill" and args.record_drill and not args.dr_verify:
            raise BackupError("--record-drill needs --dr-verify")
        return COMMANDS[args.command](cfg, args)
    except BackupError as exc:
        print(f"{args.command}: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
