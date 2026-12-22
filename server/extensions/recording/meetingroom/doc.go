// Package meetingroom is the extension-side meeting room runtime rules and
// orchestration (Wave C PR-C4a-2b, Tracking #36339). It ports the meeting
// room, Just-me, live ask, follow-up, guard, handoff, turn, stop, speaker
// and event semantics of the Core recording module behind narrow injected
// ports.
//
// The package is a pure //persona:layer library: it never imports
// server/internal and never touches the filesystem. Persistence goes through
// the Docs/Sessions/Summaries ports (which the host adapts to docwriter,
// sessionport and summarywriter), model and node calls through the Agent
// port, and all time through an injected clock. Every DTO is a strongly typed
// record; production code contains no untyped map bodies and no time.Sleep.
//
// The package is intentionally a library plus deterministic rules: the
// composition root (a later wiring PR) supplies the real port adapters and
// owns goroutine scheduling. The slot/coalescer/guard types here are safe for
// concurrent use and are tested under -race with channel synchronization.
//
//persona:layer library
package meetingroom
