package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestGameTopicToolLifecycle(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	h := startCacheHost(t, &app{}, f.http, "", t.TempDir(), `{"discovery_tools_enabled":false}`, time.Now)
	contains(t, toolAnswer(t, h, topicListTool, "{}"), `"topics":[]`)
	contains(t, toolAnswer(t, h, topicContextTool, "{}"), `"context":null`)

	contains(t, toolAnswer(t, h, topicUpsertTool, `{
		"appid":1329410,"game_name":"Mahjong Soul","modules":["mahjong_trainer"],
		"sections":[{"id":"basics","title":"Basics","kind":"tips","markdown":"Ryanmen waits"}],
		"tables":[{"id":"waits","title":"Wait shapes","columns":["Shape"],"rows":[["Ryanmen"],["Kanchan"]]}],
		"drills":[{"id":"test","title":"Test","prompt":"Which is wider?","choices":["Ryanmen","Kanchan"],"answer_index":0}]
	}`), `"sections":1`, `"tables":1`, `"drills":1`, `"modules":1`)
	if got := invalidatedIDs(h); !slices.Equal(got, []string{extensionID}) {
		t.Fatalf("upsert invalidations: %v", got)
	}
	found := toolAnswer(t, h, topicGetTool, `{"appid":1329410,"query":"ryanmen"}`)
	contains(t, found, `"markdown":"Ryanmen waits"`, `"rows":[["Ryanmen"]]`, `"answer_index":0`)

	for _, input := range []struct{ tool, args string }{
		{topicUpsertTool, `{"appid":1329410,"sources":[{"title":"Bad","url":"http://example.org"}]}`},
		{topicUpsertTool, `{"appid":1329410,"drills":[{"id":"test","title":"Test","prompt":"Pick","choices":["A","B"]}]}`},
		{topicDeleteTool, `{"appid":1329410,"kind":null,"id":null}`},
		{mahjongTool, `{"hand":"12345m456p789s11z"}`},
	} {
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{
			Contribution: extensionID, Name: input.tool, Args: json.RawMessage(input.args),
		}, nil)
		var issue *ext.Error
		if !errors.As(err, &issue) || issue.Code != "invalid" {
			t.Errorf("%s accepted invalid input: %v", input.tool, err)
		}
	}
	contains(t, toolAnswer(t, h, mahjongTool, `{"hand":"12340m456p789s112z","visible":"33m666m"}`),
		`"hand":"12345m456p789s112z"`,
		`"discard":"2z","shanten":0,"ukeire_count":2,"ukeire_tiles":[{"tile":"3m","remaining":1},{"tile":"6m","remaining":1}]`)
	contains(t, toolAnswer(t, h, topicDeleteTool, `{"appid":1329410,"kind":"table","id":"waits"}`), `"deleted":true`)
	listedTopic := toolAnswer(t, h, topicListTool, "{}")
	contains(t, listedTopic, `"game_name":"Mahjong Soul"`, `"tables":0`, `"sections":1`)
	contains(t, toolAnswer(t, h, topicDeleteTool, `{"appid":1329410}`), `"deleted":true`)
	contains(t, toolAnswer(t, h, topicGetTool, `{"appid":1329410}`), `"topic":null`)
	if got := invalidatedIDs(h); !slices.Equal(got, []string{extensionID, extensionID, extensionID}) {
		t.Fatalf("invalidations after writes: %v", got)
	}
	if f.hit(playerPath)+f.hit(ownedPath)+f.hit(achievementsPath) != 0 {
		t.Fatal("local topic and Mahjong tools made a Steam account request")
	}
}

func TestGameTopicContextReadsPersistedCache(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	dir := t.TempDir()
	at := fixtureObservationAt
	now := func() time.Time { return at }
	cfg := fmt.Sprintf(`{"steam_id":%q,"country_code":"US"}`, fixtureVanity)
	first := &app{}
	h := startCacheHost(t, first, f.http, f.key, dir, cfg, now)
	active := ActiveTopicContext{Kind: "topic_refresh", AppID: firstApp, GameName: "Synthetic Adventure"}
	requireStoreOK(t, first.stores.topics.SetContext(active, at))
	contains(t, toolAnswer(t, h, topicContextTool, "{}"), `"kind":"topic_refresh"`)
	if f.hit(vanityPath) != 0 || f.hit(playerPath) != 0 {
		t.Fatal("context tried to resolve an uncached account")
	}
	contains(t, toolAnswer(t, h, "steam_library", `{}`), "Synthetic Adventure")
	contains(t, toolAnswer(t, h, "steam_achievements", fmt.Sprintf(`{"appid":%d}`, firstApp)), `"unlocked":2`)
	first.work.Close()

	paths := []string{vanityPath, playerPath, ownedPath, recentPath, achievementsPath}
	hits := make(map[string]int)
	for _, path := range paths {
		hits[path] = f.hit(path)
		f.reply(path, http.StatusServiceUnavailable, "offline")
	}
	second := &app{}
	h = startCacheHost(t, second, f.http, f.key, dir, cfg, now)
	var result topicContextResult
	requireStoreOK(t, json.Unmarshal([]byte(toolAnswer(t, h, topicContextTool, "{}")), &result))
	active.UpdatedAt = at
	if result.Context == nil || *result.Context != active || result.Playtime == nil || result.Playtime.AppID != firstApp ||
		result.Playtime.PlaytimeForever == 0 || result.Achievements == nil || result.Achievements.AppID != firstApp || result.Achievements.Unlocked != 2 {
		t.Fatalf("context with cached progress: %+v", result)
	}
	requireStoreOK(t, second.clearCache())
	result = topicContextResult{}
	requireStoreOK(t, json.Unmarshal([]byte(toolAnswer(t, h, topicContextTool, "{}")), &result))
	if result.Context == nil || result.Playtime != nil || result.Achievements != nil {
		t.Fatalf("context after cache clear: %+v", result)
	}
	for _, path := range paths {
		if f.hit(path) != hits[path] {
			t.Errorf("context fetched %s", path)
		}
	}
}

func TestSteamGameGuideFollowsOptIn(t *testing.T) {
	var m wire.Manifest
	requireStoreOK(t, json.Unmarshal(manifest, &m))
	if !slices.Contains(m.OffByDefault, "skills/"+guideSkillID) ||
		!slices.ContainsFunc(m.Contributes.Skills, func(skill wire.SkillItem) bool {
			return skill.ID == guideSkillID && skill.Dir == guideSkillDir && skill.Source == "data"
		}) {
		t.Fatal("the guide skill must be an opt-in data contribution")
	}
	for _, id := range []string{"steam-game-recommend", "steam-library-recommend", "steam-topic-build", "steam-topic-refresh", "steam-mahjong-review"} {
		if !slices.ContainsFunc(m.Contributes.Prompts, func(prompt wire.PromptItem) bool {
			return prompt.ID == id && prompt.Kind == "quick" && prompt.Title != "" && prompt.Text != ""
		}) {
			t.Errorf("missing quick prompt %s", id)
		}
	}
	dir := t.TempDir()
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	path := filepath.Join(dir, guideSkillDir, guideSkillID, "SKILL.md")
	for _, enabled := range []bool{false, true, false} {
		exttest.StartWith(t, manifest, serveSteam(t, &app{}, nil, time.Now), func(p *wire.InitializeParams) {
			p.Config = json.RawMessage(`{"discovery_tools_enabled":false}`)
			if !enabled {
				p.Active["skills"] = []string{discoverySkillID}
			}
		})
		content, err := os.ReadFile(path)
		if enabled && (err != nil || !bytes.Equal(content, guideSkill)) {
			t.Fatalf("enabled guide is unavailable: %v", err)
		}
		if !enabled && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("disabled guide remained available: %v", err)
		}
	}
}
