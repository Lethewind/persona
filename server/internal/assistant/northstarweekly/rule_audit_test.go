package northstarweekly

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestWeeklyRuleAuditReadout(t *testing.T) {
	store := platformtest.NewBase(t).MemStore()
	now := time.Date(2026, 3, 30, 12, 0, 0, 0, time.UTC)
	in, err := NewInput(time.UTC, "", now).Calendar()
	if err != nil {
		t.Fatal(err)
	}
	r := Report{weeks: in.Weeks(), rows: []Row{{id: "existing"}}}
	add := func() {
		h, err := rulebooks.ReadAudits(t.Context(), store, now)
		if err != nil {
			t.Fatal(err)
		}
		r.addRuleAudits(h)
	}
	add()
	if len(r.Rows()) != 1 {
		t.Fatal("empty report changed")
	}
	at := r.weeks[3].since.Unix()
	store.SetRaw("assistant.rulebook_audits", []byte(fmt.Sprintf(`{"samples":[
		{"at":%d,"message":"previous","verdict":"compliant"},
		{"at":%d,"message":"first","verdict":"violation","findings":[{"rule_id":"format","summary":"Extra fields."}]},
		{"at":%d,"message":"second","verdict":"violation","findings":[{"rule_id":"format","summary":"Missing heading."}]}]}`, at-1, at, at+1)))
	add()
	if len(r.Rows()) != 2 || r.Rows()[1].ID() != "rule_violations" {
		t.Fatal(r.Rows())
	}
	cells := r.Rows()[1].Cells()
	if cells[0] != nil || cells[1] != nil || cells[2].(*assistantwire.RuleAuditSummary).Compliant != 1 {
		t.Fatal(cells)
	}
	s := cells[3].(*assistantwire.RuleAuditSummary)
	if s.Violations != 2 || len(s.TopRepeated) != 1 || s.TopRepeated[0].Count != 2 || s.Examples[0].Summary != "Missing heading." {
		t.Fatal(s)
	}
}

type weeklyFixture struct {
	*platformtest.MemStore
	reads int
}

func (w *weeklyFixture) Setting(ctx context.Context, key string, out any) (bool, error) {
	w.reads++
	return w.MemStore.Setting(ctx, key, out)
}

func (*weeklyFixture) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return nil, nil
}

func TestBuildPreservesStandardRowsWithCorruptAuditHistory(t *testing.T) {
	store := &weeklyFixture{MemStore: platformtest.NewBase(t).MemStore()}
	in, err := NewInput(time.UTC, "", time.Now()).Calendar()
	if err != nil {
		t.Fatal(err)
	}
	want, err := Build(t.Context(), store, in, nil)
	if err != nil || len(want.Rows()) != 8 {
		t.Fatal(want, err)
	}
	store.SetRaw("assistant.rulebook_audits", []byte("{"))
	got, err := Build(t.Context(), store, in, nil)
	if err != nil || store.reads != 2 || !reflect.DeepEqual(got.Rows(), want.Rows()) {
		t.Fatal(got, err, store.reads)
	}
}
