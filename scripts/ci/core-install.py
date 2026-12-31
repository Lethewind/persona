#!/usr/bin/env python3
"""Install the core edition from its packages on a clean machine, as docs/operations/core-install.md says (#16239).

Builds this machine's packages of both editions the way a release does (scripts/release/core_edition.sh for the core
edition, the same go build line as scripts/release/publish.sh for the full one), serves them from one flat directory
as a publisher's site does (install.sh, dl/latest.json, dl/core-latest.json, ...), starts a disposable Postgres 18
container and a clean container (Alpine with Python 3) that holds no checkout, and runs in it the commands of the document's
"Install the hub by hand" and "A computer's node" sections, read from the document itself: only the three settings
lines (SITE, fetch, DATABASE_URL), the node id and its pairing link are given this run's values. Then it checks:

- the document's own check commands pass (health, the manager's `modules: loaded none`, the edition file);
- the hello keeps the `modules` marker and has no built-in module's `module.<id>` flag (a client-only flag may stay);
- the document's node commands install and pair a core node in an isolated home, and the hub lists it online;
- the browser sign-in flow issues a web credential that can read the machines API;
- every installed program is the core edition's build, byte for byte, and its build info says persona_core_only;
- the installer asked the site for core- names only;
- the hub's update check reads core-latest.json only: it reports the core edition's newer release, never the newer
  full release beside it, and refuses a full manifest served as core-latest.json;
- running the installer again without --core keeps the install core-only;
- the full edition installs from the same directory in a second clean container with the same commands without
  --core, asks for no core- name, and its manager loads modules: the full install is what it was.

Nothing of this machine's own hub is used: every program runs in a container or with a clean environment and a
temporary home. Prints one verdict line: PASS, FAIL or TIMEOUT.

    python3 scripts/ci/core-install.py [--keep] [--timeout seconds]

Needs Go, Docker (DOCKER names another client, e.g. a wrapper), git and Python 3; no private configuration.
"""
import argparse
import concurrent.futures
import datetime
import gzip
import hashlib
import http.server
import json
import os
import platform
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SERVER = ROOT / "server"
DOC = ROOT / "docs/operations/core-install.md"
SECTION = "Install the hub by hand"
DOCKER = os.environ.get("DOCKER", "docker")
MACHINE = "python:3.13-alpine"  # Alpine with Python 3, which install.sh needs; nothing else
POSTGRES = "postgres:18-alpine"
PROGRAMS = ("personad", "persona-link", "persona-node", "persona-hub", "persona-manager")
HUB_PROGRAMS = ("personad", "persona-hub", "persona-manager")
CORE_TAG = "persona_core_only"
ARCH = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[platform.machine()]
PLAT = f"linux-{ARCH}"
MIN_SHM_FREE_BYTES = 2 * 1024 * 1024 * 1024
MIN_STORED_GZIP_FREE_BYTES = 5 * 1024 * 1024 * 1024
MIN_WARM_GOCACHE_FILES = 1000


def _gocache_is_warm(gocache):
    """Return True when GOCACHE already holds a restored build cache (>= 1,000 entries under two-hex buckets)."""
    if not gocache or not gocache.is_dir():
        return False
    count = 0
    try:
        for bucket in gocache.iterdir():
            if len(bucket.name) != 2 or not bucket.is_dir():
                continue
            for _ in bucket.iterdir():
                count += 1
                if count >= MIN_WARM_GOCACHE_FILES:
                    return True
    except OSError:
        return False
    return False


def _make_work_dir():
    """Place the disposable package/site tree on /dev/shm when >= 2 GiB is free to avoid CI disk io_psi stalls."""
    shm = Path("/dev/shm")
    if shm.is_dir() and os.access(shm, os.W_OK | os.X_OK):
        try:
            if shutil.disk_usage(shm).free >= MIN_SHM_FREE_BYTES:
                return Path(tempfile.mkdtemp(prefix="persona-core-install-", dir=str(shm)))
        except OSError:
            pass
    return Path(tempfile.mkdtemp(prefix="persona-core-install-"))


def _default_gzip_level(work):
    """Choose stored-gzip (-0) for this disposable loopback harness when >= 5 GiB is free, else -1."""
    configured = os.environ.get("PERSONA_CI_GZIP_LEVEL")
    if configured is not None and configured != "":
        return configured
    try:
        if shutil.disk_usage(work).free >= MIN_STORED_GZIP_FREE_BYTES:
            return "-0"
    except OSError:
        pass
    return "-1"


def _gzip_file(binary, level):
    """Write `<binary>.gz` using RFC 1952 stored blocks for level 0/-0 or `gzip -n <level>` otherwise."""
    if level in ("0", "-0"):
        with open(binary, "rb") as fin, open(str(binary) + ".gz", "wb") as raw:
            with gzip.GzipFile(filename="", mode="wb", compresslevel=0, mtime=0, fileobj=raw) as fout:
                shutil.copyfileobj(fin, fout, 1 << 20)
        return
    must(["gzip", "-n", level, "-k", str(binary)], 300, "gzip")


class Failed(Exception):
    pass


class TimedOut(Exception):
    pass


def check(ok, what):
    if not ok:
        raise Failed(what)


def clean_env(home, **extra):
    """An environment with nothing of this machine's own hub in it: a temporary home, PATH and Go's own settings."""
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(home), "PERSONA_HOME": str(home / ".persona"),
           "TMPDIR": str(home / "tmp"), "LANG": "C.UTF-8"}
    for key, value in os.environ.items():
        if key.startswith("GO") or key in ("CGO_ENABLED",):
            env[key] = value
    go = lambda name: subprocess.run(["go", "env", name], capture_output=True, text=True).stdout.strip()  # noqa: E731
    for name in ("GOCACHE", "GOMODCACHE", "GOPATH"):
        env.setdefault(name, go(name))
    env.update(extra)
    return env


def run(args, timeout, **kw):
    try:
        return subprocess.run(args, timeout=timeout, capture_output=True, text=True, **kw)
    except subprocess.TimeoutExpired:
        raise TimedOut(" ".join(map(str, args[:4])))


def must(args, timeout, what, **kw):
    r = run(args, timeout, **kw)
    if r.returncode != 0:
        raise Failed(f"{what}: {(r.stderr or r.stdout).strip()[-2000:]}")
    return r.stdout


def docker(*args, timeout=120):
    return run([DOCKER, *args], timeout)


def wait_for(what, seconds, probe, interval=0.3):
    deadline = time.monotonic() + seconds
    while True:
        got = probe()
        if got:
            return got
        if time.monotonic() > deadline:
            raise TimedOut(what)
        time.sleep(interval)


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


# --- the document ----------------------------------------------------------------------------------------------------

def section_blocks(section):
    """The sh blocks of one section of the document, in order."""
    text = DOC.read_text()
    m = re.search(rf"^## {re.escape(section)}\n(.*?)(?=^## )", text, re.M | re.S)
    check(m, f"{DOC.name} has no section '{section}'")
    return re.findall(r"^```sh\n(.*?)^```", m.group(1), re.M | re.S)


def doc_blocks():
    """The sh blocks of the document's install section, in order."""
    blocks = section_blocks(SECTION)
    check(len(blocks) == 5, f"'{SECTION}' has {len(blocks)} sh blocks, this check knows 5 (settings, hub.json, install, start, check)")
    return blocks


def node_doc_blocks():
    """The node's pairing, install and no-service-manager start commands, exactly as the document gives them."""
    blocks = section_blocks("A computer's node")
    check(len(blocks) == 3, f"'A computer's node' has {len(blocks)} sh blocks, this check knows 3")
    return blocks


def settings(block, site, database):
    """The settings block with this run's values in its three lines; any other line is the document's."""
    values = {"SITE": site, "fetch": "wget -qO-", "DATABASE_URL": database}
    out, seen = [], set()
    for line in block.splitlines():
        name = line.split("=", 1)[0]
        if name in values:
            seen.add(name)
            line = f"{name}='{values[name]}'"
        out.append(line)
    check(seen == set(values), f"the settings block of '{SECTION}' does not set {sorted(set(values) - seen)}")
    return "\n".join(out) + "\n"


# --- packages --------------------------------------------------------------------------------------------------------

def build_packages(work, env, update_url):
    """Both editions' packages for this machine, laid out as a publisher serves them; the release's facts."""
    build = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%d%H%M")
    version = f"v0.0.0-ci-{build}"
    commit = must(["git", "rev-parse", "HEAD"], 30, "git rev-parse", cwd=ROOT).strip()
    ldflags = (f"-s -w -X main.version={version} -X main.channel=release -X main.build={build} -X main.commit={commit} "
               f"-X main.updateURL={update_url}")
    tags = (SERVER / "build-tags.txt").read_text().strip()
    full, core = work / "full/bin", work / "core"
    full.mkdir(parents=True)
    full_env = dict(env, CGO_ENABLED="0", GOOS="linux", GOARCH=ARCH)
    core_env = dict(env, LDFLAGS=ldflags)

    # Warm only the shared non-module Go packages when GOCACHE is cold (e.g. a brand-new runner with no restored
    # `core-other` cache) so concurrent full + core builds do not compile ~2,000 shared packages twice. When the
    # `core-other` GOCACHE is already populated (>= 256 MB, every normal PR/main run), launch full + core builds
    # immediately in parallel: the 97% shared packages are already cached, so skipping the serial `go list -export`
    # saves 40-75s of wall-clock latency while both editions compile their few changed packages and link concurrently.
    stage = work / "full/stage"
    stage.mkdir(parents=True)
    gzip_level = _default_gzip_level(work)

    gocache = Path(env.get("GOCACHE") or "")
    warm_s = 0.0
    if not _gocache_is_warm(gocache):
        t_warm_start = time.monotonic()
        must(["go", "list", "-tags", tags, "-trimpath", "-export", "-deps",
              *(f"./cmd/{program}" for program in PROGRAMS)],
             900, "warm shared Go package exports", cwd=SERVER, env=full_env)
        warm_s = time.monotonic() - t_warm_start

    def build_and_pack_full():
        t0 = time.monotonic()
        must(["go", "build", "-tags", tags, "-trimpath", "-ldflags", ldflags, "-o", str(stage) + "/",
              *(f"./cmd/{program}" for program in PROGRAMS)],
             900, "build full edition programs", cwd=SERVER, env=full_env)
        build_s = time.monotonic() - t0
        for program in PROGRAMS:
            shutil.move(str(stage / program), str(full / f"{program}-{PLAT}"))
        t1 = time.monotonic()
        binaries = sorted(full.iterdir())
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(binaries)) as gz_pool:
            list(gz_pool.map(lambda binary: _gzip_file(binary, gzip_level), binaries))
        host = str(full / f"personad-{PLAT}")
        # Informal CI install harness (v0.0.0-ci-* packages), not a release path:
        # it does not run `personad release policy-check` or publish.sh's gates.
        must([host, "release", "manifest", "--dir", str(full), "--version", version, "--build", build, "--commit", commit,
              "--out", str(full / "latest.json")], 300, "the full manifest", cwd=ROOT, env=env)
        return build_s, time.monotonic() - t1

    def build_core():
        t0 = time.monotonic()
        # The core edition: the release's own script, which also checks the two editions against each other.
        must([str(ROOT / "scripts/release/core_edition.sh"), "build", str(core), f"linux/{ARCH}"], 900,
             "build the core edition", cwd=ROOT, env=core_env)
        return time.monotonic() - t0

    def pack_core():
        t_core_pack = time.monotonic()
        # Use fast/stored gzip compression inside this disposable local-loopback CI harness (release packing keeps -9).
        pack_env = dict(env, PERSONA_CORE_GZIP_LEVEL=gzip_level)
        must([str(ROOT / "scripts/release/core_edition.sh"), "pack", str(core), version, build, commit, "release", str(full)],
             600, "pack the core edition", cwd=ROOT, env=pack_env)
        return time.monotonic() - t_core_pack

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        full_future = pool.submit(build_and_pack_full)
        core_future = pool.submit(build_core)
        full_build_s, full_pack_s = full_future.result()
        core_build_s = core_future.result()
    core_pack_s = pack_core()
    print(f"build_packages timing: warm={warm_s:.1f}s full_build={full_build_s:.1f}s full_pack={full_pack_s:.1f}s "
          f"core_build={core_build_s:.1f}s core_pack={core_pack_s:.1f}s gzip={gzip_level}", flush=True)
    # One flat directory, as the site serves it (hardlink .gz files instead of copying ~150 MB across the same fs).
    site = work / "site"
    (site / "dl").mkdir(parents=True)
    def _link_or_copy(src, dst):
        try:
            os.link(src, dst)
        except OSError:
            shutil.copy2(src, dst)

    gz_files = sorted(full.glob("*.gz"))
    with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, len(gz_files))) as hpool:
        digests = list(hpool.map(sha256, gz_files))
    sums = []
    for gz, digest in zip(gz_files, digests):
        _link_or_copy(gz, site / "dl" / gz.name)
        sums.append(f"{digest}  {gz.name}\n")
    (site / "dl/SHA256SUMS").write_text("".join(sums))
    (site / "dl/VERSION").write_text(version + "\n")
    shutil.copy2(full / "latest.json", site / "dl/latest.json")
    for f in sorted((core / "dl").iterdir()):
        if f.name.endswith(".gz"):
            _link_or_copy(f, site / "dl" / f.name)
        else:
            shutil.copy2(f, site / "dl" / f.name)
    must([sys.executable, str(ROOT / "scripts/persona_identity.py"), "--render-installer", str(ROOT / "scripts/deploy/install.sh"),
          str(site / "install.sh"), update_url], 60, "render install.sh", cwd=ROOT, env=env)
    return {"version": version, "build": int(build), "commit": commit, "site": site, "full": full, "core": core / "bin"}


def has_core_tag(binary, env):
    out = must(["go", "version", "-m", str(binary)], 60, "go version -m", env=env)
    tags = re.search(r"^\s*build\s+-tags=(\S+)", out, re.M)
    return bool(tags) and CORE_TAG in tags.group(1).split(",")


# --- the site --------------------------------------------------------------------------------------------------------

class Site:
    """The publisher's site: the flat directory over HTTP on the containers' gateway, with every path asked for.

    Records `(client_ip, path)` per request so concurrent core and full containers hitting the same flat directory can
    each assert their own HTTP request stream without cross-talk.
    """

    def __init__(self, directory, address):
        asked, lock = [], threading.Lock()
        self.asked, self.lock = asked, lock

        class Handler(http.server.SimpleHTTPRequestHandler):
            def __init__(self, *a, **kw):
                super().__init__(*a, directory=str(directory), **kw)

            def log_message(self, *a):
                pass

            def do_GET(self):
                client_ip = self.client_address[0] if self.client_address else ""
                with lock:
                    asked.append((client_ip, self.path))
                super().do_GET()

        self.server = http.server.ThreadingHTTPServer((address, 0), Handler)
        # A client that stops a download (a hub refusing a file half way) is not this check's failure.
        self.server.handle_error = lambda *a: None
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def mark(self):
        with self.lock:
            return len(self.asked)

    def since(self, mark, client_ip=None):
        with self.lock:
            entries = self.asked[mark:]
        if client_ip is None:
            return [path for _, path in entries]
        return [path for ip, path in entries if ip == client_ip]

    def close(self):
        self.server.shutdown()


def core_names(paths):
    return [p for p in paths if p.startswith("/dl/") and p.rsplit("/", 1)[-1].startswith("core-")]


def full_names(paths):
    # android.json is the edition-neutral mobile app manifest that the hub's background self-update loop
    # (`UpdateFirstCheck = 1m`) polls beside core-latest.json; it is not a full-edition server artifact.
    return [
        p for p in paths
        if p.startswith("/dl/")
        and not p.rsplit("/", 1)[-1].startswith("core-")
        and p.rsplit("/", 1)[-1] != "android.json"
    ]


# --- machines --------------------------------------------------------------------------------------------------------

class Machine:
    """A clean container: nothing in it but the base image, on the test network."""

    def __init__(self, name, network):
        self.name = name
        self.network = network
        r = docker("run", "--detach", "--name", name, "--network", network, MACHINE, "sleep", "3600", timeout=300)
        check(r.returncode == 0, f"start {name}: {r.stderr.strip()}")
        self.ip = must(
            [DOCKER, "inspect", name, "--format", f"{{{{(index .NetworkSettings.Networks {json.dumps(network)}).IPAddress}}}}"],
            30,
            f"container IP of {name}",
        ).strip()
        check(bool(self.ip), f"container IP of {name} is empty")

    def sh(self, script, timeout=300):
        try:
            return subprocess.run([DOCKER, "exec", "-i", self.name, "sh", "-e"], input=script, timeout=timeout,
                                  capture_output=True, text=True)
        except subprocess.TimeoutExpired:
            raise TimedOut(f"a step in {self.name}")

    def must(self, script, what, timeout=300):
        r = self.sh(script, timeout)
        check(r.returncode == 0, f"{what}: exit {r.returncode}\n{(r.stdout + r.stderr).strip()[-3000:]}")
        return r.stdout + r.stderr

    def copy_out(self, path, to):
        r = docker("cp", f"{self.name}:{path}", str(to))
        check(r.returncode == 0, f"copy {path} out of {self.name}: {r.stderr.strip()}")
        return to

    def log(self):
        return self.sh("cat ~/.persona/hub.log 2>/dev/null || true").stdout[-4000:]


def install(machine, blocks, site_url, database, what, edit=lambda s: s):
    """Follow the document on machine: settings, hub.json, install, start, then its checks until they pass."""
    head = settings(blocks[0], site_url, database)
    out = machine.must(edit(head + blocks[1] + blocks[2]), f"{what}: write hub.json and install", timeout=600)
    machine.must(head + blocks[3], f"{what}: start the hub")
    return out, head


def api(machine, method, path, timeout=60):
    """An authenticated request to the hub from inside its machine, with the token of the hub.json the test wrote."""
    post = "--post-data=''" if method == "POST" else ""
    client = "" if path == "/api/v1/health" else (
        "--header 'X-Persona-Client: core-install/1' --header 'X-Persona-Client-Protocol: 3' "
        "--header 'X-Persona-Min-Hub-Protocol: 1'")
    script = ("TOKEN=\"$(sed -n 's/.*\"token\": *\"\\([^\"]*\\)\".*/\\1/p' ~/.persona/hub.json)\"\n"
              f"wget -qO- {post} {client} --header \"Authorization: Bearer $TOKEN\" 'http://127.0.0.1:18660{path}'\n")
    r = machine.sh(script, timeout)
    return r.returncode, r.stdout, r.stderr


def browser_sign_in(machine):
    """Run the real browser sign-in handshake, then use its web credential; print no credential."""
    script = r"""python3 - <<'PY'
import json
import os
import urllib.parse
import urllib.request

home = os.path.expanduser("~")
assert home == "/root", home
with open(os.path.join(home, ".persona", "hub.json")) as f:
    config = json.load(f)
base = "http://127.0.0.1:18660"
assert config["public_url"] == base, config["public_url"]

def call(method, path, body=None, token=None):
    headers = {}
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = "Bearer " + token
        headers.update({"X-Persona-Client": "core-install/1", "X-Persona-Client-Protocol": "3",
                        "X-Persona-Min-Hub-Protocol": "1"})
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=20) as response:
        assert response.status == 200, response.status
        return json.load(response)

# The read-only check comes first and proves this is the disposable hub and home before any credential write.
assert call("GET", "/api/v1/health")["ok"] is True
phone = call("POST", "/api/v1/auth/tokens", {"name": "CI phone", "kind": "phone"}, config["token"])
started = call("POST", "/api/v1/auth/browser-login/start", {"name": "CI browser"})
hub = urllib.parse.parse_qs(urllib.parse.urlparse(started["url"]).query)["hub"][0]
approval = call("POST", "/api/v1/auth/browser-login/approve",
                {"id": started["id"], "hub": hub, "allow": True, "show_number": True}, phone["token"])
signed_in = call("POST", "/api/v1/auth/browser-login/confirm",
                 {"id": started["id"], "secret": started["secret"], "number": approval["number"]})
assert signed_in["token"].startswith("jd_")
machines = call("GET", "/api/v1/machines", token=signed_in["token"])
assert isinstance(machines.get("machines"), list), sorted(machines)
print("browser sign-in: full web credential issued; GET /api/v1/machines 200")
PY
"""
    return machine.must(script, "browser sign-in", timeout=90).strip()


def pair_node(machine, head, blocks, release, work, env):
    """Follow the node section in an isolated home on the clean machine; no checkout or host configuration."""
    # Read-only status in the same environment immediately before the pairing command writes the new computer.
    code, body, err = api(machine, "GET", "/api/v1/health")
    check(code == 0 and json.loads(body).get("ok") is True, f"node pairing's status check: {err or body}")
    pair = machine.sh(blocks[0].replace("<machine id>", "ci-node"), 60)
    check(pair.returncode == 0, f"make the node pairing link: {(pair.stdout + pair.stderr)[-1000:]}")
    pair_url = pair.stdout.strip()
    check(pair_url.startswith("persona://link?"), "the pairing command did not print only a computer pairing link")

    # One clean container, two isolated homes: the node cannot read the hub's home or its master token. Its pairing
    # link's loopback address therefore reaches the disposable hub, exactly as it would on one computer.
    node_home = "export HOME=/root/core-install-node\nexport PERSONA_HOME=$HOME/.persona\n"
    install_block = blocks[1].replace("'<the printed pairing link>'", json.dumps(pair_url))
    r = machine.sh(node_home + head + install_block, 600)
    check(r.returncode == 1, f"the node install without a service manager should install, pair and exit 1: "
                             f"exit {r.returncode}\n{(r.stdout + r.stderr)[-2000:]}")
    machine.must(node_home + "test -x ~/.persona/bin/persona-node && test -x ~/.persona/bin/persona-link && "
                             "test -s ~/.persona/link.json && test ! -e ~/.persona/hub.json", "the paired node files")
    machine.must(node_home + blocks[2], "start the node as the document's no-service-manager block says")

    def online():
        code, body, _ = api(machine, "GET", "/api/v1/machines")
        if code != 0:
            return None
        machines = json.loads(body).get("machines") or []
        return next((m for m in machines if m.get("id") == "ci-node" and m.get("online") is True
                     and m.get("node_version") == release["version"]), None)

    found = wait_for("the paired core node in the hub's machine list", 150, online)
    check(found.get("kind") == "link" and found.get("transport") == "link", f"the node's transport: {found}")
    for program in ("persona-node", "persona-link"):
        got = machine.copy_out(f"/root/core-install-node/.persona/bin/{program}", work / f"installed-core-{program}")
        check(sha256(got) == sha256(release["core"] / f"{program}-{PLAT}"), f"the installed {program} is not the core build")
        check(has_core_tag(got, env), f"the installed {program} lacks {CORE_TAG}")
    return found


def manifest(release, version, build, edition):
    """A release manifest as a hub's update check reads it; its downloads are never fetched by the checks below."""
    m = {"version": version, "build": build, "commit": release["commit"], "released": "2026-01-01T00:00:00Z", "protocol": 1,
         "files": {PLAT: {"name": f"personad-{PLAT}.gz", "size": 1, "sha256": "0" * 64, "binary_sha256": "0" * 64}}}
    if edition == "core":
        m["edition"] = "core"
        m["files"][PLAT]["served"] = f"core-personad-{PLAT}.gz"
    return json.dumps(m)


def later(build, days):
    t = datetime.datetime.strptime(str(build), "%Y%m%d%H%M") + datetime.timedelta(days=days)
    return int(t.strftime("%Y%m%d%H%M"))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--keep", action="store_true", help="leave the containers, the network and the work directory")
    parser.add_argument("--timeout", type=int, default=1500, help="seconds for the whole check")
    args = parser.parse_args()

    def alarm(*_):
        raise TimedOut(f"the whole check ({args.timeout}s)")

    signal.signal(signal.SIGALRM, alarm)
    signal.alarm(args.timeout)

    run_id = secrets.token_hex(4)
    prefix = f"persona-core-install-{run_id}"
    network, pg = f"{prefix}-net", f"{prefix}-pg"
    work = _make_work_dir()
    home = work / "home"
    (home / "tmp").mkdir(parents=True)
    site, machines, verdict, started = None, [], "FAIL", time.monotonic()
    try:
        blocks = doc_blocks()
        node_blocks = node_doc_blocks()
        env = clean_env(home)
        r = docker("network", "create", network)
        check(r.returncode == 0, f"docker network: {r.stderr.strip()}")
        gateway = must([DOCKER, "network", "inspect", network, "--format", "{{(index .IPAM.Config 0).Gateway}}"], 30,
                       "the network's gateway").strip()
        # The site's address is in the binaries (their update URL) and in install.sh: listen first, then build.
        (work / "site").mkdir()
        site = Site(work / "site", gateway)
        site_url = f"http://{gateway}:{site.port}"
        (work / "site").rmdir()
        # Start Postgres and both clean containers concurrently with package builds so container image pulls and
        # Postgres init overlap with Go compilation instead of sitting on the critical path.
        password = secrets.token_hex(8)
        database = lambda name: f"postgres://persona:{password}@{pg}:5432/{name}?sslmode=disable"  # noqa: E731

        def prepare_containers():
            r = docker("run", "--detach", "--name", pg, "--network", network, "-e", "POSTGRES_USER=persona",
                       "-e", f"POSTGRES_PASSWORD={password}", "-e", "POSTGRES_DB=persona", POSTGRES,
                       "-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off", timeout=300)
            check(r.returncode == 0, f"postgres container: {r.stderr.strip()}")
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as mpool:
                core_f = mpool.submit(Machine, f"{prefix}-core", network)
                full_f = mpool.submit(Machine, f"{prefix}-full", network)
                wait_for("Postgres readiness", 90, lambda: docker(
                    "exec", pg, "psql", "-h", "127.0.0.1", "-U", "persona", "-d", "persona", "-c", "select 1", timeout=10).returncode == 0)
                must([DOCKER, "exec", pg, "createdb", "-h", "127.0.0.1", "-U", "persona", "persona_full"], 30, "the full edition's database")
                return core_f.result(), full_f.result()

        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as prep_pool:
            pkg_future = prep_pool.submit(build_packages, work, env, site_url + "/dl")
            ctr_future = prep_pool.submit(prepare_containers)
            release = pkg_future.result()
            core, full = ctr_future.result()
        machines.extend((core, full))

        def _check_edition_tags(program):
            check(has_core_tag(release["core"] / f"{program}-{PLAT}", env), f"the core edition's {program} lacks {CORE_TAG}")
            check(not has_core_tag(release["full"] / f"{program}-{PLAT}", env), f"the full edition's {program} has {CORE_TAG}")

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(PROGRAMS)) as tpool:
            list(tpool.map(_check_edition_tags, PROGRAMS))
        print(f"packages: {release['version']} for {PLAT}, both editions, served at {site_url}", flush=True)

        def documented_checks(machine, head_script, expect_core):
            checks = blocks[4] if expect_core else blocks[4].replace("grep 'modules: loaded none'", "grep 'modules: loaded'") \
                .replace("cat ~/.persona/bin/.edition", "test ! -e ~/.persona/bin/.edition")
            return machine.sh(head_script + checks, 30)

        def passes(machine, head_script, expect_core):
            r = documented_checks(machine, head_script, expect_core)
            return r if r.returncode == 0 else None

        # Precompute expected SHA-256 digests once in parallel so core and full container checks do not re-hash them.
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(HUB_PROGRAMS) * 2) as hpool:
            core_hub_hashes = dict(zip(HUB_PROGRAMS, hpool.map(lambda p: sha256(release["core"] / f"{p}-{PLAT}"), HUB_PROGRAMS)))
            full_hub_hashes = dict(zip(HUB_PROGRAMS, hpool.map(lambda p: sha256(release["full"] / f"{p}-{PLAT}"), HUB_PROGRAMS)))

        # Run phase 1 (core edition install/checks/browser sign-in/node pairing) and phase 4 (full edition
        # install/checks/update check from the same flat directory) concurrently in their isolated containers and
        # databases (`persona` vs `persona_full`). Per-container IP filtering on Site keeps HTTP request assertions
        # exact, and phase 4 finishes before phase 2 mutates `dl/latest.json` and `dl/core-latest.json`.
        dl = release["site"] / "dl"

        def run_core_install_and_checks():
            logs = []
            mark = site.mark()
            _, head = install(core, blocks, site_url, database("persona"), "core edition")
            asked = site.since(mark, client_ip=core.ip)
            check(not full_names(asked), f"the --core install asked for a full edition file: {full_names(asked)}")
            check(f"/dl/core-personad-{PLAT}.gz" in asked and "/dl/core-SHA256SUMS" in asked, f"the --core install asked for {asked}")
            try:
                r = wait_for("the document's checks on the core edition", 180, lambda: passes(core, head, True))
            except TimedOut:
                raise Failed("the document's checks never passed on the core edition:\n"
                             + documented_checks(core, head, True).stderr[-800:] + "\n" + core.log())
            check('"ok":true' in r.stdout.replace(" ", ""), f"health: {r.stdout[:200]}")
            check(r.stdout.strip().splitlines()[-1] == "core", f"the edition file says {r.stdout.strip().splitlines()[-1]!r}")
            check("modules: loaded none" in r.stdout, "the manager's module list")

            def _verify_core_program(program):
                got = core.copy_out(f"/root/.persona/bin/{program}", work / f"installed-core-{program}")
                check(sha256(got) == core_hub_hashes[program], f"the installed {program} is not the core edition's build")
                check(has_core_tag(got, env), f"the installed {program} lacks {CORE_TAG}")

            with concurrent.futures.ThreadPoolExecutor(max_workers=len(HUB_PROGRAMS)) as vpool:
                list(vpool.map(_verify_core_program, HUB_PROGRAMS))
            version = core.must("~/.persona/bin/personad version -v", "personad version")
            check(version.splitlines()[0] == release["version"] and f"channel release, build {release['build']}" in version,
                  f"personad version -v: {version!r}")

            def wait_hello_features(machine, seconds=30):
                def probe():
                    code, body, _ = api(machine, "GET", "/api/v1/health")
                    if code != 0:
                        return None
                    try:
                        data = json.loads(body)
                    except json.JSONDecodeError:
                        return None
                    feats = set(data.get("features") or [])
                    return feats if "modules" in feats else None
                return wait_for("the hello modules marker", seconds, probe)

            health = json.loads(r.stdout.splitlines()[0])
            features = set(health.get("features") or [])
            if "modules" not in features:
                # The manager prints `modules: loaded none` slightly before its bus hello reaches the hub's /api/v1/health
                # feature set; wait briefly for that handshake instead of flaking on a tight poll window.
                features = wait_hello_features(core, 30)
            check("modules" in features, "the hello lacks the modules marker")
            built_in = {p.parent.name for p in (SERVER / "internal/modules").glob("*/module.json")}
            module_flags = sorted(f for f in features if f.startswith("module.") and f.removeprefix("module.") in built_in)
            check(not module_flags, f"the core-only hello announces built-in module flags: {module_flags}")
            client_flags = sorted(f for f in features if f.startswith("module.") and f.removeprefix("module.") not in built_in)
            logs.append(f"hello: modules marker present, no built-in module.<id> flag (client-only: {', '.join(client_flags) or 'none'})")
            logs.append(browser_sign_in(core))
            mark = site.mark()
            node = pair_node(core, head, node_blocks, release, work, env)
            asked = site.since(mark, client_ip=core.ip)
            check(not full_names(asked), f"the core node install asked for a full edition file: {full_names(asked)}")
            check(f"/dl/core-persona-node-{PLAT}.gz" in asked and f"/dl/core-persona-link-{PLAT}.gz" in asked
                  and f"/dl/{release['version']}/core-manifest.json" in asked,
                  f"the core node install asked for {asked}")
            logs.append(f"node: {node['id']} paired and online over Persona Link; core persona-node and persona-link")
            logs.append("core edition: installed by the document, hub and manager run, modules: loaded none")
            return head, logs

        def run_full_install_and_checks():
            mark = site.mark()
            _, full_head = install(full, blocks, site_url, database("persona_full"), "full edition",
                                   edit=lambda s: s.replace(" --core", ""))
            asked = site.since(mark, client_ip=full.ip)
            check(not core_names(asked), f"the full install asked for a core file: {core_names(asked)}")
            check(f"/dl/personad-{PLAT}.gz" in asked and "/dl/SHA256SUMS" in asked, f"the full install asked for {asked}")
            try:
                r = wait_for("the checks on the full edition", 180, lambda: passes(full, full_head, False))
            except TimedOut:
                raise Failed("the checks never passed on the full edition:\n"
                             + documented_checks(full, full_head, False).stderr[-800:] + "\n" + full.log())
            loaded = re.search(r"modules: loaded (.+)", r.stdout)
            check(loaded and loaded.group(1).strip() != "none",
                  f"the full edition's manager loaded {loaded.group(1) if loaded else '?'}")

            def _verify_full_program(program):
                got = full.copy_out(f"/root/.persona/bin/{program}", work / f"installed-full-{program}")
                check(sha256(got) == full_hub_hashes[program], f"the installed {program} is not the full edition's build")

            with concurrent.futures.ThreadPoolExecutor(max_workers=len(HUB_PROGRAMS)) as vpool:
                list(vpool.map(_verify_full_program, HUB_PROGRAMS))
            mark = site.mark()
            code, body, err = api(full, "POST", "/api/v1/hub/update/check")
            check(code == 0, f"the full hub's update check failed: {err.strip()[-400:]}")
            asked = site.since(mark, client_ip=full.ip)
            check("/dl/latest.json" in asked and not core_names(asked), f"the full hub's update check asked for {asked}")
            return f"full edition: installed from the same directory, modules: loaded {loaded.group(1).strip()}"

        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as inst_pool:
            core_inst_f = inst_pool.submit(run_core_install_and_checks)
            full_inst_f = inst_pool.submit(run_full_install_and_checks)
            head, core_logs = core_inst_f.result()
            full_log = full_inst_f.result()
        for line in core_logs:
            print(line, flush=True)
        print(full_log, flush=True)

        # Stop the full container before mutating dl/latest.json for the core update-isolation checks.
        docker("rm", "--force", "--volumes", full.name, timeout=60)

        # 2. Updates stay core-only. A newer release of each edition appears; the hub sees only its own.
        newer_core, newer_full = "v0.0.1-ci-core", "v9.9.9-ci-full"
        real_core_manifest = (dl / "core-latest.json").read_text()
        (dl / "core-latest.json").write_text(manifest(release, newer_core, later(release["build"], 1), "core"))
        (dl / "latest.json").write_text(manifest(release, newer_full, later(release["build"], 2), "full"))
        mark = site.mark()
        code, body, err = api(core, "POST", "/api/v1/hub/update/check")
        check(code == 0, f"the update check failed: {err.strip()[-400:]}")
        view = json.loads(body)
        latest = view.get("latest") or {}
        check(view.get("can_update") is True, f"a release build with an update URL does not update itself: {body[:400]}")
        check(latest.get("version") == newer_core and latest.get("newer") is True,
              f"the hub's newest release is {latest.get('version')!r}, want the core edition's {newer_core}")
        asked = site.since(mark, client_ip=core.ip)
        check("/dl/core-latest.json" in asked and "/dl/latest.json" not in asked, f"the update check asked for {asked}")
        # A full manifest under the core's name is refused: the hub does not offer it.
        (dl / "core-latest.json").write_text(manifest(release, newer_full, later(release["build"], 3), "full"))
        code, body, err = api(core, "POST", "/api/v1/hub/update/check")
        offered = ""
        if code == 0:
            offered = (json.loads(body).get("latest") or {}).get("version", "")
        check(offered != newer_full, f"a full release served as core-latest.json was offered: {body[:400]}")
        (dl / "core-latest.json").write_text(real_core_manifest)
        print(f"updates: the hub read core-latest.json only, saw {newer_core}, never {newer_full}", flush=True)

        # 3. The installer again, without --core: still the core edition.
        mark = site.mark()
        again = core.must(head + blocks[2].replace(" --core", ""), "the installer again without --core", timeout=600)
        check("core edition" in again, f"the installer did not say it keeps the core edition:\n{again[-600:]}")
        asked = site.since(mark, client_ip=core.ip)
        check(not full_names(asked) and core_names(asked), f"the second install asked for {asked}")
        got = core.copy_out("/root/.persona/bin/personad", work / "installed-again-personad")
        check(sha256(got) == core_hub_hashes["personad"], "the second install replaced the core edition's personad")
        check(core.must("cat ~/.persona/bin/.edition", "the edition file").strip() == "core", "the edition file changed")
        print("installer: a second run without --core kept the core edition", flush=True)
        verdict = "PASS"
    except Failed as e:
        print(f"core-install: {e}", file=sys.stderr)
    except TimedOut as e:
        verdict = "TIMEOUT"
        print(f"core-install: timed out waiting for {e}", file=sys.stderr)
    finally:
        signal.alarm(0)
        if site:
            site.close()
        if args.keep:
            print(f"kept: {work}, containers and network {prefix}-*", file=sys.stderr)
        else:
            for name in {m.name for m in machines} | {f"{prefix}-core", f"{prefix}-full", pg}:
                docker("rm", "--force", "--volumes", name, timeout=60)
            docker("network", "rm", network, timeout=60)
            shutil.rmtree(work, ignore_errors=True)
    print(f"{verdict} core-install: the core edition installs from its packages by docs/operations/core-install.md, stays core-only, "
          f"and the full edition is unchanged ({int(time.monotonic() - started)}s)")
    return 0 if verdict == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
