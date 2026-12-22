// Package capturelive is the extension-side live Capture runtime (Wave C4a-2,
// Tracking #36339). It serves the same local Unix-socket HTTP and audio-feed
// WebSocket protocol the Core CaptureBridge client
// (server/internal/assistant/meetingbook/capture_bridge.go, PR #36922) speaks,
// plus the Wave C1a phone audio WebSocket contract.
//
// The package is a pure library over narrow ports: AudioStore matches the
// audioport.Client range seam, DocWriter matches docwriter.Service, and
// Transcriber matches transcribeport.Client through small adapters. It never
// imports server/internal and never touches the filesystem directly. All wire
// DTOs are strongly typed here with the exact JSON tags the Core client
// decodes; the package uses no untyped map bodies and no time.Sleep.
//
// Quiesce/Drain gates prepare the Wave C5 single-writer cutover:
// BeginQuiesce refuses new captures and connections while in-flight work
// finishes, and Drain waits for active sessions, connections and writes to
// reach zero through channel/sync synchronization only.
//
//persona:layer library
package capturelive
