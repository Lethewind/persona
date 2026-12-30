#!/usr/bin/env python3
"""Run Android's production hub client against real core-only and full hubs (#16786).

    python3 scripts/ci/android-core-only-hub.py [--keep] [--evidence FILE]

Each phase builds the server programs with the requested edition's tags, starts a disposable Postgres 18 container and
a loopback-only persona-hub in its own temporary HOME and PERSONA_HOME, then runs CoreOnlyHubLiveTest in the default
Android app build. The test pairs through HubPairingClient, receives a device credential, opens the production WebSocket
connection, reads core APIs and applies the real hello to ModuleRegistry. The core-only phase expects every carried
module and Recording/Lark/Mail off; the full control is a fresh default hub, so every built-in module is loaded except
the combined opt-in/default-off ids (`smoke.opt_in_ids()` and the standard-extension oracle, covering settings and
composition-root modules as well as manifest `"default": "off"`; the two Tasks Kernel modules also stay off until that
setting is enabled), matching `core-only-smoke.py --full`. No emulator, private hub or private configuration is used.
Prints one PASS / FAIL / TIMEOUT verdict. Needs Go, Docker (DOCKER names another client), JDK 21 and the Android SDK
used by Gradle.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
_spec = importlib.util.spec_from_file_location("core_only_smoke", ROOT / "scripts/ci/core-only-smoke.py")
smoke = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(smoke)
Failed, TimedOut, check = smoke.Failed, smoke.TimedOut, smoke.check

_REGISTER_STANDARD_RE = re.compile(
    r"builtinext\.RegisterStandard\(\s*builtinext\.StandardExtension\{([^}]*)\}\s*\)",
    re.S,
)
_STANDARD_MODULE_LITERAL_RE = re.compile(r'\bModule:\s*"([a-z0-9-]+)"')
_ENABLED_BY_DEFAULT_TRUE_RE = re.compile(r"\bEnabledByDefault:\s*true\b")


def default_off_standard_extension_ids():
    """Built-in standard extensions in server/internal/modules/all whose EnabledByDefault is false/omitted (#30447)."""
    files = smoke.root_files("internal/modules/all")
    calls = sum(text.count("builtinext.RegisterStandard(") for _, text in files)
    parsed = 0
    off = set()
    for build_module, text in files:
        for match in _REGISTER_STANDARD_RE.finditer(text):
            parsed += 1
            body = match.group(1)
            if _ENABLED_BY_DEFAULT_TRUE_RE.search(body):
                continue
            literal = _STANDARD_MODULE_LITERAL_RE.search(body)
            module_id = literal.group(1) if literal else build_module
            check(bool(module_id), "RegisterStandard without a resolvable module id in server/internal/modules/all")
            off.add(module_id)
    check(calls == parsed,
          f"server/internal/modules/all: {calls} RegisterStandard calls, {parsed} read: update the pattern")
    return sorted(off)


def default_off_module_ids():
    """Modules that stay off on a fresh default hub: manifest opt-in ids plus default-off standard extensions
    that do not still have a default-on built-in module manifest."""
    opt_in = set(smoke.opt_in_ids())
    active_builtin = set()
    for manifest in (ROOT / "server/internal/modules").glob("*/module.json"):
        data = json.loads(manifest.read_text())
        if data.get("default") != "off":
            active_builtin.add(data["id"])
    return sorted(opt_in | (set(default_off_standard_extension_ids()) - active_builtin))


def start_hub(bindir, home, work, log):
    """Start only the sandbox hub, with PERSONA_HOME explicit even in the clean environment."""
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(home), "TMPDIR": str(work),
           "PERSONA_HOME": str(home / ".persona"), "LANG": "C.UTF-8", "PERSONA_LOCAL_NODE": "0",
           "PERSONA_HUB_EDGE": "0"}
    with open(log, "a") as out:
        return subprocess.Popen(["env", "-i"] + [f"{key}={value}" for key, value in env.items()] +
                                [str(bindir / "persona-hub"), "run"], cwd=work, env={"PATH": env["PATH"]},
                                stdout=out, stderr=subprocess.STDOUT, start_new_session=True)


def run_gradle(android, fixture, home, timeout):
    """Run only the opt-in live test, against this phase's explicit sandbox and never the caller's hub."""
    workers = os.environ.get("ANDROID_CI_MAX_WORKERS", "2")
    jvm_overrides = []
    if os.environ.get("ANDROID_CI_GRADLE_JVMARGS"):
        jvm_overrides.append(f"-Dorg.gradle.jvmargs={os.environ['ANDROID_CI_GRADLE_JVMARGS']}")
    if os.environ.get("ANDROID_CI_KOTLIN_JVMARGS"):
        jvm_overrides.append(f"-Pkotlin.daemon.jvmargs={os.environ['ANDROID_CI_KOTLIN_JVMARGS']}")
    command = [str(android / "gradlew"), "--no-daemon", "--no-watch-fs", "--console=plain", "--stacktrace",
               f"--max-workers={workers}", *jvm_overrides, "-PpersonaApplicationId=com.example.persona",
               "-PpersonaGoogleOAuthScheme=persona.oauth.unset", f"-PpersonaRepoRoot={ROOT}",
               "-PpersonaBuildCommit=unknown", ":app:testDebugUnitTest", "--tests",
               "persona.android.CoreOnlyHubLiveTest", "--rerun"]
    env = dict(os.environ, PERSONA_HOME=str(home / ".persona"), PERSONA_ANDROID_CORE_HUB_FIXTURE=str(fixture))
    try:
        result = subprocess.run(command, cwd=android, env=env, timeout=timeout)
    except subprocess.TimeoutExpired as error:
        raise TimedOut(f"Android live test exceeded {timeout}s") from error
    check(result.returncode == 0, f"Android CoreOnlyHubLiveTest exited {result.returncode}")


def validate_proof(proof, edition, run_id, default_off_modules=None):
    """Bind the Android result to this run and make both the off and on assertions non-vacuous."""
    full = edition == "full"
    default_off = set(default_off_module_ids() if default_off_modules is None else default_off_modules)
    check(proof.get("schema") == 1 and proof.get("run_id") == run_id and proof.get("edition") == edition,
          "the Android proof does not belong to this hub phase")
    check(proof.get("device_credential_issued") is True and proof.get("current_device_confirmed") is True,
          f"{edition}: Android did not confirm an issued device credential")
    check(proof.get("modules_marker") is True, f"{edition}: the real hello lacked the modules marker")
    reads = proof.get("core_reads") or {}
    check(reads.get("installed_managers", 0) >= 1 and reads.get("sessions", -1) >= 0 and
          reads.get("paired_devices", 0) >= 1, f"{edition}: authenticated core reads were not exercised: {reads}")
    check(reads.get("inbox_items", -1) == 0 and reads.get("todos", -1) == 0,
          f"{edition}: Inbox and To-dos must both be well-formed empty lists: {reads}")
    carried = proof.get("carried_modules") or []
    active = proof.get("active_modules") or []
    check(carried, f"{edition}: the app carried no modules, so the check would be vacuous")
    expected_active = sorted(module for module in carried if module not in default_off) if full else []
    check(not full or expected_active,
          f"{edition}: no default-on carried modules to verify (carried={carried}, default_off={sorted(default_off)})")
    check(active == expected_active,
          f"{edition}: carried {carried}, default_off {sorted(default_off)}, active {active}, want {expected_active}")
    expected_hub = {module: full and module not in default_off for module in ("recording", "lark", "mail")}
    check(proof.get("hub_modules") == expected_hub,
          f"{edition}: hub modules {proof.get('hub_modules')}, want {expected_hub}")
    pages = proof.get("unregistered_module_debug_pages", -1)
    active_unregistered = proof.get("unregistered_active_module_debug_pages", 0 if full else pages)
    expected_inactive_pages = proof.get("inactive_module_debug_pages")
    if not full:
        check(pages > 0, f"{edition}: unregistered module debug pages {pages}")
    else:
        check(active_unregistered == 0,
              f"{edition}: active carried modules left unregistered debug pages: {active_unregistered}")
        if expected_inactive_pages is not None:
            check(pages == expected_inactive_pages,
                  f"{edition}: unregistered module debug pages {pages}, want {expected_inactive_pages}")
        elif any(module in default_off for module in carried):
            check(pages > 0, f"{edition}: default-off carried modules had no unregistered debug pages")
        else:
            check(pages == 0, f"{edition}: unregistered module debug pages {pages}")
    flags = set(proof.get("module_flags") or [])
    check("modules" in flags, f"{edition}: the proof lacks the modules marker")
    for module in set(carried) | set(expected_hub):
        expected_flag = full and module not in default_off
        check((f"module.{module}" in flags) == expected_flag, f"{edition}: module.{module} has the wrong live flag")


def run_phase(parent, android, edition, run_id, keep, gradle_timeout):
    """Build, start and check one edition; always stop only this phase's hub and Postgres container."""
    work = parent / edition
    work.mkdir()
    bindir, home, log = work / "bin", work / "home", work / "hub.log"
    container = f"persona-android-{run_id}-{edition}"
    hub = None
    try:
        tags = "" if edition == "full" else "persona_core_only"
        smoke.build(tags, bindir)
        print(f"{edition}: built server programs ({tags or 'default tags'})", flush=True)
        database = smoke.postgres(container)
        port, pairing_token = smoke.free_port(), secrets.token_hex(24)
        smoke.write_hub_json(home, port, pairing_token, database)
        base = f"http://127.0.0.1:{port}"
        listen = f"127.0.0.1:{port}"
        print(f"{edition}: PERSONA_HOME={home / '.persona'}; sandbox hub will listen on {base}", flush=True)
        hub = start_hub(bindir, home, work, log)
        loaded = smoke.wait_ready(hub, base, log, 0)
        check((len(loaded) > 0) == (edition == "full"), f"{edition}: manager modules loaded: {loaded}")
        manifest_ids = smoke.module_ids()
        opt_in_ids = set(smoke.opt_in_ids())
        if edition == "full":
            # A fresh sandbox hub has no modules settings row: every built-in module loads except the
            # manifest-declared opt-in ids (module.json "default": "off"; the Tasks Kernel pair stays off
            # until that setting is enabled). This is the same oracle core-only-smoke.py --full applies.
            expected_modules = sorted(set(manifest_ids) - opt_in_ids)
            check(set(loaded) == set(expected_modules),
                  f"{edition}: manager modules differ from the default manifest; "
                  f"opt-in (off on a fresh hub)={sorted(opt_in_ids)}; loaded={loaded}")
        else:
            expected_modules = []
            check(not loaded, f"{edition}: core-only hub loaded modules: {loaded}")

        # Wait briefly for the hub to finish projecting the newly-connected manager's module flags onto /api/v1/health
        # before asserting them; logging `modules: loaded ...` happens just before the manager completes hub registration.
        health_state = {}

        def health_has_modules():
            check(hub.poll() is None, f"{edition}: the hub exited ({hub.returncode}) before reporting module flags")
            status, body = smoke.http(base + "/api/v1/health")
            if status != 200:
                return False
            parsed = json.loads(body)
            health_state["health"] = parsed
            return parsed.get("ok") is True and "modules" in (parsed.get("features") or [])

        smoke.wait_for(f"{edition} hub modules marker", 30, health_has_modules)
        health = health_state["health"]
        hub_id = health.get("hub_id")
        check(health.get("ok") is True and isinstance(hub_id, str) and hub_id,
              f"{edition}: the sandbox health response has no hub id")
        config = json.loads((home / ".persona/hub.json").read_text())
        check(config["listen"] == listen and config["public_url"] == base,
              f"{edition}: the sandbox configuration points somewhere else")
        features = set(health.get("features") or [])
        check("modules" in features, f"{edition}: health lacks the modules marker")
        for module in manifest_ids:
            expected_flag = edition == "full" and module in expected_modules
            check((f"module.{module}" in features) == expected_flag,
                  f"{edition}: health has the wrong flag for module.{module}")
        print(f"{edition}: confirmed disposable loopback hub {base}, hub_id={hub_id}, "
              f"modules loaded: {', '.join(loaded) or 'none'}; Android pairing may proceed", flush=True)

        default_off = default_off_module_ids()
        fixture = work / "fixture.json"
        fixture.write_text(json.dumps({"schema": 1, "run_id": run_id, "edition": edition, "base_url": base,
                                      "hub_id": hub_id, "pairing_token": pairing_token, "confirmed_loopback": True,
                                      "default_off_modules": default_off}))
        fixture.chmod(0o600)
        run_gradle(android, fixture, home, gradle_timeout)
        proof_path = work / "android-proof.json"
        check(proof_path.is_file(), f"{edition}: Android wrote no proof")
        proof = json.loads(proof_path.read_text())
        validate_proof(proof, edition, run_id, default_off_modules=default_off)
        smoke.stop_hub(hub, bindir)
        hub = None
        print(f"{edition}: Android proof {json.dumps(proof, sort_keys=True)}", flush=True)
        if keep:
            print(f"{edition}: kept sandbox {work}", flush=True)
        return proof
    except Exception:
        if log.exists():
            sys.stderr.write(log.read_text()[-6000:])
        raise
    finally:
        if hub is not None and hub.poll() is None:
            os.killpg(hub.pid, signal.SIGKILL)
            hub.wait(10)
        # The name contains this run's random id; never enumerate or remove any other container.
        subprocess.run([smoke.DOCKER, "rm", "-fv", container], capture_output=True, timeout=60)


def selected_editions(edition):
    if edition == "both":
        return ("core-only", "full")
    if edition in ("core-only", "full"):
        return (edition,)
    raise ValueError(f"unsupported edition: {edition}")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--android-dir", type=Path, default=ROOT / "android", help="Android checkout to test")
    parser.add_argument("--edition", choices=("both", "core-only", "full"), default="both",
                        help="hub edition(s) to build and verify (default both)")
    parser.add_argument("--evidence", type=Path, help="write the sanitized Android proof(s) as JSON")
    parser.add_argument("--keep", action="store_true", help="keep temporary homes and logs (their credentials are synthetic)")
    parser.add_argument("--gradle-timeout", type=int, default=900, metavar="SECONDS",
                        help="timeout for each Android live-test invocation (default 900)")
    args = parser.parse_args(argv)
    if args.gradle_timeout < 1:
        parser.error("--gradle-timeout must be positive")
    editions = selected_editions(args.edition)
    android = args.android_dir.resolve()
    work = Path(tempfile.mkdtemp(prefix="persona-android-hub-editions."))
    run_id = secrets.token_hex(6)
    started = time.monotonic()
    verdict = "FAIL"
    detail = "not run"
    try:
        check((android / "gradlew").is_file(), f"no Android Gradle wrapper at {android}")
        evidence = {}
        for edition in editions:
            evidence[edition] = run_phase(work, android, edition, run_id, args.keep, args.gradle_timeout)
        if args.evidence:
            args.evidence.parent.mkdir(parents=True, exist_ok=True)
            args.evidence.write_text(json.dumps({"schema": 1, "run_id": run_id, "phases": evidence}, indent=2) + "\n")
        verdict = "PASS"
        elapsed = f"{time.monotonic() - started:.0f}s"
        if editions == ("core-only", "full"):
            detail = (f"Android paired with issued device credentials on both hubs; core APIs read; real hello applied; "
                      f"core-only modules off and debug pages unregistered, full-hub control on ({elapsed})")
        elif editions == ("core-only",):
            detail = (f"Android paired with issued device credentials on core-only hub; core APIs read; real hello applied; "
                      f"core-only modules off and debug pages unregistered ({elapsed})")
        else:
            detail = (f"Android paired with issued device credentials on full hub; core APIs read; real hello applied; "
                      f"full-hub control on ({elapsed})")
        return_code = 0
    except (Failed, TimedOut) as error:
        verdict = "TIMEOUT" if isinstance(error, TimedOut) else "FAIL"
        detail = str(error)
        return_code = 1
    except Exception as error:
        verdict = "FAIL"
        detail = f"{type(error).__name__}: {error}"
        return_code = 1
    finally:
        if not args.keep:
            shutil.rmtree(work, ignore_errors=True)
    print(f"{verdict} Android hub editions: {detail}")
    return return_code


if __name__ == "__main__":
    sys.exit(main())
