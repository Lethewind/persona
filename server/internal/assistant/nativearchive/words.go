package nativearchive

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Words say what the agent's own tool did with Persona's archive or restore ("" when it was not asked); moved from the assistant root's agent_archive_tools.go (#36519).
func Words(n *proto.NativeArchive) string {
	if n == nil {
		return ""
	}
	what := "archive"
	if !n.Archived {
		what = "restore"
	}
	switch n.State {
	case Done:
		return fmt.Sprintf(" Its own tool has the %s too (native: done).", what)
	case Unsupported:
		if e := strings.TrimSpace(n.Error); e != "" {
			return fmt.Sprintf(" Its own tool could not follow the %s (native: unsupported, %s).", what, textfmt.Clip(textfmt.OneLine(e), 200))
		}
		return " Its own tool has no archive Persona can drive, so the archive is Persona's alone (native: unsupported)."
	}
	out := fmt.Sprintf(" Its own tool has not followed the %s yet; Persona tries again by itself (native: pending", what)
	if e := strings.TrimSpace(n.Error); e != "" {
		out += ", " + textfmt.Clip(textfmt.OneLine(e), 200)
	}
	return out + ")."
}
