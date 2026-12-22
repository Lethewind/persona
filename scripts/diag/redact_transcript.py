#!/usr/bin/env python3
"""Turn real Claude Code transcripts / Codex rollouts into test fixtures with nothing personal left in them.

    scripts/diag/redact_transcript.py -o out.jsonl SRC.jsonl:1-60,155-175 [SRC2.jsonl:3895-3915 ...]

Whitelist, not blacklist: the JSON structure, keys that look like identifiers, enum-like values of known keys and a
small vocabulary of shell / Claude Code words stay; every other word becomes a random pseudo-word of the same length
and script (consistent within one run, so ids that appear in several places still match). UUIDs and message / tool ids
are remapped, timestamps shifted to 2026-01-01, paths moved under /work/project, base64 images replaced by a 1x1 PNG.
An enum-like value that names a host or URL (git.example.invalid:team/repo, https://...) is redacted like text.

After running it, review the output by hand before committing: no internal domains / IPs, host names, people, emails,
repository names or tokens. `--words` lists every string kept as is: vocabulary words on the first line, then one line
each for object keys, enum values, versions, model names, the mcp__ prefix, tag and attribute names, file extensions.
The output file is replaced only when the conversion finishes successfully. An explicit line selection must include
an existing physical line. A range that starts inside the file may extend past its end.
"""
from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import random
import re
import secrets
import stat
import sys
import tempfile

PNG_1x1 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
MAX_STR = 6000  # longer strings are cut (the parser's own clipping has unit tests)

ENUM_KEYS = {
    "type", "subtype", "role", "kind", "phase", "status", "level", "commandMode", "operation", "userType", "entrypoint",
    "permissionMode", "stop_reason", "stop_sequence", "media_type", "effort", "mode", "source", "hookEvent", "approval_policy",
    "change", "channel", "cronKind", "taskKind", "stop_type", "service_tier", "action", "reasoning_effort",
}
VERSION_KEYS = {"version", "cli_version"}
MODEL_RE = re.compile(r"(claude|gpt|o\d|codex)[A-Za-z0-9._\[\]-]*")
ENUM_RE = re.compile(r"[A-Za-z0-9_.:/-]{1,48}")
DOTTED_RE = re.compile(r"[A-Za-z0-9-]+\.[A-Za-z0-9-]")
PATH_KEYS = {"cwd", "filePath", "file_path", "path", "filename", "notebook_path", "outputFile", "output_file"}
DROP_KEYS = {"signature", "encrypted_content"}  # opaque blobs
# Words that carry structure the parser or the apps look at, and are not anyone's data.
VOCAB = set("""
bin usr env zsh bash sh lc c ls cat cd git go rg sed grep echo true false null none ok
Request interrupted by user for tool use Async agent launched successfully agentId running in background with ID
Command Output is being written to Next wakeup scheduled moved the disable recaps config Image
model clear compact loop help resume rename init cost status
Bash Read Write Edit MultiEdit Glob Grep Agent Task TaskStop KillShell ScheduleWakeup CronCreate CronDelete TodoWrite
WebFetch WebSearch AskUserQuestion ExitPlanMode NotebookEdit ToolSearch Skill Monitor SendMessage
task id tool use status completed failed killed summary result output file notification
Background command event stream ended stopped was exit code finished started timeout with EOF gt lt amp quot
""".split())
UUID_RE = re.compile(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}")
PREFIXED_ID_RE = re.compile(r"\b((?:msg|toolu|srvtoolu|call|req|fc|rs|exec|ws)_?-?)[A-Za-z0-9]{8,}\b")
IPV4_RE = re.compile(r"\b\d{1,3}(?:\.\d{1,3}){3}\b")
TS_RE = re.compile(r"\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})")
TOKEN_RE = re.compile(
    f"(?P<ts>{TS_RE.pattern})|(?P<uuid>{UUID_RE.pattern})|(?P<ip>{IPV4_RE.pattern})|(?P<pid>{PREFIXED_ID_RE.pattern})"
)
TAG_RE = re.compile(r"</?([A-Za-z][A-Za-z0-9_-]*)((?:\s+[A-Za-z_-]+=\"[^\"]*\")*)\s*/?>")
WORD_RE = re.compile(r"[A-Za-z0-9_]+|[^\x00-\x7f\s\W]+", re.UNICODE)


def names_a_host(v: str) -> bool:
    """A dotted name together with ':' or '/' (git.example.invalid:team/repo), or a URL scheme, is data, not an enum."""
    return "://" in v or (DOTTED_RE.search(v) is not None and (":" in v or "/" in v))


class Redactor:
    def __init__(self):
        self.salt = secrets.token_hex(8)
        self.words: dict[str, str] = {}
        self.ids: dict[str, str] = {}
        self.ip_count = 0
        self.paths: dict[str, str] = {}
        self.kept: dict[str, set[str]] = {}  # why (word, key, enum, ...) -> strings kept as is, for --words
        self.shift: dt.timedelta | None = None
        self.rng = random.Random(self.salt)

    # -- leaves --------------------------------------------------------------------------------------------------
    def keep(self, s: str, why: str) -> str:
        """Return s unchanged and list it under why for --words, the review step before committing."""
        self.kept.setdefault(why, set()).add(s)
        return s

    def kept_report(self) -> str:
        lines = ["kept as is: " + " ".join(sorted(self.kept.get("word", ())))]  # the vocabulary line, as before
        lines += [f"kept as is ({why}): " + " ".join(sorted(ws))
                  for why, ws in sorted(self.kept.items()) if why != "word"]
        return "\n".join(lines)

    def pseudo(self, w: str) -> str:
        if w in VOCAB or (w.isdigit() and len(w) == 1):
            return self.keep(w, "word")
        if w not in self.words:
            if w.isascii():
                alpha = "abcdefghijklmnopqrstuvwxyz"
                out = "".join(
                    self.rng.choice("0123456789") if ch.isdigit()
                    else (self.rng.choice(alpha).upper() if ch.isupper() else self.rng.choice(alpha)) if ch.isalpha()
                    else ch
                    for ch in w
                )
            else:
                out = "".join(self.rng.choice("甲乙丙丁戊己庚辛壬癸") if not ch.isascii() else ch for ch in w)
            self.words[w] = out
        return self.words[w]

    def new_id(self, old: str) -> str:
        if old not in self.ids:
            if UUID_RE.fullmatch(old):
                h = "".join(self.rng.choice("0123456789abcdef") for _ in range(32))
                self.ids[old] = f"{h[:8]}-{h[8:12]}-{h[12:16]}-{h[16:20]}-{h[20:]}"
            else:
                m = PREFIXED_ID_RE.match(old)  # only the known prefix: a greedy [a-z]+ kept "requirements" whole
                prefix = m.group(1) if m else ""
                body = "".join(self.rng.choice("ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz0123456789")
                               for _ in range(len(old) - len(prefix)))
                self.ids[old] = prefix + body
        return self.ids[old]

    def path(self, p: str) -> str:
        if p not in self.paths:
            ext = re.search(r"\.[A-Za-z0-9]{1,6}$", p)
            self.paths[p] = f"/work/project/f{len(self.paths) + 1}{self.keep(ext.group(0), 'ext') if ext else ''}"
        return self.paths[p]

    def ip(self, addr: str) -> str:
        if addr not in self.ids:
            self.ip_count += 1
            self.ids[addr] = f"192.0.2.{self.ip_count}"
        return self.ids[addr]

    def ts(self, s: str) -> str:
        # Go writes 0–9 fraction digits; fromisoformat takes only 3 or 6 before Python 3.11.
        s = re.sub(r"^(\d{4}-\d{2}-\d{2})[Tt]", r"\1T", s)
        s = re.sub(r"\.(\d+)", lambda m: "." + m.group(1)[:6].ljust(6, "0"), s)
        if s[-1] in ("Z", "z"):
            s = s[:-1] + "+00:00"
        t = dt.datetime.fromisoformat(s).astimezone(dt.timezone.utc)
        if self.shift is None:
            self.shift = dt.datetime(2026, 1, 1, tzinfo=dt.timezone.utc) - t.replace(microsecond=0)
        return (t + self.shift).isoformat(timespec="milliseconds").replace("+00:00", "Z")

    def text(self, s: str) -> str:
        if len(s) > MAX_STR:
            s = s[:MAX_STR]
        # Mappings span the session, but only replacements in this field need protection from word redaction.
        protected = set()

        def protect(value):
            protected.add(value)
            return value

        def replace_token(match):
            kind = match.lastgroup
            token = match.group(0)
            if kind == "ts":
                try:
                    return protect(self.ts(token))
                except (ValueError, OverflowError):
                    return token
            if kind == "ip":
                return protect(self.ip(token))
            return protect(self.new_id(token))

        # Replace timestamps, UUIDs, IPv4 addresses, and prefixed IDs in one pass so a remapped
        # value (for example a UUID ending in fc...) is never re-matched by a later pattern.
        s = TOKEN_RE.sub(replace_token, s)
        # Match longer replacements first when one address or ID is a prefix of another.
        pattern = "|".join(re.escape(v) for v in sorted(protected, key=len, reverse=True))
        kept = re.compile(f"({pattern})") if pattern else None

        def words_in(fragment):
            # The capturing group leaves protected values in the odd slots.
            parts = kept.split(fragment) if kept else [fragment]
            for i in range(0, len(parts), 2):
                parts[i] = WORD_RE.sub(lambda w: self.pseudo(w.group(0)), parts[i])
            return "".join(parts)

        out, pos = [], 0
        for m in TAG_RE.finditer(s):  # tag and attribute names stay (their attribute values do not)
            out.append(words_in(s[pos:m.start()]))
            tag = m.group(0)
            self.keep(m.group(1), "tag")
            if m.group(2):
                tag = re.sub(r'([A-Za-z_-]+)="([^"]*)"',
                             lambda a: self.keep(a.group(1), "tag") + '="' + words_in(a.group(2)) + '"', tag)
            out.append(tag)
            pos = m.end()
        out.append(words_in(s[pos:]))
        return "".join(out)

    # -- tree ----------------------------------------------------------------------------------------------------
    def value(self, key: str, v, parent: dict | None = None):
        if isinstance(v, dict):
            return self.obj(v)
        if isinstance(v, list):
            return [self.value(key, x) for x in v]
        if not isinstance(v, str):
            return v
        if key in DROP_KEYS:
            return ""
        mime = (parent.get("mime") or parent.get("mimeType") or parent.get("media_type")) if parent is not None else None
        if key == "data" and parent is not None and (
            parent.get("type") in ("base64", "image")
            or (isinstance(mime, str) and mime.startswith("image/"))
        ):
            return PNG_1x1
        if v.startswith("data:image/"):
            return "data:image/png;base64," + PNG_1x1
        if key in ("timestamp", "created_at", "updated_at") and TS_RE.fullmatch(v):
            try:
                return self.ts(v)
            except (ValueError, OverflowError):
                pass
        if UUID_RE.fullmatch(v) or PREFIXED_ID_RE.fullmatch(v):
            return self.new_id(v)
        if key in ENUM_KEYS and ENUM_RE.fullmatch(v) and not names_a_host(v):
            return self.keep(v, "enum")
        if key in VERSION_KEYS and re.fullmatch(r"[0-9][0-9a-z.+-]{0,30}", v):
            return self.keep(v, "version")
        if key == "model" and MODEL_RE.fullmatch(v):  # other names than claude may be internal code names
            return self.keep(v, "model") if v.startswith("claude") else "gpt-5-codex"
        if key in PATH_KEYS and v.startswith(("/", "~", "file://")):
            return self.path(v)
        if key == "gitBranch":
            return "main"
        if key in ("name", "tool_name") and (v in VOCAB or re.fullmatch(r"mcp__[A-Za-z0-9_-]+", v)):
            if v.startswith("mcp__"):
                head, *rest = v.split("__")
                return "__".join([self.keep(head, "tool")] + [self.pseudo(p) for p in rest])
            return self.keep(v, "word")
        if key == "arguments" and v[:1] in "{[":  # Codex: tool arguments as a JSON string
            try:
                return json.dumps(self.value(key, json.loads(v)), ensure_ascii=False)
            except ValueError:
                pass
        return self.text(v)

    def obj(self, o: dict) -> dict:
        out = {}
        for k, v in o.items():
            if UUID_RE.fullmatch(k) or PREFIXED_ID_RE.fullmatch(k):
                out[self.new_id(k)] = self.value(k, v, o)
                continue
            if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,40}", k):
                nk = self.keep(k, "key")
            else:
                nk = self.path(k) if k.startswith("/") else self.text(k)
            out[nk] = self.value(k, v, o)
        return out


def parse_spec(spec: str):
    path, _, ranges = spec.rpartition(":")
    if not path or not re.fullmatch(r"[0-9,\-]+", ranges):
        return spec, None
    want = []
    for selection in ranges.split(","):
        match = re.fullmatch(r"([0-9]+)(?:-([0-9]+))?", selection)
        if not match:
            raise ValueError("expected comma-separated line numbers or START-END ranges")
        start, end = int(match[1]), int(match[2] or match[1])
        if not 1 <= start <= end:
            raise ValueError("line numbers must be positive and each range must be in ascending order")
        want.append(range(start, end + 1))
    want.sort(key=lambda interval: interval.start)
    return path, want


def redact_sources(sources, out, redactor, skip_types):
    count = 0
    for path, want in sources:
        ranges = iter(want or ())
        active = next(ranges, None)
        i = 0
        with open(path, encoding="utf-8-sig", errors="replace") as f:
            for i, line in enumerate(f, 1):
                if want is not None:
                    while active is not None and i >= active.stop:
                        active = next(ranges, None)
                    if active is None:
                        break
                    if i < active.start:
                        continue
                try:
                    entry = json.loads(line)
                except ValueError:
                    continue
                if not isinstance(entry, dict) or entry.get("type") in skip_types:
                    continue
                out.write(json.dumps(redactor.obj(entry), ensure_ascii=False, separators=(",", ":")) + "\n")
                count += 1
        if want and i < want[0].start:
            raise ValueError(f"selection starts at line {want[0].start}, but {path!r} has {i} physical lines")
    return count


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("-o", "--out", required=True)
    ap.add_argument("--words", action="store_true", help="print the words kept as is, for review")
    ap.add_argument("--skip-type", action="append", default=["api-request", "api-request-blob", "api-request-shape"],
                    help="drop lines of this type (default: the big api-request blobs)")
    ap.add_argument("src", nargs="+", help="file.jsonl[:ranges] (comma-separated 1-based lines or ascending START-END ranges)")
    args = ap.parse_args()
    try:
        sources = [parse_spec(spec) for spec in args.src]
    except ValueError as error:
        ap.error(f"invalid line selection: {error}")
    output = os.path.realpath(args.out)
    r = Redactor()
    try:
        mode = None
        if os.path.exists(output):
            mode = os.stat(output).st_mode
            if not stat.S_ISREG(mode):
                ap.error("output must be a regular file")
            if any(os.path.samefile(output, path) for path, _ in sources):
                ap.error("output must not refer to an input transcript")
        with tempfile.TemporaryDirectory(prefix=".redact-", dir=os.path.dirname(output)) as directory:
            pending = os.path.join(directory, "output.jsonl")
            with open(pending, "w", encoding="utf-8") as out:
                n = redact_sources(sources, out, r, args.skip_type)
            if mode is not None:
                os.chmod(pending, stat.S_IMODE(mode))
            os.replace(pending, output)
    except (OSError, ValueError) as error:
        ap.error(f"cannot redact transcript: {error}")
    print(f"wrote {n} lines to {args.out}", file=sys.stderr)
    if args.words:
        print(r.kept_report(), file=sys.stderr)


if __name__ == "__main__":
    main()
