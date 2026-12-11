package extmgr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingscatalog"
)

// The manager's part of persona_settings (docs/assistant/assistant.md "Current structure", Control Persona itself): the settings of what moved here
// from the hub — the inbox's rules, the mail accounts, a source's own triage rules (self_settings_sources.go). The hub lists them with
// its own (extwire.HubSettingsList) and hands an action on one of them here (extwire.HubSettingsTool); the card on
// the phone is the hub's (waitInteraction). The registry is the hub's, moved as it was.

// selfSettings are the manager's settings (mail only with mail set up).
func (h *Manager) selfSettings(ctx context.Context) []selfSetting {
	l := h.userLang()
	rulesTitle, agentRulesTitle := ss(l, "title_inbox_rules"), ss(l, "title_agent_rules")
	out := append(h.sourceRulesSettings(),
		selfSetting{key: "inbox.rules", title: rulesTitle,
			about: "the user's own rules for sorting the inbox (needs you / for your information / noise), in their words; they win over the defaults " +
				"(a source with rules of its own, inbox.rules.<plugin>, uses those instead)",
			value: `a string (the whole rules text; "" clears it and falls back to hub.json)`,
			get:   func(ctx context.Context) (string, error) { return orNone(h.inboxRules(ctx)), nil },
			set: func(ctx context.Context, v json.RawMessage) (*selfChange, error) {
				return h.textSetting(ctx, v, rulesTitle, h.inboxRules, "inbox.rules")
			}},
		selfSetting{key: "inbox.agent_rules", title: agentRulesTitle,
			about: "the user's guidance for linking a needs-you inbox item to one of their running tasks; which items the AI twin takes on " +
				"is set by inbox policies (POST /api/v1/inbox/policies), not here; " + h.twinState(ctx),
			value: `a string ("" clears it)`,
			get: func(ctx context.Context) (string, error) {
				return h.withTwinOff(ctx, orNone(h.inboxAgentRules(ctx))), nil
			},
			set: func(ctx context.Context, v json.RawMessage) (*selfChange, error) {
				c, err := h.textSetting(ctx, v, agentRulesTitle, h.inboxAgentRules, "inbox.agent_rules")
				if err != nil || c.apply == nil {
					return c, err
				}
				apply := c.apply
				c.apply = func(ctx context.Context, values map[string]string) (string, error) {
					out, err := apply(ctx, values)
					if err != nil {
						return out, err
					}
					return h.withTwinOff(ctx, out), nil
				}
				return c, nil
			}},
		selfSetting{key: inboxTwinKey, title: ss(l, "title_inbox_twin"),
			about: "whether the AI twin works on inbox items on this assistant; changes take effect immediately and turning it off returns unfinished work to the user",
			value: "a boolean (true turns it on, false turns it off)",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.FormatBool(state.Enabled), err
			},
			set: h.setInboxTwinSetting},
		selfSetting{key: inboxTwinAutoStartAgentKey, title: ss(l, "title_inbox_twin_auto_start_agent"),
			about: "whether the AI twin automatically starts suggested Agents after the configured wait window (default off); requires the AI twin to be enabled",
			value: "a boolean (true turns it on, false turns it off)",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.FormatBool(state.AutoStartAgent), err
			},
			set: h.setInboxTwinAutoStartAgentSetting},
		selfSetting{key: inboxTwinAutoStartDelayKey, title: ss(l, "title_inbox_twin_auto_start_delay"),
			about: "minutes to wait before automatically starting an AI twin Agent suggestion (0 starts immediately; default 5; range 0–60)",
			value: "an integer from 0 to 60",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.AutoStartDelayMinutes), err
			},
			set: h.setInboxTwinAutoStartDelaySetting},
		selfSetting{key: inboxTwinAutoStartDelaySecondsKey, title: ss(l, "title_inbox_twin_auto_start_delay_seconds"),
			about: "wait time in seconds before auto-starting a kind=agent suggestion (0 starts immediately; default 300; range 0–3600; syncs with auto_start_delay_minutes)",
			value: "an integer from 0 to 3600",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.AutoStartDelaySeconds), err
			},
			set: h.setInboxTwinAutoStartDelaySecondsSetting},
		selfSetting{key: inboxTwinAutoStartOffHoursOnlyKey, title: ss(l, "title_inbox_twin_off_hours_only"),
			about: "whether global AI twin auto-start runs only during off-hours (outside Mon–Fri 09:00–19:00 in the user's timezone; default false)",
			value: "a boolean (true restricts global auto-start to off-hours, false allows any time)",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.FormatBool(state.AutoStartOffHoursOnly), err
			},
			set: h.setInboxTwinOffHoursOnlySetting},
		selfSetting{key: inboxTwinAutoStartOffHoursDelayKey, title: ss(l, "title_inbox_twin_off_hours_delay"),
			about: "optional wait time in minutes during off-hours before auto-starting an Agent (null uses the normal delay; range 0–60)",
			value: "an integer from 0 to 60, or null to use the normal delay",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				if state.AutoStartOffHoursDelayMinutes == nil {
					return ss(l, "none"), err
				}
				return strconv.Itoa(*state.AutoStartOffHoursDelayMinutes), err
			},
			set: h.setInboxTwinOffHoursDelaySetting},
		selfSetting{key: inboxTwinConcurrencyKey, title: ss(l, "title_inbox_twin_concurrency"),
			about: "how many Inbox AI twin conversations or auto-started Agents may run at the same time (default 1; range 1–5)",
			value: "an integer from 1 to 5",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.Concurrency), err
			},
			set: h.setInboxTwinConcurrencySetting},
		selfSetting{key: inboxTwinGroupDebounceKey, title: ss(l, "title_inbox_twin_group_debounce"),
			about: "seconds to wait for rapid consecutive group chat messages to settle before starting or waking an AI twin turn (0 disables debounce; range 0–120)",
			value: "an integer from 0 to 120",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.GroupDebounceSeconds), err
			},
			set: h.setInboxTwinGroupDebounceSetting},
		selfSetting{key: inboxTwinDMDebounceKey, title: ss(l, "title_inbox_twin_dm_debounce"),
			about: "seconds to wait for rapid consecutive direct chat messages to settle before starting or waking an AI twin turn (0 disables DM debounce; range 0–120)",
			value: "an integer from 0 to 120",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.DMDebounceSeconds), err
			},
			set: h.setInboxTwinDMDebounceSetting},
		selfSetting{key: inboxTwinActiveChatCooldownKey, title: ss(l, "title_inbox_twin_active_chat_cooldown"),
			about: "cooldown window in seconds after the owner replies directly in a chat during which new messages wait longer before waking the AI twin (default 180; 0 disables; range 0–1800)",
			value: "an integer from 0 to 1800",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.ActiveChatCooldownSeconds), err
			},
			set: h.setInboxTwinActiveChatCooldownSetting},
		selfSetting{key: inboxTwinSessionReuseKey, title: ss(l, "title_inbox_twin_session_reuse"),
			about: "minutes within which consecutive matters in the same chat reuse the healthy AI twin context/session instead of starting from scratch (default 20; 0 disables; range 0–60)",
			value: "an integer from 0 to 60",
			get: func(ctx context.Context) (string, error) {
				state, err := h.inboxTwin(ctx)
				return strconv.Itoa(state.SessionReuseWindowMinutes), err
			},
			set: h.setInboxTwinSessionReuseSetting})
	if h.mail != nil {
		out = append(out, selfSetting{key: "mail.accounts", title: ss(l, "title_mail"),
			about: "the user's mail accounts: Persona reads them in the inbox and mail_* use them. add connects (IMAP and SMTP) before saving; " +
				"the password is typed on the phone, never pass one. Gmail: with Google sign-in set up it is added in the app (Sign In with Google); otherwise a Gmail address with an app password (not the Google password; needs 2-Step Verification, made at myaccount.google.com/apppasswords) is typed in the app's Add Mail Account page. If the hub machine cannot reach Gmail, an admin sets google.proxy (http://[user:pass@]host:port or socks5://[user:pass@]host:port) in manager.json and restarts the hub",
			value: `add: {"email", "provider": "imap|feishu" (default imap; feishu = Feishu / Lark mail), "name"?, "username"?, "imap_host"?, ` +
				`"imap_port"?, "smtp_host"?, "smtp_port"?, "smtp_security"?: "tls|starttls"}; most providers need only the email. remove: the account id`,
			get: h.getMailAccounts, add: h.addMailAccount, remove: h.removeMailAccount})
	}
	out = append(out, h.extensionSettings()...) // extension.<id> (self_settings_extensions.go)
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// settingsList is extwire.HubSettingsList's answer.
func (h *Manager) settingsList(ctx context.Context) []extwire.Setting {
	out := []extwire.Setting{}
	for _, s := range h.selfSettings(ctx) {
		out = append(out, extwire.Setting{Key: s.key, Title: s.title, About: s.about, Value: s.value, Actions: s.actions()})
	}
	return out
}

// ListExtensionSettings serves the assistant directly, including when its link to the hub is down.
func (h *Manager) ListExtensionSettings(ctx context.Context, filter assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error) {
	if !h.ready(ctx) {
		return assistantwire.SettingsCatalog{}, errAssistantOffline
	}
	return settingscatalog.Filter(filter, func(yield func(assistantwire.Setting) bool) {
		for _, s := range h.selfSettings(ctx) {
			if !yield(assistantwire.Setting{Key: s.key, Title: s.title, About: s.about, Value: s.value, Actions: s.actions()}) {
				return
			}
		}
	}), nil
}

// selfSetting is one thing Persona may change. A value setting has set; a list has add / remove.
type selfSetting struct {
	key, title, about string
	value             string // what set / add take as value, for the model
	get               func(ctx context.Context) (string, error)
	set               func(ctx context.Context, v json.RawMessage) (*selfChange, error)
	add               func(ctx context.Context, v json.RawMessage) (*selfChange, error)
	remove            func(ctx context.Context, id string) (*selfChange, error)
}

// selfChange is a change waiting for the phone: what the card says, what it asks for, and how it is made.
type selfChange struct {
	summary        string
	fields         []proto.Field
	preview        *settingPreview
	proposalDigest string
	apply          func(ctx context.Context, values map[string]string) (string, error)
}

type settingPreview struct {
	before   string
	after    string
	note     string
	redacted bool
}

const maxSettingPreviewBytes = 64 * 1024

func settingProposalDigest(key, action, before, after string) string {
	h := sha256.New()
	write := func(s string) {
		fmt.Fprintf(h, "%d:%s\n", len(s), s)
	}
	write(key)
	write(action)
	write(before)
	write(after)
	return hex.EncodeToString(h.Sum(nil))
}

func (c *selfChange) effectiveDigest(key, action, summary string) string {
	if c == nil {
		return ""
	}
	if c.proposalDigest != "" {
		return c.proposalDigest
	}
	if c.preview != nil {
		return settingProposalDigest(key, action, c.preview.before, c.preview.after)
	}
	return settingProposalDigest(key, action, summary, "")
}

func hasSecretField(fields []proto.Field) bool {
	for _, f := range fields {
		if f.Secret {
			return true
		}
	}
	return false
}

func isSensitiveSettingKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	if key == "mail.accounts" {
		return true
	}
	if proto.SecretKey(key) {
		return true
	}
	for _, seg := range strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '/' || r == ':' }) {
		if proto.SecretKey(seg) {
			return true
		}
	}
	return false
}

func changedExcerpt(before, after string) (string, string) {
	if before == "" || after == "" {
		return before, after
	}
	b, a := []rune(before), []rune(after)
	if len(b) <= 120 && len(a) <= 120 {
		return before, after
	}
	prefix := 0
	for prefix < len(b) && prefix < len(a) && b[prefix] == a[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(b)-prefix && suffix < len(a)-prefix && b[len(b)-1-suffix] == a[len(a)-1-suffix] {
		suffix++
	}
	const contextRunes = 40
	start := max(0, prefix-contextRunes)
	beforeEnd, afterEnd := min(len(b), len(b)-suffix+contextRunes), min(len(a), len(a)-suffix+contextRunes)
	beforeText, afterText := string(b[start:beforeEnd]), string(a[start:afterEnd])
	if start > 0 {
		beforeText, afterText = "…"+beforeText, "…"+afterText
	}
	if beforeEnd < len(b) {
		beforeText += "…"
	}
	if afterEnd < len(a) {
		afterText += "…"
	}
	return beforeText, afterText
}

func clipPreviewBytes(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}

func settingCardToolInput(key, title, action string, value json.RawMessage, preview *settingPreview, sensitive bool) json.RawMessage {
	if sensitive {
		shown, _ := json.Marshal(map[string]any{"setting": title, "key": key, "action": action, "redacted": true})
		return shown
	}
	payload := map[string]any{"setting": title, "key": key, "action": action}
	if preview != nil {
		before, cutBefore := clipPreviewBytes(preview.before, maxSettingPreviewBytes)
		after, cutAfter := clipPreviewBytes(preview.after, maxSettingPreviewBytes)
		payload["before"] = before
		payload["after"] = after
		if note := strings.TrimSpace(preview.note); note != "" {
			payload["note"] = note
		}
		if cutBefore || cutAfter {
			payload["truncated"] = true
		}
	} else if len(bytes.TrimSpace(value)) > 0 {
		if redacted := proto.RedactArgs(value); redacted != "" {
			payload["value"] = json.RawMessage(redacted)
		}
	}
	shown, _ := json.Marshal(payload)
	return shown
}

func (s selfSetting) actions() []string {
	a := []string{"get"}
	if s.set != nil {
		a = append(a, "set")
	}
	if s.add != nil {
		a = append(a, "add")
	}
	if s.remove != nil {
		a = append(a, "remove")
	}
	return a
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）"
	}
	return s
}

// ss is a hub-self_settings text in l.
func ss(l i18n.Lang, name string, args ...i18n.Args) string {
	return i18n.T(l, "hub-self_settings."+name, args...)
}

// clipped is a value as the card shows it, in l.
func clipped(l i18n.Lang, s string) string {
	if strings.TrimSpace(s) == "" {
		return ss(l, "none")
	}
	return clip(oneLine(s), 120)
}

// changeSummary is the card's "change title: before → after" (in Chinese).
func changeSummary(l i18n.Lang, title, before, after string) string {
	shownBefore, shownAfter := changedExcerpt(before, after)
	return ss(l, "change", i18n.Args{"title": title, "before": clipped(l, shownBefore), "after": clipped(l, shownAfter)})
}

func (h *Manager) settingText(ctx context.Context, key, fallback string) string {
	if h.store != nil {
		var v string
		if ok, err := h.store.Setting(ctx, key, &v); err == nil && ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(fallback)
}

func (h *Manager) inboxRules(ctx context.Context) string {
	var fallback string
	if h.cfg != nil {
		fallback = h.cfg.Inbox.Rules
	}
	return h.settingText(ctx, "inbox.rules", fallback)
}
func (h *Manager) inboxAgentRules(ctx context.Context) string {
	var fallback string
	if h.cfg != nil {
		fallback = h.cfg.Inbox.Agent.Rules
	}
	return h.settingText(ctx, "inbox.agent_rules", fallback)
}

const twinOnState = "the AI twin is on"

// twinState tells the assistant, next to inbox.agent_rules, whether the AI twin runs at all: with it off, a rule
// written there drafts nothing, yet the assistant told the user drafts would come (#5865).
func (h *Manager) twinState(ctx context.Context) string {
	state, err := h.inboxTwin(ctx)
	if err != nil {
		return "the AI twin's setting is temporarily unavailable"
	}
	if state.Enabled {
		return twinOnState
	}
	return "the AI twin is off on this hub (inbox.agent.enabled is false): it drafts nothing for any item, whatever this setting " +
		"or the inbox policies say, until the user turns it on"
}

// withTwinOff adds to what reading or changing inbox.agent_rules returns that the AI twin is off, when it is.
func (h *Manager) withTwinOff(ctx context.Context, s string) string {
	state := h.twinState(ctx)
	if state == twinOnState {
		return s
	}
	return s + "\nNote: " + state + "."
}

// textSetting changes a text setting kept in the manager's settings under key ("" deletes the override).
func (h *Manager) textSetting(ctx context.Context, v json.RawMessage, title string, now func(context.Context) string, key string) (*selfChange, error) {
	var text string
	if err := json.Unmarshal(v, &text); err != nil {
		return nil, errors.New("value must be a string")
	}
	text = strings.TrimSpace(text)
	before := now(ctx)
	l := h.userLang()
	if text == before {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if h.store == nil {
		return nil, errors.New("no database on this manager")
	}
	return &selfChange{
		summary:        changeSummary(l, title, before, text),
		preview:        &settingPreview{before: before, after: text},
		proposalDigest: settingProposalDigest(key, "set", before, text),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if err := h.store.PutSetting(ctx, key, text); err != nil {
				return "", err
			}
			return title + " updated; it applies from the next items sorted.", nil
		}}, nil
}

func (h *Manager) getMailAccounts(context.Context) (string, error) {
	as, err := h.mail.ListAccounts()
	if err != nil {
		return "", err
	}
	if len(as) == 0 {
		return "（无）", nil
	}
	var b strings.Builder
	for _, a := range as {
		fmt.Fprintf(&b, "- %s (id %s): %s, provider %s\n", a.Name, a.ID, a.Email, a.Provider)
	}
	return b.String(), nil
}

func (h *Manager) addMailAccount(_ context.Context, v json.RawMessage) (*selfChange, error) {
	l := h.userLang()
	var guide func(lang, email string) string
	if h.mail != nil {
		guide = h.mail.PasswordGuide
	}
	req, summary, err := mailAccountRequest(l, v, guide)
	if err != nil {
		return nil, err
	}
	return &selfChange{summary: summary,
		fields: []proto.Field{{Key: "password", Label: ss(l, "field_password"), Placeholder: ss(l, "field_password_hint"), Secret: true}},
		apply: func(_ context.Context, values map[string]string) (string, error) {
			req.Password = values["password"]
			a, err := h.mail.AddAccount(req)
			if err != nil {
				return "", fmt.Errorf("could not add %s: %w (nothing saved; a login error usually means the provider wants an app password / 授权码)", req.Email, err)
			}
			h.broadcast(map[string]any{"type": "mail_accounts"})
			return fmt.Sprintf("Added %s (account id %s, provider %s): the inbox reads it from its next collection; mail_* can use it now.",
				a.Email, a.ID, a.Provider), nil
		}}, nil
}

// mailAccountRequest reads add's value into the request and what the card says. Gmail is an error: Google sign-in
// only happens in the app. guide (the mail module's PasswordGuide, nil without mail) says where a provider makes the
// authorization code its mail clients sign in with.
func mailAccountRequest(l i18n.Lang, v json.RawMessage, guide func(lang, email string) string) (mailwire.AddAccountRequest, string, error) {
	var a struct {
		Email        string `json:"email"`
		Provider     string `json:"provider"`
		Name         string `json:"name"`
		Username     string `json:"username"`
		IMAPHost     string `json:"imap_host"`
		IMAPPort     int    `json:"imap_port"`
		SMTPHost     string `json:"smtp_host"`
		SMTPPort     int    `json:"smtp_port"`
		SMTPSecurity string `json:"smtp_security"`
	}
	if err := json.Unmarshal(v, &a); err != nil {
		return mailwire.AddAccountRequest{}, "", fmt.Errorf("value: %w", err)
	}
	email := strings.ToLower(strings.TrimSpace(a.Email))
	if !strings.Contains(email, "@") {
		return mailwire.AddAccountRequest{}, "", errors.New("email is required")
	}
	if a.Provider == "gmail" || strings.HasSuffix(email, "@gmail.com") || strings.HasSuffix(email, "@googlemail.com") {
		return mailwire.AddAccountRequest{}, "", errors.New("Gmail is added with Google sign-in, which only works in the app: " +
			"ask the user to open 设置 › 邮箱 › 添加邮箱, pick Gmail and tap 使用 Google 账号登录")
	}
	provider := a.Provider
	if provider == "" {
		provider = mailwire.ProviderIMAP
	}
	req := mailwire.AddAccountRequest{Name: strings.TrimSpace(a.Name), Email: email, Provider: provider, Auth: mailwire.AuthPassword,
		Username: a.Username, IMAPHost: a.IMAPHost, IMAPPort: a.IMAPPort, SMTPHost: a.SMTPHost, SMTPPort: a.SMTPPort,
		SMTPSecurity: a.SMTPSecurity}
	servers := ss(l, "servers_auto")
	if provider == mailwire.ProviderFeishu {
		servers = ss(l, "servers_feishu")
	} else if a.IMAPHost != "" || a.SMTPHost != "" {
		servers = fmt.Sprintf("IMAP %s · SMTP %s", hostPort(l, a.IMAPHost, a.IMAPPort), hostPort(l, a.SMTPHost, a.SMTPPort))
	}
	summary := ss(l, "add_mail", i18n.Args{"email": email, "servers": servers})
	// QQ / NetEase sign in with an authorization code, not the account's password: the card says where to make one
	// (#5123), unless the servers were given (then they may not be the provider's).
	if g := passwordGuide(guide, l, email); g != "" && provider == mailwire.ProviderIMAP && a.IMAPHost == "" && a.SMTPHost == "" {
		summary += "\n" + g
	}
	return req, summary, nil
}

func hostPort(l i18n.Lang, host string, port int) string {
	switch {
	case host == "":
		return ss(l, "auto")
	case port == 0:
		return host
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func (h *Manager) removeMailAccount(_ context.Context, id string) (*selfChange, error) {
	as, err := h.mail.ListAccounts()
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		if a.ID.String() == id || strings.EqualFold(a.Email, id) {
			acct := a
			return &selfChange{summary: ss(h.userLang(), "remove_mail", i18n.Args{"email": acct.Email}),
				apply: func(context.Context, map[string]string) (string, error) {
					if err := h.mail.DeleteAccount(acct.ID.String()); err != nil {
						return "", err
					}
					h.broadcast(map[string]any{"type": "mail_accounts"})
					return "Removed " + acct.Email + ".", nil
				}}, nil
		}
	}
	return nil, fmt.Errorf("no mail account %q (get lists them)", id)
}

func (h *Manager) toolPersonaSettings(ctx context.Context, machineID, sessionID string, args json.RawMessage) (string, error) {
	out, err := h.personaSettings(ctx, machineID, sessionID, args)
	// iPhone control's own setting read or changed while no iPhone is allowed: the rest of its setup (this iPhone's
	// consent, pairing, Developer Mode) happens on the iPhone, in the guided setup (#8199).
	var a struct {
		Key string `json:"key"`
	}
	if err == nil && json.Unmarshal(args, &a) == nil && a.Key == "extension."+iphoneExtensionID && !h.iphoneSomeAllowed() {
		out += "\n" + iphoneSetupHint
	}
	return out, err
}

func (h *Manager) personaSettings(ctx context.Context, machineID, sessionID string, args json.RawMessage) (string, error) {
	var a struct {
		Action string          `json:"action"`
		Key    string          `json:"key"`
		Value  json.RawMessage `json:"value"`
		ID     string          `json:"id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	all := h.selfSettings(ctx)
	var s *selfSetting
	for i := range all {
		if all[i].key == a.Key {
			s = &all[i]
		}
	}
	if s == nil {
		return "", fmt.Errorf("no setting %q (action list shows them)", a.Key)
	}
	var change *selfChange
	var err error
	switch {
	case a.Action == "get":
		return s.get(ctx)
	case a.Action == "set" && s.set != nil:
		change, err = s.set(ctx, a.Value)
	case a.Action == "add" && s.add != nil:
		change, err = s.add(ctx, a.Value)
	case a.Action == "remove" && s.remove != nil:
		change, err = s.remove(ctx, a.ID)
	default:
		return "", fmt.Errorf("%s does not take %q (it takes %s)", s.key, a.Action, strings.Join(s.actions(), ", "))
	}
	if err != nil {
		return "", err
	}
	if change.apply == nil {
		return change.summary, nil // nothing to change
	}
	sensitive := isSensitiveSettingKey(s.key) || hasSecretField(change.fields) || (change.preview != nil && change.preview.redacted)
	shown := settingCardToolInput(s.key, s.title, a.Action, a.Value, change.preview, sensitive)
	ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: machineID, SessionID: sessionID, Kind: proto.IxPermission,
		ToolName: "persona_settings", Summary: change.summary, ToolInput: shown, Fields: change.fields, SessionTitle: "Persona",
		DecisionClass: proto.SettingDecisionClass(s.key, a.Action, len(change.fields) > 0),
		CreatedAt:     time.Now().UTC(), ExpiresAt: time.Now().Add(15 * time.Minute).UTC()}
	proposal := change.summary
	expectedDigest := change.effectiveDigest(s.key, a.Action, proposal)
	replacement := machineID + "\x00" + sessionID + "\x00setting\x00" + s.key
	deniedText := "The user declined the change: nothing changed."
	unansweredText := prompts.RenderSettingUnanswered()
	durable := buildSettingDurable(machineID, sessionID, a.Action, s.key, a.ID, a.Value, proposal, expectedDigest, sensitive, ix, replacement, deniedText, unansweredText)
	outcome, err := h.waitPrepared(ctx, ix, approval.Operation{
		Replacement: replacement,
		Denied:      deniedText,
		Unanswered:  unansweredText,
		Durable:     durable,
		Apply: func(ctx context.Context, r proto.Resolution) (string, error) {
			// Before clarification the original caller still owns this apply. If it
			// stopped waiting while the answer arrived, preserve the old no-caller/
			// no-change behavior. A clarified apply receives the final owner action's
			// live context from the coordinator instead.
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("the change was approved after its caller stopped waiting: nothing changed (%w)", err)
			}
			// Rebuild the operation from the registry and current state. Only the
			// exact visible proposal on the card may execute.
			var current *selfSetting
			for _, candidate := range h.selfSettings(ctx) {
				if candidate.key == a.Key {
					candidate := candidate
					current = &candidate
					break
				}
			}
			if current == nil {
				return "", approval.ErrStale
			}
			var fresh *selfChange
			var err error
			switch {
			case a.Action == "set" && current.set != nil:
				fresh, err = current.set(ctx, a.Value)
			case a.Action == "add" && current.add != nil:
				fresh, err = current.add(ctx, a.Value)
			case a.Action == "remove" && current.remove != nil:
				fresh, err = current.remove(ctx, a.ID)
			default:
				return "", approval.ErrStale
			}
			if err != nil {
				return "", err
			}
			if fresh == nil || fresh.apply == nil || fresh.summary != proposal ||
				fresh.effectiveDigest(s.key, a.Action, fresh.summary) != expectedDigest {
				return "", fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", s.key, approval.ErrStale)
			}
			for _, f := range fresh.fields {
				if !f.Optional && strings.TrimSpace(r.Values[f.Key]) == "" {
					return "", fmt.Errorf("%s was left empty on the phone: nothing changed", f.Label)
				}
			}
			return fresh.apply(ctx, r.Values)
		},
	})
	return outcome.Text, err
}

// passwordGuide is guide's text for email (mailwire.Service.PasswordGuide), "" without one.
func passwordGuide(guide func(lang, email string) string, l i18n.Lang, email string) string {
	if guide == nil {
		return ""
	}
	return guide(string(l), email)
}
