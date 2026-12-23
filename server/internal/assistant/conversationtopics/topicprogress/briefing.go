package topicprogress

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// BriefingPort reads the durable topic projection for routine snapshots.
type BriefingPort struct {
	space   func(context.Context, string) (string, bool)
	storeFn func() platform.Store
	logfFn  func(string, ...any)
	reader  JourneyReader
	manager string
	link    func(string) string
}

func NewBriefingPort(space func(context.Context, string) (string, bool), store func() platform.Store, logf func(string, ...any),
	reader JourneyReader, manager string, link func(string) string) BriefingPort {
	return BriefingPort{space: space, storeFn: store, logfFn: logf, reader: reader, manager: manager, link: link}
}

// LinkMachine is the id a link names machine by. The rows keep the id they are stored under.
func (p BriefingPort) LinkMachine(machine string) string {
	if p.link == nil {
		return machine
	}
	return p.link(machine)
}

type briefingStore interface {
	AssistantConversationTopicProgressForBriefing(context.Context, string, int) ([]db.AssistantConversationTopicProgressRow, error)
	RefreshAssistantConversationTopicProgress(context.Context, db.AssistantConversationTopicKey, string,
		db.AssistantConversationTopicBoardRow, db.AssistantConversationTopicProgressPayload) error
}

func (p BriefingPort) store() briefingStore {
	if p.storeFn == nil {
		return nil
	}
	st, _ := p.storeFn().(briefingStore)
	return st
}

func (p BriefingPort) logf(format string, args ...any) {
	if p.logfFn != nil {
		p.logfFn(format, args...)
	}
}

func (p BriefingPort) currentRow(ctx context.Context, st briefingStore, row db.AssistantConversationTopicProgressRow) (assistantwire.ConversationTopicProgress, bool) {
	progress := row.Payload
	progress.ManagerID = assistantwire.ManagerID(p.manager)
	if progress.TodoID == "" {
		return progress, row.LatestFingerprint != row.LastBriefedFingerprint
	}
	if p.reader == nil {
		return assistantwire.ConversationTopicProgress{}, false
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: row.LogicalConversationID, MachineID: row.MachineID,
		Version: row.BoardVersion, History: row.History, Epoch: row.Epoch, ProjectionVersion: row.ProjectionVersion, UpdatedAt: time.Now().UTC()}
	topic := db.AssistantConversationTopicRow{LogicalConversationID: row.LogicalConversationID, ID: row.TopicID, Title: progress.Title,
		Status: string(progress.Status), Resolution: progress.Resolution, TodoID: string(progress.TodoID),
		TargetConversationID: string(progress.TargetConversationID), SourceItemID: string(progress.SourceItemID), Progress: &progress}
	Enrich(ctx, nil, []db.AssistantConversationTopicRow{topic}, board, p.reader)
	if topic.Progress == nil || topic.Progress.Fingerprint == "" {
		return assistantwire.ConversationTopicProgress{}, false
	}
	current := *topic.Progress
	current.ManagerID = assistantwire.ManagerID(p.manager)
	if current.Fingerprint != row.LatestFingerprint {
		if err := st.RefreshAssistantConversationTopicProgress(ctx, db.AssistantConversationTopicKey{MachineID: row.MachineID,
			LogicalConversationID: row.LogicalConversationID}, row.LatestFingerprint, board, current); err != nil {
			p.logf("briefing: could not refresh conversation topic progress: %v", err)
			return assistantwire.ConversationTopicProgress{}, false
		}
	}
	if current.Fingerprint == row.LastBriefedFingerprint {
		return assistantwire.ConversationTopicProgress{}, false
	}
	return current, true
}

func (p BriefingPort) TopicProgress(ctx context.Context, routineID string) []assistantwire.ConversationTopicProgress {
	if routineID != "morning" && routineID != "evening" || p.space == nil {
		return nil
	}
	space, known := p.space(ctx, routineID)
	if !known {
		return nil
	}
	st := p.store()
	if st == nil {
		return nil
	}
	rows, err := st.AssistantConversationTopicProgressForBriefing(ctx, space, db.AssistantConversationTopicProgressMost)
	if err != nil {
		p.logf("briefing: could not read conversation topic progress: %v", err)
		return nil
	}
	out := make([]assistantwire.ConversationTopicProgress, 0, len(rows))
	for _, row := range rows {
		if progress, ok := p.currentRow(ctx, st, row); ok {
			out = append(out, progress)
		}
	}
	return out
}
