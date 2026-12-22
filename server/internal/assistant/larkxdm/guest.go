package larkxdm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	sessionsKey     = "assistant.larkx_dm_sessions"
	stateAsked      = "asked"
	stateReview     = "review"
	stateSent       = "sent"
	stateDeclined   = "declined"
	stateExpired    = "expired"
	sessionKeep     = 7 * 24 * time.Hour
	decisionTimeout = 24 * time.Hour
)

// record is one sender+chat conversation. Draft and question are stored only for a pending owner decision;
// terminal records keep metadata and hashes, not the message body.
type record struct {
	Key           string `json:"key"`
	ChatID        string `json:"chat_id"`
	SenderID      string `json:"sender_id"`
	MachineID     string `json:"machine_id"`
	SessionID     string `json:"session_id"`
	RequestID     string `json:"request_id"`
	State         string `json:"state"`
	Started       bool   `json:"started,omitempty"`
	Answering     bool   `json:"-"`
	Mode          string `json:"mode"`
	Review        string `json:"review,omitempty"`
	OnReviewError string `json:"on_review_error,omitempty"`
	// OwnerBoundary is the resolved owner answer boundary for this request (per-visitor rules win over the global
	// note); it is passed to the review model as data and can only relax business-boundary judgments.
	OwnerBoundary string `json:"owner_boundary,omitempty"`
	ReviewPrompt  string `json:"review_prompt,omitempty"`
	GuestPrompt   string `json:"guest_prompt,omitempty"`
	HoldNotice    string `json:"hold_notice,omitempty"`
	// HoldNoticeSent records that the one-time visitor placeholder for this request was durably sent.
	HoldNoticeSent bool      `json:"hold_notice_sent,omitempty"`
	ReadOnly       bool      `json:"readonly_tools,omitempty"`
	FullSession    bool      `json:"full_session,omitempty"`
	VisitorRules   string    `json:"visitor_rules,omitempty"`
	Revision       string    `json:"revision,omitempty"`
	DecisionID     string    `json:"decision_id,omitempty"`
	Question       string    `json:"question,omitempty"`
	Draft          string    `json:"draft,omitempty"`
	DraftHash      string    `json:"draft_hash,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	At             time.Time `json:"at"`
	ExpiresAt      time.Time `json:"expires_at,omitempty"`

	// Workspace research binding and per-request budgets (native guest backend).
	WorkspaceRevision    string `json:"workspace_revision,omitempty"`
	WorkspaceCalls       int    `json:"workspace_calls,omitempty"`
	WorkspaceBytes       int    `json:"workspace_bytes,omitempty"`
	WorkspaceReading     bool   `json:"-"`
	WorkspaceFailures    int    `json:"workspace_failures,omitempty"`
	WorkspaceStopPending bool   `json:"workspace_stop_pending,omitempty"`
}

type larkxDMBook struct {
	mu      sync.Mutex
	loaded  bool
	records map[string]*record
}

func (b *larkxDMBook) load(ctx context.Context, h Host) error {
	if b.loaded {
		return nil
	}
	st := h.Store()
	if st == nil {
		return errors.New("larkx dm sessions require the manager store")
	}
	var raw map[string]*record
	if _, err := st.Setting(ctx, sessionsKey, &raw); err != nil {
		return err
	}
	if raw == nil {
		raw = map[string]*record{}
	}
	b.records, b.loaded = raw, true
	return nil
}

func (b *larkxDMBook) save(ctx context.Context, h Host) error {
	st := h.Store()
	if st == nil {
		return errors.New("larkx dm sessions require the manager store")
	}
	cutoff := time.Now().Add(-sessionKeep)
	for key, rec := range b.records {
		if rec != nil && !rec.At.IsZero() && rec.At.Before(cutoff) {
			delete(b.records, key)
		}
	}
	return st.PutSetting(context.WithoutCancel(ctx), sessionsKey, b.records)
}

func key(sender, chat string) string { return sender + "/" + chat }

func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// Start accepts one manager-admitted request. It starts or resumes only the visitor's own session and returns after
// the message is queued; the reply tool performs delivery later.
func (s *Service) Start(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) error {
	h := s.host
	requestID, chatID, senderID := string(turn.RequestID), string(turn.ChatID), string(turn.SenderID)
	k := key(senderID, chatID)
	b := s.larkxDMBook()
	b.mu.Lock()
	if err := b.load(ctx, h); err != nil {
		b.mu.Unlock()
		return err
	}
	rec := b.records[k]
	if rec != nil && rec.RequestID == requestID && rec.Started && (rec.State == stateAsked || rec.State == stateSent) {
		b.mu.Unlock()
		return nil
	}
	machine := h.MachineID(ctx)
	idleHours := turn.IdleHours
	if idleHours <= 0 {
		idleHours = 24
	}
	// Explicit workspace research grants keep their isolated research guest path even when FullSession is on.
	fullSession := turn.FullSession && turn.WorkspaceRevision == ""
	checkSession := ""
	if rec != nil && rec.SessionID != "" && rec.MachineID != "" {
		busy := rec.State == stateAsked && requestID != rec.RequestID && time.Since(rec.At) < 10*time.Minute
		reviewDup := rec.State == stateReview && time.Now().Before(rec.ExpiresAt) && rec.RequestID == requestID
		if !reviewDup && (busy || !needsFreshRecord(rec, machine, idleHours, turn, fullSession)) {
			checkSession = rec.SessionID
		}
	}
	reusable := true
	if checkSession != "" {
		b.mu.Unlock()
		reusable = h.SessionReusable(ctx, machine, checkSession)
		b.mu.Lock()
		rec = b.records[k]
		if rec != nil && rec.RequestID == requestID && rec.Started && (rec.State == stateAsked || rec.State == stateSent) {
			b.mu.Unlock()
			return nil
		}
	}
	sessionGone := checkSession != "" && !reusable && rec != nil && rec.SessionID == checkSession
	if !sessionGone && rec != nil && rec.State == stateAsked && requestID != rec.RequestID && time.Since(rec.At) < 10*time.Minute {
		b.mu.Unlock()
		return &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the previous question is still being answered"}
	}
	var supersededDecision, supersededRequest string
	if rec != nil && rec.State == stateReview && time.Now().Before(rec.ExpiresAt) {
		if rec.RequestID == requestID {
			b.mu.Unlock()
			return nil
		}
		supersededDecision, supersededRequest = rec.DecisionID, rec.RequestID
	}
	if sessionGone || needsFreshRecord(rec, machine, idleHours, turn, fullSession) {
		// Changing between isolated guest, read-only tier, workspace grant, and full Persona session,
		// or finding the bound session archived, deleted, or missing on the machine, starts fresh.
		rec = &record{Key: k, ChatID: chatID, SenderID: senderID, SessionID: s.nextSessionID()}
		b.records[k] = rec
	}
	isNew := rec.SessionID == "" || rec.MachineID == ""
	// A per-visitor rule text wins over the global owner note; empty means fall back to the global note.
	ownerNote := strings.TrimSpace(turn.OwnerNote)
	if rules := strings.TrimSpace(turn.VisitorRules); rules != "" {
		ownerNote = rules
	}
	rec.RequestID, rec.State, rec.Mode = requestID, stateAsked, turn.Mode
	rec.Started = false
	// Ownership moved to this request: any in-flight ReplyCall for the previous request must not keep the delivery
	// lock (its deferred clear matches the old RequestID and will not touch this record).
	rec.Answering = false
	rec.Review, rec.OnReviewError = turn.Review, turn.OnReviewError
	rec.OwnerBoundary = clipRunes(ownerNote, 4000)
	rec.ReviewPrompt = clipRunes(strings.TrimSpace(turn.ReviewPrompt), 4000)
	rec.GuestPrompt = clipRunes(strings.TrimSpace(turn.GuestPrompt), 4000)
	rec.HoldNotice = clipRunes(strings.TrimSpace(turn.HoldNotice), 500)
	rec.HoldNoticeSent = false
	rec.ReadOnly = turn.ReadOnlyTools
	rec.FullSession = fullSession
	rec.VisitorRules = strings.TrimSpace(turn.VisitorRules)
	rec.WorkspaceRevision = turn.WorkspaceRevision
	rec.WorkspaceFailures = 0
	rec.WorkspaceCalls, rec.WorkspaceBytes = 0, 0
	rec.WorkspaceStopPending = false
	if rec.WorkspaceRevision != "" && rec.Mode != "shadow" {
		rec.Mode = "all_confirm"
		if turn.WorkspaceAutoSend {
			rec.Mode = "auto"
		}
	}
	rec.At, rec.ExpiresAt = time.Now().UTC(), turn.ExpiresAt
	rec.Question, rec.Draft, rec.DecisionID, rec.DraftHash, rec.Reason = turn.Question, "", "", "", ""
	if err := b.save(ctx, h); err != nil {
		b.mu.Unlock()
		return err
	}
	session := rec.SessionID
	rec.MachineID = machine
	b.mu.Unlock()
	if supersededRequest != "" {
		s.supersedeDecision(ctx, supersededDecision, supersededRequest, turn, session)
	}

	// ownerNote was resolved above and stored on the record; the prompt render uses the same value.
	empty := emptyQuestion(turn.Question)
	emptyBody := ""
	if empty {
		// The empty trigger is often the fixed Chinese /agent or /ask sentence, so a script heuristic on the
		// question would mislabel it as zh-Hans. This owner-visible placeholder follows the owner/bot locale.
		emptyBody = i18n.T(h.Lang(ctx), "assistant-feishu.larkx_dm_empty_question_body")
	}
	var prompt string
	var err error
	if fullSession {
		prompt = prompts.RenderLarkxDMFullTurn(prompts.LarkxDMFullTurn{Owner: h.Owner(ctx),
			Language: answerlang.Of(h.Locale(ctx)), Max: turn.MaxAnswer, RequestID: requestID,
			Question: turn.Question, Empty: empty, EmptyBody: emptyBody, OwnerNote: ownerNote,
			Continuing: !isNew, CustomPrompt: rec.GuestPrompt})
	} else {
		ref, refErr := s.loadReference(ctx, turn)
		if refErr != nil {
			h.Audit(ctx, "context_refused", "selected_source_unavailable", turn, session)
			return refErr
		}
		prompt = prompts.RenderLarkxDMGuestTurn(prompts.LarkxDMGuestTurn{Owner: h.Owner(ctx),
			Language: answerlang.Of(h.Locale(ctx)), Max: turn.MaxAnswer, Sender: "visitor", RequestID: requestID,
			Question: turn.Question, Empty: empty, EmptyBody: emptyBody, Projects: ref.projects,
			Memories: ref.memories, Published: ref.published, OwnerNote: ownerNote,
			Continuing: !isNew, CustomPrompt: rec.GuestPrompt,
			ReadOnlyTools: turn.ReadOnlyTools, ReadOnlyToolNames: ReadOnlyToolNames,
			Workspace: turn.WorkspaceRevision != "", WorkspaceTools: turn.WorkspaceTools})
	}
	actualSession := session
	if isNew {
		var tools []string
		var purpose string
		if fullSession {
			purpose = models.PurposeLarkxGuest
		} else {
			tools = StartToolNames(turn.ReadOnlyTools, turn.WorkspaceTools)
			if len(tools) > 1 || turn.WorkspaceRevision != "" || turn.ReadOnlyTools {
				purpose = models.PurposeLarkxGuest
			}
		}
		actualSession, err = h.StartGuest(ctx, machine, session, k, prompt, tools, purpose, fullSession)
	} else {
		err = h.SendOnce(ctx, machine, session, prompt, "larkxdm:"+requestID)
	}
	if err != nil {
		b.mu.Lock()
		if current := b.records[k]; current == rec && current.RequestID == requestID && current.State == stateAsked {
			current.State, current.Reason = "failed", "start_or_send_failed"
			// Only unbind a fresh session that never started; an existing bound session may still be live
			// (for example, SendOnce timed out during a pre-input auto-compact and later delivered the turn).
			// Keeping MachineID lets HasFullSession and ReplyCallBySession stay valid and lets the next Start
			// check SessionReusable before deciding whether to reuse or rebind.
			if isNew {
				current.MachineID = ""
			}
			_ = b.save(ctx, h)
		}
		b.mu.Unlock()
		return err
	}
	if actualSession != "" {
		session = actualSession
	}
	b.mu.Lock()
	if current := b.records[k]; current != nil && current.RequestID == requestID {
		current.SessionID = session
		current.Started = true
		_ = b.save(ctx, h)
	}
	b.mu.Unlock()
	h.Audit(ctx, "triggered", "", turn, session)
	return nil
}

func needsFreshRecord(rec *record, machine string, idleHours int, turn assistantwire.LarkxDMGuestTurn, fullSession bool) bool {
	return rec == nil || rec.SessionID == "" || rec.MachineID == "" || time.Since(rec.At) > time.Duration(idleHours)*time.Hour ||
		(rec.MachineID != "" && machine != "" && rec.MachineID != machine) ||
		turn.WorkspaceRevision != "" || rec.WorkspaceRevision != "" ||
		turn.ReadOnlyTools != rec.ReadOnly || fullSession != rec.FullSession
}

// HasFullSession reports whether session is an active opt-in full Persona conversation for a private-DM visitor.
func (s *Service) HasFullSession(ctx context.Context, session string) bool {
	full, _ := s.FullSession(ctx, session)
	return full
}

// FullSession is HasFullSession, and the error when the book cannot be read: a caller keeping the owner's data from a
// visitor takes the session for one then. Without a store there is no book, and no full session.
func (s *Service) FullSession(ctx context.Context, session string) (bool, error) {
	if session == "" || s.host == nil || s.host.Store() == nil {
		return false, nil
	}
	b := s.larkxDMBook()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil {
		return false, err
	}
	for _, rec := range b.records {
		if rec != nil && rec.FullSession && rec.SessionID == session {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) supersedeDecision(ctx context.Context, decisionID, oldRequest string, turn assistantwire.LarkxDMGuestTurn, session string) {
	if decisionID != "" {
		if err := s.host.WithdrawDecision(ctx, decisionID); err != nil {
			s.host.Logf("larkx dm: withdraw superseded decision %s: %v", decisionID, err)
		}
	}
	old := turn
	old.RequestID = assistantwire.LarkxDMRequestID(oldRequest)
	s.host.Audit(ctx, "review_superseded", "new_question", old, session)
}

var emptyRequest = lazyre.New(`^（只发了 \S+：看上面的上下文和引用的消息，判断要做什么。）$`) // i18n-ignore: matches larkx's empty-request text

func emptyQuestion(q string) bool {
	q = strings.TrimSpace(q)
	return q == "" || emptyRequest.MatchString(q)
}

// Tools returns the complete tool list for this guest kind. It is not a connector write tool and can never be offered
// to an ordinary conversation.
func Tools() []proto.Tool {
	return []proto.Tool{{Name: ReplyTool, Description: "Send the one final answer to the waiting private-chat visitor. Pass the current request_id from the visitor request exactly. The hub reviews the answer before delivery.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"request_id":{"type":"string"},"text":{"type":"string"}},"required":["request_id","text"]}`)}}
}

func auditTurn(requestID, chatID, senderID string) assistantwire.LarkxDMGuestTurn {
	return assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(requestID),
		ChatID: assistantwire.LarkxDMRequestChatID(chatID), SenderID: assistantwire.LarkxDMSenderID(senderID)}
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
