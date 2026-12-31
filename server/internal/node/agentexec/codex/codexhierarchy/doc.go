// Package codexhierarchy resolves a Codex project's repository root from its
// working directory using .git markers and git rev-parse. ProjectRoots owns the
// process-wide TTL/single-flight cache and bounded blocked-cwd probes; the node
// only supplies its real-path and git runners (#33387, Wave 4).
//
//persona:layer library
package codexhierarchy
