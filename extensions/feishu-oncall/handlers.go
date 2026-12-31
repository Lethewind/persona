package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	extID         = "feishu-oncall"
	agentSourceID = "feishu-oncall"
	agentProvider = "feishu_oncall"

	navPageID      = "feishu-oncall"
	overviewCardID = "feishu-oncall-card"
)

var mcpToolIDs = []string{
	diagnosticTool,
	"feishuoncall_health",
	"feishuoncall_cases",
	"feishuoncall_report",
	"feishuoncall_dispatch",
	"feishuoncall_invite_and_dispatch",
	"feishuoncall_bind_session",
	"feishuoncall_complete",
	"feishuoncall_set_status",
	"feishuoncall_reply",
	"feishuoncall_policy_get",
	"feishuoncall_policy_update",
}

type extensionApp struct {
	name              string
	cfg               extConfig
	store             *oncallStore
	bot               *feishuBot
	udsServer         *udsMCPServer
	policyLoader      *mentionPolicyLoader
	dbReader          archiveDBReader
	feishu            feishuBridge
	watcher           *mentionWatcher
	progressSyncer    *progressSyncer
	inviteSettleDelay time.Duration
	disableConsumers  bool
	customBotLarkAPI  larkAPIFn

	mu               sync.Mutex
	hub              *ext.Hub
	startedAt        time.Time
	readAt           map[string]int64
	sentClientIDs    map[string]map[string]any
	sentClientOrder  []string
	doneRequestIDs   map[string]wire.MCPToolCallResult
	doneRequestOrder []string
	inflightRequests map[string]*mcpInflight
	lastDigest       string
	lastBadge        string
}

const maxIdempotencyEntries = 1024

type mcpInflight struct {
	done   chan struct{}
	result wire.MCPToolCallResult
	err    error
}

func (a *extensionApp) rememberDoneRequestLocked(key string, res wire.MCPToolCallResult) {
	if _, exists := a.doneRequestIDs[key]; !exists {
		a.doneRequestOrder = append(a.doneRequestOrder, key)
	}
	a.doneRequestIDs[key] = res
	for len(a.doneRequestOrder) > maxIdempotencyEntries {
		old := a.doneRequestOrder[0]
		a.doneRequestOrder = a.doneRequestOrder[1:]
		delete(a.doneRequestIDs, old)
	}
}

func (a *extensionApp) rememberSentClientLocked(key string, out map[string]any) {
	if _, exists := a.sentClientIDs[key]; !exists {
		a.sentClientOrder = append(a.sentClientOrder, key)
	}
	a.sentClientIDs[key] = out
	for len(a.sentClientOrder) > maxIdempotencyEntries {
		old := a.sentClientOrder[0]
		a.sentClientOrder = a.sentClientOrder[1:]
		delete(a.sentClientIDs, old)
	}
}

func newExtensionApp(name string) *extensionApp {
	cfg := defaultExtConfig()
	return &extensionApp{
		name:              name,
		cfg:               cfg,
		policyLoader:      newMentionPolicyLoader(cfg.MentionPolicyPath),
		dbReader:          newSQLitePyReader(),
		feishu:            newCLIFeishuBridge(),
		inviteSettleDelay: defaultInviteSettleDelay,
		readAt:            map[string]int64{},
		sentClientIDs:     map[string]map[string]any{},
		doneRequestIDs:    map[string]wire.MCPToolCallResult{},
	}
}

func (a *extensionApp) close() {
	a.mu.Lock()
	uds := a.udsServer
	bot := a.bot
	store := a.store
	a.udsServer = nil
	a.bot = nil
	a.store = nil
	a.mu.Unlock()
	if uds != nil {
		uds.Stop()
	}
	if bot != nil {
		bot.Stop()
	}
	if store != nil {
		_ = store.Close()
	}
}

func (a *extensionApp) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	cfg := defaultExtConfig()
	if in != nil {
		if err := in.Config(&cfg); err != nil || strings.TrimSpace(string(in.InitializeParams.Config)) == "null" {
			return nil, fmt.Errorf("invalid extension configuration")
		}
	}
	cfg.normalize()
	if err := cfg.validateWorkflow(); err != nil {
		return nil, err
	}
	policyLoader := newMentionPolicyLoader(cfg.MentionPolicyPath)
	policyLoader.SetExtraBlockedIDs(cfg.ParsedBlockedChatIDs())
	policyLoader.SetExtraAllowedIDs(cfg.ParsedAllowedChatIDs())
	if err := policyLoader.ValidateInitial(a.currentPolicyLoader()); err != nil {
		return nil, err
	}
	if err := ensureDataDirs(cfg.effectiveDataDir()); err != nil {
		return nil, err
	}
	matcher, err := cfg.alertMatcher()
	if err != nil {
		return nil, err
	}
	if _, err := cfg.adapters(); err != nil {
		return nil, err
	}
	if _, _, err := cfg.groupRoutes(); err != nil {
		return nil, err
	}
	if res := resolveExtensionHome(); res.LegacyFallback {
		log.Printf("[feishu-oncall] compat: PERSONA_EXTENSION_DATA has no existing state in non-sandbox mode; reusing legacy user home directory (migrate to PERSONA_EXTENSION_DATA when ready)")
	}

	a.mu.Lock()
	prevUDS := a.udsServer
	prevBot := a.bot
	prevStore := a.store
	disableConsumers := a.disableConsumers
	customBotAPI := a.customBotLarkAPI
	if a.dbReader == nil {
		a.dbReader = newSQLitePyReader()
	}
	if a.feishu == nil {
		a.feishu = newCLIFeishuBridge()
	}
	a.mu.Unlock()

	if prevUDS != nil {
		prevUDS.Stop()
	}
	if prevBot != nil {
		prevBot.Stop()
	}
	if prevStore != nil {
		_ = prevStore.Close()
	}

	store, err := openOncallStore(cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("open oncall.db: %w", err)
	}
	store.matcher = matcher
	ensurePublicMemoryFiles(cfg.effectiveDataDir(), store)

	bot := newFeishuBot(store, cfg, nil)
	if hub != nil {
		bot.sender = newMainAgentEventSender(hub)
		bot.nodeCall = hub.NodesCall
	}
	bot.policyLoader = policyLoader
	bot.bridge = a.currentFeishuBridge()
	bot.disableConsumers = disableConsumers
	bot.customLarkAPI = customBotAPI
	bot.onCaseMutated = func(caseID string) {
		a.notifyChanged(caseID)
	}

	watcher := newMentionWatcher(cfg, policyLoader, a.dbReader, a.feishu, bot.sender)
	progSyncer := newProgressSyncer(cfg, store, bot, bot.sender)
	udsSrv := newUDSMCPServer(cfg.SocketPath(), a)

	a.mu.Lock()
	a.cfg = cfg
	a.store = store
	a.bot = bot
	a.udsServer = udsSrv
	a.policyLoader = policyLoader
	a.hub = hub
	a.startedAt = time.Now()
	a.watcher = watcher
	a.progressSyncer = progSyncer
	a.mu.Unlock()

	if err := udsSrv.Start(ctx); err != nil {
		log.Printf("[feishu-oncall] local read-only socket failed to start; check path and permissions")
	}
	log.Printf("[feishu-oncall] local read-only socket: %s", udsSrv.status())
	bot.Start(ctx)
	if hub != nil {
		go a.watchLoop(ctx)
		if cfg.MentionWatcherEnabled {
			watcher.Start(ctx)
		}
	}
	progSyncer.Start(ctx)
	return nil, nil
}

func (a *extensionApp) currentPolicyLoader() *mentionPolicyLoader {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.policyLoader == nil {
		a.policyLoader = newMentionPolicyLoader(a.cfg.MentionPolicyPath)
		a.policyLoader.SetExtraBlockedIDs(a.cfg.ParsedBlockedChatIDs())
		a.policyLoader.SetExtraAllowedIDs(a.cfg.ParsedAllowedChatIDs())
	}
	return a.policyLoader
}

func (a *extensionApp) currentFeishuBridge() feishuBridge {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.feishu == nil {
		a.feishu = newCLIFeishuBridge()
	}
	return a.feishu
}

func (a *extensionApp) currentStore() *oncallStore {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.store
}

func (a *extensionApp) currentBot() *feishuBot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bot
}

func (a *extensionApp) currentConfig() extConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

func (a *extensionApp) notifyChanged(caseIDs ...string) {
	a.mu.Lock()
	hub := a.hub
	a.mu.Unlock()
	if hub == nil {
		return
	}
	_ = hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
	ev := map[string]any{"contribution": agentSourceID}
	var sessionKeys []string
	for _, id := range caseIDs {
		if clean := strings.TrimSpace(id); clean != "" {
			sessionKeys = append(sessionKeys, clean)
		}
	}
	if len(sessionKeys) > 0 {
		ev["session_keys"] = sessionKeys
	}
	_ = hub.Notify("agentsrc.updated", ev)
	_ = hub.Invalidate("")
}

func (a *extensionApp) watchLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	a.pollOnce(ctx)

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.pollOnce(ctx)
		}
	}
}

func (a *extensionApp) pollOnce(_ context.Context) {
	store := a.currentStore()
	if store == nil {
		return
	}
	cases, err := store.ListCases(60, "")
	if err != nil {
		return
	}
	cfg := a.currentConfig()
	_, active, actionable, err := store.caseCounts()
	if err != nil {
		return
	}
	if cfg.InboxAllOpen {
		actionable = active
	}
	var b strings.Builder
	for _, c := range cases {
		fmt.Fprintf(&b, "%s:%s:%d:%t|", c.ID, c.Status, c.UpdatedAt, c.NeedsCodeChange)
	}
	digest := b.String()
	badge := ""
	if actionable > 0 {
		badge = fmt.Sprint(actionable)
	}

	a.mu.Lock()
	hub := a.hub
	changed := a.lastDigest != digest
	a.lastDigest = digest
	badgeChanged := a.lastBadge != badge
	a.lastBadge = badge
	a.mu.Unlock()

	if hub == nil {
		return
	}
	if badgeChanged {
		tone := ""
		if actionable > 0 {
			tone = wire.ToneCaution
		}
		_ = hub.Badge(navPageID, badge, tone)
	}
	if changed {
		a.notifyChanged()
	}
}

func isActionableCase(c oncallCase, allOpen bool) bool {
	if c.Status == "closed" {
		return false
	}
	if allOpen {
		return true
	}
	return c.NeedsCodeChange || c.Severity == "P0" || c.Status == "needs_correction"
}

// --- Connector namespace (Persona Inbox + Threads) ---

func (a *extensionApp) connectorHandler() ext.Handler {
	return ext.Methods{
		"status": ext.Method(func(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
			h, err := a.healthWithStartupGrace(ctx)
			if err != nil || h == nil {
				msg := "Check extension settings and restart the connector"
				return wire.ConnectorStatus{
					State: wire.ConnectorStateError,
					Error: "无法连接诊断助手: " + truncRunes(msg, 160),
				}, nil
			}
			if !h.OK || !h.Bot.Connected {
				reason := nonEmpty(h.Bot.LastError, "飞书长连接未就绪")
				return wire.ConnectorStatus{
					State: wire.ConnectorStateError,
					Error: "诊断助手未在线: " + truncRunes(reason, 160),
				}, nil
			}
			acct := fmt.Sprintf("%s (%s)", nonEmpty(h.BotName, "诊断助手"), nonEmpty(h.Bot.AppID, a.currentConfig().AppID))
			return wire.ConnectorStatus{
				State:   wire.ConnectorStateOk,
				Account: acct,
			}, nil
		}),
		"inbox.collect": ext.Method(func(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorCollectResult, error) {
			store := a.currentStore()
			if store == nil {
				return wire.ConnectorCollectResult{}, &ext.Error{Code: "not_ready", Message: "oncall store not initialized"}
			}
			filter := caseFilter{Status: "active", Actionable: !a.currentConfig().InboxAllOpen}
			cases, err := store.searchCases(filter, 30, nil)
			if err != nil {
				return wire.ConnectorCollectResult{}, &ext.Error{Code: "failed", Message: err.Error()}
			}
			things := make([]wire.ConnectorInboxThing, 0)
			for _, c := range cases {
				tag := c.Severity
				if c.NeedsCodeChange {
					tag += " 需改码"
				} else if c.Status == "needs_correction" {
					tag += " 待纠偏"
				}
				title := fmt.Sprintf("[%s] #%d %s", tag, c.Seq, nonEmpty(c.Title, nonEmpty(c.ChatName, c.ID)))
				preview := nonEmpty(c.RootCause, nonEmpty(c.Summary, "排查中"))
				ctxLines := []string{
					fmt.Sprintf("Case #%d (%s) | 状态: %s | 级别: %s | 需改代码/变更: %t", c.Seq, c.ID, c.Status, c.Severity, c.NeedsCodeChange),
					fmt.Sprintf("来源群: %s (%s) | Service: %s | 站点: %s", nonEmpty(c.ChatName, c.ChatID), c.ChatID, nonEmpty(c.Service, "待定"), nonEmpty(c.Region, "未知")),
				}
				if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
					ctxLines = append(ctxLines, "群链接: "+chatURL)
				}
				if len(c.BusinessIDs) > 0 {
					ctxLines = append(ctxLines, "业务标识: "+strings.Join(c.BusinessIDs, ", "))
				}
				if len(c.LogIDs) > 0 {
					ctxLines = append(ctxLines, "Log IDs: "+strings.Join(c.LogIDs, ", "))
				}
				if c.RootCause != "" {
					ctxLines = append(ctxLines, "根因结论: "+c.RootCause)
				}
				if c.RecommendedAction != "" {
					ctxLines = append(ctxLines, "建议动作: "+c.RecommendedAction)
				}
				if c.CorrectionNotes != "" {
					ctxLines = append(ctxLines, "纠偏补充: "+c.CorrectionNotes)
				}
				at := time.UnixMilli(c.UpdatedAt).UTC()
				if c.UpdatedAt <= 0 {
					at = time.Now().UTC()
				}
				things = append(things, wire.ConnectorInboxThing{
					Thread:    c.ID,
					Kind:      "mention",
					Label:     "诊断助手",
					Title:     truncRunes(title, 140),
					Sender:    nonEmpty(c.ChatName, "诊断助手"),
					Preview:   truncRunes(preview, 220),
					LastText:  truncRunes(strings.Join(ctxLines, "\n"), 3600),
					Mentioned: true,
					Context:   truncRunes(strings.Join(ctxLines, "\n"), 3600),
					At:        at,
					Last:      fmt.Sprintf("%d:%s:%d", c.UpdatedAt, c.Status, c.TurnCount),
					Tier:      wire.ConnectorTierAction,
				})
			}
			return wire.ConnectorCollectResult{Things: things}, nil
		}),
		"thread.page": ext.Method(func(_ context.Context, p wire.ConnectorThreadParams) (wire.ConnectorThreadPage, error) {
			bot := a.currentBot()
			if bot == nil {
				return wire.ConnectorThreadPage{}, &ext.Error{Code: "not_ready", Message: "bot not initialized"}
			}
			detail, err := bot.GetCaseDetail(p.Thread)
			if err != nil {
				return wire.ConnectorThreadPage{}, &ext.Error{Code: "not_found", Message: err.Error()}
			}
			c := detail.Case
			msgs := make([]wire.ConnectorThreadMessage, 0, len(detail.Runs)+2)
			createdAt := time.UnixMilli(c.CreatedAt).UTC()
			if c.CreatedAt <= 0 {
				createdAt = time.Now().UTC()
			}
			header := fmt.Sprintf("Case #%d · %s\n群: %s (%s) | Service: %s | 级别: %s | 状态: %s | 需改代码: %t",
				c.Seq, nonEmpty(c.Title, c.ID), nonEmpty(c.ChatName, c.ChatID), c.ChatID, nonEmpty(c.Service, "待定"), c.Severity, c.Status, c.NeedsCodeChange)
			if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
				header += "\n群链接: " + chatURL
			}
			if c.RootCause != "" {
				header += "\n\n根因结论: " + c.RootCause
			}
			if c.RecommendedAction != "" {
				header += "\n建议动作: " + c.RecommendedAction
			}
			msgs = append(msgs, wire.ConnectorThreadMessage{
				ID:     c.ID + ":meta",
				At:     createdAt,
				Sender: wire.ConnectorThreadPerson{Name: "诊断助手"},
				Text:   truncRunes(header, 4000),
			})
			for _, run := range detail.Runs {
				at := time.UnixMilli(run.StartedAt).UTC()
				if run.StartedAt <= 0 {
					at = createdAt
				}
				body := strings.TrimSpace(run.OutputText)
				if body == "" && run.Error != "" {
					body = "排查异常: " + run.Error
				}
				if body == "" {
					body = fmt.Sprintf("排查中（模型 %s，触发人 %s）", nonEmpty(run.Model, "-"), nonEmpty(run.SenderName, "群成员"))
				}
				msgs = append(msgs, wire.ConnectorThreadMessage{
					ID:     run.ID,
					At:     at,
					Sender: wire.ConnectorThreadPerson{Name: fmt.Sprintf("诊断助手 (%s)", nonEmpty(run.Model, "persona-managed"))},
					Text:   truncRunes(body, 6000),
					Format: "markdown",
				})
			}
			if len(detail.Runs) == 0 && strings.TrimSpace(detail.ReportMD) != "" {
				at := time.UnixMilli(c.UpdatedAt).UTC()
				if c.UpdatedAt <= 0 {
					at = createdAt
				}
				msgs = append(msgs, wire.ConnectorThreadMessage{
					ID:     c.ID + ":report",
					At:     at,
					Sender: wire.ConnectorThreadPerson{Name: "诊断助手"},
					Text:   truncRunes(detail.ReportMD, 6000),
					Format: "markdown",
				})
			}
			return wire.ConnectorThreadPage{
				Chat: wire.ConnectorThreadChat{
					ID:    c.ID,
					Name:  fmt.Sprintf("#%d %s", c.Seq, nonEmpty(c.Title, c.ChatName)),
					Kind:  "group",
					State: c.Status,
				},
				Messages: msgs,
			}, nil
		}),
	}.For(connectorID)
}

// --- Agent Source namespace (Persona Agents page live view + follow-up dispatch) ---

func (a *extensionApp) agentSourceHandler() ext.Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		var req struct {
			Contribution string `json:"contribution"`
			SessionKey   string `json:"session_key"`
			Cursor       string `json:"cursor"`
			Limit        int    `json:"limit"`
			ClientID     string `json:"client_id"`
			Text         string `json:"text"`
			Q            string `json:"q"`
		}
		_ = json.Unmarshal(params, &req)
		if req.Contribution != "" && req.Contribution != agentSourceID {
			return nil, ext.NoContribution(req.Contribution)
		}

		switch method {
		case "status":
			h, err := a.healthWithStartupGrace(ctx)
			if err != nil || h == nil {
				msg := "not initialized"
				if err != nil {
					msg = err.Error()
				}
				return map[string]any{
					"enabled": true,
					"providers": []map[string]any{{
						"provider":   agentProvider,
						"connection": "server",
						"available":  false,
					}},
					"accounts": []map[string]any{{
						"accountId":    agentSourceID,
						"provider":     agentProvider,
						"displayName":  nonEmpty(a.name, "诊断助手"),
						"status":       "error",
						"lastError":    msg,
						"sessionCount": 0,
					}},
				}, nil
			}
			sessionCount := 0
			if store := a.currentStore(); store != nil {
				count, err := store.agentSessionCount()
				if err != nil {
					return nil, err
				}
				sessionCount = count
			}
			st := "active"
			if !h.Bot.Connected {
				st = "connecting"
			}
			return map[string]any{
				"enabled": true,
				"providers": []map[string]any{{
					"provider":   agentProvider,
					"connection": "server",
					"available":  h.Bot.Connected,
				}},
				"accounts": []map[string]any{{
					"accountId":    nonEmpty(h.Bot.AppID, agentSourceID),
					"provider":     agentProvider,
					"displayName":  nonEmpty(h.BotName, nonEmpty(a.name, "诊断助手")),
					"status":       st,
					"sessionCount": sessionCount,
				}},
			}, nil

		case "sessions":
			store := a.currentStore()
			if store == nil {
				return nil, &ext.Error{Code: "not_ready", Message: "oncall store not initialized"}
			}
			cfg := a.currentConfig()
			a.mu.Lock()
			readCopy := make(map[string]int64, len(a.readAt))
			for k, v := range a.readAt {
				readCopy[k] = v
			}
			a.mu.Unlock()

			sessions, err := store.agentSessions(cfg, readCopy)
			if err != nil {
				return nil, err
			}
			return map[string]any{"sessions": sessions}, nil

		case "messages":
			if strings.TrimSpace(req.SessionKey) == "" {
				return nil, &ext.Error{Code: "invalid", Message: "session_key is required"}
			}
			store := a.currentStore()
			if store == nil {
				return nil, &ext.Error{Code: "not_ready", Message: "oncall store not initialized"}
			}
			return store.agentMessages(req.SessionKey, req.Cursor, req.Limit, a.currentConfig().effectiveDataDir())

		case "send":
			if strings.TrimSpace(req.SessionKey) == "" || strings.TrimSpace(req.Text) == "" {
				return nil, &ext.Error{Code: "invalid", Message: "session_key and text are required"}
			}
			if req.ClientID != "" {
				a.mu.Lock()
				prev, ok := a.sentClientIDs[req.SessionKey+"\x00"+req.ClientID]
				a.mu.Unlock()
				if ok {
					return prev, nil
				}
			}
			bot := a.currentBot()
			if bot == nil {
				return nil, &ext.Error{Code: "not_ready", Message: "bot not initialized"}
			}
			c, err := bot.store.agentCaseForSessionKey(req.SessionKey)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(c.ChatID) == "" {
				return nil, &ext.Error{Code: "invalid", Message: "case has no target chat_id"}
			}
			cfg := a.currentConfig()
			skipEvent := false
			resp, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
				caseID:           c.ID,
				clientID:         req.ClientID,
				ChatID:           c.ChatID,
				ChatName:         c.ChatName,
				ThreadID:         c.ThreadID,
				SenderName:       cfg.EffectiveSenderName(),
				TriggerSenderID:  strings.TrimSpace(cfg.OwnerOpenID),
				Text:             stripControls(req.Text),
				SkipPersonaEvent: &skipEvent,
			})
			if err != nil {
				return nil, err
			}
			out := map[string]any{
				"delivery":  "accepted",
				"client_id": req.ClientID,
				"case_id":   resp.CaseID,
				"seq":       resp.EffectiveSeq(),
			}
			if req.ClientID != "" {
				a.mu.Lock()
				a.rememberSentClientLocked(req.SessionKey+"\x00"+req.ClientID, out)
				a.mu.Unlock()
			}
			go a.notifyChanged(resp.CaseID)
			return out, nil

		case "mark_read":
			if req.SessionKey != "" {
				a.mu.Lock()
				a.readAt[req.SessionKey] = time.Now().UnixMilli()
				a.mu.Unlock()
			}
			return map[string]any{}, nil

		case "delete_message":
			return nil, ext.Unsupported("feishu-oncall messages cannot be deleted")

		case "search":
			q := strings.ToLower(strings.TrimSpace(req.Q))
			if q == "" {
				return map[string]any{"hits": []any{}}, nil
			}
			store := a.currentStore()
			if store == nil {
				return nil, &ext.Error{Code: "not_ready", Message: "oncall store not initialized"}
			}
			return store.agentSearch(q)
		}
		return nil, ext.UnknownMethod("agentsrc." + method)
	}
}

// Native Persona tools run in process.

type policySnapshot struct {
	Version               int               `json:"version"`
	BlockedChatIDs        []string          `json:"blocked_chat_ids"`
	BlockedChatNotes      map[string]string `json:"blocked_chat_notes"`
	AllowedChatIDs        []string          `json:"allowed_chat_ids"`
	AllowedChatNotes      map[string]string `json:"allowed_chat_notes"`
	BlockedChatKeywords   []string          `json:"blocked_chat_keywords"`
	IgnoreSenderIDs       []string          `json:"ignore_sender_ids"`
	IgnoreSenderNames     []string          `json:"ignore_sender_names"`
	IgnoreTextMarkers     []string          `json:"ignore_text_markers"`
	RoutingPreferences    string            `json:"routing_preferences"`
	EffectiveBlockedCount int               `json:"effective_blocked_count"`
	EffectiveAllowedCount int               `json:"effective_allowed_count"`
	AllowedUnrestricted   bool              `json:"allowed_unrestricted"`
	BlacklistPrecedence   bool              `json:"blacklist_precedence"`
	TriageRules           string            `json:"triage_rules"`
	InboxAllOpen          bool              `json:"inbox_all_open"`
	GroupMessagesOnly     bool              `json:"group_messages_only"`
	MaxGroupMembers       int               `json:"max_group_members"`
}

type policyChatEntry struct {
	ID   string `json:"id"`
	Note string `json:"note,omitempty"`
}

type policyUpdateReq struct {
	AddBlockedChats         []policyChatEntry `json:"add_blocked_chats,omitempty"`
	RemoveBlockedChatIDs    []string          `json:"remove_blocked_chat_ids,omitempty"`
	AddAllowedChats         []policyChatEntry `json:"add_allowed_chats,omitempty"`
	RemoveAllowedChatIDs    []string          `json:"remove_allowed_chat_ids,omitempty"`
	AddBlockedKeywords      []string          `json:"add_blocked_keywords,omitempty"`
	RemoveBlockedKeywords   []string          `json:"remove_blocked_keywords,omitempty"`
	SetBlockedKeywords      *[]string         `json:"set_blocked_keywords,omitempty"`
	AddIgnoreSenderIDs      []string          `json:"add_ignore_sender_ids,omitempty"`
	RemoveIgnoreSenderIDs   []string          `json:"remove_ignore_sender_ids,omitempty"`
	SetIgnoreSenderIDs      *[]string         `json:"set_ignore_sender_ids,omitempty"`
	AddIgnoreSenderNames    []string          `json:"add_ignore_sender_names,omitempty"`
	RemoveIgnoreSenderNames []string          `json:"remove_ignore_sender_names,omitempty"`
	SetIgnoreSenderNames    *[]string         `json:"set_ignore_sender_names,omitempty"`
	AddIgnoreTextMarkers    []string          `json:"add_ignore_text_markers,omitempty"`
	RemoveIgnoreTextMarkers []string          `json:"remove_ignore_text_markers,omitempty"`
	SetIgnoreTextMarkers    *[]string         `json:"set_ignore_text_markers,omitempty"`
	RoutingPreferences      *string           `json:"routing_preferences,omitempty"`
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func nonNilNotes(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return in
}

func buildPolicySnapshot(cfg extConfig, loader *mentionPolicyLoader) policySnapshot {
	cfg.normalize()
	cp := loader.Load()
	raw := loader.RawPolicy()
	return policySnapshot{
		Version:               raw.Version,
		BlockedChatIDs:        nonNilSlice(raw.BlockedChatIDs),
		BlockedChatNotes:      nonNilNotes(raw.BlockedChatNotes),
		AllowedChatIDs:        nonNilSlice(raw.AllowedChatIDs),
		AllowedChatNotes:      nonNilNotes(raw.AllowedChatNotes),
		BlockedChatKeywords:   nonNilSlice(raw.BlockedChatKeywords),
		IgnoreSenderIDs:       nonNilSlice(raw.IgnoreSenderIDs),
		IgnoreSenderNames:     nonNilSlice(raw.IgnoreSenderNames),
		IgnoreTextMarkers:     nonNilSlice(raw.IgnoreTextMarkers),
		RoutingPreferences:    raw.RoutingPreferences,
		EffectiveBlockedCount: cp.EffectiveBlockedCount(),
		EffectiveAllowedCount: cp.EffectiveAllowedCount(),
		AllowedUnrestricted:   !cp.HasAllowedChatFilter(),
		BlacklistPrecedence:   true,
		TriageRules:           cfg.TriageRules,
		InboxAllOpen:          cfg.InboxAllOpen,
		GroupMessagesOnly:     cfg.GroupMessagesOnly,
		MaxGroupMembers:       cfg.MaxGroupMembers,
	}
}

func mergeStringList(cur []string, set *[]string, add, remove []string, limit int, disallowSpace bool) []string {
	list := append([]string{}, cur...)
	if set != nil {
		list = append([]string{}, (*set)...)
	}
	if len(add) > 0 {
		list = append(list, add...)
	}
	if len(remove) > 0 {
		rmSet := make(map[string]bool, len(remove))
		for _, r := range remove {
			if clean := sanitizePolicyItem(r, maxPolicyItemRunes); clean != "" {
				rmSet[strings.ToLower(clean)] = true
			}
		}
		kept := make([]string, 0, len(list))
		for _, item := range list {
			if rmSet[strings.ToLower(strings.TrimSpace(item))] {
				continue
			}
			kept = append(kept, item)
		}
		list = kept
	}
	return dedupePolicyStrings(list, limit, maxPolicyItemRunes, disallowSpace)
}

func removeChatIDs(ids []string, notes map[string]string, remove []string) ([]string, map[string]string, int) {
	if len(remove) == 0 {
		return ids, notes, 0
	}
	rmSet := make(map[string]bool, len(remove))
	for _, r := range remove {
		if clean := strings.TrimSpace(stripControls(r)); clean != "" {
			rmSet[clean] = true
		}
	}
	kept := make([]string, 0, len(ids))
	removed := 0
	for _, id := range ids {
		if rmSet[strings.TrimSpace(id)] {
			removed++
			if notes != nil {
				delete(notes, id)
			}
			continue
		}
		kept = append(kept, id)
	}
	for id := range rmSet {
		if notes != nil {
			delete(notes, id)
		}
	}
	return kept, notes, removed
}

func applyPolicyUpdate(loader *mentionPolicyLoader, req policyUpdateReq) (*compiledMentionPolicy, []string, error) {
	var changes []string
	cp, err := loader.Update(func(p *mentionRouterPolicy) error {
		if len(req.AddBlockedChats) > 0 {
			if p.BlockedChatNotes == nil {
				p.BlockedChatNotes = map[string]string{}
			}
			for _, entry := range req.AddBlockedChats {
				id, err := sanitizePolicyChatID(entry.ID)
				if err != nil {
					return fmt.Errorf("add_blocked_chats: %w", err)
				}
				p.BlockedChatIDs = append(p.BlockedChatIDs, id)
				if note := sanitizePolicyItem(entry.Note, maxPolicyNoteRunes); note != "" {
					p.BlockedChatNotes[id] = note
				}
			}
			changes = append(changes, fmt.Sprintf("+blocked_chats:%d", len(req.AddBlockedChats)))
		}
		if len(req.RemoveBlockedChatIDs) > 0 {
			var removed int
			p.BlockedChatIDs, p.BlockedChatNotes, removed = removeChatIDs(p.BlockedChatIDs, p.BlockedChatNotes, req.RemoveBlockedChatIDs)
			changes = append(changes, fmt.Sprintf("-blocked_chats:%d", removed))
		}
		if len(req.AddAllowedChats) > 0 {
			if p.AllowedChatNotes == nil {
				p.AllowedChatNotes = map[string]string{}
			}
			for _, entry := range req.AddAllowedChats {
				id, err := sanitizePolicyChatID(entry.ID)
				if err != nil {
					return fmt.Errorf("add_allowed_chats: %w", err)
				}
				p.AllowedChatIDs = append(p.AllowedChatIDs, id)
				if note := sanitizePolicyItem(entry.Note, maxPolicyNoteRunes); note != "" {
					p.AllowedChatNotes[id] = note
				}
			}
			changes = append(changes, fmt.Sprintf("+allowed_chats:%d", len(req.AddAllowedChats)))
		}
		if len(req.RemoveAllowedChatIDs) > 0 {
			var removed int
			p.AllowedChatIDs, p.AllowedChatNotes, removed = removeChatIDs(p.AllowedChatIDs, p.AllowedChatNotes, req.RemoveAllowedChatIDs)
			changes = append(changes, fmt.Sprintf("-allowed_chats:%d", removed))
		}
		if req.SetBlockedKeywords != nil || len(req.AddBlockedKeywords) > 0 || len(req.RemoveBlockedKeywords) > 0 {
			p.BlockedChatKeywords = mergeStringList(p.BlockedChatKeywords, req.SetBlockedKeywords, req.AddBlockedKeywords, req.RemoveBlockedKeywords, maxPolicyKeywords, false)
			changes = append(changes, "blocked_chat_keywords")
		}
		if req.SetIgnoreSenderIDs != nil || len(req.AddIgnoreSenderIDs) > 0 || len(req.RemoveIgnoreSenderIDs) > 0 {
			p.IgnoreSenderIDs = mergeStringList(p.IgnoreSenderIDs, req.SetIgnoreSenderIDs, req.AddIgnoreSenderIDs, req.RemoveIgnoreSenderIDs, maxPolicyKeywords, true)
			changes = append(changes, "ignore_sender_ids")
		}
		if req.SetIgnoreSenderNames != nil || len(req.AddIgnoreSenderNames) > 0 || len(req.RemoveIgnoreSenderNames) > 0 {
			p.IgnoreSenderNames = mergeStringList(p.IgnoreSenderNames, req.SetIgnoreSenderNames, req.AddIgnoreSenderNames, req.RemoveIgnoreSenderNames, maxPolicyKeywords, false)
			changes = append(changes, "ignore_sender_names")
		}
		if req.SetIgnoreTextMarkers != nil || len(req.AddIgnoreTextMarkers) > 0 || len(req.RemoveIgnoreTextMarkers) > 0 {
			p.IgnoreTextMarkers = mergeStringList(p.IgnoreTextMarkers, req.SetIgnoreTextMarkers, req.AddIgnoreTextMarkers, req.RemoveIgnoreTextMarkers, maxPolicyKeywords, false)
			changes = append(changes, "ignore_text_markers")
		}
		if req.RoutingPreferences != nil {
			p.RoutingPreferences = sanitizeRoutingPreferences(*req.RoutingPreferences)
			if p.RoutingPreferences == "" {
				changes = append(changes, "routing_preferences=cleared")
			} else {
				changes = append(changes, "routing_preferences=updated")
			}
		}
		return nil
	})
	return cp, changes, err
}

func (a *extensionApp) mcpToolsHandler() ext.Handler {
	return ext.Methods{
		"call":     ext.Method(a.mcpCall),
		"describe": ext.Method(a.mcpDescribe),
		"do":       ext.Method(a.mcpDo),
	}.For(mcpToolIDs...)
}

func (a *extensionApp) executeTool(ctx context.Context, toolName string, rawArgs json.RawMessage) (string, error) {
	if !localReadTool(toolName) {
		return "", fmt.Errorf("this tool requires the Persona hub")
	}
	res, err := a.mcpCall(ctx, wire.MCPToolCallParams{Contribution: wire.MCPToolName(toolName), Args: wire.MCPToolArguments(rawArgs)})
	return res.Text, err
}

func (a *extensionApp) socketStatus() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.udsServer.status()
}

func (a *extensionApp) mcpCall(ctx context.Context, req wire.MCPToolCallParams) (wire.MCPToolCallResult, error) {
	bot := a.currentBot()
	store := a.currentStore()
	if (req.Contribution == "feishuoncall_cases" || req.Contribution == "feishuoncall_report") && store != nil && store.denyHistory(string(req.ConversationID)) {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "denied", Message: "history requires an owner conversation"}
	}
	switch req.Contribution {
	case diagnosticTool:
		if bot == nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "not_ready", Message: "diagnostic service unavailable"}
		}
		data, err := bot.diagnose(ctx, req)
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
		}
		return wire.MCPToolCallResult{Text: data}, nil
	case "feishuoncall_health":
		if bot == nil || store == nil {
			return wire.MCPToolCallResult{Text: "诊断助手纯 Go 插件尚未初始化。"}, nil
		}
		h := bot.Health()
		return wire.MCPToolCallResult{
			Text: formatHealthCheckReport(h, a.currentConfig(), resolveSetupGuidePath()) + "\nlocal_socket=" + a.socketStatus(),
		}, nil

	case "feishuoncall_cases":
		if store == nil || bot == nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "not_ready", Message: "oncall store not initialized"}
		}
		var args struct {
			Alerts          bool   `json:"alerts"`
			ChatID          string `json:"chat_id"`
			Status          string `json:"status"`
			NeedsCodeChange bool   `json:"needs_code_change"`
			Seq             int    `json:"seq"`
			Query           string `json:"query"`
			Limit           int    `json:"limit"`
			IncludeReport   bool   `json:"include_report"`
		}
		if len(req.Args) > 0 && json.Unmarshal(req.Args, &args) != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "invalid case query"}
		}
		if args.Limit <= 0 {
			args.Limit = 20
		}
		if args.Limit > 100 {
			args.Limit = 100
		}
		if args.Alerts {
			if bot == nil {
				return wire.MCPToolCallResult{}, &ext.Error{Code: "not_ready", Message: "机器人尚未初始化"}
			}
			records, err := store.ListAlerts(strings.TrimSpace(args.ChatID), args.Limit)
			if err != nil {
				return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
			}
			visible := records[:0]
			for _, topic := range records {
				if len(bot.alertGroups[topic.ChatID]) > 0 && bot.canReadHistory(topic.ChatID, "") {
					visible = append(visible, topic)
				}
			}
			data, _ := json.Marshal(visible)
			return wire.MCPToolCallResult{Text: string(data)}, nil
		}
		filter := caseFilter{
			Seq: args.Seq, ChatID: args.ChatID, Status: args.Status,
			Query: args.Query, NeedsCodeChange: args.NeedsCodeChange,
		}
		filtered := make([]oncallCase, 0, args.Limit)
		// History policy can read the store. Check it outside the query lock
		// and keep paging until we have enough visible matches.
		var after *oncallCase
		batch := args.Limit
		for len(filtered) < args.Limit {
			cases, err := store.searchCases(filter, batch, after)
			if err != nil {
				return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
			}
			for _, c := range cases {
				if bot.canReadHistory(c.ChatID, c.ChatName) {
					filtered = append(filtered, c)
					if len(filtered) == args.Limit {
						break
					}
				}
			}
			if len(cases) < batch || args.Seq > 0 {
				break
			}
			after = &cases[len(cases)-1]
			batch = 100
		}
		if len(filtered) == 0 {
			return wire.MCPToolCallResult{Text: "未匹配到符合条件的诊断助手 Case。"}, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "共匹配 %d 起诊断助手 Case：\n", len(filtered))
		dataDir := a.currentConfig().effectiveDataDir()
		for _, c := range filtered {
			flag := ""
			if c.NeedsCodeChange {
				flag = " [需改代码/变更]"
			}
			chatLabel := nonEmpty(c.ChatName, c.ChatID)
			if c.ChatID != "" && chatLabel != c.ChatID {
				chatLabel = fmt.Sprintf("%s (%s)", chatLabel, c.ChatID)
			}
			fmt.Fprintf(&b, "- #%d (%s) [%s/%s]%s %s\n  群：%s | Service：%s | 根因：%s\n",
				c.Seq, c.ID, c.Severity, c.Status, flag, nonEmpty(c.Title, c.ChatName),
				chatLabel, nonEmpty(c.Service, "待定"),
				truncRunes(nonEmpty(c.RootCause, nonEmpty(c.Summary, "排查中")), 180))
			if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
				fmt.Fprintf(&b, "  群链接: %s\n", chatURL)
			}
			if args.IncludeReport {
				rp, md := readCaseReportMarkdown(dataDir, c.ID)
				if strings.TrimSpace(md) != "" {
					fmt.Fprintf(&b, "  报告路径：%s\n  报告节选：\n%s\n", rp, truncRunes(md, 2000))
				}
			}
		}
		return wire.MCPToolCallResult{Text: b.String()}, nil

	case "feishuoncall_report":
		if bot == nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "not_ready", Message: "bot not initialized"}
		}
		var args struct {
			CaseRef string `json:"case_ref"`
			RunID   string `json:"run_id"`
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &args)
		}
		if strings.TrimSpace(args.CaseRef) == "" {
			return wire.MCPToolCallResult{Text: "请提供 case_ref（例如 #29 或 rcase_xxx）。"}, nil
		}
		item, err := bot.store.GetCaseByRef(args.CaseRef)
		if err != nil || item == nil || !bot.canReadHistory(item.ChatID, item.ChatName) {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "not_found", Message: "case unavailable"}
		}
		args.CaseRef = item.ID
		if id := strings.TrimSpace(args.RunID); id != "" {
			body, err := bot.store.readRunReport(args.CaseRef, id)
			if err != nil {
				return wire.MCPToolCallResult{}, &ext.Error{Code: "not_found", Message: err.Error()}
			}
			return wire.MCPToolCallResult{Text: body}, nil
		}
		detail, err := bot.GetCaseDetail(args.CaseRef)
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "not_found", Message: err.Error()}
		}
		c := detail.Case
		var b strings.Builder
		fmt.Fprintf(&b, "# 诊断助手 #%d · %s\n", c.Seq, nonEmpty(c.Title, c.ID))
		fmt.Fprintf(&b, "- ID: %s | 状态: %s | 级别: %s | 需改代码: %t\n", c.ID, c.Status, c.Severity, c.NeedsCodeChange)
		fmt.Fprintf(&b, "- 群: %s (%s) | Service: %s | 站点: %s\n", nonEmpty(c.ChatName, c.ChatID), c.ChatID, nonEmpty(c.Service, "待定"), nonEmpty(c.Region, "未知"))
		if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
			fmt.Fprintf(&b, "- 群链接: %s\n", chatURL)
		}
		if len(c.BusinessIDs) > 0 {
			fmt.Fprintf(&b, "- 业务标识: %s\n", strings.Join(c.BusinessIDs, ", "))
		}
		if len(c.LogIDs) > 0 {
			fmt.Fprintf(&b, "- Log IDs: %s\n", strings.Join(c.LogIDs, ", "))
		}
		if detail.ReportPath != "" {
			fmt.Fprintf(&b, "- 报告路径: %s\n", detail.ReportPath)
		}
		b.WriteString(bot.store.deliverySummary(c.ID, ""))
		if c.RootCause != "" {
			fmt.Fprintf(&b, "- 根因结论: %s\n", c.RootCause)
		}
		if c.RecommendedAction != "" {
			fmt.Fprintf(&b, "- 建议动作: %s\n", c.RecommendedAction)
		}
		if strings.TrimSpace(detail.ReportMD) != "" {
			fmt.Fprintf(&b, "\n---\n%s\n", truncRunes(detail.ReportMD, 10000))
		}
		return wire.MCPToolCallResult{Text: b.String()}, nil

	case "feishuoncall_policy_get":
		snap := buildPolicySnapshot(a.currentConfig(), a.currentPolicyLoader())
		rawOut, err := json.MarshalIndent(snap, "", "  ")
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
		}
		return wire.MCPToolCallResult{Text: string(rawOut)}, nil
	}
	return wire.MCPToolCallResult{}, ext.NoContribution(string(req.Contribution))
}

func (a *extensionApp) mcpDescribe(ctx context.Context, req wire.MCPToolCallParams) (wire.MCPToolDescribeResult, error) {
	switch req.Contribution {
	case "feishuoncall_dispatch", "feishuoncall_invite_and_dispatch", "feishuoncall_complete", "feishuoncall_reply":
		bot := a.currentBot()
		if bot == nil {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "not_ready", Message: "bot unavailable"}
		}
		summary, err := bot.outwardSummary(ctx, string(req.Contribution), req.Args)
		if err != nil {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		return wire.MCPToolDescribeResult{Summary: truncRunesRaw(summary, 2000)}, nil
	case "feishuoncall_bind_session":
		var args struct {
			CaseRef          string `json:"case_ref"`
			PersonaTodoID    string `json:"persona_todo_id"`
			PersonaSessionID string `json:"persona_session_id"`
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &args)
		}
		summary := fmt.Sprintf("将 Case %s 绑定到 Persona 排障任务 %s / 会话 %s。",
			nonEmpty(args.CaseRef, "（未指定）"), nonEmpty(args.PersonaTodoID, "-"), nonEmpty(args.PersonaSessionID, "-"))
		return wire.MCPToolDescribeResult{Summary: truncRunesRaw(summary, 2000)}, nil

	case "feishuoncall_set_status":
		var args struct {
			CaseRef string `json:"case_ref"`
			Status  string `json:"status"`
			Notes   string `json:"correction_notes"`
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &args)
		}
		summary := fmt.Sprintf("将诊断助手 Case %s 的状态更新为 %s，并刷新公共档案索引。",
			nonEmpty(args.CaseRef, "（未指定）"), nonEmpty(args.Status, "（未指定）"))
		if strings.TrimSpace(args.Notes) != "" {
			summary += " 备注：" + truncRunes(args.Notes, 200)
		}
		return wire.MCPToolDescribeResult{Summary: truncRunesRaw(summary, 2000)}, nil

	case "feishuoncall_policy_update":
		var args policyUpdateReq
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &args)
		}
		parts := []string{}
		if len(args.AddBlockedChats) > 0 {
			parts = append(parts, fmt.Sprintf("新增黑名单群 %d 个", len(args.AddBlockedChats)))
		}
		if len(args.RemoveBlockedChatIDs) > 0 {
			parts = append(parts, fmt.Sprintf("移除黑名单群 %d 个", len(args.RemoveBlockedChatIDs)))
		}
		if len(args.AddAllowedChats) > 0 {
			parts = append(parts, fmt.Sprintf("新增白名单群 %d 个", len(args.AddAllowedChats)))
		}
		if len(args.RemoveAllowedChatIDs) > 0 {
			parts = append(parts, fmt.Sprintf("移除白名单群 %d 个", len(args.RemoveAllowedChatIDs)))
		}
		if args.SetBlockedKeywords != nil || len(args.AddBlockedKeywords) > 0 || len(args.RemoveBlockedKeywords) > 0 {
			parts = append(parts, "更新群名屏蔽关键词")
		}
		if args.SetIgnoreSenderIDs != nil || len(args.AddIgnoreSenderIDs) > 0 || len(args.RemoveIgnoreSenderIDs) > 0 ||
			args.SetIgnoreSenderNames != nil || len(args.AddIgnoreSenderNames) > 0 || len(args.RemoveIgnoreSenderNames) > 0 {
			parts = append(parts, "更新忽略发送人")
		}
		if args.SetIgnoreTextMarkers != nil || len(args.AddIgnoreTextMarkers) > 0 || len(args.RemoveIgnoreTextMarkers) > 0 {
			parts = append(parts, "更新忽略文本标记")
		}
		if args.RoutingPreferences != nil {
			if strings.TrimSpace(*args.RoutingPreferences) == "" {
				parts = append(parts, "清空 Agent 路由倾向")
			} else {
				parts = append(parts, "更新 Agent 路由倾向")
			}
		}
		if len(parts) == 0 {
			parts = append(parts, "同步本地策略文件")
		}
		return wire.MCPToolDescribeResult{
			Summary: "更新本地诊断助手策略文件并热生效（不发群消息）：" + strings.Join(parts, "、") + "。",
		}, nil
	}
	return wire.MCPToolDescribeResult{}, ext.NoContribution(string(req.Contribution))
}

func (a *extensionApp) mcpDo(ctx context.Context, req wire.MCPToolDoParams) (res wire.MCPToolCallResult, err error) {
	reqKey := strings.TrimSpace(string(req.RequestID))
	if reqKey == "" {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "denied", Message: "a hub-approved request ID is required"}
	}
	a.mu.Lock()
	if prev, ok := a.doneRequestIDs[reqKey]; ok {
		a.mu.Unlock()
		return prev, nil
	}
	if flight := a.inflightRequests[reqKey]; flight != nil {
		a.mu.Unlock()
		select {
		case <-flight.done:
			return flight.result, flight.err
		case <-ctx.Done():
			return wire.MCPToolCallResult{}, &ext.Error{Code: "canceled", Message: ctx.Err().Error()}
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		a.mu.Unlock()
		return wire.MCPToolCallResult{}, &ext.Error{Code: "canceled", Message: ctxErr.Error()}
	}
	if a.inflightRequests == nil {
		a.inflightRequests = map[string]*mcpInflight{}
	}
	flight := &mcpInflight{done: make(chan struct{})}
	a.inflightRequests[reqKey] = flight
	a.mu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			log.Printf("[feishu-oncall] recovered panic in mcpDo contribution=%s: %T", req.Contribution, r)
			res = wire.MCPToolCallResult{}
			err = &ext.Error{Code: "failed", Message: "internal tool execution error"}
		}
		a.mu.Lock()
		delete(a.inflightRequests, reqKey)
		if err == nil {
			a.rememberDoneRequestLocked(reqKey, res)
		}
		flight.result, flight.err = res, err
		close(flight.done)
		a.mu.Unlock()
	}()

	res, err = a.mcpDoOnce(ctx, req)
	return res, err
}

func (a *extensionApp) mcpDoOnce(ctx context.Context, req wire.MCPToolDoParams) (wire.MCPToolCallResult, error) {
	if req.Contribution == "feishuoncall_policy_update" {
		var args policyUpdateReq
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
			}
		}
		loader := a.currentPolicyLoader()
		_, changes, err := applyPolicyUpdate(loader, args)
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		snap := buildPolicySnapshot(a.currentConfig(), loader)
		rawOut, err := json.MarshalIndent(map[string]any{
			"ok":      true,
			"changes": nonNilSlice(changes),
			"policy":  snap,
		}, "", "  ")
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
		}
		res := wire.MCPToolCallResult{Text: string(rawOut)}
		go a.notifyChanged()
		return res, nil
	}

	bot := a.currentBot()
	if bot == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "not_ready", Message: "bot not initialized"}
	}

	var res wire.MCPToolCallResult
	switch req.Contribution {
	case "feishuoncall_dispatch":
		var args oncallDispatchReq
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if strings.TrimSpace(args.ChatID) == "" || strings.TrimSpace(args.Text) == "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "chat_id and text are required"}
		}
		if args.SenderName == "" {
			args.SenderName = a.currentConfig().EffectiveSenderName()
		}
		if args.SkipPersonaEvent == nil {
			t := true
			args.SkipPersonaEvent = &t
		}
		args.callerConversationID = string(req.ConversationID)
		out, err := bot.DispatchExternalTrigger(ctx, args)
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
		}
		rawOut, _ := json.Marshal(out)
		res = wire.MCPToolCallResult{Text: string(rawOut)}
		go a.notifyChanged(out.CaseID)

	case "feishuoncall_invite_and_dispatch":
		var args inviteAndDispatchReq
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		args.callerConversationID = string(req.ConversationID)
		out, err := a.executeInviteAndDispatch(ctx, args)
		if err != nil {
			return wire.MCPToolCallResult{}, err
		}
		rawOut, _ := json.Marshal(out)
		res = wire.MCPToolCallResult{Text: string(rawOut)}
		if out.CaseID != "" {
			go a.notifyChanged(out.CaseID)
		}

	case "feishuoncall_bind_session":
		var args struct {
			Machine           string `json:"machine_id"`
			CaseRef           string `json:"case_ref"`
			PersonaTodoID     string `json:"persona_todo_id"`
			PersonaSessionID  string `json:"persona_session_id"`
			AgyConversationID string `json:"agy_conversation_id"`
			RunID             string `json:"run_id"`
		}
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if strings.TrimSpace(args.CaseRef) == "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "case_ref is required"}
		}
		if bot.cfg.EvidenceMode == modeTools && !bot.canBindDiagnostics(args.RunID, string(req.ConversationID)) {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "denied", Message: "Only the dispatching conversation may bind this diagnostic session"}
		}
		updated, err := bot.BindPersonaSession(args.CaseRef, bindSessionInput{
			Machine:           args.Machine,
			PersonaTodoID:     args.PersonaTodoID,
			PersonaSessionID:  args.PersonaSessionID,
			AgyConversationID: args.AgyConversationID,
			RunID:             args.RunID,
		})
		if err != nil {
			code := "failed"
			if strings.Contains(err.Error(), "case not found") {
				code = "not_found"
			}
			return wire.MCPToolCallResult{}, &ext.Error{Code: code, Message: err.Error()}
		}
		rawOut, _ := json.Marshal(bot.boundResult(updated, args.RunID, string(req.ConversationID)))
		res = wire.MCPToolCallResult{Text: string(rawOut)}
		go a.notifyChanged(updated.ID)

	case "feishuoncall_complete":
		var args completeArgs
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if strings.TrimSpace(args.CaseRef) == "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "case_ref is required"}
		}
		if !args.UseBoundOutput && strings.TrimSpace(args.ReplyMarkdown) == "" && strings.TrimSpace(args.Error) == "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "reply_markdown, error, or use_bound_output=true is required"}
		}
		if _, err := bot.reviewCompletion(ctx, args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		out, err := bot.CompletePersonaInvestigation(ctx, args.CaseRef, completeInvestigationInput{
			RunID:          args.RunID,
			ReplyMarkdown:  args.ReplyMarkdown,
			UseBoundOutput: args.UseBoundOutput,
			ReviewedHash:   args.ReviewedHash,
			Status:         args.Status,
			DurationMs:     args.DurationMs,
			Error:          args.Error,
			SenderName:     args.SenderName,
		})
		if err != nil {
			code := "failed"
			if strings.Contains(err.Error(), "case not found") {
				code = "not_found"
			}
			return wire.MCPToolCallResult{}, &ext.Error{Code: code, Message: err.Error()}
		}
		resp := map[string]any{
			"ok":                out.RunStatus == "completed" && (out.Delivered || out.DeliveryStatus == "skipped"),
			"run_status":        out.RunStatus,
			"delivered":         out.Delivered,
			"delivery_status":   out.DeliveryStatus,
			"delivery_error":    out.DeliveryError,
			"attempts":          out.Attempts,
			"handoff_status":    out.HandoffStatus,
			"case":              out.Case,
			"run_id":            out.RunID,
			"message_id":        out.MessageID,
			"report_path":       out.ReportPath,
			"needs_code_change": out.Case.NeedsCodeChange,
			"root_cause":        out.Case.RootCause,
		}
		if out.RunStatus == "failed" {
			resp["ok"] = false
			delete(resp, "root_cause")
			delete(resp, "needs_code_change")
		}
		if chatURL := nonEmpty(out.Case.ChatURL, feishuChatApplink(out.Case.ChatID)); chatURL != "" {
			resp["chat_url"] = chatURL
		}
		if out.Source != "" {
			resp["source"] = out.Source
		}
		if len(out.HandoffMentioned) > 0 {
			resp["handoff_mentioned"] = out.HandoffMentioned
		}
		if len(out.HandoffSuggested) > 0 {
			resp["handoff_suggested"] = out.HandoffSuggested
		}
		rawOut, _ := json.Marshal(resp)
		res = wire.MCPToolCallResult{Text: string(rawOut)}
		go a.notifyChanged(out.Case.ID)

	case "feishuoncall_set_status":
		var args struct {
			CaseRef string `json:"case_ref"`
			Status  string `json:"status"`
			Notes   string `json:"correction_notes"`
		}
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		updated, err := bot.SetCaseStatus(args.CaseRef, args.Status, args.Notes)
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: err.Error()}
		}
		res = wire.MCPToolCallResult{
			Text: fmt.Sprintf("已更新 Case #%d（%s）状态为 `%s`，并同步公共档案索引。", updated.Seq, updated.ID, updated.Status),
		}
		go a.notifyChanged(updated.ID)

	case "feishuoncall_reply":
		var args oncallReplyReq
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if strings.TrimSpace(args.ChatID) == "" || strings.TrimSpace(args.Text) == "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "chat_id and text are required"}
		}
		out, err := bot.SendLightweightReply(ctx, args)
		if err != nil {
			code := "failed"
			if strings.Contains(err.Error(), "blocked_chat_id") {
				code = "blocked"
			} else if strings.Contains(err.Error(), "case not found") {
				code = "not_found"
			} else if strings.Contains(err.Error(), "invalid") || strings.Contains(err.Error(), "does not belong") || strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "empty") {
				code = "invalid"
			}
			return wire.MCPToolCallResult{}, &ext.Error{Code: code, Message: err.Error()}
		}
		rawOut, _ := json.Marshal(out)
		res = wire.MCPToolCallResult{Text: string(rawOut)}

	default:
		return wire.MCPToolCallResult{}, ext.NoContribution(string(req.Contribution))
	}

	return res, nil
}

// --- Shared helpers ---

func configPresenceLabel(v string) string {
	if strings.TrimSpace(v) != "" {
		return "已配置"
	}
	return "未配置"
}

func configCorePresenceLabel(v string) string {
	if strings.TrimSpace(v) != "" {
		return "已配置"
	}
	return "缺失"
}

func formatHealthCheckReport(h *oncallHealth, cfg extConfig, guidePath string) string {
	cfg.normalize()
	effectiveAppID := strings.TrimSpace(nonEmpty(h.Bot.AppID, cfg.AppID))
	effectiveBotName := strings.TrimSpace(nonEmpty(h.BotName, cfg.BotName))
	effectiveProfile := strings.TrimSpace(nonEmpty(h.Bot.Profile, cfg.LarkProfile))
	allChannelsReady := h.Bot.Channels.MessageReceive && h.Bot.Channels.BotAdded && h.Bot.Channels.CardCallback

	setupStatus := "needs_config"
	if effectiveAppID != "" && h.Bot.Connected && allChannelsReady {
		setupStatus = "ready"
	}

	hasOwnerUnion := strings.TrimSpace(cfg.OwnerUnionID) != ""
	hasBotOwnerOpen := strings.TrimSpace(cfg.BotOwnerOpenID) != ""
	missingOwnerIdentity := !hasOwnerUnion && !hasBotOwnerOpen

	setupLine := "配置状态：setup_status=" + setupStatus
	if effectiveAppID != "" && missingOwnerIdentity {
		setupLine += "（推荐补齐 owner_union_id 或 bot_owner_open_id 以精准识别主人 is_owner）"
	}

	knowledgeStatus := "未配置"
	if kdir := strings.TrimSpace(cfg.KnowledgeRepoDir); kdir != "" {
		if st, err := os.Stat(kdir); err == nil && st.IsDir() {
			knowledgeStatus = "已配置(存在)"
		} else {
			knowledgeStatus = "已配置(路径不存在)"
		}
	}

	skillsStatus := "未配置"
	if cfg.skillHint() != "" {
		skillsStatus = "已配置"
	}

	defaultArchivePath := filepath.Clean(defaultExtConfig().ArchiveDBPath)
	curArchivePath := filepath.Clean(cfg.ArchiveDBPath)
	archivePathKind := "自定义路径"
	if curArchivePath == defaultArchivePath {
		archivePathKind = "默认路径"
	}
	archiveExists := false
	if st, err := os.Stat(cfg.ArchiveDBPath); err == nil && !st.IsDir() {
		archiveExists = true
	}
	archiveDBStatus := archivePathKind + "·未检测到"
	if archiveExists {
		archiveDBStatus = archivePathKind + "·存在"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "诊断助手状态：%s（纯 Go 单插件内置直连 · exec_mode=%s）\n", h.Status, h.ExecMode)
	fmt.Fprintf(&b, "机器人：%s（%s，profile=%s）\n", h.BotName, h.Bot.AppID, h.Bot.Profile)
	fmt.Fprintf(&b, "取证方式：%s\n", cfg.EvidenceMode)
	if cfg.machine() != "" {
		fmt.Fprintln(&b, "diagnostic_reader=selected_computer · check availability in the extension page")
	} else if cfg.diagnosticEnabled() {
		fmt.Fprintf(&b, "诊断工具：%s\n", cfg.diagnosticHealth())
	}
	fmt.Fprintf(&b, "三路长连接：connected=%t message_receive=%t bot_added=%t card_callback=%t active_runs=%d queued_runs=%d\n",
		h.Bot.Connected, h.Bot.Channels.MessageReceive, h.Bot.Channels.BotAdded, h.Bot.Channels.CardCallback,
		h.Bot.ActiveRuns, h.Bot.QueuedRuns)
	fmt.Fprintf(&b, "Case 统计：活跃 %d 起 / 累计 %d 起\n", h.ActiveCases, h.TotalCases)
	fmt.Fprintf(&b, "公共档案目录：%s\n", h.MemoryDir)
	if res := resolveExtensionHome(); res.LegacyFallback {
		fmt.Fprintf(&b, "兼容提示：当前运行于非沙箱模式且新扩展数据目录尚未初始化，已自动沿用宿主机旧目录（~/.local/share/feishu-oncall-agent 与 ~/.lark-cli）；如需启用沙箱，可后续按需迁移至 PERSONA_EXTENSION_DATA\n")
	}
	fmt.Fprintf(&b, "\n--- 配置体检 ---\n")
	fmt.Fprintf(&b, "%s\n", setupLine)
	fmt.Fprintf(&b, "核心项：app_id=%s bot_name=%s lark_profile=%s\n",
		configCorePresenceLabel(effectiveAppID),
		configCorePresenceLabel(effectiveBotName),
		configCorePresenceLabel(effectiveProfile))
	fmt.Fprintf(&b, "推荐项：owner_identity(owner_union_id=%s, bot_owner_open_id=%s) knowledge_repo_dir=%s business_skills=%s\n",
		configPresenceLabel(cfg.OwnerUnionID),
		configPresenceLabel(cfg.BotOwnerOpenID),
		knowledgeStatus,
		skillsStatus)
	fmt.Fprintf(&b, "可选 L0 增强（仅消息归档）：mention_watcher_enabled=%t archive_db=%s owner_open_id=%s owner_numeric_id=%s\n",
		cfg.MentionWatcherEnabled,
		archiveDBStatus,
		configPresenceLabel(cfg.OwnerOpenID),
		configPresenceLabel(cfg.OwnerNumericID))
	if cfg.MentionWatcherEnabled && !archiveExists {
		fmt.Fprintf(&b, "提示：未检测到 消息归档 数据库；若不需要 @本人 自动拉群，可设 mention_watcher_enabled=false 并忽略这 6 项配置\n")
	}
	fmt.Fprintf(&b, "setup_guide_path：%s", nonEmpty(strings.TrimSpace(guidePath), "未找到"))
	if setupStatus == "needs_config" || missingOwnerIdentity {
		guideTarget := nonEmpty(strings.TrimSpace(guidePath), "assets/prompts/setup-guide.md")
		fmt.Fprintf(&b, "\nFor setup, use Read to follow `%s`.", guideTarget)
	}
	return b.String()
}

func (a *extensionApp) healthWithStartupGrace(ctx context.Context) (*oncallHealth, error) {
	bot := a.currentBot()
	if bot == nil {
		return nil, fmt.Errorf("bot not initialized")
	}
	h := bot.Health()
	if h.OK && h.Bot.Connected {
		return h, nil
	}
	a.mu.Lock()
	startedAt := a.startedAt
	disableConsumers := a.disableConsumers
	a.mu.Unlock()
	if disableConsumers || time.Since(startedAt) > 8*time.Second {
		return h, nil
	}
	deadline := time.Now().Add(4 * time.Second)
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return bot.Health(), nil
		case <-ticker.C:
		}
		h = bot.Health()
		if h.OK && h.Bot.Connected {
			return h, nil
		}
	}
	return bot.Health(), nil
}

func sanitizeMemID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == ':' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	out := strings.TrimLeft(b.String(), "._:-")
	if out == "" {
		return "item"
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return out
}

func stripControls(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func nonEmpty(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	return s
}

func truncRunes(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	if maxLen == 1 {
		for _, r := range s {
			return string(r)
		}
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxLen-1 {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteRune('…')
	return b.String()
}
