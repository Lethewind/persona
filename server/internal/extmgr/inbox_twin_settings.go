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
	inboxTwinKey               = "inbox.agent.enabled"
	inboxTwinAutoStartAgentKey = "inbox.agent.auto_start_agent"
	inboxTwinAutoStartDelayKey = "inbox.agent.auto_start_delay_minutes"
)

var (
	errInboxTwinReadOnly       = i18n.Err("hub-self_settings.inbox_twin_read_only")
	errInboxTwinValue          = i18n.Err("hub-self_settings.inbox_twin_value")
	errInboxTwinAutoStartValue = i18n.Err("hub-self_settings.inbox_twin_auto_start_value")
	errInboxTwinDelayValue     = i18n.Err("hub-self_settings.inbox_twin_auto_start_delay_value")
)

type inboxTwinSetting struct {
	Enabled               bool   `json:"enabled"`
	AutoStartAgent        bool   `json:"auto_start_agent"`
	AutoStartDelayMinutes int    `json:"auto_start_delay_minutes"`
	Source                string `json:"source"`
	Writable              bool   `json:"writable"`
	RestartRequired       bool   `json:"restart_required"`
}

type inboxTwinPatch struct {
	Enabled               *bool
	AutoStartAgent        *bool
	AutoStartDelayMinutes *int
}

func validInboxAutoStartDelay(minutes int) bool {
	return minutes >= 0 && minutes <= assistantwire.MaxInboxAutoStartDelayMinutes
}

func (h *Manager) inboxTwin(ctx context.Context) (inboxTwinSetting, error) {
	out := inboxTwinSetting{
		AutoStartDelayMinutes: assistantwire.DefaultInboxAutoStartDelayMinutes,
		Source:                "config",
		Writable:              h.store != nil,
	}
	if h.cfg != nil {
		out.Enabled = h.cfg.Inbox.Agent.Enabled
		out.AutoStartAgent = h.cfg.Inbox.Agent.AutoStartAgent
		out.AutoStartDelayMinutes = h.cfg.Inbox.Agent.EffectiveAutoStartDelayMinutes()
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
			out.AutoStartDelayMinutes, out.Source = *delay, "database"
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
	if patch.AutoStartDelayMinutes != nil {
		if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelayKey, *patch.AutoStartDelayMinutes); err != nil {
			return inboxTwinSetting{}, err
		}
		state.AutoStartDelayMinutes = *patch.AutoStartDelayMinutes
	}
	state.Source, state.Writable = "database", true
	delay := state.AutoStartDelayMinutes
	// A client that disconnects after the commit must still wake the assistant.
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := buswire.Call(notifyCtx, assistantCaller(h.callAssistant), assistantwire.InboxTwinChangedMethod,
		assistantwire.InboxTwinChanged{
			Enabled:               state.Enabled,
			AutoStartAgent:        state.AutoStartAgent,
			AutoStartDelayMinutes: &delay,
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
		Enabled               *json.RawMessage `json:"enabled"`
		AutoStartAgent        *json.RawMessage `json:"auto_start_agent"`
		AutoStartDelayMinutes *json.RawMessage `json:"auto_start_delay_minutes"`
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
	if in.Enabled == nil && in.AutoStartAgent == nil && in.AutoStartDelayMinutes == nil {
		return inboxTwinPatch{}, errInboxTwinValue
	}
	var patch inboxTwinPatch
	if in.Enabled != nil {
		var v *bool
		if err := json.Unmarshal(*in.Enabled, &v); err != nil || v == nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.Enabled = v
	}
	if in.AutoStartAgent != nil {
		var v *bool
		if err := json.Unmarshal(*in.AutoStartAgent, &v); err != nil || v == nil {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartAgent = v
	}
	if in.AutoStartDelayMinutes != nil {
		var v *int
		if err := json.Unmarshal(*in.AutoStartDelayMinutes, &v); err != nil || v == nil || !validInboxAutoStartDelay(*v) {
			return inboxTwinPatch{}, errInboxTwinValue
		}
		patch.AutoStartDelayMinutes = v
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
	if current.AutoStartDelayMinutes == *minutes {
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
