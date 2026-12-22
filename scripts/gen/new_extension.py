#!/usr/bin/env python3
"""Scaffold a minimal, runnable Persona extension for the official marketplace.

    python3 scripts/gen/new_extension.py <id> --out <dir> \\
        --name "Display Name" --summary "One sentence about what it does."

The default home for a new vertical feature is a standalone extension under top-level
`extensions/<id>/` in this monorepo (distributed via the official marketplace
`nwverse/persona-extensions`), not Persona Core or `server/extensions/`. The
generated module depends only on the public SDK `github.com/nwverse/persona/sdk/go`
and the Go standard library: it never imports `server/internal/*`.

The scaffold writes:

* `manifest.json` - the manifest the program embeds and serves (the name bundled
  standard extensions use); and an identical `persona-extension.json`, the
  canonical name `personad extension test|dev|pack` reads from a source directory.
  `personad extension pack` writes both names into the package anyway.
* `go.mod` - a standalone module with a `replace` to an SDK checkout.
* `main.go` - a small `ext.Serve` program with one `extension_page` UI.
* `main_test.go` - a conformance test (`sdk/go/exttest`) plus an identity check.
* `README.md` - build, local `personad` mount/debug and marketplace submission.
* `.gitignore` - the built `bin/` directory.

For top-level `extensions/<id>/` in this monorepo (or an external/private marketplace
checkout), the default replace is `../../sdk/go` (in-repo `sdk/go` directly; external
repositories copy it with `scripts/gen/sync-sdk.sh`). Pass
`--sdk-path <path>` to point the replace at any local SDK checkout (the generator
test uses this to build offline against this repository's `sdk/go`).

Writing under this repository's `server/extensions/` is refused unless
`--allow-bundled` is passed, and only after `builtin_standard` admission approval.
"""
import argparse
import json
import os
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[2]
BUNDLED_ROOT = ROOT / "server" / "extensions"
SDK_MODULE = "github.com/nwverse/persona/sdk/go"
MARKETPLACE_MODULE = "github.com/nwverse/persona-extensions/extensions"
BUNDLED_MODULE = "github.com/nwverse/persona/server/extensions"
MARKETPLACE_REPO = "nwverse/persona-extensions"

# The manifest schema's top-level ID and contribution ID pattern.
ID_RE = re.compile(r"^[a-z0-9][a-z0-9_-]{0,31}$")
VERSION = "0.1.0"
GO_VERSION = "1.24"


class Refused(Exception):
    """The scaffold request is declined, with what to do instead."""


def validate_id(ext_id):
    if not ID_RE.match(ext_id):
        raise Refused(
            "invalid extension id %r: use 1-32 characters matching "
            "^[a-z0-9][a-z0-9_-]{0,31}$ (lowercase letters, digits, '-' or '_', "
            "starting with a letter or digit)" % ext_id)
    return ext_id


def validate_name(name):
    if not name or not name.strip():
        raise Refused("--name must be a non-empty display name")
    if len(name) > 40 or any(ch in name for ch in ('"', "\\", "\n", "\r")):
        raise Refused("--name must be at most 40 characters without quotes, "
                      "backslashes or newlines")
    return name.strip()


def check_destination(out, allow_bundled, root=ROOT):
    """Refuse to scaffold into this repository's bundled extensions unless admitted."""
    target = Path(out).resolve()
    bundled = (Path(root) / "server" / "extensions").resolve()
    try:
        target.relative_to(bundled)
        inside = True
    except ValueError:
        inside = False
    if inside and not allow_bundled:
        raise Refused(
            "New extensions default to top-level extensions/<id>/ (published to %s); "
            "pass --allow-bundled only after builtin_standard admission approval. "
            "Run this generator with --out extensions/<id>." % MARKETPLACE_REPO)
    return target, inside


def manifest_text(ext_id, name, summary):
    manifest = {
        "manifest_version": 1,
        "id": ext_id,
        "name": name,
        "description": summary,
        "version": VERSION,
        "engines": {"extension_protocol": 1},
        "runtime": {
            "command": {
                "linux-amd64": "bin/%s-linux-amd64" % ext_id,
                "linux-arm64": "bin/%s-linux-arm64" % ext_id,
                "darwin-amd64": "bin/%s-darwin-amd64" % ext_id,
                "darwin-arm64": "bin/%s-darwin-arm64" % ext_id,
            },
            "rpc": "stdio",
        },
        "contributes": {
            "ui": [
                {"id": ext_id, "title": name, "placement": "extension_page"},
            ],
        },
    }
    return json.dumps(manifest, indent=2, ensure_ascii=False) + "\n"


def go_mod_text(module, sdk_replace):
    return (
        "module " + module + "\n\n"
        "go " + GO_VERSION + "\n\n"
        "require " + SDK_MODULE + " v0.0.0\n\n"
        "replace " + SDK_MODULE + " => " + sdk_replace + "\n"
    )


MAIN_GO_TEMPLATE = r'''// @@NAME@@ is a minimal Persona extension generated by scripts/gen/new_extension.py.
// It speaks the extension protocol over stdin/stdout with the public SDK and draws one
// starter page. Replace the sample content with your service's behaviour; see
// docs/extensions/capability-map.md for the extension points you can add.
package main

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var manifestBytes []byte

const (
	extensionID      = @@ID_LITERAL@@
	extensionVersion = @@VERSION_LITERAL@@
	displayName      = @@NAME_LITERAL@@
)

func program() ext.Program {
	return ext.Program{
		ID:       extensionID,
		Version:  extensionVersion,
		Manifest: manifestBytes,
		// The UI contribution id is the manifest's ui[].id. Add more pages, cards or
		// tools here as the capability map describes.
		UI: map[string]ext.Page{
			extensionID: {Render: renderHome},
		},
	}
}

func renderHome(_ context.Context, _ *ext.UIRequest) (*wire.View, error) {
	return &wire.View{
		Title: displayName,
		Sections: []wire.Section{
			{
				Items: []wire.Component{
					{Type: wire.ComponentMarkdown, Text: "**" + displayName + "**\n\nYour extension is running. " +
						"Replace this page with your own."},
				},
			},
		},
	}, nil
}

func main() {
	// `personad extension pack` and some hosts ask for the manifest on the command line.
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, _ = os.Stdout.Write(manifestBytes)
		return
	}
	if err := ext.Serve(context.Background(), os.Stdin, os.Stdout, program()); err != nil &&
		!errors.Is(err, io.EOF) {
		os.Exit(1)
	}
}
'''


def main_go_text(ext_id, name):
    return (MAIN_GO_TEMPLATE
            .replace("@@NAME@@", name)
            .replace("@@ID_LITERAL@@", json.dumps(ext_id))
            .replace("@@VERSION_LITERAL@@", json.dumps(VERSION))
            # json.dumps yields a safely quoted Go string literal for the validated name.
            .replace("@@NAME_LITERAL@@", json.dumps(name, ensure_ascii=False)))


MAIN_TEST_TEMPLATE = r'''package main

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
)

// TestConformance runs the hub's protocol and View checks against this program in
// process: handshake, error codes, snake_case keys and the starter page render.
func TestConformance(t *testing.T) {
	exttest.Check(t, manifestBytes, exttest.Serve(t, program()))
}

func TestProgramIdentity(t *testing.T) {
	p := program()
	if p.ID != @@ID_LITERAL@@ {
		t.Fatalf("program id = %q, want %q", p.ID, @@ID_LITERAL@@)
	}
	if p.Version != @@VERSION_LITERAL@@ {
		t.Fatalf("program version = %q, want %q", p.Version, @@VERSION_LITERAL@@)
	}
	if len(p.Manifest) == 0 {
		t.Fatal("the embedded manifest is empty")
	}
}
'''


def main_test_text(ext_id):
    return (MAIN_TEST_TEMPLATE
            .replace("@@ID_LITERAL@@", json.dumps(ext_id))
            .replace("@@VERSION_LITERAL@@", json.dumps(VERSION)))


def gitignore_text():
    return "/bin/\n*.test\n"


README_TEMPLATE = r'''# @@NAME@@

@@SUMMARY@@

A Persona extension scaffold generated by `scripts/gen/new_extension.py`. It uses only the
public Go SDK `github.com/nwverse/persona/sdk/go` and the Go standard library; it does not
import any `server/internal/*` package.

## Layout

- `persona-extension.json` - the manifest the hub and `personad extension test|dev|pack` read.
- `manifest.json` - the same manifest, embedded into the program and answered by the `manifest`
  call (the name bundled standard extensions use). Keep the two identical; the generator writes
  them together, and `personad extension pack` ships both names in the package.
- `main.go` - the `ext.Serve` entry point and one starter UI page.
- `main_test.go` - SDK conformance plus an identity test.

## Build and test

```sh
go test ./...
go build ./...
```

The `go.mod` replaces the SDK with `@@SDK_REPLACE@@`. In a marketplace checkout the shared SDK
lives at the marketplace repository root (`../../sdk/go`); copy it once from the Persona repository
with the shell script below, run from this extension directory so `../..` is the marketplace root:

```sh
sh /path/to/persona/scripts/gen/sync-sdk.sh ../.. go
```

## Run and debug against personad

`personad extension test` builds the extension and holds it to the same manifest and protocol
checks as an install, with no hub running:

```sh
personad extension test .
```

For a live mount, build `personad` from the Persona repository (`cd server && go build -o
personad ./cmd/personad`) and attach this directory to the running local hub or manager. `dev`
builds it, attaches it over loopback with the owner token, watches files, rebuilds and restarts
on change, and streams logs and hub calls. Press Ctrl-C to detach:

```sh
personad extension dev .
```

Settings and secrets for a dev run go in `extension.dev.json`
(`{"config": {"example_key": "value"}, "secrets": {}}`), which is never committed. See the
local-development section of `docs/extensions/extensions.md` in the Persona repository for the
full loop.

## Add capabilities

Consult the compact extension-point map in the Persona repository
(`docs/extensions/capability-map.md`) before inventing a new hook. Most features fit an existing
point - tools, HTTP routes, events, UI, permissions, storage or one of the domain providers. If a
point is genuinely missing, follow the extension-admission ladder in
`docs/extensions/extensions.md`; a new stable public SDK/RPC/permission/contribution contract
needs evidence from two independent production domains.

## Publish to the official marketplace

New vertical extensions ship in `@@REPO@@` under `extensions/@@ID@@/`. From a checkout of
that repository:

```sh
mkdir -p extensions/@@ID@@
python3 /path/to/persona/scripts/gen/new_extension.py @@ID@@ \
  --out extensions/@@ID@@ --name "@@NAME@@" --summary "@@SUMMARY@@"
```

Then run the repository's packaging script (or `personad extension pack extensions/@@ID@@`),
commit the extension and its marketplace index entry, and open a pull request to
`@@REPO@@`. The marketplace README and CI own signing and index generation.
'''


def readme_text(ext_id, name, summary, sdk_replace):
    return (README_TEMPLATE
            .replace("@@NAME@@", name)
            .replace("@@SUMMARY@@", summary)
            .replace("@@ID@@", ext_id)
            .replace("@@SDK_REPLACE@@", sdk_replace)
            .replace("@@REPO@@", MARKETPLACE_REPO))


def resolve_sdk_replace(out, inside_bundled, sdk_path, root=ROOT):
    if sdk_path:
        # Go resolves a relative replace target from the module (go.mod) directory, not the caller's
        # cwd. Resolve a caller-relative path here so `--sdk-path sdk/go` does not become
        # `<out>/sdk/go` from the generated module's perspective.
        return str(Path(sdk_path).resolve())
    if inside_bundled:
        return os.path.relpath(Path(root) / "sdk" / "go", Path(out).resolve())
    return "../../sdk/go"


def generate(ext_id, out, name=None, summary=None, sdk_path=None, module=None,
             allow_bundled=False, force=False, root=ROOT):
    """Write the scaffold and return the list of files created. Raises Refused."""
    validate_id(ext_id)
    name = validate_name(name or ext_id)
    summary = (summary or "").strip() or "%s for Persona." % name
    if len(summary) > 300:
        raise Refused("--summary should be one short sentence (at most 300 characters)")

    target, inside_bundled = check_destination(out, allow_bundled, root)
    if target.exists():
        if target.is_dir() and not any(target.iterdir()):
            pass  # an empty directory is fine
        elif not force:
            raise Refused("output path %s already exists and is not empty; choose an empty "
                          "directory or pass --force" % target)
    target.mkdir(parents=True, exist_ok=True)

    sdk_replace = resolve_sdk_replace(target, inside_bundled, sdk_path, root=root)
    if module:
        go_module = module
    elif inside_bundled:
        go_module = "%s/%s" % (BUNDLED_MODULE, ext_id)
    else:
        go_module = "%s/%s" % (MARKETPLACE_MODULE, ext_id)

    manifest = manifest_text(ext_id, name, summary)
    files = {
        "manifest.json": manifest,
        "persona-extension.json": manifest,
        "go.mod": go_mod_text(go_module, sdk_replace),
        "main.go": main_go_text(ext_id, name),
        "main_test.go": main_test_text(ext_id),
        "README.md": readme_text(ext_id, name, summary, sdk_replace),
        ".gitignore": gitignore_text(),
    }
    written = []
    for relative, content in files.items():
        path = target / relative
        if path.exists() and not force:
            raise Refused("refusing to overwrite existing file %s (pass --force)" % path)
        path.write_text(content, encoding="utf-8", newline="\n")
        written.append(path)
    return written


def build_parser():
    parser = argparse.ArgumentParser(
        description="Generate a minimal runnable Persona extension for the official marketplace.")
    parser.add_argument("id", help="extension id: ^[a-z0-9][a-z0-9_-]{0,31}$")
    parser.add_argument("--out", default=None, help="directory to create (default: ./<id>)")
    parser.add_argument("--name", default=None, help="display name (1-40 characters)")
    parser.add_argument("--summary", default=None, help="one sentence describing the extension")
    parser.add_argument("--sdk-path", default=None,
                        help="path to an sdk/go checkout for the go.mod replace target "
                             "(default: ../../sdk/go for a marketplace layout, or the "
                             "relative repo SDK when --allow-bundled)")
    parser.add_argument("--module", default=None, help="override the Go module path")
    parser.add_argument("--allow-bundled", action="store_true",
                        help="allow writing under this repository's server/extensions "
                             "(only after builtin_standard admission approval)")
    parser.add_argument("--force", action="store_true", help="overwrite generated files")
    return parser


def main(argv=None):
    args = build_parser().parse_args(argv)
    out = args.out or (Path.cwd() / args.id)
    try:
        written = generate(args.id, out, name=args.name, summary=args.summary,
                           sdk_path=args.sdk_path, module=args.module,
                           allow_bundled=args.allow_bundled, force=args.force)
    except Refused as error:
        print("new_extension: %s" % error, file=sys.stderr)
        return 1
    target = Path(out).resolve()
    print("Created a Persona extension scaffold in %s:" % target)
    for path in written:
        print("  %s" % path.relative_to(target))
    print("Next: cd %s && go test ./... && personad extension dev ." % target)
    return 0


if __name__ == "__main__":
    sys.exit(main())
