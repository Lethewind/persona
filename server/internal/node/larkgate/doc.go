// Package larkgate holds the Lark CLI and command-gate classification, parsing,
// normalization and card wording that the node applies to assistant commands.
//
// It is the node-side Lark gate engine: pure decision logic plus the narrow
// Host/Peer seams through which the node supplies policy snapshots, sessions,
// approvals and local environment. The package never imports internal/node, so
// the core kernel and the lark module can both depend on it.
//
//persona:layer library
package larkgate
