// Package runtimereg owns the node runtime registry's reusable cores: the
// owner/known fence, live/away/unlisted retention books, origin/guest
// attestation token books, closed-worker accounting, same-kind routing rules
// and the runtime event normalization/scope rules.
//
// The concrete connection kernel (runtimeConn and its locks, the rpc.Peer and
// the node's Node orchestration) stays in internal/node; this package never
// imports it. Stateful books take the connection facts they need through
// narrow ports or generic host parameters, so the node kernel adapts them
// without a reverse import.
//
//persona:layer application
package runtimereg
