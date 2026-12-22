package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	topicListTool    = "steam_topic_list"
	topicGetTool     = "steam_topic_get"
	topicContextTool = "steam_topic_context"
	topicUpsertTool  = "steam_topic_upsert"
	topicDeleteTool  = "steam_topic_delete"
	mahjongTool      = "steam_mahjong_analyze"
	guideSkillID     = "steam-game-guide"
	guideSkillDir    = "assistant/steam-guide-skills"
	topicAppIDField  = `"appid":{"type":"integer","minimum":1,"maximum":4294967295}`
)

//go:embed skills/steam-game-guide/SKILL.md
var guideSkill []byte

var topicTools = []wire.ConnectorTool{
	{
		Name: topicListTool, Description: "List local saved Steam game topics with their section, table, drill and module counts.",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	},
	{
		Name: topicGetTool, Description: "Read a local game topic. With query, filter its sections and reference tables by keyword.",
		InputSchema: json.RawMessage(`{"type":"object","required":["appid"],"properties":{` + topicAppIDField + `,
			"query":{"type":"string","description":"Keyword up to 100 characters."}}}`),
	},
	{
		Name: topicContextTool, Description: "Read the latest local topic build, refresh or Mahjong review handoff and any cached Steam progress for that game.",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	},
	{
		Name:        topicUpsertTool,
		Description: "Save a local game topic. Provide game_name when creating or replacing. Merge chapters, tables and drills by stable ID, sources by URL, and add modules. Use replace to replace the topic content.",
		InputSchema: json.RawMessage(`{"type":"object","required":["appid"],"properties":{` + topicAppIDField + `,
			"replace":{"type":"boolean","default":false},
			"game_name":{"type":"string"},
			"subtitle":{"type":"string"},
			"tags":{"type":"array","items":{"type":"string"}},
			"last_synced_news_at":{"type":"integer","minimum":0,"description":"Latest Steam news date covered by this topic, in Unix seconds."},
			"modules":{"type":"array","items":{"type":"string"},"description":"Built-in module IDs such as mahjong_trainer."},
			"sections":{"type":"array","items":{"type":"object","required":["id","title","kind","markdown"],"properties":{
				"id":{"type":"string"},"title":{"type":"string"},
				"kind":{"type":"string","enum":["overview","builds","tips","achievements","custom"]},"markdown":{"type":"string"}}}},
			"tables":{"type":"array","items":{"type":"object","required":["id","title","columns"],"properties":{
				"id":{"type":"string"},"title":{"type":"string"},
				"columns":{"type":"array","items":{"type":"string"}},
				"rows":{"type":"array","items":{"type":"array","items":{"type":"string"}}},
				"tags":{"type":"array","items":{"type":"string"}}}}},
			"drills":{"type":"array","items":{"type":"object","required":["id","title","prompt","choices","answer_index"],"properties":{
				"id":{"type":"string"},"title":{"type":"string"},"prompt":{"type":"string"},
				"choices":{"type":"array","items":{"type":"string"}},
				"answer_index":{"type":"integer","minimum":0,"description":"Zero-based index into choices."},
				"explanation":{"type":"string"},"difficulty":{"type":"string"}}}},
			"sources":{"type":"array","items":{"type":"object","required":["title","url"],"properties":{
				"title":{"type":"string"},"url":{"type":"string","description":"An absolute HTTPS URL."},"note":{"type":"string"}}}}
		}}`),
	},
	{
		Name: topicDeleteTool, Description: "Delete a saved game topic by AppID, or provide both kind and id to delete one section, table or drill.",
		InputSchema: json.RawMessage(`{"type":"object","required":["appid"],"properties":{` + topicAppIDField + `,
			"kind":{"type":"string","enum":["section","table","drill"]},"id":{"type":"string"}}}`),
	},
	{
		Name: mahjongTool, Description: "Analyze a closed 14-tile Riichi Mahjong hand. Returns exact shanten and ranked discards with remaining improving tiles. Visible tiles are outside the hand.",
		InputSchema: json.RawMessage(`{"type":"object","required":["hand"],"properties":{
			"hand":{"type":"string","description":"14 tiles in MPSZ notation, for example 123m456p789s11122z. Red fives use 0m, 0p or 0s."},
			"visible":{"type":"string","description":"Optional known unavailable tiles in MPSZ notation."}}}`),
	},
}

type topicContextResult struct {
	Context      *ActiveTopicContext  `json:"context"`
	Playtime     *toolGame            `json:"cached_playtime,omitempty"`
	Achievements *achievementProgress `json:"cached_achievements,omitempty"`
}

func (d *steamData) enrichTopicContext(out *topicContextResult) {
	if out.Context == nil || out.Context.AppID == 0 || d.keyReadIssue() != "" {
		return
	}
	appID, id := out.Context.AppID, d.config.SteamID
	if d.config.steamIDIsVanity {
		resolved := d.vanity.Peek(id, vanityTTL)
		if resolved == nil || !validSteamID(*resolved) {
			return
		}
		id = *resolved
	}
	if profile := d.profile.Peek(id, maxStaleAge); profile == nil || !profile.Public || profile.SteamID != id {
		return
	}
	key := id + "/" + appIDText(appID)
	progress := d.progress.Peek(key, maxStaleAge)
	if progress == nil {
		if history := d.hunter.Peek(key, maxStaleAge); history != nil && history.Achievements != nil {
			progress = history.progress(appID)
		}
	}
	summary := summarizeGame(appID, out.Context.GameName, d.library.Peek(id, maxStaleAge), nil, progress, nil)
	if summary.Playtime == nil {
		summary.Playtime = d.recent.Peek(id, maxStaleAge).playtimeFor(appID)
	}
	if summary.Playtime != nil {
		out.Playtime = new(gameForTool(*summary.Playtime, 0))
	}
	out.Achievements = summary.Achievements
}

func (a *app) callTopicTool(name string, raw json.RawMessage) (any, error) {
	s := a.stores.topics
	switch name {
	case topicListTool:
		if !decodeArgs(raw, &struct{}{}) {
			return nil, topicInputError("steam_topic_list takes no arguments")
		}
		topics, err := s.List()
		return map[string]any{"topics": topics}, err
	case topicGetTool:
		var args struct {
			AppID uint32 `json:"appid"`
			Query string `json:"query"`
		}
		if !utf8.Valid(raw) || !decodeArgs(raw, &args) {
			return nil, topicInputError("use an AppID and an optional keyword query")
		}
		topic, err := s.Get(args.AppID, args.Query)
		return map[string]any{"topic": topic}, err
	case topicContextTool:
		if !decodeArgs(raw, &struct{}{}) {
			return nil, topicInputError("steam_topic_context takes no arguments")
		}
		active, err := s.Context()
		if err != nil {
			return nil, err
		}
		out := topicContextResult{Context: active}
		a.enrichTopicContext(&out)
		return out, nil
	case topicUpsertTool:
		var args struct {
			GameTopicUpdate
			Drills []struct {
				TopicDrill
				AnswerIndex *int `json:"answer_index"`
			} `json:"drills"`
		}
		if len(raw) > 2*maxGameTopicBytes || !utf8.Valid(raw) || !decodeArgs(raw, &args) {
			return nil, topicInputError("use a bounded game topic update with an AppID")
		}
		for _, drill := range args.Drills {
			if drill.AnswerIndex == nil {
				return nil, topicInputError("each drill needs a zero-based answer_index")
			}
			drill.TopicDrill.AnswerIndex = *drill.AnswerIndex
			args.GameTopicUpdate.Drills = append(args.GameTopicUpdate.Drills, drill.TopicDrill)
		}
		topic, err := s.Upsert(args.GameTopicUpdate, a.clock())
		if err != nil {
			return nil, err
		}
		_ = a.work.notify(extensionID)
		return map[string]any{"topic": topic.summary()}, nil
	case topicDeleteTool:
		var args struct {
			AppID uint32          `json:"appid"`
			Kind  json.RawMessage `json:"kind"`
			ID    json.RawMessage `json:"id"`
		}
		if !utf8.Valid(raw) || !decodeArgs(raw, &args) {
			return nil, topicInputError("use an AppID and optionally a section, table or drill ID")
		}
		var kind, id string
		if len(args.Kind) != 0 || len(args.ID) != 0 {
			if json.Unmarshal(args.Kind, &kind) != nil || json.Unmarshal(args.ID, &id) != nil || kind == "" || id == "" {
				return nil, topicInputError("provide both kind and id to remove an item from the topic")
			}
		}
		deleted, err := s.Delete(args.AppID, kind, id, a.clock())
		if deleted {
			_ = a.work.notify(extensionID)
		}
		return map[string]any{"appid": args.AppID, "deleted": deleted}, err
	case mahjongTool:
		var args struct {
			Hand    string `json:"hand"`
			Visible string `json:"visible"`
		}
		if !utf8.Valid(raw) || !decodeArgs(raw, &args) || len(args.Hand) > 128 || len(args.Visible) > 512 {
			return nil, topicInputError("use a 14-tile MPSZ hand and optional visible MPSZ tiles")
		}
		result, err := AnalyzeMahjongHand(args.Hand, args.Visible)
		if err != nil {
			return nil, topicInputError(err.Error())
		}
		return result, nil
	default:
		return nil, ext.UnknownMethod("connector.tools.call")
	}
}

func encodeTopicTool(out any, err error) (wire.ConnectorCallResult, error) {
	if input, ok := errors.AsType[topicInputError](err); ok {
		return wire.ConnectorCallResult{}, invalid(input.Error())
	}
	if err != nil {
		log.Printf("steam: game topic store: %v", err)
		return wire.ConnectorCallResult{}, &ext.Error{Code: "internal", Message: "Could not access saved Steam game topics."}
	}
	return encodeSteamTool(out, nil)
}
