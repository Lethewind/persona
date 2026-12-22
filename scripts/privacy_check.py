#!/usr/bin/env python3
"""Fail when the repository holds this person's private values (CLAUDE.md: no intranet or personal data, ever).

    python3 scripts/privacy_check.py            # tracked files (content and paths)
    python3 scripts/privacy_check.py --staged   # what `git commit` is about to record, plus its message file if given
    python3 scripts/privacy_check.py --unstaged # tracked worktree edits not staged yet, line by line
    python3 scripts/privacy_check.py --staged --commit-msg .git/COMMIT_EDITMSG   # the commit-msg hook (commit_msg_lines)
    python3 scripts/privacy_check.py --range origin/main..HEAD   # what those commits change, and their messages;
                                                     # all of HEAD when the two share no history (an orphan branch)
    python3 scripts/privacy_check.py --range <base sha>..<head> --message <file>   # plus text recorded as it is, every
                                                     # line (merge-pr.sh: the fetched base sha, the squash message)

Every mode reads what Git records: a symlink is scanned as its link text, never the file it points to; --staged and
--range take added, copied, modified, renamed and type-changed files (a file turned into a symlink); the tracked-files
scan reads a tracked file the worktree lacks (sparse checkout, skip-worktree, deleted but not staged) from the index.
While a merge is being committed (MERGE_HEAD), --staged takes only what the merge commit adds: the lines new relative
to every parent (merge_new_lines), never a file staged as a merged branch already recorded it (#27805). An ordinary
staged commit likewise scans only the lines new relative to HEAD (#28761). --range applies the same rule from the
merge base to HEAD (#28969); when the range merges a side already known to be on the public mainline, that parent is
also a reference, so its existing lines are not attributed to the branch. The first commit, added files, unrelated
histories, binary or gitlink sides and file-mode changes have no comparable old text and are scanned whole.

What counts as private comes from this machine, never from the repo: the values of ~/.config/persona/config.json
(hosts, hub address, machine names, Apple ids, emails), ~/.config/persona/private-words.txt (one word per line:
internal project names, people, anything else) and CLAUDE.local.md's `code spans`. On top of that, any private IPv4
address, any email outside example.* domains, any DSN-shaped value (a 32-hex key in a URL's user part, whatever the
host), and the names in BANNED_NAMES (vendors and internal repositories that only extensions may name). A hit says what kind of value matched and where it comes from (a config key path such as
`machines.id`, private-words.txt, CLAUDE.local.md, the home directory), never the value. Install as a hook:
scripts/hooks/pre-commit (docs/operations/testing.md).

Values match as substrings, ignoring case, with two narrower rules: a short value (under six letters and digits) only as
a word of its own, and an app identifier (a reverse-DNS value held only under a `bundle_id`, `application_id` or
`app_group` key) only as a whole identifier, so what is derived from it with dots (group.<id>, <id>.widgets) matches
and a longer identifier that merely starts the same way (<id>d, <id>-node) does not (#9461).

Not private: loopback addresses (127.0.0.0/8, ::1, also with a port or as a URL's host) even when the config or
CLAUDE.local.md holds one, hosts under the example domains (RFC 2606, RFC 6761: example and example.com/.net/.org,
and the .test, .invalid and .localhost TLDs) held there as placeholders, the documentation and IETF protocol ranges
(192.0.0.0/24), an `xcode` in /Applications,
values config.example.json ships as defaults, exact generic provisioning profile labels already published in origin/main's
mapping/fixture (only under app_store.provisioning_profiles), a config value made only of ASCII letters that a `!word` line in
private-words.txt takes back (an ordinary word, a machine id named after a room), the repo's own Go module path (it
names the GitHub owner),
CLAUDE.local.md spans that only name repo files, commands or config keys, a listed word of one case run where the text
spells it only across a camel-case join ("fooBar", only_in_camel_joins), and in site/ and the public installation docs
the contact address and domain the App Store and the OAuth consent screen publish anyway. Generic email-pattern
hits are also exempt only in the hash-pinned Harmony SSH third-party license bundle; config values, private words,
banned names and private IPs still scan.
"""
import ast, hashlib, io, ipaddress, json, os, plistlib, re, stat, subprocess, sys, tempfile
from functools import lru_cache
from pathlib import PurePosixPath
from urllib.parse import unquote, urlsplit
from xml.parsers.expat import ExpatError

ROOT = subprocess.run(["git", "-C", os.environ.get("PERSONA_PRIVACY_ROOT") or os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                       "rev-parse", "--show-toplevel"], capture_output=True, encoding="utf-8", check=True).stdout.strip()
HOME = os.path.expanduser("~")
# Environment variables that name a build config, current name first (config_values reads each one set).
CONFIG_ENV = ("PERSONA_CONFIG", "JARVIS_CONFIG")
# Values too generic to search for (a machine called "mac", an OS name).
IGNORE = {"darwin", "linux", "local", "ssh", "true", "false", "server", "localhost"}
# Files that may hold placeholders that look like the real thing.
SKIP_FILES = {"scripts/privacy_check.py"}
PUBLIC_ATTRIBUTION_MANIFEST = "harmony/native/ssh/licenses/public-attribution.json"
PUBLIC_ATTRIBUTION_INVENTORIES = (
    "harmony/native/ssh/licenses/locked-inventory.json",
    "harmony/native/ssh/licenses/sdk-runtime/supplemental-inventory.json",
)
PUBLIC_ATTRIBUTION_HTML = "harmony/entry/src/main/resources/rawfile/native-ssh-licenses.html"
PUBLIC_ATTRIBUTION_SUPPORT = (PUBLIC_ATTRIBUTION_MANIFEST, *PUBLIC_ATTRIBUTION_INVENTORIES,
                              PUBLIC_ATTRIBUTION_HTML)
SHA256 = re.compile(r"[0-9a-f]{64}")
PUBLIC_CRATE_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*")
PUBLIC_CRATE_VERSION = re.compile(r"[0-9][A-Za-z0-9.+-]*")
# Config keys whose values are published on purpose (App Store contact, the site's address, where personad is published):
# fine in PUBLIC_DIRS.
PUBLIC_KEYS = {"feedback_email", "privacy_url", "site_url"}
# Hosts many people publish on: a URL there is told apart by its path, so the term keeps the path (a privacy policy that
# is a Google Doc must not make every docs.google.com link private).
SHARED_HOSTS = {"docs.google.com", "drive.google.com", "sites.google.com", "github.com", "gist.github.com",
                "raw.githubusercontent.com", "notion.so", "www.notion.so"}


def url_term(url):
    """What of a URL value to look for: its host, or host + path on a shared host."""
    raw = url.strip()
    if not raw:
        return ""
    try:
        parts = urlsplit(raw if "://" in raw or raw.startswith("//") else "//" + raw)
        host = (parts.hostname or "").rstrip(".")
    except ValueError:
        return ""
    if not host:
        return ""
    if host in SHARED_HOSTS:
        path = parts.path.rstrip("/")
        return host + path if path else ""
    return host


def strings(o, key=()):
    """(key path, value) for every string in a JSON value, the path a tuple of keys (("hub", "url")); a list item takes
    its list's path (("machines", "id"))."""
    if isinstance(o, dict):
        for k, v in o.items():
            yield from strings(v, key + (k,))
    elif isinstance(o, list):
        for v in o:
            yield from strings(v, key)
    elif isinstance(o, str) and o:
        yield key, o


def example_values():
    try:
        with open(os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "config.example.json"), encoding="utf-8") as source:
            return {v for _, v in strings(json.load(source))}
    except (OSError, ValueError):
        return set()


def standard_app(key, value):
    """An app in /Applications (the `xcode` key): every Mac has the same path, it names no person or machine."""
    return key == "xcode" and re.fullmatch(r"/Applications/[\w .-]+\.app/?", value) is not None


def profile_labels(source, function_name):
    """Read public literal profile labels, never execute a config helper or a historical fixture."""
    try:
        tree = ast.parse(source)
    except SyntaxError:
        return set()
    labels = set()
    for function in tree.body:
        if not isinstance(function, ast.FunctionDef) or function.name != function_name:
            continue
        for node in ast.walk(function):
            if not isinstance(node, ast.Assign):
                continue
            names = {target.id for target in node.targets if isinstance(target, ast.Name)}
            if function_name == "provisioning_profiles" and "profiles" in names and isinstance(node.value, ast.Dict):
                labels.update(value.value for value in node.value.values
                              if isinstance(value, ast.Constant) and isinstance(value.value, str) and value.value.strip())
            if function_name != "export_options" or "plist" not in names:
                continue
            value = node.value
            marker = "__privacy_dynamic_field__"
            if isinstance(value, ast.JoinedStr):
                text = "".join(part.value if isinstance(part, ast.Constant) and isinstance(part.value, str)
                               else marker for part in value.values)
            elif isinstance(value, ast.Constant) and isinstance(value.value, str):
                text = value.value
            else:
                continue
            try:
                options = plistlib.loads(text.encode())
                profiles = options.get("provisioningProfiles", {}) if isinstance(options, dict) else {}
            except (ValueError, plistlib.InvalidFileException, ExpatError):
                continue
            if isinstance(profiles, dict):
                labels.update(name for name in profiles.values()
                              if isinstance(name, str) and name.strip() and marker not in name)
    return labels


@lru_cache(maxsize=1)
def public_profile_labels():
    """Exact generic labels already published as defaults or deployment fixture data (#1245)."""
    source_root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    sources = (("scripts/persona_config.py", "provisioning_profiles"),
               ("scripts/test/fixtures/deployment/persona_config.py.fixture", "export_options"))
    labels = set()
    for path, function in sources:
        try:
            source = subprocess.run(["git", "-C", source_root, "show", "origin/main:" + path],
                                    capture_output=True, encoding="utf-8", timeout=10)
        except (OSError, subprocess.TimeoutExpired):
            continue
        if source.returncode == 0:
            labels.update(profile_labels(source.stdout, function))
        # No published definition means no waiver; adding a private label in this PR cannot approve itself.
    return frozenset(labels)


def config_values():
    """The config's values, each with the key paths it is held under, and the subset that is published on purpose
    (PUBLIC_KEYS)."""
    out, public = {}, set()
    base = os.environ.get("XDG_CONFIG_HOME") or os.path.join(HOME, ".config")
    # Scan both profiles, even when only one is selected for deployment.
    paths = {os.path.join(base, brand, "config.json") for brand in ("persona", "jarvis")}
    paths.update(os.path.expanduser(os.environ[key]) for key in CONFIG_ENV if os.environ.get(key))
    defaults = example_values()
    for path in paths:
        # The runtime's hub.json contains credentials. A build config override
        # or symlink must never make the repository scanner open that file.
        if any(os.path.normcase(os.path.basename(p)) == "hub.json" for p in (path, os.path.realpath(path))):
            continue
        try:
            with open(path, encoding="utf-8") as source:
                cfg = json.load(source)
        except (OSError, ValueError):
            continue
        for key_path, o in strings(cfg):
            key = key_path[-1] if key_path else ""
            if key in ("os", "simulator") or o in defaults or standard_app(key, o):
                continue
            if len(key_path) == 3 and key_path[:2] == ("app_store", "provisioning_profiles") and o in public_profile_labels():
                continue  # Only this config source is generic; another key or an explicit private word still wins.
            if key == "url" or key.endswith("_url"):
                o = url_term(o)
                if not o:
                    continue
            elif key.endswith("path"):
                o = o.replace(HOME, "~")
            out.setdefault(o, set()).add(key_path)
            if key in PUBLIC_KEYS:
                public.add(o)
    return out, public


# A token that looks like somebody's value: a long id mixing letters and digits (key ids, team ids, hostnames like
# n12-345), a run of six or more digits (app ids), or a host under a real TLD. Repo paths, commands and config keys
# (`docs/operations/config.md`, `python3 scripts/x.py`, `google.proxy`) have none.
ID_LIKE = re.compile(r"(?=[\w-]*\d)(?=[\w-]*[A-Za-z])[\w-]{8,}|\d{6,}")


def private_looking(span):
    if ID_LIKE.search(span) or "@" in span or IPV4.search(span):
        return True
    for host in re.findall(r"[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+", span):
        if host.rsplit(".", 1)[-1].lower() in REAL_TLDS and not host.lower().endswith((".md", ".py", ".sh", ".json")):
            return True
    return False


# What a `!word` line in private-words.txt can take back: a config value that is an ordinary word (a machine id named
# after a room) matches every variable, comment and environment variable of that name. Only ASCII letters: a host with
# a domain, an address, an email, a path or an id is never taken back. The waiver is by value, under every key that
# holds it (an ssh alias or URL host spelled like the machine id goes with it).
WAIVABLE = re.compile(r"[A-Za-z]+")
# How a hit names a config key. Schema keys are snake_case words; any other key (provisioning_profiles is keyed by
# bundle ids), or one that is itself a private value, shows as `*`: the report never carries a value.
KEY_NAME = re.compile(r"[a-z][a-z0-9_]*")

# App identifiers (#9461): a config value held only under one of these keys (app.bundle_id,
# app.watch_widget_bundle_id, android.application_id, app.app_group, …) and shaped like a reverse-DNS id. Everything
# the apps derive from one adds dot-separated parts (group.<id>, <id>.watchkitapp.widgets, <TEAM ID>.<id>), so it is
# matched as a whole identifier: not continued by a letter, digit, `_` or `-`. A substring match also flagged another
# identifier that only starts the same way, a public default committed on purpose, failing every whole-repo scan.
APP_ID_KEY = re.compile(r"(?:[a-z0-9_]*_)?(?:bundle_id|application_id|app_group)")
REVERSE_DNS = re.compile(r"[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+")


class AppIdentifier(str):
    """A private value problems() matches as a whole identifier (APP_ID_KEY); otherwise the plain value."""


def word_list():
    """The listed words, each with the file that lists it, and the config values `!word` lines take back (lowercase)."""
    out, waived = {}, set()
    base = os.environ.get("XDG_CONFIG_HOME") or os.path.join(HOME, ".config")
    for brand in ("persona", "jarvis"):
        name = os.path.join(brand, "private-words.txt")
        try:
            with open(os.path.join(base, name), encoding="utf-8") as source:
                for n, line in enumerate(source, 1):
                    line = line.strip()
                    if not line or line.startswith("#"):
                        continue
                    if line.startswith("!"):
                        word = line[1:].strip()
                        if WAIVABLE.fullmatch(word):
                            waived.add(word.lower())
                            continue
                        # The line number only: the value may be private.
                        print("privacy_check: %s:%d: a `!` line only takes back a config value made of ASCII letters; "
                              "searched as written instead" % (name, n), file=sys.stderr)
                    out.setdefault(line, set()).add("private-words.txt")
        except OSError:
            pass
    local = os.path.join(ROOT, "CLAUDE.local.md")
    if os.path.exists(local):
        for span in re.findall(r"`([^`\n]{4,})`", open(local, encoding="utf-8").read()):
            if private_looking(span):  # hosts, addresses, accounts, ids; not prose, repo paths or commands
                out.setdefault(span.strip(), set()).add("CLAUDE.local.md")
    return out, waived


def loopback(value):
    """127.0.0.0/8, ::1 and localhost are every machine's own address, not anybody's private value: bare, as host:port
    or [IPv6]:port, or as a URL's host (http://127.0.0.1:18660/x)."""
    value = value.strip()
    try:
        return ipaddress.ip_address(value.strip("[]")).is_loopback
    except ValueError:
        pass
    try:
        parts = urlsplit(value if "://" in value else "//" + value)
        parts.port  # raises ValueError on a port that is not a number in range
    except ValueError:
        return False
    host = parts.hostname or ""
    if parts.username is not None or not host:
        return False
    if host == "localhost":
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


# Example domains (RFC 2606, RFC 6761): every host under example.com, .net or .org, and under the example, test,
# invalid and localhost TLDs.
RESERVED_DOMAINS = ("example.com", "example.net", "example.org")
RESERVED_TLDS = {"example", "test", "invalid", "localhost"}
# Published by the installer and operational docs, so it is not an operator-private value (#18376).
SERVICE_ACCOUNT_HOMES = frozenset({"persona"})
# "runner" is the fixed account on every GitHub-hosted runner. Third-party prebuilt frameworks
# embed its public CI build paths (Sentry 9.37.1's /Users/runner/work/sentry-cocoa/...), which
# made the iOS bundle gate report a 13-char "private value" (/Users/runner) on a public
# dependency (#36079). It is only treated as a shared CI account while a CI harness is active, so
# a developer machine whose account happens to be named "runner" keeps the home-path check.
CI_RUNNER_HOMES = frozenset({"runner"})


def public_home_user(user):
    """A home account name that cannot identify one operator: shipped service accounts and the
    shared CI runner account (only inside a CI harness)."""
    if user in SERVICE_ACCOUNT_HOMES:
        return True
    if user in CI_RUNNER_HOMES and os.environ.get("GITHUB_ACTIONS") == "true":
        return True
    return False


def reserved(value):
    """A host under an example domain names nobody: a config that holds one as a placeholder must not make every
    me@example.com private. Bare, as host:port or as a URL's host (https://relay.example.com:443/x), not with a user."""
    value = value.strip()
    try:
        parts = urlsplit(value if "://" in value else "//" + value)
        parts.port  # raises ValueError on a port that is not a number in range
    except ValueError:
        return False
    host = parts.hostname or ""
    if parts.username is not None or not host:
        return False
    labels = host.split(".")
    if labels[-1] in RESERVED_TLDS and len(labels) >= 3 and labels[0] in REAL_TLDS:
        # A reverse-DNS id (a bundle id, com.<owner>.persona.test) is not a host: it names the domain it reverses.
        labels.reverse()
        host = ".".join(labels)
    return labels[-1] in RESERVED_TLDS or any(host == d or host.endswith("." + d) for d in RESERVED_DOMAINS)


def term_sources():
    """Words to look for, longest first, each with where it comes from ("config machines.id", "private-words.txt",
    "CLAUDE.local.md", "the home directory"); those of them allowed in PUBLIC_DIRS; and those a `!word` line could
    take back (config values of ASCII letters that no file lists plainly)."""
    config, public = config_values()
    listed, waived = word_list()
    plain = {v.lower() for v in listed}
    private = {v.lower() for v in config} | plain

    def label(path):
        return "config " + ".".join(k if KEY_NAME.fullmatch(k) and k not in private else "*" for k in path)

    found = {v: {label(p) for p in paths} for v, paths in config.items() if v.lower() not in waived}
    waivable = {v for v in found if WAIVABLE.fullmatch(v) and v.lower() not in plain}
    for v, files in listed.items():
        found.setdefault(v, set()).update(files)
    found = {v: where for v, where in found.items()
             if len(v) >= 4 and v.lower() not in IGNORE and not loopback(v) and not reserved(v)}
    # held only under app-identifier keys and not also listed plainly: matched as a whole identifier (#9461)
    app_ids = {v for v, paths in config.items()
               if v in found and v.lower() not in plain and REVERSE_DNS.fullmatch(v)
               and all(path and APP_ID_KEY.fullmatch(path[-1]) for path in paths)}
    found = {(AppIdentifier(v) if v in app_ids else v): where for v, where in found.items()}
    user = os.path.basename(HOME)
    if len(user) >= 3 and not public_home_user(user):
        for v in ("/Users/" + user, "/home/" + user):
            found.setdefault(v, set()).add("the home directory")
    return {v: sorted(found[v]) for v in sorted(found, key=len, reverse=True)}, public, waivable


# Exact governance references, not a global waiver for an administrator's coincident private first name (#2568).
# A changed line cannot approve itself: both the owner and each rendered line must already exist on origin/main.
PUBLIC_ADMIN_LINES = {
    ".github/CODEOWNERS": ("/docs/SUPER_RULES.md @{login}",),
    "CLAUDE.md": ("GitHub issue and explicit approval from administrator `{login}` in that issue before editing or opening a PR.",),
    "docs/README.md": ("file require explicit approval from administrator `{login}` in a GitHub issue before editing or opening a linked PR.",),
    "docs/SUPER_RULES.md": (
        "   Wait for administrator `{login}` to explicitly approve the proposed change in that issue. Only after that approval",
        "   open the issue and wait for `{login}`'s explicit approval before proceeding.",
    ),
}
PUBLIC_ADMIN_SOURCES = frozenset({"config app_store.external.review.first_name", "config app_store.testers.first_name"})


def regular_governance_files(head=None):
    """A symlink's target is not governance prose, even if its text equals an approved reference."""
    args = ["ls-tree", "-z", head] if head else ["ls-files", "--stage", "-z"]
    records = subprocess.run(["git", "-C", ROOT, *args, "--", *PUBLIC_ADMIN_LINES],
                             capture_output=True, check=True, timeout=10).stdout.split(b"\0")
    return {record.split(b"\t", 1)[1].decode("utf-8") for record in records
            if b"\t" in record and record.split(b" ", 1)[0] in (b"100644", b"100755")}


PUBLIC_ADMIN_OWNER = re.compile(r"/docs/SUPER_RULES\.md @([A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?)")


def public_admin_lines():
    """Exact published references by path; missing/unreadable evidence grants no exception."""
    try:
        base = subprocess.run(["git", "-C", ROOT, "rev-parse", "--verify", "origin/main^{commit}"],
                              capture_output=True, check=True, encoding="utf-8", timeout=10).stdout.strip()
        regular = regular_governance_files(base)
        published = git_file_data(list(regular), base + ":")
        # The reference line sits among .github/CODEOWNERS's generated owner block, so only a whole line is
        # one; an unmatched line (two owners, trailing text) and two different owners both grant nothing.
        logins = {owner.group(1)
                  for line in published.get(".github/CODEOWNERS", b"").decode("utf-8").splitlines()
                  for owner in (PUBLIC_ADMIN_OWNER.fullmatch(line),) if owner}
        if len(logins) != 1:
            return {}
        login = logins.pop()
        return {path: {line: login for template in templates
                       for line in (template.format(login=login),)
                       if line in published.get(path, b"").decode("utf-8").splitlines()}
                for path, templates in PUBLIC_ADMIN_LINES.items()}
    except (OSError, ValueError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
        return {}


def governance_words(path, line, words, sources, published):
    """Only the exact published login loses its first-name sources on an exact authorized line."""
    login = published.get(path, {}).get(line)
    if login is None:
        return words
    return [w for w in words if not (w == login and sources.get(w)
                                    and set(sources[w]) <= PUBLIC_ADMIN_SOURCES)]


def terms():
    """Words to look for, longest first, and those of them allowed in PUBLIC_DIRS."""
    found, public, _ = term_sources()
    return list(found), public


def module_paths():
    """The repo's own Go module paths (github.com/<owner>/...): every import carries them."""
    out = []
    for f in git("ls-files", "-z", "--", "*go.mod").decode().split("\0"):
        if f:
            m = re.search(r"^module\s+(\S+)", open(os.path.join(ROOT, f), encoding="utf-8").read(), re.M)
            if m:
                out.append(m.group(1).split("/")[0:3])
    return re.compile("|".join(re.escape("/".join(p)) for p in out), re.I) if out else None


# Not part of a longer dotted run of digits (a version, an OID): a digit, or a dot with a digit past it, on either side.
# A dot alone is punctuation, the end of a sentence or an ellipsis, and does not hide the address (#3924).
IPV4 = re.compile(r"(?<!\d)(?<!\d\.)(\d{1,3}(?:\.\d{1,3}){3})(?!\d|\.\d)")
# Documentation ranges (RFC 5737): what redacted fixtures and docs use for addresses. Also the IETF protocol
# assignments block (RFC 6890): Python counts it private, but it is nobody's intranet (bundled SDKs list 192.0.0.192
# as a cloud metadata address).
DOC_NETS = [ipaddress.ip_network(n) for n in ("192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "192.0.0.0/24")]
# The cloud instance metadata endpoint (AWS, GCE, Azure and the other major clouds all use 169.254.169.254):
# a well-known service endpoint that SSRF/DoH refusal tests spell literally, not a host on anybody's intranet.
# Python counts the whole link-local block private, so exempt only this exact /32; every other
# link-local address keeps flagging.
METADATA_IPS = [ipaddress.ip_address("169.254.169.254")]
EMAIL = re.compile(r"[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,})")
# What every IPV4 and EMAIL match holds. Both patterns try every start position (EMAIL backtracks at each word start);
# problems() runs them only on a line that has the hint, which a quick scan finds.
IPV4_HINT = re.compile(r"\d\.\d")
EMAIL_HINT = re.compile(r"[A-Za-z0-9._%+-]@[A-Za-z0-9-]")
# Placeholders (example domains, public mail providers, noreply) are fine; so are made-up TLDs (the fixture redactor
# scrambles domains): only addresses at a real-looking domain of somebody's are flagged.
OK_EMAIL_DOMAINS = re.compile(r"(^|\.)(example(\.(com|org|net))?|test|invalid|localhost|users\.noreply\.github\.com|anthropic\.com|"
                              r"apple\.com|gmail\.com|googlemail\.com|outlook\.com|hotmail\.com|icloud\.com|yahoo\.com|"
                              r"qq\.com|163\.com|126\.com|foxmail\.com|yeah\.net|188\.com|"
                              r"substack\.com|beehiiv\.com|"  # newsletter platforms (kb tests that their senders are not people)
                              r"b\.com)$")  # a@b.com: the placeholder in the Lark extension's skill (assistantskills/)
# A Sentry-style DSN: a URL whose user part is a 32-hex public key (and an optional 32-hex secret). A DSN lets anyone
# send to that project, so one never goes in the repository, whatever its host; the operator configures it on their own
# hub. Placeholders spell the key with non-hex letters (https://<key>@<host>/<project>).
DSN = re.compile(r"\b[A-Za-z][A-Za-z0-9+.-]*://[0-9A-Fa-f]{32}(?::[0-9A-Fa-f]{32})?@[^\s/\"'<>]+")
DSN_KIND = "DSN-shaped value (a 32-hex key in a URL's user part); use a placeholder such as https://<key>@<host>/<project>"
REAL_TLDS = {"com", "net", "org", "io", "cn", "dev", "app", "ai", "co", "me", "cc", "info", "so", "xyz", "top", "edu",
             "gov", "uk", "jp", "us", "de", "fr", "hk", "tw", "sg", "in", "ru", "kr", "tech", "cloud", "site", "work", "biz"}
# The public site (site/) shows a contact address on purpose: the OAuth consent screen requires one.
PUBLIC_DIRS = ("site/",)
# The site's own address is also quoted by the public install and getting-started entry points. Keep its configured
# value out of the private-word set in exactly these files; other config values and addresses remain private.
PUBLIC_SITE_DOCS = {"README.md", "README.zh-CN.md", "docs/operations/getting-started.md"}
# Top-level marketplace extensions (migrated from nwverse/persona-extensions) may carry vendor/service names
# (BANNED_NAMES), RFC 1918 fixture addresses (cloud-hosts, adb) and third-party identifiers (WhatsApp JIDs, mail
# fixtures). Personal config values, private words, DSNs and npm lockfile sources remain strictly checked.
EXTENSION_DIRS = ("extensions/",)
EXTENSION_COMMIT_PATHS = (
    "extensions/", "pluginkit/", "tools/", "catalog/",
    "scripts/extensions/", "schema/extension/author.schema.json",
)

# Names that are never in the repository, in any spelling (#4967): vendors and internal repositories Persona only
# reaches through extensions, which bring their own names. Case-insensitive, with a hyphen, underscore, space or
# nothing between the parts; checked in contents, paths and commit messages on every machine, CI included, with no
# private configuration needed. This file is the only place they are spelled, as patterns.
BANNED_NAMES = re.compile(r"aster[-_ ]?gate|open[-_ ]?lark|open[-_ ]?wechat|extensions[-_ ]?internal|corp[-_ ]?link",
                          re.IGNORECASE)
# The same pattern without IGNORECASE, run on the lowercased line problems() already has: about twice as fast. It finds
# the same spans when lowering kept every character in place (same length) and the line holds neither of the two
# characters IGNORECASE also takes for a pattern letter but lower() leaves alone (dotless i, long s); otherwise
# problems() falls back to BANNED_NAMES.
BANNED_NAMES_LOWER = re.compile(BANNED_NAMES.pattern)
CASE_FOLD_ONLY = ("\u0131", "\u017f")


CAMEL_JOIN = re.compile(r"[a-z][A-Z]")


def only_in_camel_joins(text, w):
    """Whether every place a word of one case run (no lowercase → uppercase step of its own) shows up in `text` has such
    a step inside it: two ordinary words joined into an identifier ("fooBar"), which happened to spell a listed word and
    flagged a design token (#3819). A word written with the step ("FooBar") is matched as before, camel-cased too."""
    if not w.isalpha() or CAMEL_JOIN.search(w):
        return False
    hits = [m.group(0) for m in re.finditer(re.escape(w), text, re.I)]
    return bool(hits) and all(CAMEL_JOIN.search(h) for h in hits)


def is_test_or_doc_path(path):
    """Return True for test fixtures, unit test files, and docs where synthetic RFC1918 IPs
    or mock example emails are routine placeholders rather than production leaks."""
    norm = path.replace("\\", "/")
    base = os.path.basename(norm)
    if norm.startswith("docs/") or "/docs/" in norm or "/testdata/" in norm or norm.startswith("testdata/"):
        return True
    stem, _ = os.path.splitext(base)
    return stem.startswith("test_") or stem.endswith("_test") or stem.endswith(".test") or ".test." in base


def problems_for_path(path, text, words, emails=True, allow_metadata=False, *, banned_names=True, private_ips=True):
    norm = path.replace("\\", "/")
    # Never self-flag comment lines inside scripts/privacy_check.py itself (#36698).
    if norm == "scripts/privacy_check.py" and text.lstrip().startswith("#"):
        return []
    exempt_examples = is_test_or_doc_path(norm)
    return problems(
        text,
        words,
        emails=emails and not exempt_examples,
        allow_metadata=allow_metadata,
        banned_names=banned_names,
        private_ips=private_ips and not exempt_examples,
    )


def problems(text, words, emails=True, allow_metadata=False, *, banned_names=True, private_ips=True):
    # allow_metadata is opted into by the repository scanner only. problems() is also shared by the release
    # bundle scanner (scripts/release/check_bundle_privacy.py), which keeps its own context rules and must
    # stay fail-closed for a bare metadata address; the exemption must not leak into that caller (#36550).
    found = []
    low = text.lower()
    for w in words:
        if isinstance(w, AppIdentifier):
            # a whole identifier, with what is derived from it by dot-separated parts (#9461)
            if re.search(r"(?<![a-z0-9_-])" + re.escape(w.lower()) + r"(?![a-z0-9_-])", low):
                found.append(w)
        # Short values (a name of 4–5 letters) only as a word of their own: inside identifiers ("inboxItem") they
        # matched by accident and flagged whole files.
        elif len(w) < 6 and w.isalnum():
            if re.search(r"(?<![a-z0-9])" + re.escape(w.lower()) + r"(?![a-z0-9])", low):
                found.append(w)
        elif w.lower() in low and not only_in_camel_joins(text, w):
            found.append(w)
    if banned_names:
        if len(low) == len(text) and not any(c in text for c in CASE_FOLD_ONLY):
            found += [text[m.start():m.end()] for m in BANNED_NAMES_LOWER.finditer(low)]
        else:
            found += [m.group(0) for m in BANNED_NAMES.finditer(text)]
    if private_ips:
        for m in IPV4.finditer(text) if "." in text and IPV4_HINT.search(text) else ():
            try:
                ip = ipaddress.ip_address(m.group(1))
            except ValueError:
                continue
            metadata_ok = allow_metadata and ip in METADATA_IPS
            if (ip.is_private and not ip.is_loopback and not ip.is_unspecified
                    and not any(ip in n for n in DOC_NETS) and not metadata_ok):
                found.append(m.group(1))
    dsns = [m.span() for m in DSN.finditer(text)] if "://" in text and "@" in text else []
    found += [text[a:b] for a, b in dsns]
    for m in EMAIL.finditer(text) if emails and "@" in text and EMAIL_HINT.search(text) else ():
        if any(a <= m.start() < b for a, b in dsns):
            continue  # the DSN's key@host: reported once, as a DSN
        domain = m.group(1).lower()
        if not OK_EMAIL_DOMAINS.search(domain) and domain.rsplit(".", 1)[-1] in REAL_TLDS:
            found.append(m.group(0))
    return found


def private_kind(value, sources=None):
    """What a hit is, never the value itself, and where the value comes from when it is a searched word (`sources`,
    from term_sources): the operator tells a false positive from a leak by it (#1065)."""
    if BANNED_NAMES.fullmatch(value):
        return "banned name (a vendor or internal repository; use the extension's own wording, #4967)"
    if DSN.fullmatch(value):
        return DSN_KIND
    kind = "private IP" if IPV4.fullmatch(value) else "email" if "@" in value else "private value (%d chars)" % len(value)
    where = (sources or {}).get(value)
    return kind + " from " + ", ".join(where) if where else kind


NPM_LOCK_FILES = {"package-lock.json", "npm-shrinkwrap.json"}
NPM_REGISTRY_HOST = "registry.npmjs.org"


def npm_source_allowed(source, link=False):
    if not isinstance(source, str) or not source or any(ord(c) < 32 or ord(c) == 127 or c == "\\" for c in source):
        return False
    try:
        url = urlsplit(source)
        if url.query or url.fragment or url.username is not None or url.password is not None:
            return False
        if url.scheme == "https":
            return url.hostname == NPM_REGISTRY_HOST and url.port in (None, 443)
        if url.scheme != "file" and not (link and not url.scheme):
            return False
        path = unquote(url.path)
        return (not url.netloc and bool(path) and not path.startswith("/")
                and not any(ord(c) < 32 or ord(c) == 127 or c in "\\:%?#" for c in path))
    except ValueError:
        return False


def unique_json_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key")
        result[key] = value
    return result


def npm_resolutions(node):
    if isinstance(node, dict):
        for key, value in node.items():
            if key == "resolved":
                yield value, node.get("link") is True
            yield from npm_resolutions(value)
    elif isinstance(node, list):
        for value in node:
            yield from npm_resolutions(value)


def json_field_lines(text, key):
    decoder = json.JSONDecoder()
    cursor = 0
    while True:
        start = text.find('"', cursor)
        if start < 0:
            return
        value, cursor = decoder.raw_decode(text, start)
        colon = cursor
        while colon < len(text) and text[colon].isspace():
            colon += 1
        if value == key and colon < len(text) and text[colon] == ":":
            yield text.count("\n", 0, start) + 1


def invalid_json_constant(value):
    raise ValueError("invalid JSON constant")


def npm_lock_problems(text):
    try:
        lock = json.loads(text, object_pairs_hook=unique_json_object, parse_constant=invalid_json_constant)
    except (ValueError, RecursionError):
        return [(1, "invalid npm lockfile")]
    if not isinstance(lock, dict):
        return [(1, "invalid npm lockfile")]
    try:
        found = []
        for line, (source, link) in zip(json_field_lines(text, "resolved"), npm_resolutions(lock)):
            if not isinstance(source, str):
                found.append((line, "invalid npm resolved field"))
            elif not npm_source_allowed(source, link):
                found.append((line, "unapproved npm source"))
        return found
    except (ValueError, RecursionError):
        return [(1, "invalid npm lockfile")]


def git(*args):
    return subprocess.run(["git", "-C", ROOT, *args], capture_output=True, check=True).stdout


# Git's exit status for an option it does not know (parse-options' usage error).
GIT_USAGE_ERROR = 129


def git_batch(names, prefix):
    """`git cat-file --batch` output for prefix + each name, in order (no name holds a line break). Requests are
    NUL-separated with -z; Git before 2.36 has no -z for cat-file and refuses it as an unknown option (#3224), so
    they then go one per line, which reads the same objects."""
    for z in (True, False):
        end = b"\0" if z else b"\n"
        requests = b"".join((prefix + name).encode() + end for name in names)
        # Spool requests in a seekable temp file so large batches (>64 KB) + large blobs cannot deadlock on pipes.
        with tempfile.TemporaryFile() as tf:
            tf.write(requests)
            tf.seek(0)
            try:
                return subprocess.run(["git", "-C", ROOT, "cat-file", "--batch", *(["-z"] if z else [])],
                                      stdin=tf, capture_output=True, check=True, timeout=120).stdout
            except subprocess.CalledProcessError as e:
                if not z or e.returncode != GIT_USAGE_ERROR:
                    raise


def git_file_data(files, prefix):
    """Read the same index/commit blobs as git show, using one bounded Git process."""
    safe = [name for name in files if "\n" not in name and "\r" not in name]
    data = {}
    fallback = [name for name in files if "\n" in name or "\r" in name]
    if safe:
        stream = io.BytesIO(git_batch(safe, prefix))
        for name in safe:
            header = stream.readline()
            if header.endswith(b" missing\n"):
                continue
            fields = header.split()
            if len(fields) != 3:
                raise ValueError("invalid Git batch header")
            size = int(fields[2])
            payload = stream.read(size)
            if size < 0 or len(payload) != size or stream.read(1) != b"\n":
                raise ValueError("truncated Git batch object")
            if fields[1] == b"blob":
                data[name] = payload
            else:
                # Preserve git show's rendering of gitlinks/other non-blob entries.
                fallback.append(name)
        if stream.read():
            raise ValueError("unexpected Git batch output")
    for name in fallback:
        try:
            data[name] = git("show", prefix + name)
        except subprocess.CalledProcessError:
            pass
    return data


def safe_public_path(value):
    if (not isinstance(value, str) or not value or "\\" in value or
            any(ord(char) < 32 or ord(char) == 127 for char in value)):
        return None
    path = PurePosixPath(value)
    if (str(path) != value or path.is_absolute() or
            any(part in ("", ".", "..") for part in path.parts)):
        return None
    return path


def inventory_notice_records(data, inventory_path):
    """Read only the pinned notice paths and hashes from the two exact SSH attribution inventories."""
    try:
        inventory = json.loads(data)
    except (UnicodeDecodeError, ValueError, TypeError, RecursionError):
        return None
    expected = {}
    if inventory_path == PUBLIC_ATTRIBUTION_INVENTORIES[0]:
        if not isinstance(inventory, list) or not inventory:
            return None
        entries = inventory
        for entry in entries:
            if not isinstance(entry, dict):
                return None
            name, version = entry.get("name"), entry.get("version")
            if (not isinstance(name, str) or not PUBLIC_CRATE_NAME.fullmatch(name) or
                    not isinstance(version, str) or not PUBLIC_CRATE_VERSION.fullmatch(version)):
                return None
            identity = name + "-" + version
            prefix = "licenses/" + identity + "/"
            notices = entry.get("notices")
            if not isinstance(notices, list) or not notices:
                return None
            for notice in notices:
                if not isinstance(notice, dict):
                    return None
                raw_path, digest = notice.get("path"), notice.get("sha256")
                relative = safe_public_path(raw_path)
                if (relative is None or len(relative.parts) < 3 or relative.parts[0] != "licenses" or
                        relative.parts[1] != identity or not raw_path.startswith(prefix) or
                        not isinstance(digest, str) or not SHA256.fullmatch(digest)):
                    return None
                path = "harmony/native/ssh/" + raw_path
                if path in expected:
                    return None
                expected[path] = digest
    elif inventory_path == PUBLIC_ATTRIBUTION_INVENTORIES[1]:
        if (not isinstance(inventory, dict) or type(inventory.get("schema_version")) is not int or
                inventory.get("schema_version") != 1 or not isinstance(inventory.get("items"), list) or
                not inventory["items"]):
            return None
        for entry in inventory["items"]:
            if not isinstance(entry, dict) or not isinstance(entry.get("notices"), list) or not entry["notices"]:
                return None
            for notice in entry["notices"]:
                if not isinstance(notice, dict):
                    return None
                raw_path, digest = notice.get("path"), notice.get("sha256")
                relative = safe_public_path(raw_path)
                if (relative is None or len(relative.parts) < 3 or
                        relative.parts[:2] != ("licenses", "sdk-runtime") or
                        not isinstance(digest, str) or not SHA256.fullmatch(digest)):
                    return None
                path = "harmony/native/ssh/" + raw_path
                if path in expected:
                    return None
                expected[path] = digest
    else:
        return None
    return expected or None


def public_attribution_records(manifest_data, support_data):
    """Validate the fixed public bundle and return only its exact, inventory-backed files."""
    try:
        manifest = json.loads(manifest_data)
    except (UnicodeDecodeError, ValueError, TypeError, RecursionError):
        return {}
    if (not isinstance(manifest, dict) or type(manifest.get("schema_version")) is not int or
            manifest.get("schema_version") != 1 or
            set(manifest) != {"schema_version", "inventories", "notices", "generated_html"}):
        return {}

    inventory_records = manifest.get("inventories")
    if not isinstance(inventory_records, list) or len(inventory_records) != len(PUBLIC_ATTRIBUTION_INVENTORIES):
        return {}
    inventory_hashes = {}
    for record in inventory_records:
        if not isinstance(record, dict) or set(record) != {"path", "sha256"}:
            return {}
        path, digest = record.get("path"), record.get("sha256")
        if path not in PUBLIC_ATTRIBUTION_INVENTORIES or not isinstance(digest, str) or not SHA256.fullmatch(digest):
            return {}
        if path in inventory_hashes:
            return {}
        data = support_data.get(path)
        if not isinstance(data, bytes) or hashlib.sha256(data).hexdigest() != digest:
            return {}
        inventory_hashes[path] = digest
    if set(inventory_hashes) != set(PUBLIC_ATTRIBUTION_INVENTORIES):
        return {}

    html_record = manifest.get("generated_html")
    if not isinstance(html_record, dict) or set(html_record) != {"path", "sha256"}:
        return {}
    if html_record.get("path") != PUBLIC_ATTRIBUTION_HTML:
        return {}
    html_hash = html_record.get("sha256")
    html_data = support_data.get(PUBLIC_ATTRIBUTION_HTML)
    if (not isinstance(html_hash, str) or not SHA256.fullmatch(html_hash) or not isinstance(html_data, bytes) or
            hashlib.sha256(html_data).hexdigest() != html_hash):
        return {}

    expected_notices = {}
    for path in PUBLIC_ATTRIBUTION_INVENTORIES:
        expected = inventory_notice_records(support_data[path], path)
        if expected is None or expected_notices.keys() & expected.keys():
            return {}
        expected_notices.update(expected)
    manifest_notices = manifest.get("notices")
    if not isinstance(manifest_notices, list) or not manifest_notices:
        return {}
    noticed = {}
    paths = []
    for record in manifest_notices:
        if not isinstance(record, dict) or set(record) != {"path", "sha256"}:
            return {}
        path, digest = record.get("path"), record.get("sha256")
        relative = safe_public_path(path)
        if (relative is None or not path.startswith("harmony/native/ssh/licenses/") or
                path == PUBLIC_ATTRIBUTION_MANIFEST or not isinstance(digest, str) or not SHA256.fullmatch(digest) or
                path in noticed):
            return {}
        noticed[path] = digest
        paths.append(path)
    if paths != sorted(paths) or noticed != expected_notices:
        return {}

    return {**noticed, **inventory_hashes, PUBLIC_ATTRIBUTION_HTML: html_hash}


def repo_regular_file(path):
    """Whether a safe repository path is a regular, nonsymlink worktree file."""
    relative = safe_public_path(path)
    if relative is None:
        return False
    current = ROOT
    try:
        for part in relative.parts:
            current = os.path.join(current, part)
            mode = os.lstat(current).st_mode
            if stat.S_ISLNK(mode):
                return False
        return stat.S_ISREG(mode)
    except OSError:
        return False


def git_regular_files(files, prefix):
    """The regular-file paths in the same index or commit snapshot as a staged/range scan."""
    if not files:
        return set()
    if prefix == ":":
        output = git("ls-files", "--stage", "-z", "--", *files)
        groups = {}
        for record in output.split(b"\0"):
            if not record:
                continue
            header, separator, raw_path = record.partition(b"\t")
            fields = header.split()
            if not separator or len(fields) != 3:
                raise ValueError("invalid staged file mode output")
            name = raw_path.decode("utf-8")
            groups.setdefault(name, []).append((fields[0], fields[2]))
        return {name for name, entries in groups.items()
                if len(entries) == 1 and entries[0][0] in (b"100644", b"100755") and entries[0][1] == b"0"}
    if not prefix.endswith(":"):
        raise ValueError("invalid attribution snapshot")
    head = prefix[:-1]
    output = git("ls-tree", "-r", "-z", "--full-tree", head, "--", *files)
    regular = set()
    for record in output.split(b"\0"):
        if not record:
            continue
        header, separator, raw_path = record.partition(b"\t")
        fields = header.split()
        if not separator or len(fields) != 3:
            raise ValueError("invalid commit file mode output")
        if fields[0] in (b"100644", b"100755") and fields[1] == b"blob":
            regular.add(raw_path.decode("utf-8"))
    return regular


GIT_OID = re.compile(rb"[0-9a-f]{40}|[0-9a-f]{64}")
# Git's empty tree, by object id length (SHA-1, SHA-256): the base of a range whose two ends share no history.
EMPTY_TREE = {40: "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
              64: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"}


def is_extension_commit_path(path):
    return any(path == p or (p.endswith("/") and path.startswith(p)) for p in EXTENSION_COMMIT_PATHS)


def extension_only_commits(base, head):
    """Commits in base..head whose touched paths are non-empty and lie strictly inside EXTENSION_COMMIT_PATHS.

    Uses `-m` so merge commits are checked against every parent and never treated as empty-path matches."""
    commits = head if base in EMPTY_TREE.values() else base + ".." + head
    raw = git("log", "-m", "-z", "--no-show-signature", "--no-renames", "--name-only", "--format=%x1e%H%x00", commits)
    touched = {}
    for chunk in raw.split(b"\x1e"):
        if not chunk:
            continue
        fields = [f.strip(b"\n") for f in chunk.split(b"\0") if f.strip(b"\n")]
        if not fields:
            continue
        oid_raw = fields[0]
        if not GIT_OID.fullmatch(oid_raw):
            continue
        oid = oid_raw.decode()
        paths = touched.setdefault(oid, set())
        for item in fields[1:]:
            paths.add(item.decode("utf-8", "replace"))
    return {oid for oid, paths in touched.items() if paths and all(is_extension_commit_path(p) for p in paths)}


def commit_messages(base, head):
    """(commit, message) of every commit in base..head (every commit reachable from head when base is the empty tree),
    newest first, from one `git log` instead of one per commit (a long range spent most of its time starting git). Git
    ends %B at a NUL byte, so NULs only separate the fields; no signature check output, which log.showSignature would
    mix into the messages."""
    commits = head if base in EMPTY_TREE.values() else base + ".." + head
    parts = git("log", "-z", "--no-show-signature", "--format=%H%x00%B", commits).split(b"\0")
    if len(parts) % 2 != 1 or parts[-1] or not all(GIT_OID.fullmatch(c) for c in parts[0:-1:2]):
        raise ValueError("unexpected git log output")
    return [(parts[i].decode(), parts[i + 1].decode("utf-8", "replace")) for i in range(0, len(parts) - 1, 2)]


def commit_range(spec):
    """<base>..<head>: the fork point of the two (what a branch adds on top of base), and head. Two ends that share no
    history (an orphan branch, a base left from a rewritten history) give the empty tree: all of head is scanned."""
    base, sep, head = spec.partition("..")
    if not sep or not base or not head or head.startswith("."):
        sys.exit("privacy_check: --range wants <base>..<head>")
    try:
        head = git("rev-parse", "--verify", head + "^{commit}").decode().strip()
        base = git("rev-parse", "--verify", base + "^{commit}").decode().strip()
    except subprocess.CalledProcessError:
        sys.exit("privacy_check: --range %s does not name two commits; scan did not complete" % spec)
    fork = subprocess.run(["git", "-C", ROOT, "merge-base", base, head], capture_output=True)
    if fork.returncode == 1 and not fork.stdout:  # no common ancestor
        return EMPTY_TREE[len(head)], head
    if fork.returncode:
        sys.exit("privacy_check: git merge-base failed; scan did not complete")
    return fork.stdout.decode().strip(), head


def merge_parents():
    """The parents of the merge commit being staged (HEAD, then every MERGE_HEAD line: more than one for an octopus
    merge), or None when no merge is in progress. A MERGE_HEAD that cannot be read ends the scan (fail closed)."""
    try:
        where = subprocess.run(["git", "-C", ROOT, "rev-parse", "--git-path", "MERGE_HEAD"], capture_output=True,
                               check=True).stdout.decode().rstrip("\n")
        path = os.path.join(ROOT, where)
        if not os.path.lexists(path):
            return None
        with open(path, "rb") as source:
            heads = source.read().decode().split()
        if not heads or not all(GIT_OID.fullmatch(h.encode()) for h in heads):
            raise ValueError("invalid MERGE_HEAD")
        return [git("rev-parse", "--verify", "-q", name + "^{commit}").decode().strip() for name in ["HEAD"] + heads]
    except (OSError, UnicodeDecodeError, ValueError, subprocess.CalledProcessError):
        sys.exit("privacy_check: cannot read the merge in progress; scan did not complete")


HUNK = re.compile(rb"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@", re.M)
BINARY_DIFF = re.compile(rb"^Binary files ", re.M)
GITLINK = b"160000"


def parse_changes(fields):
    """The raw diff records as {path: (status, old mode, new mode, old blob, new blob)}."""
    changes, i = {}, 0
    while i < len(fields) - 1:
        header = fields[i].split(b" ")
        if len(header) != 5 or not header[0].startswith(b":"):
            raise ValueError("invalid git diff output")
        status = header[4][:1].decode()
        names = 2 if status in "RC" else 1
        path = fields[i + names].decode()
        if status in "ACMRT":
            changes[path] = (status, header[0][1:], header[1], header[2], header[3])
        i += names + 1
    return changes


def changes_from(parent, target=None):
    """{path: (status, old mode, new mode, old blob, new blob)} of every path changed from parent to the index
    (target None) or to commit target, as added, modified, renamed (git's default similarity) or type-changed: a
    renamed path keeps its old blob, so only what changed in it counts. Deleted and unmerged paths have nothing to
    scan."""
    if target is None:
        command = ["diff-index", "--cached", "-z", "-M", "--no-abbrev", parent]
    else:
        command = ["diff", "--raw", "-z", "-M", "--no-abbrev", parent, target]
    return parse_changes(git(*command).split(b"\0"))


def unstaged_changes():
    """The index-to-worktree raw diff. Its new blob is the all-zero id because Git has not written the worktree file."""
    return parse_changes(git("diff", "--raw", "-z", "-M", "--no-abbrev").split(b"\0"))


def hunk_added_lines(patch):
    """The new-side line numbers named by a -U0 patch's hunk headers."""
    return {n for start, count in HUNK.findall(patch)
            for n in range(int(start), int(start) + (1 if count == b"" else int(count)))}


def added_lines(old, new, *, whole_if_binary=False):
    """The 1-based line numbers of blob new that are not in blob old (git diff -U0, every file taken as text).
    whole_if_binary returns None when Git sees a binary side, so the caller scans the whole new content instead of
    trusting a text hunk for bytes that have no line structure."""
    force_text = [] if whole_if_binary else ["--text"]
    patch = git("diff", "-U0", *force_text, "--no-color", "--no-ext-diff", "--no-textconv", old.decode(), new.decode())
    if whole_if_binary and BINARY_DIFF.search(patch):
        return None
    return hunk_added_lines(patch)


def staged_head():
    """The HEAD commit of an ordinary staged commit, or an empty tree before the first commit: relative to that tree
    every staged path is an addition and must be scanned whole."""
    try:
        return git("rev-parse", "--verify", "HEAD^{commit}").decode().strip()
    except subprocess.CalledProcessError:
        empty = subprocess.run(["git", "-C", ROOT, "mktree"], input=b"", capture_output=True, check=True)
        return empty.stdout.decode().strip()


MAIN_REFS = ("refs/heads/main", "refs/heads/master", "refs/remotes/origin/HEAD",
             "refs/remotes/origin/main", "refs/remotes/origin/master")


def is_ancestor(ancestor, descendant):
    result = subprocess.run(["git", "-C", ROOT, "merge-base", "--is-ancestor", ancestor, descendant],
                            capture_output=True)
    if result.returncode == 0:
        return True
    if result.returncode == 1:
        return False
    raise subprocess.CalledProcessError(result.returncode, result.args)


def main_ref_tips(head):
    """Local/default-branch tips that do not already contain head. A tip containing head includes this very range,
    so ancestry through it cannot show which merge parent was the public main side (a direct topic-to-main merge
    would otherwise certify the newly merged topic)."""
    tips = set()
    for ref in MAIN_REFS:
        result = subprocess.run(["git", "-C", ROOT, "rev-parse", "--verify", "-q", ref + "^{commit}"],
                                capture_output=True)
        if result.returncode == 1:
            continue
        if result.returncode:
            raise subprocess.CalledProcessError(result.returncode, result.args)
        tip = result.stdout.decode("ascii").strip()
        if tip != head and not is_ancestor(head, tip):
            tips.add(tip)
    return tips


def public_main_parents(base, head):
    """Merge-commit parents in base..head that are already on a known public mainline. Comparing the range with
    them as additional references keeps lines that main recorded out of the branch's own additions, even when the
    supplied base ref is older than the merged main tip. Parent order is irrelevant: only ancestry on an independent
    main ref certifies a side, so a direct topic-to-main merge does not exclude the topic changes being pushed. The
    empty tree of unrelated histories is not a commit and has no merge history to read."""
    if base in EMPTY_TREE.values():
        return []
    output = git("rev-list", "--merges", "--parents", base + ".." + head)
    parents = set()
    for line in output.decode("ascii").splitlines():
        fields = line.split()
        if len(fields) < 3 or not all(GIT_OID.fullmatch(field.encode()) for field in fields):
            raise ValueError("unexpected git rev-list output")
        parents.update(fields[1:])
    if not parents:
        return []
    tips = main_ref_tips(head)
    return sorted(parent for parent in parents
                  if any(is_ancestor(parent, tip) for tip in tips))


def merge_new_lines(parents, target=None, *, whole_mode_changes=False, whole_binary=False):
    """{path: (lines, new path)} of what a commit adds: the files that differ from every parent in the index (target
    None) or at commit target, each with the line numbers that are new relative to every parent (the `++` lines of a
    combined diff; None: every line) and whether no parent has the path. A file staged as one parent recorded it is
    no change of this commit and absent, so a merge does not answer for what the merged branches already recorded
    (#27805). whole_mode_changes and whole_binary are the ordinary-commit and range fail-closed fallback for modes
    and binary sides; merge commits keep their original behavior."""
    changes = [changes_from(parent, target) for parent in parents]
    found = {}
    for path in changes[0]:
        if not all(path in change for change in changes[1:]):
            continue  # one parent's version, staged as it was
        lines = None
        for change in changes:
            status, old_mode, new_mode, old, new = change[path]
            if (status == "A" or GITLINK in (old_mode, new_mode) or not old.strip(b"0") or not new.strip(b"0") or
                    (whole_mode_changes and old_mode != new_mode)):
                continue  # no text to compare with in this parent: every line is new to it
            new_here = added_lines(old, new, whole_if_binary=whole_binary)
            if new_here is None:
                lines = None
                break  # one parent's binary side makes every line new; no intersection can narrow that
            lines = new_here if lines is None else lines & new_here
        new_path = all(change[path][0] in "ACR" for change in changes)
        if lines is None or lines or new_path:
            found[path] = (lines, new_path)
    return found


def unstaged_new_lines():
    """{path: (lines, new path)} of tracked worktree edits relative to the index. Staged content is a separate scan:
    later unstaged edits can restore the worktree while the private line is still recorded in the index."""
    found = {}
    for path, (status, old_mode, new_mode, old, _new) in unstaged_changes().items():
        if status not in "ACMRT":
            continue
        if (status == "A" or GITLINK in (old_mode, new_mode) or not old.strip(b"0") or
                old_mode != new_mode):
            lines = None
        else:
            patch = git("diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--",
                        ":(literal)" + path)
            lines = None if BINARY_DIFF.search(patch) else hunk_added_lines(patch)
        new_path = status in "ACR"
        if lines is None or lines or new_path:
            found[path] = (lines, new_path)
    return found


def git_config(key):
    """The value Git uses for key ("" when unset)."""
    result = subprocess.run(["git", "-C", ROOT, "config", "--get", key], capture_output=True, encoding="utf-8")
    if result.returncode == 1:
        return ""
    result.check_returncode()
    return result.stdout.strip()


def comment_string():
    """The string git starts comment lines with, read from its config by git itself (core.commentChar or
    core.commentString, the one set last; `auto` gives `#`)."""
    commented = subprocess.run(["git", "-C", ROOT, "stripspace", "--comment-lines"], input="x\n", capture_output=True,
                               encoding="utf-8", check=True).stdout
    comment = commented.rpartition(" x\n")[0]
    if not comment:  # an empty prefix would skip every line
        sys.exit("privacy_check: cannot tell git's comment string")
    return comment


CUT_LINE = " ------------------------ >8 ------------------------"


def commit_msg_lines(path):
    """(line number, line) of the file `git commit` hands its commit-msg hook, for the lines the commit records.

    Git cleans the file up after the hook. When it opened an editor (otherwise it sets GIT_EDITOR=: for the hook), the
    default cleanup drops the comment lines (hints, branch, local paths) and everything from the scissors line down
    (the `commit -v` diff); a message from -m or -F keeps its lines that start with the comment string (Markdown
    headings) unless commit.cleanup is strip. Lines end at \n only, as in git. Not visible here: --cleanup and -v given
    to `git commit` (git ends a message at the scissors line only with -v, commit.verbose or cleanup scissors) and the
    character `auto` picks; pre-push's --range scan reads every line of what was recorded.
    """
    edited = os.environ.get("GIT_EDITOR") != ":"
    cleanup = git_config("commit.cleanup") or "default"
    strip = cleanup == "strip" or (cleanup == "default" and edited)
    comment = comment_string()
    text = open(path, encoding="utf-8", errors="replace", newline="").read()  # as --range decodes recorded messages
    for n, line in enumerate(text.split("\n"), 1):
        if edited and line == comment + CUT_LINE:
            break
        if not (strip and line.startswith(comment)):
            yield n, line


def option(name):
    """The argument after name on the command line (None without name); name as the last argument is an error."""
    if name not in sys.argv:
        return None
    if sys.argv.index(name) + 1 == len(sys.argv):
        sys.exit("privacy_check: %s wants a value" % name)
    return sys.argv[sys.argv.index(name) + 1]


def main():
    staged = "--staged" in sys.argv
    unstaged = "--unstaged" in sys.argv
    message = option("--message")
    commit_msg = option("--commit-msg")
    span = commit_range(option("--range")) if "--range" in sys.argv else None
    if unstaged and (staged or span):
        sys.exit("privacy_check: --unstaged cannot be combined with --staged or --range")
    sources, public_words, waivable = term_sources()
    words = list(sources)
    governance = public_admin_lines() if any(set(where) <= PUBLIC_ADMIN_SOURCES for where in sources.values()) else {}
    if governance:
        try:
            regular = regular_governance_files(span[1] if span and not staged else None)
            governance = {path: lines for path, lines in governance.items() if path in regular}
        except (OSError, ValueError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
            governance = {}
    modules = module_paths()
    merge = merge_parents() if staged else None
    changed = None
    if merge:
        try:
            changed = merge_new_lines(merge)
        except (UnicodeDecodeError, ValueError, subprocess.CalledProcessError):
            sys.exit("privacy_check: cannot read the merge in progress; scan did not complete")
        files = list(changed)
    elif staged:
        try:
            # One parent, so only the lines this commit adds to HEAD. Modes and binary sides fall back to the whole
            # file because a text hunk cannot prove what was already there.
            changed = merge_new_lines([staged_head()], whole_mode_changes=True, whole_binary=True)
        except (UnicodeDecodeError, ValueError, subprocess.CalledProcessError):
            sys.exit("privacy_check: cannot read the staged changes; scan did not complete")
        files = list(changed)
    elif span:
        try:
            # The merge base is the range parent. A parent known to be on an independent public main ref is an extra
            # reference, so content that entered through a main merge is not re-attributed to the branch when the
            # supplied base ref is older than the merged main tip.
            parents = list(dict.fromkeys([span[0], *public_main_parents(span[0], span[1])]))
            changed = merge_new_lines(parents, span[1], whole_mode_changes=True, whole_binary=True)
        except (UnicodeDecodeError, ValueError, subprocess.CalledProcessError):
            sys.exit("privacy_check: cannot read the range changes; scan did not complete")
        files = list(changed)
    elif unstaged:
        try:
            changed = unstaged_new_lines()
        except (UnicodeDecodeError, ValueError, subprocess.CalledProcessError):
            sys.exit("privacy_check: cannot read the unstaged changes; scan did not complete")
        files = list(changed)
    else:
        files = git("ls-files", "-z").decode().split("\0")
    files = list(filter(None, files))
    if staged or span:
        from_git = [name for name in files if name not in SKIP_FILES]
    else:
        # Tracked files the worktree lacks (sparse checkout, skip-worktree, deleted but not staged): the index's copy.
        from_git = [name for name in files if name not in SKIP_FILES and not os.path.lexists(os.path.join(ROOT, name))]
    snapshots = {}
    if from_git:
        try:
            snapshot_prefix = span[1] + ":" if span and not staged else ":"
            snapshots = git_file_data(list(dict.fromkeys(from_git + list(PUBLIC_ATTRIBUTION_SUPPORT))), snapshot_prefix)
        except (OSError, ValueError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
            sys.exit("privacy_check: cannot read Git objects; scan did not complete")
    from_git = set(from_git)

    snapshot_prefix = span[1] + ":" if span and not staged else ":"
    if staged or span:
        attribution_support = {path: snapshots.get(path) for path in PUBLIC_ATTRIBUTION_INVENTORIES +
                              (PUBLIC_ATTRIBUTION_HTML,)}
        attribution_manifest = snapshots.get(PUBLIC_ATTRIBUTION_MANIFEST)
    else:
        attribution_support = {}
        for path in PUBLIC_ATTRIBUTION_INVENTORIES + (PUBLIC_ATTRIBUTION_HTML,):
            if repo_regular_file(path):
                try:
                    with open(os.path.join(ROOT, path), "rb") as source:
                        attribution_support[path] = source.read()
                except OSError:
                    pass
        attribution_manifest = None
        if repo_regular_file(PUBLIC_ATTRIBUTION_MANIFEST):
            try:
                with open(os.path.join(ROOT, PUBLIC_ATTRIBUTION_MANIFEST), "rb") as source:
                    attribution_manifest = source.read()
            except OSError:
                pass
    attribution = public_attribution_records(attribution_manifest, attribution_support)
    if attribution:
        try:
            regular_paths = git_regular_files(list(attribution) + [PUBLIC_ATTRIBUTION_MANIFEST], snapshot_prefix) \
                if staged or span else {
                    path for path in list(attribution) + [PUBLIC_ATTRIBUTION_MANIFEST] if repo_regular_file(path)
                }
        except (OSError, UnicodeDecodeError, ValueError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
            regular_paths = set()
        if regular_paths != (set(attribution) | {PUBLIC_ATTRIBUTION_MANIFEST}):
            attribution = {}
    bad, hit = [], set()

    def report(f, where, w):
        hit.add(w)
        bad.append((f, where, private_kind(w, sources)))

    for f in files:
        public = f.startswith(PUBLIC_DIRS)
        ext_file = f.startswith(EXTENSION_DIRS)
        allowed = ([w for w in words if w not in public_words]
                   if public or f in PUBLIC_SITE_DOCS else words)
        lines, new_path = changed[f] if changed is not None else (None, True)
        for w in (problems(f, words, emails=not ext_file, allow_metadata=True,
                           banned_names=not ext_file, private_ips=not ext_file) if new_path else ()):
            report(f, "path", w)
        if f in SKIP_FILES:
            continue
        path = os.path.join(ROOT, f)
        try:
            if f in from_git:
                data = snapshots.get(f)
                if data is None:
                    continue
            elif os.path.islink(path):
                data = os.fsencode(os.readlink(path))  # the link text git records, never the file it points to
            else:
                data = open(path, "rb").read()
        except (OSError, subprocess.CalledProcessError):
            continue
        npm_lock = os.path.basename(f) in NPM_LOCK_FILES
        if b"\0" in data[:4096] and not npm_lock:
            continue  # binary
        text = data.decode("utf-8", "replace")
        if npm_lock:
            try:
                lock_text = data.decode("utf-8")
            except UnicodeDecodeError:
                bad.append((f, 1, "invalid npm lockfile"))
            else:
                # Malformed JSON is structural and stays fail-closed. Ordinary staged and range source findings
                # belong to their recorded line and count only when that line was added or changed; merge commits
                # keep their existing whole-lockfile validation.
                bad.extend((f, n, kind) for n, kind in npm_lock_problems(lock_text)
                           if kind == "invalid npm lockfile" or lines is None or merge is not None or n in lines)
        if modules:
            text = modules.sub("", text)
        published_lines = governance if f in from_git or not os.path.islink(path) else {}
        public_attribution = (f in attribution and hashlib.sha256(data).hexdigest() == attribution[f])
        numbered = enumerate(text.splitlines(), 1) if lines is None else (
            (n, part) for n, line in enumerate(text.split("\n"), 1) if n in lines for part in line.splitlines())
        for n, line in numbered:
            line_words = governance_words(f, line, allowed, sources, published_lines)
            for w in problems_for_path(f, line, line_words,
                                       emails=not public and not public_attribution and not ext_file,
                                       allow_metadata=True,
                                       banned_names=not ext_file,
                                       private_ips=not ext_file):
                report(f, n, w)
    if span:
        try:
            messages = commit_messages(*span)
            ext_commits = extension_only_commits(*span)
        except (ValueError, subprocess.CalledProcessError):
            sys.exit("privacy_check: cannot read commit messages; scan did not complete")
        for c, body in messages:
            ext_only = c in ext_commits
            for n, line in enumerate(body.splitlines(), 1):
                for w in problems(line, words, emails=not ext_only, allow_metadata=True,
                                  banned_names=not ext_only, private_ips=not ext_only):
                    report("commit " + c[:9] + " message", n, w)
    lines = []
    for name, path in (("--message", message), ("--commit-msg", commit_msg)):
        if path is not None and not os.path.isfile(path):
            sys.exit("privacy_check: %s %s is not a file; scan did not complete" % (name, path))
    if message is not None:
        lines.extend(enumerate(open(message, encoding="utf-8").read().splitlines(), 1))
    if commit_msg is not None:
        lines.extend(commit_msg_lines(commit_msg))
    for n, line in lines:
        for w in problems(line, words, allow_metadata=True):
            report("commit message", n, w)
    for f, where, kind in bad:
        print("%s:%s: %s" % (f, where, kind))
    if bad:
        print("privacy_check: %d hit(s). Use placeholders (<hub address>, me@example.com); see CLAUDE.md." % len(bad), file=sys.stderr)
        if hit & waivable:
            print("privacy_check: a config value that is an ordinary word and names nobody (a machine id like a room's "
                  "name) can be marked not private with a !<word> line in private-words.txt "
                  "(docs/operations/testing.md, \"Privacy scan\").", file=sys.stderr)
        sys.exit(1)
    print("privacy_check: clean (%d values checked)" % len(words))


if __name__ == "__main__":
    main()
