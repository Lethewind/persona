#!/usr/bin/env python3
"""Upload an archive's debug symbols (dSYMs) to a Sentry-compatible backend (#34878, docs/operations/release.md
"Debug symbols"), so it can symbolicate the instruction addresses and images of the apps' crash reports (#34818).

    python3 scripts/release/upload_symbols.py <path to .xcarchive>

Configured only by the environment of the machine that releases, never by the repository:

    PERSONA_SYMBOLS_URL         the backend's address (scheme, host, port)
    PERSONA_SYMBOLS_ORG         its organization slug
    PERSONA_SYMBOLS_PROJECT     its project slug
    PERSONA_SYMBOLS_TOKEN       an auth token allowed to upload debug files, or
    PERSONA_SYMBOLS_TOKEN_FILE  a file that holds one (keep it 0600)
    PERSONA_SYMBOLS_CLI         optional: the sentry-cli to run (else the one on PATH)

The upload is `sentry-cli debug-files upload --wait`, so any backend that speaks its debug-files API works. The token
reaches sentry-cli through its environment, never its arguments, and neither the address nor the token is printed: what
sentry-cli says on a failure passes `scrub`, which takes out every value the configuration gives (the token, the
address, its host and port, the addresses the host resolves to), matched as those values and never by a pattern.
Not configured, no sentry-cli or no dSYMs: one line saying so, exit 0. A failed upload exits 1; release.sh reports it
and goes on (a release never stops for its symbols).
"""
from __future__ import annotations

import os
import re
import shutil
import socket
import subprocess
import sys
import threading
from pathlib import Path
from urllib.parse import urlsplit

NAMES = ("PERSONA_SYMBOLS_URL", "PERSONA_SYMBOLS_ORG", "PERSONA_SYMBOLS_PROJECT")
TIMEOUT = 30 * 60


def token(env: dict[str, str]) -> str:
    """The token from PERSONA_SYMBOLS_TOKEN, else from the file PERSONA_SYMBOLS_TOKEN_FILE names; "" when neither."""
    if env.get("PERSONA_SYMBOLS_TOKEN", "").strip():
        return env["PERSONA_SYMBOLS_TOKEN"].strip()
    path = env.get("PERSONA_SYMBOLS_TOKEN_FILE", "").strip()
    if not path:
        return ""
    try:
        return Path(path).expanduser().read_text(encoding="utf-8").strip()
    except OSError:
        return ""


def upload(archive: Path, env: dict[str, str], out=print) -> int:
    """Uploads `archive`'s dSYMs as the environment `env` configures; the exit code (0 also when skipped)."""
    missing = [n for n in NAMES if not env.get(n, "").strip()]
    secret = token(env)
    if missing or not secret:
        out("symbols: no Sentry-compatible backend configured (PERSONA_SYMBOLS_*); not uploaded")
        return 0
    cli = env.get("PERSONA_SYMBOLS_CLI", "").strip() or shutil.which("sentry-cli", path=env.get("PATH"))
    if not cli or not Path(cli).is_file():
        out("symbols: sentry-cli not found; not uploaded")
        return 0
    dsyms = archive / "dSYMs"
    found = sorted(dsyms.glob("*.dSYM")) if dsyms.is_dir() else []
    if not found:
        out(f"symbols: no dSYMs in {archive.name}; not uploaded")
        return 0
    child = {k: v for k, v in env.items() if not k.startswith("PERSONA_SYMBOLS_") and not k.startswith("SENTRY_")}
    child.update(SENTRY_URL=env["PERSONA_SYMBOLS_URL"].strip(), SENTRY_AUTH_TOKEN=secret,
                 SENTRY_ORG=env["PERSONA_SYMBOLS_ORG"].strip(), SENTRY_PROJECT=env["PERSONA_SYMBOLS_PROJECT"].strip())
    # The org and project go through the environment too: with the token alone on it, a `ps` shows nothing configured.
    args = [cli, "debug-files", "upload", "--wait", str(dsyms)]
    out(f"symbols: uploading {len(found)} dSYM(s) of {archive.name}")
    try:
        done = subprocess.run(args, env=child, capture_output=True, text=True, timeout=TIMEOUT)
    except (OSError, subprocess.TimeoutExpired) as error:
        out(f"symbols: upload failed: {type(error).__name__}")
        return 1
    if done.returncode != 0:
        tail = [line for line in (done.stderr or done.stdout).splitlines() if line.strip()][-3:]
        hidden = secrets(child)
        for line in tail:
            out("symbols:   " + scrub(line, hidden))
        out(f"symbols: upload failed (sentry-cli exit {done.returncode})")
        return 1
    out("symbols: uploaded")
    return 0


def resolved(host: str, wait: float = 5.0) -> list[str]:
    """The addresses `host` resolves to (a connection error may name one), looked up for at most `wait` seconds; [] when
    it does not resolve in time."""
    found: list[str] = []

    def look():
        try:
            found.extend(sorted({info[4][0] for info in socket.getaddrinfo(host, None)}))
        except (OSError, UnicodeError):
            pass

    worker = threading.Thread(target=look, daemon=True)
    worker.start()
    worker.join(wait)
    return list(found) if not worker.is_alive() else []


def secrets(env: dict[str, str], resolve=resolved) -> list[tuple[str, str]]:
    """What sentry-cli's output must not show, each with what stands in for it, longest first: the token; the address as
    configured (without a trailing slash); its user information; its host with the user information and the port, with
    the port, and alone; and the addresses the host resolves to. All of them are the configuration's own values."""
    found: list[tuple[str, str]] = []
    token = env.get("SENTRY_AUTH_TOKEN", "").strip()
    if token:
        found.append((token, "<token>"))
    url = env.get("SENTRY_URL", "").strip()
    if url:
        found.append((url.rstrip("/"), "<backend>"))  # a path after it keeps its slash: <backend>/api/0/…
        parts = urlsplit(url if "//" in url else "//" + url)
        found += [(v, "<credentials>") for v in (parts.username, parts.password) if v]
        found += [(parts.netloc, "<host>"), (parts.netloc.rsplit("@", 1)[-1], "<host>")]
        host = parts.hostname or ""
        if host:
            found.append((host, "<host>"))
            found += [(address, "<host>") for address in resolve(host)]
    unique = {value: stand for value, stand in found if value}
    return sorted(unique.items(), key=lambda item: -len(item[0]))


def scrub(line: str, hidden: list[tuple[str, str]]) -> str:
    """`line` with each of `hidden`'s values replaced, ignoring case (a host name may come back in another case)."""
    for value, stand in hidden:
        line = re.sub(re.escape(value), stand, line, flags=re.IGNORECASE)
    return line


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print(__doc__.split("\n\n")[1], file=sys.stderr)
        return 2
    return upload(Path(argv[1]), dict(os.environ))


if __name__ == "__main__":
    sys.exit(main(sys.argv))
