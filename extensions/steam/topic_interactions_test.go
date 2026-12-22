package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func topicActionID(t *testing.T, view wire.View, key string) string {
	t.Helper()
	item := findComponentByKey(view, key)
	if item == nil || item.Action == nil || item.Action.ID == "" {
		t.Fatalf("missing action on %s", key)
	}
	return item.Action.ID
}

func TestGuideRenderNeverCommitsProgress(t *testing.T) {
	for _, version := range []int{12, 14, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			dir := t.TempDir()
			server := newFakeSteam(t, time.Second)
			steam := &app{}
			now, advance := syntheticClock()
			host := startCacheHost(t, steam, server.http, server.key, dir, `{}`, now)
			other := NewGameTopicStore(dir)
			_, err := other.Upsert(exampleTopicUpdate(firstApp), now())
			requireStoreOK(t, err)
			nav := dslNav(version, "en")
			opened := actionResult(t, host, nav, wire.View{}, openTopicPrefix+appIDText(firstApp), nil)
			first, err := other.Get(firstApp, "")
			requireStoreOK(t, err)
			if first.LastSectionID != "waits" || !first.LastReadAt.Equal(now()) {
				t.Error("open must commit the resume point before the pushed view renders")
			}
			render := func(state string) wire.View {
				t.Helper()
				nav.State = state
				view, err := steam.render(t.Context(), &ext.UIRequest{UIParams: nav})
				requireStoreOK(t, err)
				requireStoreOK(t, checkDSLVersion(*view, version))
				return *view
			}
			old := render(opened.Push.State)
			advance(time.Minute)
			detailActionView(t, steam, nav, old, topicActionID(t, old, "topic-sec-pick-1"), nil)
			readAt := now()
			advance(time.Minute)
			for _, state := range []string{old.State, opened.Push.State} {
				render(state)
			}
			detailActionView(t, steam, nav, old, "refresh", nil)
			detailActionView(t, steam, nav, old, topicPinAction, nil)
			saved, err := other.Get(firstApp, "")
			requireStoreOK(t, err)
			if !saved.Pinned || saved.LastSectionID != "rules" || !saved.LastReadAt.Equal(readAt) {
				t.Fatalf("passive view replaced another reader's progress: %q at %v", saved.LastSectionID, saved.LastReadAt)
			}
		})
	}
}

func TestTopicActionsSurviveConcurrentReorder(t *testing.T) {
	dir := t.TempDir()
	server := newFakeSteam(t, time.Second)
	steam := &app{}
	host := startCacheHost(t, steam, server.http, server.key, dir, `{}`, time.Now)
	other := NewGameTopicStore(dir)
	update := exampleTopicUpdate(firstApp)
	update.Replace = true
	update.Sections[1].ID = "1"
	update.Drills[0].ID = strings.Repeat("题:", 32)
	update.Drills = append(update.Drills, TopicDrill{ID: "second", Title: "Second", Prompt: "Another question", Choices: []string{"A", "B"}, AnswerIndex: 1})
	save := func() {
		t.Helper()
		_, err := other.Upsert(update, time.Now())
		requireStoreOK(t, err)
	}
	save()
	nav := dslNav(14, "en")
	guide := detailActionView(t, steam, nav, wire.View{}, openTopicPrefix+appIDText(firstApp), nil)
	chapter := topicActionID(t, guide, "topic-sec-pick-1")
	drills := act(t, host, nav, guide, topicViewAction, map[string]string{topicViewField: topicViewDrills})
	answer := topicActionID(t, drills, "topic-drill-choice-0")
	next := topicActionID(t, drills, "topic-drill-next")
	selectSecond := topicActionID(t, drills, "topic-drill-list-1")
	slices.Reverse(update.Sections)
	slices.Reverse(update.Drills)
	save()
	selected := act(t, host, nav, guide, chapter, nil)
	contains(t, findComponentByKey(selected, "topic-section-md-"+appIDText(firstApp)).Text, "yaku")
	for _, action := range []string{next, selectSecond} {
		second := act(t, host, nav, drills, action, nil)
		contains(t, findComponentByKey(second, "topic-drill-prompt-"+appIDText(firstApp)).Text, "Another question")
	}
	result := actionResult(t, host, nav, drills, answer, nil)
	if result.Toast != english.topics.drillCorrectToast {
		t.Fatalf("graded a different drill: %q", result.Toast)
	}
	drill := &update.Drills[1]
	for _, change := range []func(){
		func() { drill.Prompt = "Revised question" },
		func() { slices.Reverse(drill.Choices) },
		func() { drill.AnswerIndex = 1 },
		func() { update.Drills = update.Drills[:1] },
	} {
		stale := topicActionID(t, *result.View, "topic-drill-choice-1")
		change()
		save()
		fresh := act(t, host, nav, *result.View, "refresh", nil)
		if findComponentByKey(fresh, "topic-drill-feedback") != nil {
			t.Fatal("feedback from a different question survived refresh")
		}
		if mixed := actionResult(t, host, nav, fresh, stale, nil); !strings.Contains(mixed.Toast, "changed") {
			t.Fatalf("stale action accepted with refreshed state: %q", mixed.Toast)
		}
		result = actionResult(t, host, nav, *result.View, stale, nil)
		if result.View == nil || !strings.Contains(result.Toast, "changed") || findComponentByKey(*result.View, "topic-drill-feedback") != nil {
			t.Fatalf("expected a fresh drill without grading: %q", result.Toast)
		}
		saved, err := other.Get(firstApp, "")
		requireStoreOK(t, err)
		if saved.DrillStats["second"].Attempts != 0 || len(update.Drills) == 2 && saved.DrillStats[drill.ID].Attempts != 1 {
			t.Fatalf("stale answer changed progress: %v", saved.DrillStats)
		}
	}
	update.Sections = update.Sections[1:]
	save()
	removed := actionResult(t, host, nav, guide, chapter, nil)
	saved, err := other.Get(firstApp, "")
	requireStoreOK(t, err)
	if removed.Toast == "" || saved.LastSectionID != "" {
		t.Fatalf("deleted chapter redirected to %q, toast %q", saved.LastSectionID, removed.Toast)
	}
}

func TestLegacyTopicIDsAreStableAcrossReorder(t *testing.T) {
	dir := t.TempDir()
	requireStoreOK(t, os.Mkdir(filepath.Join(dir, storeDirectory), 0o700))
	path := filepath.Join(dir, storeDirectory, "game-topics.json")
	sections := []string{`{"title":"One","kind":"tips","markdown":"A"}`, `{"title":"Two","kind":"tips","markdown":"B"}`}
	drills := []string{`{"title":"One","prompt":"A","choices":["x","y"]}`, `{"title":"Two","prompt":"B","choices":["x","y"]}`}
	load := func() *GameTopic {
		t.Helper()
		raw := fmt.Sprintf(`{"version":1,"entries":{"42":{"topic":{"appid":42,"game_name":"Old","sections":[%s],"drills":[%s]}}}}`, strings.Join(sections, ","), strings.Join(drills, ","))
		requireStoreOK(t, os.WriteFile(path, []byte(raw), 0o600))
		topic, err := NewGameTopicStore(dir).Get(42, "")
		requireStoreOK(t, err)
		return topic
	}
	before := load()
	slices.Reverse(sections)
	slices.Reverse(drills)
	after := load()
	if before.Sections[0].ID == "" || before.Sections[0].ID != after.Sections[1].ID || before.Sections[0].ID == after.Sections[0].ID ||
		before.Drills[0].ID == "" || before.Drills[0].ID != after.Drills[1].ID || before.Drills[0].ID == after.Drills[0].ID {
		t.Fatalf("unstable legacy IDs: %+v, %+v", before, after)
	}
}
