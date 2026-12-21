package artifactrules

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// WireStateItem projects one stored state item onto the assistant bus wire shape. When includeValue is false,
// or the value is empty, the value field is omitted. Larger values are replaced by a UTF-8-safe preview and the
// Truncated/OriginalBytes markers so an agent never pulls an oversized payload through the bus.
func WireStateItem(it db.ArtifactStateItem, includeValue bool) assistantwire.ArtifactStateItem {
	out := assistantwire.ArtifactStateItem{
		Key:       it.Key,
		Scope:     assistantwire.ArtifactStateScope(it.Scope),
		Rev:       it.Revision,
		Bytes:     it.Bytes,
		UpdatedBy: it.UpdatedBy,
		UpdatedAt: it.UpdatedAt,
	}
	if !includeValue || len(it.Value) == 0 {
		return out
	}
	if len(it.Value) > StateAgentMaxReadBytes {
		out.Truncated = true
		out.OriginalBytes = it.Bytes
		if out.OriginalBytes == 0 {
			out.OriginalBytes = len(it.Value)
		}
		out.ValuePreview = textfmt.CutBytes(string(it.Value), StateAgentMaxReadBytes)
		return out
	}
	out.Value = assistantwire.ArtifactStateValue(it.Value)
	return out
}
