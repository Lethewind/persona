package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAIEntryAvailability(t *testing.T) {
	for _, tc := range []struct {
		name, discoveryHint, guideHint string
	}{
		{"default", "Research tools are on", "Guide skill is off"},
		{"guide only", "Research tools are on", ""},
		{"discovery only", "", "Guide skill is off"},
		{"unknown", "Cannot verify Steam access", "Cannot verify Steam access"},
		{"research off", "Research tools are off", ""},
		{"publish error", "Skill could not be published", ""},
		{"connector off", "Steam connector is off", "Steam connector is off"},
		{"prompt off", "Quick prompt is off", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
			if tc.name == "publish error" {
				requireStoreOK(t, os.MkdirAll(filepath.Join(dir, discoverySkillDir, discoverySkillID, "SKILL.md"), 0o700))
			}
			fake := newFakeSteam(t, time.Second)
			steam := &app{}
			host := exttest.StartWith(t, manifest, serveSteam(t, steam, fake.http, time.Now), func(params *wire.InitializeParams) {
				params.Config = json.RawMessage(fmt.Sprintf(`{"steam_id":%q}`, fixtureID))
				params.Secrets = map[string]string{keyName: fake.key}
				switch tc.name {
				case "default":
					delete(params.Active, "skills")
				case "guide only":
					params.Active["skills"] = []string{guideSkillID}
				case "discovery only":
					params.Active["skills"] = []string{discoverySkillID}
				case "unknown":
					params.Active = nil
				case "research off":
					params.Config = json.RawMessage(`{"discovery_tools_enabled":false}`)
				case "connector off":
					delete(params.Active, "connectors")
				case "prompt off":
					params.Active["prompts"] = slices.DeleteFunc(params.Active["prompts"], func(id string) bool { return id == gameRecommendPromptID })
				}
			})
			nav := dslNav(15, "en")
			overview := viewAnswer(t, host, nav)
			topics := act(t, host, nav, overview, topicsAction, nil)
			landing := act(t, host, nav, topics, openTopicPrefix+"646570", nil)
			check := func(view wire.View, key, action, hint string) {
				t.Helper()
				row := findComponentByKey(view, key)
				if row == nil {
					t.Fatalf("missing AI entry %q", key)
				}
				if hint == "" {
					if row.Action == nil || row.Action.ID != action {
						t.Fatalf("available action %q was blocked", key)
					}
					if row.Type == wire.ComponentRow {
						contains(t, row.Subtitle, "editable draft", "may be unavailable")
					}
					return
				}
				contains(t, row.Subtitle, hint)
				if tc.name == "unknown" {
					result := actionResult(t, host, nav, view, action, nil)
					if row.Action != nil || result.OpenURL != "" || result.Toast != row.Subtitle {
						t.Fatalf("unknown access should neither compose nor prescribe setup: %+v", result)
					}
					return
				}
				if row.Action == nil || row.Action.ID != openSettingsAction || row.Action.Submit {
					t.Fatalf("%q should go to settings without submitting: %+v", key, row.Action)
				}
				if result := actionResult(t, host, nav, view, action, nil); result.OpenURL != steamSettingsURL {
					t.Fatalf("stale action %q bypassed setup: %+v", action, result)
				}
			}
			check(overview, gameRecommendAction, gameRecommendAction, tc.discoveryHint)
			check(topics, "topic-build-submit", topicBuildSubmitAction, tc.guideHint)
			check(landing, buildTopicPrefix+"646570", buildTopicPrefix+"646570", tc.guideHint)
			if tc.name == "default" {
				localized := viewAnswer(t, host, dslNav(12, "zh-Hans"))
				check(localized, gameRecommendAction, gameRecommendAction, "调研工具已开启，游戏发现技能未开启")
				tonight := detailActionView(t, steam, nav, overview, tonightAction, nil)
				check(tonight, libraryRecommendAction, libraryRecommendAction, "")
				result := actionResult(t, host, nav, tonight, libraryRecommendAction, nil)
				if result.OpenURL != topicComposeURL(libraryRecommendPromptID, libraryRecommendPromptText) {
					t.Fatalf("library-only picks should not need a skill: %+v", result)
				}
			}
			if active, err := steam.stores.topics.Context(); err != nil || active != nil {
				t.Fatalf("setup should not save a topic context: %+v, %v", active, err)
			}
		})
	}
}

func TestAISessionAvailability(t *testing.T) {
	active := map[string][]string{
		"connectors": {extensionID}, "skills": {discoverySkillID, guideSkillID},
		"prompts": {gameRecommendPromptID, libraryRecommendPromptID, topicBuildPromptID, topicRefreshPromptID, mahjongReviewPromptID},
	}
	local := initSteamAI(t.TempDir(), active, true)
	for _, action := range []string{gameRecommendAction, libraryRecommendAction, topicBuildSubmitAction, buildTopicPrefix + "42", topicRefreshAction, mahjongAskAIAction} {
		if got := local.availability(action); got != aiLocalReady {
			t.Fatalf("%s: publishing locally must only enable a draft, got %v", action, got)
		}
	}
	for _, test := range []struct {
		code string
		want AIAvailability
	}{
		{wire.ErrorCodePermissionDenied, aiHostRestricted},
		{wire.ErrorCodeNoContribution, aiHostRestricted},
		{wire.ErrorCodeNoCapability, aiHostRestricted},
		{wire.ErrorCodeUnsupported, aiUnsupported},
		{wire.ErrorCodeWrongProtocol, aiUnsupported},
		{wire.ConnectorErrorCodeNodeTooOld, aiUnsupported},
		{wire.AssistantErrorCodeAssistantOffline, aiOffline},
		{wire.ConnectorErrorCodeOffline, aiOffline},
		{string(problemDiscoveryDisabled), aiResearchOff},
		{string(problemPrivate), aiDataDenied},
		{"unrecognized", aiUnknown},
	} {
		failure := fmt.Errorf("host: %w", &ext.Error{Code: test.code, Message: "private diagnostic"})
		got := local.availability(topicRefreshAction).afterSessionCheck(false, failure)
		if got != test.want || got.canCompose() {
			t.Errorf("%s: got %v, want %v", test.code, got, test.want)
		}
		for _, language := range []*text{&english, &chinese} {
			hint := got.hint(language, topicRefreshAction)
			if hint == "" || hint == language.ai.guideOff || strings.Contains(hint, "private diagnostic") {
				t.Errorf("%s: incorrect public message %q", test.code, hint)
			}
		}
	}
	guide := local.availability(topicRefreshAction)
	if guide.afterSessionCheck(true, nil) != aiCollaborative || guide.afterSessionCheck(false, nil) != aiHostRestricted ||
		guide.afterSessionCheck(false, ext.ErrClosed) != aiOffline || aiSkillOff.afterSessionCheck(true, nil) != aiSkillOff ||
		aiResearchOff.afterSessionCheck(true, nil) != aiResearchOff {
		t.Fatal("only a successful session check with local prerequisites can enable collaboration")
	}
}

func TestAIHostRefusalDoesNotRedirectOrWriteContext(t *testing.T) {
	server := newFakeSteam(t, time.Second)
	steam := &app{}
	host := startCacheHost(t, steam, server.http, server.key, t.TempDir(), `{}`, time.Now)
	steam.ai.guide = steam.ai.availability(topicBuildSubmitAction).afterSessionCheck(false, &ext.Error{Code: wire.ErrorCodePermissionDenied})
	nav := dslNav(12, "en")
	landing := act(t, host, nav, wire.View{}, openTopicPrefix+"42", nil)
	row := findComponentByKey(landing, buildTopicPrefix+"42")
	if row == nil || row.Action != nil || row.Subtitle != english.ai.hostRestricted {
		t.Fatalf("expected a non-actionable session restriction, got %+v", row)
	}
	for _, action := range []string{topicBuildSubmitAction, buildTopicPrefix + "42", topicRefreshAction, mahjongAskAIAction} {
		result := actionResult(t, host, nav, landing, action, nil)
		if result.OpenURL != "" || result.Toast != english.ai.hostRestricted {
			t.Fatalf("%s bypassed host restriction: %+v", action, result)
		}
	}
	if active, err := steam.stores.topics.Context(); err != nil || active != nil {
		t.Fatalf("restricted entry wrote context: %+v, %v", active, err)
	}
}

func TestTonightNeedsVisibleOwnedGames(t *testing.T) {
	for _, body := range []string{`{"response":{}}`, `{"response":{"game_count":0,"games":[]}}`} {
		fake := newFakeSteam(t, time.Second)
		fake.reply(ownedPath, 200, body)
		host := startTestHost(t, fake, fixtureID, "US", t.TempDir())
		nav := dslNav(14, "en")
		tonight := act(t, host, nav, viewAnswer(t, host, nav), tonightAction, nil)
		if findComponentByKey(tonight, libraryRecommendAction) != nil || findComponentByKey(tonight, gameRecommendAction) != nil {
			t.Fatalf("offered AI picks without a visible library: %s", body)
		}
	}
}
