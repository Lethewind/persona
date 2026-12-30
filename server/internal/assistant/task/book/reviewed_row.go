package book

import (
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/db"
)

// ReviewedRow carries forward the plan and increments its revision before
// the caller applies the review's completion fields.
func (t *Todo) ReviewedRow(coveredBy string) db.TodoRow {
	row := db.TodoRow{
		ID: t.ID, Title: t.Title, Notes: t.Notes, CreatedAt: t.CreatedAt, Origin: t.Origin, PlanID: t.PlanID,
		ReopenedAt: t.ReopenedAt, ExternalRun: freshness.CloneExternalRun(t.ExternalRun),
	}
	t.KeepPlan(&row)
	row.StateRevision++
	if coveredBy != "" {
		row.CoveredBy = coveredBy
	}
	return row
}
