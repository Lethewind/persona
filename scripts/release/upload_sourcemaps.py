#!/usr/bin/env python3
"""Upload a web build's source maps to a Sentry-compatible backend (docs/operations/release.md "Debug symbols"), so the
stack frames of the web app's errors and profiles read as its source, not its minified code (docs/web/web.md "Sentry
SDK"). The maps never reach a browser: the web build writes them, with each script as it is served, only to the
directory PERSONA_WEB_SOURCEMAPS names (web/source-offsets.ts), and the caller deletes that directory afterwards.

    python3 scripts/release/upload_sourcemaps.py <source map directory> <web/dist>

The release is the one the page reports, `persona-web@<hash>` with the hash in the file name of the build's entry
script (web/dist/index.html's assets/main-<hash>.js), and each file is named `~/assets/<file>`, which the page's frames
(`app:///assets/<file>`) match. Configured only by the environment of the machine that builds, never by the
repository, with the same names as upload_symbols.py's but a project of its own:

    PERSONA_SYMBOLS_URL         the backend's address (scheme, host, port)
    PERSONA_SYMBOLS_ORG         its organization slug
    PERSONA_WEB_SYMBOLS_PROJECT the project the web app's SDK sends to
    PERSONA_SYMBOLS_TOKEN       an auth token allowed to write releases, or
    PERSONA_SYMBOLS_TOKEN_FILE  a file that holds one (keep it 0600)
    PERSONA_SYMBOLS_CLI         optional: the sentry-cli to run (else the one on PATH)

It runs `sentry-cli releases new` and `sentry-cli sourcemaps upload --release … --url-prefix ~/assets`. As in
upload_symbols.py the token and slugs reach sentry-cli through its environment, and what it says on a failure passes
`scrub`. Not configured, no sentry-cli or no maps: one line saying so, exit 0. A failed upload exits 1; the deploy
reports it and goes on.
"""
from __future__ import annotations

import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from upload_symbols import scrub, secrets, token  # noqa: E402

NAMES = ("PERSONA_SYMBOLS_URL", "PERSONA_SYMBOLS_ORG", "PERSONA_WEB_SYMBOLS_PROJECT")
TIMEOUT = 15 * 60
ENTRY = re.compile(r"assets/main-([A-Za-z0-9_-]{8})\.js")


def release(dist: Path) -> str:
    """The release the built page reports: persona-web@<its entry script's hash>; "" when index.html names none."""
    try:
        found = ENTRY.search((dist / "index.html").read_text(encoding="utf-8"))
    except OSError:
        return ""
    return f"persona-web@{found.group(1)}" if found else ""


def upload(maps: Path, dist: Path, env: dict[str, str], out=print, run=subprocess.run) -> int:
    """Uploads the scripts and maps under `maps`/assets as the environment `env` configures; the exit code (0 also
    when skipped)."""
    missing = [n for n in NAMES if not env.get(n, "").strip()]
    secret = token(env)
    if missing or not secret:
        out("sourcemaps: no Sentry-compatible backend configured (PERSONA_SYMBOLS_*, PERSONA_WEB_SYMBOLS_PROJECT); not uploaded")
        return 0
    cli = env.get("PERSONA_SYMBOLS_CLI", "").strip() or shutil.which("sentry-cli", path=env.get("PATH"))
    if not cli or not Path(cli).is_file():
        out("sourcemaps: sentry-cli not found; not uploaded")
        return 0
    assets = maps / "assets"
    found = sorted(assets.glob("*.js.map")) if assets.is_dir() else []
    version = release(dist)
    if not found or not version:
        out("sourcemaps: no source maps or no entry script in this build; not uploaded")
        return 0
    child = {k: v for k, v in env.items() if not k.startswith("PERSONA_SYMBOLS_") and not k.startswith("PERSONA_WEB_SYMBOLS_")
             and not k.startswith("SENTRY_")}
    child.update(SENTRY_URL=env["PERSONA_SYMBOLS_URL"].strip(), SENTRY_AUTH_TOKEN=secret,
                 SENTRY_ORG=env["PERSONA_SYMBOLS_ORG"].strip(), SENTRY_PROJECT=env["PERSONA_WEB_SYMBOLS_PROJECT"].strip(),
                 SENTRY_DISABLE_UPDATE_CHECK="true", SENTRY_LOAD_DOTENV="0")
    out(f"sourcemaps: uploading {len(found)} map(s) of {version}")
    for args in ([cli, "releases", "new", version],
                 [cli, "sourcemaps", "upload", "--release", version, "--url-prefix", "~/assets", str(assets)]):
        try:
            done = run(args, env=child, capture_output=True, text=True, timeout=TIMEOUT)
        except (OSError, subprocess.TimeoutExpired) as error:
            out(f"sourcemaps: upload failed: {type(error).__name__}")
            return 1
        if done.returncode != 0:
            tail = [line for line in (done.stderr or done.stdout or "").splitlines() if line.strip()][-3:]
            hidden = secrets(child)
            for line in tail:
                out("sourcemaps:   " + scrub(line, hidden))
            out(f"sourcemaps: upload failed (sentry-cli {args[1]} exit {done.returncode})")
            return 1
    out("sourcemaps: uploaded")
    return 0


def main(argv: list[str]) -> int:
    if len(argv) != 3:
        print(__doc__.split("\n\n")[1], file=sys.stderr)
        return 2
    return upload(Path(argv[1]), Path(argv[2]), dict(os.environ))


if __name__ == "__main__":
    sys.exit(main(sys.argv))
