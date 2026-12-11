package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	inboxTwinKey                       = "inbox.agent.enabled"
	inboxTwinAutoStartAgentKey         = "inbox.agent.auto_start_agent"
	inboxTwinAutoStartDelayKey         = "inbox.agent.auto_start_delay_minutes"
	inboxTwinAutoStartDelaySecondsKey  = "inbox.agent.auto_start_delay_seconds"
	inboxTwinAutoStartOffHoursOnlyKey  = "inbox.agent.auto_start_off_hours_only"
	inboxTwinAutoStartOffHoursDelayKey = "inbox.agent.auto_start_off_hours_delay_minutes"
	inboxTwinConcurrencyKey            = "inbox.agent.concurrency"
	inboxTwinGroupDebounceKey          = "inbox.agent.group_debounce_seconds"
	inboxTwinDMDebounceKey             = "inbox.agent.dm_debounce_seconds"
	inboxTwinActiveChatCooldownKey     = "inbox.agent.active_chat_cooldown_seconds"
	inboxTwinSessionReuseKey           = "inbox.agent.session_reuse_window_minutes"
)

var (
	errInboxTwinReadOnly              = i18n.Err("hub-self_settings.inbox_twin_read_only")
	errInboxTwinValue                 = i18n.Err("hub-self_settings.inbox_twin_value")
	errInboxTwinAutoStartValue        = i18n.Err("hub-self_settings.inbox_twin_auto_start_value")
	errInboxTwinDelayValue            = i18n.Err("hub-self_settings.inbox_twin_auto_start_delay_value")
	errInboxTwinDelaySecondsValue     = i18n.Err("hub-self_settings.inbox_twin_auto_start_delay_seconds_value")
	errInboxTwinOffHoursOnlyValue     = i18n.Err("hub-self_settings.inbox_twin_off_hours_only_value")
	errInboxTwinOffHoursDelay         = i18n.Err("hub-self_settings.inbox_twin_off_hours_delay_value")
	errInboxTwinConcurrencyValue      = i18n.Err("hub-self_settings.inbox_twin_concurrency_value")
	errInboxTwinDebounceValue         = i18n.Err("hub-self_settings.inbox_twin_group_debounce_value")
	errInboxTwinDMDebounceValue       = i18n.Err("hub-self_settings.inbox_twin_dm_debounce_value")
	errInboxTwinActiveChatCooldownVal = i18n.Err("hub-self_settings.inbox_twin_active_chat_cooldown_value")
	errInboxTwinSessionReuseVal       = i18n.Err("hub-self_settings.inbox_twin_session_reuse_value")
)

type inboxTwinSetting struct {
	Enabled                       bool   `json:"enabled"`
	AutoStartAgent                bool   `json:"auto_start_agent"`
	AutoStartDelayMinutes         int    `json:"auto_start_delay_minutes"`
	AutoStartDelaySeconds         int    `json:"auto_start_delay_seconds"`
	AutoStartOffHoursOnly         bool   `json:"auto_start_off_hours_only"`
	AutoStartOffHoursDelayMinutes *int   `json:"auto_start_off_hours_delay_minutes"`
	Concurrency                   int    `json:"concurrency"`
	GroupDebounceSeconds          int    `json:"group_debounce_seconds"`
	DMDebounceSeconds             int    `json:"dm_debounce_seconds"`
	ActiveChatCooldownSeconds     int    `json:"active_chat_cooldown_seconds"`
	SessionReuseWindowMinutes     int    `json:"session_reuse_window_minutes"`
	Source                        string `json:"source"`
	Writable                      bool   `json:"writable"`
	RestartRequired               bool   `json:"restart_required"`
}

type inboxTwinPatch struct {
	Enabled                       *bool
	AutoStartAgent                *bool
	AutoStartDelayMinutes         *int
	AutoStartDelaySeconds         *int
	AutoStartOffHoursOnly         *bool
	AutoStartOffHoursDelaySet     bool
	AutoStartOffHoursDelayMinutes *int
	Concurrency                   *int
	GroupDebounceSeconds          *int
	DMDebounceSeconds             *int
	ActiveChatCooldownSeconds     *int
	SessionReuseWindowMinutes     *int
}

func validInboxAutoStartDelay(minutes int) bool {
	return minutes >= 0 && minutes <= assistantwire.MaxInboxAutoStartDelayMinutes
}

func validInboxAutoStartDelaySeconds(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxAutoStartDelaySeconds
}

func validInboxConcurrency(n int) bool {
	return n >= assistantwire.MinInboxAgentConcurrency && n <= assistantwire.MaxInboxAgentConcurrency
}

func validInboxGroupDebounce(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxGroupDebounceSeconds
}

func validInboxDMDebounce(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxDMDebounceSeconds
}

func validInboxActiveChatCooldown(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxActiveChatCooldownSeconds
}

func validInboxSessionReuse(minutes int) bool {
	return minutes >= 0 && minutes <= assistantwire.MaxInboxSessionReuseMinutes
}

func (h *Manager) inboxTwin(ctx context.Context) (inboxTwinSetting, error) {
	out := inboxTwinSetting{
		AutoStartDelayMinutes:     assistantwire.DefaultInboxAutoStartDelayMinutes,
		AutoStartDelaySeconds:     assistantwire.DefaultInboxAutoStartDelaySeconds,
		Concurrency:               assistantwire.DefaultInboxAgentConcurrency,
		GroupDebounceSeconds:      assistantwire.DefaultInboxGroupDebounceSeconds,
		DMDebounceSeconds:         assistantwire.DefaultInboxDMDebounceSeconds,
		ActiveChatCooldownSeconds: assistantwire.DefaultInboxActiveChatCooldownSeconds,
		SessionReuseWindowMinutes: assistantwire.DefaultInboxSessionReuseMinutes,
		Source:                    "config",
		Writable:                  h.store != nil,
	}
	if h.cfg != nil {
		out.Enabled = h.cfg.Inbox.Agent.Enabled
		out.AutoStartAgent = h.cfg.Inbox.Agent.AutoStartAgent
		out.AutoStartDelaySeconds = h.cfg.Inbox.Agent.EffectiveAutoStartDelaySeconds()
		out.AutoStartDelayMinutes = h.cfg.Inbox.Agent.EffectiveAutoStartDelayMinutes()
		out.AutoStartOffHoursOnly = h.cfg.Inbox.Agent.AutoStartOffHoursOnly
		out.AutoStartOffHoursDelayMinutes = h.cfg.Inbox.Agent.EffectiveAutoStartOffHoursDelayMinutes()
		out.Concurrency = h.cfg.Inbox.Agent.EffectiveConcurrency()
		out.GroupDebounceSeconds = h.cfg.Inbox.Agent.EffectiveGroupDebounceSeconds()
		out.DMDebounceSeconds = h.cfg.Inbox.Agent.EffectiveDMDebounceSeconds()
		out.ActiveChatCooldownSeconds = h.cfg.Inbox.Agent.EffectiveActiveChatCooldownSeconds()
		out.SessionReuseWindowMinutes = h.cfg.Inbox.Agent.EffectiveSessionReuseWindowMinutes()
	}
	if h.store != nil {
		var override *bool
		found, err := h.store.Setting(ctx, inboxTwinKey, &override)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && override != nil {
			out.Enabled, out.Source = *override, "database"
		}
		var autoStart *bool
		found, err = h.store.Setting(ctx, inboxTwinAutoStartAgentKey, &autoStart)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && autoStart != nil {
			out.AutoStartAgent, out.Source = *autoStart, "database"
		}
		var delay *int
		found, err = h.store.Setting(ctx, inboxTwinAutoStartDelayKey, &delay)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && delay != nil {
			if !validInboxAutoStartDelay(*delay) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinAutoStartDelayKey, *delay)
			}
			out.AutoStartDelayMinutes, out.AutoStartDelaySeconds, out.Source = *delay, *delay*60, "database"
		}
		var delaySec *int
		found, err = h.store.Setting(ctx, inboxTwinAutoStartDelaySecondsKey, &delaySec)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && delaySec != nil {
			if !validInboxAutoStartDelaySeconds(*delaySec) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinAutoStartDelaySecondsKey, *delaySec)
			}
			out.AutoStartDelaySeconds, out.AutoStartDelayMinutes, out.Source = *delaySec, *delaySec/60, "database"
		}
		var offHoursOnly *bool
		found, err = h.store.Setting(ctx, inboxTwinAutoStartOffHoursOnlyKey, &offHoursOnly)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && offHoursOnly != nil {
			out.AutoStartOffHoursOnly, out.Source = *offHoursOnly, "database"
		}
		var offHoursDelay *int
		found, err = h.store.Setting(ctx, inboxTwinAutoStartOffHoursDelayKey, &offHoursDelay)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found {
			if offHoursDelay != nil && !validInboxAutoStartDelay(*offHoursDelay) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinAutoStartOffHoursDelayKey, *offHoursDelay)
			}
			out.AutoStartOffHoursDelayMinutes, out.Source = offHoursDelay, "database"
		}
		var concurrency *int
		found, err = h.store.Setting(ctx, inboxTwinConcurrencyKey, &concurrency)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && concurrency != nil {
			if !validInboxConcurrency(*concurrency) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinConcurrencyKey, *concurrency)
			}
			out.Concurrency, out.Source = *concurrency, "database"
		}
		var debounce *int
		found, err = h.store.Setting(ctx, inboxTwinGroupDebounceKey, &debounce)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && debounce != nil {
			if !validInboxGroupDebounce(*debounce) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinGroupDebounceKey, *debounce)
			}
			out.GroupDebounceSeconds, out.Source = *debounce, "database"
		}
		var dmDebounce *int
		found, err = h.store.Setting(ctx, inboxTwinDMDebounceKey, &dmDebounce)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && dmDebounce != nil {
			if !validInboxDMDebounce(*dmDebounce) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinDMDebounceKey, *dmDebounce)
			}
			out.DMDebounceSeconds, out.Source = *dmDebounce, "database"
		}
		var cooldown *int
		found, err = h.store.Setting(ctx, inboxTwinActiveChatCooldownKey, &cooldown)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && cooldown != nil {
			if !validInboxActiveChatCooldown(*cooldown) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinActiveChatCooldownKey, *cooldown)
			}
			out.ActiveChatCooldownSeconds, out.Source = *cooldown, "database"
		}
		var reuseMins *int
		found, err = h.store.Setting(ctx, inboxTwinSessionReuseKey, &reuseMins)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && reuseMins != nil {
			if !validInboxSessionReuse(*reuseMins) {
				return inboxTwinSetting{}, fmt.Errorf("%s out of range: %d", inboxTwinSessionReuseKey, *reuseMins)
			}
			out.SessionReuseWindowMinutes, out.Source = *reuseMins, "database"
		}
	}
	return out, nil
}

// Keep writes and notifications in order, so a quick off/on still returns unfinished work before handling resumes.
func (h *Manager) setInboxTwin(ctx context.Context, enabled bool) (inboxTwinSetting, error) {
	return h.setInboxTwinPatch(ctx, inboxTwinPatch{Enabled: &enabled})
}

func (h *Manager) setInboxTwinPatch(ctx context.Context, patch inboxTwinPatch) (inboxTwinSetting, error) {
	if h.store == nil {
		return inboxTwinSetting{}, errInboxTwinReadOnly
	}
	if patch.AutoStartDelayMinutes != nil && !validInboxAutoStartDelay(*patch.AutoStartDelayMinutes) {
		return inboxTwinSetting{}, errInboxTwinDelayValue
	}
	if patch.AutoStartDelaySeconds != nil && !validInboxAutoStartDelaySeconds(*patch.AutoStartDelaySeconds) {
		return inboxTwinSetting{}, errInboxTwinDelaySecondsValue
	}
	if patch.AutoStartOffHoursDelaySet && patch.AutoStartOffHoursDelayMinutes != nil && !validInboxAutoStartDelay(*patch.AutoStartOffHoursDelayMinutes) {
		return inboxTwinSetting{}, errInboxTwinOffHoursDelay
	}
	if patch.Concurrency != nil && !validInboxConcurrency(*patch.Concurrency) {
		return inboxTwinSetting{}, errInboxTwinConcurrencyValue
	}
	if patch.GroupDebounceSeconds != nil && !validInboxGroupDebounce(*patch.GroupDebounceSeconds) {
		return inboxTwinSetting{}, errInboxTwinDebounceValue
	}
	if patch.DMDebounceSeconds != nil && !validInboxDMDebounce(*patch.DMDebounceSeconds) {
		return inboxTwinSetting{}, errInboxTwinDMDebounceValue
	}
	if patch.ActiveChatCooldownSeconds != nil && !validInboxActiveChatCooldown(*patch.ActiveChatCooldownSeconds) {
		return inboxTwinSetting{}, errInboxTwinActiveChatCooldownVal
	}
	if patch.SessionReuseWindowMinutes != nil && !validInboxSessionReuse(*patch.SessionReuseWindowMinutes) {
		return inboxTwinSetting{}, errInboxTwinSessionReuseVal
	}
	h.inbox.twinMu.Lock()
	defer h.inbox.twinMu.Unlock()
	state, err := h.inboxTwin(ctx)
	if err != nil {
		return inboxTwinSetting{}, err
	}
	if patch.Enabled != nil {
		if err := h.store.PutSetting(ctx, inboxTwinKey, *patch.Enabled); err != nil {
			return inboxTwinSetting{}, err
		}
		state.Enabled = *patch.Enabled
	}
	if patch.AutoStartAgent != nil {
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartAgentKey, *patch.AutoStartAgent); err != nil {
			return inboxTwinSetting{}, err
		}
		state.AutoStartAgent = *patch.AutoStartAgent
	}
	if patch.AutoStartDelaySeconds != nil {
		sec := *patch.AutoStartDelaySeconds
		mins := sec / 60
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelaySecondsKey, sec); err != nil {
			return inboxTwinSetting{}, err
		}
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelayKey, mins); err != nil {
			return inboxTwinSetting{}, err
		}
		state.AutoStartDelaySeconds, state.AutoStartDelayMinutes = sec, mins
	} else if patch.AutoStartDelayMinutes != nil {
		mins := *patch.AutoStartDelayMinutes
		sec := mins * 60
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelayKey, mins); err != nil {
			return inboxTwinSetting{}, err
		}
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelaySecondsKey, sec); err != nil {
			return inboxTwinSetting{}, err
		}
		state.AutoStartDelayMinutes, state.AutoStartDelaySeconds = mins, sec
	}
	if patch.AutoStartOffHoursOnly != nil {
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartOffHoursOnlyKey, *patch.AutoStartOffHoursOnly); err != nil {
			return inboxTwinSetting{}, err
		}
		state.AutoStartOffHoursOnly = *patch.AutoStartOffHoursOnly
	}
	if patch.AutoStartOffHoursDelaySet {
		var persisted *int
		if patch.AutoStartOffHoursDelayMinutes != nil {
			v := *patch.AutoStartOffHoursDelayMinutes
			persisted = &v
		}
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartOffHoursDelayKey, persisted); err != nil {
			return inboxTwinSetting{}, err
		}
		state.AutoStartOffHoursDelayMinutes = persisted
	}
	if patch.Concurrency != nil {
		if err := h.store.PutSetting(ctx, inboxTwinConcurrencyKey, *patch.Concurrency); err != nil {
			return inboxTwinSetting{}, err
		}
		state.Concurrency = *patch.Concurrency
	}
	if patch.GroupDebounceSeconds != nil {
		if err := h.store.PutSetting(ctx, inboxTwinGroupDebounceKey, *patch.GroupDebounceSeconds); err != nil {
			return inboxTwinSetting{}, err
		}
		state.GroupDebounceSeconds = *patch.GroupDebounceSeconds
	}
	if patch.DMDebounceSeconds != nil {
		if err := h.store.PutSetting(ctx, inboxTwinDMDebounceKey, *patch.DMDebounceSeconds); err != nil {
			return inboxTwinSetting{}, err
		}
		state.DMDebounceSeconds = *patch.DMDebounceSeconds
	}
	if patch.ActiveChatCooldownSeconds != nil {
		if err := h.store.PutSetting(ctx, inboxTwinActiveChatCooldownKey, *patch.ActiveChatCooldownSeconds); err != nil {
			return inboxTwinSetting{}, err
		}
		state.ActiveChatCooldownSeconds = *patch.ActiveChatCooldownSeconds
	}
	if patch.SessionReuseWindowMinutes != nil {
		if err := h.store.PutSetting(ctx, inboxTwinSessionReuseKey, *patch.SessionReuseWindowMinutes); err != nil {
			return inboxTwinSetting{}, err
		}
		state.SessionReuseWindowMinutes = *patch.SessionReuseWindowMinutes
	}
	state.Source, state.Writable = "database", true
	delay := state.AutoStartDelayMinutes
	delaySec := state.AutoStartDelaySeconds
	debounce := state.GroupDebounceSeconds
	dmDebounce := state.DMDebounceSeconds
	cooldown := state.ActiveChatCooldownSeconds
	reuseMins := state.SessionReuseWindowMinutes
	var offHoursDelay *int
	if state.AutoStartOffHoursDelayMinutes != nil {
		v := *state.AutoStartOffHoursDelayMinutes
		offHoursDelay = &v
	}
	// A client that disconnects after the commit must still wake the assistant.
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := buswire.Call(notifyCtx, assistantCaller(h.callAssistant), assistantwire.InboxTwinChangedMethod,
		assistantwire.InboxTwinChanged{
			Enabled:                       state.Enabled,
			AutoStartAgent:                state.AutoStartAgent,
			AutoStartDelayMinutes:         &delay,
			AutoStartDelaySeconds:         &delaySec,
			AutoStartOffHoursOnly:         state.AutoStartOffHoursOnly,
			AutoStartOffHoursDelayMinutes: offHoursDelay,
			Concurrency:                   state.Concurrency,
			GroupDebounceSeconds:          &debounce,
			DMDebounceSeconds:             &dmDebounce,
			ActiveChatCooldownSeconds:     &cooldown,
			SessionReuseWindowMinutes:     &reuseMins,
		}); err != nil {
		h.logf("inbox: notifying the assistant of the AI twin setting: %v", err)
		h.kickInbox()
	}
	return state, nil
}

func (h *Manager) inboxTwinSettingsRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/settings/inbox-twin", h.inboxTwinSettingsHTTP)
	api.HandleFunc("PUT /api/v1/settings/inbox-twin", h.inboxTwinSettingsHTTP)
}

func decodeInboxTwinPatch(r *http.Request, w http.ResponseWriter) (inboxTwinPatch, error) {
	var in struct {
		Enabled                       json.RawMessage `json:"enabled"`
		AutoStartAgent                json.RawMessage `json:"auto_start_agent"`
		AutoStartDelayMinutes         json.RawMessage `json:"auto_start_delay_minutes"`
		AutoStartDelaySeconds         json.RawMessage `json:"auto_start_delay_seconds"`
		AutoStartOffHoursOnly         json.RawMessage `json:"auto_start_off_hours_only"`
		AutoStartOffHoursDelayMinutes json.RawMessage `json:"auto_start_off_hours_delay_minutes"`
		Concurrency                   json.RawMessage `json:"concurrency"`
		GroupDebounceSeconds          json.RawMessage `json:"group_debounce_seconds"`
		DMDebounceSeconds             json.RawMessage `json:"dm_debounce_seconds"`
		ActiveChatCooldownSeconds     json.RawMessage `json:"active_chat_cooldown_seconds"`
		SessionReuseWindowMinutes     json.RawMessage `json:"session_reuse_window_minutes"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return inboxTwinPatch{}, err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		return inboxTwinPatch{}, err
	}
	if len(in.Enabled) == 0 && len(in.AutoStartAgent) == 0 && len(in.AutoStartDelayMinutes) == 0 &&
		len(in.AutoStartDelaySeconds) == 0 && len(in.AutoStartOffHoursOnly) == 0 &&
		len(in.AutoStartOffHoursDelayMinutes) == 0 && len(in.Concurrency) == 0 &&
		len(in.GroupDebounceSeconds) == 0 && len(in.DMDebounceSeconds) == 0 &&
		len(in.ActiveChatCooldownSeconds) == 0 && len(in.SessionReuseWindowMinutes) == 0 {
		return inboxTwinPatch{}, errInboxTwinValue
	}
	var patch inboxTwinPatch
	if len(in.Enabled) > 0 {
		var v *bool
		if err := json.Unmarshal(in.Enabled, &v); err != nil || v == nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.Enabled = v
	}
	if len(in.AutoStartAgent) > 0 {
		var v *bool
		if err := json.Unmarshal(in.AutoStartAgent, &v); err != nil || v == nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartAgent = v
	}
	if len(in.AutoStartDelayMinutes) > 0 {
		var v *int
		if err := json.Unmarshal(in.AutoStartDelayMinutes, &v); err != nil || v == nil || !validInboxAutoStartDelay(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartDelayMinutes = v
	}
	if len(in.AutoStartDelaySeconds) > 0 {
		var v *int
		if err := json.Unmarshal(in.AutoStartDelaySeconds, &v); err != nil || v == nil || !validInboxAutoStartDelaySeconds(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartDelaySeconds = v
	}
	if len(in.AutoStartOffHoursOnly) > 0 {
		var v *bool
		if err := json.Unmarshal(in.AutoStartOffHoursOnly, &v); err != nil || v == nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartOffHoursOnly = v
	}
	if len(in.AutoStartOffHoursDelayMinutes) > 0 {
		var v *int
		if err := json.Unmarshal(in.AutoStartOffHoursDelayMinutes, &v); err != nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		if v != nil && !validInboxAutoStartDelay(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartOffHoursDelaySet = true
		patch.AutoStartOffHoursDelayMinutes = v
	}
	if len(in.Concurrency) > 0 {
		var v *int
		if err := json.Unmarshal(in.Concurrency, &v); err != nil || v == nil || !validInboxConcurrency(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.Concurrency = v
	}
	if len(in.GroupDebounceSeconds) > 0 {
		var v *int
		if err := json.Unmarshal(in.GroupDebounceSeconds, &v); err != nil || v == nil || !validInboxGroupDebounce(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.GroupDebounceSeconds = v
	}
	if len(in.DMDebounceSeconds) > 0 {
		var v *int
		if err := json.Unmarshal(in.DMDebounceSeconds, &v); err != nil || v == nil || !validInboxDMDebounce(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.DMDebounceSeconds = v
	}
	if len(in.ActiveChatCooldownSeconds) > 0 {
		var v *int
		if err := json.Unmarshal(in.ActiveChatCooldownSeconds, &v); err != nil || v == nil || !validInboxActiveChatCooldown(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.ActiveChatCooldownSeconds = v
	}
	if len(in.SessionReuseWindowMinutes) > 0 {
		var v *int
		if err := json.Unmarshal(in.SessionReuseWindowMinutes, &v); err != nil || v == nil || !validInboxSessionReuse(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.SessionReuseWindowMinutes = v
	}
	return patch, nil
}

func (h *Manager) inboxTwinSettingsHTTP(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r.Context())
	if p.Role != roleFull || p.Paired || p.Extension != "" {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-self_settings.inbox_twin_full_access"))
		return
	}
	ctx := r.Context()
	var state inboxTwinSetting
	var err error
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		state, err = h.inboxTwin(ctx)
	} else {
		patch, decErr := decodeInboxTwinPatch(r, w)
		if decErr != nil {
			writeBodyErr(w, decErr, errInboxTwinValue)
			return
		}
		state, err = h.setInboxTwinPatch(ctx, patch)
	}
	if errors.Is(err, errInboxTwinReadOnly) {
		writeErrCode(w, http.StatusServiceUnavailable, "inbox_twin_read_only", errInboxTwinReadOnly)
		return
	}
	if err != nil {
		h.logf("inbox: AI twin setting: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "inbox_twin_unavailable", i18n.Err("hub-self_settings.inbox_twin_unavailable"))
		return
	}
	writeJSON(w, state)
}

func (h *Manager) setInboxTwinSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var enabled *bool
	if err := json.Unmarshal(v, &enabled); err != nil || enabled == nil {
		return nil, errInboxTwinValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.Enabled == *enabled {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.FormatBool(current.Enabled), strconv.FormatBool(*enabled)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwin(ctx, *enabled); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinAutoStartAgentSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var enabled *bool
	if err := json.Unmarshal(v, &enabled); err != nil || enabled == nil {
		return nil, errInboxTwinAutoStartValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_auto_start_agent")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.AutoStartAgent == *enabled {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.FormatBool(current.AutoStartAgent), strconv.FormatBool(*enabled)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinAutoStartAgentKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{AutoStartAgent: enabled}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinAutoStartDelaySetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var minutes *int
	if err := json.Unmarshal(v, &minutes); err != nil || minutes == nil || !validInboxAutoStartDelay(*minutes) {
		return nil, errInboxTwinDelayValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_auto_start_delay")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.AutoStartDelaySeconds == *minutes*60 {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.AutoStartDelayMinutes), strconv.Itoa(*minutes)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinAutoStartDelayKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{AutoStartDelayMinutes: minutes}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinOffHoursOnlySetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var enabled *bool
	if err := json.Unmarshal(v, &enabled); err != nil || enabled == nil {
		return nil, errInboxTwinOffHoursOnlyValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_off_hours_only")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.AutoStartOffHoursOnly == *enabled {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.FormatBool(current.AutoStartOffHoursOnly), strconv.FormatBool(*enabled)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinAutoStartOffHoursOnlyKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{AutoStartOffHoursOnly: enabled}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinOffHoursDelaySetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var minutes *int
	if err := json.Unmarshal(v, &minutes); err != nil {
		return nil, errInboxTwinOffHoursDelay
	}
	if minutes != nil && !validInboxAutoStartDelay(*minutes) {
		return nil, errInboxTwinOffHoursDelay
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_off_hours_delay")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	same := (current.AutoStartOffHoursDelayMinutes == nil && minutes == nil) ||
		(current.AutoStartOffHoursDelayMinutes != nil && minutes != nil && *current.AutoStartOffHoursDelayMinutes == *minutes)
	if same {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	fmtOpt := func(p *int) string {
		if p == nil {
			return ss(l, "none")
		}
		return strconv.Itoa(*p)
	}
	before, after := fmtOpt(current.AutoStartOffHoursDelayMinutes), fmtOpt(minutes)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinAutoStartOffHoursDelayKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{AutoStartOffHoursDelaySet: true, AutoStartOffHoursDelayMinutes: minutes}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinConcurrencySetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var concurrency *int
	if err := json.Unmarshal(v, &concurrency); err != nil || concurrency == nil || !validInboxConcurrency(*concurrency) {
		return nil, errInboxTwinConcurrencyValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_concurrency")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.Concurrency == *concurrency {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.Concurrency), strconv.Itoa(*concurrency)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinConcurrencyKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{Concurrency: concurrency}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinGroupDebounceSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var seconds *int
	if err := json.Unmarshal(v, &seconds); err != nil || seconds == nil || !validInboxGroupDebounce(*seconds) {
		return nil, errInboxTwinDebounceValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_group_debounce")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.GroupDebounceSeconds == *seconds {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.GroupDebounceSeconds), strconv.Itoa(*seconds)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinGroupDebounceKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{GroupDebounceSeconds: seconds}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinAutoStartDelaySecondsSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var seconds *int
	if err := json.Unmarshal(v, &seconds); err != nil || seconds == nil || !validInboxAutoStartDelaySeconds(*seconds) {
		return nil, errInboxTwinDelaySecondsValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_auto_start_delay_seconds")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.AutoStartDelaySeconds == *seconds {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.AutoStartDelaySeconds), strconv.Itoa(*seconds)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinAutoStartDelaySecondsKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{AutoStartDelaySeconds: seconds}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinDMDebounceSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var seconds *int
	if err := json.Unmarshal(v, &seconds); err != nil || seconds == nil || !validInboxDMDebounce(*seconds) {
		return nil, errInboxTwinDMDebounceValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_dm_debounce")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.DMDebounceSeconds == *seconds {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.DMDebounceSeconds), strconv.Itoa(*seconds)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinDMDebounceKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{DMDebounceSeconds: seconds}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinActiveChatCooldownSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var seconds *int
	if err := json.Unmarshal(v, &seconds); err != nil || seconds == nil || !validInboxActiveChatCooldown(*seconds) {
		return nil, errInboxTwinActiveChatCooldownVal
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_active_chat_cooldown")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.ActiveChatCooldownSeconds == *seconds {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.ActiveChatCooldownSeconds), strconv.Itoa(*seconds)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinActiveChatCooldownKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{ActiveChatCooldownSeconds: seconds}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}

func (h *Manager) setInboxTwinSessionReuseSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var minutes *int
	if err := json.Unmarshal(v, &minutes); err != nil || minutes == nil || !validInboxSessionReuse(*minutes) {
		return nil, errInboxTwinSessionReuseVal
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin_session_reuse")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.SessionReuseWindowMinutes == *minutes {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.Itoa(current.SessionReuseWindowMinutes), strconv.Itoa(*minutes)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinSessionReuseKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwinPatch(ctx, inboxTwinPatch{SessionReuseWindowMinutes: minutes}); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}
