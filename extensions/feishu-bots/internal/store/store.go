// Package store persists multi-bot configurations, proactive trigger rules,
// shadow briefs, pending L2 confirmation drafts, non-owner permits, thread-to-session
// routes, and meeting records inside the extension's private data directory.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	RoutePerThread = "per_thread"
	RoutePerChat   = "per_chat"
	RouteNewEach   = "new_each"

	PermitOwnerOnly = "owner_only"
	PermitAskOwner  = "ask_owner"
	PermitAllowAll  = "allow_all"

	ModeShadow  = "shadow"  // L1 silent research & cache
	ModeConfirm = "confirm" // L2 silent research + owner DM confirm card
	ModeTriage  = "triage"  // L2.5 silent triage + direct reply or NO_REPLY
	ModeReply   = "reply"   // L3 direct reply

	WildcardChatID        = "*"
	DefaultTriageCooldown = 180

	DefaultMeetingQACooldownSec = 10
	MaxMeetingQACooldownSec     = 3600
)

// BotConfig defines one independent Feishu bot instance.
type BotConfig struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	AppID        string `json:"app_id"`
	AppSecret    string `json:"app_secret,omitempty"`
	Domain       string `json:"domain"` // "feishu" or "lark"
	OwnerOpenID  string `json:"owner_open_id,omitempty"`
	SystemPrompt string `json:"system_prompt,omitempty"`
	Space        string `json:"space,omitempty"`
	Launcher     string `json:"launcher,omitempty"`
	MachineID    string `json:"machine_id,omitempty"`
	RouteMode    string `json:"route_mode"`  // per_thread | per_chat | new_each (never enters main chat)
	PermitMode   string `json:"permit_mode"` // owner_only | ask_owner | allow_all

	DefaultShadow bool          `json:"default_shadow,omitempty"`
	Rules         []TriggerRule `json:"rules,omitempty"`

	// Meeting auto-join configuration per bot.
	Meeting MeetingConfig `json:"meeting,omitempty"`

	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// MeetingConfig controls how a bot joins Feishu VC meetings automatically or on invite,
// and optionally answers explicit wake-triggered in-meeting questions in read-only mode.
type MeetingConfig struct {
	AutoJoin          bool     `json:"auto_join,omitempty"`
	AcceptInvites     bool     `json:"accept_invites,omitempty"`
	TitleKeywords     []string `json:"title_keywords,omitempty"`
	ExcludeKeywords   []string `json:"exclude_keywords,omitempty"`
	CalendarUserToken string   `json:"calendar_user_token,omitempty"`
	Greeting          string   `json:"greeting,omitempty"`
	SummaryPrompt     string   `json:"summary_prompt,omitempty"`

	// Live wake-triggered in-meeting Q&A settings (opt-in, default disabled).
	QAEnabled     bool     `json:"qa_enabled,omitempty"`
	WakeKeywords  []string `json:"wake_keywords,omitempty"`
	QACooldownSec int      `json:"qa_cooldown_sec,omitempty"`
	Space         string   `json:"space,omitempty"`
	Launcher      string   `json:"launcher,omitempty"`
	Model         string   `json:"model,omitempty"`
	Effort        string   `json:"effort,omitempty"`
}

// EffectiveQACooldown returns the per-meeting Q&A cooldown in seconds (default 10s).
func (m MeetingConfig) EffectiveQACooldown() int {
	if m.QACooldownSec > 0 {
		return m.QACooldownSec
	}
	return DefaultMeetingQACooldownSec
}

// Validate normalizes and validates meeting settings.
func (m *MeetingConfig) Validate() error {
	m.TitleKeywords = cleanStringList(m.TitleKeywords)
	m.ExcludeKeywords = cleanStringList(m.ExcludeKeywords)
	m.WakeKeywords = cleanStringList(m.WakeKeywords)
	m.Greeting = strings.TrimSpace(m.Greeting)
	m.SummaryPrompt = strings.TrimSpace(m.SummaryPrompt)
	m.Space = strings.TrimSpace(m.Space)
	m.Launcher = strings.TrimSpace(m.Launcher)
	m.Model = strings.TrimSpace(m.Model)
	m.Effort = strings.ToLower(strings.TrimSpace(m.Effort))

	if m.QACooldownSec < 0 || m.QACooldownSec > MaxMeetingQACooldownSec {
		return fmt.Errorf("invalid meeting_qa_cooldown_sec %d: want 0..%d", m.QACooldownSec, MaxMeetingQACooldownSec)
	}
	if len(m.Space) > 64 || hasControlChar(m.Space) {
		return fmt.Errorf("invalid meeting_space %q", m.Space)
	}
	if len(m.Launcher) > 64 || hasControlChar(m.Launcher) {
		return fmt.Errorf("invalid meeting_launcher %q", m.Launcher)
	}
	if len(m.Model) > 128 || hasControlOrSpace(m.Model) {
		return fmt.Errorf("invalid meeting_model %q", m.Model)
	}
	if m.Effort == "default" {
		m.Effort = ""
	}
	if m.Effort != "" {
		if m.Effort == "off" {
			m.Effort = "none"
		}
		switch m.Effort {
		case "auto", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		default:
			return fmt.Errorf("invalid meeting_effort %q: want default|auto|none|minimal|low|medium|high|xhigh|max|ultra", m.Effort)
		}
	}
	return nil
}

func cleanStringList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// TriggerRule mirrors self-agent's proactive group rule model (L1/L2/L2.5/L3 + wildcard "*").
type TriggerRule struct {
	ID                 string `json:"id"`
	Name               string `json:"name,omitempty"`
	ChatID             string `json:"chat_id"` // exact oc_... or "*"
	ChatNamePattern    string `json:"chat_name_pattern,omitempty"`
	ChatDescPattern    string `json:"chat_desc_pattern,omitempty"`
	ChatExcludePattern string `json:"chat_exclude_pattern,omitempty"`
	Pattern            string `json:"pattern,omitempty"`
	Prompt             string `json:"prompt,omitempty"`
	Mode               string `json:"mode"` // shadow | confirm | triage | reply
	Enabled            bool   `json:"enabled"`
	TriggerOnJoin      bool   `json:"trigger_on_join,omitempty"`
	IncludeBots        bool   `json:"include_bots,omitempty"`
	CooldownSec        int    `json:"cooldown_sec,omitempty"`
}

// EffectiveCooldown returns the rule cooldown in seconds (default 180s for triage).
func (r TriggerRule) EffectiveCooldown() int {
	if r.CooldownSec > 0 {
		return r.CooldownSec
	}
	if r.Mode == ModeTriage {
		return DefaultTriageCooldown
	}
	return 0
}

// NormalizeMode validates and normalizes proactive trigger mode aliases.
func NormalizeMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ModeReply, "l3", "auto":
		return ModeReply, true
	case ModeShadow, "l1":
		return ModeShadow, true
	case ModeConfirm, "l2":
		return ModeConfirm, true
	case ModeTriage, "l2.5", "smart", "oncall":
		return ModeTriage, true
	default:
		return "", false
	}
}

// Validate validates and normalizes a BotConfig before saving.
func (b *BotConfig) Validate() error {
	b.ID = strings.TrimSpace(b.ID)
	if !validID.MatchString(b.ID) {
		return fmt.Errorf("invalid bot_id %q: use 1-48 lowercase letters, digits, '-' or '_'", b.ID)
	}
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" {
		b.Name = b.ID
	}
	b.AppID = strings.TrimSpace(b.AppID)
	b.AppSecret = strings.TrimSpace(b.AppSecret)
	if b.Domain == "" {
		b.Domain = "feishu"
	}
	if b.Domain != "feishu" && b.Domain != "lark" {
		return fmt.Errorf("invalid domain %q: want feishu or lark", b.Domain)
	}
	if b.RouteMode == "" {
		b.RouteMode = RoutePerThread
	}
	switch b.RouteMode {
	case RoutePerThread, RoutePerChat, RouteNewEach:
	default:
		return fmt.Errorf("invalid route_mode %q", b.RouteMode)
	}
	if b.PermitMode == "" {
		b.PermitMode = PermitAskOwner
	}
	switch b.PermitMode {
	case PermitOwnerOnly, PermitAskOwner, PermitAllowAll:
	default:
		return fmt.Errorf("invalid permit_mode %q", b.PermitMode)
	}
	for i := range b.Rules {
		if err := b.Rules[i].Validate(); err != nil {
			return err
		}
	}
	if err := b.Meeting.Validate(); err != nil {
		return err
	}
	return nil
}

// Validate checks a trigger rule and compiles all regex fields.
func (r *TriggerRule) Validate() error {
	r.ID = strings.TrimSpace(r.ID)
	if !validID.MatchString(r.ID) {
		return fmt.Errorf("invalid rule_id %q", r.ID)
	}
	r.ChatID = strings.TrimSpace(r.ChatID)
	if r.ChatID == "" {
		return errors.New("rule chat_id is required (use '*' for wildcard dynamic groups)")
	}
	mode, ok := NormalizeMode(r.Mode)
	if !ok {
		return fmt.Errorf("invalid mode %q: want shadow|confirm|triage|reply", r.Mode)
	}
	r.Mode = mode
	for name, pat := range map[string]string{
		"pattern":              r.Pattern,
		"chat_name_pattern":    r.ChatNamePattern,
		"chat_desc_pattern":    r.ChatDescPattern,
		"chat_exclude_pattern": r.ChatExcludePattern,
	} {
		if strings.TrimSpace(pat) != "" {
			if _, err := regexp.Compile(pat); err != nil {
				return fmt.Errorf("invalid regex in %s: %w", name, err)
			}
		}
	}
	return nil
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)

// Redacted returns a copy of BotConfig with secrets stripped for display / tool output.
func (b BotConfig) Redacted() BotConfig {
	cp := b
	if cp.AppSecret != "" {
		cp.AppSecret = ""
	}
	if cp.Meeting.CalendarUserToken != "" {
		cp.Meeting.CalendarUserToken = ""
	}
	return cp
}

// SessionBinding maps one (botID, routeKey) to an isolated Persona conversation (never main).
type SessionBinding struct {
	BotID       string    `json:"bot_id"`
	RouteKey    string    `json:"route_key"`
	MachineID   string    `json:"machine_id"`
	SessionID   string    `json:"session_id"`
	LastMessage time.Time `json:"last_message"`
}

// ShadowBrief stores an L1 silent background research conclusion for later 3-layer recall.
type ShadowBrief struct {
	ID              string    `json:"id"`
	BotID           string    `json:"bot_id"`
	ChatID          string    `json:"chat_id"`
	ThreadID        string    `json:"thread_id,omitempty"`
	SourceMessageID string    `json:"source_message_id"`
	RootMessageID   string    `json:"root_message_id,omitempty"`
	RuleID          string    `json:"rule_id"`
	SourceSnippet   string    `json:"source_snippet"`
	Analysis        string    `json:"analysis"`
	CreatedAt       time.Time `json:"created_at"`
}

// PendingConfirm stores an L2 draft waiting for owner DM card approval before posting to the group.
type PendingConfirm struct {
	ID              string    `json:"id"`
	BotID           string    `json:"bot_id"`
	ChatID          string    `json:"chat_id"`
	ThreadID        string    `json:"thread_id,omitempty"`
	SourceMessageID string    `json:"source_message_id"`
	ReplyInThread   bool      `json:"reply_in_thread,omitempty"`
	Title           string    `json:"title"`
	Draft           string    `json:"draft"`
	Status          string    `json:"status"` // pending | sent | dismissed
	CreatedAt       time.Time `json:"created_at"`
}

// PermitGrant records permanent user or chat-level non-owner approvals.
type PermitGrant struct {
	AllowedUsers map[string]bool `json:"allowed_users,omitempty"`
	AllowedChats map[string]bool `json:"allowed_chats,omitempty"`
}

// PendingPermit stores one non-owner @mention request waiting for owner DM confirmation.
type PendingPermit struct {
	ID           string    `json:"id"`
	BotID        string    `json:"bot_id"`
	ChatID       string    `json:"chat_id"`
	ThreadID     string    `json:"thread_id,omitempty"`
	RootID       string    `json:"root_id,omitempty"`
	MessageID    string    `json:"message_id"`
	SenderOpenID string    `json:"sender_open_id"`
	Text         string    `json:"text"`
	Status       string    `json:"status"` // pending | allowed | denied
	CreatedAt    time.Time `json:"created_at"`
}

// MeetingRecord tracks one bot meeting attendance attempt / session.
type MeetingRecord struct {
	ID         string    `json:"id"`
	BotID      string    `json:"bot_id"`
	MeetingID  string    `json:"meeting_id,omitempty"`
	MeetingNo  string    `json:"meeting_no,omitempty"`
	Topic      string    `json:"topic,omitempty"`
	Status     string    `json:"status"` // joining | active | ended | failed
	JoinedAt   time.Time `json:"joined_at,omitzero"`
	EndedAt    time.Time `json:"ended_at,omitzero"`
	LinesCount int       `json:"lines_count,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type stateFile struct {
	Bots            map[string]BotConfig       `json:"bots"`
	Sessions        map[string]SessionBinding  `json:"sessions"`
	ShadowBriefs    []ShadowBrief              `json:"shadow_briefs,omitempty"`
	PendingConfirms map[string]PendingConfirm  `json:"pending_confirms,omitempty"`
	Permits         map[string]PermitGrant     `json:"permits,omitempty"`
	PendingPermits  map[string]PendingPermit   `json:"pending_permits,omitempty"`
	SeenChats       map[string]map[string]bool `json:"seen_chats,omitempty"`
	Meetings        []MeetingRecord            `json:"meetings,omitempty"`
}

// Store provides thread-safe atomic persistence in the extension's private data directory (0600).
type Store struct {
	mu         sync.RWMutex
	path       string
	keyring    *KeyRing
	secretErrs map[string]string
	data       stateFile
}

// Open loads or initializes the state file under dir.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("store: data dir is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{
		path: filepath.Join(dir, "state.json"),
		data: emptyState(),
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("store: decode %s: %w", s.path, err)
		}
		ensureMaps(&s.data)
	}
	return s, nil
}

func emptyState() stateFile {
	return stateFile{
		Bots:            map[string]BotConfig{},
		Sessions:        map[string]SessionBinding{},
		PendingConfirms: map[string]PendingConfirm{},
		Permits:         map[string]PermitGrant{},
		PendingPermits:  map[string]PendingPermit{},
		SeenChats:       map[string]map[string]bool{},
	}
}

func ensureMaps(st *stateFile) {
	if st.Bots == nil {
		st.Bots = map[string]BotConfig{}
	}
	if st.Sessions == nil {
		st.Sessions = map[string]SessionBinding{}
	}
	if st.PendingConfirms == nil {
		st.PendingConfirms = map[string]PendingConfirm{}
	}
	if st.Permits == nil {
		st.Permits = map[string]PermitGrant{}
	}
	if st.PendingPermits == nil {
		st.PendingPermits = map[string]PendingPermit{}
	}
	if st.SeenChats == nil {
		st.SeenChats = map[string]map[string]bool{}
	}
}

func (s *Store) saveLocked() error {
	raw, err := s.marshalSealedStateLocked()
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// ListBots returns all bots sorted by ID.
func (s *Store) ListBots() []BotConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]BotConfig, 0, len(s.data.Bots))
	for _, b := range s.data.Bots {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// GetBot fetches one bot by ID.
func (s *Store) GetBot(id string) (BotConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.data.Bots[id]
	return b, ok
}

// UpsertBot creates or updates a bot, preserving existing secrets when omitted.
func (s *Store) UpsertBot(b BotConfig) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.data.Bots[b.ID]; ok {
		if b.AppSecret == "" {
			b.AppSecret = prev.AppSecret
		}
		if b.Meeting.CalendarUserToken == "" {
			b.Meeting.CalendarUserToken = prev.Meeting.CalendarUserToken
		}
		if b.Rules == nil {
			b.Rules = prev.Rules
		}
	}
	if err := b.Validate(); err != nil {
		return BotConfig{}, err
	}
	b.UpdatedAt = time.Now().UTC()
	s.data.Bots[b.ID] = b
	if err := s.saveLocked(); err != nil {
		return BotConfig{}, err
	}
	if s.secretErrs != nil && !IsSealed(b.AppSecret) && !IsSealed(b.Meeting.CalendarUserToken) {
		delete(s.secretErrs, b.ID)
	}
	return b, nil
}

// DeleteBot removes a bot and its associated routes/permits.
func (s *Store) DeleteBot(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data.Bots[id]; !ok {
		return false, nil
	}
	delete(s.data.Bots, id)
	delete(s.data.Permits, id)
	delete(s.data.SeenChats, id)
	if s.secretErrs != nil {
		delete(s.secretErrs, id)
	}
	for k, v := range s.data.Sessions {
		if v.BotID == id {
			delete(s.data.Sessions, k)
		}
	}
	return true, s.saveLocked()
}

// UpsertRule adds, updates, or deletes a trigger rule on botID.
func (s *Store) UpsertRule(botID string, rule TriggerRule, remove bool) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	bot, ok := s.data.Bots[botID]
	if !ok {
		return BotConfig{}, fmt.Errorf("bot %q not found", botID)
	}
	if remove {
		filtered := make([]TriggerRule, 0, len(bot.Rules))
		for _, r := range bot.Rules {
			if r.ID != rule.ID {
				filtered = append(filtered, r)
			}
		}
		bot.Rules = filtered
	} else {
		if err := rule.Validate(); err != nil {
			return BotConfig{}, err
		}
		replaced := false
		for i := range bot.Rules {
			if bot.Rules[i].ID == rule.ID {
				bot.Rules[i] = rule
				replaced = true
				break
			}
		}
		if !replaced {
			bot.Rules = append(bot.Rules, rule)
		}
	}
	bot.UpdatedAt = time.Now().UTC()
	s.data.Bots[botID] = bot
	return bot, s.saveLocked()
}

// GetSession looks up a conversation binding for (botID, routeKey).
func (s *Store) GetSession(botID, routeKey string) (SessionBinding, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.data.Sessions[botID+"::"+routeKey]
	return b, ok
}

// SaveSession persists a conversation binding.
func (s *Store) SaveSession(b SessionBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.LastMessage = time.Now().UTC()
	s.data.Sessions[b.BotID+"::"+b.RouteKey] = b
	// Bound total stored routes to 2000.
	if len(s.data.Sessions) > 2000 {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(s.data.Sessions))
		for k, v := range s.data.Sessions {
			all = append(all, kv{k, v.LastMessage})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, item := range all[:len(all)-1800] {
			delete(s.data.Sessions, item.k)
		}
	}
	return s.saveLocked()
}

// DeleteSession clears one thread/chat route (used by /clear or /new).
func (s *Store) DeleteSession(botID, routeKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data.Sessions, botID+"::"+routeKey)
	return s.saveLocked()
}

// AddShadowBrief records an L1 silent research brief (bounded to 500 newest entries).
func (s *Store) AddShadowBrief(brief ShadowBrief) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if brief.ID == "" {
		brief.ID = NewID("sb")
	}
	if brief.CreatedAt.IsZero() {
		brief.CreatedAt = time.Now().UTC()
	}
	s.data.ShadowBriefs = append(s.data.ShadowBriefs, brief)
	if len(s.data.ShadowBriefs) > 500 {
		s.data.ShadowBriefs = s.data.ShadowBriefs[len(s.data.ShadowBriefs)-500:]
	}
	return s.saveLocked()
}

// RecallShadowBriefs performs 3-layer recall (exact message/root -> same thread -> recent chat within 30m).
func (s *Store) RecallShadowBriefs(botID, chatID, threadID, parentID, rootID string, now time.Time) []ShadowBrief {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var exact, sameThread, recentChat []ShadowBrief
	cutoff := now.Add(-30 * time.Minute)
	for i := len(s.data.ShadowBriefs) - 1; i >= 0; i-- {
		b := s.data.ShadowBriefs[i]
		if b.BotID != botID || b.ChatID != chatID {
			continue
		}
		switch {
		case (parentID != "" && b.SourceMessageID == parentID) || (rootID != "" && (b.SourceMessageID == rootID || b.RootMessageID == rootID)):
			exact = append(exact, b)
		case threadID != "" && b.ThreadID == threadID:
			sameThread = append(sameThread, b)
		case b.CreatedAt.After(cutoff):
			recentChat = append(recentChat, b)
		}
	}
	var out []ShadowBrief
	out = append(out, exact...)
	out = append(out, sameThread...)
	out = append(out, recentChat...)
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

// SaveConfirm stores a pending L2 confirmation draft.
func (s *Store) SaveConfirm(c PendingConfirm) (PendingConfirm, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = NewID("cf")
	}
	if c.Status == "" {
		c.Status = "pending"
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	s.data.PendingConfirms[c.ID] = c
	return c, s.saveLocked()
}

// ClaimConfirm transitions a pending L2 confirmation atomically so double-taps cannot double-post.
func (s *Store) ClaimConfirm(id, nextStatus string) (PendingConfirm, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.data.PendingConfirms[id]
	if !ok || c.Status != "pending" {
		return c, false, nil
	}
	c.Status = nextStatus
	s.data.PendingConfirms[id] = c
	return c, true, s.saveLocked()
}

// IsPermitted checks whether senderOpenID in chatID is already allowed for botID.
func (s *Store) IsPermitted(botID, chatID, senderOpenID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.data.Permits[botID]
	return g.AllowedUsers[senderOpenID] || g.AllowedChats[chatID]
}

// GrantPermit permanently approves a user or an entire chat on botID.
func (s *Store) GrantPermit(botID, chatID, userOpenID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.data.Permits[botID]
	if chatID != "" {
		if g.AllowedChats == nil {
			g.AllowedChats = map[string]bool{}
		}
		g.AllowedChats[chatID] = true
	}
	if userOpenID != "" {
		if g.AllowedUsers == nil {
			g.AllowedUsers = map[string]bool{}
		}
		g.AllowedUsers[userOpenID] = true
	}
	s.data.Permits[botID] = g
	return s.saveLocked()
}

// SavePendingPermit stores a pending non-owner request for owner DM approval.
func (s *Store) SavePendingPermit(p PendingPermit) (PendingPermit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.ID == "" {
		p.ID = NewID("pm")
	}
	if p.Status == "" {
		p.Status = "pending"
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	s.data.PendingPermits[p.ID] = p
	return p, s.saveLocked()
}

// ClaimPendingPermit atomically resolves a pending permit request.
func (s *Store) ClaimPendingPermit(id, nextStatus string) (PendingPermit, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.data.PendingPermits[id]
	if !ok || p.Status != "pending" {
		return p, false, nil
	}
	p.Status = nextStatus
	s.data.PendingPermits[id] = p
	return p, true, s.saveLocked()
}

// MarkChatsSeen records existing chat IDs and returns which ones were newly discovered.
// On the first call for a bot (when watermark was empty), it seeds all IDs without reporting them as new
// so historical chats are never replayed.
func (s *Store) MarkChatsSeen(botID string, chatIDs []string) ([]string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.data.SeenChats[botID]
	initial := len(seen) == 0
	if seen == nil {
		seen = map[string]bool{}
		s.data.SeenChats[botID] = seen
	}
	var newly []string
	for _, cid := range chatIDs {
		if cid == "" {
			continue
		}
		if !seen[cid] {
			seen[cid] = true
			if !initial {
				newly = append(newly, cid)
			}
		}
	}
	return newly, initial, s.saveLocked()
}

// SaveMeeting appends or updates a meeting record (keeping the latest 100).
func (s *Store) SaveMeeting(rec MeetingRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.ID == "" {
		rec.ID = NewID("mt")
	}
	replaced := false
	for i := range s.data.Meetings {
		if s.data.Meetings[i].ID == rec.ID {
			s.data.Meetings[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		s.data.Meetings = append(s.data.Meetings, rec)
		if len(s.data.Meetings) > 100 {
			s.data.Meetings = s.data.Meetings[len(s.data.Meetings)-100:]
		}
	}
	return s.saveLocked()
}

// ListMeetings returns recent meeting records (optionally filtered by botID), newest first.
func (s *Store) ListMeetings(botID string) []MeetingRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []MeetingRecord
	for i := len(s.data.Meetings) - 1; i >= 0; i-- {
		m := s.data.Meetings[i]
		if botID != "" && m.BotID != botID {
			continue
		}
		out = append(out, m)
	}
	return out
}

// NewID generates a short collision-resistant hex identifier with prefix.
func NewID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return prefix + "_" + hex.EncodeToString(buf[:])
}
