package node

import (
	"strings"

	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// Session rows carry the model a transcript reports, including any upstream gateway routing prefix ("route-a/model-x",
// "passthrough/vendor/model"), so clients show which channel actually served the turn while RequestedModel keeps the
// launcher's requested id for carry-over (docs/lessons/model-display.md, #10125). normalizeSessionRowModel trims white
// space and clears stand-in placeholders such as "<synthetic>".
func (n *Node) normalizeSessionRowModel(s *proto.Session) {
	if s == nil {
		return
	}
	s.Model = strings.TrimSpace(s.Model)
	if transcriptindex.IsBracketedModel(s.Model) {
		s.Model = ""
	}
}
