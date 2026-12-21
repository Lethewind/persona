// Package audioport is the recording standard extension's strongly typed
// client for the host's runtime-instance-scoped in-place audio range seam
// (Wave C2b, Tracking #36339).
//
// The host (personad's extension manager) serves a bounded binary HTTP stream
// on a local 0600 Unix socket and grants each authorized recording run one
// high-entropy bearer token bound to that run instance. The client addresses
// audio by logical recording id and sample offset only; it never sees a host
// file path. The host half is server/internal/extmgr's audio bridge, backed by
// the Core kb audio-range primitives.
//
// This package depends only on the standard library and must never import
// server/internal.
//
//persona:layer library
package audioport

import "os"

// Environment variables the host injects into one authorized recording run.
// They are the only way the extension learns where the seam is; the token is
// per run instance and is revoked when the run exits, is replaced or disabled.
const (
	EnvSocket = "PERSONA_AUDIO_BRIDGE_SOCKET"
	EnvToken  = "PERSONA_AUDIO_BRIDGE_TOKEN"
)

// Paths on the host seam. They mirror extmgr/audio_bridge.go's mux patterns.
const (
	PathAppend   = "/audio/append"
	PathSync     = "/audio/sync"
	PathPutRange = "/audio/put-range"
	PathRead     = "/audio/read"
	PathState    = "/audio/state"
	PathFinal    = "/audio/final"
	PathDelete   = "/audio/delete"
)

// DefaultReadMost is the largest bounded read the client requests unless a
// caller passes a smaller limit; the host clamps to the same 1 MiB ceiling.
const DefaultReadMost = int64(1 << 20)

// Env reads one host-injected variable, treating an empty value as unset.
func Env(key string) string { return os.Getenv(key) }

// FromEnv builds a Client from the host-injected environment. It returns
// ErrConfigMissing when the host did not grant the seam.
func FromEnv() (*Client, error) {
	return New(Env(EnvSocket), Env(EnvToken))
}
