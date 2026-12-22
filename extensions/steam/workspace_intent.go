package main

import (
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	collectionDiscussAction = "collection-collaborate"
	guideDiscussAction      = "guide-collaborate"
	collectionDiscussPrompt = "steam-collection-discuss"
	guideDiscussPrompt      = "steam-guide-discuss"
	collectionDiscussText   = "请用 steam_workspace_read 读取当前绑定的清单，结合场景偏好帮我调整候选。只通过 steam_workspace_apply 提议增量变更，等我审批，不改私人备注或全局偏好。没有绑定时请先问我想讨论哪份清单，只给建议。"
	guideDiscussText        = "请用 steam_workspace_read 读取当前绑定攻略的可见内容，遵守剧透边界。只通过 steam_workspace_apply 提议章节或 Wiki 词条增量变更，等我审批，不改私人笔记或进度。没有绑定时请先询问游戏与进度，只给建议。"
)

func workspaceRow(t *text, action string) wire.Component {
	title := "Discuss this collection"
	if t == &chinese {
		title = "讨论这份清单"
	}
	if action == guideDiscussAction {
		title = "Discuss this guide or Wiki entry"
		if t == &chinese {
			title = "讨论攻略或 Wiki 词条"
		}
	}
	return aiComposeRow(t, title, action)
}

func (a *app) openWorkspace(r *ext.UIRequest, target workspace.ObjectRef, focus workspace.ObjectID) (*wire.ActionResult, bool, error) {
	prompt, draft := collectionDiscussPrompt, collectionDiscussText
	if target.Kind() == "guide" {
		prompt, draft = guideDiscussPrompt, guideDiscussText
	}
	for _, presentation := range r.ConversationPresentations {
		if !presentation.Valid() || target.Scope() == workspace.PublicScope() {
			continue
		}
		intent, err := a.refs.issue(target, focus, a.clock())
		if err != nil {
			return nil, true, err
		}
		intent.PromptID, intent.Presentation = wire.WorkspacePromptID(prompt), presentation
		return &wire.ActionResult{Conversation: &intent}, true, nil
	}
	return &wire.ActionResult{OpenURL: topicComposeURL(prompt, draft)}, true, nil
}
