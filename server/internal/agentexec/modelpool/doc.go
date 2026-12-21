// Package modelpool owns the model.run execution pool and mode-state decision
// cores shared by the node: the Antigravity warm-worker slot selection,
// cooldown/eviction generation and concurrency release state machine, the
// model invocation output/error classification, and the permission-mode /
// effort validation and transition rules.
//
// The node root keeps the Node-coupled orchestration, process and filesystem
// effects, locks and persistence, and supplies them to these cores through
// narrow callbacks and ports. This package never imports internal/node.
//
//persona:layer application
package modelpool
