"""Private helper for the existing Hub updater. No publication or service installation.

Requests arrive on stdin; credentials and command output never go into the receipt.
Run `python3 webdev.py verify BACKUP` to verify a retained recovery point offline.
"""
from collections import defaultdict
import contextlib
import ctypes
import ctypes.util
import datetime
import errno
import fcntl
from fnmatch import fnmatchcase
import gzip
import hashlib
import json
import os
import posixpath
from pathlib import Path, PurePosixPath
import re
import ntpath
import shutil
import shlex
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
from typing import NamedTuple, Optional
import zlib
from urllib.parse import urlsplit, urlunsplit

OWNER = "persona-web-development-backup-v1"
REPOSITORY = "https://github.com/nwverse/persona.git"
NAME = re.compile(r"snapshot-[0-9]{20}-[a-f0-9]{12}")
PLATFORMS = {"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64"}
# Public Go target components are the only values eligible for progress labels.
GO_TARGET = re.compile(
    r"(aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows)-"
    r"(386|amd64|arm|arm64|loong64|mips|mipsle|mips64|mips64le|ppc64|ppc64le|riscv64|s390x|wasm)"
)
# Automatic adoption must prove ancestry within this bounded history window.
# Older/divergent installations can still explicitly choose a manual update.
HISTORY_LIMIT = 1024
# The pre-build compatibility preview reads only this one small blob from the
# pinned commit. It never checks out or executes target-repository code.
PROTOCOL_PATH = "server/internal/proto/features_protocol.go"
PROTOCOL_READ_TIMEOUT = 10
# Go int is at least 64-bit on the Hub's linux/darwin targets; a larger literal
# would fail JSON decoding into the Go candidate, so it is treated as absent.
PROTOCOL_MAX_VALUE = (1 << 63) - 1
PROTOCOL_FIELDS = (
    ("Protocol", "protocol"),
    ("MinClientProtocol", "min_client_protocol"),
    ("MinAppBuild", "min_app_build"),
)
PROTOCOL_FIELD_KEYS = dict(PROTOCOL_FIELDS)
# A whole declaration line: name = one pure Go integer literal, followed by
# only whitespace and an optional trailing line comment. Anchoring the tail
# rejects expressions such as "2 + 1", "1 << 2" or "2, extra" instead of
# truncating them to their first token.
PROTOCOL_INT_LITERAL = (
    r"(?:0[xX][0-9a-fA-F_]+|0[oO][0-7_]+|0[bB][01_]+|0[0-7_]*|[1-9][0-9_]*)"
)
PROTOCOL_CONST_LINE = re.compile(
    r"^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(" + PROTOCOL_INT_LITERAL + r")"
    r"\s*(?://[^\n]*|/\*.*?\*/)?\s*$"
)
BUILD_PATHS = ("web", "browser-extension", "server", "sdk/go", "integrations", "scripts",
               "schema/extension", "schema/configuration", "spec/fixtures")
PROGRESS_INTERVAL = 0.75


class RuntimePathSpec(NamedTuple):
    path: str
    category: str
    backup: bool
    hub_version_coupled: bool
    purpose_key: str
    purpose: str
    scope: str = "runtime"


BACKUP_POLICY_VERSION = 6
PREVIOUS_WEB = "web.prev/"
# The Hub generates Manager IDs with six hex digits after m-.
MANAGER_ID_SUFFIX = "-m-" + "[0-9a-f]" * 6 + "/"
# Patterns are relative to their scope. A glob matches one component. A
# trailing slash declares a subtree. See docs/operations/runtime-layout.md.
RUNTIME_PATH_SPECS = (
    RuntimePathSpec("web/", "programs", True, True, "active_web", "Active Web override for the installed Hub."),
    RuntimePathSpec("hub.json", "config", True, True, "hub_config", "Hub configuration and credentials used by database and settings migrations."),
    RuntimePathSpec("secret.key", "config", True, True, "hub_secret_key", "Encryption key for secrets in the Hub database dump."),
    RuntimePathSpec("secret.key.prev", "config", True, True, "previous_secret_key", "Fallback keys still needed to open secrets during rotation."),
    RuntimePathSpec("secret.key.next-*", "config", True, True, "pending_secret_key", "Staged key material needed to recover an unfinished key rotation."),
    RuntimePathSpec("tls/", "config", True, True, "hub_tls", "Hub TLS identity and trust material used by paired clients."),
    RuntimePathSpec("docker/db-password", "config", True, True, "docker_db_password", "Password for the managed Postgres cluster, kept with its Hub configuration."),
    RuntimePathSpec("hub.machines_kept/", "state", True, True, "machines_kept", "Retained machine ownership files on older installs. Current ownership is in Postgres."),
    RuntimePathSpec("apns.json", "config", True, True, "apns_config", "Hub configuration for direct Apple push delivery."),
    RuntimePathSpec("apns_key.p8", "config", True, True, "apns_key", "Conventional signing key file for the Hub's direct Apple pushes."),
    RuntimePathSpec("tailcat-hub.json", "config", True, True, "legacy_tailcat_hub_key", "Hub-side tunnel identity that older builds or the Manager file migration may still read."),
    RuntimePathSpec("handles.key", "config", True, True, "legacy_handles_key", "Legacy knowledge-base identity key that can be copied into the built-in Manager."),
    RuntimePathSpec("devices.json", "state", True, True, "legacy_devices", "Device registrations that a Hub may still import into Postgres."),
    RuntimePathSpec("phone_tools.json", "state", True, True, "legacy_phone_tools", "Phone tool declarations that a Hub may still import into Postgres."),
    RuntimePathSpec("mail_accounts.json", "state", True, True, "legacy_mail_accounts", "Legacy mail credentials that a Manager may still import into Postgres."),
    RuntimePathSpec("managers/", "state", True, True, "local_managers", "Local Manager configurations, ownership, upgrade state, and keys paired with their database dumps."),
    RuntimePathSpec("assistant/", "state", True, True, "assistant_workspace", "The built-in Assistant's instructions, skills, and workspace state prepared by the Manager."),
    RuntimePathSpec("assistant" + MANAGER_ID_SUFFIX, "state", True, True, "manager_assistant_workspace", "Assistant workspace for another Manager on this computer."),
    RuntimePathSpec("tracks/", "state", True, True, "assistant_tracks", "Assistant track instructions, history, and files referenced by the Manager."),
    RuntimePathSpec("tracks" + MANAGER_ID_SUFFIX, "state", True, True, "manager_tracks", "Track workspaces for another Manager on this computer."),
    RuntimePathSpec("assistant-settings.json", "config", True, True, "assistant_settings", "Assistant hooks and settings that the installed tooling loads."),
    RuntimePathSpec("assistant-hooks/", "programs", True, True, "assistant_hooks", "Assistant hook plugin used with the saved Assistant configuration."),
    RuntimePathSpec("mcp.json", "config", True, True, "node_mcp", "MCP launch configuration for Assistant tools and the local runtime."),
    RuntimePathSpec("personas/", "state", True, True, "personas", "Custom Persona appearance packages and assets used by the Hub."),
    RuntimePathSpec("profiles/", "state", True, True, "assistant_profiles", "Assistant launcher profiles, stored settings, and session data used by Manager-selected launches."),
    RuntimePathSpec("extensions/", "state", True, True, "extensions", "Installed extensions, their data, and market configuration used by the Manager."),
    RuntimePathSpec("plugins/", "state", True, True, "legacy_extensions", "Former extension location. The Manager may migrate it or keep a compatibility link here."),
    RuntimePathSpec("skills/", "state", True, True, "user_skills", "User skills loaded into Assistant workspaces and referenced by their links."),
    RuntimePathSpec("plugin-skills/", "state", True, True, "extension_skills", "Deployed extension skills used by the Assistant at this version."),
    RuntimePathSpec("data/", "state", True, True, "knowledge_base", "The default knowledge base, including history and attachments referenced by the Manager."),
    RuntimePathSpec("uploads/", "state", True, True, "uploads", "Persisted conversation and task files referenced by Hub or Manager state."),
    RuntimePathSpec("artifacts/", "excluded", False, False, "published_artifacts", "Content-addressed static site blobs for published web pages survive Hub upgrades in place."),
    RuntimePathSpec("extensions/cache/", "excluded", False, False, "extension_cache", "Downloaded extension packages can be fetched again."),
    RuntimePathSpec("extensions/run/", "excluded", False, False, "extension_run", "Extension sockets and work directories are recreated on launch."),
    RuntimePathSpec("plugins/cache/", "excluded", False, False, "legacy_extension_cache", "Download cache at the former extension location."),
    RuntimePathSpec("plugins/run/", "excluded", False, False, "legacy_extension_run", "Transient process directories at the former extension location."),
    RuntimePathSpec("health-assets/catalog/", "excluded", False, False, "health_catalog", "Downloaded public exercise demonstrations survive in place."),
    RuntimePathSpec("managers/*/health-assets/catalog/", "excluded", False, False, "manager_health_catalog", "Downloaded public exercise demonstrations for a local Manager survive in place."),
    RuntimePathSpec("managers/*/cache/", "excluded", False, False, "manager_cache", "Derived images and other rebuildable Manager caches."),
    RuntimePathSpec("managers/*/manager.log*", "excluded", False, False, "manager_logs", "Local Manager service logs are operational diagnostics."),
    RuntimePathSpec("managers/*/manager.json.tmp-*", "excluded", False, False, "manager_config_staging", "An unfinished atomic write of the Manager configuration."),
    RuntimePathSpec("managers/*/.lock", "excluded", False, False, "manager_config_lock", "The Manager configuration lock file on Windows."),
    RuntimePathSpec("managers/*/.manager-update.lock", "excluded", False, False, "manager_update_lock", "Process lock used by the Manager updater."),
    RuntimePathSpec("managers/*/.manager-updates/", "excluded", False, True, "manager_update_transactions", "Independent Manager update transactions and their retained preimages."),
    RuntimePathSpec("managers/*/controlled-upgrade/", "excluded", False, True, "manager_controlled_upgrade", "The Manager's local controlled-upgrade journal and recovery checklist."),
    RuntimePathSpec("managers/*/update/development-manager/run.lock", "excluded", False, False, "manager_worker_lock", "Supervisor process lock for the Manager's development worker."),
    RuntimePathSpec("managers/*/update/development-manager/retry.json", "excluded", False, False, "manager_worker_retry", "Temporary deadline shared by the Manager supervisor and its worker."),
    RuntimePathSpec("managers/*/update/development-manager/worker-*", "excluded", False, False, "manager_workers", "Per-process Manager worker coordination and staging."),
    RuntimePathSpec("managers/*/extensions/cache/", "excluded", False, False, "manager_extension_cache", "Download cache for a local Manager's extensions."),
    RuntimePathSpec("managers/*/extensions/run/", "excluded", False, False, "manager_extension_run", "Local Manager's transient extension process directories."),
    RuntimePathSpec("managers/*/plugins/cache/", "excluded", False, False, "manager_legacy_extension_cache", "Download cache at the local Manager's former extension location."),
    RuntimePathSpec("managers/*/plugins/run/", "excluded", False, False, "manager_legacy_extension_run", "Runtime files at the local Manager's former extension location."),
    RuntimePathSpec("uploads/terminal/", "excluded", False, False, "terminal_uploads", "Short-lived terminal paste files are removed by the Node's upload sweep."),
    RuntimePathSpec(".search/", "excluded", False, False, "knowledge_search_index", "Full-text index can be rebuilt from the knowledge files.", "knowledge"),
    RuntimePathSpec(".lock", "excluded", False, False, "knowledge_lock", "Process lock for the active knowledge-base writer.", "knowledge"),
    RuntimePathSpec("recordings/*/attachments/audio/", "excluded", False, False, "meeting_audio", "Intermediate Hub-transcribed audio is deleted after minutes are written.", "knowledge"),
    RuntimePathSpec("outbound_compose.jsonl*", "excluded", False, False, "outbound_compose_telemetry", "Anonymous rotating outbound composer telemetry log is transient operational diagnostics.", "knowledge"),
    RuntimePathSpec("outbound_doc_writes.jsonl*", "excluded", False, False, "outbound_doc_write_ledger", "Anonymous rotating local doc write ledger for zero-RPC freshness hints is transient operational diagnostics.", "knowledge"),
    RuntimePathSpec("docker/*", "excluded", False, True, "docker_other", "Container setup and upgrade artifacts. Only the declared database password is archived here."),
    RuntimePathSpec("start-requests/", "excluded", False, False, "start_requests", "Node-owned Agent start reservations and receipts survive Hub upgrades in place."),
    RuntimePathSpec("finished-terminal-tails/", "excluded", False, False, "finished_terminal_tails", "Node-local terminal tails saved before reclaiming finished Agent panes."),
    RuntimePathSpec("task-workspaces/", "excluded", False, False, "task_workspaces", "Node-managed worktrees, private Git objects, and task execution state survive a Hub upgrade in place."),
    RuntimePathSpec("task-workspaces/stores/", "excluded", False, False, "task_work_stores", "Node-managed object stores shared by task worktrees survive a Hub upgrade in place."),
    RuntimePathSpec("repos/", "excluded", False, False, "repository_mirrors", "Git mirrors owned and refreshed by the Node independently of the Hub."),
    RuntimePathSpec("runtime-packages/", "excluded", False, False, "node_runtime_packages", "Agent bridge packages installed and managed by the Node."),
    RuntimePathSpec("cache/", "excluded", False, False, "runtime_cache", "Derived images, media, downloads, and package caches can be fetched or rebuilt."),
    RuntimePathSpec("logs/", "excluded", False, False, "runtime_logs", "Local service diagnostics have their own lifecycle."),
    RuntimePathSpec("run/", "excluded", False, False, "runtime_processes", "Runtime sockets and live process coordination, including the atomic runner-root record and its temporary staging files. The record preserves a private runner directory across restarts; it is not portable backup state."),
    RuntimePathSpec("update/", "excluded", False, True, "hub_update_files", "Hub updater staging, journals, and earlier development snapshots."),
    RuntimePathSpec("controlled-upgrade/", "excluded", False, True, "controlled_upgrade", "The installation's controlled-upgrade journal, recovery checklist, and private database backups."),
    RuntimePathSpec("backups/", "excluded", False, False, "prior_backups", "Previous backups and database exports have their own retention."),
    RuntimePathSpec("releases/", "excluded", False, True, "release_artifacts", "Retained release artifacts have their own distribution lifecycle."),
    RuntimePathSpec(PREVIOUS_WEB, "excluded", False, True, "previous_web", "Previous Web override. Only an active Web target or an explicitly configured source here is collected."),
    RuntimePathSpec("web.old/", "excluded", False, True, "deployed_web_previous", "Previous Web bundle left by the deploy script."),
    RuntimePathSpec("web.new/", "excluded", False, True, "deployed_web_staging", "Incoming Web bundle used as deployment staging."),
    RuntimePathSpec("bin/", "excluded", False, True, "installed_program_directory", "Installation directory. Selected programs and matching platform packages have dedicated snapshot artifacts."),
    RuntimePathSpec("apps/", "excluded", False, False, "client_apps", "Client release downloads and caches have their own release versions."),
    RuntimePathSpec("deps/", "excluded", False, False, "dependencies", "Installed or staged tool dependencies can be provisioned again."),
    RuntimePathSpec("*.log", "excluded", False, False, "service_logs", "Top-level service logs are operational diagnostics."),
    RuntimePathSpec("*.log.*", "excluded", False, False, "rotated_logs", "Rotated copies of top-level service logs."),
    RuntimePathSpec("*.sock", "excluded", False, False, "sockets", "Top-level Unix sockets and their filesystem placeholders."),
    RuntimePathSpec("runtime.pipe", "excluded", False, False, "runtime_pipe", "The Windows Node recreates its private runtime pipe discovery record on startup."),
    RuntimePathSpec("runtime.pipe.tmp-*", "excluded", False, False, "runtime_pipe_staging", "Temporary files used to publish the Windows runtime endpoint atomically."),
    RuntimePathSpec("*.lock", "excluded", False, False, "locks", "Top-level process locks belong to the running installation."),
    RuntimePathSpec("*.run", "excluded", False, False, "run_markers", "Top-level running-service markers are local process state."),
    RuntimePathSpec("node-attach.*", "excluded", False, False, "node_attach", "Resident Node's attach socket, locks, and log files."),
    RuntimePathSpec("link.*", "excluded", False, False, "link_files", "Persona Link's separate pairing, routing, status, log, and lock files."),
    RuntimePathSpec("link-service.*", "excluded", False, False, "link_service", "Persona Link Windows supervisor log and lock files."),
    RuntimePathSpec("link-tls/", "excluded", False, False, "link_tls", "Persona Link's passive connection identity is owned by that installation."),
    RuntimePathSpec("persona-link-task.xml", "excluded", False, False, "link_scheduled_task", "Persona Link's Windows service registration."),
    RuntimePathSpec("migration-backup/", "excluded", False, False, "mac_service_migration_backup", "Local backups of legacy macOS LaunchAgents and helper binaries created during SMAppService migration."),
    RuntimePathSpec("node-switch.*", "excluded", False, False, "node_switch", "Local Node service switch lock and retained service preimage."),
    RuntimePathSpec("machine-uid", "excluded", False, False, "node_machine_uid", "Stable machine identity that belongs to the Node."),
    RuntimePathSpec("node-signing.json", "excluded", False, False, "node_signing", "Local Node signing preferences belong to that computer."),
    RuntimePathSpec("cwd-todos.json", "excluded", False, False, "todo_bindings", "Local CLI directory bindings are independent of Hub and Manager upgrades."),
    RuntimePathSpec("report-outbox/", "excluded", False, False, "worker_report_outbox", "Node-local worker report transport; replayed after reconnect and never restored over newer reports."),
    RuntimePathSpec("node-spool.jsonl*", "excluded", False, False, "node_spool", "Resident Node delivery queue is replayed by that Node."),
    RuntimePathSpec("owner-lines.json*", "excluded", False, False, "node_owner_lines", "Node queue of Agent session lines for its Manager and its transcript read positions; replayed by that Node."),
    RuntimePathSpec("node-plugins/", "excluded", False, False, "node_plugins", "Node-side extension programs and local data belong to the computer."),
    RuntimePathSpec("health/", "excluded", False, False, "health_workspace", "Private health workspace on the Node is outside Hub upgrade recovery."),
    RuntimePathSpec("health" + MANAGER_ID_SUFFIX, "excluded", False, False, "manager_health_workspace", "Another Manager's private health workspace on the Node."),
    RuntimePathSpec("usage/", "excluded", False, False, "node_usage", "Local usage measurements belong to the Node and its runtimes."),
    RuntimePathSpec("assistant-bin/", "excluded", False, False, "assistant_bin", "Generated Node launcher shims for the Assistant."),
    RuntimePathSpec("assistant-bins/", "excluded", False, False, "assistant_bins", "Generated per-launcher variants of Assistant shims."),
    RuntimePathSpec("launcher-settings/", "excluded", False, False, "generated_launcher_settings", "Merged launcher settings are regenerated on launch by the Node."),
    RuntimePathSpec("agy-profiles/", "excluded", False, False, "node_agy_profiles", "Private Node Antigravity profiles and OAuth credentials remain local across Hub upgrades."),
    RuntimePathSpec("agy-usage/", "excluded", False, False, "node_agy_usage_dirs", "Node-local usage-only Antigravity directories: links to sign-ins, rebuilt before every quota read."),
    RuntimePathSpec("model-settings.key", "excluded", False, False, "node_model_settings_key", "Node-local signing key for generated launcher settings."),
    RuntimePathSpec("agent-plugin/", "excluded", False, False, "agent_plugin", "Generated Agent skill and hook package belongs to the Node."),
    RuntimePathSpec("agent-rules.md", "excluded", False, False, "node_agent_rules", "Optional instructions for Agent dispatch are configured on the Node."),
    RuntimePathSpec("agent-mcp-policy.json", "excluded", False, False, "node_agent_mcp_policy", "Optional node-local launcher and workspace rules for third-party MCP exposure on new Agent sessions."),
    RuntimePathSpec("mcp-allow-*.json", "excluded", False, False, "node_mcp_allow_config", "Generated 0600 configs containing only explicitly allowed third-party MCP definitions; rebuilt from the CLI registrations and never restored over newer local state."),
    RuntimePathSpec("agent-sandbox.on", "excluded", False, False, "node_sandbox_switch", "Local Agent sandbox opt-in belongs to the computer."),
    RuntimePathSpec("agent-sandbox-status.json", "excluded", False, False, "node_sandbox_status", "Node-local Agent sandbox status for running sessions."),
    RuntimePathSpec("agent-dirs-blocked.json", "excluded", False, False, "node_blocked_dirs", "Local policy for which Agent directories the Node exposes."),
    RuntimePathSpec("fold-grants.json", "excluded", False, False, "node_fold_grants", "Node-local per-session grant cache for non-sensitive folded MCP tool calls."),
    RuntimePathSpec("herdr-sessions-blocked.json", "excluded", False, False, "node_blocked_sessions", "Local policy for which terminal sessions the Node exposes."),
    RuntimePathSpec("net-expose.json", "excluded", False, False, "node_net_expose", "Local policy for which loopback ports the user's other computers may reach through a tunnel."),
    RuntimePathSpec("claude-code-plugin/", "excluded", False, False, "claude_code_plugin", "Persona Link's local Claude Code marketplace and installation."),
    RuntimePathSpec("claude-plugin.*", "excluded", False, False, "claude_plugin_installation", "Persona Link's local plugin settings and install lock."),
    RuntimePathSpec("claude-hooks/", "excluded", False, False, "agent_claude_hooks", "Node-generated Claude Code hooks for Agents."),
    RuntimePathSpec("claude-settings.json", "excluded", False, False, "agent_claude_settings", "Node-generated Claude Code fallback settings for Agents."),
    RuntimePathSpec("claude-live-replies/", "excluded", False, False, "claude_live_replies", "Generated integration for displaying live replies in Agent terminals."),
    RuntimePathSpec("codex-app-history/", "excluded", False, False, "codex_app_history", "Node-local projection of Codex App transcripts."),
    RuntimePathSpec("codex-start-*/", "excluded", False, False, "codex_start", "Node-local launch handoff for a pending Codex start."),
    RuntimePathSpec("ccd-session-presets.json", "excluded", False, False, "claude_desktop_presets", "Optional Node-local Claude Desktop launch presets."),
    RuntimePathSpec("desktop-seen.json", "excluded", False, False, "desktop_seen", "Node-local read state for desktop Agent sessions."),
    RuntimePathSpec("sessions.json", "excluded", False, False, "legacy_node_sessions", "Old Node session ledger migrated by the Node."),
    RuntimePathSpec("sessions.json.migrated", "excluded", False, False, "migrated_node_sessions", "Retained preimage of the old Node session ledger."),
    RuntimePathSpec("task-instructions/", "excluded", False, False, "task_instructions", "Node-local instructions materialized for an Agent task."),
    RuntimePathSpec("scratch/", "excluded", False, False, "node_scratch", "Node-managed scratch workspaces have their own lifecycle."),
    RuntimePathSpec("space-work/", "excluded", False, False, "node_space_work", "Node-managed Space task execution directories with ownership receipts."),
    RuntimePathSpec("worktrees/", "excluded", False, False, "node_worktrees", "Git worktrees stored under the runtime by a terminal or Node setup."),
    RuntimePathSpec("guest-meeting/", "excluded", False, False, "guest_meetings", "Node-local work directories for short-lived meeting guests."),
    RuntimePathSpec("memory-merge/", "excluded", False, False, "memory_merge", "Node-local recovery files from Assistant memory merge runs."),
    RuntimePathSpec("memory-dream/", "excluded", False, False, "memory_dream", "Node-local receipts and recovery copies for Assistant memory organization."),
    RuntimePathSpec("agy-proxy", "excluded", False, False, "agy_proxy", "Node-local Antigravity bridge endpoint information."),
    RuntimePathSpec("agy-hooks.off", "excluded", False, False, "agy_hooks_opt_out", "Local preference to leave Antigravity hooks uninstalled."),
    RuntimePathSpec("cursor-hooks.off", "excluded", False, False, "cursor_hooks_opt_out", "Local preference to leave Cursor CLI hooks uninstalled."),
    RuntimePathSpec("traex/", "excluded", False, False, "traex_runtime", "Files owned by the Node's local TraeX runtime."),
    RuntimePathSpec("attachments/mail/", "excluded", False, False, "mail_downloads", "Mail attachments downloaded on the Node can be fetched again."),
    RuntimePathSpec("browser-downloads/", "excluded", False, False, "browser_downloads", "Files downloaded by the browser tool live on the Node."),
    RuntimePathSpec("lark-read/", "excluded", False, False, "lark_read_exports", "Files exported locally for Lark reads can be fetched again."),
    RuntimePathSpec("iphone/", "excluded", False, False, "node_phone_pairings", "Phone bridge pairings are owned by the computer running the bridge."),
    RuntimePathSpec("phone-screen.json", "excluded", False, False, "phone_screen", "Node-local phone screen settings belong to that computer."),
    RuntimePathSpec("daemons.json", "excluded", False, False, "node_daemons", "Node-side runtime daemon configuration has its own lifecycle."),
    RuntimePathSpec("t3code-waiting.json", "excluded", False, False, "t3code_waiting", "Which T3 Code thread each started waiting session goes on in belongs to that computer's bridge."),
    RuntimePathSpec("managed-agents.json", "excluded", False, False, "managed_agents", "The Managed Agents runtime reads its own configuration on the Node."),
    RuntimePathSpec("kiro-runtime/", "excluded", False, False, "kiro_runtime", "The Kiro companion's Persona-to-Kiro session ID map belongs to that computer, beside Kiro's own session store."),
    RuntimePathSpec("tailcat.json", "excluded", False, False, "node_tailcat_key", "Node-side tunnel identity belongs to its computer."),
    RuntimePathSpec("relay.json", "excluded", False, False, "relay_config", "Configuration for the separately run push relay."),
    RuntimePathSpec("relay.secret", "excluded", False, False, "relay_secret", "Push-relay secret belongs to the separately run relay."),
    RuntimePathSpec("relay-tunnel.token", "excluded", False, False, "relay_tunnel_token", "Operator-provisioned credential for the separate relay tunnel."),
    RuntimePathSpec("meeting-tapes/", "excluded", False, False, "meeting_tapes", "Local meeting recordings for developer replay have their own lifecycle."),
    RuntimePathSpec("hub.json.bak-*", "excluded", False, True, "hub_config_backups", "Past Hub configuration copies are preserved independently."),
    RuntimePathSpec("hub.json.tmp-*", "excluded", False, False, "hub_config_staging", "An unfinished atomic write of the Hub configuration."),
    RuntimePathSpec("hub.json.new", "excluded", False, False, "container_config_staging", "Container installer staging for the first Hub configuration."),
    RuntimePathSpec("hub.json.machines-kept-*", "excluded", False, True, "machines_kept_preimages", "Past roster edits already have their own preimages."),
    RuntimePathSpec("devices.json.migrated", "excluded", False, True, "migrated_devices", "Preimage of device registrations already imported into Postgres."),
    RuntimePathSpec("phone_tools.json.migrated", "excluded", False, True, "migrated_phone_tools", "Preimage of phone tools already imported into Postgres."),
    RuntimePathSpec("mail_accounts.json.migrated", "excluded", False, True, "migrated_mail_accounts", "Preimage of mail credentials already imported into Postgres."),
    RuntimePathSpec(".persona-backup-previous-*/", "excluded", False, True, "portable_restore_preimage", "Preimages left by a separate whole-install restore."),
    RuntimePathSpec(".persona-backup-stage-*/", "excluded", False, False, "portable_backup_staging", "Private staging trees for the separate whole-install backup."),
    RuntimePathSpec(".persona-backup-publish-*", "excluded", False, False, "portable_backup_publication", "Temporary tar file for publishing a whole-install backup."),
    RuntimePathSpec(".node-packages.*/", "excluded", False, True, "node_package_publication", "Deployment staging for publishing platform Node packages."),
    RuntimePathSpec("deployed-commits.txt", "excluded", False, False, "deployed_commit_log", "Historical deployment log is separate from the installed program identity."),
)


class Progress:
    def __init__(self, phase, send=None):
        self.phase = phase
        self.steps = {
            "building": ("fetch", "npm_install", "web_build", "runtime_packages", "go_build", "manifest"),
            "backing_up": ("preflight", "quiesce", "database_dump", "archive_files",
                           "resume_writers", "archive_programs", "verify_snapshot"),
            "applying_backup": ("verify_snapshot", "prepare_artifacts"),
        }[phase]
        self.send = send
        self.started = time.monotonic()

    def step(self, name, **fields):
        self.fields = {"phase": self.phase, "step": name, "step_index": self.steps.index(name) + 1,
                       "step_total": len(self.steps), **fields}
        self.last_at = time.monotonic()
        self.last_bytes = fields.get("bytes_done")
        self.rate = None
        self.emit(force=True)

    def update(self, *, force=False, **fields):
        self.fields.update(fields)
        self.emit(force=force)

    def add_bytes(self, size):
        self.update(bytes_done=self.fields["bytes_done"] + size)

    def emit(self, *, force=False):
        if self.send is None:
            return
        now = time.monotonic()
        interval = now - self.last_at
        if interval < PROGRESS_INTERVAL and not force:
            return
        event = dict(self.fields, elapsed_seconds=int(now - self.started))
        written = event.get("bytes_done")
        if written is not None:
            if self.last_bytes is not None and interval >= PROGRESS_INTERVAL:
                sample = max(0, written - self.last_bytes) / interval
                self.rate = sample if self.rate is None else 0.65 * self.rate + 0.35 * sample
            self.last_bytes = written
        if self.rate is not None:
            event["bytes_per_second"] = round(self.rate)
        if event.get("bytes_total"):
            event["percent"] = min(100, 100 * written // event["bytes_total"])
        elif event.get("item_total") and ("bytes_total" in event or event["step"] == "go_build"):
            event["percent"] = 100 * event["item_done"] // event["item_total"]
        self.last_at = now
        self.send(event)


def progress_writer(fd):
    # The pipe is exclusively for short JSON messages assembled by Progress.
    # A slow or gone reader must never block the helper or its cleanup.
    os.set_inheritable(fd, False)
    os.set_blocking(fd, False)

    def send(event):
        try:
            os.write(fd, json.dumps(event, separators=(",", ":")).encode("ascii") + b"\n")
        except (BlockingIOError, BrokenPipeError):
            pass

    return send


@contextlib.contextmanager
def defer_cancellation():
    # Cleanup and resume have their own bounded deadlines. A second cancellation
    # must not interrupt them and leave a stopped writer or orphaned child.
    pending = []
    previous = {s: signal.getsignal(s) for s in (signal.SIGINT, signal.SIGTERM)}
    try:
        for s in previous:
            signal.signal(s, lambda signum, _: pending.append(signum))
        yield pending
    finally:
        for s, handler in previous.items():
            signal.signal(s, handler)


class Cancelled(Exception):
    # Raised by interrupt(). Not an OSError: interrupt() ignores later signals,
    # so code that catches OSError would swallow the only cancellation. Selectors
    # do while run() reads a child's output, Python 3.15's kqueue wait on macOS
    # does while it waits for one (#30000), and so would the file checks here.
    pass


def interrupt(*_):
    # The first signal unwinds into cleanup; later signals cannot abort it.
    for s in (signal.SIGINT, signal.SIGTERM):
        signal.signal(s, signal.SIG_IGN)
    raise Cancelled()


def run(argv, cwd=None, env=None, output=False, timeout=1800, on_tick=None):
    # Do not echo argv: Git credentials, database URLs and hooks can be private.
    process = None
    with contextlib.ExitStack() as stack:
        try:
            # A cancellation during Popen must reach the cleanup below once the
            # child group exists and its leader is available to signal and reap.
            with defer_cancellation() as pending:
                try:
                    process = stack.enter_context(subprocess.Popen(
                        argv, cwd=cwd, env=env, start_new_session=True,
                        stdout=subprocess.PIPE if output else None, text=output))
                except FileNotFoundError as exc:
                    if cwd is not None and not Path(cwd).is_dir():
                        raise
                    raise MissingProgram(argv[0]) from exc
            if pending:
                signal.raise_signal(pending[0])
            deadline = time.monotonic() + timeout
            while True:
                remaining = max(0, deadline - time.monotonic())
                try:
                    stdout, _ = process.communicate(timeout=min(remaining, PROGRESS_INTERVAL) if on_tick else remaining)
                    break
                except subprocess.TimeoutExpired:
                    if on_tick is None or time.monotonic() >= deadline:
                        raise
                    on_tick()
        except BaseException:
            if process is None:
                raise
            with defer_cancellation():
                # Signal the whole child group, first allowing hook cleanup.
                # Timeout and cancellation share the same bounded escalation.
                for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGKILL):
                    deadline = time.monotonic() + 2
                    try:
                        os.killpg(process.pid, sig)
                    except ProcessLookupError:
                        pass
                    try:
                        process.communicate(timeout=2)
                    except subprocess.TimeoutExpired:
                        if sig == signal.SIGKILL:
                            raise
                        continue
                    # Reaping the leader does not mean its group is finished:
                    # descendants may still be completing their signal hooks.
                    try:
                        os.killpg(process.pid, 0)
                    except ProcessLookupError:
                        break
                    time.sleep(max(0, deadline - time.monotonic()))
            raise
        if process.returncode:
            raise subprocess.CalledProcessError(process.returncode, argv)
        return stdout


def digest(path, on_read=None):
    with path.open("rb") as stream:
        return stream_digest(stream, on_read)


def stream_digest(stream, on_read=None):
    h = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        h.update(chunk)
        if on_read is not None:
            on_read(len(chunk))
    return h.hexdigest()


def compress_program(source, archive):
    checksum = hashlib.sha256()
    with gzip.open(archive, "wb", compresslevel=zlib.Z_BEST_SPEED) as dst:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            checksum.update(chunk)
            dst.write(chunk)
    return checksum.hexdigest()


def write_json(path, value):
    with path.open("x", encoding="utf-8") as stream:
        json.dump(value, stream, indent=2)
        stream.write("\n")
        stream.flush()
        os.fsync(stream.fileno())


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def lock_backup(lock):
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError as exc:
        raise BackupValidationError("busy", "another backup or prepare is in progress") from exc


class MissingProgram(FileNotFoundError):
    # Only the program's own name: a configured path or its arguments can be private.
    def __init__(self, program):
        self.program = PurePosixPath(str(program)).name or "program"
        super().__init__(f"{self.program} is not installed or not on the Hub's PATH")


def failure_detail(exc):
    # Do not stringify subprocess errors: their argv can contain credentials.
    if isinstance(exc, (ValueError, MissingProgram)):
        return str(exc)
    if isinstance(exc, subprocess.CalledProcessError):
        return f"CalledProcessError (exit {exc.returncode})"
    return type(exc).__name__


class BackupValidationError(ValueError):
    def __init__(self, reason, message):
        super().__init__(message)
        self.reason = reason


def backup_failure_reason(exc):
    if isinstance(exc, BackupValidationError):
        return exc.reason
    if isinstance(exc, Cancelled):
        return "interrupted"
    if isinstance(exc, PermissionError):
        return "permission"
    if isinstance(exc, FileNotFoundError):
        return "missing"
    if isinstance(exc, subprocess.TimeoutExpired):
        return "timeout"
    if isinstance(exc, subprocess.CalledProcessError):
        return "command"
    if isinstance(exc, OSError):
        return "storage"
    return "validation"


def parse_protocol_floors(text):
    # Strictly read Go const integer literals from the one protocol file. The
    # target repository's code is never executed; only matching name = literal
    # lines are accepted, so expressions, identifiers and negatives are ignored.
    floors = {}
    for line in text.splitlines():
        match = PROTOCOL_CONST_LINE.match(line)
        if not match:
            continue
        name, literal = match.group(1), match.group(2)
        key = PROTOCOL_FIELD_KEYS.get(name)
        if key is None:
            continue
        value = parse_go_int_literal(literal)
        if value is None or value < 0 or value > PROTOCOL_MAX_VALUE:
            continue
        floors[key] = value
    return floors


def parse_go_int_literal(literal):
    # Go integer literals: decimal, 0x/0X hex, 0o/0O octal, 0b/0B binary, with
    # optional underscores between digits. The file's constants are plain small
    # decimals; accepting the full legal grammar keeps the reader honest.
    literal = literal.rstrip(",")
    if literal == "":
        return None
    try:
        if literal[:2].lower() == "0x":
            return int(literal[2:].replace("_", ""), 16)
        if literal[:2].lower() == "0o":
            return int(literal[2:].replace("_", ""), 8)
        if literal[:2].lower() == "0b":
            return int(literal[2:].replace("_", ""), 2)
        if len(literal) > 1 and literal[0] == "0" and literal[1].isdigit():
            return int(literal.replace("_", ""), 8)
        return int(literal.replace("_", ""), 10)
    except ValueError:
        return None


def read_protocol_floors(source, commit):
    # Best-effort single-blob read against the tree:0 partial fetch. A missing
    # file, a lazy-fetch timeout, a decode problem or an unparseable value omits
    # the fields; resolve() must never fail because of this preview. The
    # authoritative manifest still comes from the compiled binary's export.
    try:
        text = run(
            ["git", "-C", str(source), "show", f"{commit}:{PROTOCOL_PATH}"],
            output=True, timeout=PROTOCOL_READ_TIMEOUT)
        return parse_protocol_floors(text)
    except (subprocess.SubprocessError, OSError, ValueError, TypeError):
        return {}


def resolve(request):
    refs = run(["git", "ls-remote", REPOSITORY, "refs/heads/main"], output=True)
    match = re.fullmatch(r"([a-f0-9]{40})\trefs/heads/main\n?", refs)
    if not match:
        raise ValueError("project main branch did not return a full commit")
    source = Path(request["work"]) / "metadata"
    source.mkdir()
    run(["git", "init", "--quiet", str(source)])
    run(["git", "-C", str(source), "remote", "add", "origin", REPOSITORY])
    run(["git", "-C", str(source), "fetch", "--depth=1", "--filter=tree:0", "--no-tags", "origin", match[1]])
    # Read the pinned commit's date without the lazy tree fetch that git show can trigger.
    updated_at = run(["git", "-C", str(source), "log", "-1", "--format=%cI", match[1]], output=True).strip()
    result = {"branch": "main", "commit": match[1], "updated_at": updated_at}
    result.update(read_protocol_floors(source, match[1]))
    return result


def binary_name(program, platform):
    suffix = ".exe" if platform.startswith("windows-") else ""
    return program + "-" + platform + suffix


def checkout_candidate(cache, source, commit):
    git = ["git", "--git-dir", str(cache)]
    run([*git, "config", "remote.origin.url", REPOSITORY])
    run([*git, "fetch", f"--depth={HISTORY_LIMIT}", "--filter=blob:none", "--no-tags",
         "origin", f"+{commit}:refs/heads/candidate"])
    run([*git, "worktree", "prune", "--expire=now"])
    run([*git, "worktree", "add", "--detach", "--no-checkout", str(source), commit])
    # Older Git needs init for cone mode and leaves the cache's core.bare in the shared
    # config when it enables per-worktree settings. Override it only for this checkout.
    run(["git", "--work-tree=.", "sparse-checkout", "init", "--cone"], source)
    run(["git", "config", "--worktree", "core.bare", "false"], source)
    run(["git", "sparse-checkout", "set", *BUILD_PATHS], source)
    run(["git", "checkout", "--detach", commit], source)
    return run(["git", "rev-list", f"--max-count={HISTORY_LIMIT}", commit], source, output=True).splitlines()


def cache_is_intact(cache):
    try:
        run(["git", "--git-dir", str(cache), "fsck", "--connectivity-only", "--no-dangling"])
    except subprocess.CalledProcessError:
        return False
    return True


def prepare_source(root, commit):
    cache, source = root.parent / "repo-cache.git", root / "source"
    if cache.is_symlink() or cache.is_file():
        cache.unlink()
    if cache.exists():
        try:
            if run(["git", "--git-dir", str(cache), "rev-parse", "--is-bare-repository"], output=True).strip() == "true":
                return checkout_candidate(cache, source, commit)
        except subprocess.CalledProcessError:
            if cache_is_intact(cache):
                raise
            if source.exists():
                shutil.rmtree(source)
        shutil.rmtree(cache)
    run(["git", "init", "--quiet", "--bare", str(cache)])
    return checkout_candidate(cache, source, commit)


def lower_priority():
    nice = getattr(os, "nice", None)
    if nice is not None:
        with contextlib.suppress(OSError):
            nice(10)


def build(request, progress=None):
    lower_priority()
    progress = progress or Progress("building")
    progress.step("fetch")
    commit = request["candidate"]["commit"]
    if not re.fullmatch(r"[a-f0-9]{40}", commit):
        raise ValueError("development build requires a full commit")
    root = Path(request["work"])
    with (root.parent / "repo-cache.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        ancestors = prepare_source(root, commit)
        artifacts = build_artifacts(request, progress)
    return {"ancestors": ancestors, "artifacts": str(artifacts)}


def build_artifacts(request, progress):
    root, selected = Path(request["work"]), request["candidate"]
    source, artifacts = root / "source", root / "artifacts"
    artifacts.mkdir()
    env = dict(os.environ, GIT_TERMINAL_PROMPT="0", CGO_ENABLED="0")
    privacy_env = dict(env, GIT_INDEX_FILE=str(root / "build-inputs.index"))
    run(["git", "add", "--force", "."], source, privacy_env)
    web, server = source / "web", source / "server"
    progress.step("npm_install")
    run(["npm", "ci", "--no-audit", "--no-fund"], web, env)
    progress.step("web_build")
    run(["npm", "run", "build:development"], web, privacy_env)
    shutil.copytree(web / "dist", server / "internal/hub/webdist", dirs_exist_ok=True)
    progress.step("runtime_packages")
    run(["go", "run", "./internal/webasset/precompress", "internal/hub/webdist"], server, env)
    # Runtime assets are build inputs, not a test or release pipeline.
    run(["go", "generate", "./internal/runtimepkg"], server, env)
    flags = (f'-s -w -X main.version={request["version"]} -X main.channel=release '
             f'-X main.build={request["build"]} -X main.commit={selected["commit"]}')
    if request.get("release_url"):
        flags += " -X " + shlex.quote("main.updateURL=" + request["release_url"])
    tags = (server / "build-tags.txt").read_text().strip()
    manifest = {"commit": selected["commit"], "version": request["version"], "build": request["build"],
                "files": {}, "programs": {}, "nodes": {"persona-node": {}}}
    progress.step("go_build")
    # Only targets from the Go toolchain may become paths, env values or labels.
    if request["platform"] not in PLATFORMS:
        raise ValueError("unsupported Hub platform")
    dist = run(["go", "tool", "dist", "list"], server, env, output=True)
    available = {p.replace("/", "-") for p in dist.splitlines() if re.fullmatch(r"[a-z0-9]+/[a-z0-9]+", p)}
    managers = set(request.get("manager_platforms", ())) | {request["platform"]}
    targets = []
    for platform in sorted((set(request["platforms"]) | managers) & available):
        programs = ["personad", "persona-node"]
        if platform in managers:
            programs.append("persona-manager")
        if platform == request["platform"]:
            programs.append("persona-hub")
        targets.extend((program, platform) for program in programs)
    for i, (program, platform) in enumerate(targets):
        goos, arch = platform.split("-")
        label = f"{program} ({platform})" if GO_TARGET.fullmatch(platform) else ""
        progress.update(force=i == 0, item_done=i, item_total=len(targets), item_label=label)
        binary = root / binary_name(program, platform)
        try:
            run(["go", "build", "-tags", tags, "-trimpath", "-ldflags", flags,
                 "-o", str(binary), "./cmd/" + program], server, dict(env, GOOS=goos, GOARCH=arch),
                on_tick=progress.emit if progress.send is not None else None)
        except subprocess.CalledProcessError:
            if platform in PLATFORMS:
                raise
            # Some third-party dependencies support fewer ports than Go. An
            # unbuilt optional program stays absent from the published manifest.
            print(f"development build: {program} unavailable for {platform}", flush=True)
            continue
        if sys.platform == "darwin" and goos == "darwin":
            runtime = Path(request["runtime"])
            hub = Path(request["installed_hub_binary"])
            installed = hub if program == "personad" else hub.parent / program
            if not installed.is_file():
                packaged = hub.parent / "nodes" / binary.name
                if packaged.is_file():
                    installed = packaged
            run([sys.executable, str(root / "macsign.py"), "binary", str(binary), str(installed),
                 str(runtime), program, "--fallback", str(hub)])
        archive = artifacts / (binary.name + ".gz")
        with binary.open("rb") as src:
            native = compress_program(src, archive)
        entry = {"name": archive.name, "size": archive.stat().st_size,
                 "sha256": digest(archive), "binary_sha256": native}
        if program == "personad":
            manifest["files"][platform] = entry
        elif program == "persona-node":
            manifest["nodes"][program][platform] = entry
        else:
            manifest["programs"].setdefault(program, {})[platform] = entry
    if targets:
        progress.update(force=True, item_done=len(targets), item_label="")
    progress.step("manifest")
    candidate = root / binary_name("personad", request["platform"])
    declaration = json.loads(run([str(candidate), "hub", "preflight", "--export"], root, {}, output=True, timeout=10))
    for field in ("protocol", "min_client_protocol", "min_app_build", "hub_preflight"):
        manifest[field] = declaration[field]
    write_json(artifacts / "manifest.json", manifest)
    return artifacts


def native_digest(path):
    try:
        native = hashlib.sha256()
        with gzip.open(path, "rb") as stream:
            for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                native.update(chunk)
        return native.hexdigest()
    except (OSError, EOFError, zlib.error) as exc:
        raise ValueError("invalid recovery program archive") from exc


def absolute_metadata_path(value):
    return (isinstance(value, str) and value.startswith("/") and
            "\x00" not in value and ".." not in PurePosixPath(value).parts)


def read_manifest(path, *, directory=None):
    if not NAME.fullmatch(path.name):
        raise ValueError("not an owned snapshot directory")
    if directory is None:
        if path.is_symlink() or not path.is_dir():
            raise ValueError("not an owned snapshot directory")
        file = path / "manifest.json"
        if file.is_symlink():
            raise ValueError("linked snapshot manifest")
        m = json.loads(file.read_text())
    else:
        with browse_file(directory, "manifest.json") as stream:
            m = json.load(stream)
    keys = {"owner", "id", "commit", "from_version", "from_commit", "from_build", "from_updated_at",
            "created_at", "platform", "roots", "databases", "programs", "nodes", "files"}
    policy_keys = {"backup_policy_version", "backup_scope"}
    if (not isinstance(m, dict) or set(m) - {"hub_preflight"} not in (keys, keys | policy_keys) or
            m["owner"] != OWNER or m["id"] != path.name):
        raise ValueError("invalid snapshot recovery schema")
    if "hub_preflight" in m and not isinstance(m["hub_preflight"], dict):
        raise ValueError("invalid snapshot Hub preflight declaration")
    if "backup_policy_version" in m:
        validate_backup_scope(m["backup_policy_version"], m["backup_scope"])
    for key in ("commit", "from_commit"):
        value = m[key]
        if not isinstance(value, str) or ((value or key == "commit") and not re.fullmatch(r"[a-f0-9]{40}", value)):
            raise ValueError("invalid snapshot commit")
    if (not isinstance(m["from_version"], str) or any(c in m["from_version"] for c in "\r\n\x00") or
            type(m["from_build"]) is not int or m["from_build"] < 0 or
            not isinstance(m["platform"], str) or m["platform"] not in PLATFORMS | {""}):
        raise ValueError("invalid saved version metadata")
    for key in ("created_at", "from_updated_at"):
        value = m[key]
        if not isinstance(value, str) or (not value and key == "created_at"):
            raise ValueError("invalid snapshot timestamp")
        if value:
            try:
                # Python 3.9 needs an explicit offset for the Hub's UTC timestamps.
                timestamp = value[:-1] + "+00:00" if value.endswith("Z") else value
                if "Z" in timestamp or datetime.datetime.fromisoformat(timestamp).tzinfo is None:
                    raise ValueError("timestamp needs an offset")
            except ValueError as exc:
                raise ValueError("invalid snapshot timestamp") from exc
    if (not isinstance(m["roots"], list) or not m["roots"] or
            not all(absolute_metadata_path(v) for v in m["roots"]) or
            len(set(m["roots"])) != len(m["roots"]) or
            type(m["databases"]) is not int or m["databases"] < 1):
        raise ValueError("invalid snapshot inventory")
    files = m["files"]
    if not isinstance(files, dict) or not all(isinstance(k, str) and isinstance(v, str) and
            re.fullmatch(r"[a-f0-9]{64}", v) for k, v in files.items()):
        raise ValueError("invalid snapshot file checksums")
    if m["databases"] > len(files):
        raise ValueError("snapshot database count exceeds its inventory")
    expected = {"files.tar.gz", "effective-databases.json"} | {f"database-{i}.dump" for i in range(m["databases"])}
    for field, prefix in (("programs", "program-"), ("nodes", "node-")):
        entries = m[field]
        if not isinstance(entries, dict):
            raise ValueError("invalid recovery program inventory")
        if field == "programs" and ("personad" not in entries or not set(entries) <= {"personad", "persona-hub", "persona-manager"}):
            raise ValueError("invalid recovery program inventory")
        for name, info in entries.items():
            if field == "nodes" and not re.fullmatch(r"[a-z0-9]+-[a-z0-9]+", name):
                raise ValueError("invalid recovery node platform")
            artifact = prefix + name + ".gz"
            fields = {"file", "sha256", "target"} if field == "programs" else {"file", "sha256"}
            if (not isinstance(info, dict) or set(info) != fields or info["file"] != artifact or
                    not isinstance(info["sha256"], str) or not re.fullmatch(r"[a-f0-9]{64}", info["sha256"]) or
                    (field == "programs" and not absolute_metadata_path(info["target"]))):
                raise ValueError("invalid recovery program metadata")
            expected.add(artifact)
    if set(files) != expected:
        raise ValueError("snapshot artifacts do not match their recovery inventory")
    return m


def declared_backup_scope():
    return {
        "runtime_paths": [s.path for s in RUNTIME_PATH_SPECS if s.backup],
        "runtime_exclusions": [s.path for s in RUNTIME_PATH_SPECS if not s.backup and s.scope == "runtime"],
        "knowledge_exclusions": [s.path for s in RUNTIME_PATH_SPECS if s.scope == "knowledge"],
    }


def validate_backup_scope(version, scope):
    # The scope describes the policy at capture time. Recovery uses the actual
    # artifact inventory and must work after the live policy changes.
    if (type(version) is not int or version < 1 or not isinstance(scope, dict) or
            set(scope) != {"runtime_paths", "runtime_exclusions", "knowledge_exclusions"}):
        raise ValueError("invalid snapshot backup policy")
    for paths in scope.values():
        if not isinstance(paths, list) or not all(isinstance(p, str) for p in paths) or len(set(paths)) != len(paths):
            raise ValueError("invalid snapshot backup scope")
        for path in paths:
            archive_path(path.removesuffix("/"))


def archive_path(name, member=None):
    if (not isinstance(name, str) or not name or "\\" in name or "\x00" in name or
            name.startswith("/") or ntpath.splitdrive(name)[0]):
        raise ValueError(f"{member or name!r}: unsafe history archive path")
    parts = name.split("/")
    if any(p in ("", ".", "..") or ":" in p for p in parts):
        raise ValueError(f"{member or name!r}: noncanonical history archive path")
    return PurePosixPath(name)


def symlink_target(member):
    # A sibling subtree needs leading ".." components. Only accept the canonical
    # relative spelling, so no component traversed and then cancelled can be a link.
    parent = posixpath.dirname(member.name)
    target = posixpath.normpath(posixpath.join(parent, member.linkname))
    path = archive_path(target, member.name)
    if (len(path.parts) < 2 or path.parts[0] != member.name.split("/")[0] or
            posixpath.relpath(target, parent) != member.linkname):
        raise BackupValidationError("archive_link", f"{member.name!r}: symlink target must stay within its history root")
    return target


def validate_hardlink(member, by_name):
    target = by_name.get(str(archive_path(member.linkname, member.name)))
    if target is None or not target.isfile():
        raise BackupValidationError("archive_link", f"{member.name!r}: hard link target is not an archived regular file")


def history_members(archive, roots):
    members = archive.getmembers()
    by_name = {}
    root_names = {f"root-{i}" for i in range(len(roots))}
    for member in members:
        path = archive_path(member.name)
        if (path.parts[0] not in root_names or
                not (member.isfile() or member.isdir() or member.issym() or member.islnk()) or member.name in by_name):
            raise ValueError(f"{member.name!r}: invalid or duplicate history archive member")
        by_name[member.name] = member
    for name, member in by_name.items():
        path = PurePosixPath(name)
        for parent in path.parents:
            if str(parent) != "." and (str(parent) not in by_name or not by_name[str(parent)].isdir()):
                raise ValueError(f"{name!r}: history archive parent is not a directory")
        if member.islnk():
            validate_hardlink(member, by_name)
        if member.issym():
            target = by_name.get(symlink_target(member))
            if target is None or not (target.isfile() or target.isdir() or target.islnk()):
                raise BackupValidationError("archive_link", f"{name!r}: symlink target is not an archived file or directory")
    for name in root_names:
        if name not in by_name or not by_name[name].isdir():
            raise ValueError(f"{name!r}: history archive is missing an inventory root")
    return members


def verify(path, progress=None):
    manifest = read_manifest(path)
    files = manifest["files"]
    if {p.name for p in path.iterdir()} != set(files) | {"manifest.json"}:
        raise ValueError("snapshot contains unowned entries")
    items = [(path / name, expected) for name, expected in files.items()]
    if any(item.is_symlink() or not item.is_file() for item, _ in items):
        raise ValueError("snapshot checksum mismatch")
    if progress is not None:
        progress.update(force=True, bytes_done=0, bytes_total=sum(item.stat().st_size for item, _ in items),
                        item_done=0, item_total=len(items))
    for i, (item, expected) in enumerate(items, 1):
        if digest(item, progress.add_bytes if progress is not None else None) != expected:
            raise ValueError("snapshot checksum mismatch")
        if progress is not None:
            progress.update(item_done=i)
    for program in list(manifest["programs"].values()) + list(manifest["nodes"].values()):
        if native_digest(path / program["file"]) != program["sha256"]:
            raise ValueError("recovery program checksum mismatch")
    try:
        with tarfile.open(path / "files.tar.gz", "r:gz") as archive:
            history_members(archive, manifest["roots"])
    except (tarfile.TarError, OSError, EOFError, zlib.error) as exc:
        raise ValueError("invalid history archive") from exc
    return manifest


def extract_history(path, destination):
    # Operator-only, offline extraction. Apply backup never calls this path.
    manifest = verify(path)
    if destination.is_symlink() or (destination.exists() and (not destination.is_dir() or any(destination.iterdir()))):
        raise ValueError("recovery destination must be an empty directory")
    with tarfile.open(path / "files.tar.gz", "r:gz") as archive:
        members = history_members(archive, manifest["roots"])
        destination.mkdir(mode=0o700, exist_ok=True)
        destination.chmod(0o700)
        # All supported Pythons use the same restricted writer. Do not delegate
        # paths, links, ownership or special files to tarfile's extraction API.
        directories = sorted((m for m in members if m.isdir()),
                             key=lambda m: len(PurePosixPath(m.name).parts))
        for member in directories:
            target = destination / member.name
            target.mkdir(mode=0o700)
            target.chmod(0o700)
        for member in members:
            if not member.isfile():
                continue
            target = destination / member.name
            # Exclusive creation also refuses a colliding name or existing link.
            with archive.extractfile(member) as source, target.open("xb") as output:
                os.fchmod(output.fileno(), 0o600)
                shutil.copyfileobj(source, output)
                mode = member.mode & 0o755
                if not mode & 0o100:
                    mode &= ~0o111
                os.fchmod(output.fileno(), mode | 0o600)
            os.utime(target, (member.mtime, member.mtime))
        # No more file writes through archive paths once links exist. Validation
        # requires each target to be a direct, archived regular file/directory.
        for member in members:
            if member.islnk():
                os.link(destination / member.linkname, destination / member.name)
            elif member.issym():
                (destination / member.name).symlink_to(member.linkname)
        for member in reversed(directories):
            os.utime(destination / member.name, (member.mtime, member.mtime))


def has_new_backslash_component(path):
    current = path
    while True:
        try:
            os.lstat(current)
            return False
        except FileNotFoundError:
            if "\\" in current.name:
                return True
            parent = current.parent
            if parent == current:
                return False
            current = parent
        except OSError:
            return False


def backup_store(request):
    # The Web UI's folder (already canonical) or hub.json's advanced setting;
    # absent: the recommended directory the Hub has always used.
    directory = request["config"]["backup"].get("directory")
    if directory:
        if (not isinstance(directory, str) or not directory.startswith("/") or
                "\x00" in directory or ".." in PurePosixPath(directory).parts):
            raise BackupValidationError("directory", "invalid backup directory")
        if "\\" in directory and (posixpath.normpath(directory) != directory or
                                  has_new_backslash_component(Path(directory))):
            raise BackupValidationError("directory", "invalid backup directory")
        store = Path(directory)
    else:
        store = Path(request["runtime"]).resolve(strict=True) / "update/development-backups"
    if store.is_symlink():
        raise BackupValidationError("directory", "linked backup directory")
    return store


def backup_version(path):
    # Schema validation is shared; payload checks still happen before use.
    m = read_manifest(path)
    if not m["from_commit"] or not m["from_version"] or not m["from_build"] or not m["platform"]:
        raise ValueError("snapshot has no installable program version")
    return backup_version_metadata(m)


def backup_version_metadata(m):
    return {"id": m["id"], "version": m["from_version"], "build": m["from_build"],
            "commit": m["from_commit"], "updated_at": m.get("from_updated_at", ""),
            "created_at": m["created_at"]}


def backups(request):
    store = backup_store(request)
    versions = []
    if store.exists():
        for path in sorted(store.iterdir(), reverse=True):
            try:
                versions.append(backup_version(path))
            except (ValueError, OSError, KeyError, json.JSONDecodeError):
                pass
    return {"backups": versions}


def prepare_backup(request, progress=None):
    progress = progress or Progress("applying_backup")
    progress.step("verify_snapshot")
    ident = request["backup_id"]
    if not isinstance(ident, str) or not NAME.fullmatch(ident):
        raise ValueError("invalid snapshot ID")
    store = backup_store(request)
    with (store / ".lock").open("a") as lock:
        lock_backup(lock)
        path = store / ident
        version = backup_version(path)
        m = verify(path, progress)
        if m["platform"] != request["platform"]:
            raise ValueError("snapshot belongs to a different Hub platform")
        if request.get("candidate") and (version["commit"] != request["candidate"]["commit"] or
                version["version"] != request["version"] or version["build"] != request["build"]):
            raise ValueError("snapshot version changed")
        packages = {"personad-" + p: v for p, v in m.get("nodes", {}).items()}
        packages.update({name + "-" + m["platform"]: v for name, v in m["programs"].items()
                         if name in ("personad", "persona-hub", "persona-manager")})
        if any("personad-" + p not in packages for p in request.get("platforms", [])):
            raise ValueError("snapshot is missing a required Node platform")
        progress.step("prepare_artifacts")
        artifacts = Path(request["work"]) / "artifacts"
        artifacts.mkdir()
        # Copy only programs, never database dumps, configuration or history.
        # These private copies also survive rotation of the selected snapshot.
        progress.update(force=True, bytes_done=0, bytes_total=sum((path / v["file"]).stat().st_size for v in packages.values()),
                        item_done=0, item_total=len(packages))
        for i, (name, info) in enumerate(packages.items(), 1):
            target = artifacts / (name + (".exe.gz" if "-windows-" in name else ".gz"))
            with (path / info["file"]).open("rb") as src, target.open("wb") as dst:
                for chunk in iter(lambda: src.read(1024 * 1024), b""):
                    dst.write(chunk)
                    progress.add_bytes(len(chunk))
            if digest(target) != m["files"][info["file"]]:
                raise ValueError("staged program checksum mismatch")
            if native_digest(target) != info["sha256"]:
                raise ValueError("staged native program checksum mismatch")
            progress.update(item_done=i)
        progress.emit(force=True)
        result = {"artifacts": str(artifacts)}
        if "hub_preflight" in m:
            result["hub_preflight"] = m["hub_preflight"]
        return result


class HistoryScope(NamedTuple):
    roots: tuple[Path, ...]
    runtime: Optional[Path] = None
    knowledge_roots: frozenset[Path] = frozenset()
    configured_roots: tuple[Path, ...] = ()
    web_target: Optional[Path] = None


def active_previous_web(runtime):
    # Retain only the part of the old bundle that actually serves as web/.
    # The archiver still checks the archived link and every target it names.
    previous = runtime / PREVIOUS_WEB
    web = runtime / "web"
    if web.is_symlink() and not previous.is_symlink() and previous.is_dir():
        target = web.resolve()
        if target.is_relative_to(previous) and target.is_dir():
            return target
    return None


def manager_configurations(runtime, inspect):
    root = runtime / "managers"
    if not inspect:
        for file in sorted(root.glob("*/manager.json")):
            yield file.parent, json.loads(file.read_text())
        return
    if not os.path.lexists(root):
        return
    with browse_directory(root) as directory, os.scandir(directory) as children:
        names = sorted(child.name for child in children if child.is_dir(follow_symlinks=False))
    for name in names:
        with browse_directory(root, (name,)) as manager_dir:
            try:
                with browse_file(manager_dir, "manager.json") as stream:
                    yield root / name, json.load(stream)
            except FileNotFoundError:
                continue  # A Manager directory without configuration selects no backup sources.


def inventory(request, *, inspect=False):
    runtime = Path(request["runtime"]).resolve(strict=True)
    hub_database = request.get("hub_database")
    if not inspect:
        hub = json.loads((runtime / "hub.json").read_text())
        hub_database = hub_database or hub["database_url"]
    elif not hub_database:
        with browse_directory(runtime) as directory, browse_file(directory, "hub.json") as stream:
            hub_database = json.load(stream)["database_url"]
    databases = {hub_database: "hub_database"}
    configured_roots = []
    # The default tree stays a knowledge base for filtering purposes even if
    # the built-in Manager uses a different configured location today.
    kb_roots = {runtime / "data"}
    # Include every local manager, not just the built-in one. Missing/malformed
    # configuration is an error rather than silently omitting its history.
    for folder, manager in manager_configurations(runtime, inspect):
        database = manager.get("database_url")
        if folder.name == "assistant":
            if not manager.get("moved_to_own_database", {}).get("at"):
                database = None  # Its live tables are still in the Hub database.
            elif manager.get("database_name"):
                # Match owndb.ProvisionOwn: a named database on the effective Hub
                # server takes precedence over a previously saved URL.
                url = urlsplit(hub_database)
                database = urlunsplit(url._replace(path="/" + manager["database_name"]))
        if database:
            databases.setdefault(database, "manager_database")
        kb = manager.get("kb_dir")
        if kb:
            kb = Path(kb).expanduser()
            resolved_kb = (folder / kb).resolve(strict=True)
            configured_roots.append(resolved_kb)
            kb_roots.add(resolved_kb)
        elif folder.name != "assistant":
            kb_roots.add(folder / "data")
    backup = request["config"]["backup"]
    configured_roots.extend(Path(p).expanduser().resolve(strict=True) for p in backup.get("extra_roots", []))
    for database in backup.get("extra_databases", []):
        databases.setdefault(database, "extra_database")
    # Contained roots are already archived, and duplicate databases are dumped once.
    roots = sorted({runtime, *configured_roots}, key=lambda p: (len(p.parts), str(p)))
    roots = tuple(p for i, p in enumerate(roots) if not any(p.is_relative_to(q) for q in roots[:i]))
    scope = HistoryScope(roots, runtime, frozenset(kb_roots), tuple(configured_roots), active_previous_web(runtime))
    return scope, databases


class ConninfoOption(ctypes.Structure):
    _fields_ = [(name, ctypes.c_char_p) for name in ("keyword", "envvar", "compiled", "val", "label", "dispchar")] + [("dispsize", ctypes.c_int)]


def database_environment(database):
    if not isinstance(database, str) or not database or "\x00" in database:
        raise BackupValidationError("database", "invalid database connection")
    env = dict(os.environ)
    if "=" not in database and not database.startswith(("postgres://", "postgresql://")):
        env["PGDATABASE"] = database
        return env
    # Use the same libpq parser as PostgreSQL tools, including escaped passwords,
    # query options and keyword strings. Never put the connection string in argv.
    library = ctypes.util.find_library("pq")
    if not library:
        raise BackupValidationError("missing", "development backups require libpq beside PostgreSQL tools")
    pq = ctypes.CDLL(library)
    pq.PQconninfoParse.argtypes = [ctypes.c_char_p, ctypes.POINTER(ctypes.c_void_p)]
    pq.PQconninfoParse.restype = ctypes.POINTER(ConninfoOption)
    pq.PQconninfoFree.argtypes = [ctypes.POINTER(ConninfoOption)]
    pq.PQconninfoFree.restype = None
    pq.PQfreemem.argtypes = [ctypes.c_void_p]
    pq.PQfreemem.restype = None
    error = ctypes.c_void_p()
    try:
        encoded = database.encode()
    except UnicodeError as exc:
        raise BackupValidationError("database", "invalid database connection encoding") from exc
    options = pq.PQconninfoParse(encoded, ctypes.byref(error))
    if not options:
        if error.value:
            pq.PQfreemem(error)
        raise BackupValidationError("database", "invalid database connection parameters")
    env.pop("PGDATABASE", None)
    try:
        i = 0
        while options[i].keyword:
            option = options[i]
            if option.val is not None:
                if not option.envvar:
                    raise BackupValidationError("database", "database parameter has no safe environment binding")
                env[option.envvar.decode()] = option.val.decode()
            i += 1
    except UnicodeError as exc:
        raise BackupValidationError("database", "invalid database connection encoding") from exc
    finally:
        pq.PQconninfoFree(options)
    return env


def dump_database(target, env, progress, before):
    def report_size():
        try:
            size = target.stat().st_size
        except FileNotFoundError:
            size = 0
        progress.update(bytes_done=before + size)

    # pg_dump writes directly to disk. Sample the file while it runs without
    # reading its output or relying on a database size or compression estimate.
    run(["pg_dump", "--format=custom", "--no-owner", "--no-acl", "--file", str(target)],
        env=env, on_tick=report_size if progress.send is not None else None)
    size = target.stat().st_size
    progress.update(bytes_done=before + size)
    with target.open("rb") as stream:
        if size < 5 or stream.read(5) != b"PGDMP":
            raise BackupValidationError("dump", "database dump is incomplete")
    run(["pg_restore", "--list", str(target)], output=True)
    return size


def exclusion_patterns(scope):
    by_depth = defaultdict(list)
    for spec in RUNTIME_PATH_SPECS:
        if not spec.backup and spec.scope == scope:
            parts = PurePosixPath(spec.path).parts
            by_depth[len(parts)].append(parts)
    return dict(by_depth)


RUNTIME_EXCLUSIONS = exclusion_patterns("runtime")
KNOWLEDGE_EXCLUSIONS = exclusion_patterns("knowledge")


def matches_any(parts, patterns):
    return any(all(fnmatchcase(name, pattern) for name, pattern in zip(parts, rule)) for rule in patterns)


def match_runtime_paths(root, pattern):
    component, _, rest = pattern.partition("/")
    for path in root.glob(component):
        if not rest:
            yield path
        elif path.is_symlink():
            raise BackupValidationError("archive_link", "declared runtime file has a linked parent directory")
        elif path.is_dir():
            yield from match_runtime_paths(path, rest)


def declared_runtime_paths(runtime):
    # Match each declared path without following a link to its descendants.
    return {path: spec.path.endswith("/") for spec in RUNTIME_PATH_SPECS if spec.backup
            for path in match_runtime_paths(runtime, spec.path.removesuffix("/"))}


def history_entries(scope, excluded, declared):
    runtime = scope.runtime
    selected = dict(declared)
    if runtime is not None:
        requested = (*scope.configured_roots, scope.web_target)
        for path in requested:
            if path is not None and path != runtime and path.is_relative_to(runtime):
                selected[path] = True
    ancestors = defaultdict(set)
    for path in selected:
        while path != runtime:
            ancestors[path.parent].add(path)
            path = path.parent

    # Relative rules are matched only at their declared depth. Pruning an
    # entry prunes its descendants in both the counting and archiving passes.
    def walk(path, name, recursive, runtime_parts=None):
        if path in excluded:
            return
        if path == runtime:
            recursive, runtime_parts = False, ()
        elif runtime_parts is not None:
            previous_web = path == runtime / PREVIOUS_WEB and (path in ancestors or path in selected)
            if (path not in declared and not previous_web and
                    matches_any(runtime_parts, RUNTIME_EXCLUSIONS.get(len(runtime_parts), ()))):
                return
            recursive = recursive or selected.get(path, False)
        for depth, rules in KNOWLEDGE_EXCLUSIONS.items():
            if (len(path.parts) > depth and path.parents[depth - 1] in scope.knowledge_roots and
                    matches_any(path.parts[-depth:], rules)):
                return
        info = path.lstat()
        if path in ancestors and not stat.S_ISDIR(info.st_mode):
            raise BackupValidationError("archive_link", f"{name!r}: selected runtime path has a non-directory parent")
        if path in declared and not declared[path] and stat.S_ISDIR(info.st_mode):
            return
        yield path, name, info
        if stat.S_ISDIR(info.st_mode):
            children = path.iterdir() if recursive else ancestors.get(path, ())
            for child in sorted(children):
                child_parts = None if runtime_parts is None else (*runtime_parts, child.name)
                yield from walk(child, name + "/" + child.name, recursive, child_parts)

    for i, root in enumerate(scope.roots):
        yield from walk(root, f"root-{i}", True)


# Browse paths use relative POSIX components. A leading @ reserves a logical
# root for artifacts and configured folders. Double it for a real root name.
def browse_parts(value):
    if value == "":
        return ()
    try:
        return archive_path(value).parts
    except ValueError as exc:
        raise ValueError("invalid backup browse path") from exc


def runtime_browse_parts(parts):
    if parts and parts[0].startswith("@"):
        return ("@" + parts[0], *parts[1:])
    return parts


@contextlib.contextmanager
def browse_directory(root, parts=()):
    # Pin each directory before opening its children. A path check followed
    # by a pathname-based list could follow a link swapped in after the check.
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    fd = os.open("/", flags)
    try:
        for name in (*root.parts[1:], *parts):
            try:
                child = os.open(name, flags, dir_fd=fd)
            except OSError as exc:
                raise ValueError("backup browse path is not an available directory") from exc
            os.close(fd)
            fd = child
        yield fd
    finally:
        os.close(fd)


def artifact_size(directory, name):
    info = os.stat(name, dir_fd=directory, follow_symlinks=False)
    if not stat.S_ISREG(info.st_mode):
        raise ValueError("backup metadata or artifact is not a regular file")
    return info.st_size


@contextlib.contextmanager
def browse_file(directory, name):
    artifact_size(directory, name)
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
    with os.fdopen(fd, "rb") as stream:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise ValueError("backup metadata or artifact is not a regular file")
        yield stream


BROWSE_RULES = {
    scope: tuple((spec, tuple(spec.path.removesuffix("/").split("/"))) for spec in RUNTIME_PATH_SPECS if spec.scope == scope)
    for scope in ("runtime", "knowledge")
}
KB_SPEC = next(spec for spec in RUNTIME_PATH_SPECS if spec.path == "data/")
CONFIGURED_KB_SPEC = KB_SPEC._replace(
    purpose_key="configured_knowledge_base",
    purpose="A knowledge base selected in the local Manager configuration.",
)
ACTIVE_WEB_SPEC = next(spec for spec in RUNTIME_PATH_SPECS if spec.path == "web/")
EXTRA_ROOT_SPEC = RuntimePathSpec("", "state", True, True, "extra_root", "A folder explicitly selected for upgrade recovery.")
SAVED_EXTRA_ROOT_SPEC = RuntimePathSpec("", "state", True, True, "saved_extra_root", "Files saved from an additional backup location.")
UNDECLARED_SPEC = RuntimePathSpec("", "excluded", False, False, "undeclared", "Undeclared runtime paths are excluded by default.")
STORE_SPEC = RuntimePathSpec("", "excluded", False, False, "backup_store", "Saved snapshots are kept separately from the next backup.")
SPECIAL_FILE_SPEC = RuntimePathSpec("", "excluded", False, False, "special_file", "Special files such as sockets and pipes are excluded.")


def browse_rule(parts, scope, skip_previous_web=False):
    matches = (
        (spec, pattern) for spec, pattern in BROWSE_RULES[scope]
        if len(pattern) <= len(parts) and matches_any(parts, (pattern,))
        and (not spec.backup or spec.path.endswith("/") or len(pattern) == len(parts))
        and (not skip_previous_web or spec.path != PREVIOUS_WEB)
    )
    # At the same depth, a separately declared file wins over a wildcard
    # exclusion. For example, docker/db-password is selected despite docker/*.
    return max(matches, key=lambda match: (len(match[1]), match[0].backup), default=(None, ()))[0]


def descendant_rule(parts, scope, included):
    return next(
        (spec for spec, pattern in BROWSE_RULES[scope]
         if spec.backup == included and len(pattern) > len(parts) and matches_any(parts, (pattern,))),
        None,
    )


def live_browse_policy(scope, store, path, kind):
    if path.is_relative_to(store):
        return STORE_SPEC, False
    runtime_parts = path.relative_to(scope.runtime).parts if path.is_relative_to(scope.runtime) else None
    # A broad extra root containing the runtime still uses the registry inside
    # the runtime. An explicitly selected subtree of the runtime can add scope.
    configured = tuple(root for root in scope.configured_roots if root != scope.runtime
                       and (runtime_parts is None or root.is_relative_to(scope.runtime)))
    requested = configured if scope.web_target is None else (*configured, scope.web_target)
    previous_web = scope.runtime / PREVIOUS_WEB
    selected_previous_web = any(root.is_relative_to(previous_web) and
                                (path.is_relative_to(root) or root.is_relative_to(path)) for root in requested)
    rule = browse_rule(runtime_parts, "runtime", selected_previous_web) if runtime_parts is not None else None
    kb_parts = [path.relative_to(root).parts for root in sorted(scope.knowledge_roots) if path.is_relative_to(root)]
    excluded = next((spec for parts in kb_parts if (spec := browse_rule(parts, "knowledge")) is not None), None)
    if excluded or (rule and not rule.backup):
        return excluded or rule, False
    if kind == "dir" and rule and not rule.path.endswith("/"):
        return rule._replace(backup=False, category="excluded"), False

    spec = rule
    if scope.web_target is not None and path.is_relative_to(scope.web_target):
        spec = spec or ACTIVE_WEB_SPEC
    if any(path.is_relative_to(root) for root in configured):
        spec = spec or (CONFIGURED_KB_SPEC if kb_parts else EXTRA_ROOT_SPEC)
    partial = False
    if spec is None and kind == "dir":
        nested = descendant_rule(runtime_parts, "runtime", True) if runtime_parts is not None else None
        container = next((root for root in requested if root.is_relative_to(path)), None)
        if nested or container is not None:
            reason = ACTIVE_WEB_SPEC if container is not None and container == scope.web_target else EXTRA_ROOT_SPEC
            spec = RuntimePathSpec("", (nested or reason).category, True, True, "declared_parent",
                                   "Only the selected files and folders here are backed up.")
            partial = True
    if kind == "special":
        return SPECIAL_FILE_SPEC, False
    if not spec:
        return UNDECLARED_SPEC, False
    nested = kind == "dir" and (
        partial or store.is_relative_to(path)
        or (runtime_parts is not None and descendant_rule(runtime_parts, "runtime", False) is not None)
        or any(descendant_rule(parts, "knowledge", False) for parts in kb_parts)
        or any(root != path and root.is_relative_to(path) for root in scope.knowledge_roots)
        or (path != scope.runtime and scope.runtime.is_relative_to(path))
    )
    return spec, bool(nested)


def browse_entry(parts, name, kind, spec, *, has_children=False, has_nested_exclusions=False, **metrics):
    return {"name": name, "path": "/".join(parts), "kind": kind, "included": spec.backup,
            "hub_version_coupled": spec.hub_version_coupled, "category": spec.category,
            "purpose_key": spec.purpose_key, "purpose": spec.purpose, "has_children": has_children,
            "has_nested_exclusions": has_nested_exclusions, **metrics}


def browse_tree(parts, entries, root_labels):
    breadcrumbs = []
    for i, component in enumerate(parts):
        name = component
        if i == 0:
            name = root_labels.get(component, component[1:] if component.startswith("@@") else component)
        breadcrumbs.append({"name": name, "path": "/".join(parts[:i + 1])})
    entries.sort(key=lambda entry: (entry["kind"] != "dir", entry["name"].casefold(), entry["name"], entry["path"]))
    return {"path": "/".join(parts), "parent": "/".join(parts[:-1]), "breadcrumbs": breadcrumbs, "entries": entries}


DATABASE_PURPOSES = {
    "hub_database": ("Hub database", "Hub settings and data needed to recover from database migrations."),
    "manager_database": ("Local Manager database", "Assistant data stored in a separate Manager database."),
    "extra_database": ("Extra database", "A database explicitly selected for upgrade recovery."),
    "saved_database": ("Additional database", "A separate database dump saved with this backup."),
}
PROGRAM_PURPOSES = {
    "personad": ("Persona program", "hub_program", "The installed Persona program used for Hub recovery."),
    "persona-hub": ("Hub program", "hub_program", "The installed Hub program used for rollback."),
    "persona-manager": ("Manager program", "manager_program", "The installed Manager program used for rollback."),
}


def database_entry(index, role, **metrics):
    name, purpose = DATABASE_PURPOSES[role]
    spec = RuntimePathSpec("", "databases", True, True, role, purpose)
    return browse_entry((f"@database-{index}.dump",), name, "database", spec, **metrics)


def program_entry(field, name, *, artifact=None, **metrics):
    if field == "nodes":
        filename = f"node-{name}.gz"
        label, key, purpose = f"Node package ({name})", "node_package", "Matching Node program for this platform."
    else:
        filename = f"program-{name}.gz"
        label, key, purpose = PROGRAM_PURPOSES[name]
    spec = RuntimePathSpec("", "programs", True, True, key, purpose)
    return browse_entry(("@" + filename,), artifact or label, "program", spec, **metrics)


def live_browse_roots(scope):
    roots = {}
    for i, path in enumerate(sorted(set(scope.configured_roots)), 1):
        if path.is_relative_to(scope.runtime):
            continue
        if not path.is_dir():
            raise ValueError("configured backup root is not a directory")
        if path in scope.knowledge_roots:
            roots[f"@kb-{i}"] = (path, f"Knowledge base {i}")
        else:
            roots[f"@extra-{i}"] = (path, f"Additional backup folder {i}")
    return roots


def backup_scope(request):
    parts = browse_parts(request.get("path", ""))
    scope, databases = inventory(request, inspect=True)
    store = backup_store(request).resolve()
    refuse_store_around_roots(scope, store)
    roots = live_browse_roots(scope)
    labels = {name: root[1] for name, root in roots.items()}
    base, relative = scope.runtime, parts
    if parts and parts[0].startswith("@"):
        if parts[0].startswith("@@"):
            relative = (parts[0][1:], *parts[1:])
        elif parts[0] in roots:
            base, relative = roots[parts[0]][0], parts[1:]
        else:
            raise ValueError("unknown backup browse root")
    entries = []
    folder = base.joinpath(*relative)
    with browse_directory(base, relative) as directory, os.scandir(directory) as children:
        for child in children:
            try:
                browse_parts(child.name)
                info = child.stat(follow_symlinks=False)
            except (ValueError, FileNotFoundError):
                continue  # Unusable names or entries removed during the listing.
            kind = ("dir" if stat.S_ISDIR(info.st_mode) else "file" if stat.S_ISREG(info.st_mode)
                    else "symlink" if stat.S_ISLNK(info.st_mode) else "special")
            spec, nested = live_browse_policy(scope, store, folder / child.name, kind)
            child_parts = (*parts, child.name) if parts else runtime_browse_parts((child.name,))
            metrics = {"size": info.st_size} if kind == "file" else {}
            entries.append(browse_entry(child_parts, child.name, "file" if kind == "special" else kind, spec,
                                        has_children=kind == "dir", has_nested_exclusions=nested, **metrics))
    if not parts:
        entries.extend(database_entry(i, role) for i, role in enumerate(databases.values()))
        entries.extend(program_entry(field, name) for field, name, _ in recovery_program_paths(request))
        for ident, (path, name) in roots.items():
            spec, nested = live_browse_policy(scope, store, path, "dir")
            entries.append(browse_entry((ident,), name, "dir", spec,
                                        has_children=True, has_nested_exclusions=nested))
    return {"policy_version": BACKUP_POLICY_VERSION, **browse_tree(parts, entries, labels)}


def archived_runtime(request, roots, members):
    # Use the saved root inventory to identify the runtime. For a backup moved
    # to another installation, use its shallowest unique Hub config header.
    runtime = PurePosixPath(str(Path(request["runtime"]).resolve()))
    for i, root in enumerate(map(PurePosixPath, roots)):
        if runtime.is_relative_to(root):
            candidate = (f"root-{i}", *runtime.relative_to(root).parts)
            if any(member.isdir() and member.name == "/".join(candidate) for member in members):
                return candidate
    configs = [tuple(member.name.split("/")[:-1]) for member in members
               if member.isfile() and member.name.endswith("/hub.json")]
    if configs:
        shallowest = min(map(len, configs))
        candidates = [path for path in configs if len(path) == shallowest]
        if len(candidates) == 1:
            return candidates[0]
    return ("root-0",) if len(roots) == 1 else ()


def archived_browse_spec(parts, runtime):
    if not runtime or parts[:len(runtime)] != runtime:
        return SAVED_EXTRA_ROOT_SPEC
    relative = parts[len(runtime):]
    kb = relative[1:] if relative[:1] == ("data",) else None
    if relative[:1] == ("managers",) and relative[2:3] == ("data",):
        kb = relative[3:]
    spec = browse_rule(kb, "knowledge") if kb is not None else None
    spec = spec or browse_rule(relative, "runtime")
    if spec is None:
        spec = UNDECLARED_SPEC._replace(purpose="This path was saved in the snapshot and is undeclared in the current backup policy.")
    # Legacy backups can contain paths excluded by today's policy.
    return spec._replace(backup=True)


def archived_browse_tree(parts, members, roots, runtime):
    aliases = {f"root-{i}": f"@saved-root-{i + 1}" for i in range(len(roots))}
    labels = {alias: f"Additional saved folder {i}" for i, alias in enumerate(aliases.values(), 1)}
    selected_dir = not parts
    children, sizes, counts, nonempty = {}, defaultdict(int), defaultdict(int), set()
    for member in members:
        physical = tuple(member.name.split("/"))
        root, tail = physical[:1], physical[1:]
        logical = runtime_browse_parts(tail) if root == runtime else (aliases[root[0]], *tail)
        if logical == parts and member.isdir():
            selected_dir = True
        if logical[:len(parts)] != parts or len(logical) <= len(parts):
            continue
        child = logical[len(parts)]
        if len(logical) == len(parts) + 1:
            children[child] = member, physical
        else:
            nonempty.add(child)
            if member.isfile():
                sizes[child] += member.size
                counts[child] += 1
    if not selected_dir:
        raise ValueError("backup browse path is not an archived directory")
    entries = []
    for child, (member, physical) in children.items():
        kind = "dir" if member.isdir() else "symlink" if member.issym() else "file"
        name = labels.get(child, physical[-1]) if not parts else physical[-1]
        metrics = {"size": sizes[child], "file_count": counts[child]} if kind == "dir" else {}
        if kind == "file":
            metrics["size"] = member.size
        entries.append(browse_entry((*parts, child), name, kind, archived_browse_spec(physical, runtime),
                                    has_children=child in nonempty, **metrics))
    return entries, labels


def backup_entries(request):
    parts = browse_parts(request.get("path", ""))
    ident = request.get("backup_id")
    if not isinstance(ident, str) or not NAME.fullmatch(ident):
        raise ValueError("invalid snapshot ID")
    store = backup_store(request)
    with browse_directory(store.parent.resolve(), (store.name, ident)) as directory:
        manifest = read_manifest(store / ident, directory=directory)
        roots = manifest["roots"]
        with browse_file(directory, "files.tar.gz") as stream, tarfile.open(fileobj=stream, mode="r:gz") as archive:
            members = history_members(archive, roots)
        runtime = archived_runtime(request, roots, members)
        entries, labels = archived_browse_tree(parts, members, roots, runtime)
        if not parts:
            for field in ("programs", "nodes"):
                for name, info in manifest[field].items():
                    artifact = info["file"]
                    entries.append(program_entry(field, name, artifact=artifact, size=artifact_size(directory, artifact)))
            entries.extend(database_entry(i, "saved_database" if i else "hub_database",
                                          size=artifact_size(directory, f"database-{i}.dump"))
                           for i in range(manifest["databases"]))
    backup = backup_version_metadata(manifest)
    if "backup_policy_version" in manifest:
        backup["policy_version"] = manifest["backup_policy_version"]
    return {"backup": backup, **browse_tree(parts, entries, labels)}


class HistoryReader:
    def __init__(self, source, progress):
        self.source, self.progress = source, progress

    def read(self, size):
        chunk = self.source.read(size)
        self.progress.add_bytes(len(chunk))
        return chunk


def write_history_symlinks(archive, links, by_name):
    # Resolve source aliases using only the collected names. An excluded directory
    # or an alias leading outside the root is never consulted on the host.
    targets = {name: symlink_target(info) for name, info in links.items()}
    for name, info in links.items():
        target = targets[name]
        # Match the usual filesystem limit, including cycles with a growing suffix.
        for _ in range(40):
            path = PurePosixPath(target)
            alias = next((str(p) for p in (path, *path.parents) if str(p) in targets), None)
            if alias is None:
                break
            target = str(PurePosixPath(targets[alias]) / path.relative_to(alias))
        entry = by_name.get(target)
        if entry is None or not (entry.isfile() or entry.isdir() or entry.islnk()):
            raise BackupValidationError("archive_link", f"{name!r}: symlink target is not an archived file or directory")
        info.linkname = posixpath.relpath(target, posixpath.dirname(name))
        archive.addfile(info)


def archive_history(scope, excluded, target, progress):
    # The metadata-only pass skips the same subtrees as the archive pass.
    # Counters track regular files and uncompressed bytes entering the archive.
    declared = declared_runtime_paths(scope.runtime) if scope.runtime is not None else {}
    size = count = 0
    linked_inodes = set()
    for _, _, info in history_entries(scope, excluded, declared):
        if stat.S_ISREG(info.st_mode):
            if info.st_nlink > 1:
                inode = (info.st_dev, info.st_ino)
                if inode in linked_inodes:
                    continue
                linked_inodes.add(inode)
            size += info.st_size
            count += 1
    progress.update(force=True, bytes_done=0, bytes_total=size, item_done=0, item_total=count)
    written = 0
    by_name = {}
    links = {}
    root_paths = {f"root-{i}": str(root).rstrip("/") + "/" for i, root in enumerate(scope.roots)}
    with tarfile.open(target, "w:gz", compresslevel=zlib.Z_BEST_SPEED, dereference=False, copybufsize=1024 * 1024) as archive:
        for path, name, _ in history_entries(scope, excluded, declared):
            info = archive.gettarinfo(str(path), name)
            if info is None:
                continue
            archive_path(info.name)
            info.uid = info.gid = 0
            info.uname = info.gname = ""
            if info.issym():
                root = name.split("/")[0]
                prefix = root_paths[root]
                if info.linkname.startswith("/"):
                    # The root prefix comes from the resolved runtime (inventory() resolves
                    # the request runtime), while an absolute link's text may still spell an
                    # unresolved prefix whose parent path is a symlink (macOS /var -> /private/var,
                    # or a TMPDIR reached through a link). Resolve the target before the
                    # containment check so a link that stays inside the root after normalization
                    # is accepted through such a prefix. The archive keeps its canonical-spelling
                    # invariant: a traversal cancelled by ".." in the link text is rejected even
                    # when normalization would land inside the root (see symlink_target).
                    if ".." in PurePosixPath(info.linkname).parts:
                        raise BackupValidationError("archive_link", f"{name!r}: absolute symlink target uses a non-canonical '..' spelling")
                    root_path = Path(prefix.rstrip("/"))
                    try:
                        target_path = Path(info.linkname).resolve(strict=False)
                        target_relative = target_path.relative_to(root_path)
                    except (ValueError, OSError, RuntimeError):
                        raise BackupValidationError("archive_link", f"{name!r}: absolute symlink target is outside its history root")
                    relative = archive_path(target_relative.as_posix(), name)
                    info.linkname = posixpath.relpath(f"{root}/{relative}", posixpath.dirname(name))
                if scope.web_target is not None and path == scope.runtime / "web":
                    # The active bundle can be reached through a release alias
                    # in web.prev. Save the direct link to the selected subtree.
                    previous = (scope.runtime / PREVIOUS_WEB).relative_to(prefix)
                    if PurePosixPath(symlink_target(info)).is_relative_to(f"{root}/{previous}"):
                        if path.resolve() != scope.web_target:
                            raise BackupValidationError("archive_link", f"{name!r}: Web override changed during backup")
                        relative = scope.web_target.relative_to(prefix)
                        info.linkname = posixpath.relpath(f"{root}/{relative}", posixpath.dirname(name))
                links[name] = info
                continue
            if info.islnk():
                validate_hardlink(info, by_name)
            elif not (info.isfile() or info.isdir()):
                continue
            if info.isfile():
                with path.open("rb") as source:
                    archive.addfile(info, HistoryReader(source, progress))
                written += 1
                progress.update(item_done=written)
            else:
                archive.addfile(info)
            by_name[name] = info
        write_history_symlinks(archive, links, by_name)
    if written == 0:
        raise ValueError("no history or configuration files found")
    progress.emit(force=True)


@contextlib.contextmanager
def backup_preflight(request):
    backup = request["config"]["backup"]
    builtin = backup.get("builtin") is True
    scope, database_roles = inventory(request)
    databases = list(database_roles)
    database_envs = [database_environment(database) for database in databases]
    # The Hub pauses its own writers and says so (builtin); otherwise the
    # configured hooks must pause every writer this snapshot includes.
    if builtin:
        if backup.get("extra_databases") or backup.get("extra_roots"):
            raise ValueError("built-in writer pause cannot coordinate extra_databases or extra_roots; configure quiesce and resume commands")
        manager_root = scope.runtime / "managers"
        if manager_root.exists() and any(f.parent.name != "assistant" for f in manager_root.glob("*/manager.json")):
            raise ValueError("built-in writer pause cannot coordinate other local managers; configure quiesce and resume commands")
    elif not backup.get("quiesce") or not backup.get("resume"):
        raise ValueError("configure writer quiesce and resume commands before updating")
    retain = backup.get("retain") or 3
    if type(retain) is not int or not 1 <= retain <= 50:
        raise BackupValidationError("retention", "invalid snapshot retention")
    store = backup_store(request)
    resolved_store = store.resolve()
    refuse_store_around_roots(scope, resolved_store)
    store.mkdir(mode=0o700, parents=True, exist_ok=True)
    if store.is_symlink():
        raise BackupValidationError("directory", "linked backup directory")
    if store.stat().st_mode & 0o077:
        raise BackupValidationError("private_directory", "backup directory must be private (0700)")
    with (store / ".lock").open("a") as lock:
        lock_backup(lock)
        coordination = store / "coordination-pending.json"
        if os.path.lexists(coordination):
            raise BackupValidationError("coordination", "previous writer coordination needs recovery; inspect the retained marker")
        for stale in store.glob(".incomplete-*"):
            if stat.S_ISDIR(stale.lstat().st_mode):
                shutil.rmtree(stale)
                print("development backup: removed an incomplete snapshot from an earlier attempt", flush=True)
        yield scope, databases, database_envs, store, resolved_store, retain


def refuse_store_around_roots(scope, store):
    # The store is pruned during capture. It cannot replace a whole requested
    # root, even when that root shares an archive prefix with the runtime.
    roots = (*scope.roots, *scope.knowledge_roots, *scope.configured_roots, scope.web_target)
    if any(root is not None and root.is_relative_to(store) for root in roots):
        raise BackupValidationError("directory", "the backup directory may not be the runtime or contain a collected root")


def preflight(request):
    with backup_preflight(request) as (_, _, _, store, _, _):
        # An existing writable lock does not prove we can create a snapshot.
        with tempfile.TemporaryDirectory(prefix=".incomplete-", dir=store):
            return {}


def recovery_program_paths(request):
    for name, path in request.get("executables", {}).items():
        if name not in ("personad", "persona-hub", "persona-manager"):
            raise ValueError("unknown recovery program")
        yield "programs", name, Path(path)

    if not request.get("node_directory"):
        return
    node_dir = Path(request["node_directory"])
    if node_dir.is_symlink():
        raise ValueError("linked Node package directory")
    # Include matching packages even for platforms with no registered node.
    platforms = {p.name.removeprefix("personad-").removesuffix(".exe") for p in node_dir.glob("personad-*")}
    for platform in sorted(p for p in platforms if re.fullmatch(r"[a-z0-9]+-[a-z0-9]+", p)):
        path = node_dir / binary_name("personad", platform)
        if platform.startswith("windows-") and not path.exists():
            path = node_dir / ("personad-" + platform)  # earlier development builds
        if path.is_symlink() or not path.is_file():
            continue
        version = path.with_name(path.name + ".version")
        if version.exists() and version.read_text().strip() != request["from_version"]:
            continue
        yield "nodes", platform, path


def program_stamp(stream):
    info = os.fstat(stream.fileno())
    return info.st_size, info.st_mtime_ns


def archive_programs(sources, temporary, manifest):
    for field, name, source, stamp in sources:
        node = field == "nodes"
        artifact = temporary / (("node-" if node else "program-") + name + ".gz")
        host = manifest["programs"].get("personad")
        compare_host = node and name == manifest["platform"] and host is not None
        if compare_host and stream_digest(source) == host["sha256"]:
            # Keep both v1 names, including on stores without hard-link support.
            original = temporary / host["file"]
            try:
                os.link(original, artifact)
            except OSError as exc:
                if exc.errno not in (errno.EPERM, errno.EOPNOTSUPP, errno.ENOSYS, errno.EMLINK):
                    raise
                shutil.copyfile(original, artifact)
            native = host["sha256"]
            manifest["files"][artifact.name] = manifest["files"][host["file"]]
        else:
            if compare_host:
                source.seek(0)
            native = compress_program(source, artifact)
            manifest["files"][artifact.name] = digest(artifact)
        if program_stamp(source) != stamp:
            raise ValueError("installed program changed during backup")
        entry = {"file": artifact.name, "sha256": native}
        if not node:
            entry["target"] = source.name
        manifest[field][name] = entry


def snapshot(request, progress=None):
    backup = request["config"]["backup"]
    builtin = backup.get("builtin") is True
    progress = progress or Progress("backing_up")
    progress.step("preflight")
    # Recheck under the same lock held through publication. The build and idle
    # wait may have taken place since the early preflight released it.
    with backup_preflight(request) as (scope, databases, database_envs, store, resolved_store, retain):
        coordination = store / "coordination-pending.json"
        ident = "snapshot-" + datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%d%H%M%S%f") + "-" + request["candidate"]["commit"][:12]
        if not NAME.fullmatch(ident):
            raise ValueError("invalid snapshot commit")
        published = store / ident
        manifest = {"owner": OWNER, "id": ident, "commit": request["candidate"]["commit"],
                    "from_version": request.get("from_version", ""), "from_commit": request.get("from_commit", ""),
                    "from_build": request.get("from_build", 0), "from_updated_at": request.get("from_updated_at", ""),
                    "created_at": datetime.datetime.now(datetime.timezone.utc).isoformat(), "platform": request.get("platform", ""),
                    "roots": [str(p) for p in scope.roots], "databases": len(databases), "programs": {}, "nodes": {}, "files": {},
                    "backup_policy_version": BACKUP_POLICY_VERSION, "backup_scope": declared_backup_scope()}
        if request.get("from_hub_preflight"):
            manifest["hub_preflight"] = request["from_hub_preflight"]
        with tempfile.TemporaryDirectory(prefix=".incomplete-", dir=store) as staging, contextlib.ExitStack() as handles:
            temporary = Path(staging) / ident
            temporary.mkdir(mode=0o700)
            progress.step("quiesce")
            if not builtin:
                write_json(coordination, {"owner": OWNER, "snapshot": ident, "phase": "quiescing"})
                sync_dir(store)
            snapshot_error = None
            try:
                if builtin:
                    print("development backup: writers paused by the hub", flush=True)
                else:
                    print("development backup: pausing writers", flush=True)
                    run(backup["quiesce"], timeout=60)
                    # A writer could have changed a configured root since preflight.
                    # Decide exclusions against the configuration we actually archive.
                    paused_scope, paused_databases = inventory(request)
                    if paused_scope.roots != scope.roots or list(paused_databases) != databases:
                        raise ValueError("backup inventory changed while pausing writers")
                    scope = paused_scope
                    refuse_store_around_roots(scope, resolved_store)
                # Hooks must stop every DB/file writer in this snapshot's scope,
                # including independent managers, before returning successfully.
                progress.step("database_dump", item_done=0, item_total=len(database_envs), bytes_done=0)
                dumped = 0
                for i, database_env in enumerate(database_envs):
                    print(f"development backup: database {i}", flush=True)
                    target = temporary / f"database-{i}.dump"
                    # Parsed libpq fields go in the environment, never argv or the receipt.
                    dumped += dump_database(target, database_env, progress, dumped)
                    progress.update(item_done=i + 1)
                progress.emit(force=True)
                progress.step("archive_files")
                # Exclude the store in either spelling, even within a collected tree.
                print("development backup: configuration and history files", flush=True)
                archive_history(scope, {store, resolved_store}, temporary / "files.tar.gz", progress)
                # Effective environment overrides can differ from hub.json. Keep
                # restore DSNs only in this private backup, never in its manifest/API.
                write_json(temporary / "effective-databases.json", databases)
                # Pin the selected version across atomic package replacements on resume.
                sources = []
                for field, name, path in recovery_program_paths(request):
                    source = handles.enter_context(path.open("rb"))
                    sources.append((field, name, source, program_stamp(source)))
            except BaseException as exc:
                snapshot_error = exc
                print("development backup: snapshot failed: " + failure_detail(exc), file=sys.stderr, flush=True)
                raise
            finally:
                if builtin:
                    if snapshot_error is None:
                        progress.step("resume_writers")
                        if "capture_fd" in request:
                            os.write(request["capture_fd"], b"R")
                            if os.read(request["resumed_fd"], 1) != b"R":
                                raise ValueError("hub did not acknowledge writer resume")
                else:
                    # Even partially failed quiesce hooks can have stopped a writer.
                    # A failed resume preserves its marker and blocks adoption/retry.
                    with defer_cancellation() as cancelled:
                        if snapshot_error is None:
                            progress.step("resume_writers")
                        print("development backup: resuming writers", flush=True)
                        try:
                            run(backup["resume"], timeout=60)
                        except BaseException as exc:
                            if snapshot_error is not None:
                                progress.step("resume_writers")
                            print("development backup: resume failed: " + failure_detail(exc), file=sys.stderr, flush=True)
                            if snapshot_error is not None:
                                raise exc from snapshot_error
                            raise
                        coordination.unlink()
                        sync_dir(store)
                    if cancelled and snapshot_error is None:
                        raise Cancelled()
            lower_priority()
            progress.step("archive_programs")
            archive_programs(sources, temporary, manifest)
            handles.close()
            progress.step("verify_snapshot")
            # Hash the immutable dumps and history after releasing live writers.
            for path in temporary.iterdir():
                if path.name not in manifest["files"]:
                    manifest["files"][path.name] = digest(path)
            write_json(temporary / "manifest.json", manifest)
            for member in temporary.iterdir():
                sync_dir(member)
            sync_dir(temporary)
            verify(temporary, progress)
            os.rename(temporary, published)
            sync_dir(store)
            progress.emit(force=True)
            print("development backup: verified " + ident, flush=True)
        pruned = []
        owned = []
        for path in store.iterdir():
            if NAME.fullmatch(path.name) and not path.is_symlink():
                try:
                    verify(path)
                    owned.append(path)
                except (ValueError, OSError, json.JSONDecodeError):
                    pass  # Unknown/damaged data is retained for inspection.
        for old in sorted(owned)[:-retain]:
            print("development backup: cleaning " + old.name, flush=True)
            shutil.rmtree(old)
            pruned.append(old.name)
        sync_dir(store)
        return {"id": ident, "retained": min(len(owned), retain), "pruned": pruned}


def main():
    os.umask(0o077)
    if len(sys.argv) == 3 and sys.argv[1] == "verify":
        verify(Path(sys.argv[2]))
        print("Snapshot verified")
        return
    if len(sys.argv) == 4 and sys.argv[1] == "extract-history":
        extract_history(Path(sys.argv[2]), Path(sys.argv[3]))
        print("History extracted into the empty recovery directory")
        return
    request = json.load(sys.stdin)
    # No interactive credentials or indefinite network prompt in an updater.
    os.environ["GIT_TERMINAL_PROMPT"] = "0"
    signal.signal(signal.SIGINT, interrupt)
    signal.signal(signal.SIGTERM, interrupt)
    operation = request["operation"]
    action = {"resolve": resolve, "build": build, "preflight": preflight, "backup": snapshot,
              "backups": backups, "backup_scope": backup_scope, "backup_entries": backup_entries,
              "prepare_backup": prepare_backup}[operation]
    phase = {"build": "building", "backup": "backing_up", "prepare_backup": "applying_backup"}.get(operation)
    fd = request.get("progress_fd")
    try:
        if phase and type(fd) is int and fd > 2:
            progress = Progress(phase, progress_writer(fd))
            result = action(request, progress)
        else:
            result = action(request)
    except Exception as exc:
        if operation in ("preflight", "backup"):
            # Only a fixed reason code may cross into status. The private log
            # retains local details, including archive member names.
            failure = {"reason": backup_failure_reason(exc)}
            if isinstance(exc, subprocess.CalledProcessError):
                failure["exit_code"] = exc.returncode
            write_json(Path(request["result"]).with_name("failure.json"), failure)
        raise
    write_json(Path(request["result"]), result)


if __name__ == "__main__":
    try:
        main()
    except BaseException as exc:
        # Child output is in a private local log; no exception/DSN/argv enters the API.
        print("Development update helper failed: " + failure_detail(exc), file=sys.stderr)
        sys.exit(1)
