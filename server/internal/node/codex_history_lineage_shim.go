package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhistory"
)

// Revert keeps the abandoned rows. A continuation's session_meta names the retained base and its exclusive
// rollout ordinal. Each physical segment has its own history-database key, the final UUID in its filename.
type codexHistorySegment struct {
	id  string
	end *int64
}

func codexContinuationPath(path string) bool { return codexdesktop.IsContinuationPath(path) }

// codexHistoryPreviewThread returns the current physical key only when the App and
// the retained history agree. A missing continuation can leave indexed stale rows.
func codexHistoryPreviewThread(src codexSource, t codexAppThread) string {
	if current, ok := codexPaginatedThreadOf(src); ok && current.RolloutPath != t.RolloutPath {
		return ""
	}
	if !codexContinuationPath(t.RolloutPath) {
		return src.thread
	}
	segments, err := codexHistorySegments(src.home, t)
	if err != nil || len(segments) < 2 {
		return ""
	}
	return segments[len(segments)-1].id
}

func codexHistorySegments(home string, t codexAppThread) ([]codexHistorySegment, error) {
	leaf, err := codexhistory.Segments(home, codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
	}, codexRolloutReader)
	if err != nil {
		return nil, err
	}
	out := make([]codexHistorySegment, len(leaf))
	for i, s := range leaf {
		out[i] = codexHistorySegment{id: s.ID, end: s.End}
	}
	return out, nil
}

func codexHistoryTurnsSQL(home string, t codexAppThread) (string, error) {
	return codexhistory.TurnsSQL(home, codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
	}, codexRolloutReader)
}
