package node

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

// Root RPC wiring for assistant.space_md (#13472); the track SPACE.md read/edit/backup logic lives in
// internal/node/assistant/space_md.go.

func init() { nodeRPC(assistantwire.DeviceAssistantSpaceMD, (*Node).assistantSpaceMD) }

type spaceMDCodec struct{}

func (spaceMDCodec) Read(content string) (digest, state string) {
	r := spacedocadapt.Read(content)
	return r.Digest, r.State
}

func (spaceMDCodec) ApplyHumanEdit(old, content string) (next, refused string) {
	r := spacedocadapt.ApplyHumanEdit(old, content)
	return r.Content, r.Refused
}

func (spaceMDCodec) ApplyStateUpdate(old, state string) (next, refused string) {
	r := spacedocadapt.ApplyStateUpdate(old, state)
	return r.Content, r.Refused
}

// assistantSpaceMD answers assistant.space_md for the track directory c names.
func (n *Node) assistantSpaceMD(_ context.Context, c assistantwire.SpaceMDCall) (assistantwire.SpaceMD, error) {
	if c.Dir == "" || strings.Contains(c.Dir, "..") {
		return assistantwire.SpaceMD{}, errors.New("bad assistant.space_md params")
	}
	dir, err := assistantguest.PreparedDir(n.dir, n.home, c.Dir)
	if err != nil {
		return assistantwire.SpaceMD{}, err
	}
	return nodeassistant.SpaceMDCall(dir, c, spaceMDCodec{}, nil)
}
