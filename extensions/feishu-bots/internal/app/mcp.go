package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (s *Service) handleMCPTools(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "call":
		var req wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		switch req.Contribution.String() {
		case "feishubots_list":
			return s.toolList(json.RawMessage(req.Args))
		case "feishubots_upsert_bot", "feishubots_delete_bot", "feishubots_set_rule", "feishubots_join_meeting":
			return nil, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: req.Contribution.String() + " is a write tool; use mcp_tools.describe + mcp_tools.do"}
		default:
			return nil, ext.NoContribution(req.Contribution.String())
		}

	case "describe":
		var req wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		return s.describeWriteTool(req.Contribution.String(), json.RawMessage(req.Args))

	case "do":
		var req wire.MCPToolDoParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if req.RequestID == "" {
			return nil, &ext.Error{Code: "invalid", Message: "request_id is required"}
		}
		return s.doWriteTool(ctx, req.Contribution.String(), json.RawMessage(req.Args), req.RequestID.String())

	default:
		return nil, ext.UnknownMethod(ext.MCPToolsNamespace + "." + method)
	}
}

func (s *Service) describeWriteTool(name string, args json.RawMessage) (wire.MCPToolDescribeResult, error) {
	switch name {
	case "feishubots_upsert_bot":
		var in struct {
			BotID string `json:"bot_id"`
			Name  string `json:"name"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		label := strings.TrimSpace(in.Name)
		if label == "" {
			label = in.BotID
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Create or update Feishu bot %q (%s) configuration and reconnect its long connection.", label, in.BotID),
		}, nil

	case "feishubots_delete_bot":
		var in struct {
			BotID string `json:"bot_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Stop and delete Feishu bot %q along with its stored credentials and routes.", in.BotID),
		}, nil

	case "feishubots_set_rule":
		var in struct {
			BotID  string `json:"bot_id"`
			RuleID string `json:"rule_id"`
			ChatID string `json:"chat_id"`
			Mode   string `json:"mode"`
			Delete bool   `json:"delete"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" || strings.TrimSpace(in.RuleID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id and rule_id are required"}
		}
		if in.Delete {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Delete proactive rule %q from Feishu bot %q.", in.RuleID, in.BotID),
			}, nil
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Save proactive rule %q (chat=%s, mode=%s) on Feishu bot %q.", in.RuleID, in.ChatID, in.Mode, in.BotID),
		}, nil

	case "feishubots_join_meeting":
		var in struct {
			BotID          string `json:"bot_id"`
			MeetingNo      string `json:"meeting_no"`
			LeaveMeetingID string `json:"leave_meeting_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		if strings.TrimSpace(in.LeaveMeetingID) != "" {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Have Feishu bot %q leave meeting %s.", in.BotID, in.LeaveMeetingID),
			}, nil
		}
		if strings.TrimSpace(in.MeetingNo) == "" {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("List recent Feishu meetings for bot %q.", in.BotID),
			}, nil
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Have Feishu bot %q join live Feishu meeting %s.", in.BotID, in.MeetingNo),
		}, nil

	default:
		return wire.MCPToolDescribeResult{}, ext.NoContribution(name)
	}
}

func requestKey(name string, args json.RawMessage) string {
	var canonical any
	normalized := args
	if json.Unmarshal(args, &canonical) == nil {
		if b, err := json.Marshal(canonical); err == nil {
			normalized = b
		}
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), normalized...))
	return hex.EncodeToString(sum[:])
}

// doWriteTool executes an approved write once per request_id.
// Receipts are recorded ONLY after successful execution; a failed attempt is never marked completed,
// and reusing a completed request_id with different tool/arguments returns a conflict error.
func (s *Service) doWriteTool(ctx context.Context, name string, args json.RawMessage, reqID string) (wire.MCPToolCallResult, error) {
	key := requestKey(name, args)

	s.mu.Lock()
	if prev, ok := s.receipts[reqID]; ok {
		s.mu.Unlock()
		if prev.key != key {
			return wire.MCPToolCallResult{}, &ext.Error{
				Code:    "conflict",
				Message: fmt.Sprintf("request_id %q was already used with different tool arguments", reqID),
			}
		}
		return prev.result, nil
	}
	s.mu.Unlock()

	var (
		res wire.MCPToolCallResult
		err error
	)
	switch name {
	case "feishubots_upsert_bot":
		res, err = s.toolUpsertBot(args)
	case "feishubots_delete_bot":
		res, err = s.toolDeleteBot(args)
	case "feishubots_set_rule":
		res, err = s.toolSetRule(args)
	case "feishubots_join_meeting":
		res, err = s.toolJoinMeeting(ctx, args)
	default:
		return wire.MCPToolCallResult{}, ext.NoContribution(name)
	}
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}

	s.mu.Lock()
	if len(s.receipts) > 1000 {
		clear(s.receipts)
	}
	s.receipts[reqID] = writeReceipt{key: key, result: res}
	s.mu.Unlock()
	return res, nil
}

func mcpJSON(v any) (wire.MCPToolCallResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	return wire.MCPToolCallResult{Text: string(b)}, nil
}

func (s *Service) toolList(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID string `json:"bot_id"`
	}
	if len(args) > 0 {
		_ = json.Unmarshal(args, &in)
	}
	type botRow struct {
		store.BotConfig
		Connected bool   `json:"connected"`
		LastError string `json:"last_error,omitempty"`
		HasSecret bool   `json:"has_secret"`
	}
	bots := s.store.ListBots()
	var rows []botRow
	for _, b := range bots {
		if in.BotID != "" && b.ID != in.BotID {
			continue
		}
		hasSecret := b.AppSecret != ""
		row := botRow{BotConfig: b.Redacted(), HasSecret: hasSecret}
		if secErr := s.store.BotSecretError(b.ID); secErr != "" {
			row.LastError = "credentials locked: " + secErr
		} else if store.IsSealed(b.AppSecret) || store.IsSealed(b.Meeting.CalendarUserToken) {
			row.LastError = "credentials locked: bot_secrets_key unavailable"
		} else if r := s.currentRunner(b.ID); r != nil {
			st := r.conn.State()
			row.Connected = st.Connected
			row.LastError = st.Error
		}
		rows = append(rows, row)
	}
	return mcpJSON(map[string]any{
		"bots":     rows,
		"meetings": s.store.ListMeetings(in.BotID),
	})
}

func (s *Service) toolUpsertBot(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID                  string   `json:"bot_id"`
		Name                   *string  `json:"name"`
		Enabled                *bool    `json:"enabled"`
		AppID                  *string  `json:"app_id"`
		Domain                 *string  `json:"domain"`
		OwnerOpenID            *string  `json:"owner_open_id"`
		SystemPrompt           *string  `json:"system_prompt"`
		Space                  *string  `json:"space"`
		Launcher               *string  `json:"launcher"`
		MachineID              *string  `json:"machine_id"`
		RouteMode              *string  `json:"route_mode"`
		PermitMode             *string  `json:"permit_mode"`
		DefaultShadow          *bool    `json:"default_shadow"`
		MeetingAutoJoin        *bool    `json:"meeting_auto_join"`
		MeetingAcceptInvites   *bool    `json:"meeting_accept_invites"`
		MeetingTitleKeywords   []string `json:"meeting_title_keywords"`
		MeetingExcludeKeywords []string `json:"meeting_exclude_keywords"`
		MeetingGreeting        *string  `json:"meeting_greeting"`
		MeetingSummaryPrompt   *string  `json:"meeting_summary_prompt"`
		MeetingQAEnabled       *bool    `json:"meeting_qa_enabled"`
		MeetingWakeKeywords    []string `json:"meeting_wake_keywords"`
		MeetingQACooldownSec   *int     `json:"meeting_qa_cooldown_sec"`
		MeetingSpace           *string  `json:"meeting_space"`
		MeetingLauncher        *string  `json:"meeting_launcher"`
		MeetingModel           *string  `json:"meeting_model"`
		MeetingEffort          *string  `json:"meeting_effort"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	cfg, exists := s.store.GetBot(in.BotID)
	if !exists {
		cfg = store.BotConfig{
			ID:         in.BotID,
			Enabled:    true,
			Domain:     "feishu",
			RouteMode:  store.RoutePerThread,
			PermitMode: store.PermitAskOwner,
		}
	}
	if in.Name != nil {
		cfg.Name = *in.Name
	}
	if in.Enabled != nil {
		cfg.Enabled = *in.Enabled
	}
	if in.AppID != nil {
		cfg.AppID = *in.AppID
	}
	if in.Domain != nil {
		cfg.Domain = *in.Domain
	}
	if in.OwnerOpenID != nil {
		cfg.OwnerOpenID = *in.OwnerOpenID
	}
	if in.SystemPrompt != nil {
		cfg.SystemPrompt = *in.SystemPrompt
	}
	if in.Space != nil {
		cfg.Space = *in.Space
	}
	if in.Launcher != nil {
		cfg.Launcher = *in.Launcher
	}
	if in.MachineID != nil {
		cfg.MachineID = *in.MachineID
	}
	if in.RouteMode != nil {
		cfg.RouteMode = *in.RouteMode
	}
	if in.PermitMode != nil {
		cfg.PermitMode = *in.PermitMode
	}
	if in.DefaultShadow != nil {
		cfg.DefaultShadow = *in.DefaultShadow
	}
	if in.MeetingAutoJoin != nil {
		cfg.Meeting.AutoJoin = *in.MeetingAutoJoin
	}
	if in.MeetingAcceptInvites != nil {
		cfg.Meeting.AcceptInvites = *in.MeetingAcceptInvites
	}
	if in.MeetingTitleKeywords != nil {
		cfg.Meeting.TitleKeywords = in.MeetingTitleKeywords
	}
	if in.MeetingExcludeKeywords != nil {
		cfg.Meeting.ExcludeKeywords = in.MeetingExcludeKeywords
	}
	if in.MeetingGreeting != nil {
		cfg.Meeting.Greeting = *in.MeetingGreeting
	}
	if in.MeetingSummaryPrompt != nil {
		cfg.Meeting.SummaryPrompt = *in.MeetingSummaryPrompt
	}
	if in.MeetingQAEnabled != nil {
		cfg.Meeting.QAEnabled = *in.MeetingQAEnabled
	}
	if in.MeetingWakeKeywords != nil {
		cfg.Meeting.WakeKeywords = in.MeetingWakeKeywords
	}
	if in.MeetingQACooldownSec != nil {
		cfg.Meeting.QACooldownSec = *in.MeetingQACooldownSec
	}
	if in.MeetingSpace != nil {
		cfg.Meeting.Space = *in.MeetingSpace
	}
	if in.MeetingLauncher != nil {
		cfg.Meeting.Launcher = *in.MeetingLauncher
	}
	if in.MeetingModel != nil {
		cfg.Meeting.Model = *in.MeetingModel
	}
	if in.MeetingEffort != nil {
		cfg.Meeting.Effort = *in.MeetingEffort
	}

	saved, err := s.store.UpsertBot(cfg)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	s.syncAllRunners()
	return mcpJSON(map[string]any{"ok": true, "bot": saved.Redacted()})
}

func (s *Service) toolDeleteBot(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID string `json:"bot_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	deleted, err := s.store.DeleteBot(in.BotID)
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	s.syncAllRunners()
	return mcpJSON(map[string]any{"ok": true, "deleted": deleted, "bot_id": in.BotID})
}

func (s *Service) toolSetRule(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID              string `json:"bot_id"`
		RuleID             string `json:"rule_id"`
		Delete             bool   `json:"delete"`
		Name               string `json:"name"`
		ChatID             string `json:"chat_id"`
		ChatNamePattern    string `json:"chat_name_pattern"`
		ChatDescPattern    string `json:"chat_desc_pattern"`
		ChatExcludePattern string `json:"chat_exclude_pattern"`
		Pattern            string `json:"pattern"`
		Prompt             string `json:"prompt"`
		Mode               string `json:"mode"`
		Enabled            *bool  `json:"enabled"`
		TriggerOnJoin      bool   `json:"trigger_on_join"`
		IncludeBots        bool   `json:"include_bots"`
		CooldownSec        int    `json:"cooldown_sec"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	rule := store.TriggerRule{
		ID:                 in.RuleID,
		Name:               in.Name,
		ChatID:             in.ChatID,
		ChatNamePattern:    in.ChatNamePattern,
		ChatDescPattern:    in.ChatDescPattern,
		ChatExcludePattern: in.ChatExcludePattern,
		Pattern:            in.Pattern,
		Prompt:             in.Prompt,
		Mode:               in.Mode,
		Enabled:            enabled,
		TriggerOnJoin:      in.TriggerOnJoin,
		IncludeBots:        in.IncludeBots,
		CooldownSec:        in.CooldownSec,
	}
	saved, err := s.store.UpsertRule(in.BotID, rule, in.Delete)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	s.syncAllRunners()
	return mcpJSON(map[string]any{"ok": true, "bot_id": saved.ID, "rules": saved.Rules})
}

func (s *Service) toolJoinMeeting(ctx context.Context, args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID          string `json:"bot_id"`
		MeetingNo      string `json:"meeting_no"`
		Password       string `json:"password"`
		LeaveMeetingID string `json:"leave_meeting_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	cfg, ok := s.store.GetBot(in.BotID)
	if !ok {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("bot %q not found", in.BotID)}
	}
	if strings.TrimSpace(in.LeaveMeetingID) != "" {
		if err := s.meeting.Leave(ctx, cfg.ID, in.LeaveMeetingID); err != nil {
			return wire.MCPToolCallResult{}, err
		}
		return mcpJSON(map[string]any{"ok": true, "left": in.LeaveMeetingID})
	}
	if strings.TrimSpace(in.MeetingNo) == "" {
		return mcpJSON(map[string]any{"meetings": s.store.ListMeetings(cfg.ID)})
	}
	client := s.clientFor(cfg)
	if client == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "bot is missing App ID / App Secret"}
	}
	rec, err := s.meeting.JoinByNumber(ctx, cfg, client, in.MeetingNo, in.Password, "Manual join")
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	return mcpJSON(map[string]any{"ok": true, "meeting": rec})
}
