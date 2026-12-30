package book

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestReviewedRowKeepsRunAndCoverage(t *testing.T) {
	task := Todo{StateRevision: 4, CoveredBy: "prior", ExternalRun: &assistantwire.TodoExternalRun{RunID: "run"}}
	row := task.ReviewedRow("")
	if row.StateRevision != 5 || row.CoveredBy != "prior" || row.ExternalRun == nil || row.ExternalRun == task.ExternalRun || row.ExternalRun.RunID != "run" {
		t.Fatal("review lost revision, run or coverage")
	}
}

func TestReviewedRowRevision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rev := rapid.Int64Range(0, 1<<60).Draw(rt, "revision")
		covered := rapid.SampledFrom([]string{"", "target"}).Draw(rt, "coverage")
		task := Todo{StateRevision: rev, CoveredBy: "prior"}
		row := task.ReviewedRow(covered)
		want := "prior"
		if covered != "" {
			want = covered
		}
		if task.StateRevision != rev || row.StateRevision != rev+1 || row.CoveredBy != want {
			rt.Fatalf("unexpected review row %+v", row)
		}
	})
}
