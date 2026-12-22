package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// hubSession is the subset of fields returned by GET /api/v1/sessions under scope agents.read.
type hubSession struct {
	MachineID     string `json:"machine_id"`
	SessionID     string `json:"session_id"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	State         string `json:"state"`
	Starting      bool   `json:"starting"`
	StartError    string `json:"start_error"`
	TurnError     string `json:"turn_error"`
	TurnErrorKind string `json:"turn_error_kind"`
}

// sessionReader looks up live session metadata from the Persona hub after a content-free agent.changed event.
type sessionReader interface {
	Session(ctx context.Context, machineID, sessionID string) (*hubSession, error)
}

type hubSessionClient struct {
	baseURL string
	token   string
	client  *http.Client
}

func newHubSessionClient(baseURL, token string) *hubSessionClient {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	tok := strings.TrimSpace(token)
	if base == "" || tok == "" {
		return nil
	}
	return &hubSessionClient{
		baseURL: base,
		token:   tok,
		client:  &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *hubSessionClient) Session(ctx context.Context, machineID, sessionID string) (*hubSession, error) {
	if c == nil || c.baseURL == "" || c.token == "" {
		return nil, nil
	}
	q := url.Values{"machine_id": {machineID}, "session_id": {sessionID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/sessions?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("GET /api/v1/sessions: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Sessions []hubSession `json:"sessions"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	for i := range out.Sessions {
		s := &out.Sessions[i]
		if s.SessionID == sessionID && (s.MachineID == "" || s.MachineID == machineID) {
			return s, nil
		}
	}
	return nil, nil
}

// Proposer ingests proactive proposals from assistant tools, hub events, and periodic digests.
type Proposer struct {
	store    *Store
	hub      *ext.Hub
	sessions sessionReader
	now      func() time.Time
	onUpdate func()
}

func NewProposer(store *Store, hub *ext.Hub, sessions sessionReader, now func() time.Time, onUpdate func()) *Proposer {
	if now == nil {
		now = time.Now
	}
	return &Proposer{
		store:    store,
		hub:      hub,
		sessions: sessions,
		now:      now,
		onUpdate: onUpdate,
	}
}

func (pr *Proposer) Propose(ctx context.Context, in ProposeInput) (Proposal, error) {
	p, err := pr.store.AddProposal(in)
	if err != nil {
		return p, err
	}
	if p.Status != StatusPending {
		return p, ErrDeckFull
	}
	if pr.onUpdate != nil {
		pr.onUpdate()
	}
	if pr.hub != nil && p.Confidence >= 85 {
		_, _ = pr.hub.AssistantEvent(ctx, wire.AssistantEventParams{
			Key:        "quickpick:" + p.ID.String(),
			Severity:   wire.AssistantEventSeverityInfo,
			Title:      p.Title,
			Body:       p.TriggerReason,
			ActionHint: "Open Quick Pick to approve, skip, or defer.",
			State:      "firing",
			Replace:    wire.AssistantEventReplaceTrue,
		})
	}
	return p, nil
}

// agentChangedEvent is the content-free payload delivered by the hub for "agent.changed".
type agentChangedEvent struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Ended     bool   `json:"ended"`
}

// inboxChangedEvent is the subset of fields read from hub event "inbox.changed".
type inboxChangedEvent struct {
	ItemID   string `json:"item_id"`
	Source   string `json:"source"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Draft    string `json:"draft"`
	NeedsYou bool   `json:"needs_you"`
}

// HandleEvent reacts to subscribed hub events ("agent.changed", "inbox.changed") to create proactive cards.
func (pr *Proposer) HandleEvent(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	now := pr.now().UTC()
	switch method {
	case "agent.changed":
		var ev agentChangedEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return struct{}{}, nil
		}
		if ev.MachineID == "" || ev.SessionID == "" || !ev.Ended || pr.sessions == nil {
			return struct{}{}, nil
		}
		sess, err := pr.sessions.Session(ctx, ev.MachineID, ev.SessionID)
		if err != nil || sess == nil {
			return struct{}{}, nil
		}
		ok, errMsg := resumableTransientFailure(sess)
		if !ok {
			return struct{}{}, nil
		}
		title := nonEmpty(sess.Title, ev.SessionID)
		exp := now.Add(4 * time.Hour)
		_, _ = pr.Propose(ctx, ProposeInput{
			DedupeKey:     fmt.Sprintf("agent_resume:%s:%s", ev.MachineID, ev.SessionID),
			Category:      CategoryAgentResume,
			TriggerReason: "Detected transient agent interruption",
			Title:         "Resume stopped agent: " + truncateRunes(title, 28),
			Subtitle:      ev.MachineID + " · " + truncateRunes(errMsg, 60),
			Actions: []string{
				"Send a continue instruction to the paused agent session",
				"Summarize test results quietly once completed",
			},
			Evidence:   "Last session error matched transient retryable failure: " + errMsg,
			RiskLevel:  RiskLow,
			Confidence: 93,
			SavedMins:  10,
			ExecSpec: ExecSpec{
				Tool:   "agent.resume",
				Target: ev.MachineID + "/" + ev.SessionID,
				Params: []ExecParam{{Key: "message", Value: "Continue from where you stopped."}},
			},
			ExpiresAt: &exp,
		})
	case "inbox.changed":
		var ev inboxChangedEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return struct{}{}, nil
		}
		if !ev.NeedsYou || ev.ItemID == "" || strings.TrimSpace(ev.Draft) == "" {
			return struct{}{}, nil
		}
		exp := now.Add(6 * time.Hour)
		_, _ = pr.Propose(ctx, ProposeInput{
			DedupeKey:     "inbox_reply:" + ev.ItemID,
			Category:      CategoryInboxReply,
			TriggerReason: "Prepared draft reply from " + nonEmpty(ev.Source, "Inbox"),
			Title:         "Send reply: " + truncateRunes(nonEmpty(ev.Title, ev.ItemID), 28),
			Subtitle:      truncateRunes(ev.Summary, 64),
			Actions: []string{
				"Send draft: " + truncateRunes(ev.Draft, 80),
			},
			Evidence:   "Inbox item flagged as Needs you with a ready draft.",
			RiskLevel:  RiskMedium,
			Confidence: 88,
			SavedMins:  6,
			ExecSpec: ExecSpec{
				Tool:   "inbox.reply",
				Target: ev.ItemID,
				SendID: "qp_send_" + ev.ItemID,
				Params: []ExecParam{{Key: "text", Value: ev.Draft}},
			},
			ExpiresAt: &exp,
		})
	}
	return struct{}{}, nil
}

// SeedSampleBatch inserts a deterministic set of synthetic proposals for onboarding/testing.
func (pr *Proposer) SeedSampleBatch(ctx context.Context) int {
	now := pr.now().UTC()
	exp := now.Add(12 * time.Hour)
	samples := []ProposeInput{
		{
			DedupeKey:     "sample:code_guard:deps",
			Category:      CategoryCodeGuard,
			TriggerReason: "Morning check · all CI checks passed",
			Title:         "Merge 3 dependency patch PRs",
			Subtitle:      "Patch security updates with green CI",
			Actions: []string{
				"Merge 3 patch-level dependency update PRs",
				"Delete merged branches and note them in daily recap",
			},
			Evidence:   "Lockfile-only patch updates; zero breaking changes detected.",
			RiskLevel:  RiskLow,
			Confidence: 96,
			SavedMins:  10,
			ExecSpec: ExecSpec{
				Tool:   "repo.merge_prs",
				Target: "example/repo",
				Params: []ExecParam{{Key: "label", Value: "dependencies"}},
			},
			ExpiresAt: &exp,
		},
		{
			DedupeKey:     "sample:calendar:sync",
			Category:      CategoryCalendar,
			TriggerReason: "Detected schedule conflict tomorrow at 10:00",
			Title:         "Move weekly sync to 14:30",
			Subtitle:      "All attendees are free in the 14:30 slot",
			Actions: []string{
				"Reschedule Weekly Sync from 10:00 to 14:30",
				"Send a short calendar update note to attendees",
			},
			Evidence:   "Checked attendee availability across 14:30-15:30.",
			RiskLevel:  RiskMedium,
			Confidence: 91,
			SavedMins:  15,
			ExecSpec: ExecSpec{
				Tool:   "calendar.reschedule",
				Target: "weekly-sync",
				SendID: "qp_cal_weekly_sync",
				Params: []ExecParam{{Key: "new_time", Value: "14:30"}},
			},
			ExpiresAt: &exp,
		},
		{
			DedupeKey:     "sample:focus:evening",
			Category:      CategoryFocus,
			TriggerReason: "Matches your evening deep-work routine",
			Title:         "Enable focus mode 21:00–23:00",
			Subtitle:      "Batch low-priority inbox pings until 23:00",
			Actions: []string{
				"Pause non-urgent notifications from 21:00 to 23:00",
				"Keep urgent calls enabled",
			},
			Evidence:   "Enabled manually on 4 of the last 7 evenings.",
			RiskLevel:  RiskMinimal,
			Confidence: 89,
			SavedMins:  20,
			ExecSpec: ExecSpec{
				Tool:   "focus.schedule",
				Target: "evening",
				Params: []ExecParam{{Key: "window", Value: "21:00-23:00"}},
			},
			ExpiresAt: &exp,
		},
	}
	added := 0
	for _, in := range samples {
		if _, err := pr.Propose(ctx, in); err == nil {
			added++
		}
	}
	return added
}

// StartDigestLoop periodically refreshes expiration state and emits a digest hook when enabled.
func (pr *Proposer) StartDigestLoop(ctx context.Context) {
	cfg := pr.store.Config()
	if !cfg.DigestEnabled {
		return
	}
	interval := time.Duration(cfg.DigestIntervalMinutes) * time.Minute
	if interval < 15*time.Minute {
		interval = 15 * time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _, _, _ = pr.store.Deck()
				if pr.onUpdate != nil {
					pr.onUpdate()
				}
			}
		}
	}()
}

func resumableTransientFailure(s *hubSession) (bool, string) {
	if s == nil || s.Starting || strings.EqualFold(s.State, "working") || strings.EqualFold(s.Status, "working") {
		return false, ""
	}
	errMsg := nonEmpty(s.TurnError, s.StartError)
	switch strings.ToLower(strings.TrimSpace(s.TurnErrorKind)) {
	case "transient", "no_output":
		return true, nonEmpty(errMsg, "Transient agent interruption ("+strings.ToLower(strings.TrimSpace(s.TurnErrorKind))+")")
	case "":
		if strings.EqualFold(s.Status, "interrupted") {
			return true, nonEmpty(errMsg, "Agent session was interrupted")
		}
		if looksTransientError(errMsg) {
			return true, errMsg
		}
		return false, ""
	default:
		// Explicit non-transient kinds (user, usage_limit, unrecoverable, stopped) do not auto-propose resume.
		return false, ""
	}
}

func looksTransientError(msg string) bool {
	s := strings.ToLower(msg)
	return strings.Contains(s, "503") || strings.Contains(s, "429") ||
		strings.Contains(s, "timeout") || strings.Contains(s, "temporarily unavailable")
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}
