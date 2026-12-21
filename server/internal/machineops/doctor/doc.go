// Package doctor runs the node's machine self-diagnostic checks: sockets and the
// generated hook/MCP files, the programs those files run, Claude Code and the
// plugin, Codex/Antigravity hooks, the agent sandbox and the macOS LaunchAgent.
//
// The check orchestration, report aggregation and human-readable projection are
// node-free: the node root injects the machine-specific ports (generated-file
// writer, resident-node probes, LaunchAgent repair and the Node/registry state)
// through Options. Check and report shapes keep the stable node.doctor wire
// fields and the legacy zh-Hans wording.
//
//persona:layer application
package doctor
