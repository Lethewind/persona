# Persona Extensions (`extensions/`)

This directory is the single source of truth for all standalone Persona marketplace extensions (migrated from `nwverse/persona-extensions` with full git history in #37924).

## Extension-First Rule

Every new vertical business feature (data source, channel, integration, workflow, tool pack, or UI surface) starts here under `extensions/<id>/` rather than in Persona Core (`server/`, client core). See [Extension admission](../docs/extensions/extensions.md#extension-admission).

## Directory Layout & Hard Rules

- **Strict 1:1 directory-to-id mapping**: each subdirectory `extensions/<id>/` corresponds to one extension whose `persona-extension.json` declares `"id": "<id>"`. Do not place shared helper folders (e.g. `_shared`, `_tools`) inside `extensions/`.
- **Zero root package-manager files**: neither the repository root nor `extensions/` may hold a `go.mod`, `go.work`, or `package.json`. Each extension owns its own dependencies inside `extensions/<id>/`:
  - Go extensions reference the shared SDK and plugin kit directly via relative `replace`:
    - `replace github.com/nwverse/persona/sdk/go => ../../sdk/go`
    - `replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit` (when using `pluginkit`)
  - TypeScript/Node extensions reference `file:../../sdk/ts`.
- **Strict isolation firewall**: enforced mechanically by `TestTopLevelExtensionsIsolation` in `server/internal/archguard/extensions_isolation_test.go`. No file under `extensions/<id>/` may import `github.com/nwverse/persona/server/**` or another sibling extension `extensions/<other>`.
- **Private/internal extensions**: company-internal or private adapters stay in a separate private extension repository (copying the public SDK via `scripts/gen/sync-sdk.sh`) and are never committed here.

## Common Commands

```sh
# Scaffold a new Go extension under extensions/<id>/
python3 scripts/gen/new_extension.py <id> --out extensions/<id> \
  --name "Display Name" --summary "One sentence about what it does."

# Run repository-wide extension layout, manifest, tool-name, and catalog l10n checks
python3 -I scripts/extensions/check-layout.py
python3 -I scripts/extensions/manifest.py check
python3 -I scripts/extensions/hub_tools.py check
python3 -I scripts/extensions/catalog_l10n.py check

# Test a single Go extension and build its release tarball (dist/<id>-<version>.tar.gz)
go -C extensions/<id> test -race -count=1 ./...
bash scripts/extensions/package.sh <id>

# Validate all manifests against the SDK JSON schema
go -C tools test -race -count=1 ./...
```

## CI, Catalog & Distribution

- **Incremental CI**: `.github/workflows/extensions-ci.yml` runs automatically on PRs touching `extensions/**`, `pluginkit/**`, `tools/**`, `catalog/**`, `scripts/extensions/**`, or `sdk/{go,ts}/**`, testing and packaging only the changed extensions.
- **Catalog metadata**: source-owned marketplace translations and icon provenance live in `catalog/l10n.json` and `catalog/icon-sources.json`.
- **Signed catalog & OCI distribution**: the auto-generated ~1 MB signed `persona-extensions.json` is never committed to `nwverse/persona` `main`. `.github/workflows/extensions-publish.yml` pushes OCI packages to `ghcr.io/nwverse/persona-extensions/<id>` and mirrors the signed `persona-extensions.json` to the read-only distribution repository `github:nwverse/persona-extensions` so existing Hubs continue working seamlessly.
