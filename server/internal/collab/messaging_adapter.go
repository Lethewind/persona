package collab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MessagingAdapterOption configures a MessagingAdapter.
type MessagingAdapterOption func(*MessagingAdapter)

// WithOwnerParticipant configures the default human owner identity used by GET /me, Mine flags, unread counts, and
// outgoing sends in the Messages tab collab source.
func WithOwnerParticipant(id collabwire.ParticipantID, name string) MessagingAdapterOption {
	return func(a *MessagingAdapter) {
		if id != "" {
			a.ownerID = id
		}
		if name != "" {
			a.ownerName = name
		}
	}
}

// MessagingAdapter projects virtual collaboration Groups into Persona's first-class Messages tab (#18109,
// contributes.messaging source "collab") using sdk/go/ext and schema/extension/messaging.schema.json wire contracts.
type MessagingAdapter struct {
	engine    *Engine
	ownerID   collabwire.ParticipantID
	ownerName string
}

// Verify compile-time conformance to sdk/go/ext messaging interfaces (#18109).
var (
	_ ext.MessagingProvider         = (*MessagingAdapter)(nil)
	_ ext.MessagingIdentityProvider = (*MessagingAdapter)(nil)
	_ ext.MessagingSender           = (*MessagingAdapter)(nil)
	_ ext.MessagingReadReporter     = (*MessagingAdapter)(nil)
	_ ext.MessagingPinnedProvider   = (*MessagingAdapter)(nil)
)

// NewMessagingAdapter creates a first-party "collab" messaging source adapter over engine.
func NewMessagingAdapter(engine *Engine, opts ...MessagingAdapterOption) *MessagingAdapter {
	a := &MessagingAdapter{
		engine:    engine,
		ownerID:   "owner",
		ownerName: "Owner",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

// CollabMessagingItem returns the contributes.messaging manifest item for the first-party "collab" source. The single
// definition lives in collabport so the manager's source listing and this package's golden test share it.
func CollabMessagingItem() wire.MessagingItem {
	return collabport.CollabMessagingItem()
}

// Status implements ext.MessagingProvider (GET /api/v1/messaging/collab/status).
func (a *MessagingAdapter) Status(_ context.Context, _ string) (wire.MessagingStatus, error) {
	return wire.MessagingStatus{
		Configured: true,
		Connected:  true,
		SignedIn:   true,
		Name:       collabwire.MessagingSourceName,
	}, nil
}

// Me implements ext.MessagingIdentityProvider (GET /api/v1/messaging/collab/me).
func (a *MessagingAdapter) Me(_ context.Context, account string) (wire.MessagingMe, error) {
	acc := account
	if acc == "" {
		acc = collabwire.MessagingSourceID
	}
	return wire.MessagingMe{
		Account: acc,
		UserID:  string(a.ownerID),
		Name:    a.ownerName,
	}, nil
}

// Conversations implements ext.MessagingProvider (GET /api/v1/messaging/collab/conversations).
func (a *MessagingAdapter) Conversations(ctx context.Context, req ext.MessagingConversationsRequest) (wire.MessagingConversationPage, error) {
	groups, err := a.visibleGroups(ctx, false)
	if err != nil {
		return wire.MessagingConversationPage{}, err
	}
	limit := req.Limit
	if limit <= 0 || limit > 100 {
		limit = 60
	}
	startIdx := 0
	if req.Cursor != "" {
		for i, g := range groups {
			if string(g.ID) == req.Cursor {
				startIdx = i + 1
				break
			}
		}
	}
	if startIdx > len(groups) {
		startIdx = len(groups)
	}
	endIdx := min(len(groups), startIdx+limit)
	slice := groups[startIdx:endIdx]

	convs := make([]wire.MessagingConversation, 0, len(slice))
	for _, g := range slice {
		conv, err := a.projectConversation(ctx, g)
		if err != nil {
			return wire.MessagingConversationPage{}, err
		}
		convs = append(convs, conv)
	}
	var nextCursor string
	if endIdx < len(groups) && len(slice) > 0 {
		nextCursor = string(slice[len(slice)-1].ID)
	}
	return wire.MessagingConversationPage{
		Account:       req.Account,
		Conversations: convs,
		NextCursor:    nextCursor,
	}, nil
}

// Pinned implements ext.MessagingPinnedProvider (GET /api/v1/messaging/collab/pinned).
func (a *MessagingAdapter) Pinned(ctx context.Context, account string) (wire.MessagingConversationPage, error) {
	groups, err := a.visibleGroups(ctx, true)
	if err != nil {
		return wire.MessagingConversationPage{}, err
	}
	convs := make([]wire.MessagingConversation, 0, len(groups))
	for _, g := range groups {
		conv, err := a.projectConversation(ctx, g)
		if err != nil {
			return wire.MessagingConversationPage{}, err
		}
		convs = append(convs, conv)
	}
	return wire.MessagingConversationPage{
		Account:       account,
		Conversations: convs,
	}, nil
}

// Messages implements ext.MessagingProvider (GET /api/v1/messaging/collab/conversations/{id}/messages).
func (a *MessagingAdapter) Messages(ctx context.Context, req ext.MessagingMessagesRequest) (wire.MessagingMessagePage, error) {
	groupID := collabwire.GroupID(req.ConversationID)
	g, err := a.engine.GetGroup(ctx, groupID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return wire.MessagingMessagePage{}, &ext.MessagingError{Status: http.StatusNotFound, Code: "not_found", Message: err.Error()}
		}
		return wire.MessagingMessagePage{}, err
	}
	allowed, err := a.engine.CanParticipantReadGroup(ctx, a.ownerID, g.ID)
	if err != nil {
		return wire.MessagingMessagePage{}, err
	}
	if !allowed {
		return wire.MessagingMessagePage{}, &ext.MessagingError{Status: http.StatusNotFound, Code: "not_found", Message: "group not visible"}
	}

	var beforePos, afterPos int64
	if req.Before != "" {
		if v, err := strconv.ParseInt(req.Before, 10, 64); err == nil && v > 0 {
			beforePos = v
		}
	}
	if req.After != "" {
		if v, err := strconv.ParseInt(req.After, 10, 64); err == nil && v > 0 {
			afterPos = v
		}
	}
	limit := req.Limit
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	msgs, hasOlder, hasNewer, err := a.engine.ListGroupMessages(ctx, groupID, beforePos, afterPos, limit)
	if err != nil {
		return wire.MessagingMessagePage{}, err
	}
	members, err := a.engine.ListMembers(ctx, groupID)
	if err != nil {
		return wire.MessagingMessagePage{}, err
	}
	memberNames := map[collabwire.ParticipantID]string{}
	for _, m := range members {
		memberNames[m.ParticipantID] = m.DisplayName
	}
	readPos, _ := a.engine.store.GetReadPosition(ctx, groupID, a.ownerID)

	byID := map[collabwire.GroupMessageID]collabwire.GroupMessage{}
	for _, m := range msgs {
		byID[m.ID] = m
	}

	wireMsgs := make([]wire.MessagingMessage, 0, len(msgs))
	for _, m := range msgs {
		wireMsgs = append(wireMsgs, a.projectMessage(ctx, m, memberNames, byID, readPos))
	}

	page := wire.MessagingMessagePage{
		Account:  req.Account,
		Messages: wireMsgs,
		HasOlder: hasOlder,
		HasNewer: hasNewer,
	}
	if hasOlder && len(wireMsgs) > 0 {
		page.OlderCursor = wireMsgs[0].Position
	}
	if hasNewer && len(wireMsgs) > 0 {
		page.NewerCursor = wireMsgs[len(wireMsgs)-1].Position
	}
	return page, nil
}

// Send implements ext.MessagingSender (POST /api/v1/messaging/collab/conversations/{id}/messages).
func (a *MessagingAdapter) Send(ctx context.Context, _, conversationID string, out wire.MessagingOutgoing) (wire.MessagingSendReceipt, error) {
	if out.ExpectUser != "" && out.ExpectUser != string(a.ownerID) {
		return wire.MessagingSendReceipt{}, &ext.MessagingError{
			Status:  http.StatusConflict,
			Code:    "account_changed",
			Message: "active collab participant changed",
		}
	}
	groupID := collabwire.GroupID(conversationID)
	mentions := make([]collabwire.ParticipantID, 0, len(out.Mentions))
	for _, m := range out.Mentions {
		if m.UserID != "" {
			mentions = append(mentions, collabwire.ParticipantID(m.UserID))
		}
	}
	res, err := a.engine.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  groupID,
		SenderID: a.ownerID,
		Text:     out.Text,
		Mentions: mentions,
		ReplyTo:  collabwire.GroupMessageID(out.ReplyTo),
		ClientID: wireids.ClientMsgID(out.ClientID),
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotGroupMember) {
			return wire.MessagingSendReceipt{}, &ext.MessagingError{Status: http.StatusNotFound, Code: "not_found", Message: err.Error()}
		}
		return wire.MessagingSendReceipt{}, err
	}
	return wire.MessagingSendReceipt{MessageID: string(res.Message.ID)}, nil
}

// MarkRead implements ext.MessagingReadReporter (POST /api/v1/messaging/collab/conversations/{id}/read).
func (a *MessagingAdapter) MarkRead(ctx context.Context, _, conversationID string, report wire.MessagingReadReport) error {
	pos, err := strconv.ParseInt(report.Position, 10, 64)
	if err != nil || pos < 0 {
		return &ext.MessagingError{Status: http.StatusBadRequest, Message: "invalid read position"}
	}
	groupID := collabwire.GroupID(conversationID)
	allowed, err := a.engine.CanParticipantReadGroup(ctx, a.ownerID, groupID)
	if err != nil {
		return err
	}
	if !allowed {
		return &ext.MessagingError{Status: http.StatusNotFound, Code: "not_found", Message: "group not visible"}
	}
	if err := a.engine.MarkGroupRead(ctx, groupID, a.ownerID, pos); err != nil {
		if errors.Is(err, ErrNotFound) {
			return &ext.MessagingError{Status: http.StatusNotFound, Code: "not_found", Message: err.Error()}
		}
		return err
	}
	return nil
}

// Members handles GET /api/v1/messaging/collab/conversations/{id}/members for @-mention completion.
func (a *MessagingAdapter) Members(ctx context.Context, groupID collabwire.GroupID, query string, limit int) (wire.MessagingMembers, error) {
	if _, err := a.engine.GetGroup(ctx, groupID); err != nil {
		return wire.MessagingMembers{}, err
	}
	allowed, err := a.engine.CanParticipantReadGroup(ctx, a.ownerID, groupID)
	if err != nil {
		return wire.MessagingMembers{}, err
	}
	if !allowed {
		return wire.MessagingMembers{}, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	members, err := a.engine.ListMembers(ctx, groupID)
	if err != nil {
		return wire.MessagingMembers{}, err
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q := strings.ToLower(strings.TrimSpace(query))
	people := make([]wire.MessagingPerson, 0, len(members))
	for _, m := range members {
		if q != "" && !strings.Contains(strings.ToLower(m.DisplayName), q) && !strings.Contains(strings.ToLower(string(m.ParticipantID)), q) {
			continue
		}
		people = append(people, wire.MessagingPerson{
			ID:     string(m.ParticipantID),
			Name:   m.DisplayName,
			Avatar: m.Avatar,
			Kind:   personKindForParticipant(m.Kind),
		})
		if len(people) >= limit {
			break
		}
	}
	return wire.MessagingMembers{Members: people}, nil
}

// Handler returns an http.Handler serving /api/v1/messaging/collab/... including sdk/go/ext's base routes plus
// conversation member listing, single-message delivery lookup, and revision-pinned message reactions.
func (a *MessagingAdapter) Handler() http.Handler {
	base := ext.MessagingHandler(collabwire.MessagingSourceID, a)
	prefix := "/api/v1/messaging/" + collabwire.MessagingSourceID + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath := r.URL.EscapedPath()
		if !strings.HasPrefix(rawPath, prefix) {
			base.ServeHTTP(w, r)
			return
		}
		rest := strings.TrimPrefix(rawPath, prefix)
		parts := strings.Split(rest, "/")

		// GET conversations/{id}/members
		if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "conversations" && parts[2] == "members" {
			convID, err := url.PathUnescape(parts[1])
			if err != nil || convID == "" {
				writeAdapterErr(w, http.StatusBadRequest, "", "invalid conversation id")
				return
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			ans, err := a.Members(r.Context(), collabwire.GroupID(convID), r.URL.Query().Get("q"), limit)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					writeAdapterErr(w, http.StatusNotFound, "not_found", err.Error())
					return
				}
				writeAdapterErr(w, http.StatusBadGateway, "", err.Error())
				return
			}
			writeAdapterJSON(w, http.StatusOK, ans)
			return
		}

		// GET messages/{id}
		if r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "messages" && parts[1] != "" {
			msgID, err := url.PathUnescape(parts[1])
			if err != nil || msgID == "" {
				writeAdapterErr(w, http.StatusBadRequest, "", "invalid message id")
				return
			}
			m, ok, err := a.engine.store.FindMessageByID(r.Context(), collabwire.GroupMessageID(msgID))
			if err != nil {
				writeAdapterErr(w, http.StatusBadGateway, "", err.Error())
				return
			}
			if !ok {
				writeAdapterErr(w, http.StatusNotFound, "not_found", "message not found")
				return
			}
			allowed, err := a.engine.CanParticipantReadGroup(r.Context(), a.ownerID, m.GroupID)
			if err != nil {
				writeAdapterErr(w, http.StatusBadGateway, "", err.Error())
				return
			}
			if !allowed {
				writeAdapterErr(w, http.StatusNotFound, "not_found", "message not found")
				return
			}
			members, _ := a.engine.ListMembers(r.Context(), m.GroupID)
			names := map[collabwire.ParticipantID]string{}
			for _, mem := range members {
				names[mem.ParticipantID] = mem.DisplayName
			}
			readPos, _ := a.engine.store.GetReadPosition(r.Context(), m.GroupID, a.ownerID)
			wm := a.projectMessage(r.Context(), m, names, nil, readPos)
			writeAdapterJSON(w, http.StatusOK, wire.MessagingMessageAnswer{
				Account: r.URL.Query().Get("account"),
				Message: wm,
			})
			return
		}

		// POST messages/{id}/reactions
		if r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "messages" && parts[2] == "reactions" {
			msgID, err := url.PathUnescape(parts[1])
			if err != nil || msgID == "" {
				writeAdapterErr(w, http.StatusBadRequest, "", "invalid message id")
				return
			}
			m, ok, err := a.engine.store.FindMessageByID(r.Context(), collabwire.GroupMessageID(msgID))
			if err != nil || !ok {
				writeAdapterErr(w, http.StatusNotFound, "not_found", "message not found")
				return
			}
			allowed, err := a.engine.CanParticipantReadGroup(r.Context(), a.ownerID, m.GroupID)
			if err != nil {
				writeAdapterErr(w, http.StatusBadGateway, "", err.Error())
				return
			}
			if !allowed {
				writeAdapterErr(w, http.StatusNotFound, "not_found", "message not found")
				return
			}
			var body struct {
				Key    string `json:"key"`
				Remove bool   `json:"remove"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
				writeAdapterErr(w, http.StatusBadRequest, "", "invalid reaction body")
				return
			}
			if _, err := a.engine.ToggleReaction(r.Context(), collabwire.ToggleReactionRequest{
				GroupID:   m.GroupID,
				MessageID: m.ID,
				ActorID:   a.ownerID,
				Key:       body.Key,
				Remove:    body.Remove,
			}); err != nil {
				writeAdapterErr(w, http.StatusBadRequest, "", err.Error())
				return
			}
			writeAdapterJSON(w, http.StatusOK, struct{}{})
			return
		}

		base.ServeHTTP(w, r)
	})
}

func (a *MessagingAdapter) visibleGroups(ctx context.Context, pinnedOnly bool) ([]collabwire.Group, error) {
	all, err := a.engine.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	var out []collabwire.Group
	for _, g := range all {
		if pinnedOnly && !g.Pinned {
			continue
		}
		ok, err := a.engine.CanParticipantReadGroup(ctx, a.ownerID, g.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(x, y collabwire.Group) int {
		if !x.UpdatedAt.Equal(y.UpdatedAt) {
			if x.UpdatedAt.After(y.UpdatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(string(x.ID), string(y.ID))
	})
	return out, nil
}

func (a *MessagingAdapter) projectConversation(ctx context.Context, g collabwire.Group) (wire.MessagingConversation, error) {
	msgs, err := a.engine.listAllMessages(ctx, g.ID)
	if err != nil {
		return wire.MessagingConversation{}, err
	}
	readPos, _ := a.engine.store.GetReadPosition(ctx, g.ID, a.ownerID)
	unread := 0
	mentioned := false
	var mentionPos string
	for _, m := range msgs {
		if m.ReturnedAfterTakeover {
			continue
		}
		if m.Position > readPos && m.SenderID != a.ownerID {
			unread++
			if slices.Contains(m.Mentions, a.ownerID) {
				mentioned = true
				mentionPos = strconv.FormatInt(m.Position, 10)
			}
		}
	}

	preview := g.Topic
	var previewSender string
	previewMine := false
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ReturnedAfterTakeover {
			continue
		}
		preview = msgs[i].Text
		previewSender = msgs[i].SenderName
		previewMine = msgs[i].SenderID == a.ownerID
		break
	}
	if preview == "" {
		preview = "No messages yet"
	}

	if g.ActiveRunID != "" {
		if run, found, err := a.engine.store.GetRun(ctx, g.ActiveRunID); err == nil && found {
			switch {
			case run.Status == collabwire.GroupRunStatusWaitingDecision:
				preview = "[Waiting decision] " + preview
			case run.ActiveTurn != nil:
				preview = fmt.Sprintf("[Speaking: %s] %s", run.ActiveTurn.SpeakerID, preview)
			}
		}
	}
	preview = truncateRunes(preview, 1900)

	conv := wire.MessagingConversation{
		ID:              string(g.ID),
		Name:            g.Name,
		Kind:            wire.MessagingConversationKindGroup,
		Unread:          unread,
		Mentioned:       mentioned,
		Muted:           g.Muted,
		Pinned:          g.Pinned,
		Preview:         preview,
		PreviewSender:   previewSender,
		PreviewMine:     previewMine,
		UpdatedAt:       g.UpdatedAt,
		MentionPosition: mentionPos,
	}
	if readPos > 0 {
		conv.ReadPosition = strconv.FormatInt(readPos, 10)
	}
	return conv, nil
}

func (a *MessagingAdapter) projectMessage(
	ctx context.Context,
	m collabwire.GroupMessage,
	memberNames map[collabwire.ParticipantID]string,
	cachedByID map[collabwire.GroupMessageID]collabwire.GroupMessage,
	readPos int64,
) wire.MessagingMessage {
	parts := buildMessageParts(m, memberNames)

	var replyTo *wire.MessagingReplyTo
	if m.ReplyTo != "" {
		var target collabwire.GroupMessage
		var found bool
		if cachedByID != nil {
			target, found = cachedByID[m.ReplyTo]
		}
		if !found {
			target, found, _ = a.engine.store.GetMessage(ctx, m.GroupID, m.ReplyTo)
		}
		if found {
			replyTo = &wire.MessagingReplyTo{
				ID:         string(target.ID),
				SenderName: target.SenderName,
				Summary:    truncateRunes(target.Text, 300),
			}
		}
	}

	activeReacts := collabwire.ActiveReactionsForRevision(m)
	var wireReacts []wire.MessagingReaction
	if len(activeReacts) > 0 {
		grouped := map[string]*wire.MessagingReaction{}
		var keys []string
		for _, r := range activeReacts {
			wr, ok := grouped[r.Key]
			if !ok {
				wr = &wire.MessagingReaction{Key: r.Key}
				grouped[r.Key] = wr
				keys = append(keys, r.Key)
			}
			wr.Count++
			if r.ActorID == a.ownerID {
				wr.Mine = true
			}
			if len(wr.Users) < 20 {
				name := memberNames[r.ActorID]
				if name == "" {
					name = string(r.ActorID)
				}
				wr.Users = append(wr.Users, name)
			}
		}
		for _, k := range keys {
			wireReacts = append(wireReacts, *grouped[k])
		}
	}

	var decorations []wire.MessagingDecoration
	if m.ReturnedAfterTakeover {
		decorations = append(decorations, wire.MessagingDecoration{
			Text: "Returned after takeover",
			Tone: "caution",
		})
	}
	switch m.Kind {
	case collabwire.GroupMessageKindChairSummary:
		decorations = append(decorations, wire.MessagingDecoration{
			Text: "Chair summary",
			Tone: "positive",
		})
	case collabwire.GroupMessageKindRelayDraft:
		decorations = append(decorations, wire.MessagingDecoration{
			Text: "Owner relay draft",
			Tone: "neutral",
		})
	}

	var editHist []wire.MessagingEditVersion
	for _, eh := range m.EditHistory {
		editHist = append(editHist, wire.MessagingEditVersion{
			EditedAt: eh.EditedAt,
			Text:     eh.Text,
		})
	}

	senderKind := personKindForParticipant(m.SenderKind)
	if m.Kind == collabwire.GroupMessageKindSystem {
		senderKind = "system"
	}

	return wire.MessagingMessage{
		ID:          string(m.ID),
		Position:    strconv.FormatInt(m.Position, 10),
		CreatedAt:   m.CreatedAt,
		Sender:      wire.MessagingPerson{ID: string(m.SenderID), Name: m.SenderName, Kind: senderKind},
		Mine:        m.SenderID == a.ownerID,
		ClientID:    string(m.ClientID),
		Parts:       parts,
		Text:        m.Text,
		ReplyTo:     replyTo,
		Reactions:   wireReacts,
		Edited:      len(editHist) > 0,
		EditHistory: editHist,
		Decorations: decorations,
		CanReply:    !m.ReturnedAfterTakeover,
		CanReact:    !m.ReturnedAfterTakeover,
		Read:        readPos >= m.Position,
	}
}

type mentionCandidate struct {
	token string
	id    collabwire.ParticipantID
	label string
}

func isMentionWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func isMentionPrefixBlocked(r rune) bool {
	return isMentionWordRune(r) || r == '-' || r == '.'
}

func buildMessageParts(m collabwire.GroupMessage, memberNames map[collabwire.ParticipantID]string) []wire.MessagingPart {
	if m.Text == "" {
		return []wire.MessagingPart{}
	}
	if m.Kind == collabwire.GroupMessageKindSystem {
		return []wire.MessagingPart{{Kind: "system", Text: m.Text}}
	}
	if len(m.Mentions) == 0 {
		return []wire.MessagingPart{{Kind: "text", Text: m.Text}}
	}

	candidates := make([]mentionCandidate, 0, len(m.Mentions)*2)
	labelFor := make(map[collabwire.ParticipantID]string, len(m.Mentions))
	for _, id := range m.Mentions {
		label := strings.TrimSpace(memberNames[id])
		if label == "" {
			label = string(id)
		}
		labelFor[id] = label
		candidates = append(candidates, mentionCandidate{
			token: "@" + string(id),
			id:    id,
			label: label,
		})
		if !strings.EqualFold(label, string(id)) {
			candidates = append(candidates, mentionCandidate{
				token: "@" + label,
				id:    id,
				label: label,
			})
		}
	}
	// Longest token wins so "@Coder Pro" matches ahead of "@Coder".
	slices.SortStableFunc(candidates, func(a, b mentionCandidate) int {
		return cmp.Compare(len(b.token), len(a.token))
	})

	matched := make(map[collabwire.ParticipantID]bool, len(m.Mentions))
	bodyParts := make([]wire.MessagingPart, 0, len(m.Mentions)*2+1)
	textStart := 0
	for i := 0; i < len(m.Text); {
		if m.Text[i] == '@' {
			prefixOK := true
			if i > 0 {
				prevRune, _ := utf8.DecodeLastRuneInString(m.Text[:i])
				if isMentionPrefixBlocked(prevRune) {
					prefixOK = false
				}
			}
			if prefixOK {
				var hit *mentionCandidate
				for idx := range candidates {
					cand := &candidates[idx]
					end := i + len(cand.token)
					if end > len(m.Text) || !strings.EqualFold(m.Text[i:end], cand.token) {
						continue
					}
					if end < len(m.Text) {
						nextRune, _ := utf8.DecodeRuneInString(m.Text[end:])
						if isMentionWordRune(nextRune) {
							continue
						}
					}
					hit = cand
					break
				}
				if hit != nil {
					if i > textStart {
						bodyParts = append(bodyParts, wire.MessagingPart{
							Kind: "text",
							Text: m.Text[textStart:i],
						})
					}
					bodyParts = append(bodyParts, wire.MessagingPart{
						Kind:   "mention",
						Text:   "@" + hit.label,
						UserID: string(hit.id),
					})
					matched[hit.id] = true
					i += len(hit.token)
					textStart = i
					continue
				}
			}
		}
		_, w := utf8.DecodeRuneInString(m.Text[i:])
		i += w
	}
	if textStart < len(m.Text) {
		bodyParts = append(bodyParts, wire.MessagingPart{
			Kind: "text",
			Text: m.Text[textStart:],
		})
	}

	var unmatched []collabwire.ParticipantID
	for _, id := range m.Mentions {
		if !matched[id] {
			unmatched = append(unmatched, id)
		}
	}
	if len(unmatched) == 0 {
		return bodyParts
	}

	// Only prepend mentions that did not appear inline in m.Text.
	parts := make([]wire.MessagingPart, 0, len(unmatched)*2+len(bodyParts))
	for idx, id := range unmatched {
		if idx > 0 {
			parts = append(parts, wire.MessagingPart{Kind: "text", Text: " "})
		}
		parts = append(parts, wire.MessagingPart{
			Kind:   "mention",
			Text:   "@" + labelFor[id],
			UserID: string(id),
		})
	}
	if len(bodyParts) > 0 {
		if bodyParts[0].Kind == "text" {
			firstRune, _ := utf8.DecodeRuneInString(bodyParts[0].Text)
			if !unicode.IsSpace(firstRune) {
				bodyParts[0].Text = " " + bodyParts[0].Text
			}
		} else {
			parts = append(parts, wire.MessagingPart{Kind: "text", Text: " "})
		}
		parts = append(parts, bodyParts...)
	}
	return parts
}

func personKindForParticipant(k collabwire.ParticipantKind) string {
	if k == collabwire.ParticipantKindHuman {
		return "user"
	}
	return "bot"
}

func writeAdapterJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAdapterErr(w http.ResponseWriter, status int, code, message string) {
	writeAdapterJSON(w, status, wire.MessagingError{
		Error: message,
		Code:  code,
	})
}
