// Package app implements the feishu-bots Persona extension:
// multi-bot Feishu Open Platform lifecycle, per-bot dedicated system prompt &
// isolated non-main conversation routing, self-agent L1/L2/L2.5/L3 proactive
// engine, non-owner DM approval cards, MCP tools, declarative UI, and calendar/
// invite meeting auto-join.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const ExtensionID = "feishu-bots"

// Service coordinates all running Feishu bot instances.
type Service struct {
	version  string
	manifest json.RawMessage
	logf     func(string, ...any)

	mu       sync.Mutex
	ctx      context.Context
	extHub   *ext.Hub
	store    *store.Store
	hub      *hub.Client
	tracker  *proactive.Tracker
	meeting  *meeting.Manager
	runners  map[string]*botRunner
	seenMsg  map[string]time.Time
	receipts map[string]writeReceipt
}

type writeReceipt struct {
	key    string
	result wire.MCPToolCallResult
}

type hubSecretAdapter struct {
	secrets ext.Secrets
}

func (a hubSecretAdapter) Get(ctx context.Context, key string) (bool, string, error) {
	res, err := a.secrets.Get(ctx, key)
	if err != nil {
		return false, "", err
	}
	return res.Exists, res.Value, nil
}

func (a hubSecretAdapter) PutIfAbsent(ctx context.Context, key, value string) (bool, error) {
	res, err := a.secrets.PutIfAbsent(ctx, key, value)
	if err != nil {
		return false, err
	}
	return res.Created, nil
}

type botRunner struct {
	cfg    store.BotConfig
	client *feishu.Client
	conn   *feishu.Conn
	info   feishu.BotInfo
	cancel context.CancelFunc

	chatMu    sync.Mutex
	chatCache map[string]cachedChat
}

type cachedChat struct {
	info feishu.ChatInfo
	at   time.Time
}

// New constructs a Service backed by manifest and version.
func New(version string, manifest json.RawMessage) *Service {
	return &Service{
		version:  version,
		manifest: manifest,
		logf:     log.Printf,
		tracker:  proactive.NewTracker(),
		runners:  map[string]*botRunner{},
		seenMsg:  map[string]time.Time{},
		receipts: map[string]writeReceipt{},
	}
}

// Program wires the Service into Persona's official Go extension SDK.
func (s *Service) Program() ext.Program {
	return ext.Program{
		ID:       ExtensionID,
		Version:  s.version,
		Manifest: s.manifest,
		Init:     s.init,
		Namespaces: map[string]ext.Handler{
			ext.MCPToolsNamespace: s.handleMCPTools,
		},
		UI: map[string]ext.Page{
			ExtensionID: {
				Render: s.renderUI,
				Action: s.actionUI,
			},
		},
		Schedules: map[string]ext.ScheduleRunner{
			"meeting-auto-join": s.runMeetingSchedule,
		},
	}
}

func (s *Service) init(ctx context.Context, in *ext.Init, extHub *ext.Hub) (map[string]any, error) {
	dataDir := in.Info().DataDir
	if strings.TrimSpace(dataDir) == "" {
		dataDir = ext.Env().Data
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("feishu-bots: missing extension data directory")
	}
	st, err := store.Open(dataDir)
	if err != nil {
		return nil, err
	}

	fallbackKey := ""
	if in != nil && in.Secrets != nil {
		fallbackKey = in.Secrets[store.SecretKeyName]
	}
	if fallbackKey == "" {
		fallbackKey = ext.Env().Secrets[store.SecretKeyName]
	}
	if fallbackKey != "" {
		if kr, kerr := store.NewKeyRing(fallbackKey); kerr == nil {
			if serr := st.SetKeyRing(kr); serr != nil {
				s.logf("feishu-bots: keyring setup warning: %v", serr)
			}
		} else {
			s.logf("feishu-bots: invalid bot_secrets_key: %v", kerr)
		}
	} else if st.HasSealedSecrets() && extHub != nil {
		if kr, kerr := store.EnsureKeyRing(ctx, hubSecretAdapter{secrets: extHub.Secrets()}, ""); kerr == nil && kr != nil {
			if serr := st.SetKeyRing(kr); serr != nil {
				s.logf("feishu-bots: keyring setup warning: %v", serr)
			}
		}
	}

	hubURL, hubToken := in.Hub.URL, in.Hub.Token
	if hubURL == "" || hubToken == "" {
		env := ext.Env()
		if hubURL == "" {
			hubURL = env.HubURL
		}
		if hubToken == "" {
			hubToken = env.HubToken
		}
	}
	hc := hub.New(hubURL, hubToken)

	s.mu.Lock()
	s.ctx = ctx
	s.extHub = extHub
	s.store = st
	s.hub = hc
	s.meeting = meeting.NewManager(st, hc, s.logf)
	s.mu.Unlock()

	s.syncAllRunners()
	go s.dynamicJoinPollLoop(ctx)

	return nil, nil
}

func (s *Service) syncAllRunners() {
	if s.store == nil {
		return
	}
	bots := s.store.ListBots()
	want := map[string]store.BotConfig{}
	for _, b := range bots {
		if b.Enabled && b.AppID != "" && b.AppSecret != "" && !store.IsSealed(b.AppSecret) && s.store.BotSecretError(b.ID) == "" {
			want[b.ID] = b
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.runners {
		next, ok := want[id]
		if !ok || r.cfg.AppID != next.AppID || r.cfg.AppSecret != next.AppSecret || r.cfg.Domain != next.Domain {
			r.cancel()
			delete(s.runners, id)
		} else {
			r.cfg = next
		}
	}
	if s.ctx == nil {
		return
	}
	for id, cfg := range want {
		if _, exists := s.runners[id]; exists {
			continue
		}
		s.startRunnerLocked(cfg)
	}
}

func (s *Service) startRunnerLocked(cfg store.BotConfig) {
	rctx, cancel := context.WithCancel(s.ctx)
	client := feishu.NewClient(cfg.AppID, cfg.AppSecret, cfg.Domain)
	runner := &botRunner{
		cfg:       cfg,
		client:    client,
		cancel:    cancel,
		chatCache: map[string]cachedChat{},
	}
	runner.conn = feishu.NewConn(client, func(ctx context.Context, payload []byte) (any, error) {
		return s.onFeishuPayload(ctx, runner, payload)
	}, s.logf)
	s.runners[cfg.ID] = runner

	go func() {
		infoCtx, infoCancel := context.WithTimeout(rctx, 10*time.Second)
		if info, err := client.BotInfo(infoCtx); err == nil {
			runner.chatMu.Lock()
			runner.info = info
			runner.chatMu.Unlock()
			if s.meeting != nil {
				s.meeting.SetBotIdentity(cfg.ID, info.OpenID, info.AppName)
			}
		}
		infoCancel()
		runner.conn.Run(rctx)
	}()
}

func (s *Service) currentRunner(botID string) *botRunner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runners[botID]
}

func (s *Service) clientFor(bot store.BotConfig) *feishu.Client {
	if r := s.currentRunner(bot.ID); r != nil {
		return r.client
	}
	if bot.AppID == "" || bot.AppSecret == "" || store.IsSealed(bot.AppSecret) {
		return nil
	}
	if s.store != nil && s.store.BotSecretError(bot.ID) != "" {
		return nil
	}
	return feishu.NewClient(bot.AppID, bot.AppSecret, bot.Domain)
}

func (s *Service) dedupe(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.seenMsg) > 1000 {
		cutoff := now.Add(-15 * time.Minute)
		for k, t := range s.seenMsg {
			if t.Before(cutoff) {
				delete(s.seenMsg, k)
			}
		}
	}
	if _, ok := s.seenMsg[key]; ok {
		return false
	}
	s.seenMsg[key] = now
	return true
}

func (s *Service) onFeishuPayload(ctx context.Context, runner *botRunner, payload []byte) (any, error) {
	var env feishu.EventEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, err
	}
	switch env.Header.EventType {
	case "im.message.receive_v1":
		var ev feishu.MessageEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		if ev.Message.MessageID == "" || !s.dedupe(runner.cfg.ID+":msg:"+ev.Message.MessageID) {
			return nil, nil
		}
		go s.handleMessageEvent(runner, ev)
		return nil, nil

	case "im.chat.member.bot.added_v1":
		var ev feishu.BotAddedEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		if ev.ChatID != "" && s.dedupe(runner.cfg.ID+":join:"+ev.ChatID) {
			go s.handleBotAdded(runner, ev.ChatID)
		}
		return nil, nil

	case "vc.bot.meeting_invited_v1":
		var ev feishu.MeetingInvitedEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		if ev.CallID != "" && s.dedupe(runner.cfg.ID+":mt:"+ev.CallID) {
			go func() {
				cfg, ok := s.store.GetBot(runner.cfg.ID)
				if !ok {
					cfg = runner.cfg
				}
				jctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if _, err := s.meeting.JoinByInvite(jctx, cfg, runner.client, ev); err != nil {
					s.logf("feishu-bots [%s]: meeting invite error: %v", cfg.ID, err)
				}
			}()
		}
		return nil, nil

	case "vc.bot.meeting_ended_v1":
		var ev feishu.MeetingEndedEvent
		if err := json.Unmarshal(env.Event, &ev); err == nil && ev.MeetingID != "" {
			s.meeting.OnMeetingEnded(ev.MeetingID)
		}
		return nil, nil

	case "vc.bot.meeting_activity_v1":
		ev, err := feishu.ParseMeetingActivityEvent(env.Header.EventID, env.Event)
		if err != nil {
			return nil, err
		}
		if ev.MeetingID != "" && s.meeting != nil {
			runner.chatMu.Lock()
			botOpenID := runner.info.OpenID
			botAppName := runner.info.AppName
			runner.chatMu.Unlock()
			go s.meeting.OnMeetingActivity(runner.cfg.ID, botOpenID, botAppName, ev)
		}
		return nil, nil

	case "card.action.trigger":
		var ev feishu.CardActionEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		return s.handleCardAction(ctx, runner, ev), nil
	}
	return nil, nil
}

func (s *Service) getChatInfo(ctx context.Context, runner *botRunner, chatID string) feishu.ChatInfo {
	runner.chatMu.Lock()
	if c, ok := runner.chatCache[chatID]; ok && time.Since(c.at) < 10*time.Minute {
		runner.chatMu.Unlock()
		return c.info
	}
	runner.chatMu.Unlock()

	info, err := runner.client.GetChat(ctx, chatID)
	if err != nil {
		return feishu.ChatInfo{ChatID: chatID}
	}
	runner.chatMu.Lock()
	runner.chatCache[chatID] = cachedChat{info: info, at: time.Now()}
	runner.chatMu.Unlock()
	return info
}

func (s *Service) handleMessageEvent(runner *botRunner, ev feishu.MessageEvent) {
	cfg, ok := s.store.GetBot(runner.cfg.ID)
	if !ok || !cfg.Enabled {
		return
	}
	senderOpenID := ev.Sender.SenderID.OpenID
	isBotSender := strings.ToLower(ev.Sender.SenderType) == "app" || strings.ToLower(ev.Sender.SenderType) == "bot"
	rawText := feishu.ExtractMessageText(ev.Message.MessageType, ev.Message.Content)

	runner.chatMu.Lock()
	botOpenID := runner.info.OpenID
	runner.chatMu.Unlock()

	mentionedBot := false
	var mentionKeys []string
	for _, m := range ev.Message.Mentions {
		mentionKeys = append(mentionKeys, m.Key)
		if botOpenID != "" && m.ID.OpenID == botOpenID {
			mentionedBot = true
		}
	}
	text := feishu.StripMentionKeys(rawText, mentionKeys)
	if text == "" {
		text = rawText
	}

	isDM := ev.Message.ChatType == "p2p"
	isOwner := cfg.OwnerOpenID == "" || senderOpenID == cfg.OwnerOpenID

	// Slash commands (always owner-only).
	if isOwner && (isDM || mentionedBot) && strings.HasPrefix(text, "/") {
		if s.handleSlashCommand(cfg, runner, ev, text) {
			return
		}
	}

	// Direct message or explicit @mention -> passive interactive response.
	if isDM || mentionedBot {
		if isBotSender {
			return
		}
		if !isOwner {
			if !s.authorizeNonOwner(cfg, runner, ev, text) {
				return
			}
		}
		s.runInteractiveTurn(cfg, runner, ev, text)
		return
	}

	// Unmentioned group message -> proactive L1/L2/L2.5/L3 rule engine.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	chat := s.getChatInfo(ctx, runner, ev.Message.ChatID)
	cancel()
	mr := proactive.MatchRule(cfg, chat, text, isBotSender, false)
	if !mr.Matched {
		return
	}
	release, admitted := s.tracker.TryStart(cfg.ID, chat.ChatID, mr.Rule.ID, mr.Mode, text, mr.Rule.EffectiveCooldown(), false)
	if !admitted {
		return
	}
	s.runProactiveTurn(cfg, runner, chat, ev.Message.MessageID, ev.Message.ThreadID, ev.Message.RootID, text, mr, release)
}

func (s *Service) handleBotAdded(runner *botRunner, chatID string) {
	cfg, ok := s.store.GetBot(runner.cfg.ID)
	if !ok || !cfg.Enabled {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	chat := s.getChatInfo(ctx, runner, chatID)
	msgs, _ := runner.client.ListChatMessages(ctx, chatID, 15)
	cancel()

	mr := proactive.MatchRule(cfg, chat, "", false, true)
	if !mr.Matched {
		return
	}
	release, admitted := s.tracker.TryStart(cfg.ID, chat.ChatID, mr.Rule.ID, mr.Mode, "", mr.Rule.EffectiveCooldown(), true)
	if !admitted {
		return
	}

	var lines []string
	var anchorMsgID, anchorThreadID, anchorRootID string
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		t := feishu.ExtractMessageText(m.MsgType, m.Body.Content)
		if t != "" {
			lines = append(lines, t)
			if anchorMsgID == "" {
				anchorMsgID = m.MessageID
				anchorThreadID = m.ThreadID
				anchorRootID = m.RootID
			}
		}
	}
	contextText := strings.Join(lines, "\n")
	if contextText == "" {
		contextText = "(Bot joined group: " + chat.Name + ")"
	}
	s.runProactiveTurn(cfg, runner, chat, anchorMsgID, anchorThreadID, anchorRootID, contextText, mr, release)
}

func (s *Service) dynamicJoinPollLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		s.pollDynamicJoins(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) pollDynamicJoins(ctx context.Context) {
	if s.store == nil {
		return
	}
	for _, cfg := range s.store.ListBots() {
		if !cfg.Enabled {
			continue
		}
		hasJoinRule := false
		for _, r := range cfg.Rules {
			if r.Enabled && r.TriggerOnJoin {
				hasJoinRule = true
				break
			}
		}
		if !hasJoinRule {
			continue
		}
		runner := s.currentRunner(cfg.ID)
		if runner == nil {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		chats, _, err := runner.client.ListChats(pctx, "")
		cancel()
		if err != nil {
			continue
		}
		ids := make([]string, 0, len(chats))
		for _, c := range chats {
			ids = append(ids, c.ChatID)
		}
		newly, _, err := s.store.MarkChatsSeen(cfg.ID, ids)
		if err != nil {
			continue
		}
		for _, cid := range newly {
			if s.dedupe(cfg.ID + ":join:" + cid) {
				go s.handleBotAdded(runner, cid)
			}
		}
	}
}

func (s *Service) handleSlashCommand(cfg store.BotConfig, runner *botRunner, ev feishu.MessageEvent, text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	routeKey := routeKeyFor(cfg.RouteMode, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.RootID, ev.Message.MessageID)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	switch cmd {
	case "/clear", "/new":
		_ = s.store.DeleteSession(cfg.ID, routeKey)
		_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("已清空当前机器人会话上下文，下一条消息将开启新的独立对话（不进入主对话）。"), ev.Message.ThreadID != "", "")
		return true
	case "/stop", "/abort":
		if sess, ok := s.store.GetSession(cfg.ID, routeKey); ok && s.hub != nil {
			_ = s.hub.Interrupt(ctx, hub.SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID})
			_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("已发送中断信号。"), ev.Message.ThreadID != "", "")
		} else {
			_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("当前没有运行中的会话。"), ev.Message.ThreadID != "", "")
		}
		return true
	case "/status":
		st := runner.conn.State()
		summary := fmt.Sprintf("Bot: %s (%s)\n路由模式: %s（独立非主对话）\n放行模式: %s\n规则数: %d | 默认L1预研: %v\n自动入会: %v | 接收邀请: %v | 会中问答: %v\n长连接: %v",
			cfg.Name, cfg.ID, cfg.RouteMode, cfg.PermitMode, len(cfg.Rules), cfg.DefaultShadow, cfg.Meeting.AutoJoin, cfg.Meeting.AcceptInvites, cfg.Meeting.QAEnabled, st.Connected)
		_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent(summary), ev.Message.ThreadID != "", "")
		return true
	case "/permit":
		if len(fields) >= 2 {
			switch strings.ToLower(fields[1]) {
			case "allow_chat":
				_ = s.store.GrantPermit(cfg.ID, ev.Message.ChatID, "")
				_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("已对本群永久放行非 Owner 成员 @ 本机器人。"), ev.Message.ThreadID != "", "")
				return true
			}
		}
		return false
	}
	return false
}

func (s *Service) authorizeNonOwner(cfg store.BotConfig, runner *botRunner, ev feishu.MessageEvent, text string) bool {
	switch cfg.PermitMode {
	case store.PermitAllowAll:
		return true
	case store.PermitOwnerOnly:
		return false
	default: // PermitAskOwner
		if s.store.IsPermitted(cfg.ID, ev.Message.ChatID, ev.Sender.SenderID.OpenID) {
			return true
		}
		if cfg.OwnerOpenID == "" {
			return false
		}
		pm, err := s.store.SavePendingPermit(store.PendingPermit{
			BotID:        cfg.ID,
			ChatID:       ev.Message.ChatID,
			ThreadID:     ev.Message.ThreadID,
			RootID:       ev.Message.RootID,
			MessageID:    ev.Message.MessageID,
			SenderOpenID: ev.Sender.SenderID.OpenID,
			Text:         text,
		})
		if err != nil {
			return false
		}
		card := feishu.BuildMarkdownCard(
			"群成员请求授权 · "+cfg.Name,
			"orange",
			fmt.Sprintf("**发送者**：`%s`\n**群 ID**：`%s`\n**消息内容**：\n> %s", pm.SenderOpenID, pm.ChatID, clipText(pm.Text, 400)),
			feishu.CardButton{Text: "本次允许", Type: "primary", Value: map[string]string{"action": "permit_once", "id": pm.ID}},
			feishu.CardButton{Text: "永远允许此人", Type: "default", Value: map[string]string{"action": "permit_user", "id": pm.ID}},
			feishu.CardButton{Text: "本群永久放行", Type: "default", Value: map[string]string{"action": "permit_chat", "id": pm.ID}},
			feishu.CardButton{Text: "拒绝", Type: "danger", Value: map[string]string{"action": "permit_deny", "id": pm.ID}},
		)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _ = runner.client.SendMessage(ctx, "open_id", cfg.OwnerOpenID, "interactive", card, "pm-"+pm.ID)
		cancel()
		return false
	}
}

func (s *Service) runInteractiveTurn(cfg store.BotConfig, runner *botRunner, ev feishu.MessageEvent, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	reactionID, _ := runner.client.AddReaction(ctx, ev.Message.MessageID, "OnIt")
	defer func() {
		if reactionID != "" {
			_ = runner.client.DeleteReaction(context.Background(), ev.Message.MessageID, reactionID)
		}
	}()

	// Recall any L1 shadow briefs cached for this chat / thread / quoted message.
	briefs := s.store.RecallShadowBriefs(cfg.ID, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.ParentID, ev.Message.RootID, time.Now())

	routeKey := routeKeyFor(cfg.RouteMode, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.RootID, ev.Message.MessageID)
	prompt := buildBotPrompt(cfg, text, "", briefs, "")

	var progressMsgID string
	inThread := ev.Message.ThreadID != ""
	answer, err := s.executeConversationTurn(ctx, cfg, routeKey, prompt, ev.Message.MessageID, func(elapsed time.Duration) {
		card := feishu.BuildMarkdownCard(cfg.Name+" · 排查中", "blue", fmt.Sprintf("正在处理中（已耗时 %ds），完成后将在此更新结果。", int(elapsed.Seconds())))
		if mid, rerr := runner.client.ReplyMessage(ctx, ev.Message.MessageID, "interactive", card, inThread, "prog-"+ev.Message.MessageID); rerr == nil {
			progressMsgID = mid
		}
	})
	if err != nil {
		errCard := feishu.BuildMarkdownCard(cfg.Name+" · 处理失败", "red", "执行失败："+err.Error())
		if progressMsgID != "" {
			_ = runner.client.UpdateCard(ctx, progressMsgID, errCard)
		} else {
			_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "interactive", errCard, inThread, "err-"+ev.Message.MessageID)
		}
		return
	}

	if ev.Message.ChatType != "p2p" {
		answer = proactive.SanitizeOutbound(answer)
	}
	card := feishu.BuildMarkdownCard(cfg.Name, "blue", answer)
	if progressMsgID != "" {
		_ = runner.client.UpdateCard(ctx, progressMsgID, card)
	} else {
		_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "interactive", card, inThread, "ans-"+ev.Message.MessageID)
	}
	_, _ = runner.client.AddReaction(ctx, ev.Message.MessageID, "DONE")
}

func (s *Service) runProactiveTurn(cfg store.BotConfig, runner *botRunner, chat feishu.ChatInfo, msgID, threadID, rootID, text string, mr proactive.MatchResult, release func(bool)) {
	replied := false
	defer func() { release(replied) }()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	var modeInstruction string
	switch mr.Mode {
	case store.ModeShadow:
		modeInstruction = "L1 SILENT SHADOW RESEARCH: Investigate silently and return a concise structured brief (root cause hypothesis, verified evidence, next check). Do not address the group directly."
	case store.ModeConfirm:
		modeInstruction = "L2 DRAFT FOR OWNER CONFIRMATION: Investigate silently and write a concise, ready-to-post group reply. Never expose secrets or local filesystem paths."
	case store.ModeTriage:
		modeInstruction = "L2.5 SMART TRIAGE: Investigate silently. If this is noise, casual chatter, already handled, or you have no actionable verified insight, output strictly `NO_REPLY`. Otherwise output a concise, high-signal conclusion card body."
	default:
		modeInstruction = "L3 AUTO REPLY: Answer concisely and accurately based on verified evidence."
	}
	if strings.TrimSpace(mr.Rule.Prompt) != "" {
		modeInstruction += "\nRule Instructions: " + strings.TrimSpace(mr.Rule.Prompt)
	}

	prompt := buildBotPrompt(cfg, text, modeInstruction, nil, chat.Name)
	routeKey := fmt.Sprintf("proactive:%s:%s:%s", mr.Mode, chat.ChatID, firstNonEmpty(threadID, rootID, msgID))

	answer, err := s.executeConversationTurn(ctx, cfg, routeKey, prompt, msgID, nil)
	if err != nil {
		s.logf("feishu-bots [%s]: proactive (%s) failed: %v", cfg.ID, mr.Mode, err)
		return
	}
	sanitized := proactive.SanitizeOutbound(answer)

	// Always cache L1/L2 conclusions for subsequent 3-layer @mention recall.
	if mr.Mode == store.ModeShadow || mr.Mode == store.ModeConfirm {
		_ = s.store.AddShadowBrief(store.ShadowBrief{
			BotID:           cfg.ID,
			ChatID:          chat.ChatID,
			ThreadID:        threadID,
			SourceMessageID: msgID,
			RootMessageID:   rootID,
			RuleID:          mr.Rule.ID,
			SourceSnippet:   clipText(text, 200),
			Analysis:        clipText(sanitized, 2000),
		})
	}

	switch mr.Mode {
	case store.ModeShadow:
		// Zero group disturbance.
		return

	case store.ModeConfirm:
		if cfg.OwnerOpenID == "" || proactive.IsNoReply(sanitized) {
			return
		}
		replyInThread := threadID != "" || chat.ChatMode == "topic"
		cf, err := s.store.SaveConfirm(store.PendingConfirm{
			BotID:           cfg.ID,
			ChatID:          chat.ChatID,
			ThreadID:        threadID,
			SourceMessageID: msgID,
			ReplyInThread:   replyInThread,
			Title:           cfg.Name + " · 群回复确认",
			Draft:           sanitized,
		})
		if err != nil {
			return
		}
		card := feishu.BuildMarkdownCard(
			fmt.Sprintf("L2 外发确认 · %s (%s)", cfg.Name, firstNonEmpty(chat.Name, chat.ChatID)),
			"orange",
			sanitized,
			feishu.CardButton{Text: "发送到原群", Type: "primary", Value: map[string]string{"action": "confirm_send", "id": cf.ID}},
			feishu.CardButton{Text: "忽略", Type: "default", Value: map[string]string{"action": "confirm_dismiss", "id": cf.ID}},
		)
		_, _ = runner.client.SendMessage(ctx, "open_id", cfg.OwnerOpenID, "interactive", card, "cf-"+cf.ID)
		replied = true

	case store.ModeTriage:
		if proactive.IsNoReply(sanitized) {
			return
		}
		// Match self-agent fix(161d2c7): in normal groups, quote-reply into main chat stream unless already in a thread or topic group.
		replyInThread := threadID != "" || chat.ChatMode == "topic"
		card := feishu.BuildMarkdownCard(cfg.Name+" · 智能分诊", "blue", sanitized)
		if msgID != "" {
			_, err = runner.client.ReplyMessage(ctx, msgID, "interactive", card, replyInThread, "tri-"+msgID)
		} else {
			_, err = runner.client.SendMessage(ctx, "chat_id", chat.ChatID, "interactive", card, "tri-"+store.NewID("j"))
		}
		if err == nil {
			replied = true
		}

	case store.ModeReply:
		if proactive.IsNoReply(sanitized) {
			return
		}
		replyInThread := threadID != "" || chat.ChatMode == "topic"
		card := feishu.BuildMarkdownCard(cfg.Name, "blue", sanitized)
		if msgID != "" {
			_, err = runner.client.ReplyMessage(ctx, msgID, "interactive", card, replyInThread, "rep-"+msgID)
		} else {
			_, err = runner.client.SendMessage(ctx, "chat_id", chat.ChatID, "interactive", card, "rep-"+store.NewID("j"))
		}
		if err == nil {
			replied = true
		}
	}
}

func (s *Service) handleCardAction(ctx context.Context, runner *botRunner, ev feishu.CardActionEvent) any {
	cfg, ok := s.store.GetBot(runner.cfg.ID)
	if !ok {
		return toastResp("机器人配置不存在")
	}
	if cfg.OwnerOpenID != "" && ev.Operator.OpenID != cfg.OwnerOpenID {
		return toastResp("仅机器人 Owner 可操作此卡片")
	}
	act := ev.Action.Value["action"]
	id := ev.Action.Value["id"]

	switch act {
	case "confirm_send":
		cf, ok, _ := s.store.ClaimConfirm(id, "sent")
		if !ok {
			return toastResp("该确认草稿已处理")
		}
		go func() {
			sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			card := feishu.BuildMarkdownCard(cfg.Name, "blue", cf.Draft)
			if cf.SourceMessageID != "" {
				_, _ = runner.client.ReplyMessage(sctx, cf.SourceMessageID, "interactive", card, cf.ReplyInThread, "cf-out-"+cf.ID)
			} else {
				_, _ = runner.client.SendMessage(sctx, "chat_id", cf.ChatID, "interactive", card, "cf-out-"+cf.ID)
			}
			if ev.Context.OpenMessageID != "" {
				done := feishu.BuildMarkdownCard("已发送到原群 · "+cfg.Name, "green", cf.Draft)
				_ = runner.client.UpdateCard(sctx, ev.Context.OpenMessageID, done)
			}
		}()
		return toastResp("正在发送到原群…")

	case "confirm_dismiss":
		cf, ok, _ := s.store.ClaimConfirm(id, "dismissed")
		if !ok {
			return toastResp("该确认草稿已处理")
		}
		if ev.Context.OpenMessageID != "" {
			go func() {
				sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				done := feishu.BuildMarkdownCard("已忽略 · "+cfg.Name, "grey", cf.Draft)
				_ = runner.client.UpdateCard(sctx, ev.Context.OpenMessageID, done)
			}()
		}
		return toastResp("已忽略")

	case "permit_once", "permit_user", "permit_chat":
		pm, ok, _ := s.store.ClaimPendingPermit(id, "allowed")
		if !ok {
			return toastResp("该授权请求已处理")
		}
		if act == "permit_user" {
			_ = s.store.GrantPermit(cfg.ID, "", pm.SenderOpenID)
		} else if act == "permit_chat" {
			_ = s.store.GrantPermit(cfg.ID, pm.ChatID, "")
		}
		go func() {
			var replay feishu.MessageEvent
			replay.Sender.SenderID.OpenID = pm.SenderOpenID
			replay.Sender.SenderType = "user"
			replay.Message.MessageID = pm.MessageID
			replay.Message.ChatID = pm.ChatID
			replay.Message.ThreadID = pm.ThreadID
			replay.Message.RootID = pm.RootID
			replay.Message.ChatType = "group"
			s.runInteractiveTurn(cfg, runner, replay, pm.Text)
		}()
		return toastResp("已放行，正在处理原消息…")

	case "permit_deny":
		_, ok, _ := s.store.ClaimPendingPermit(id, "denied")
		if !ok {
			return toastResp("该授权请求已处理")
		}
		return toastResp("已拒绝")
	}
	return toastResp("未知操作")
}

func toastResp(msg string) map[string]any {
	return map[string]any{
		"toast": map[string]string{
			"type":    "info",
			"content": msg,
		},
	}
}

func (s *Service) executeConversationTurn(ctx context.Context, cfg store.BotConfig, routeKey, prompt, msgID string, onProgress func(time.Duration)) (string, error) {
	if s.hub == nil || !s.hub.Ready() {
		return "", errors.New("persona hub API token unavailable (grant assistant.ask, agents.read, agents.control)")
	}
	clientMsgID := ""
	if msgID != "" {
		clientMsgID = "feishubots-" + cfg.ID + "-" + msgID
	}

	if cfg.RouteMode != store.RouteNewEach {
		if existing, ok := s.store.GetSession(cfg.ID, routeKey); ok && existing.SessionID != "" {
			ref := hub.SessionRef{MachineID: existing.MachineID, SessionID: existing.SessionID}
			if err := s.hub.SendMessage(ctx, ref, prompt, clientMsgID); err == nil {
				_ = s.store.SaveSession(existing)
				return s.hub.WaitForAnswer(ctx, ref, clientMsgID, 2*time.Second, onProgress)
			}
			// Fall through to open a fresh isolated conversation if the old session expired.
		}
	}

	ref, err := s.hub.StartConversation(ctx, hub.StartRequest{
		Prompt:    prompt,
		Space:     cfg.Space,
		Launcher:  cfg.Launcher,
		MachineID: cfg.MachineID,
	})
	if err != nil {
		return "", err
	}
	if cfg.RouteMode != store.RouteNewEach {
		_ = s.store.SaveSession(store.SessionBinding{
			BotID:     cfg.ID,
			RouteKey:  routeKey,
			MachineID: ref.MachineID,
			SessionID: ref.SessionID,
		})
	}
	return s.hub.WaitForAnswer(ctx, ref, "", 2*time.Second, onProgress)
}

func buildBotPrompt(cfg store.BotConfig, userText, modeInstruction string, briefs []store.ShadowBrief, chatName string) string {
	var sb strings.Builder
	sb.WriteString("<persona-context kind=\"instructions\" title=\"Feishu Bot: ")
	sb.WriteString(cfg.Name)
	sb.WriteString("\">\n")
	sb.WriteString("You are operating as the dedicated Feishu bot \"")
	sb.WriteString(cfg.Name)
	sb.WriteString("\" (bot_id=")
	sb.WriteString(cfg.ID)
	sb.WriteString(") in an isolated non-main conversation.\n")
	if chatName != "" {
		sb.WriteString("Feishu Group: ")
		sb.WriteString(chatName)
		sb.WriteString("\n")
	}
	if strings.TrimSpace(cfg.SystemPrompt) != "" {
		sb.WriteString("\n[Bot Dedicated System Prompt]\n")
		sb.WriteString(strings.TrimSpace(cfg.SystemPrompt))
		sb.WriteString("\n")
	}
	if modeInstruction != "" {
		sb.WriteString("\n[Mode Directives]\n")
		sb.WriteString(modeInstruction)
		sb.WriteString("\n")
	}
	if len(briefs) > 0 {
		sb.WriteString("\n<shadow-triage-cache>\n")
		sb.WriteString("Recent silent L1 background research cached for this chat:\n")
		for _, b := range briefs {
			sb.WriteString("- [")
			sb.WriteString(b.CreatedAt.Format(time.RFC3339))
			sb.WriteString("] ")
			sb.WriteString(b.Analysis)
			sb.WriteString("\n")
		}
		sb.WriteString("</shadow-triage-cache>\n")
	}
	sb.WriteString("</persona-context>\n\n")
	sb.WriteString(userText)
	return sb.String()
}

func routeKeyFor(mode, chatID, threadID, rootID, msgID string) string {
	switch mode {
	case store.RoutePerChat:
		return "chat:" + chatID
	case store.RouteNewEach:
		return "msg:" + msgID
	default:
		if threadID != "" {
			return "thread:" + chatID + ":" + threadID
		}
		if rootID != "" {
			return "root:" + chatID + ":" + rootID
		}
		return "chat:" + chatID
	}
}

func (s *Service) runMeetingSchedule(ctx context.Context, _ *ext.Hub, _ wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	if s.store == nil || s.meeting == nil {
		return wire.ScheduleRunResult{}, nil
	}
	s.meeting.ScanAutoJoin(ctx, s.store.ListBots(), s.clientFor)
	return wire.ScheduleRunResult{}, nil
}

func clipText(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "…"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
