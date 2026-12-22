"""Persona extension entrypoint."""

import json
from pathlib import Path
import sys

from .service import CONTRIBUTION, Service
from .wire import Peer, RpcError


class Extension:
    def __init__(self, manifest):
        self.manifest = manifest
        self.service = None

    def handle(self, method, params):
        if method == "manifest":
            return self.manifest
        if method == "initialize":
            if params.get("protocol") != 1:
                raise RpcError("This extension requires protocol 1", "wrong_protocol")
            if self.service is None:
                settings = params.get("config") or {}
                if not isinstance(settings, dict):
                    raise RpcError("Invalid collector settings", "invalid_params")
                properties = self.manifest["configuration"]["properties"]
                config = {key: settings.get(key, spec["default"]) for key, spec in properties.items()}
                try:
                    self.service = Service(config, log)
                except ValueError:
                    raise RpcError("Invalid collector settings or archive destination", "invalid_params") from None
                self.service.start()
            return {"protocol": 1, **{key: self.manifest[key] for key in ("id", "version", "contributes")}}
        if not self.service:
            raise RpcError("Initialize first", "not_initialized")
        if method == "ping":
            return {}
        if params.get("contribution", CONTRIBUTION) != CONTRIBUTION:
            raise RpcError("Unknown contribution", "no_contribution")
        handler = self.service.methods.get(method.removeprefix("connector.")) if method.startswith("connector.") else None
        if not handler:
            raise RpcError("Unknown method", "unknown_method")
        return handler(params)


def log(message):
    print("rsi-collect: " + message, file=sys.stderr, flush=True)


def main():
    root = Path(__file__).resolve().parents[2]
    manifest = json.loads((root / "persona-extension.json").read_text(encoding="utf-8"))
    extension = Extension(manifest)
    try:
        Peer(sys.stdin, sys.stdout, extension.handle).serve()
    finally:
        if extension.service:
            extension.service.close()
