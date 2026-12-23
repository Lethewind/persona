// Package meeting coordinates automatic and invite-driven Feishu VC meeting
// attendance across multiple bots, enforcing single-bot-per-meeting arbitration
// (Feishu allows only one bot per meeting at a time, error 121007), ingesting
// real-time vc.bot.meeting_activity_v1 events with deduplicated polling fallback,
// answering explicit wake-triggered read-only in-meeting questions inside a
// dedicated per-meeting non-main Persona conversation, and summarizing meetings
// on leave.
package meeting

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	defaultPollInterval    = 5 * time.Second
	defaultQAPollInterval  = 500 * time.Millisecond
	dedupFingerprintWindow = 15 * time.Second
	dedupRetentionWindow   = 30 * time.Minute
	maxDedupEntries        = 4000
	echoRetentionWindow    = 30 * time.Minute
	maxEchoEntries         = 64

	maxInitialTranscriptLines = 120
	maxInitialTranscriptChars = 12000
	maxFollowUpTranscriptChar = 8000
	maxMeetingReplyRunes      = 800
	qaTurnTimeout             = 90 * time.Second
)

// Manager owns active meeting sessions across all configured bots.
type Manager struct {
	store *store.Store
	hub   *hub.Client
	logf  func(string, ...any)

	now            func() time.Time
	pollInterval   time.Duration
	qaPollInterval time.Duration

	mu              sync.Mutex
	activeByMeeting map[string]*activeSession // meetingNo or meetingID -> session
	activeByBot     map[string]*activeSession // botID -> session
	seenEvents      map[string]time.Time      // calendar eventID -> joined at
	botIdentities   map[string]botIdentity    // botID -> Feishu open_id & app_name
}

type botIdentity struct {
	openID  string
	appName string
}

type transcriptEntry struct {
	Speaker string
	Text    string
	IsChat  bool
	At      time.Time
}

type fingerprintRecord struct {
	at         time.Time
	source     string
	hadEventID bool
}

type sentEchoRecord struct {
	norm string
	at   time.Time
}

type activeSession struct {
	record    store.MeetingRecord
	ctx       context.Context
	cancel    context.CancelFunc
	client    *feishu.Client
	bot       store.BotConfig
	meetingNo string

	mu                 sync.Mutex
	botOpenID          string
	botAppName         string
	transcript         []transcriptEntry
	seenEventIDs       map[string]time.Time
	seenFingerprints   map[string]fingerprintRecord
	sentReplies        []sentEchoRecord
	qaSession          *hub.SessionRef
	lastSentTranscript int
	qaInFlight         bool
	lastQATriggerAt    time.Time
	finalized          bool

	qaWG sync.WaitGroup
}

// NewManager creates a multi-bot meeting coordinator.
func NewManager(st *store.Store, hc *hub.Client, logf func(string, ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Manager{
		store:           st,
		hub:             hc,
		logf:            logf,
		now:             time.Now,
		pollInterval:    defaultPollInterval,
		qaPollInterval:  defaultQAPollInterval,
		activeByMeeting: map[string]*activeSession{},
		activeByBot:     map[string]*activeSession{},
		seenEvents:      map[string]time.Time{},
		botIdentities:   map[string]botIdentity{},
	}
}

// SetBotIdentity records a bot's Feishu open_id and app_name for self-echo
// suppression and mention/wake-word fallback matching.
func (m *Manager) SetBotIdentity(botID, openID, appName string) {
	botID = strings.TrimSpace(botID)
	openID = strings.TrimSpace(openID)
	appName = strings.TrimSpace(appName)
	if botID == "" {
		return
	}
	m.mu.Lock()
	id := m.botIdentities[botID]
	if openID != "" {
		id.openID = openID
	}
	if appName != "" {
		id.appName = appName
	}
	m.botIdentities[botID] = id
	sess := m.activeByBot[botID]
	m.mu.Unlock()

	if sess != nil {
		sess.mu.Lock()
		if openID != "" {
			sess.botOpenID = openID
		}
		if appName != "" {
			sess.botAppName = appName
		}
		sess.mu.Unlock()
	}
}

// MatchesTitle reports whether a meeting title matches cfg's include/exclude keyword rules.
func MatchesTitle(cfg store.MeetingConfig, title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	for _, ex := range cfg.ExcludeKeywords {
		if kw := strings.ToLower(strings.TrimSpace(ex)); kw != "" && strings.Contains(lower, kw) {
			return false
		}
	}
	if len(cfg.TitleKeywords) == 0 {
		return true
	}
	for _, inc := range cfg.TitleKeywords {
		if kw := strings.ToLower(strings.TrimSpace(inc)); kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// JoinByInvite handles vc.bot.meeting_invited_v1 for one bot (owner-only when OwnerOpenID is set).
func (m *Manager) JoinByInvite(ctx context.Context, bot store.BotConfig, client *feishu.Client, ev feishu.MeetingInvitedEvent) (store.MeetingRecord, error) {
	if !bot.Meeting.AcceptInvites {
		return store.MeetingRecord{}, fmt.Errorf("bot %q has meeting invites disabled", bot.ID)
	}
	if bot.OwnerOpenID != "" && ev.Inviter.OpenID != "" && ev.Inviter.OpenID != bot.OwnerOpenID {
		return store.MeetingRecord{}, fmt.Errorf("meeting invite ignored: inviter %s is not owner", ev.Inviter.OpenID)
	}
	return m.join(ctx, bot, client, ev.CallID, "", "", ev.Topic, ev.MeetingID)
}

// JoinByNumber joins a live meeting by 9-digit meeting number (manual MCP tool or calendar auto-join).
func (m *Manager) JoinByNumber(ctx context.Context, bot store.BotConfig, client *feishu.Client, meetingNo, password, topic string) (store.MeetingRecord, error) {
	no := feishu.ExtractMeetingNo(meetingNo)
	if no == "" {
		return store.MeetingRecord{}, fmt.Errorf("invalid Feishu meeting number %q (expected 9 digits)", meetingNo)
	}
	return m.join(ctx, bot, client, "", no, password, topic, "")
}

func (m *Manager) join(ctx context.Context, bot store.BotConfig, client *feishu.Client, callID, meetingNo, password, topic, hintMeetingID string) (store.MeetingRecord, error) {
	lockKey := meetingNo
	if lockKey == "" {
		lockKey = hintMeetingID
	}

	m.mu.Lock()
	if existing := m.activeByBot[bot.ID]; existing != nil {
		m.mu.Unlock()
		return existing.record, fmt.Errorf("bot %q is already attending meeting %s", bot.ID, existing.record.MeetingID)
	}
	if lockKey != "" {
		if holder := m.activeByMeeting[lockKey]; holder != nil {
			m.mu.Unlock()
			return holder.record, fmt.Errorf("meeting %s is already attended by bot %q (single-bot arbitration)", lockKey, holder.bot.ID)
		}
	}
	id := m.botIdentities[bot.ID]
	m.mu.Unlock()

	meetingID, err := client.BotJoinMeeting(ctx, callID, meetingNo, password)
	rec := store.MeetingRecord{
		ID:        store.NewID("mt"),
		BotID:     bot.ID,
		MeetingID: meetingID,
		MeetingNo: meetingNo,
		Topic:     topic,
		JoinedAt:  m.now().UTC(),
	}
	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
		rec.EndedAt = m.now().UTC()
		_ = m.store.SaveMeeting(rec)
		return rec, err
	}

	rec.Status = "active"
	_ = m.store.SaveMeeting(rec)

	sctx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		record:           rec,
		ctx:              sctx,
		cancel:           cancel,
		client:           client,
		bot:              bot,
		meetingNo:        meetingNo,
		botOpenID:        id.openID,
		botAppName:       id.appName,
		seenEventIDs:     map[string]time.Time{},
		seenFingerprints: map[string]fingerprintRecord{},
	}

	greeting := strings.TrimSpace(bot.Meeting.Greeting)
	if greeting != "" {
		// Record greeting before sending so push/poll echo can never wake the bot.
		sess.recordSentEcho(greeting, m.now())
	}

	m.mu.Lock()
	m.activeByBot[bot.ID] = sess
	m.activeByMeeting[meetingID] = sess
	if meetingNo != "" {
		m.activeByMeeting[meetingNo] = sess
	}
	m.mu.Unlock()

	if greeting != "" {
		_ = client.BotMeetingMessage(ctx, meetingID, greeting, "greet-"+rec.ID)
	}

	go m.watchLoop(sctx, sess)
	return rec, nil
}

// OnMeetingActivity ingests a real-time vc.bot.meeting_activity_v1 push event into
// the matching active meeting session (sharing deduplication with polling fallback).
func (m *Manager) OnMeetingActivity(botID, botOpenID, botAppName string, ev feishu.MeetingActivityEvent) {
	if botID != "" && (botOpenID != "" || botAppName != "") {
		m.SetBotIdentity(botID, botOpenID, botAppName)
	}
	meetingID := strings.TrimSpace(ev.MeetingID)
	if meetingID == "" {
		return
	}
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess == nil {
		return
	}
	if botID != "" && sess.bot.ID != botID {
		return
	}
	if ev.Source == "" {
		ev.Source = "push"
	}
	m.ingestActivity(sess, ev)
}

// OnMeetingEnded finalizes an active session when vc.bot.meeting_ended_v1 arrives.
func (m *Manager) OnMeetingEnded(meetingID string) {
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess != nil {
		sess.cancel()
	}
}

// Leave stops a bot's active meeting session and calls BotLeaveMeeting.
func (m *Manager) Leave(ctx context.Context, botID, meetingID string) error {
	m.mu.Lock()
	var sess *activeSession
	if meetingID != "" {
		sess = m.activeByMeeting[meetingID]
	} else {
		sess = m.activeByBot[botID]
	}
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.cancel()
	return sess.client.BotLeaveMeeting(ctx, sess.record.MeetingID)
}

// ScanAutoJoin checks each auto-join-enabled bot's upcoming Feishu calendar meetings
// and joins any meeting starting within [-15m, +2m] that matches the bot's title rules.
func (m *Manager) ScanAutoJoin(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) int {
	now := m.now().UTC()
	from := now.Add(-15 * time.Minute)
	to := now.Add(3 * time.Minute)
	joined := 0

	for _, bot := range bots {
		if !bot.Enabled || !bot.Meeting.AutoJoin {
			continue
		}
		if strings.TrimSpace(bot.Meeting.CalendarUserToken) == "" {
			continue
		}
		client := clientOf(bot)
		if client == nil {
			continue
		}
		calID, err := client.PrimaryCalendarIDAsUser(ctx, bot.Meeting.CalendarUserToken)
		if err != nil {
			m.logf("feishu-bots [%s]: calendar primary error: %v", bot.ID, err)
			continue
		}
		upcoming, err := client.UpcomingMeetingsAsUser(ctx, bot.Meeting.CalendarUserToken, calID, from, to)
		if err != nil {
			m.logf("feishu-bots [%s]: calendar upcoming error: %v", bot.ID, err)
			continue
		}
		for _, mt := range upcoming {
			if !MatchesTitle(bot.Meeting, mt.Summary) {
				continue
			}
			// Only join meetings that are live or starting within 2 minutes.
			if mt.StartAt.After(now.Add(2*time.Minute)) || mt.EndAt.Before(now) {
				continue
			}
			m.mu.Lock()
			_, already := m.seenEvents[mt.EventID]
			m.mu.Unlock()
			if already {
				continue
			}
			if _, err := m.JoinByNumber(ctx, bot, client, mt.MeetingNo, "", mt.Summary); err != nil {
				m.logf("feishu-bots [%s]: auto-join meeting %s (%s) skipped: %v", bot.ID, mt.MeetingNo, mt.Summary, err)
				continue
			}
			m.mu.Lock()
			m.seenEvents[mt.EventID] = now
			m.mu.Unlock()
			joined++
			break // one meeting per bot at a time
		}
	}
	return joined
}

func (m *Manager) watchLoop(ctx context.Context, sess *activeSession) {
	defer func() {
		m.mu.Lock()
		if m.activeByBot[sess.bot.ID] == sess {
			delete(m.activeByBot, sess.bot.ID)
		}
		if m.activeByMeeting[sess.record.MeetingID] == sess {
			delete(m.activeByMeeting, sess.record.MeetingID)
		}
		if sess.meetingNo != "" && m.activeByMeeting[sess.meetingNo] == sess {
			delete(m.activeByMeeting, sess.meetingNo)
		}
		m.mu.Unlock()
	}()

	var pageToken string
	interval := m.pollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	maxDeadline := time.NewTimer(4 * time.Hour)
	defer maxDeadline.Stop()

	for {
		select {
		case <-ctx.Done():
			m.finalize(sess)
			return
		case <-maxDeadline.C:
			m.finalize(sess)
			return
		case <-ticker.C:
			pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
			events, next, err := sess.client.PollMeetingEvents(pctx, sess.record.MeetingID, pageToken)
			pcancel()
			if err != nil {
				if strings.Contains(err.Error(), "20001") || strings.Contains(err.Error(), "131006") {
					m.finalize(sess)
					return
				}
				continue
			}
			pageToken = next
			for _, rawEv := range events {
				act := feishu.MeetingEventToActivity(sess.record.MeetingID, rawEv)
				if m.ingestActivity(sess, act) {
					m.finalize(sess)
					return
				}
			}
		}
	}
}

// ingestActivity handles one normalized meeting activity event from either real-time
// push or fallback polling. Returns true if the meeting ended.
func (m *Manager) ingestActivity(sess *activeSession, ev feishu.MeetingActivityEvent) bool {
	if ev.IsEnded {
		sess.cancel()
		return true
	}

	rawText := strings.TrimSpace(ev.Text)
	if rawText == "" {
		return false
	}
	now := m.now()
	evAt := ev.Timestamp
	if evAt.IsZero() {
		evAt = now
	}

	sess.mu.Lock()
	if sess.finalized {
		sess.mu.Unlock()
		return false
	}

	// Shared push + poll deduplication.
	if sess.isDuplicateLocked(ev, rawText, now) {
		sess.mu.Unlock()
		return false
	}

	// Strict multi-layer self-echo suppression.
	if sess.isSelfEchoLocked(ev, rawText, now) {
		sess.mu.Unlock()
		return false
	}

	speaker := strings.TrimSpace(ev.SpeakerName)
	sess.transcript = append(sess.transcript, transcriptEntry{
		Speaker: speaker,
		Text:    rawText,
		IsChat:  ev.IsChat,
		At:      evAt,
	})

	// Wake-only check: strictly opt-in, never unsolicited.
	if !sess.bot.Meeting.QAEnabled || m.hub == nil || !m.hub.Ready() {
		sess.mu.Unlock()
		return false
	}
	question, triggered := matchWakeTrigger(sess.bot, sess.botOpenID, sess.botAppName, ev, rawText)
	if !triggered {
		sess.mu.Unlock()
		return false
	}

	// Per-meeting single in-flight serialization and cooldown protection.
	if sess.qaInFlight {
		sess.mu.Unlock()
		m.logf("feishu-bots [%s]: meeting %s Q&A skipped (turn already in flight)", sess.bot.ID, sess.record.MeetingID)
		return false
	}
	cooldown := time.Duration(sess.bot.Meeting.EffectiveQACooldown()) * time.Second
	if cooldown > 0 && !sess.lastQATriggerAt.IsZero() && now.Sub(sess.lastQATriggerAt) < cooldown {
		sess.mu.Unlock()
		m.logf("feishu-bots [%s]: meeting %s Q&A skipped (cooldown active)", sess.bot.ID, sess.record.MeetingID)
		return false
	}

	sess.qaInFlight = true
	sess.lastQATriggerAt = now

	var existingRef *hub.SessionRef
	if sess.qaSession != nil {
		cp := *sess.qaSession
		existingRef = &cp
	}
	snapshotIdx := len(sess.transcript)
	var window []transcriptEntry
	if existingRef == nil {
		start := max(0, snapshotIdx-maxInitialTranscriptLines)
		window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
	} else {
		start := sess.lastSentTranscript
		if start < 0 || start > snapshotIdx {
			start = snapshotIdx
		}
		window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
	}

	sess.qaWG.Add(1)
	sess.mu.Unlock()

	go func() {
		defer sess.qaWG.Done()
		m.answerMeetingQuestion(sess, existingRef, window, snapshotIdx, speaker, question)
	}()
	return false
}

func (sess *activeSession) isDuplicateLocked(ev feishu.MeetingActivityEvent, text string, now time.Time) bool {
	if len(sess.seenEventIDs) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, t := range sess.seenEventIDs {
			if t.Before(cutoff) {
				delete(sess.seenEventIDs, k)
			}
		}
	}
	if len(sess.seenFingerprints) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, rec := range sess.seenFingerprints {
			if rec.at.Before(cutoff) {
				delete(sess.seenFingerprints, k)
			}
		}
	}

	eventID := strings.TrimSpace(ev.EventID)
	if eventID != "" {
		if _, exists := sess.seenEventIDs[eventID]; exists {
			return true
		}
	}

	fp := activityFingerprint(ev.SpeakerName, text, ev.IsChat)
	if prev, ok := sess.seenFingerprints[fp]; ok && now.Sub(prev.at) <= dedupFingerprintWindow {
		// Deduplicate when event_id is missing on either side or when push and poll report the same activity.
		if eventID == "" || !prev.hadEventID || (ev.Source != "" && prev.source != "" && ev.Source != prev.source) {
			if eventID != "" {
				sess.seenEventIDs[eventID] = now
			}
			return true
		}
	}

	if eventID != "" {
		sess.seenEventIDs[eventID] = now
	}
	sess.seenFingerprints[fp] = fingerprintRecord{
		at:         now,
		source:     ev.Source,
		hadEventID: eventID != "",
	}
	return false
}

func (sess *activeSession) recordSentEcho(text string, now time.Time) {
	norm := normalizeWakeText(text)
	if norm == "" {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.recordSentEchoLocked(norm, now)
}

func (sess *activeSession) recordSentEchoLocked(norm string, now time.Time) {
	cutoff := now.Add(-echoRetentionWindow)
	kept := sess.sentReplies[:0]
	for _, r := range sess.sentReplies {
		if !r.at.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	sess.sentReplies = append(kept, sentEchoRecord{norm: norm, at: now})
	if len(sess.sentReplies) > maxEchoEntries {
		sess.sentReplies = sess.sentReplies[len(sess.sentReplies)-maxEchoEntries:]
	}
}

func (sess *activeSession) isSelfEchoLocked(ev feishu.MeetingActivityEvent, rawText string, now time.Time) bool {
	if ev.IsBot {
		return true
	}
	if sess.botOpenID != "" && ev.SpeakerOpenID != "" && strings.EqualFold(strings.TrimSpace(ev.SpeakerOpenID), sess.botOpenID) {
		return true
	}

	norm := normalizeWakeText(rawText)
	if norm == "" {
		return false
	}
	cutoff := now.Add(-echoRetentionWindow)
	for _, sent := range sess.sentReplies {
		if sent.at.Before(cutoff) {
			continue
		}
		if norm == sent.norm {
			return true
		}
		// Guard against platforms truncating long bot replies in echo events.
		if len([]rune(norm)) >= 12 && strings.HasPrefix(sent.norm, norm) {
			return true
		}
		if len([]rune(sent.norm)) >= 12 && strings.HasPrefix(norm, sent.norm) {
			return true
		}
	}
	return false
}

func (m *Manager) answerMeetingQuestion(sess *activeSession, existingRef *hub.SessionRef, transcriptWindow []transcriptEntry, snapshotIdx int, speaker, question string) {
	answered := false
	defer func() {
		sess.mu.Lock()
		sess.qaInFlight = false
		if answered {
			sess.lastQATriggerAt = m.now()
		}
		sess.mu.Unlock()
	}()

	if sess.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(sess.ctx, qaTurnTimeout)
	defer cancel()

	pollInterval := m.qaPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultQAPollInterval
	}

	var (
		ref         hub.SessionRef
		answer      string
		err         error
		clientMsgID string
	)

	if existingRef != nil && existingRef.SessionID != "" {
		clientMsgID = "mtqa-" + sess.record.ID + "-" + store.NewID("q")
		followPrompt := buildMeetingQAFollowUpPrompt(transcriptWindow, speaker, question)
		if sendErr := m.hub.SendMessage(ctx, *existingRef, followPrompt, clientMsgID); sendErr == nil {
			ref = *existingRef
			answer, err = m.hub.WaitForAnswer(ctx, ref, clientMsgID, pollInterval, nil)
		} else {
			m.logf("feishu-bots [%s]: meeting %s follow-up send failed (%v), opening fresh meeting session", sess.bot.ID, sess.record.MeetingID, sendErr)
			existingRef = nil
		}
	}

	if existingRef == nil {
		// Build initial window from the latest transcript lines in case we fell back from an expired session.
		initWindow := transcriptWindow
		if len(initWindow) == 0 {
			sess.mu.Lock()
			start := max(0, len(sess.transcript)-maxInitialTranscriptLines)
			initWindow = append([]transcriptEntry(nil), sess.transcript[start:]...)
			snapshotIdx = len(sess.transcript)
			sess.mu.Unlock()
		}
		prompt := buildMeetingQAInitialPrompt(sess.bot, sess.record, initWindow, speaker, question)
		ref, err = m.startReadOnlyMeetingSession(ctx, sess.bot, prompt)
		if err == nil {
			sess.mu.Lock()
			cp := ref
			sess.qaSession = &cp
			if snapshotIdx > sess.lastSentTranscript {
				sess.lastSentTranscript = snapshotIdx
			}
			sess.mu.Unlock()
			answer, err = m.hub.WaitForAnswer(ctx, ref, "", pollInterval, nil)
		}
	} else if err == nil {
		sess.mu.Lock()
		if snapshotIdx > sess.lastSentTranscript {
			sess.lastSentTranscript = snapshotIdx
		}
		sess.mu.Unlock()
	}

	if err != nil {
		m.logf("feishu-bots [%s]: meeting %s Q&A failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		return
	}

	reply := FormatMeetingReply(answer)
	if reply == "" || ctx.Err() != nil {
		return
	}

	// Record outbound reply before posting so immediate push/poll echo is suppressed.
	sess.recordSentEcho(reply, m.now())
	uuid := "qa-" + sess.record.ID + "-" + store.NewID("r")
	if err := sess.client.BotMeetingMessage(ctx, sess.record.MeetingID, reply, uuid); err != nil {
		m.logf("feishu-bots [%s]: meeting %s reply send failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		return
	}
	answered = true
}

func (m *Manager) startReadOnlyMeetingSession(ctx context.Context, bot store.BotConfig, prompt string) (hub.SessionRef, error) {
	req := hub.StartRequest{
		Prompt:         prompt,
		Space:          firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:       firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID:      strings.TrimSpace(bot.MachineID),
		Model:          strings.TrimSpace(bot.Meeting.Model),
		Effort:         strings.TrimSpace(bot.Meeting.Effort),
		PermissionMode: hub.PermissionModeReadOnly,
	}
	ref, err := m.hub.StartConversation(ctx, req)
	if err != nil && isUnsupportedPermissionModeError(err) {
		m.logf("feishu-bots [%s]: launcher rejected permission_mode=%q (%v); retrying with prompt-level read-only guardrails", bot.ID, req.PermissionMode, err)
		req.PermissionMode = ""
		return m.hub.StartConversation(ctx, req)
	}
	return ref, err
}

func isUnsupportedPermissionModeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "permission_mode") || strings.Contains(msg, "plan"))
}

func (m *Manager) finalize(sess *activeSession) {
	sess.mu.Lock()
	if sess.finalized {
		sess.mu.Unlock()
		return
	}
	sess.finalized = true
	lines := formatTranscriptLines(sess.transcript)
	sess.mu.Unlock()

	lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
	_ = sess.client.BotLeaveMeeting(lctx, sess.record.MeetingID)
	lcancel()

	rec := sess.record
	rec.Status = "ended"
	rec.EndedAt = m.now().UTC()
	rec.LinesCount = len(lines)

	if len(lines) > 0 && m.hub != nil && m.hub.Ready() {
		summaryPrompt := strings.TrimSpace(sess.bot.Meeting.SummaryPrompt)
		if summaryPrompt == "" {
			summaryPrompt = "Summarize this Feishu meeting concisely with key conclusions, open questions, and action items."
		}
		var sb strings.Builder
		if strings.TrimSpace(sess.bot.SystemPrompt) != "" {
			sb.WriteString("<bot-system-prompt>\n")
			sb.WriteString(strings.TrimSpace(sess.bot.SystemPrompt))
			sb.WriteString("\n</bot-system-prompt>\n\n")
		}
		sb.WriteString(fmt.Sprintf("Meeting Topic: %s\nBot: %s\n\n%s\n\n<meeting-transcript>\n", rec.Topic, sess.bot.Name, summaryPrompt))
		joined := strings.Join(lines, "\n")
		if len(joined) > 24000 {
			joined = joined[len(joined)-24000:]
		}
		sb.WriteString(joined)
		sb.WriteString("\n</meeting-transcript>")

		sctx, scancel := context.WithTimeout(context.Background(), 3*time.Minute)
		ref, err := m.hub.StartConversation(sctx, hub.StartRequest{
			Prompt:    sb.String(),
			Space:     firstNonEmpty(sess.bot.Meeting.Space, sess.bot.Space),
			Launcher:  firstNonEmpty(sess.bot.Meeting.Launcher, sess.bot.Launcher),
			MachineID: sess.bot.MachineID,
		})
		if err == nil {
			if ans, werr := m.hub.WaitForAnswer(sctx, ref, "", 2*time.Second, nil); werr == nil {
				rec.Summary = ans
				if sess.bot.OwnerOpenID != "" {
					card := feishu.BuildMarkdownCard("会议纪要 · "+rec.Topic, "green", ans)
					_, _ = sess.client.SendMessage(sctx, "open_id", sess.bot.OwnerOpenID, "interactive", card, "mt-sum-"+rec.ID)
				}
			}
		}
		scancel()
	}

	_ = m.store.SaveMeeting(rec)
}

// matchWakeTrigger enforces strict wake-only triggering:
//   - For in-meeting chat messages: requires an explicit bot @mention, "@<name/keyword>",
//     or a match against configured WakeKeywords (falling back to bot name/app name).
//   - For live speech captions: requires an explicit match against configured WakeKeywords
//     (falling back to bot name/app name when WakeKeywords is empty).
func matchWakeTrigger(bot store.BotConfig, botOpenID, botAppName string, ev feishu.MeetingActivityEvent, rawText string) (string, bool) {
	keywords := effectiveWakeKeywords(bot, botAppName)
	botNames := uniqueNonEmpty(bot.Name, botAppName)

	var mentionKeys []string
	mentionedBot := false
	for _, mt := range ev.Mentions {
		if mt.Key != "" {
			mentionKeys = append(mentionKeys, mt.Key)
		}
		if botOpenID != "" && mt.OpenID != "" && strings.EqualFold(mt.OpenID, botOpenID) {
			mentionedBot = true
			continue
		}
		if mt.Name != "" {
			for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
				if normalizeWakeText(mt.Name) == normalizeWakeText(candidate) {
					mentionedBot = true
					break
				}
			}
		}
	}

	cleaned := feishu.StripMentionKeys(rawText, mentionKeys)
	if cleaned == "" {
		cleaned = strings.TrimSpace(rawText)
	}

	if ev.IsChat {
		if mentionedBot {
			return cleaned, true
		}
		for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
			if containsAtAddress(rawText, candidate) {
				return cleaned, true
			}
		}
		for _, kw := range keywords {
			if containsWakeKeyword(cleaned, kw) {
				return cleaned, true
			}
		}
		return "", false
	}

	// Live caption / transcript line: trigger ONLY on explicit wake keyword match.
	for _, kw := range keywords {
		if containsWakeKeyword(cleaned, kw) {
			return cleaned, true
		}
	}
	return "", false
}

func effectiveWakeKeywords(bot store.BotConfig, botAppName string) []string {
	if len(bot.Meeting.WakeKeywords) > 0 {
		return uniqueNonEmpty(bot.Meeting.WakeKeywords...)
	}
	return uniqueNonEmpty(bot.Name, botAppName)
}

func containsAtAddress(text, target string) bool {
	normTarget := normalizeWakeText(target)
	if normTarget == "" {
		return false
	}
	lower := strings.ToLower(strings.ReplaceAll(text, "＠", "@"))
	for idx := strings.IndexByte(lower, '@'); idx >= 0; {
		rest := strings.TrimSpace(lower[idx+1:])
		normRest := normalizeWakeText(rest)
		if strings.HasPrefix(normRest, normTarget) {
			after := normRest[len(normTarget):]
			if after == "" || !isASCIIWordRune(firstRune(after)) || !isPureASCIIWord(normTarget) {
				return true
			}
		}
		next := strings.IndexByte(lower[idx+1:], '@')
		if next < 0 {
			break
		}
		idx = idx + 1 + next
	}
	return false
}

func containsWakeKeyword(text, keyword string) bool {
	normText := normalizeWakeText(text)
	normKW := normalizeWakeText(keyword)
	if normText == "" || normKW == "" {
		return false
	}
	if !isPureASCIIWord(normKW) {
		return strings.Contains(normText, normKW)
	}
	// Pure ASCII word wake keywords require word boundaries so e.g. "bot" never matches "robot" or "both".
	offset := 0
	for {
		pos := strings.Index(normText[offset:], normKW)
		if pos < 0 {
			return false
		}
		start := offset + pos
		end := start + len(normKW)
		leftOK := start == 0 || !isASCIIWordRune(lastRune(normText[:start]))
		rightOK := end == len(normText) || !isASCIIWordRune(firstRune(normText[end:]))
		if leftOK && rightOK {
			return true
		}
		offset = start + len(normKW)
		if offset >= len(normText) {
			return false
		}
	}
}

// normalizeWakeText lowercases text, strips common punctuation and normalizes whitespace
// so wake matching tolerates ASR punctuation differences (e.g. "Hey, Persona:" vs "hey persona").
func normalizeWakeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func isPureASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ') {
			return false
		}
	}
	return true
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

func activityFingerprint(speaker, text string, isChat bool) string {
	return normalizeWakeText(speaker) + "|" + normalizeWakeText(text) + "|" + fmt.Sprint(isChat)
}

func formatTranscriptLines(entries []transcriptEntry) []string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		text := strings.TrimSpace(e.Text)
		if text == "" {
			continue
		}
		prefix := ""
		if e.IsChat {
			prefix = "[chat] "
		}
		if strings.TrimSpace(e.Speaker) != "" {
			lines = append(lines, prefix+strings.TrimSpace(e.Speaker)+": "+text)
		} else {
			lines = append(lines, prefix+text)
		}
	}
	return lines
}

func formatBoundedTranscript(entries []transcriptEntry, maxChars int) string {
	lines := formatTranscriptLines(entries)
	joined := strings.Join(lines, "\n")
	if maxChars > 0 && len(joined) > maxChars {
		// Trim from the oldest end on a clean UTF-8 rune boundary.
		cut := len(joined) - maxChars
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
		if nl := strings.IndexByte(joined, '\n'); nl >= 0 && nl < len(joined)-1 {
			joined = joined[nl+1:]
		}
	}
	return strings.TrimSpace(joined)
}

func utf8StartByte(b byte) bool {
	return (b & 0xc0) != 0x80
}

func buildMeetingQAInitialPrompt(bot store.BotConfig, rec store.MeetingRecord, window []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	sb.WriteString("<persona-context kind=\"instructions\" title=\"Feishu Meeting Q&A (Read-Only)\">\n")
	sb.WriteString(fmt.Sprintf("You are operating as Feishu meeting bot %q (bot_id=%s) inside a dedicated, isolated non-main conversation for meeting_id=%s.\n", bot.Name, bot.ID, rec.MeetingID))
	if strings.TrimSpace(rec.Topic) != "" {
		sb.WriteString("Meeting Topic: " + strings.TrimSpace(rec.Topic) + "\n")
	}
	sb.WriteString("\n[Strict Read-Only In-Meeting Guardrails]\n")
	sb.WriteString("- Answer ONLY the explicit in-meeting question using read-only lookup, reasoning, and summarization.\n")
	sb.WriteString("- NEVER modify files, write databases, run mutating/state-changing shell commands, send external messages/emails, create or edit tickets/PRs, or trigger deployments or side effects.\n")
	sb.WriteString("- If the speaker asks for any write action or external mutation, politely state that live meeting Q&A is strictly read-only and suggest handling it outside the meeting.\n")
	sb.WriteString("- Respond in concise plain text suitable for a Feishu meeting chat box (short paragraphs or brief bullets; avoid large tables, long code fences, or verbose Markdown decoration).\n")
	sb.WriteString("- NEVER expose local filesystem paths, credentials, API keys, tokens, or internal secrets.\n")
	sb.WriteString("- Ground answers in the meeting transcript and verified read-only facts; if uncertain, say so briefly.\n")
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("\n[Bot Dedicated System Prompt]\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n")
	}
	sb.WriteString("</persona-context>\n\n")

	if transcript := formatBoundedTranscript(window, maxInitialTranscriptChars); transcript != "" {
		sb.WriteString("<meeting-transcript-window>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</meeting-transcript-window>\n\n")
	}

	writeQuestionBlock(&sb, speaker, question)
	return sb.String()
}

func buildMeetingQAFollowUpPrompt(delta []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	if transcript := formatBoundedTranscript(delta, maxFollowUpTranscriptChar); transcript != "" {
		sb.WriteString("<incremental-meeting-transcript>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</incremental-meeting-transcript>\n\n")
	}
	writeQuestionBlock(&sb, speaker, question)
	sb.WriteString("\nReminder: stay strictly read-only and reply in concise plain text for the meeting chat.")
	return sb.String()
}

func writeQuestionBlock(sb *strings.Builder, speaker, question string) {
	if strings.TrimSpace(speaker) != "" {
		sb.WriteString(fmt.Sprintf("<meeting-question speaker=%q>\n", strings.TrimSpace(speaker)))
	} else {
		sb.WriteString("<meeting-question>\n")
	}
	sb.WriteString(strings.TrimSpace(question))
	sb.WriteString("\n</meeting-question>")
}

var (
	mdCodeFenceRe = regexp.MustCompile("(?m)^```[a-zA-Z0-9_-]*\\s*$")
	mdHeadingRe   = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	mdBoldRe      = regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	mdLinkRe      = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	multiBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// FormatMeetingReply sanitizes outbound secrets/local paths, strips noisy Markdown
// formatting for Feishu meeting chat readability, and truncates safely.
func FormatMeetingReply(raw string) string {
	cleaned := proactive.SanitizeOutbound(raw)
	if cleaned == "" || proactive.IsNoReply(cleaned) {
		return ""
	}
	cleaned = mdCodeFenceRe.ReplaceAllString(cleaned, "")
	cleaned = mdHeadingRe.ReplaceAllString(cleaned, "")
	cleaned = mdBoldRe.ReplaceAllString(cleaned, "$1$2")
	cleaned = mdLinkRe.ReplaceAllString(cleaned, "$1 ($2)")
	cleaned = strings.ReplaceAll(cleaned, "`", "")
	cleaned = multiBlankRe.ReplaceAllString(cleaned, "\n\n")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) > maxMeetingReplyRunes {
		cleaned = strings.TrimSpace(string(runes[:maxMeetingReplyRunes])) + "…"
	}
	return cleaned
}

func uniqueNonEmpty(vals ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		s := strings.TrimSpace(v)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
