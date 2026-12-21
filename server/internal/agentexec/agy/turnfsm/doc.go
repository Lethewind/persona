// Package turnfsm is the pure, IO-free decision kernel for the Antigravity
// cross-process turn lifecycle.
//
// It is the executable counterpart of the bounded TLA+ recon model
// (tla/AgyTurnRecon.tla) and the Go side of the I1..I5 invariants from the
// #35511 / #32423 formal verification. The package owns only decisions:
//
//   - TurnGeneration / SettleGate: monotonic turn generations, atomic steer
//     invalidation of the previous settle marker, stale/future completion
//     rejection and idempotent apply (I2/I3/I5);
//   - DispatchQueue: FIFO conservation, optimistic version edits, atomic
//     snapshot/restore reconciliation and a deterministic resume path for
//     recovered entries so they are never silently starved (I1/D11);
//   - DecideSendNow / DecideStopBackground: the cancel-and-release escape
//     hatches (I4/#32423), including the background-held Working gate used by
//     the node adapter.
//
// It imports neither the node kernel nor any IO/ACP/clock source: time and
// evidence are supplied as arguments. The node adapter maps a proto.Session
// and live turn state into the strongly typed evidence values here.
//
//persona:layer library
package turnfsm
