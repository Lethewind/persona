package main

import (
	"errors"
	"log"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	libraryRecommendAction     = "library-recommend"
	libraryRecommendPromptID   = "steam-library-recommend"
	libraryRecommendPromptText = "今晚只从我的 Steam 游戏库中挑选已拥有的游戏。请用 steam_tonight_pick 获取候选，按需用 steam_library 和 steam_backlog_summary 核对游玩记录、评分和进度，推荐最多 3 款并说明理由。不要搜索商店或推荐购买。若无法读取游戏库，请告诉我并询问我有哪些游戏，不要猜测。"
)

type AIAvailability uint8

const (
	aiUnknown AIAvailability = iota
	aiNotEntry
	aiLocalReady
	aiCollaborative
	aiConnectorOff
	aiPromptOff
	aiResearchOff
	aiSkillOff
	aiPublishFailed
	aiHostRestricted
	aiDataDenied
	aiOffline
	aiUnsupported
)

type steamAI struct {
	active    map[string][]string
	discovery AIAvailability
	guide     AIAvailability
}

func initSteamAI(dir string, active map[string][]string, research bool) steamAI {
	publish := func(skillDir, id string, content []byte, allowed bool) AIAvailability {
		enabled := allowed && slices.Contains(active["skills"], id)
		err := syncSteamSkill(dir, skillDir, id, content, enabled)
		if err != nil {
			log.Printf("steam: could not update %s", id)
		}
		switch {
		case !allowed:
			return aiResearchOff
		case active == nil:
			return aiUnknown
		case !enabled:
			return aiSkillOff
		case err != nil || dir == "":
			return aiPublishFailed
		default:
			return aiLocalReady
		}
	}
	return steamAI{
		active:    active,
		discovery: publish(discoverySkillDir, discoverySkillID, discoverySkill, research),
		guide:     publish(guideSkillDir, guideSkillID, guideSkill, true),
	}
}

func (ai steamAI) availability(action string) AIAvailability {
	var prompt string
	status := ai.guide
	switch {
	case action == collectionDiscussAction:
		prompt, status = collectionDiscussPrompt, aiLocalReady
	case action == guideDiscussAction:
		prompt, status = guideDiscussPrompt, aiLocalReady
	case action == gameRecommendAction:
		prompt, status = gameRecommendPromptID, ai.discovery
	case action == libraryRecommendAction:
		prompt, status = libraryRecommendPromptID, aiLocalReady
	case action == topicBuildSubmitAction || strings.HasPrefix(action, buildTopicPrefix):
		prompt = topicBuildPromptID
	case action == topicRefreshAction:
		prompt = topicRefreshPromptID
	case action == mahjongAskAIAction:
		prompt = mahjongReviewPromptID
	default:
		return aiNotEntry
	}
	if status == aiResearchOff {
		return aiResearchOff
	}
	if ai.active == nil {
		return aiUnknown
	}
	if !slices.Contains(ai.active["connectors"], extensionID) {
		return aiConnectorOff
	}
	if !slices.Contains(ai.active["prompts"], prompt) {
		return aiPromptOff
	}
	return status
}

func (status AIAvailability) afterSessionCheck(granted bool, err error) AIAvailability {
	if status != aiLocalReady {
		return status
	}
	if err == nil {
		if !granted {
			return aiHostRestricted
		}
		return aiCollaborative
	}
	if errors.Is(err, ext.ErrClosed) {
		return aiOffline
	}
	var failure *ext.Error
	if !errors.As(err, &failure) {
		return aiUnknown
	}
	switch failure.Code {
	case wire.ErrorCodePermissionDenied, wire.ErrorCodeNoCapability, wire.ErrorCodeNoContribution:
		return aiHostRestricted
	case wire.ErrorCodeUnsupported, wire.ErrorCodeWrongProtocol, wire.ErrorCodeUnknownMethod, wire.ConnectorErrorCodeNodeTooOld:
		return aiUnsupported
	case wire.ConnectorErrorCodeOffline, wire.AssistantErrorCodeAssistantOffline, wire.AssistantErrorCodeMachineOffline:
		return aiOffline
	case string(problemDiscoveryDisabled):
		return aiResearchOff
	case string(problemPrivate), string(problemDenied), string(problemKeyRequired):
		return aiDataDenied
	default:
		return aiUnknown
	}
}

func (status AIAvailability) canCompose() bool {
	return status == aiLocalReady || status == aiCollaborative
}

func (status AIAvailability) needsSetup() bool {
	switch status {
	case aiConnectorOff, aiPromptOff, aiResearchOff, aiSkillOff, aiPublishFailed:
		return true
	}
	return false
}

func (status AIAvailability) hint(t *text, action string) string {
	switch status {
	case aiLocalReady:
		if action == collectionDiscussAction || action == guideDiscussAction {
			if t == &chinese {
				return "修改前须经你确认，私人笔记不会附加。"
			}
			return "Changes need your approval. Private notes stay out of the conversation."
		}
		return t.composeHint
	case aiCollaborative:
		return t.ai.collaborative
	case aiConnectorOff:
		return t.ai.connectorOff
	case aiPromptOff:
		return t.ai.promptOff
	case aiResearchOff:
		return t.ai.toolsOff
	case aiSkillOff:
		if action == gameRecommendAction {
			return t.ai.discoveryOff
		}
		return t.ai.guideOff
	case aiPublishFailed:
		return t.ai.publishFailed
	case aiHostRestricted:
		return t.ai.hostRestricted
	case aiDataDenied:
		return t.ai.dataDenied
	case aiOffline:
		return t.ai.offline
	case aiUnsupported:
		return t.ai.unsupported
	default:
		return t.ai.unknown
	}
}

func (a *app) prepareView(t *text, view *wire.View) {
	if view == nil {
		return
	}
	a.images.applyArtwork(view)
	for index := range view.Sections {
		section := &view.Sections[index]
		for position := range section.Items {
			item := &section.Items[position]
			if item.Action == nil {
				continue
			}
			status := a.ai.availability(item.Action.ID)
			if status == aiNotEntry {
				continue
			}
			hint := status.hint(t, item.Action.ID)
			if status.canCompose() {
				if item.Type == wire.ComponentButton {
					section.Footer = joinWithDot(section.Footer, hint)
				} else {
					item.Subtitle = joinWithDot(item.Subtitle, hint)
				}
				continue
			}
			item.Type, item.Subtitle, item.Action = wire.ComponentRow, hint, nil
			if status.needsSetup() {
				item.Action = &wire.Action{ID: openSettingsAction}
			}
		}
	}
}
