// Matchers for node runtime lifecycle log lines.
//
// #35985 (c5ad6551) migrated the runtime.sock "connected" printf line
// `runtime <id> <version> #<n> connected` to a slog event rendered as
// `msg="runtime connected" ... event=connected runtime=<id> ... detail=<version>`.
// E2E waiters and update checks therefore accept both forms so they work
// against nodes built before and after that migration.

const REGEXP_SPECIAL = /[.*+?^${}()|[\]\\]/g

export function escapeRegExp(value) {
  return String(value).replace(REGEXP_SPECIAL, '\\$&')
}

// Build a RegExp that matches a runtime connecting as exactly `runtime` at
// exactly `version`, in either the legacy text form or the structured slog
// form. The returned RegExp keeps a usable `.source` so callers can recompile
// it with the global flag to count repeated connections.
export function runtimeConnectedPattern(runtime, version) {
  const rt = escapeRegExp(runtime)
  const ver = escapeRegExp(version)
  const legacy = `runtime ${rt} ${ver} #\\d+ connected`
  // Order-independent attribute match. The version lookahead stops a
  // prerelease suffix of a different version from matching on a prefix
  // (e.g. 1.0.0 must not match detail=1.0.0-rc1).
  const slog = `msg="runtime connected"`
    + `(?=[^\\n]*\\bruntime=${rt}(?:\\s|$))`
    + `(?=[^\\n]*\\bdetail=${ver}(?:\\s|$))`
  return new RegExp(`(?:${legacy}|${slog})`)
}
