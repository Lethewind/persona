package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// dueSpace is a store with one space: a type "job" with a flow and two dates, start and due, and a type "log" with a
// date but no flow. Each entity is given by title, status and values; the status of a log is ignored.
func dueSpace(t *testing.T, jobs []dueJob) *store.Store {
	t.Helper()
	st := store.Open("")
	err := st.Update(func(b *kernel.Base, _ time.Time) error {
		name := "日程"
		sp, err := b.PutSpace(kernel.SpaceInput{Name: &name})
		if err != nil {
			return err
		}
		if err := sp.PutType(kernel.Type{
			Key: "job", Name: "事项",
			Flow: []kernel.Stage{
				{Name: "待办", Phase: kernel.Todo}, {Name: "进行中", Phase: kernel.Doing},
				{Name: "完成", Phase: kernel.Done}, {Name: "取消", Phase: kernel.Dropped},
			},
			Props: []kernel.Prop{
				{Key: "start", Name: "开始", Kind: kernel.KindDate},
				{Key: "due", Name: "截止", Kind: kernel.KindDate},
			},
		}, testNow); err != nil {
			return err
		}
		if err := sp.PutType(kernel.Type{
			Key: "log", Name: "日志", Props: []kernel.Prop{{Key: "on", Name: "日期", Kind: kernel.KindDate}},
		}, testNow); err != nil {
			return err
		}
		for i, j := range jobs {
			in := kernel.EntityInput{Type: j.typ, Title: &j.title, Values: j.values}
			if j.typ == "" {
				in.Type = "job"
			}
			if j.status != "" {
				in.Status = &j.status
			}
			if _, err := sp.PutEntity(b, in, testNow.Add(time.Duration(i)*time.Second)); err != nil {
				return fmt.Errorf("%s: %w", j.title, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

type dueJob struct {
	typ, title, status string
	values             map[string]any
}

// day is testNow moved by n days, as a date.
func day(n int) string { return testNow.AddDate(0, 0, n).Format(time.DateOnly) }

// concernsOf runs concernsIn over the first space of st, at testNow in the time zone.
func concernsOf(t *testing.T, st *store.Store, loc *time.Location) []concern {
	t.Helper()
	var out []concern
	if err := st.View(func(b *kernel.Base) error {
		sp := b.Spaces[0]
		out = concernsIn(sp, kernel.Open(sp), testNow, loc)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConcernsRule(t *testing.T) {
	st := dueSpace(t, []dueJob{
		{title: "逾期三天", status: "进行中", values: map[string]any{"due": day(-3)}},
		{title: "今天", status: "待办", values: map[string]any{"due": day(0)}},
		{title: "明天", status: "待办", values: map[string]any{"due": day(1)}},
		{title: "第七天", status: "待办", values: map[string]any{"due": day(7)}},
		{title: "第八天", status: "待办", values: map[string]any{"due": day(8)}},
		{title: "已完成", status: "完成", values: map[string]any{"due": day(-1)}},
		{title: "已取消", status: "取消", values: map[string]any{"due": day(-1)}},
		{title: "没有日期", status: "待办"},
		{title: "开始更早", status: "进行中", values: map[string]any{"start": day(-5), "due": day(2)}},
		{title: "都过了", status: "进行中", values: map[string]any{"start": day(-9), "due": day(-4)}},
		{title: "还没开始", status: "待办", values: map[string]any{"start": day(3), "due": day(20)}},
		{typ: "log", title: "日志", values: map[string]any{"on": day(-1)}},
	})
	got := concernsOf(t, st, time.UTC)
	var titles []string
	for _, cn := range got {
		titles = append(titles, fmt.Sprintf("%s/%s/%d", cn.e.Title, cn.prop.Key, cn.left))
	}
	// A passed start gives way to the due date ahead; with both behind, the later one counts; a start ahead counts
	// before a due date further out.
	want := []string{"都过了/due/-4", "逾期三天/due/-3", "今天/due/0", "明天/due/1", "开始更早/due/2", "还没开始/start/3", "第七天/due/7"}
	if strings.Join(titles, " ") != strings.Join(want, " ") {
		t.Fatalf("concerns = %v, want %v", titles, want)
	}
	if !got[0].overdue() || !got[1].overdue() || got[2].overdue() {
		t.Fatalf("overdue flags wrong: %+v %+v", got[0], got[2])
	}
}

func TestConcernsUseTheRequestTimeZone(t *testing.T) {
	// testNow is 09:30 UTC, which is still the day before in a zone ten hours behind: there the due date is
	// tomorrow, in UTC it is today.
	st := dueSpace(t, []dueJob{{title: "跨日", status: "待办", values: map[string]any{"due": day(0)}}})
	if got := concernsOf(t, st, time.UTC); len(got) != 1 || got[0].left != 0 {
		t.Fatalf("UTC concerns = %+v", got)
	}
	if got := concernsOf(t, st, time.FixedZone("-10", -10*3600)); len(got) != 1 || got[0].left != 1 {
		t.Fatalf("-10 concerns = %+v", got)
	}
}

func TestDueText(t *testing.T) {
	for left, want := range map[int]string{-2: "已过 2 天", 0: "今天到期", 1: "明天到期", 5: "还有 5 天"} {
		if got := dueText(left); got != want {
			t.Errorf("dueText(%d) = %q, want %q", left, got, want)
		}
	}
	if b := dueBadge(concern{left: -1}); b.Tone != wire.ToneDanger || b.Color != "" {
		t.Errorf("overdue badge = %+v", b)
	}
	if b := dueBadge(concern{left: 3}); b.Tone != wire.ToneCaution {
		t.Errorf("due-soon badge = %+v", b)
	}
}

func TestOverviewAttentionSection(t *testing.T) {
	var jobs []dueJob
	for i := 0; i < attentionRows+2; i++ {
		jobs = append(jobs, dueJob{title: fmt.Sprintf("事项 %d", i), status: "进行中", values: map[string]any{"due": day(i - 2)}})
	}
	st := dueSpace(t, jobs)
	a := newApp(st)
	for v := 1; v <= 5; v++ {
		view := drawPage(t, a, state{S: firstSpace(t, st)}, v)
		checkLowered(t, fmt.Sprintf("attention v%d", v), view, v)
	}
	view := drawPage(t, a, state{S: firstSpace(t, st)}, 5)
	attn := view.Sections[1]
	if attn.Title != "需要关注" || attn.Footer != "已过期 2 条排在前面，接下来 7 天内到期 5 条。" {
		t.Fatalf("attention title = %q footer = %q", attn.Title, attn.Footer)
	}
	if len(attn.Items) != attentionRows {
		t.Fatalf("attention rows = %d", len(attn.Items))
	}
	first := attn.Items[0]
	if first.Title != "事项 0" || first.Badge == nil || first.Badge.Text != "已过 2 天" || first.Badge.Tone != wire.ToneDanger {
		t.Fatalf("first attention row = %+v %+v", first, first.Badge)
	}
	if first.Subtitle != "事项 · 进行中 · 截止 "+day(-2) {
		t.Fatalf("first attention subtitle = %q", first.Subtitle)
	}
	if first.Action == nil || first.Action.Push == nil || first.Action.Push.UI != PageUI {
		t.Fatalf("attention row does not open the entity: %+v", first.Action)
	}
	if view.Sections[2].Title != "分类" {
		t.Fatalf("types section moved: %q", view.Sections[2].Title)
	}
}

func TestOverviewWithoutConcernsHasNoAttention(t *testing.T) {
	st := dueSpace(t, []dueJob{{title: "很远", status: "待办", values: map[string]any{"due": day(30)}}})
	view := drawPage(t, newApp(st), state{S: firstSpace(t, st)}, 5)
	for _, s := range view.Sections {
		if strings.HasPrefix(s.Title, "需要关注") {
			t.Fatalf("attention section without concerns: %+v", s)
		}
	}
}

func cardOf(t *testing.T, st *store.Store) *wire.View {
	t.Helper()
	card, err := newApp(st).Card(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: CardUI, Placement: "overview_card", Size: "compact", UIVersion: 5, TZ: "UTC",
	}})
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, "card", card, true)
	return card
}

func TestCardPutsConcernsFirst(t *testing.T) {
	// The subscription samples renew in 3, 5, 6 and 345 days; the cancelled one has no date.
	st := storeWith(t, true, "subscription")
	card := cardOf(t, st)
	due := card.Sections[0].Items[0].Stats[2]
	if due.Label != "到期" || due.Value != "3" || due.Tone != wire.ToneCaution || due.Detail != "7 天内" {
		t.Fatalf("due stat = %+v", due)
	}
	sec := card.Sections[1]
	if sec.Title != "需要关注" {
		t.Fatalf("card section = %+v", sec)
	}
	var got []string
	for _, r := range sec.Items[:3] {
		got = append(got, r.Title+"/"+r.Badge.Text)
	}
	if want := "健身房月卡/还有 3 天 背单词课/还有 5 天 视频会员/还有 6 天"; strings.Join(got, " ") != want {
		t.Fatalf("card rows = %q, want %q", strings.Join(got, " "), want)
	}
	if !strings.HasPrefix(sec.Items[0].Subtitle, "订阅与账单 · 订阅 · 待取消 · 下次续费 ") {
		t.Fatalf("card concern subtitle = %q", sec.Items[0].Subtitle)
	}
	// The cloud drive is in use but renews in 345 days: it fills the rest as an entry in progress, listed once.
	if len(sec.Items) != 4 || sec.Items[3].Title != "云盘 200G" {
		t.Fatalf("card rows = %+v", sec.Items)
	}
}

func TestCardOverdueIsDanger(t *testing.T) {
	st := dueSpace(t, []dueJob{
		{title: "早该做了", status: "进行中", values: map[string]any{"due": day(-1)}},
		{title: "快了", status: "待办", values: map[string]any{"due": day(2)}},
	})
	card := cardOf(t, st)
	if due := card.Sections[0].Items[0].Stats[2]; due.Value != "2" || due.Tone != wire.ToneDanger || due.Detail != "已过期 1" {
		t.Fatalf("due stat = %+v", due)
	}
	rows := card.Sections[1].Items
	if len(rows) != 2 || rows[0].Title != "早该做了" || rows[0].Badge.Tone != wire.ToneDanger || rows[1].Badge.Tone != wire.ToneCaution {
		t.Fatalf("card rows = %+v", rows)
	}
}

func TestCardWithoutConcernsListsInProgress(t *testing.T) {
	st := dueSpace(t, []dueJob{{title: "在做", status: "进行中"}})
	card := cardOf(t, st)
	if due := card.Sections[0].Items[0].Stats[2]; due.Value != "0" || due.Tone != "" {
		t.Fatalf("due stat = %+v", due)
	}
	if sec := card.Sections[1]; sec.Title != "正在进行" || len(sec.Items) != 1 || sec.Items[0].Title != "在做" {
		t.Fatalf("card section = %+v", sec)
	}
}
