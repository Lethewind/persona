// Package codexhome holds the node-free Codex HOME identity/tag, INDEX, pane-home,
// and goal cores: deterministic Codex HOME tags and control endpoints, bounded scan
// budgets and absent-home backoff, the unavailable-failure classification and
// rollout-snapshot gating, the herdr pane-owner and title selection decisions, and
// the goal sync/start planning plus the rollout goal readers. HomeIndex owns the
// scan/probe state, locks, bounded worker slots, freshness and absent backoff;
// the node package supplies filesystem reads and registry/rollout orchestration
// through values and small function arguments (#33387, Wave 4).
//
//persona:layer library
package codexhome
