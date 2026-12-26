package agentdelivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

func decisionView(r db.TodoDecisionRow) prompts.TodoDecision {
	return prompts.TodoDecision{Question: prompts.ContextItem(r.Question), Choice: prompts.ContextItem(r.Choice),
		Reason: prompts.ContextItem(r.Reason), When: r.CreatedAt.UTC().Format("01-02 15:04"), Source: r.Source}
}

func TestDecisionHistoryKeepsUserDecisions(t *testing.T) {
	rows := []db.TodoDecisionRow{
		{ID: "c", Source: db.DecisionThread, Question: "Thread reply"},
		{ID: "b", Source: db.DecisionCard, Question: "Card answer"},
		{ID: "a", Source: db.DecisionManual, Question: "Manual choice"},
	}
	for i := 1; i <= 65; i++ {
		rows = append(rows, db.TodoDecisionRow{Source: db.DecisionAgent, Question: fmt.Sprintf("note-%02d", i), CreatedAt: time.Unix(int64(i), 0)})
	}
	h := ReadDecisionHistory(t.Context(), []string{"task"}, func(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
		return rows, nil
	}, t.Logf)
	got := h.Render("English", "Review", decisionView)
	for _, want := range []string{"1. Manual choice", "2. Card answer", "3. Thread reply", "4. note-09", "60. note-65", "Decisions omitted: 8 (user decisions: 0)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(got, "note-") != 57 || strings.Index(got, "Decisions omitted") < strings.Index(got, "note-65") {
		t.Fatal("wrong retained notes or missing footer")
	}
}

func TestDecisionHistoryUserOverflow(t *testing.T) {
	var rows []db.TodoDecisionRow
	for i := range 62 {
		rows = append(rows, db.TodoDecisionRow{Source: db.DecisionManual, Question: fmt.Sprintf("user-%02d", i), CreatedAt: time.Unix(int64(i), 0)})
	}
	for _, source := range []string{db.DecisionAgent, db.DecisionReported, db.DecisionOutcome} {
		rows = append(rows, db.TodoDecisionRow{Source: source, Question: "other", CreatedAt: time.Unix(100, 0)})
	}
	got := DecisionHistory{rows: rows}.Render("English", "", decisionView)
	if !strings.Contains(got, "1. user-02") || !strings.Contains(got, "60. user-61") || strings.Contains(got, "other") ||
		!strings.Contains(got, "Decisions omitted: 5 (user decisions: 2)") {
		t.Fatalf("wrong user window or counts: %s", got)
	}
}

func TestDecisionHistoryByteLimit(t *testing.T) {
	large := strings.Repeat("界", 3800)
	h := DecisionHistory{rows: []db.TodoDecisionRow{
		{Source: db.DecisionManual, Question: "Older", Choice: large, Reason: large},
		{Source: db.DecisionAgent, Question: "Small"},
		{Source: db.DecisionCard, Question: "Latest", Choice: large, Reason: large},
		{Source: db.DecisionOutcome, Question: "Large", Choice: large},
	}}
	got := h.Render("English", "", decisionView)
	if len(got) > 32*1024 || !utf8.ValidString(got) || strings.Contains(got, "Older") || strings.Contains(got, "Large") ||
		!strings.Contains(got, "1. Small") || !strings.Contains(got, "2. Latest") || !strings.Contains(got, "Decisions omitted: 2 (user decisions: 1)") {
		t.Fatalf("wrong byte-limited selection (%d bytes)", len(got))
	}
}

func TestDecisionHistoryCountsEscapedTextAndNotices(t *testing.T) {
	// Indenting continuation lines takes the first decision over budget on its own.
	multiline := strings.Repeat("x\n", 1800)
	h := DecisionHistory{readFailed: true, rows: []db.TodoDecisionRow{
		{Source: db.DecisionThread, Question: multiline, Choice: multiline, Reason: multiline},
		{Source: db.DecisionAgent, Question: "Other task", Choice: "Available"},
	}}
	got := h.Render(i18n.Ja.Name(), "Review", decisionView)
	if len(got) > 32*1024 || !strings.Contains(got, "1. Other task") || !strings.Contains(got, "1 件を省略") ||
		!strings.Contains(got, "ユーザーの決定は 1 件") || !strings.Contains(got, "決定履歴を読み込めませんでした") {
		t.Fatalf("missing decision or notices after escaping (%d bytes)", len(got))
	}
}

func TestDecisionHistoryReadFailure(t *testing.T) {
	read := func(_ context.Context, id string, all bool) ([]db.TodoDecisionRow, error) {
		if all {
			t.Fatal("requested superseded decisions")
		}
		switch id {
		case "failed":
			return nil, errors.New("storage details")
		case "current":
			return []db.TodoDecisionRow{{Source: db.DecisionManual, Question: "Boundary", Choice: "Keep offline"}}, nil
		}
		return nil, nil
	}
	render := func(ids ...string) string {
		h := ReadDecisionHistory(t.Context(), ids, read, t.Logf)
		if h.Empty() {
			return ""
		}
		return h.Render("", "Review", decisionView)
	}
	if got := render("empty"); got != "" {
		t.Errorf("unexpected context for an empty history: %q", got)
	}
	partial := render("failed", "current")
	for _, got := range []string{render("failed"), partial} {
		if strings.Count(got, "历史决定读取失败，请核实") != 1 || strings.Contains(got, "storage details") {
			t.Errorf("missing or unsafe read warning: %q", got)
		}
	}
	if !strings.Contains(partial, "Keep offline") {
		t.Errorf("lost the successful read: %q", partial)
	}
	if got := render("current"); got != prompts.RenderTodoDecisions(prompts.TodoDecisions{Title: "Review",
		Decisions: []prompts.TodoDecision{{N: 1, Question: "Boundary", Choice: "Keep offline", When: "01-01 00:00", Source: db.DecisionManual}}}) {
		t.Errorf("small history changed: %q", got)
	}
}
