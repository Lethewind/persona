// Package dispatchwait owns the deterministic condition-wait state machine for dispatch decisions.
//
// The policy plugin only proposes action=wait; the hub owns registration, observation, fencing and the single
// wake. This package is that correctness core: it derives a stable wait key, admits only whitelisted trusted
// condition kinds, evaluates changed/match observations, replays the cursor gap between registration and the first
// read, and transitions a wait from open to waking at most once. Duplicate callbacks, replay events, stale
// generations, cancellation and timeout never produce a second wake.
//
// The package performs no I/O and starts no goroutine or timer: the hub supplies a durable Store, trusted condition
// Readers and an Authorizer, and drives Register/Resume/Recover from its existing event and sweep paths. It never
// calls a model, so waiting adds no model polling. Persistence and external-source adapters live outside this
// package; the in-memory store is for tests and single-process use.
//
//persona:layer library
package dispatchwait
