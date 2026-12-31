package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
)

// Root RPC wiring for assistant.space_recording (#13501); the track recording validation and file operations live in
// internal/node/assistant/space_recordings.go.

func init() { nodeRPC(assistantwire.DeviceAssistantSpaceRecording, (*Node).spaceRecording) }

// spaceRecordingParams are assistant.space_recording's.
type spaceRecordingParams struct {
	// Dir is the track's directory relative to the home, as on assistant.prepare.
	Dir string `json:"dir"`
	// Slug is the track's: Dir must be that track's directory.
	Slug string `json:"slug"`
	// Name is the transcript's file name in recordings/ (SpaceRecordingName).
	Name string `json:"name"`
	// Content is what the file holds; ignored with Remove.
	Content string `json:"content"`
	// Remove removes the file instead.
	Remove bool `json:"remove"`
}

func (n *Node) spaceRecording(_ context.Context, p spaceRecordingParams) (map[string]any, error) {
	if err := nodeassistant.ValidateSpaceRecording(p.Dir, p.Slug, p.Name, p.Content, p.Remove); err != nil {
		return nil, err
	}
	dir, err := assistantguest.PreparedDir(n.dir, n.home, p.Dir)
	if err != nil {
		return nil, err
	}
	return nodeassistant.SpaceRecordingIn(dir, p.Slug, p.Name, p.Content, p.Remove)
}
