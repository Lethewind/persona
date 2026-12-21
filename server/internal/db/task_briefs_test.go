package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

// A brief is written once and never rewritten; only its state changes. To-dos link to it once, and the links go with
// their to-dos.
func TestTaskBriefs(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, id := range []string{"tb1", "tb2"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "fix the login crash", CreatedAt: now, UpdatedAt: now, Origin: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	made, err := d.CreateTaskBrief(ctx, TaskBriefRow{ID: "brief_t1", Brief: json.RawMessage(`{"goal":"fix the login crash"}`), CreatedAt: now, UpdatedAt: now})
	if err != nil || !made {
		t.Fatalf("create = %v, %v", made, err)
	}
	made, err = d.CreateTaskBrief(ctx, TaskBriefRow{ID: "brief_t1", Brief: json.RawMessage(`{"goal":"something else"}`), CreatedAt: now, UpdatedAt: now})
	if err != nil || made {
		t.Fatalf("a second create must leave the brief as it is: %v, %v", made, err)
	}
	if ok, err := d.PutTaskBriefState(ctx, "brief_t1", json.RawMessage(`{"log":[{"kind":"scope"}]}`), now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("state = %v, %v", ok, err)
	}
	if ok, err := d.PutTaskBriefState(ctx, "brief_none", json.RawMessage(`{}`), now); err != nil || ok {
		t.Fatalf("state of a missing brief = %v, %v", ok, err)
	}
	if ok, err := d.LinkTaskBriefTodo(ctx, TaskBriefTodoRow{TodoID: "tb1", BriefID: "brief_t1", LinkedAt: now}); err != nil || !ok {
		t.Fatalf("link = %v, %v", ok, err)
	}
	if ok, err := d.LinkTaskBriefTodo(ctx, TaskBriefTodoRow{TodoID: "tb2", BriefID: "brief_t1", Continues: "tb1", Reason: "the first agent's computer went offline", LinkedAt: now.Add(time.Second)}); err != nil || !ok {
		t.Fatalf("link of the take-over = %v, %v", ok, err)
	}
	if ok, err := d.LinkTaskBriefTodo(ctx, TaskBriefTodoRow{TodoID: "tb2", BriefID: "brief_t1", LinkedAt: now}); err != nil || ok {
		t.Fatalf("a to-do links once: %v, %v", ok, err)
	}
	if _, err := d.LinkTaskBriefTodo(ctx, TaskBriefTodoRow{TodoID: "tb_gone", BriefID: "brief_t1", LinkedAt: now}); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing to-do: %v", err)
	}
	briefs, links, err := d.ListTaskBriefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got *TaskBriefRow
	for i := range briefs {
		if briefs[i].ID == "brief_t1" {
			got = &briefs[i]
		}
	}
	var brief struct{ Goal string }
	if got == nil || json.Unmarshal(got.Brief, &brief) != nil || brief.Goal != "fix the login crash" || !got.CreatedAt.Equal(now) ||
		!got.UpdatedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("brief = %+v", got)
	}
	var state struct{ Log []struct{ Kind string } }
	if json.Unmarshal(got.State, &state) != nil || len(state.Log) != 1 || state.Log[0].Kind != "scope" {
		t.Fatalf("state = %s", got.State)
	}
	var mine []TaskBriefTodoRow
	for _, l := range links {
		if l.BriefID == "brief_t1" {
			mine = append(mine, l)
		}
	}
	if len(mine) != 2 || mine[0].TodoID != "tb1" || mine[1].TodoID != "tb2" || mine[1].Continues != "tb1" || mine[1].Reason == "" {
		t.Fatalf("links = %+v", mine)
	}
	if err := d.DeleteTodo(ctx, "tb2"); err != nil {
		t.Fatal(err)
	}
	_, links, _ = d.ListTaskBriefs(ctx)
	for _, l := range links {
		if l.TodoID == "tb2" {
			t.Fatalf("the link stayed after its to-do went: %+v", l)
		}
	}
}

func TestTaskBriefWindowAndHistory(t *testing.T) {
	d, ctx := open(t), t.Context()
	cut := time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)
	old := cut.Add(-time.Hour)
	raw := json.RawMessage(`{"goal":"Publish notes","conversation":"root","request":{"conversation":"owner","via":["relay"]},"done_when":["published"],"work_mode":"execute","completion_mode":"ready"}`)
	state := json.RawMessage(`{"log":[{"kind":"scope","work_mode":"research","by":"review","approval":{"conversation":"owner","via":["approver"]}},{"kind":"scope","completion_mode":"verified"},{"kind":"estimate","work_mode":"execute"}],"result":{"verdict":"accepted"}}`)
	for _, id := range []string{"open", "closed", "updated", "shared", "cold", "unlinked"} {
		updated := old
		if id == "updated" {
			updated = cut
		}
		if ok, err := d.CreateTaskBrief(ctx, TaskBriefRow{ID: id, Brief: raw, State: state, CreatedAt: old, UpdatedAt: updated}); err != nil || !ok {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	for todo, done := range map[string]*time.Time{"open": nil, "closed": &cut, "updated": &old, "shared": &old, "successor": nil, "cold": &old} {
		if err := d.CreateTodo(ctx, TodoRow{ID: todo, Title: "Publish notes", Origin: "root", CreatedAt: old, UpdatedAt: old, DoneAt: done}); err != nil {
			t.Fatal(err)
		}
		link := TaskBriefTodoRow{TodoID: todo, BriefID: todo, LinkedAt: old}
		if todo == "successor" {
			link.BriefID, link.Continues, link.LinkedAt = "shared", "shared", cut
		}
		if ok, err := d.LinkTaskBriefTodo(ctx, link); err != nil || !ok {
			t.Fatalf("link %s: %v", todo, err)
		}
	}
	hot, cold, links, err := d.TaskBriefWindow(ctx, cut)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range hot {
		ids = append(ids, row.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"closed", "open", "shared", "updated"}) || len(cold) != 2 || len(links) != 6 || links[5].Continues != "shared" {
		t.Fatalf("window: hot %v, cold %v, links %v", ids, cold, links)
	}
	for _, id := range []string{"cold", "unlinked"} {
		h := cold[id]
		if !h.HasCriteria || h.WorkMode != "research" || h.CompletionMode != "verified" || !slices.Equal(h.Conversations, []string{"approver", "owner", "relay", "review", "root"}) {
			t.Fatalf("header %s: %+v", id, h)
		}
	}
	all, _, err := d.ListTaskBriefs(ctx)
	if err != nil || len(all) != 6 {
		t.Fatalf("full list: %d, %v", len(all), err)
	}
	rows, err := d.TaskBriefsByID(ctx, []string{"cold", "missing"})
	if err != nil || len(rows) != 1 || rows[0].ID != "cold" {
		t.Fatalf("lookup: %+v, %v", rows, err)
	}
	for _, r := range all {
		if r.ID == "cold" && (string(rows[0].Brief) != string(r.Brief) || string(rows[0].State) != string(r.State)) {
			t.Fatal("history lost detail")
		}
	}
}
