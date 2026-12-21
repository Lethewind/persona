package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// CompactCanceledMarker is the local-command source Claude Code emits for a
// canceled /compact (2.1.326+).
const CompactCanceledMarker = "<local-command-stdout>Compaction canceled.</local-command-stdout>"

// CompactFailure describes a /compact that ended without a boundary.
func CompactFailure(lang i18n.Lang, canceled, isError bool, result string, details ...string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		if isError {
			if detail := strings.TrimSpace(strings.Join(details, " ")); detail != "" {
				return Snippet(detail)
			}
			return "压缩出错了"
		}
		if canceled {
			return i18n.T(lang, "node-assistant-compact.canceled")
		}
		return "没有压缩：对话太短，或者 Claude Code 没有执行 /compact"
	}
	return Snippet(result)
}

// Snippet bounds a card text to the node's 200-rune preview.
func Snippet(s string) string { return hooks.Snippet(s, 200) }

// HandoffTurn is the wire representation of a recent message.
type HandoffTurn = handoffTurn

type handoffTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Handoff is what assistant.handoff reads: the latest compaction summary and
// the messages after it, newest last.
type Handoff = handoff

type handoff struct {
	NativeSessionID string        `json:"native_session_id,omitempty"`
	TranscriptPath  string        `json:"transcript_path,omitempty"`
	Summary         string        `json:"summary"`
	Recent          []HandoffTurn `json:"recent"`
}

// RecentTurns projects protocol items into handoff turns, dropping background
// rounds when requested and clipping each turn for the prompt.
func RecentTurns(items []proto.Item, after int, skipBackground bool) []HandoffTurn {
	turns := compaction.RecentTurns(items, after, skipBackground)
	out := make([]HandoffTurn, len(turns))
	for i, turn := range turns {
		out[i] = HandoffTurn(turn)
	}
	return out
}

// NewHandoff builds a handoff value.
func NewHandoff(native, path, summary string, recent []HandoffTurn) Handoff {
	return Handoff{NativeSessionID: native, TranscriptPath: path, Summary: summary, Recent: recent}
}
