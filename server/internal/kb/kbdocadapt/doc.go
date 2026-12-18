// Package kbdocadapt is the thin Core-side adapter that binds the internal
// kb KBDoc use cases to the recording extension's kbport.Store port (Wave
// B2-3a, Tracking #34719).
//
// It forwards the six coarse-grained use cases one-for-one to *kb.KBDoc and
// owns no transaction, lock, journal or recovery logic: those stay in
// internal/kb (the recMu -> meetMu -> recFilesMu -> metaMu order, the undo
// journal and crash recovery). The adapter exists so the standalone
// server/extensions/recording module can depend on a narrow extension-owned
// port while Core supplies the implementation. It is a side-effect-free
// forwarding binding over the legacy, not-yet-declared internal/kb package, so
// it is classified library (the same slot as assistant/kbgraph and
// assistant/inboxcontext); the formal adapter layer is reserved for declared
// cores and its adapter-no-application rule cannot accept the undeclared kb.
//
//persona:layer library
package kbdocadapt
