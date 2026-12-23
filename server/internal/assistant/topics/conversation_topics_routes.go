package topics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	ErrUnavailable                         = errors.New("conversation topics require a current manager database")
	errConversationTopicsNotFound          = errors.New("conversation topic conversation not found")
	errConversationTopicsUnverifiedHandoff = errors.New("conversation topic handoff is not verified")
)

type conversationTopicStore interface {
	LogicalStore
	AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error)
	ApplyAssistantConversationTopicsAutomatic(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicBoardRow, []db.AssistantConversationTopicRow, ...string) (*db.AssistantConversationTopicSnapshot, error)
	ApplyAssistantConversationTopicUserAdd(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error)
	ApplyAssistantConversationTopicUserPatch(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error)
	MarkAssistantConversationTopicsStale(context.Context, db.AssistantConversationTopicKey, int64, time.Time) (*db.AssistantConversationTopicSnapshot, error)
}

type ConversationTopicResolved struct {
	Key     db.AssistantConversationTopicKey `json:"-"`
	Logical *db.LogicalConversation          `json:"-"`
	Store   conversationTopicStore           `json:"-"`
}

func (c *Component) resolveConversationTopics(ctx context.Context, machine, id string) (ConversationTopicResolved, error) {
	return c.resolveConversationTopicsMode(ctx, machine, id, false)
}

func (c *Component) resolveConversationTopicsEnsuringLogical(ctx context.Context, machine, id string) (ConversationTopicResolved, error) {
	return c.resolveConversationTopicsMode(ctx, machine, id, true)
}

func (s *Component) adoptConversationTopicsLogical(ctx context.Context, st conversationTopicStore, machine, id string) error {
	if !s.host.HistoryEligible(ctx, machine, id) {
		return errConversationTopicsNotFound
	}
	row, known := s.host.HistorySession(ctx, machine, id)
	sourceEngine := s.host.SourceExecutionIdentity(ctx, machine, row, known)
	var historyGen string
	if hs, ok := s.host.Store().(durablehistory.PageStore); ok {
		if h, err := hs.ConversationHistory(ctx, machine, id); err == nil && h != nil && h.History != "" {
			historyGen = h.History
		}
	}
	if historyGen == "" {
		var page durablehistory.Page
		if err := s.host.PhysicalHistoryCall(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": id, "limit": 1, "lazy_images": true}, &page); err != nil {
			return errors.Join(ErrUnavailable, err)
		}
		historyGen = page.History
	}
	if historyGen == "" {
		return errors.Join(ErrUnavailable, durablehistory.ErrGenerationUnavailable)
	}
	s.host.NoteSpace(ctx, machine, id, row, known)
	if err := st.AdoptConversationAliases(ctx, machine, id, randomHex(16), sourceEngine, historyGen, s.host.PhysicalAliases(machine)); err != nil {
		if errors.Is(err, db.ErrConversationDeleted) {
			return errConversationTopicsNotFound
		}
		if !errors.Is(err, db.ErrConversationEpoch) {
			return errors.Join(ErrUnavailable, err)
		}
	}
	s.host.LogicalChanged()
	return nil
}

func (s *Component) resolveConversationTopicsMode(ctx context.Context, machine, id string, ensureLogical bool) (ConversationTopicResolved, error) {
	st, ok := s.host.Store().(conversationTopicStore)
	if !ok || !validSessionID(id) {
		return ConversationTopicResolved{}, ErrUnavailable
	}
	c, err := s.ReadPhysicalLogicalConversation(ctx, st, machine, id)
	if err == nil && c == nil && ensureLogical {
		if err := s.adoptConversationTopicsLogical(ctx, st, machine, id); err != nil {
			return ConversationTopicResolved{}, err
		}
		// Recheck every alias, including after a concurrent adoption won the epoch.
		c, err = s.ReadPhysicalLogicalConversation(ctx, st, machine, id)
	}
	if errors.Is(err, db.ErrConversationDeleted) {
		return ConversationTopicResolved{}, errConversationTopicsNotFound
	}
	if err != nil {
		return ConversationTopicResolved{}, errors.Join(ErrUnavailable, err)
	}
	if c == nil {
		return ConversationTopicResolved{}, errConversationTopicsNotFound
	}
	space, known := s.host.LogicalConversationSpace(ctx, c)
	if !known {
		row, listed := s.host.HistorySession(ctx, c.MachineID, c.SessionID)
		if s.host.NoteSpace(ctx, c.MachineID, c.SessionID, row, listed) {
			space, known = s.host.LogicalConversationSpace(ctx, c)
		}
	}
	if !known {
		return ConversationTopicResolved{}, ErrUnavailable
	}
	key, err := conversationtopicsadapt.Key(c.MachineID, space, c.SessionID)
	if err != nil {
		return ConversationTopicResolved{}, err
	}
	return ConversationTopicResolved{Key: db.AssistantConversationTopicKey{MachineID: key.MachineID, Space: key.Space,
		LogicalConversationID: key.LogicalConversationID}, Logical: c, Store: st}, nil
}

func (c *Component) conversationTopicsFromRequest(ctx context.Context, id string) (ConversationTopicResolved, error) {
	return c.resolveConversationTopics(ctx, c.host.RequestMachine(ctx, id), id)
}

func (c *Component) conversationTopicsFromRequestEnsuringLogical(ctx context.Context, id string) (ConversationTopicResolved, error) {
	return c.resolveConversationTopicsEnsuringLogical(ctx, c.host.RequestMachine(ctx, id), id)
}

func (c *Component) conversationTopicsEmptyRead(ctx context.Context, machine, id string) assistantwire.ConversationTopicsRead {
	lang := c.host.Lang(ctx)
	return assistantwire.ConversationTopicsRead{
		Capability: assistantwire.ConversationTopicsAvailable,
		Labels:     conversationTopicLabels(lang),
		Board: &assistantwire.ConversationTopicBoard{
			LogicalConversationID: wireids.ConversationID(id),
			Persistent:            c.host.Persistent(ctx, machine, id),
			Freshness:             "unknown",
			Topics:                []assistantwire.ConversationTopic{},
		},
	}
}

func conversationTopicLabels(lang i18n.Lang) assistantwire.ConversationTopicLabels {
	text := func(key string) assistantwire.ConversationTopicLabel {
		return assistantwire.ConversationTopicLabel(i18n.T(lang, "assistant-conversation_topics."+key))
	}
	return assistantwire.ConversationTopicLabels{
		NeedsAction: text("needs_action"), HandedOff: text("handed_off"), Resolved: text("resolved"),
		Fresh: text("fresh"), Stale: text("stale"), Incomplete: text("incomplete"), Error: text("error"),
		Unknown: text("unknown"), Unavailable: text("unavailable"), PendingDelivery: text("pending_delivery"),
	}
}

func conversationTopicUnavailableRead(lang i18n.Lang) assistantwire.ConversationTopicsRead {
	return assistantwire.ConversationTopicsRead{Capability: assistantwire.ConversationTopicsUnavailable, Labels: conversationTopicLabels(lang)}
}

func (c *Component) conversationTopicSource(ctx context.Context, resolved ConversationTopicResolved, itemID string) (string, assistantwire.ConversationTopicSourceState) {
	if itemID == "" {
		return "", assistantwire.ConversationTopicSourceUnknown
	}
	raw, err := c.host.LogicalFullItem(ctx, resolved.Logical, "session.item", durablehistory.Params{SessionID: resolved.Logical.SessionID, ItemID: itemID, LazyImages: true})
	if err != nil {
		var callErr *rpc.Error
		if errors.As(err, &callErr) && callErr.Message == i18n.T(i18n.From(ctx), "assistant-conversation_segments.private_segment") {
			return "", assistantwire.ConversationTopicSourceMissing
		}
		return "", assistantwire.ConversationTopicSourceUnknown
	}
	var item proto.Item
	if json.Unmarshal(raw, &item) != nil || item.ID != itemID {
		return "", assistantwire.ConversationTopicSourceMissing
	}
	return deeplink.At(c.host.ConversationLink(resolved.Logical.SessionID, resolved.Logical.MachineID), itemID), assistantwire.ConversationTopicSourceAvailable
}

func (c *Component) conversationTopicsRead(ctx context.Context, resolved ConversationTopicResolved, snapshot *db.AssistantConversationTopicSnapshot) assistantwire.ConversationTopicsRead {
	lang := c.host.Lang(ctx)
	out := assistantwire.ConversationTopicsRead{Capability: assistantwire.ConversationTopicsAvailable, Labels: conversationTopicLabels(lang)}
	board := &assistantwire.ConversationTopicBoard{
		LogicalConversationID: wireids.ConversationID(resolved.Key.LogicalConversationID),
		Persistent:            c.host.Persistent(ctx, resolved.Logical.MachineID, resolved.Logical.SessionID),
		Freshness:             "unknown", Topics: []assistantwire.ConversationTopic{},
	}
	out.Board = board
	if snapshot == nil {
		return out
	}
	board.Goal = snapshot.Board.Goal
	board.Version = snapshot.Board.Version
	board.CoveredThroughItemID = assistantwire.ConversationItemID(snapshot.Board.CoveredThroughItemID)
	board.Freshness = snapshot.Board.Freshness
	board.LastError = assistantwire.ConversationTopicFailure(snapshot.Board.LastError)
	board.UpdatedAt = snapshot.Board.UpdatedAt
	todos := c.host.TodoViews(ctx, snapshot.Topics)
	for _, row := range snapshot.Topics {
		if row.DeletedAt != nil {
			continue
		}
		path, sourceState := c.conversationTopicSource(ctx, resolved, string(row.SourceItemID))
		topic := assistantwire.ConversationTopic{
			ID: assistantwire.ConversationTopicID(row.ID), Title: row.Title, Status: assistantwire.ConversationTopicStatus(row.Status), Resolution: row.Resolution,
			TodoID: wireids.TodoID(row.TodoID), TargetConversationID: wireids.ConversationID(row.TargetConversationID),
			SourceItemID: assistantwire.ConversationItemID(row.SourceItemID), SourcePath: path,
			SourceState: sourceState, UserOverride: row.UserOverride, UpdatedAt: row.UpdatedAt,
		}
		if row.TodoID != "" {
			view := todos[row.TodoID]
			topic.Todo = &view
		}
		switch row.Status {
		case "needs_action":
			board.Counts.NeedsAction++
		case "handed_off":
			board.Counts.HandedOff++
		case "resolved":
			board.Counts.Resolved++
		}
		board.Counts.Total++
		board.Topics = append(board.Topics, topic)
	}
	return out
}

func conversationTopicUser(record conversationtopicsadapt.Record, proof string) (conversationtopicsadapt.Record, error) {
	verified := proof == "todo" && record.TodoID != "" || proof == "delivered" && record.TargetConversationID != ""
	if record.Status == "handed_off" && !verified {
		return conversationtopicsadapt.Record{}, errConversationTopicsUnverifiedHandoff
	}
	return conversationtopicsadapt.User(record, proof)
}

func WriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrAssistantConversationTopicVersion):
		apierr.WriteCode(w, http.StatusConflict, "conversation_topics_conflict", i18n.Err("assistant-conversation_topics.version_conflict"))
	case errors.Is(err, db.ErrAssistantConversationTopicLimit):
		apierr.WriteCode(w, http.StatusConflict, "conversation_topics_limit", i18n.Err("assistant-conversation_topics.too_many"))
	case errors.Is(err, db.ErrAssistantConversationTopicNotFound), errors.Is(err, errConversationTopicsNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "conversation_topics_not_found", i18n.Err("assistant-conversation_topics.not_found"))
	case errors.Is(err, ErrUnavailable):
		apierr.WriteCode(w, http.StatusServiceUnavailable, "conversation_topics_unavailable", i18n.Err("assistant-conversation_topics.unavailable"))
	case errors.Is(err, errConversationTopicsUnverifiedHandoff):
		apierr.WriteCode(w, http.StatusBadRequest, "conversation_topics_unverified_handoff", i18n.Err("assistant-conversation_topics.unverified_handoff"))
	default:
		apierr.WriteCode(w, http.StatusBadRequest, "conversation_topics_invalid", i18n.Err("assistant-conversation_topics.invalid"))
	}
}

func (c *Component) Routes() {
	c.tensionBriefRoutes()
	c.host.Handle("GET /api/v1/assistant/conversations/{id}/topics", func(w http.ResponseWriter, r *http.Request) {
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		id := r.PathValue("id")
		resolved, err := c.conversationTopicsFromRequest(ctx, id)
		if errors.Is(err, errConversationTopicsNotFound) {
			machine := c.host.RequestMachine(ctx, id)
			if validSessionID(id) && c.host.HistoryEligible(ctx, machine, id) {
				apierr.WriteJSON(w, c.conversationTopicsEmptyRead(ctx, machine, id))
				return
			}
		}
		if errors.Is(err, ErrUnavailable) {
			apierr.WriteJSON(w, conversationTopicUnavailableRead(c.host.Lang(ctx)))
			return
		}
		if err != nil {
			WriteError(w, err)
			return
		}
		snapshot, err := resolved.Store.AssistantConversationTopics(ctx, resolved.Key)
		if err != nil {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "conversation_topics_unavailable", i18n.Err("assistant-conversation_topics.unavailable"))
			return
		}
		apierr.WriteJSON(w, c.conversationTopicsRead(ctx, resolved, snapshot))
	})
	c.host.Handle("POST /api/v1/assistant/conversations/{id}/topics/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		resolved, err := c.conversationTopicsFromRequestEnsuringLogical(ctx, r.PathValue("id"))
		if err != nil {
			c.host.Logf("conversation topics: refresh resolve failed for %s: %v", textfmt.Short(r.PathValue("id")), err)
			WriteError(w, err)
			return
		}
		c.refreshConversationTopics(resolved)
		w.WriteHeader(http.StatusAccepted)
	})
	c.host.Handle("POST /api/v1/assistant/conversations/{id}/topics/items", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		resolved, err := c.conversationTopicsFromRequestEnsuringLogical(ctx, r.PathValue("id"))
		if err != nil {
			WriteError(w, err)
			return
		}
		var in assistantwire.ConversationTopicAddInput
		if err := reqbody.Decode(w, r, &in, 1<<16); err != nil || in.ExpectedVersion < 0 || in.ExpectedVersion > 0 && conversationtopicsadapt.CheckVersion(in.ExpectedVersion) != nil {
			WriteError(w, errors.New("invalid topic add input"))
			return
		}
		if in.Status == "" {
			in.Status = "needs_action"
		}
		if in.ID == "" {
			in.ID = assistantwire.ConversationTopicID("topic_" + randomHex(8))
		}
		now := time.Now().UTC()
		topic := db.AssistantConversationTopicRow{LogicalConversationID: resolved.Key.LogicalConversationID,
			ID: string(in.ID), Title: in.Title, Status: string(in.Status), Resolution: in.Resolution, TodoID: string(in.TodoID),
			TargetConversationID: string(in.TargetConversationID), SourceItemID: string(in.SourceItemID), UserOverride: true, UpdatedAt: now}
		if topic.TargetConversationID != "" {
			topic.TargetConversationID = c.normalizeConversationTopicTarget(ctx, resolved, topic.TargetConversationID, topic.SourceItemID, nil)
		}
		proof, err := c.conversationTopicProof(ctx, resolved, nil, topic)
		var normalized conversationtopicsadapt.Record
		if err == nil {
			normalized, err = conversationTopicUser(conversationTopicRecord(topic), proof)
		}
		if err != nil {
			WriteError(w, err)
			return
		}
		topic = conversationTopicStoredRow(normalized)
		snapshot, err := resolved.Store.ApplyAssistantConversationTopicUserAdd(ctx, resolved.Key, in.ExpectedVersion, topic)
		if err != nil {
			WriteError(w, err)
			return
		}
		c.conversationTopicsChanged(resolved.Key, snapshot.Board.Version)
		apierr.WriteJSON(w, c.conversationTopicsRead(ctx, resolved, snapshot))
	})
	c.host.Handle("PATCH /api/v1/assistant/conversations/{id}/topics/items/{item_id}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		resolved, err := c.conversationTopicsFromRequest(ctx, r.PathValue("id"))
		if err != nil {
			WriteError(w, err)
			return
		}
		var in assistantwire.ConversationTopicPatchInput
		if err := reqbody.Decode(w, r, &in, 1<<16); err != nil || conversationtopicsadapt.CheckVersion(in.ExpectedVersion) != nil {
			WriteError(w, errors.New("invalid topic patch input"))
			return
		}
		current, err := resolved.Store.AssistantConversationTopics(ctx, resolved.Key)
		if err != nil {
			WriteError(w, errors.Join(ErrUnavailable, err))
			return
		}
		if current == nil {
			WriteError(w, db.ErrAssistantConversationTopicNotFound)
			return
		}
		var topic db.AssistantConversationTopicRow
		found := false
		for _, row := range current.Topics {
			if row.ID == r.PathValue("item_id") {
				topic, found = row, true
				break
			}
		}
		if !found {
			WriteError(w, db.ErrAssistantConversationTopicNotFound)
			return
		}
		if in.Title != nil {
			topic.Title = *in.Title
		}
		if in.Status != nil {
			topic.Status = *in.Status
		}
		if in.Resolution != nil {
			topic.Resolution = *in.Resolution
		}
		if in.TodoID != nil {
			topic.TodoID = string(*in.TodoID)
		}
		if in.TargetConversationID != nil {
			topic.TargetConversationID = string(*in.TargetConversationID)
		}
		if in.SourceItemID != nil {
			topic.SourceItemID = string(*in.SourceItemID)
		}
		now := time.Now().UTC()
		switch in.Deleted {
		case assistantwire.ConversationTopicDeletionUnchanged:
		case assistantwire.ConversationTopicDeletionDelete:
			topic.DeletedAt = &now
		case assistantwire.ConversationTopicDeletionRestore:
			topic.DeletedAt = nil
		default:
			WriteError(w, errors.New("invalid topic deletion"))
			return
		}
		topic.UpdatedAt = now
		if topic.TargetConversationID != "" {
			topic.TargetConversationID = c.normalizeConversationTopicTarget(ctx, resolved, topic.TargetConversationID, topic.SourceItemID, nil)
		}
		proof, err := c.conversationTopicProof(ctx, resolved, current, topic)
		var normalized conversationtopicsadapt.Record
		if err == nil {
			normalized, err = conversationTopicUser(conversationTopicRecord(topic), proof)
		}
		if err != nil {
			WriteError(w, err)
			return
		}
		topic = conversationTopicStoredRow(normalized)
		snapshot, err := resolved.Store.ApplyAssistantConversationTopicUserPatch(ctx, resolved.Key, in.ExpectedVersion, topic)
		if err != nil {
			WriteError(w, err)
			return
		}
		c.conversationTopicsClearBackoff(resolved.Key)
		c.conversationTopicsChanged(resolved.Key, snapshot.Board.Version)
		c.conversationTopicsDirty(resolved.Key)
		c.forwardResolvedTopic(ctx, resolved, topic, in.Resolution, requestrole.OwnFullDevice(r))
		apierr.WriteJSON(w, c.conversationTopicsRead(ctx, resolved, snapshot))
	})
}

type conversationTopicNotifications struct {
	mu      sync.Mutex
	pending map[string]assistantwire.ConversationTopicsEvent
}

// conversationTopicsChanged persists first and coalesces only the invalidation, like the other conversation views.
func (c *Component) conversationTopicsChanged(key db.AssistantConversationTopicKey, version int64) {
	b := &c.conversationTopicEvents
	b.mu.Lock()
	if b.pending == nil {
		b.pending = map[string]assistantwire.ConversationTopicsEvent{}
	}
	id := key.LogicalConversationID
	old, exists := b.pending[id]
	if !exists || old.Version < version {
		b.pending[id] = assistantwire.ConversationTopicsEvent{Conversation: wireids.ConversationID(id), Type: assistantwire.ConversationTopicsChanged, Version: version}
	}
	if exists {
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	time.AfterFunc(time.Second, func() {
		b.mu.Lock()
		latest := b.pending[id]
		delete(b.pending, id)
		b.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.host.ConversationEvent(ctx, id, assistantwire.ConversationTopicsEvent{
			Conversation: latest.Conversation, Type: assistantwire.ConversationTopicsChanged, Version: latest.Version,
		})
	})
}

func (c *Component) ItemsChanged(machine string, raw json.RawMessage) {
	var in struct {
		SessionID string `json:"session_id"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.SessionID) == "" || !c.host.HistoryEligible(ctx, machine, in.SessionID) {
		return
	}
	resolved, err := c.resolveConversationTopics(ctx, machine, in.SessionID)
	if err != nil {
		if !errors.Is(err, errConversationTopicsNotFound) {
			c.host.Logf("conversation topics: items invalidation resolve failed for %s on %s: %v", textfmt.Short(in.SessionID), textfmt.Short(machine), err)
		}
		return
	}
	snapshot, err := resolved.Store.AssistantConversationTopics(ctx, resolved.Key)
	if err != nil {
		return
	}
	if snapshot != nil && snapshot.Board.Freshness == "error" &&
		snapshot.Board.LastError == string(assistantwire.ConversationTopicReconcileFailed) &&
		conversationTopicsAllUserOverridesAtLimit(snapshot.Topics) {
		return
	}
	c.applyConversationTopicsItemsSnapshot(ctx, resolved, snapshot)
}

// applyConversationTopicsItemsSnapshot marks a board with content stale after an item notification. A failed cold
// start keeps its error visible. The worker compares the history watermark before retrying a failed model pass.
func (c *Component) applyConversationTopicsItemsSnapshot(ctx context.Context, resolved ConversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) {
	coldStart := conversationTopicsEmptyFailedBoard(snapshot)
	c.conversationTopicsItemsArrived(resolved.Key, coldStart)
	if coldStart || snapshot == nil || (snapshot.Board.Freshness == "stale" && snapshot.Board.LastError == "") {
		return
	}
	updated, err := resolved.Store.MarkAssistantConversationTopicsStale(ctx, resolved.Key, snapshot.Board.Version, time.Now().UTC())
	if err == nil && updated != nil && updated.Board.Version != snapshot.Board.Version {
		c.conversationTopicsChanged(resolved.Key, updated.Board.Version)
	}
}

// conversationTopicsEmptyFailedBoard reports a board that never produced substantive content: an error board with no
// goal, no covered sequence and no live (non-tombstoned) topics. Such a row is the empty failure the #22454 fix keeps
// in the error state instead of promoting it to a stale empty board.
func conversationTopicsEmptyFailedBoard(snapshot *db.AssistantConversationTopicSnapshot) bool {
	if snapshot == nil || snapshot.Board.Freshness != "error" || snapshot.Board.CoveredThroughSeq != 0 {
		return false
	}
	if strings.TrimSpace(snapshot.Board.Goal) != "" {
		return false
	}
	for _, topic := range snapshot.Topics {
		if topic.DeletedAt == nil {
			return false
		}
	}
	return true
}
