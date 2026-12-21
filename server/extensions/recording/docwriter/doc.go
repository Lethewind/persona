// Package docwriter is the extension-side document, material and speaker
// writer for the recording extension (Wave C3a, Tracking #36339).
//
// It is a pure library over the domain-neutral kbport.Store port and the
// extracted materialalgo algorithms. It owns no HTTP route, no goroutine and
// no production wiring: the recording runtime still uses the in-process
// writers until the Wave C cutover, and this package is proven by equivalent
// replay tests against the legacy writers' persisted contract.
//
// Every request, result and persisted value is a strong type. The JSON tags on
// Meta and Segment are the frozen meta.json / segments.json contract of the
// knowledge base recording store (server/internal/recordingwire), mirrored
// here because the standalone extension module cannot import server/internal.
// The fields this package does not orchestrate (minutes, recap, attendance,
// matching) are read back and carried forward unchanged; C3b consumes the
// WriteOutcome signals to schedule those tasks.
//
// Concurrency and durability are the Store's responsibility: this package only
// performs bounded read-modify-write CAS loops and never sleeps.
//
//persona:layer library
package docwriter
