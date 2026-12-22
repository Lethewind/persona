# Bundled standard extensions

Start under top-level `extensions/<id>/` in this repository (published to `github:nwverse/persona-extensions`). Bundle here only after Core reviewers approve
the documented exception and its `builtin_standard` entry under [Extension admission](../../docs/extensions/extensions.md#extension-admission).

- Use the extension's own packages, the public SDK, the standard library and declared third-party dependencies.
  Production code and tests must never import `server/internal` packages or another extension.
- Use the same manifest and program for bundled and independent builds. Register once through
  [the composition root](../../docs/architecture/core-and-modules.md#provider-seams). Keep host code generic.
- Build and test the package independently. Verify disable and re-enable, uninstall of the installed
  package, retained data, upgrade and rollback with an existing installation.
