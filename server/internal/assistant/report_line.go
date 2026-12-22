package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reportline"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
)

// A supervised task's report gets a one-sentence line in the user's language for the Progress row (#3181,
// internal/assistant/reportline): written after the report is kept, off the agent's tool call, at most one per task
// per window and none when the owner turned report lines off. A newer report wins: a line is written only while the
// progress is still the report it paraphrases. With no model, an error or an empty answer there is no line and the
// apps show the report's text.

// goReportLine asks for the line of task t's report of kind, said at at (paced by reportline.Lines, each paraphrase in
// the background, counted in supervise.lines). The tool call waits for the setting's read alone, given up after
// reportline.SettingTimeout. text is the report as kept for the supervisor (at most 2000 characters), not the
// progress's one clipped line.
func (s *Service) goReportLine(t Todo, at time.Time, kind, text string) {
	rctx, cancel := s.tasks.turns.judging.Ctx(context.Background())
	defer cancel()
	if rctx.Err() != nil {
		return
	}
	s.supervise.reportLines.Report(rctx, s.store(), t.ID, func() {
		ctx, leave, ok := s.tasks.turns.judging.TrackTimeout(context.Background(), "", reportline.Timeout)
		if !ok {
			return
		}
		s.supervise.lines.Go(func() {
			defer leave()
			if line := roundbind.WithSend(ctx, func(mctx context.Context) string {
				return reportline.Paraphrase(mctx, s.models().PurposeModel(reportline.Purpose), s.hello(ctx).Locale, t.Title, kind, text, s.logf)
			}); line != "" {
				s.setProgressLine(ctx, t.ID, at, line)
			}
		})
	})
}

// setProgressLine writes line as task id's progress line while the progress is still the report said at at; a newer
// report (or none) drops it.
func (s *Service) setProgressLine(ctx context.Context, id string, at time.Time, line string) {
	s.todos.mu.Lock()
	cur := s.todos.todos[id]
	ok := cur != nil && cur.Supervision != nil && cur.Supervision.Progress != nil && cur.Supervision.Progress.At.Equal(at)
	if ok {
		v := cur.Supervision.clone()
		v.Progress.Line = line
		cur.Supervision = v
	}
	s.todos.mu.Unlock()
	if ok {
		s.todosChanged(ctx)
	}
}
