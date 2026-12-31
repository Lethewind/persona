#!/usr/bin/env python3
"""End-to-end check for extension scheduled jobs and alert categories (#13402, slice T13402-14).

    python3 scripts/ci/schedule-sample.py [--keep] [--evidence <file>]

It proves the issue's acceptance on a real throwaway hub with the `sdk/examples/reminders` sample, reusing the
sandbox helpers of scripts/ci/core-only-smoke.py and the CLI/hub helpers of scripts/ci/core-sample.py (a core-only
build, a disposable Postgres, a temporary HOME, clean `env -i` personad calls bound by --expect-home/--expect-hub):

  armed     after install, GET /api/v1/extensions/reminders/-/ carries the two schedules with state on and a
            next_run; the stretch rule words are non-empty in en and ja (Accept-Language)
  fires     the stretch job is forced due with SQL on the database clock (next_due = now()); its last_run reaches
            ok within 60 s and run #1 is recorded
  switch    `persona-hub hub switch --binary <sandbox persona-hub> --hub-only` performs the blue-green switch
            against the sandbox edge (exit 0, health and the schedules answer return); stretch is forced again and
            run #2 completes with a different run id
  crash     the hub's process group is SIGKILLed (edge, slot, manager and the sample program), the hub is started
            again with the same home and database, stretch is forced and run #3 completes
  durable   the check job (cron, durable) is set to slow_seconds 6; it is forced and observed running with attempt 1
            and its run id; the hub is SIGKILLed mid-run, restarted, and the dead lease is expired with SQL
            (lease_until = now()); the check's last_run reaches ok at attempt 2 with the SAME run id
  no dup    the sample's runs.jsonl (data_dir from `personad extension show reminders`) has every (job, run,
            attempt) exactly once, the stretch lines are exactly runs #1-#3, and no two runs of one job overlap
  mute      with always_send true the stretch category is switched off, then stretch is scheduled 3 s ahead on the
            database clock and the scheduler loop is woken via a no-op config save so scheduleWait arms its real
            timer directly for next_due; the stretch run's runs.jsonl line records sent:false and reason "muted"
            (the hub enforces the category mute); once the host records last_run ok, the switch is put back on
  measure   the last stretch run's details carry start_delay_ms and duration_ms and its runs.jsonl line carries
            notify_ms (the alert handoff); start delay must be under 5000 ms and notify handoff under 1000 ms; all
            three numbers are written to --evidence as JSON
  uninstall `personad extension uninstall reminders`; SELECT count(*) FROM extension_schedules WHERE
            extension='reminders' is 0

Time is moved only through SQL in the throwaway database; the sample's slow_seconds/always_send are ordinary
manifest configuration, and no product code carries a test-only time knob. The hub keeps its own database and the
built-in manager its own (`managers/assistant/manager.json` `database_name`, default `persona_manager`; the script
finds the database that actually holds `extension_schedules`), so every schedule SQL targets the manager database.
Every wait goes through wait_for with a timeout; the test phases share an 840 s budget. Prints exactly one
PASS / FAIL / TIMEOUT verdict line. Needs Go and Docker (DOCKER names another client, e.g. a local docker-compatible
Postgres fixture shim).
"""
import argparse
import concurrent.futures
import importlib.util
import json
import os
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SAMPLE = "sdk/examples/reminders"
ID = "reminders"
JOB_STRETCH = "stretch"
JOB_CHECK = "check"
CATEGORY = "stretch"
DB = "persona"
OVERALL_BUDGET_S = 840

_spec = importlib.util.spec_from_file_location("core_only_smoke", ROOT / "scripts/ci/core-only-smoke.py")
smoke = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(smoke)

# Reuse core-sample's sandbox CLI/hub helpers (its main() is guarded, so importing it has no side effect).
_spec_cs = importlib.util.spec_from_file_location("core_sample", ROOT / "scripts/ci/core-sample.py")
cs = importlib.util.module_from_spec(_spec_cs)
_spec_cs.loader.exec_module(cs)

Failed, TimedOut, check = smoke.Failed, smoke.TimedOut, smoke.check
DOCKER = smoke.DOCKER

DETAIL_PATH = f"/api/v1/extensions/{ID}/-/"
CONFIG_PATH = f"/api/v1/extensions/{ID}/-/config"
CATEGORY_PATH = f"/api/v1/extensions/{ID}/-/contributions/notification_categories/{CATEGORY}"
CATEGORIES_PATH = "/api/v1/extensions/-/notification-categories"


def parse_ts(value):
    """Parse an RFC 3339 timestamp (Go emits RFC3339Nano, often with a trailing Z)."""
    if not value:
        return None
    return datetime.fromisoformat(str(value).replace("Z", "+00:00"))


class ScheduleE2E:
    def __init__(self, args):
        self.args = args
        self.work = Path(tempfile.mkdtemp(prefix="persona-schedule-e2e."))
        self.bindir = self.work / "bin"
        self.home = self.work / "home"
        self.log = self.work / "hub.log"
        self.container = "persona-schedule-" + secrets.token_hex(4)
        self.hub = None
        self.env = None
        self.base = None
        self.token = None
        self.port = None
        self._mgr_db = None
        self.run_log = None
        self.deadline = time.monotonic() + OVERALL_BUDGET_S
        self.started = time.monotonic()
        self.evidence = {
            "issue": 13402,
            "slice": "T13402-14",
            "date": time.strftime("%Y-%m-%d", time.gmtime()),
            "command": "python3 scripts/ci/schedule-sample.py --evidence <file>",
            "docker_client": DOCKER,
            "run_ids": {},
            "rule_text": {},
            "latency_ms": {},
            "checks": [],
        }

    # ---- small helpers -------------------------------------------------

    def note(self, what):
        self.evidence["checks"].append(what)
        print(f"  - {what}", flush=True)

    def wait(self, what, seconds, probe, interval=0.25):
        remaining = self.deadline - time.monotonic()
        seconds = max(1, min(seconds, remaining))
        deadline = time.monotonic() + seconds
        while True:
            try:
                if probe():
                    return
            except (OSError, Exception) as exc:
                if isinstance(exc, (Failed, TimedOut)):
                    raise
            if time.monotonic() > deadline:
                raise TimedOut(what)
            time.sleep(interval)

    def wake_scheduler(self):
        """Wake Manager.scheduleLoop after an out-of-band SQL next_due/lease_until update without waiting up to 30 s
        for the idle scheduleTick. Toggling the stretch notification category off then immediately on triggers
        Registry.SetContribution -> OnChange -> scheduleRegistryChanged -> schedulesChanged() without pausing or
        re-arming any schedule row."""
        self.put_category(False)
        self.put_category(True)

    def docker(self, *args, timeout=60):
        return smoke.run([DOCKER, *args], timeout)

    def psql(self, statement, database, scalar=False):
        args = ["exec", self.container, "psql", "-U", "persona", "-d", database,
                "-v", "ON_ERROR_STOP=1"]
        if scalar:
            args += ["-Atc", statement]
        else:
            args += ["-c", statement]
        r = self.docker(*args, timeout=30)
        if r.returncode != 0:
            raise Failed(f"SQL failed on {database}: {statement[:120]}: "
                         f"{(r.stdout + r.stderr).strip()[-800:]}")
        return r.stdout.strip() if scalar else None

    def _has_schedules_table(self, database):
        try:
            return self.psql("select to_regclass('public.extension_schedules') is not null",
                             database, scalar=True) == "t"
        except Failed:
            return False

    def manager_database(self):
        """The built-in manager's own database (the split topology is the default on a fresh hub): the name in
        managers/assistant/manager.json, verified by the extension_schedules table, with a scan of every database
        as the fallback. The hub's own database (DB) never holds the manager migrations."""
        if self._mgr_db:
            return self._mgr_db
        candidates = []
        if self.env is not None:
            manager_json = Path(self.env["PERSONA_HOME"]) / "managers" / "assistant" / "manager.json"
            if manager_json.exists():
                try:
                    name = json.loads(manager_json.read_text()).get("database_name")
                    if name:
                        candidates.append(str(name))
                except (ValueError, OSError):
                    pass
        candidates.append("persona_manager")
        for name in dict.fromkeys(candidates):
            if self._has_schedules_table(name):
                self._mgr_db = name
                return name
        databases = self.psql("select datname from pg_database where not datistemplate", DB, scalar=True).split()
        for name in databases:
            if self._has_schedules_table(name):
                self._mgr_db = name
                return name
        raise Failed("no database in the throwaway Postgres holds extension_schedules")

    def sql(self, statement, scalar=False):
        return self.psql(statement, self.manager_database(), scalar=scalar)

    def force_due(self, contribution, *, wake=True):
        """Move one job's next due to now() + 2 s (or now() when wake=False) on the database clock and wake
        scheduleLoop so scheduleWait arms its real timer right after the wake write settles."""
        if wake:
            # 2 s ahead guarantees put_category(False) does not claim immediately and then have put_category(True)'s
            # settingsEpoch bump interrupt the run; scheduleWait arms its real timer and dispatches cleanly once quiet.
            self.sql(f"UPDATE extension_schedules SET next_due = now() + interval '2 seconds' "
                     f"WHERE extension='{ID}' AND contribution='{contribution}'")
            self.wake_scheduler()
        else:
            self.sql(f"UPDATE extension_schedules SET next_due = now() "
                     f"WHERE extension='{ID}' AND contribution='{contribution}'")

    def schedule_due_in(self, contribution, seconds, *, wake=False):
        """Move one job's next due to now() + seconds on the database clock."""
        self.sql(f"UPDATE extension_schedules SET next_due = now() + interval '{int(seconds)} seconds' "
                 f"WHERE extension='{ID}' AND contribution='{contribution}'")
        if wake:
            self.wake_scheduler()

    def rows_count(self):
        out = self.sql(f"SELECT count(*) FROM extension_schedules WHERE extension='{ID}'", scalar=True)
        return int(out or "0")

    def call(self, method, path, body=None, lang="en"):
        return cs.call(self.base, self.token, method, path, body=body, lang=lang)

    def detail(self, lang="en"):
        status, body = self.call("GET", DETAIL_PATH, lang=lang)
        check(status == 200 and isinstance(body, dict), f"GET {DETAIL_PATH} ({lang}): {status} {str(body)[:300]}")
        return body

    @staticmethod
    def schedule_row(detail, contribution):
        for row in detail.get("schedules") or []:
            if row.get("id") == contribution:
                return row
        return None

    def healthy(self, proc):
        if proc is not None and proc.poll() is not None:
            return False
        try:
            status, body = smoke.http(self.base + "/api/v1/health")
            return status == 200 and json.loads(body).get("ok") is True
        except (OSError, ValueError):
            return False

    def wait_health(self, proc, seconds=90):
        self.wait("hub health", seconds, lambda: self.healthy(proc))

    def wait_schedule(self, contribution, predicate, seconds, lang="en", what=None):
        def probe():
            try:
                status, body = self.call("GET", DETAIL_PATH, lang=lang)
            except OSError:
                return False
            if status != 200 or not isinstance(body, dict):
                return False
            row = self.schedule_row(body, contribution)
            return bool(row and predicate(row))

        self.wait(what or f"schedule {contribution}", seconds, probe)
        return self.schedule_row(self.detail(lang), contribution)

    def wait_last_run(self, contribution, status=None, attempt=None, run=None, after=None,
                      seconds=60, what=None):
        def probe():
            try:
                body = self.detail()
            except (Failed, OSError):
                return False
            row = self.schedule_row(body, contribution)
            last = (row or {}).get("last_run")
            if not last:
                return False
            if status is not None and last.get("status") != status:
                return False
            if attempt is not None and last.get("attempt") != attempt:
                return False
            if run is not None and last.get("run") != run:
                return False
            if after is not None and last.get("run") == after:
                return False
            return True

        self.wait(what or f"{contribution} last_run {status or 'any'}", seconds, probe)
        row = self.schedule_row(self.detail(), contribution)
        return row["last_run"]

    @staticmethod
    def extension_config(detail):
        config = detail.get("config") or {}
        if isinstance(config, str):
            config = json.loads(config)
        return config

    def put_config(self, updates):
        detail = self.detail()
        config = self.extension_config(detail)
        config.update(updates)
        status, out = self.call("PUT", CONFIG_PATH,
                                 {"config": config, "expected_revision": detail.get("revision", "")})
        check(status == 200, f"PUT config {updates}: {status} {str(out)[:500]}")
        return out

    def put_category(self, enabled):
        status, out = self.call("PUT", CATEGORY_PATH, {"enabled": enabled})
        check(status == 200, f"PUT category {CATEGORY} enabled={enabled}: {status} {str(out)[:500]}")

    def category(self):
        status, body = self.call("GET", CATEGORIES_PATH)
        if status != 200 or not isinstance(body, dict):
            return None
        for cat in body.get("categories") or []:
            if cat.get("extension") == ID and cat.get("id") == CATEGORY:
                return cat
        return None

    def wait_category(self, enabled, seconds=30):
        self.wait(f"category {CATEGORY} enabled={enabled}", seconds,
                  lambda: (self.category() or {}).get("enabled") is enabled)
        return self.category()

    def run_hub_cli(self, args, timeout=300):
        """Run a sandbox persona-hub command with the same clean environment as the personad helpers."""
        cmd = ["env", "-i"] + [f"{k}={v}" for k, v in self.env.items()] + \
              [str(self.bindir / "persona-hub")] + args
        r = smoke.run(cmd, timeout, cwd=self.work, stdin=subprocess.DEVNULL)
        return r.returncode, (r.stdout + r.stderr).strip()

    def reap_work_processes(self, timeout=15):
        """SIGKILL any surviving sandbox processes (hub slot, manager, extension programs) scoped to self.work."""
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            r = smoke.run(["pgrep", "-f", str(self.work)], 10)
            pids = [int(p) for p in r.stdout.split() if p.isdigit() and int(p) != os.getpid()]
            if not pids:
                return
            for pid in pids:
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            time.sleep(0.5)

    def crash_hub(self, proc):
        """SIGKILL the hub's process group (edge + slot + manager + extension programs) and reap survivors."""
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        try:
            proc.wait(15)
        except subprocess.TimeoutExpired:
            pass
        self.reap_work_processes(timeout=15)

    def start_hub(self):
        self.hub = cs.start_hub(self.bindir, self.home, self.work, self.log)
        return self.hub

    def run_log_path(self):
        """The sample's runs.jsonl from `personad extension show reminders` (data_dir is the manager's)."""
        code, out = cs.run_personad(self.bindir, self.env, self.work, "extension", "show", ID, timeout=120)
        check(code == 0, f"personad extension show {ID}: exit {code}: {out[-1200:]}")
        start, end = out.find("{"), out.rfind("}")
        check(start >= 0 and end > start, f"extension show printed no JSON: {out[-800:]}")
        shown = json.loads(out[start:end + 1])
        data_dir = shown.get("data_dir") or str(self.home / ".persona" / "extensions" / "data" / ID)
        return Path(data_dir) / "runs.jsonl"

    @staticmethod
    def read_records(path):
        if not path.exists():
            return []
        records = []
        for line in path.read_text().splitlines():
            line = line.strip()
            if line:
                records.append(json.loads(line))
        return records

    # ---- phases --------------------------------------------------------

    def setup(self):
        # Build only the 3 hub/CLI programs this gate runs (skip persona-node), start Postgres, and run the
        # reminders sample's unit tests concurrently on a temp copy so the checkout gets no build output.
        src = self.work / "src"
        sample = src / SAMPLE
        platform_holder: list[str] = []

        def prepare_and_test_sample():
            shutil.copytree(ROOT / "sdk" / "go", src / "sdk" / "go")
            shutil.copytree(ROOT / SAMPLE, sample, ignore=shutil.ignore_patterns("bin", "dist"))
            platform_holder.append("-".join(smoke.run(["go", "env", "GOOS", "GOARCH"], 30).stdout.split()))
            r = smoke.run(["go", "test", "-ldflags=-w", "-count=1", "./..."], 600, cwd=sample,
                          env=dict(os.environ, GOFLAGS="-mod=mod"))
            check(r.returncode == 0, f"the reminders sample's go test: {(r.stdout + r.stderr)[-1500:]}")

        with concurrent.futures.ThreadPoolExecutor(max_workers=3) as prep_pool:
            build_fut = prep_pool.submit(smoke.build, "persona_core_only", self.bindir,
                                         ("personad", "persona-hub", "persona-manager"))
            pg_fut = prep_pool.submit(smoke.postgres, self.container)
            sample_fut = prep_pool.submit(prepare_and_test_sample)
            build_fut.result()
            print(f"built the core-only programs in {time.monotonic() - self.started:.0f}s", flush=True)
            database = pg_fut.result()
            sample_fut.result()
        self.port, self.token = smoke.free_port(), secrets.token_hex(24)
        smoke.write_hub_json(self.home, self.port, self.token, database)
        self.base = f"http://127.0.0.1:{self.port}"
        self.env = cs.cli_env(self.home)
        platform = platform_holder[0]

        def pack_sample():
            cs.personad(self.bindir, self.env, sample, "extension", "test")
            cs.personad(self.bindir, self.env, sample, "extension", "pack", "--platforms", platform)
            pkg = sample / "dist" / f"{ID}-0.1.0.tar.gz"
            check(pkg.exists(), f"pack wrote no {pkg.name}")
            return pkg

        # Overlap offline `personad extension test` + `pack` with hub startup and readiness.
        self.start_hub()
        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as start_pool:
            health_fut = start_pool.submit(self.wait_health, self.hub)
            pack_fut = start_pool.submit(pack_sample)
            health_fut.result()
            package = pack_fut.result()
        resolved = json.loads((Path(self.env["PERSONA_HOME"]) / "hub.json").read_text())["listen"]
        check(resolved == f"127.0.0.1:{self.port}",
              f"personad would reach {resolved}, not the test hub 127.0.0.1:{self.port}")
        print(f"core-only hub on {resolved} (PERSONA_HOME={self.env['PERSONA_HOME']}), container {self.container}",
              flush=True)
        cs.confirm_target(self.bindir, self.env, sample, resolved)
        cs.write(self.bindir, self.env, sample, resolved, "extension", "install", str(package), "--yes")
        self.note("reminders packed and installed with every write bound to the sandbox target")

    def armed(self):
        stretch = self.wait_schedule(
            JOB_STRETCH, lambda s: s.get("state") == "on" and bool(s.get("next_run")), 120,
            what="the stretch schedule armed with a next_run")
        check(stretch["rule"]["kind"] == "interval" and stretch["rule"].get("every_minutes") == 60,
              f"stretch rule is not every 60 minutes: {stretch.get('rule')}")
        check(bool(stretch.get("durable")) is False, "the stretch job must be non-durable")
        check(bool(stretch.get("rule_text")), "stretch rule_text is empty in en")
        for lang in ("en", "ja"):
            row = self.schedule_row(self.detail(lang), JOB_STRETCH)
            words = (row or {}).get("rule_text") or ""
            check(bool(words.strip()), f"stretch rule_text is empty in {lang}")
            self.evidence["rule_text"][lang] = words
        check(self.schedule_row(self.detail(), JOB_CHECK).get("durable") is True,
              "the check job must be durable")
        check(self.schedule_row(self.detail(), JOB_CHECK)["rule"]["kind"] == "cron",
              "the check job must be a cron rule")
        # Push check's next_due out of the test window so a CI run crossing 09:00 UTC Mon-Fri cannot fire a
        # natural check run before durable_check() explicitly forces it.
        self.schedule_due_in(JOB_CHECK, 24 * 3600)
        self.note(f"armed: stretch every 60 min ({self.evidence['rule_text'].get('en')!r} / "
                  f"{self.evidence['rule_text'].get('ja')!r}); check durable cron")

    def fire_run_one(self):
        self.force_due(JOB_STRETCH)
        last = self.wait_last_run(JOB_STRETCH, status="ok", seconds=60, what="stretch run #1 ok within 60 s")
        run1 = last["run"]
        self.evidence["run_ids"]["stretch_1"] = run1
        check(last.get("attempt") == 1, f"run #1 attempt {last.get('attempt')}")
        self.note(f"run #1 stretch ok: run={run1} attempt=1 "
                  f"start_delay={last.get('start_delay_ms')}ms duration={last.get('duration_ms')}ms")
        return run1

    def switch_and_run_two(self, run1):
        code, out = self.run_hub_cli(["hub", "switch", "--binary", str(self.bindir / "persona-hub"),
                                      "--hub-only", "--timeout", "3m"], timeout=300)
        check(code == 0, f"persona-hub hub switch exited {code}: {out[-1500:]}")
        check("done" in out.lower(), f"the switch printed no completion line: {out[-800:]}")
        print(f"blue-green switch: {out.splitlines()[-1] if out else 'ok'}", flush=True)
        self.wait_health(self.hub, 90)
        self.wait_schedule(JOB_STRETCH, lambda s: s.get("state") == "on" and bool(s.get("next_run")), 90,
                           what="stretch schedules answer after the switch")
        self.force_due(JOB_STRETCH)
        last = self.wait_last_run(JOB_STRETCH, status="ok", after=run1, seconds=90,
                                  what="stretch run #2 ok after the switch")
        run2 = last["run"]
        check(run2 != run1, f"run #2 reused run id {run1} across the switch")
        self.evidence["run_ids"]["stretch_2"] = run2
        self.note(f"run #2 stretch ok across the blue-green switch: run={run2} (different from {run1})")
        return run2

    def crash_and_run_three(self, run2):
        self.crash_hub(self.hub)
        self.hub = None
        self.start_hub()
        self.wait_health(self.hub, 90)
        self.wait_schedule(JOB_STRETCH, lambda s: s.get("state") == "on" and bool(s.get("next_run")), 90,
                           what="stretch schedules answer after the crash restart")
        self.force_due(JOB_STRETCH)
        last = self.wait_last_run(JOB_STRETCH, status="ok", after=run2, seconds=90,
                                  what="stretch run #3 ok after the SIGKILL restart")
        run3 = last["run"]
        check(run3 != run2 and run3 != self.evidence["run_ids"]["stretch_1"],
              f"run #3 reused a run id: {run3}")
        self.evidence["run_ids"]["stretch_3"] = run3
        self.note(f"run #3 stretch ok after SIGKILL restart: run={run3}")
        return run3

    def durable_check(self):
        # 6 s is ample to observe status=running and SIGKILL mid-flight while keeping the attempt-2 retry fast.
        self.put_config({"slow_seconds": 6})
        self.force_due(JOB_CHECK)
        running = self.wait_last_run(JOB_CHECK, status="running", seconds=60,
                                      what="the durable check is running mid-slow-wait")
        run_check = running["run"]
        check(running.get("attempt") == 1, f"interrupted check attempt {running.get('attempt')}, want 1")
        self.evidence["run_ids"]["check_interrupted"] = run_check
        self.note(f"durable check attempt 1 running: run={run_check} (slow_seconds=6)")

        # Crash the hub while the 6 s wait is in flight, expire the dead lease in SQL before starting the hub so the
        # restarted manager's initial reconcile + runDue claims the open occurrence immediately on startup (the crash
        # rule otherwise waits out the 3 min lease), with no extra config mutation that could bump settingsEpoch while
        # attempt 2 is already in flight.
        self.crash_hub(self.hub)
        self.hub = None
        self.sql(f"UPDATE extension_schedules SET lease_until = now() "
                 f"WHERE extension='{ID}' AND contribution='{JOB_CHECK}'")
        self.start_hub()
        self.wait_health(self.hub, 90)
        self.wait_schedule(JOB_CHECK, lambda s: s.get("state") == "on", 90,
                           what="check schedule answers after the durable crash restart")
        retried = self.wait_last_run(JOB_CHECK, status="ok", attempt=2, run=run_check, seconds=150,
                                     what="check attempt 2 ok with the same run id")
        check(retried.get("attempt") == 2, f"check retry attempt {retried.get('attempt')}, want 2")
        check(retried.get("run") == run_check,
              f"durable retry changed run id: {retried.get('run')} != {run_check}")
        self.evidence["run_ids"]["check_retry"] = retried["run"]
        self.note(f"durable check completed at attempt 2 with the same run id {run_check}")
        self.put_config({"slow_seconds": 0})

    def verify_no_duplicates(self, run1, run2, run3):
        path = self.run_log_path()
        self.run_log = path
        self.wait("runs.jsonl with the four expected lines", 30,
                  lambda: len(self.read_records(path)) >= 4)
        records = self.read_records(path)
        keys = [(r.get("job"), r.get("run"), r.get("attempt")) for r in records]
        check(len(keys) == len(set(keys)), f"runs.jsonl has a duplicate (job, run, attempt): {keys}")

        stretch = [r for r in records if r.get("job") == JOB_STRETCH]
        stretch_runs = [r.get("run") for r in stretch]
        check(stretch_runs == [run1, run2, run3],
              f"stretch runs in runs.jsonl {stretch_runs} are not exactly #1-#3 {[run1, run2, run3]}")
        check(all(r.get("attempt") == 1 for r in stretch), "a stretch run has an unexpected attempt")

        checks = [r for r in records if r.get("job") == JOB_CHECK]
        check(len(checks) == 1, f"runs.jsonl has {len(checks)} check lines, want exactly the attempt-2 line")
        check(checks[0].get("run") == self.evidence["run_ids"]["check_interrupted"]
              and checks[0].get("attempt") == 2,
              f"the check line is not the attempt-2 retry of the interrupted run: {checks[0]}")

        # No two runs of one job overlap on the sample's own received/finished intervals.
        for job in (JOB_STRETCH, JOB_CHECK):
            rs = sorted((r for r in records if r.get("job") == job),
                        key=lambda r: parse_ts(r.get("received_at")) or datetime.min.replace(tzinfo=timezone.utc))
            for prev, cur in zip(rs, rs[1:]):
                p_end = parse_ts(prev.get("finished_at"))
                c_start = parse_ts(cur.get("received_at"))
                check(p_end is not None and c_start is not None and c_start >= p_end,
                      f"overlapping {job} runs: {prev.get('run')} [{prev.get('received_at')}..{prev.get('finished_at')}] "
                      f"vs {cur.get('run')} [{cur.get('received_at')}..{cur.get('finished_at')}]")
        self.note(f"no duplicates in {path}: {len(records)} lines, (job,run,attempt) unique, no overlaps")
        return records

    def verify_mute_and_measure(self, records):
        # Follow the spec write order: set always_send first, schedule stretch 3 s ahead on the database clock,
        # then switch the stretch alert category off. PUT category=False commits SetContribution -> OnChange ->
        # scheduleRegistryChanged -> schedulesChanged(), synchronously finishing applyRuntime and sendReport before
        # returning HTTP 200 and waking scheduleLoop so scheduleWait immediately arms its real timer for next_due
        # (within one tick) with an honest start_delay_ms and zero applyRuntime/tick race.
        self.put_config({"always_send": True})
        before = len(records)
        self.schedule_due_in(JOB_STRETCH, 3)
        self.put_category(False)
        cat = self.wait_category(False, 30)
        check(cat is not None and cat.get("can_disable") is True, f"category switch view: {cat}")

        def mute_settled():
            try:
                d = self.detail()
            except (Failed, OSError):
                return False
            cfg = self.extension_config(d)
            row = self.schedule_row(d, JOB_STRETCH)
            return (cfg.get("always_send") is True
                    and row is not None and row.get("state") == "on"
                    and d.get("status") not in ("disabled", "needs_setup", "incompatible", "error"))

        self.wait("reminders config and muted category settled", 30, mute_settled)

        def muted_line():
            lines = self.read_records(self.run_log)
            return next((r for r in lines[before:] if r.get("reason") == "muted"), None)

        self.wait("the muted stretch run line (reason=muted)", 90, lambda: muted_line() is not None)
        muted = muted_line()
        check(muted.get("sent") is False, f"muted line sent is not false: {muted}")
        notify_ms = muted.get("notify_ms")
        check(isinstance(notify_ms, int), f"the muted line has no integer notify_ms: {muted}")
        self.evidence["run_ids"]["muted"] = muted.get("run")
        self.note(f"muted stretch run {muted.get('run')}: sent=false reason=muted notify_ms={notify_ms}")

        # Wait for FinishExtensionScheduleRun to commit status=ok BEFORE toggling the category back on, so
        # put_category(True)'s applyRuntime cannot race the post-call runtimeAt/Finish check.
        self.wait_last_run(JOB_STRETCH, status="ok", run=muted.get("run"), seconds=30,
                           what=f"muted stretch run {muted.get('run')} recorded ok")

        # Switch the category back on as the spec's last mute step.
        self.put_category(True)
        self.wait_category(True, 30)

        # The three latency numbers for the SAME last stretch occurrence: host details (start/run) and the sample's
        # handoff timing (notify).
        stretch = self.schedule_row(self.detail(), JOB_STRETCH)
        last = (stretch or {}).get("last_run") or {}
        check(last.get("run") == muted.get("run") and last.get("status") == "ok",
              f"the details' last stretch run {last} does not match finished muted run {muted.get('run')}")
        start_delay = last.get("start_delay_ms")
        duration = last.get("duration_ms")
        check(isinstance(start_delay, int), f"last run has no integer start_delay_ms: {last}")
        check(isinstance(duration, int), f"last run has no integer duration_ms: {last}")
        check(0 <= start_delay < 5000, f"start delay {start_delay} ms is not in [0, 5000) ms after the scheduled due")
        check(duration >= 0, f"duration {duration} ms is negative")
        check(0 <= notify_ms < 1000, f"alert handoff {notify_ms} ms is not in [0, 1000) ms")
        self.evidence["latency_ms"] = {
            "start_delay_ms": start_delay,
            "duration_ms": duration,
            "notify_ms": notify_ms,
            "bound_start_delay_max_ms": 5000,
            "bound_notify_max_ms": 1000,
        }
        self.note(f"latencies for run {muted.get('run')}: start_delay={start_delay}ms "
                  f"(<5000), duration={duration}ms, notify={notify_ms}ms (<1000)")

    def verify_uninstall(self):
        cs.confirm_target(self.bindir, self.env, self.work, self.base.replace("http://", ""))
        cs.write(self.bindir, self.env, self.work, self.base.replace("http://", ""),
                 "extension", "uninstall", ID)
        self.wait("extension_schedules rows deleted by uninstall", 30, lambda: self.rows_count() == 0)
        count = self.rows_count()
        check(count == 0, f"after uninstall extension_schedules has {count} rows for {ID}")
        self.note("uninstall removed the reminders extension and its extension_schedules rows (count 0)")

    def write_evidence(self, verdict):
        self.evidence["verdict"] = verdict
        self.evidence["elapsed_s"] = round(time.monotonic() - self.started, 1)
        if self.args.evidence:
            Path(self.args.evidence).write_text(json.dumps(self.evidence, ensure_ascii=False, indent=2) + "\n")
            print(f"evidence written to {self.args.evidence}", flush=True)

    def cleanup(self):
        if self.hub is not None and self.hub.poll() is None:
            try:
                os.killpg(self.hub.pid, signal.SIGKILL)
                self.hub.wait(10)
            except (ProcessLookupError, subprocess.TimeoutExpired):
                pass
        try:
            self.reap_work_processes(timeout=15)
        except TimedOut:
            pass
        subprocess.run([DOCKER, "rm", "-fv", self.container], capture_output=True, timeout=60)
        if self.args.keep:
            print(f"kept {self.work}", flush=True)
        else:
            shutil.rmtree(self.work, ignore_errors=True)

    def run(self):
        started = time.monotonic()
        try:
            self.setup()
            self.armed()
            run1 = self.fire_run_one()
            run2 = self.switch_and_run_two(run1)
            run3 = self.crash_and_run_three(run2)
            self.durable_check()
            records = self.verify_no_duplicates(run1, run2, run3)
            self.verify_mute_and_measure(records)
            self.verify_uninstall()
            smoke.stop_hub(self.hub, self.bindir)
            self.hub = None
            self.write_evidence("PASS")
            lat = self.evidence["latency_ms"]
            print(f"PASS schedule sample: {ID} fired once per forced occurrence -- runs {run1[:20]}… (initial), "
                  f"{self.evidence['run_ids']['stretch_2'][:20]}… (blue-green switch), "
                  f"{run3[:20]}… (SIGKILL restart); durable check {self.evidence['run_ids']['check_interrupted'][:20]}… "
                  f"retried at attempt 2 with the same run id; no duplicate (job,run,attempt) and no overlap in "
                  f"runs.jsonl; category {CATEGORY} mute answered sent:false reason=muted; uninstall deleted the "
                  f"schedule rows; latencies start_delay={lat.get('start_delay_ms')}ms duration={lat.get('duration_ms')}ms "
                  f"notify={lat.get('notify_ms')}ms; elapsed {time.monotonic() - started:.0f}s")
            return 0
        except (Failed, TimedOut) as e:
            verdict = "TIMEOUT" if isinstance(e, TimedOut) else "FAIL"
            if self.log.exists():
                sys.stderr.write(self.log.read_text()[-6000:])
            self.write_evidence(verdict)
            print(f"{verdict} schedule sample: {e}")
            return 1
        except Exception as e:  # noqa: BLE001 - the gate must end with one verdict line
            if self.log.exists():
                sys.stderr.write(self.log.read_text()[-6000:])
            self.write_evidence("FAIL")
            print(f"FAIL schedule sample: unexpected {type(e).__name__}: {e}")
            return 1
        finally:
            self.cleanup()


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--keep", action="store_true", help="keep the temporary directory (logs, home, run log)")
    ap.add_argument("--evidence", metavar="FILE", help="write the measured latencies and phase ids as JSON")
    args = ap.parse_args()
    return ScheduleE2E(args).run()


if __name__ == "__main__":
    sys.exit(main())
