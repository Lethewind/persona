// Package meeting coordinates automatic and invite-driven Feishu VC meeting
// attendance across multiple bots, enforcing single-bot-per-meeting arbitration
// (Feishu allows only one bot per meeting at a time, error 121007), polling live
// captions, and summarizing meetings into a dedicated non-main Persona conversation.
package meeting

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// Manager owns active meeting sessions across all configured bots.
type Manager struct {
	store *store.Store
	hub   *hub.Client
	logf  func(string, ...any)

	mu              sync.Mutex
	activeByMeeting map[string]*activeSession // meetingNo or meetingID -> session
	activeByBot     map[string]*activeSession // botID -> session
	seenEvents      map[string]time.Time      // calendar eventID -> joined at
}

type activeSession struct {
	record    store.MeetingRecord
	cancel    context.CancelFunc
	client    *feishu.Client
	bot       store.BotConfig
	meetingNo string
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
		activeByMeeting: map[string]*activeSession{},
		activeByBot:     map[string]*activeSession{},
		seenEvents:      map[string]time.Time{},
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
	m.mu.Unlock()

	meetingID, err := client.BotJoinMeeting(ctx, callID, meetingNo, password)
	rec := store.MeetingRecord{
		ID:        store.NewID("mt"),
		BotID:     bot.ID,
		MeetingID: meetingID,
		MeetingNo: meetingNo,
		Topic:     topic,
		JoinedAt:  time.Now().UTC(),
	}
	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
		rec.EndedAt = time.Now().UTC()
		_ = m.store.SaveMeeting(rec)
		return rec, err
	}

	rec.Status = "active"
	_ = m.store.SaveMeeting(rec)

	if greeting := strings.TrimSpace(bot.Meeting.Greeting); greeting != "" {
		_ = client.BotMeetingMessage(ctx, meetingID, greeting, "greet-"+rec.ID)
	}

	sctx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		record:    rec,
		cancel:    cancel,
		client:    client,
		bot:       bot,
		meetingNo: meetingNo,
	}

	m.mu.Lock()
	m.activeByBot[bot.ID] = sess
	m.activeByMeeting[meetingID] = sess
	if meetingNo != "" {
		m.activeByMeeting[meetingNo] = sess
	}
	m.mu.Unlock()

	go m.watchLoop(sctx, sess)
	return rec, nil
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
	now := time.Now().UTC()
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
		delete(m.activeByBot, sess.bot.ID)
		delete(m.activeByMeeting, sess.record.MeetingID)
		if sess.meetingNo != "" {
			delete(m.activeByMeeting, sess.meetingNo)
		}
		m.mu.Unlock()
	}()

	var pageToken string
	var transcript []string
	seen := map[string]bool{}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	maxDeadline := time.NewTimer(4 * time.Hour)
	defer maxDeadline.Stop()

	for {
		select {
		case <-ctx.Done():
			m.finalize(sess, transcript)
			return
		case <-maxDeadline.C:
			m.finalize(sess, transcript)
			return
		case <-ticker.C:
			pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
			events, next, err := sess.client.PollMeetingEvents(pctx, sess.record.MeetingID, pageToken)
			pcancel()
			if err != nil {
				if strings.Contains(err.Error(), "20001") || strings.Contains(err.Error(), "131006") {
					m.finalize(sess, transcript)
					return
				}
				continue
			}
			pageToken = next
			for _, ev := range events {
				if ev.EventID != "" && seen[ev.EventID] {
					continue
				}
				if ev.EventID != "" {
					seen[ev.EventID] = true
				}
				if strings.Contains(strings.ToLower(ev.EventType), "ended") || strings.Contains(strings.ToLower(ev.Payload.ActivityEventType), "ended") {
					m.finalize(sess, transcript)
					return
				}
				line := strings.TrimSpace(ev.Payload.Text)
				if line == "" {
					line = strings.TrimSpace(ev.Payload.Content)
				}
				if line != "" {
					speaker := strings.TrimSpace(ev.Payload.SpeakerName)
					if speaker != "" {
						transcript = append(transcript, speaker+": "+line)
					} else {
						transcript = append(transcript, line)
					}
				}
			}
		}
	}
}

func (m *Manager) finalize(sess *activeSession, transcript []string) {
	lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
	_ = sess.client.BotLeaveMeeting(lctx, sess.record.MeetingID)
	lcancel()

	rec := sess.record
	rec.Status = "ended"
	rec.EndedAt = time.Now().UTC()
	rec.LinesCount = len(transcript)

	if len(transcript) > 0 && m.hub != nil && m.hub.Ready() {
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
		joined := strings.Join(transcript, "\n")
		if len(joined) > 24000 {
			joined = joined[len(joined)-24000:]
		}
		sb.WriteString(joined)
		sb.WriteString("\n</meeting-transcript>")

		sctx, scancel := context.WithTimeout(context.Background(), 3*time.Minute)
		ref, err := m.hub.StartConversation(sctx, hub.StartRequest{
			Prompt:    sb.String(),
			Space:     sess.bot.Space,
			Launcher:  sess.bot.Launcher,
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
