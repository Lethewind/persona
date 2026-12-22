package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (s *Service) renderUI(_ context.Context, _ *ext.UIRequest) (*wire.View, error) {
	return s.buildView(), nil
}

func (s *Service) actionUI(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	switch r.Action {
	case "save_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			return &wire.ActionResult{Toast: "请填写 Bot ID"}, nil
		}
		cfg, exists := s.store.GetBot(botID)
		if !exists {
			cfg = store.BotConfig{ID: botID, Enabled: true, Domain: "feishu", RouteMode: store.RoutePerThread, PermitMode: store.PermitAskOwner}
		}
		if v := strings.TrimSpace(r.Values["name"]); v != "" {
			cfg.Name = v
		}
		if v := strings.TrimSpace(r.Values["app_id"]); v != "" {
			cfg.AppID = v
		}
		if v := strings.TrimSpace(r.Values["app_secret"]); v != "" {
			cfg.AppSecret = v
		}
		if v := strings.TrimSpace(r.Values["meeting_calendar_user_token"]); v != "" {
			cfg.Meeting.CalendarUserToken = v
		}
		if (cfg.AppSecret != "" || cfg.Meeting.CalendarUserToken != "") && !s.store.HasKeyRing() {
			s.mu.Lock()
			eh := s.extHub
			s.mu.Unlock()
			if eh != nil {
				if kr, kerr := store.EnsureKeyRing(ctx, hubSecretAdapter{secrets: eh.Secrets()}, ""); kerr == nil && kr != nil {
					_ = s.store.SetKeyRing(kr)
				}
			}
		}
		if v := strings.TrimSpace(r.Values["owner_open_id"]); v != "" {
			cfg.OwnerOpenID = v
		}
		if v, ok := r.Values["system_prompt"]; ok {
			cfg.SystemPrompt = v
		}
		if v := strings.TrimSpace(r.Values["route_mode"]); v != "" {
			cfg.RouteMode = v
		}
		if v := strings.TrimSpace(r.Values["permit_mode"]); v != "" {
			cfg.PermitMode = v
		}
		if v := strings.TrimSpace(r.Values["meeting_keywords"]); v != "" {
			var kws []string
			for _, part := range strings.Split(v, ",") {
				if p := strings.TrimSpace(part); p != "" {
					kws = append(kws, p)
				}
			}
			cfg.Meeting.TitleKeywords = kws
			cfg.Meeting.AutoJoin = true
			cfg.Meeting.AcceptInvites = true
		}
		if _, err := s.store.UpsertBot(cfg); err != nil {
			return &wire.ActionResult{Toast: "保存失败：" + err.Error()}, nil
		}
		s.syncAllRunners()
		return &wire.ActionResult{Toast: "已保存机器人 " + cfg.Name, View: s.buildView()}, nil

	case "toggle_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		cfg, ok := s.store.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人"}, nil
		}
		cfg.Enabled = !cfg.Enabled
		if _, err := s.store.UpsertBot(cfg); err != nil {
			return &wire.ActionResult{Toast: "切换失败：" + err.Error()}, nil
		}
		s.syncAllRunners()
		return &wire.ActionResult{View: s.buildView()}, nil

	case "delete_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		deleted, err := s.store.DeleteBot(botID)
		if err != nil {
			return &wire.ActionResult{Toast: "删除失败：" + err.Error()}, nil
		}
		if !deleted {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView()}, nil
		}
		s.syncAllRunners()
		return &wire.ActionResult{Toast: "已删除机器人 " + botID, View: s.buildView()}, nil

	case "scan_meetings":
		joined := s.meeting.ScanAutoJoin(ctx, s.store.ListBots(), s.clientFor)
		return &wire.ActionResult{Toast: fmt.Sprintf("已检查日历自动入会，本次加入 %d 场会议", joined), View: s.buildView()}, nil
	}

	return &wire.ActionResult{View: s.buildView()}, nil
}

func (s *Service) buildView() *wire.View {
	bots := s.store.ListBots()
	var botItems []wire.Component
	if len(bots) == 0 {
		botItems = append(botItems, wire.Component{
			Type:  wire.ComponentText,
			Style: wire.TextStyleSecondary,
			Text:  "尚未配置飞书机器人。可在下方表单添加多只飞书自建应用机器人，每只拥有独立系统提示词、隔离对话（不进主对话）、L1/L2/L2.5/L3 主动分诊规则与自动参会能力。",
		})
	}
	for _, b := range bots {
		statusText := "已停用"
		tone := "neutral"
		if secErr := s.store.BotSecretError(b.ID); secErr != "" {
			statusText = "密钥错误"
			tone = "negative"
		} else if store.IsSealed(b.AppSecret) || store.IsSealed(b.Meeting.CalendarUserToken) {
			statusText = "凭据已锁定"
			tone = "negative"
		} else if b.Enabled {
			statusText = "连接中"
			tone = "warning"
			if r := s.currentRunner(b.ID); r != nil {
				st := r.conn.State()
				if st.Connected {
					statusText = "已连接"
					tone = "positive"
				} else if st.Error != "" {
					statusText = "异常"
					tone = "negative"
				}
			}
		}
		sub := fmt.Sprintf("AppID: %s · 路由: %s · 规则: %d · 自动参会: %v",
			firstNonEmpty(b.AppID, "-"), b.RouteMode, len(b.Rules), b.Meeting.AutoJoin || b.Meeting.AcceptInvites)
		if b.SystemPrompt != "" {
			sub += " · 提示词: " + clipText(b.SystemPrompt, 32)
		}
		botItems = append(botItems, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "bot-" + b.ID,
			Title:    b.Name + " (" + b.ID + ")",
			Subtitle: sub,
			Badge:    &wire.Badge{Text: statusText, Tone: tone},
			Actions: []wire.RowAction{
				{Title: "启用/停用", Action: wire.Action{ID: "toggle_bot", Values: map[string]string{"bot_id": b.ID}}},
				{Title: "删除", Role: "destructive", Action: wire.Action{ID: "delete_bot", Values: map[string]string{"bot_id": b.ID}}},
			},
		})
	}

	formItems := []wire.Component{
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "bot_id", Label: "Bot ID", Placeholder: "例如 oncall-bot / review-bot"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "name", Label: "机器人名称", Placeholder: "例如 Oncall 排查助手"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "app_id", Label: "飞书 App ID", Placeholder: "cli_xxxxxxxx"},
		{Type: wire.ComponentField, Kind: wire.FieldKindSecret, Name: "app_secret", Label: "飞书 App Secret", Placeholder: "留空则保留原 Secret"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "owner_open_id", Label: "Owner Open ID（可选）", Placeholder: "ou_xxxxxxxx"},
		{Type: wire.ComponentField, Kind: wire.FieldKindMultiline, Name: "system_prompt", Label: "专属系统提示词", Placeholder: "输入该机器人的角色定位、回复风格、诊断纪律…"},
		{
			Type: wire.ComponentField, Name: "route_mode", Label: "会话路由（均不进主对话）", Kind: wire.FieldKindChoice, Value: store.RoutePerThread,
			Choices: []wire.Choice{
				{Value: store.RoutePerThread, Title: "按话题/线程隔离（推荐）"},
				{Value: store.RoutePerChat, Title: "按群/私聊隔离"},
				{Value: store.RouteNewEach, Title: "每次消息新开对话"},
			},
		},
		{
			Type: wire.ComponentField, Name: "permit_mode", Label: "非 Owner 群内 @ 放行策略", Kind: wire.FieldKindChoice, Value: store.PermitAskOwner,
			Choices: []wire.Choice{
				{Value: store.PermitAskOwner, Title: "私聊 Owner 发授权卡（支持本群永久放行）"},
				{Value: store.PermitOwnerOnly, Title: "仅 Owner 可用"},
				{Value: store.PermitAllowAll, Title: "全员放行"},
			},
		},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_keywords", Label: "自动入会标题关键词（逗号分隔，可选）", Placeholder: "例如 评审,复盘,周会"},
		{Type: wire.ComponentField, Kind: wire.FieldKindSecret, Name: "meeting_calendar_user_token", Label: "飞书日历 User Token（自动入会可选）", Placeholder: "留空则保留原令牌（加密保存）"},
		{Type: wire.ComponentButton, Title: "保存并启动机器人", Role: "normal", Action: &wire.Action{ID: "save_bot"}},
	}

	meetings := s.store.ListMeetings("")
	var meetingItems []wire.Component
	if len(meetings) == 0 {
		meetingItems = append(meetingItems, wire.Component{
			Type:  wire.ComponentText,
			Style: wire.TextStyleSecondary,
			Text:  "暂无参会记录。可为任意机器人配置自动参会关键词（或直接邀请机器人入会），同场会议会自动互斥避免 121007 冲突。",
		})
	} else {
		for i, m := range meetings {
			if i >= 10 {
				break
			}
			meetingItems = append(meetingItems, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "mt-" + m.ID,
				Title:    firstNonEmpty(m.Topic, m.MeetingNo, m.MeetingID),
				Subtitle: fmt.Sprintf("Bot: %s · 状态: %s · 字幕行: %d", m.BotID, m.Status, m.LinesCount),
			})
		}
	}
	meetingItems = append(meetingItems, wire.Component{
		Type:   wire.ComponentButton,
		Title:  "立即检查日历自动入会",
		Action: &wire.Action{ID: "scan_meetings"},
	})

	return &wire.View{
		Title: "飞书多机器人",
		Sections: []wire.Section{
			{Key: "bots", Title: fmt.Sprintf("已配置机器人（%d）", len(bots)), Items: botItems},
			{Key: "add_bot", Title: "新增 / 编辑机器人", Items: formItems},
			{Key: "meetings", Title: "飞书会议自动参会", Items: meetingItems},
		},
	}
}
