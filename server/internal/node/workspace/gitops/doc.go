// Package gitops owns the node's Git command orchestration core: status, pull,
// diff/show, write/stage/commit/push/switch/stash, pull-request and review-thread
// reads through the GitHub CLI or a trusted repository adapter, PR ownership,
// blob caching, Git identity resolution and the on-disk Git-place cache.
//
// This is a behavior-preserving extraction of the Git cluster that used to live
// in the flat server/internal/node root (tracking issue #33387, Wave 9 W9-D2).
// The node root keeps the RPC entry points, the *Node wiring and the security
// path guard, and delegates to a Service through a narrow Deps port. Git command
// execution, parsing and caching live here; the package never imports internal/node.
//
// The package is an application layer: it runs commands, owns bounded caches and
// clocks, and returns the same wire shapes the node adapters assemble.
//
//persona:layer application
package gitops
