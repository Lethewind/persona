package decisionbrief

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSubstantiveBrief(t *testing.T) {
	for _, bad := range []string{"", "   ", "---", "?!", "N/A", "TBD", "placeholder"} {
		if err := Check("none", bad, "Ship"); err == nil || !strings.Contains(err.Error(), "new_context") {
			t.Errorf("context %q: %v", bad, err)
		}
		if err := Check("none", "Tests passed", bad); err == nil || !strings.Contains(err.Error(), "recommend") {
			t.Errorf("recommendation %q: %v", bad, err)
		}
	}
	for _, prior := range []string{"none", "Not previously discussed", "Wait until Friday"} {
		if err := Check(prior, "Tests passed", "Ship"); err != nil {
			t.Error(err)
		}
	}
	for _, prior := range []string{"-", "N/A", "tests PASSED!"} {
		if err := Check(prior, "Tests passed", "Ship"); err == nil {
			t.Errorf("accepted %q", prior)
		}
	}
	for _, action := range []string{"personal_unlock", "login", "second_factor", "experience_check", "spending"} {
		if err := CheckAskUser([]byte("{}"), "", action); err != nil {
			t.Error(err)
		}
	}
	if err := CheckAskUser([]byte("{}"), "internal", ""); err != nil {
		t.Error(err)
	}
}

const ask = `{"prior_decision":"none","new_context":"Tests passed","questions":[{"question":"Ship now?","recommend":"Ship","options":[{"label":"Ship"},{"label":"Wait"}]}]}`

func TestContentAcrossTools(t *testing.T) {
	for _, bad := range []string{"Ship NOW!", "none", "..."} {
		raw := strings.Replace(ask, "Tests passed", bad, 1)
		if err := CheckAskUser([]byte(raw), "owner", ""); err == nil || !strings.Contains(err.Error(), "new_context") {
			t.Errorf("%s: %v", raw, err)
		}
		if missing := (Policy{}).Review("none", bad, "Ship", "Ship now?", "", nil); len(missing) == 0 {
			t.Error(bad)
		}
	}
	if missing := (Policy{}).Review("none", "Tests passed", "Ship", "Ship now?", "-", nil); len(missing) == 0 {
		t.Fatal("placeholder reason")
	}
	if missing := (Policy{}).Review("none", "Tests passed", "Ship", "Ship now?", "", nil); len(missing) != 0 {
		t.Fatal(missing)
	}
}

func TestSharedAdmission(t *testing.T) {
	ix := proto.Interaction{ToolName: "ask_user", TodoID: "task", ToolInput: json.RawMessage(ask)}
	first := AskIntent(ix)
	options := []assistantwire.TodoDecisionOption{{Label: "Wait"}, {Label: "Ship"}}
	review := ReviewIntent("task", "SHIP now!", "tests PASSED.", options)
	if first != review || first.Key() == "" {
		t.Fatal("different fingerprints")
	}
	changed := ReviewIntent("task", "Ship now", "Tests failed", options)
	now := time.Unix(100, 0)
	var b Book
	b.Restore("pending", first)
	if err := b.Reserve("second", changed, now); err == nil {
		t.Fatal("replaced pending")
	}
	b.End("pending", false, now)
	if err := b.Reserve("second", review, now); err == nil {
		t.Fatal("repeated answer")
	}
	if err := b.Reserve("new", changed, now); err != nil {
		t.Fatal(err)
	}
	b.End("new", true, now)
	if err := b.Reserve("again", changed, now); err != nil {
		t.Fatal(err)
	}
	if err := b.Reserve("other", ReviewIntent("other", "Ship now", "Tests passed", options), now); err != nil {
		t.Fatal(err)
	}
	b.End("again", false, now)
	if err := b.Reserve("later", changed, now.Add(cooldown)); err != nil {
		t.Fatal(err)
	}
}

func TestReviewHistory(t *testing.T) {
	now := time.Unix(10000, 0)
	i := ReviewIntent("task", "Ship?", "Tests passed", nil)
	for _, tc := range []struct {
		key              string
		closed           time.Time
		withdrawn, block bool
	}{
		{"", time.Time{}, false, false},
		{i.Key(), time.Time{}, false, true},
		{i.Key(), now, false, true},
		{i.Key(), now.Add(-cooldown), false, false},
		{i.Key(), now, true, false},
		{ReviewIntent("task", "Ship?", "Tests failed", nil).Key(), now, false, false},
	} {
		err := i.History(1, true, now, func(int) Round {
			return ReviewRound(tc.key, now.Add(-time.Hour), tc.closed, time.Time{}, time.Time{}, "", !tc.withdrawn, tc.withdrawn)
		})
		if (err != nil) != tc.block {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestOwnerCardVocabulary(t *testing.T) {
	check := func(prior, changed, label, title string, want string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"prior_decision": prior, "new_context": changed, "questions": []map[string]any{
			{"question": title, "recommend": label, "options": []map[string]string{{"label": label}, {"label": "Other"}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		opts := []assistantwire.TodoDecisionOption{{Label: label, LeadsTo: label}}
		for _, err := range []error{CheckAskUser(raw, "owner", ""), refuse(Policy{}.Review(prior, changed, label, title, "", opts))} {
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("%s: want %q, got %v", raw, want, err)
			}
		}
	}
	for _, label := range []string{"No change", "No changes", "None", "Nothing", "Same as before", "Unknown"} {
		check("none", "Tests passed", label, "Which option?", "")
		check("none", label, "Proceed", "Which option?", "new_context")
	}
	for _, prior := range []string{"无", "未讨论过", "无此前决定", "用户原话要求"} { // i18n-ignore: prior decision fixtures
		check(prior, "新增实测读数变化", "选方案一", "如何选择？", "") // i18n-ignore: short decision fixture
	}
	for _, word := range []string{"无", "无变化", "没有变化", "同前", "同上", "未知"} { // i18n-ignore: unchanged context fixtures
		check("none", word, "Proceed", "Which option?", "new_context")
	}
	for _, word := range []string{"暂无", "待定", "不适用", "待补充", "略"} { // i18n-ignore: placeholder fixtures
		check("none", word, "Proceed", "Which option?", "new_context")
		check("none", "Tests passed", word, "Which option?", "recommend")
		check(word, "Tests passed", "Proceed", "Which option?", "prior_decision")
	}
}

func TestOwnerCardFindings(t *testing.T) {
	for _, title := range []string{"", "   ", "---", "TBD", "待定"} { // i18n-ignore: placeholder fixture
		raw := strings.Replace(ask, "Ship now?", title, 1)
		if err := CheckAskUser([]byte(raw), "owner", ""); err == nil || !strings.Contains(err.Error(), "questions[0].question") {
			t.Errorf("%q: %v", title, err)
		}
	}
	malformed := strings.Replace(ask, `"none"`, "42", 1)
	if err := CheckAskUser([]byte(malformed), "owner", ""); err == nil || strings.Contains(err.Error(), "askUserWire") || !strings.Contains(err.Error(), "prior_decision") {
		t.Fatal(err)
	}
	repeated := strings.NewReplacer("none", "Ship now", "Tests passed", "Ship now").Replace(ask)
	if err := CheckAskUser([]byte(repeated), "owner", ""); err == nil || strings.Count(err.Error(), "new_context") != 1 {
		t.Fatal(err)
	}
}

func TestOwnerCardHistoryTransitions(t *testing.T) {
	now := time.Unix(100000, 0)
	i := ReviewIntent("task", "Release?", "Tests passed", nil)
	check := func(want string, rounds ...Round) {
		t.Helper()
		err := i.History(len(rounds), true, now, func(j int) Round { return rounds[j] })
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%+v: want %q, got %v", rounds, want, err)
		}
	}
	var zero time.Time
	check("", ReviewRound(i.Key(), now, zero, now, zero, "", true, false))
	check("", ReviewRound(i.Key(), now, zero, zero, now, "", true, false))
	check("pending", ReviewRound(i.Key(), now, now, zero, now, "explain_first", true, false))
	first := ReviewRound(i.Key(), now, now, zero, zero, "", true, false)
	other := ReviewRound(ReviewIntent("task", "Wait?", "Tests passed", nil).Key(), now, zero, zero, zero, "", true, false)
	withdrawal := ReviewRound("", now, zero, zero, zero, "", false, true)
	check("", first, withdrawal)
	check("recently closed", first, other, withdrawal)
}

func TestOwnerCardClosedLimit(t *testing.T) {
	now := time.Unix(100000, 0)
	var b Book
	i := ReviewIntent("task", "Release?", "Tests passed", nil)
	b.Restore("pending", i)
	for n := 0; n <= closedLimit; n++ {
		id := fmt.Sprintf("closed-%04d", n)
		b.Restore(id, i)
		b.End(id, false, now)
	}
	if len(b.cards) != closedLimit+1 || b.cards["pending"].intent != i || b.cards["closed-0000"].intent == i {
		t.Fatal("wrong eviction order")
	}
	b.End("pending", false, now.Add(cooldown))
	if len(b.cards) != 1 || b.cards["pending"].closed.IsZero() {
		t.Fatal("expired entries retained")
	}
}

// A repeat in the same round is held back. The same decision in the task's next rework round, or in a raiser's next
// round (a scheduled check's no-progress streak), is new once the earlier card closed; a pending card still holds its
// matter in every round.
func TestOwnerCardRounds(t *testing.T) {
	now := time.Unix(100000, 0)
	ctx := context.Background()
	base := ReviewIntent("task", "Release?", "Tests passed", nil)
	first, next := base.In(ctx, 1), base.In(ctx, 2)
	streak := func(run string) Intent { return base.In(WithRound(ctx, run), 1) }
	if base.In(ctx, 0) != base || base.In(WithRound(ctx, ""), 0) != base || first != base.In(ctx, 1) ||
		first.matter != next.matter || first.Key() == next.Key() || streak("run-a").Key() == first.Key() {
		t.Fatal("round identity")
	}
	check := func(i, earlier Intent, closed time.Time, pending bool, want string) {
		t.Helper()
		err := i.History(1, pending, now, func(int) Round {
			return ReviewRound(earlier.Key(), now.Add(-time.Minute), closed, time.Time{}, time.Time{}, "", true, false)
		})
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	check(first, first, now, false, "recently closed")
	check(next, first, now, false, "")
	check(next, first, time.Time{}, true, "already pending")
	check(streak("run-a"), streak("run-a"), now, false, "recently closed")
	check(streak("run-b"), streak("run-a"), now, false, "")

	var b Book
	if err := b.Reserve("first", first, now); err != nil {
		t.Fatal(err)
	}
	if err := b.Reserve("again", first, now); err == nil || !strings.Contains(err.Error(), "already pending") {
		t.Fatalf("pending repeat: %v", err)
	}
	if err := b.Reserve("next", next, now); err == nil || !strings.Contains(err.Error(), "already pending") {
		t.Fatalf("pending card in an earlier round: %v", err)
	}
	b.End("first", false, now)
	if err := b.Reserve("again", first, now); err == nil || !strings.Contains(err.Error(), "recently closed") {
		t.Fatalf("closed repeat: %v", err)
	}
	if err := b.Reserve("next", next, now); err != nil {
		t.Fatal(err)
	}
}
