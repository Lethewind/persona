package runtimeextras

import (
	"io"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgyModelList reads the first row per ID in the Antigravity CLI catalog.
// It groups effort variants and includes context windows only when explicitly reported.
func AgyModelList(r io.Reader) ([]proto.AgentModel, map[string]int, error) {
	return agy.ParseModelListWithWindows(r, transcriptindex.ParseAgyModelWindow)
}
