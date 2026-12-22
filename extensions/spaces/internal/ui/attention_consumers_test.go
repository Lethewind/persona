package ui

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// The space page and the Overview card read the same jobs. The card must merge
// dates across spaces before filling its remaining slots with work in progress.
func TestAttentionOnSpacePageAndOverviewCard(t *testing.T) {
	st := dueSpace(t, []dueJob{
		{title: "Plan", status: "待办", values: map[string]any{"start": day(7), "due": day(9)}},
		{title: "Pack", status: "进行中", values: map[string]any{"start": day(-5), "due": day(0)}},
		{title: "Book", status: "待办", values: map[string]any{"due": day(-2)}},
		{title: "Closed", status: "完成", values: map[string]any{"due": day(-3)}},
		{title: "Later", status: "进行中", values: map[string]any{"due": day(8)}},
	})
	if err := st.Update(func(b *kernel.Base, _ time.Time) error {
		name, title := "Garden", "Water"
		other, err := b.PutSpace(kernel.SpaceInput{Name: &name})
		if err != nil {
			return err
		}
		if err := other.PutType(*b.Spaces[0].Types[0], testNow); err != nil {
			return err
		}
		_, err = other.PutEntity(b, kernel.EntityInput{
			Type: "job", Title: &title, Values: map[string]any{"due": day(-1)},
		}, testNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	page := drawPage(t, newApp(st), state{S: firstSpace(t, st)}, 5)
	card := cardOf(t, st)
	if len(card.Sections) < 2 || len(page.Sections) < 2 ||
		card.Sections[1].Title != "需要关注" || page.Sections[1].Title != "需要关注" {
		t.Fatal("expected attention on both surfaces")
	}
	local, all := page.Sections[1].Items, card.Sections[1].Items
	if len(local) != 3 || len(all) != 5 || all[1].Title != "Water" {
		t.Fatalf("space rows = %+v, card rows = %+v", local, all)
	}
	for i, want := range []struct {
		cardIndex              int
		title, subtitle, badge string
	}{
		{0, "Book", "事项 · 待办 · 截止 " + day(-2), "已过 2 天"},
		{2, "Pack", "事项 · 进行中 · 截止 " + day(0), "今天到期"},
		{3, "Plan", "事项 · 待办 · 开始 " + day(7), "还有 7 天"},
	} {
		p, c := local[i], all[want.cardIndex]
		if p.Title != want.title || p.Subtitle != want.subtitle || p.Badge == nil || p.Badge.Text != want.badge {
			t.Fatalf("space row %d = %+v, want %+v", i, p, want)
		}
		if c.Title != p.Title || c.Subtitle != "日程 · "+p.Subtitle ||
			c.Badge == nil || c.Badge.Text != p.Badge.Text || c.Badge.Tone != p.Badge.Tone {
			t.Fatalf("card row %d = %+v, space row = %+v", want.cardIndex, c, p)
		}
		if p.Action == nil || p.Action.Push == nil || c.Action == nil || c.Action.Push == nil ||
			p.Action.Push.State == "" || *p.Action.Push != *c.Action.Push {
			t.Fatalf("rows for %s should open the same entity", want.title)
		}
	}
	// A job due in eight days can fill a spare slot, with its status instead of a due badge.
	if last := all[4]; last.Title != "Later" || last.Badge == nil || last.Badge.Text != "进行中" {
		t.Fatalf("in-progress row = %+v", last)
	}
	if due := card.Sections[0].Items[0].Stats[2]; due.Value != "4" || due.Detail != "已过期 2" {
		t.Fatalf("due stat = %+v", due)
	}
}
