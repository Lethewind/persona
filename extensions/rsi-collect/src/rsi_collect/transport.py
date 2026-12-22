"""Publish complete sanitized bundle directories."""

import json
from pathlib import Path
import os
import shlex
import shutil
import string
import subprocess
import tempfile


class Directory:
    def __init__(self, path):
        self.path = Path(path)
        if not self.path.is_absolute():
            raise ValueError("Choose an absolute archive directory")

    def put(self, bundle, key):
        self.path.mkdir(mode=0o700, parents=True, exist_ok=True)
        destination = self.path / key
        if destination.is_symlink():
            raise ValueError("Archive destination is a symlink")
        if destination.is_dir():
            return
        with tempfile.TemporaryDirectory(prefix=".rsi-", dir=self.path) as staging:
            staged = Path(staging) / "bundle"
            shutil.copytree(bundle, staged)
            try:
                staged.rename(destination)
            except OSError:
                if destination.is_symlink() or not destination.is_dir():
                    raise


class Hook:
    fields = frozenset(("src", "dst", "prefix", "op"))

    def __init__(self, command):
        self.argv = shlex.split(command)
        if not self.argv or "{" in self.argv[0] or "}" in self.argv[0]:
            raise ValueError("Specify a fixed hook executable")
        for arg in self.argv:
            for _, field, spec, conversion in string.Formatter().parse(arg):
                if field is not None and (field not in self.fields or spec or conversion):
                    raise ValueError("Use only supported hook placeholders")

    def put(self, bundle, key):
        values = dict(src=str(bundle), dst="hook://custom/" + key, prefix=key, op="put")
        argv = [arg.format_map(values) for arg in self.argv]
        env = {**os.environ, **{"RSI_" + k.upper(): v for k, v in values.items()}}
        with tempfile.TemporaryFile() as output:
            result = subprocess.run(argv, shell=False, env=env, stdin=subprocess.DEVNULL,
                                    stdout=output, stderr=subprocess.DEVNULL, timeout=120)
            output.seek(0)
            raw = output.read(65537)
        if len(raw) > 65536:
            raise ValueError("Hook response exceeds the size limit")
        answer = json.loads(raw) if raw.strip() else {}
        if (result.returncode or not isinstance(answer, dict)
                or answer.get("status", "success") not in ("ok", "success")
                or answer.get("error") or answer.get("ok") is False):
            raise ValueError("Hook rejected archive")
        data = answer.get("data", answer)
        if not isinstance(data, dict) or any(data.get(key) for key in ("failed", "failed_count", "skipped_count")):
            raise ValueError("Hook reported an incomplete archive")


def configured_transport(target):
    if not target:
        return None
    if target.startswith("hook://"):
        return Hook(target.removeprefix("hook://"))
    if target.startswith("dir://") or target.startswith("/"):
        return Directory(target.removeprefix("dir://"))
    raise ValueError("Use dir:// or hook:// for the archive destination")
