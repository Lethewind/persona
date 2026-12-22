"""Credential redaction for untrusted troubleshooting records."""

import json
import re

RULES_VERSION = "rsi-redact/v2"
MASK = "[REDACTED]"
SECRET = r"(?:[a-z0-9_-]*[-_])?(?:token|secret|password|passwd|pwd|credential|api[-_]?key|access[-_]?key|private[-_]?key)"
KEY = re.compile(SECRET + r"|authorization|proxy[-_]authorization|(?:set[-_]?)?cookie|encrypted_content", re.I)
CONTROL = re.compile(r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f\u200b-\u200f\u202a-\u202e\u2060-\u206f\ufeff]")
PATTERNS = tuple(re.compile(pattern, re.I) for pattern in (
    r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)",
    r"""\b(?:proxy-)?(?:authorization|(?:set-)?cookie)["']?\s*[:=][^\r\n]+""",
    r"\bbearer\s+[^\s,;\"']+",
    r"\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+",
    r"\b(?:gh[pousr]_|github_pat_|xox[baprs]-|sk-|sk_live_|glpat-|AKIA|ASIA)[a-z0-9_-]{6,}",
    r"(?<=://)[^\s/@:]+:[^\s/@]+(?=@)",
))
ASSIGNMENT = re.compile(
    r"""(?<![\w-])(?P<label>""" + SECRET + r"""["']?[ \t]*[:=][ \t]*)"""
    r"""(?P<value>\[REDACTED\]|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&"'<>}\]]+)""",
    re.I,
)


def clean_text(text):
    text = CONTROL.sub("", text)
    for pattern in PATTERNS:
        text = pattern.sub(MASK, text)
    return ASSIGNMENT.sub(lambda match: match["label"] + MASK, text)


def scrub(value):
    if isinstance(value, dict):
        return {clean_text(key): scrub(item) for key, item in value.items()
                if not KEY.fullmatch(CONTROL.sub("", key))}
    if isinstance(value, list):
        return [scrub(item) for item in value]
    if isinstance(value, str):
        if value.lstrip().startswith(("{", "[")):
            try:
                structured = json.loads(value)
            except ValueError:
                pass
            else:
                if isinstance(structured, (dict, list)):
                    return json.dumps(scrub(structured), ensure_ascii=True, allow_nan=False)
        return clean_text(value)
    return value


def verify(value):
    if isinstance(value, dict):
        return all(not KEY.fullmatch(key) and verify(key) and verify(item) for key, item in value.items())
    if isinstance(value, list):
        return all(verify(item) for item in value)
    if isinstance(value, str):
        return clean_text(value) == value
    return True


def run_canary_self_test():
    canaries = (
        "api_key = synthetic-secret",
        "Authorization: Bearer synthetic-secret",
        "postgres://demo:synthetic-secret@example.com",
        "-----BEGIN PRIVATE KEY-----\nsynthetic-secret\n-----END PRIVATE KEY-----",
        "pass\u200bword: synthetic-secret",
        '{"token":"synthetic-secret","valid":true}',
    )
    return all("synthetic-secret" not in scrub(value) and verify(scrub(value)) for value in canaries)
