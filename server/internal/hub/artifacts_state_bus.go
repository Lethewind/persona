package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	meshMethodArtifactsStateSettled = "artifacts.state.settled"

	// The agent list/read caps and the card preview cap live in artifactrules; these aliases keep the root
	// call sites and the bus truncation test naming the same constants.
	artifactStateListDefaultLimit  = artifactrules.AgentListDefaultLimit
	artifactStateListMaxLimit      = artifactrules.AgentListMaxLimit
	artifactStateAgentMaxReadBytes = artifactrules.StateAgentMaxReadBytes
	artifactStateCardPreviewBytes  = artifactrules.StateCardPreviewBytes
	artifactStateConfirmTTL        = 30 * time.Minute
)

type pendingArtifactStateOp struct {
	PendingID     string
	Issuer        string
	OwnerSubject  string
	SourceKind    assistantwire.ArtifactSourceKind
	SourceManager string // storedManagerID ("assistant" or "mesh:<memberHubID>:<mgr>")
	SourceMachine string
	SourceSession string
	ArtifactID    string
	ArtifactTitle string
	Op            assistantwire.ArtifactStateOp
	Scope         string
	Key           string
	Value         json.RawMessage
	IfMatch       *int64
	CreatedAt     time.Time
	ExpiresAt     time.Time
	InteractionID string
	QuestionText  string
	ConfirmLabel  string
	DeclineLabel  string
}

type meshArtifactStateSettled struct {
	ManagerID string                                  `json:"manager_id"`
	Event     assistantwire.ArtifactStateSettledEvent `json:"event"`
}

func init() {
	handleTypedBus(assistantwire.MethodArtifactsStateList, "artifacts state list: ", (*Hub).busArtifactsStateList)
	handleTypedBus(assistantwire.MethodArtifactsStateGet, "artifacts state get: ", (*Hub).busArtifactsStateGet)
	handleTypedBus(assistantwire.MethodArtifactsStateSet, "artifacts state set: ", (*Hub).busArtifactsStateSet)
	handleTypedBus(assistantwire.MethodArtifactsStateDelete, "artifacts state delete: ", (*Hub).busArtifactsStateDelete)
	handleTypedBus(assistantwire.MethodArtifactsStateBindCard, "artifacts state bind card: ", (*Hub).busArtifactsStateBindCard)
	handleTypedBus(assistantwire.MethodArtifactsStateCancel, "artifacts state cancel: ", (*Hub).busArtifactsStateCancel)
}

func artifactMatchesCallerSession(
	art db.PublishedArtifact,
	orig db.ArtifactOriginConversation,
	hasOrig bool,
	sourceKind assistantwire.ArtifactSourceKind,
	storedMgr, machineID, convID string,
) bool {
	if convID == "" {
		return false
	}
	if db.ArtifactAutoUpdateSourceKindMatches(art.AutoUpdateSourceKind, string(sourceKind)) &&
		art.AutoUpdateManager == storedMgr &&
		art.AutoUpdateMachine == machineID &&
		art.AutoUpdateConversation == convID {
		return true
	}
	if hasOrig &&
		orig.SourceKind == string(sourceKind) &&
		orig.SourceManager == storedMgr &&
		orig.SourceConversation == convID &&
		((sourceKind == assistantwire.ArtifactSourceAgentSession && orig.SourceMachine != "" && orig.SourceMachine == machineID) ||
			(sourceKind != assistantwire.ArtifactSourceAgentSession && (orig.SourceMachine == "" || machineID == "" || orig.SourceMachine == machineID))) {
		return true
	}
	return false
}

// toWireArtifactStateItem is a one-line forwarder to artifactrules.WireStateItem.
func toWireArtifactStateItem(it db.ArtifactStateItem, includeValue bool) assistantwire.ArtifactStateItem {
	return artifactrules.WireStateItem(it, includeValue)
}

// mapArtifactStateDBError is a one-line forwarder to artifactrules.StateBusError.
func mapArtifactStateDBError(err error) error { return artifactrules.StateBusError(err) }

func (h *Hub) authorizeArtifactStateCaller(
	ctx context.Context,
	caller artifactBusCaller,
	sc assistantwire.ArtifactStateCaller,
	artifactID assistantwire.ArtifactID,
	write bool,
) (*db.DB, string, string, db.PublishedArtifact, error) {
	if h.artifactsOrigin() == "" {
		return nil, "", "", db.PublishedArtifact{}, errArtifactBusDisabled()
	}
	targetID := strings.TrimSpace(string(artifactID))
	if targetID == "" {
		return nil, "", "", db.PublishedArtifact{}, &rpc.Error{Code: "invalid_request", Message: "target_artifact_id is required"}
	}
	sourceKind := sc.SourceKind
	if sourceKind == "" {
		sourceKind = assistantwire.ArtifactSourceAssistantTool
	}
	if sourceKind != assistantwire.ArtifactSourceAssistantTool && sourceKind != assistantwire.ArtifactSourceAgentSession {
		return nil, "", "", db.PublishedArtifact{}, &rpc.Error{Code: "invalid_request", Message: "invalid source_kind"}
	}
	if write && !sc.Interactive {
		return nil, "", "", db.PublishedArtifact{}, &rpc.Error{Code: "forbidden", Message: "scheduled routines and background supervision have read-only access to published page data"}
	}
	machineID := strings.TrimSpace(string(sc.MachineID))
	convID := strings.TrimSpace(string(sc.ConversationID))
	if sourceKind == assistantwire.ArtifactSourceAgentSession && (machineID == "" || convID == "") {
		return nil, "", "", db.PublishedArtifact{}, &rpc.Error{Code: "invalid_request", Message: "machine_id and conversation_id are required for agent_session page data access"}
	}
	s, ok := h.artifactStore()
	if !ok || h.hubID() == "" {
		return nil, "", "", db.PublishedArtifact{}, errArtifactBusUnavailable()
	}
	issuer := h.hubID()
	ownerSubject, err := s.ResolveArtifactManagerOwner(ctx, issuer, caller.ownerLookupManagerID())
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) {
			return nil, "", "", db.PublishedArtifact{}, errArtifactManagerOwnerUnbound()
		}
		return nil, "", "", db.PublishedArtifact{}, errArtifactBusUnavailable()
	}
	art, err := s.GetArtifactForOwner(ctx, issuer, ownerSubject, targetID)
	if err != nil {
		return nil, "", "", db.PublishedArtifact{}, mapArtifactStateDBError(err)
	}
	if sourceKind == assistantwire.ArtifactSourceAgentSession {
		orig, hasOrig, err := s.GetArtifactOriginConversationForOwner(ctx, issuer, ownerSubject, art.ArtifactID)
		if err != nil {
			return nil, "", "", db.PublishedArtifact{}, errArtifactBusUnavailable()
		}
		if !artifactMatchesCallerSession(art, orig, hasOrig, sourceKind, caller.storedManagerID(), machineID, convID) {
			return nil, "", "", db.PublishedArtifact{}, &rpc.Error{Code: "origin_mismatch", Message: "only the Agent session that published this page can access its data"}
		}
	}
	return s, issuer, ownerSubject, art, nil
}

func (h *Hub) busArtifactsStateList(ctx context.Context, c *busConn, p assistantwire.ArtifactStateListParams) (assistantwire.ArtifactStateListResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactStateListResult{}, err
	}
	if h.isMember() {
		var out assistantwire.ArtifactStateListResult
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsStateList.Name, p, &out); err != nil {
			return assistantwire.ArtifactStateListResult{}, err
		}
		return out, nil
	}
	return h.handleArtifactsStateList(ctx, artifactBusCaller{managerID: c.managerID()}, p)
}

func (h *Hub) handleArtifactsStateList(ctx context.Context, caller artifactBusCaller, p assistantwire.ArtifactStateListParams) (assistantwire.ArtifactStateListResult, error) {
	s, issuer, ownerSubject, art, err := h.authorizeArtifactStateCaller(ctx, caller, p.ArtifactStateCaller, p.ArtifactID, false)
	if err != nil {
		return assistantwire.ArtifactStateListResult{}, err
	}
	if !db.ValidArtifactStateScope(string(p.Scope)) {
		return assistantwire.ArtifactStateListResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidScope)
	}
	if p.Limit < 0 {
		return assistantwire.ArtifactStateListResult{}, &rpc.Error{Code: "invalid_request", Message: "limit must be non-negative"}
	}
	limit := artifactrules.ClampAgentListLimit(p.Limit)
	if !db.ValidArtifactStatePrefix(p.Prefix) || (p.Cursor != "" && !db.ValidArtifactStateKey(p.Cursor)) {
		return assistantwire.ArtifactStateListResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidKey)
	}
	page, err := s.ListArtifactState(ctx, issuer, ownerSubject, art.ArtifactID, string(p.Scope), db.ArtifactStateListOptions{
		Prefix:        p.Prefix,
		Limit:         limit,
		Cursor:        p.Cursor,
		IncludeValues: p.IncludeValues,
		MaxValueBytes: artifactStateAgentMaxReadBytes,
	})
	if err != nil {
		return assistantwire.ArtifactStateListResult{}, mapArtifactStateDBError(err)
	}
	items := make([]assistantwire.ArtifactStateItem, 0, len(page.Items))
	for _, it := range page.Items {
		items = append(items, toWireArtifactStateItem(it, p.IncludeValues))
	}
	return assistantwire.ArtifactStateListResult{
		ArtifactID: assistantwire.ArtifactID(art.ArtifactID),
		Scope:      p.Scope,
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

func (h *Hub) busArtifactsStateGet(ctx context.Context, c *busConn, p assistantwire.ArtifactStateGetParams) (assistantwire.ArtifactStateGetResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactStateGetResult{}, err
	}
	if h.isMember() {
		var out assistantwire.ArtifactStateGetResult
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsStateGet.Name, p, &out); err != nil {
			return assistantwire.ArtifactStateGetResult{}, err
		}
		return out, nil
	}
	return h.handleArtifactsStateGet(ctx, artifactBusCaller{managerID: c.managerID()}, p)
}

func (h *Hub) handleArtifactsStateGet(ctx context.Context, caller artifactBusCaller, p assistantwire.ArtifactStateGetParams) (assistantwire.ArtifactStateGetResult, error) {
	s, issuer, ownerSubject, art, err := h.authorizeArtifactStateCaller(ctx, caller, p.ArtifactStateCaller, p.ArtifactID, false)
	if err != nil {
		return assistantwire.ArtifactStateGetResult{}, err
	}
	if !db.ValidArtifactStateScope(string(p.Scope)) {
		return assistantwire.ArtifactStateGetResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidScope)
	}
	if !db.ValidArtifactStateKey(p.Key) {
		return assistantwire.ArtifactStateGetResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidKey)
	}
	it, ok, err := s.GetArtifactState(ctx, issuer, ownerSubject, art.ArtifactID, string(p.Scope), p.Key)
	if err != nil {
		return assistantwire.ArtifactStateGetResult{}, mapArtifactStateDBError(err)
	}
	if !ok {
		return assistantwire.ArtifactStateGetResult{
			ArtifactID: assistantwire.ArtifactID(art.ArtifactID),
			Scope:      p.Scope,
			Found:      false,
		}, nil
	}
	wireItem := toWireArtifactStateItem(it, true)
	return assistantwire.ArtifactStateGetResult{
		ArtifactID: assistantwire.ArtifactID(art.ArtifactID),
		Scope:      p.Scope,
		Found:      true,
		Item:       &wireItem,
	}, nil
}

func (h *Hub) busArtifactsStateSet(ctx context.Context, c *busConn, p assistantwire.ArtifactStateSetParams) (assistantwire.ArtifactStateSetResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactStateSetResult{}, err
	}
	if h.isMember() {
		var out assistantwire.ArtifactStateSetResult
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsStateSet.Name, p, &out); err != nil {
			return assistantwire.ArtifactStateSetResult{}, err
		}
		return out, nil
	}
	return h.handleArtifactsStateSet(ctx, artifactBusCaller{managerID: c.managerID()}, p)
}

func (h *Hub) handleArtifactsStateSet(ctx context.Context, caller artifactBusCaller, p assistantwire.ArtifactStateSetParams) (assistantwire.ArtifactStateSetResult, error) {
	s, issuer, ownerSubject, art, err := h.authorizeArtifactStateCaller(ctx, caller, p.ArtifactStateCaller, p.ArtifactID, true)
	if err != nil {
		return assistantwire.ArtifactStateSetResult{}, err
	}
	if !db.ValidArtifactStateScope(string(p.Scope)) {
		return assistantwire.ArtifactStateSetResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidScope)
	}
	if p.Scope == assistantwire.ArtifactStateScopeGuestAppend {
		return assistantwire.ArtifactStateSetResult{}, errArtifactGuestAppendWrite()
	}
	if !db.ValidArtifactStateKey(p.Key) {
		return assistantwire.ArtifactStateSetResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidKey)
	}
	if p.IfMatch != nil && *p.IfMatch < 0 {
		return assistantwire.ArtifactStateSetResult{}, &rpc.Error{Code: "invalid_request", Message: "if_match must be non-negative"}
	}
	normVal, err := db.NormalizeArtifactStateValue(json.RawMessage(p.Value))
	if err != nil {
		return assistantwire.ArtifactStateSetResult{}, mapArtifactStateDBError(err)
	}
	stateLimits := h.artifactStateLimits()
	if stateLimits.MaxValueBytes > 0 && len(normVal) > stateLimits.MaxValueBytes {
		return assistantwire.ArtifactStateSetResult{}, mapArtifactStateDBError(db.ErrArtifactStateValueTooLarge)
	}
	now := time.Now().UTC()

	// Writes to "mine" apply immediately and record updated_by = "assistant".
	if p.Scope == assistantwire.ArtifactStateScopeMine {
		item, err := s.SetArtifactState(ctx, issuer, ownerSubject, art.ArtifactID, db.ArtifactStateWrite{
			Scope:   db.ArtifactStateMine,
			Key:     p.Key,
			Value:   normVal,
			IfMatch: p.IfMatch,
			By:      db.ArtifactStateByAssistant,
			Limits:  stateLimits,
			Now:     now,
		})
		if err != nil {
			return assistantwire.ArtifactStateSetResult{}, mapArtifactStateDBError(err)
		}
		wireItem := toWireArtifactStateItem(item, true)
		return assistantwire.ArtifactStateSetResult{
			Status:     assistantwire.ArtifactStateStatusApplied,
			ArtifactID: assistantwire.ArtifactID(art.ArtifactID),
			Scope:      p.Scope,
			Item:       &wireItem,
		}, nil
	}

	// Writes to "public-read" never mutate state until confirmed by the owner on an interactive device.
	if art.OwnerStateLocked {
		return assistantwire.ArtifactStateSetResult{}, mapArtifactStateDBError(db.ErrArtifactStateLocked)
	}
	if p.IfMatch != nil {
		if err := preflightArtifactStateIfMatch(ctx, s, issuer, ownerSubject, art.ArtifactID, db.ArtifactStatePublicRead, p.Key, p.IfMatch); err != nil {
			return assistantwire.ArtifactStateSetResult{}, err
		}
	}
	op, err := h.stagePendingArtifactStateOp(&pendingArtifactStateOp{
		PendingID:     "st_" + randomHex(12),
		Issuer:        issuer,
		OwnerSubject:  ownerSubject,
		SourceKind:    artifactrules.DefaultSourceKind(p.SourceKind),
		SourceManager: caller.storedManagerID(),
		SourceMachine: strings.TrimSpace(string(p.MachineID)),
		SourceSession: strings.TrimSpace(string(p.ConversationID)),
		ArtifactID:    art.ArtifactID,
		ArtifactTitle: art.Title,
		Op:            assistantwire.ArtifactStateOpSet,
		Scope:         db.ArtifactStatePublicRead,
		Key:           p.Key,
		Value:         append(json.RawMessage(nil), normVal...),
		IfMatch:       cloneInt64Ptr(p.IfMatch),
		CreatedAt:     now,
		ExpiresAt:     now.Add(artifactStateConfirmTTL),
	}, now)
	if err != nil {
		return assistantwire.ArtifactStateSetResult{}, err
	}
	return assistantwire.ArtifactStateSetResult{
		Status:        assistantwire.ArtifactStateStatusPendingConfirmation,
		ArtifactID:    assistantwire.ArtifactID(art.ArtifactID),
		Scope:         p.Scope,
		PendingID:     assistantwire.ArtifactStatePendingID(op.PendingID),
		ArtifactTitle: art.Title,
		Key:           p.Key,
		ValueBytes:    len(normVal),
		ValuePreview:  textfmt.CutBytes(string(normVal), artifactStateCardPreviewBytes),
		ExpiresAt:     op.ExpiresAt,
	}, nil
}

func (h *Hub) busArtifactsStateDelete(ctx context.Context, c *busConn, p assistantwire.ArtifactStateDeleteParams) (assistantwire.ArtifactStateDeleteResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactStateDeleteResult{}, err
	}
	if h.isMember() {
		var out assistantwire.ArtifactStateDeleteResult
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsStateDelete.Name, p, &out); err != nil {
			return assistantwire.ArtifactStateDeleteResult{}, err
		}
		return out, nil
	}
	return h.handleArtifactsStateDelete(ctx, artifactBusCaller{managerID: c.managerID()}, p)
}

func (h *Hub) handleArtifactsStateDelete(ctx context.Context, caller artifactBusCaller, p assistantwire.ArtifactStateDeleteParams) (assistantwire.ArtifactStateDeleteResult, error) {
	s, issuer, ownerSubject, art, err := h.authorizeArtifactStateCaller(ctx, caller, p.ArtifactStateCaller, p.ArtifactID, true)
	if err != nil {
		return assistantwire.ArtifactStateDeleteResult{}, err
	}
	if !db.ValidArtifactStateScope(string(p.Scope)) {
		return assistantwire.ArtifactStateDeleteResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidScope)
	}
	if !db.ValidArtifactStateKey(p.Key) {
		return assistantwire.ArtifactStateDeleteResult{}, mapArtifactStateDBError(db.ErrArtifactStateInvalidKey)
	}
	if p.IfMatch != nil && *p.IfMatch < 0 {
		return assistantwire.ArtifactStateDeleteResult{}, &rpc.Error{Code: "invalid_request", Message: "if_match must be non-negative"}
	}
	now := time.Now().UTC()

	// Deletes in "mine" apply immediately, and so do deletes of guest entries: removing one only narrows what is public.
	if p.Scope == assistantwire.ArtifactStateScopeMine || p.Scope == assistantwire.ArtifactStateScopeGuestAppend {
		deleted, err := s.DeleteArtifactState(ctx, issuer, ownerSubject, art.ArtifactID, db.ArtifactStateDelete{
			Scope:   string(p.Scope),
			Key:     p.Key,
			IfMatch: p.IfMatch,
			By:      db.ArtifactStateByAssistant,
			Now:     now,
		})
		if err != nil {
			return assistantwire.ArtifactStateDeleteResult{}, mapArtifactStateDBError(err)
		}
		return assistantwire.ArtifactStateDeleteResult{
			Status:     assistantwire.ArtifactStateStatusApplied,
			ArtifactID: assistantwire.ArtifactID(art.ArtifactID),
			Scope:      p.Scope,
			Deleted:    deleted,
		}, nil
	}

	// Deletes in "public-read" never mutate state until confirmed by the owner on an interactive device.
	if art.OwnerStateLocked {
		return assistantwire.ArtifactStateDeleteResult{}, mapArtifactStateDBError(db.ErrArtifactStateLocked)
	}
	if p.IfMatch != nil {
		if err := preflightArtifactStateIfMatch(ctx, s, issuer, ownerSubject, art.ArtifactID, db.ArtifactStatePublicRead, p.Key, p.IfMatch); err != nil {
			return assistantwire.ArtifactStateDeleteResult{}, err
		}
	}
	op, err := h.stagePendingArtifactStateOp(&pendingArtifactStateOp{
		PendingID:     "st_" + randomHex(12),
		Issuer:        issuer,
		OwnerSubject:  ownerSubject,
		SourceKind:    artifactrules.DefaultSourceKind(p.SourceKind),
		SourceManager: caller.storedManagerID(),
		SourceMachine: strings.TrimSpace(string(p.MachineID)),
		SourceSession: strings.TrimSpace(string(p.ConversationID)),
		ArtifactID:    art.ArtifactID,
		ArtifactTitle: art.Title,
		Op:            assistantwire.ArtifactStateOpDelete,
		Scope:         db.ArtifactStatePublicRead,
		Key:           p.Key,
		IfMatch:       cloneInt64Ptr(p.IfMatch),
		CreatedAt:     now,
		ExpiresAt:     now.Add(artifactStateConfirmTTL),
	}, now)
	if err != nil {
		return assistantwire.ArtifactStateDeleteResult{}, err
	}
	return assistantwire.ArtifactStateDeleteResult{
		Status:        assistantwire.ArtifactStateStatusPendingConfirmation,
		ArtifactID:    assistantwire.ArtifactID(art.ArtifactID),
		Scope:         p.Scope,
		PendingID:     assistantwire.ArtifactStatePendingID(op.PendingID),
		ArtifactTitle: art.Title,
		Key:           p.Key,
		ExpiresAt:     op.ExpiresAt,
	}, nil
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func preflightArtifactStateIfMatch(ctx context.Context, s *db.DB, issuer, ownerSubject, artifactID, scope, key string, ifMatch *int64) error {
	cur, exists, err := s.GetArtifactState(ctx, issuer, ownerSubject, artifactID, scope, key)
	if err != nil {
		return mapArtifactStateDBError(err)
	}
	if (*ifMatch == 0 && !exists) || (*ifMatch > 0 && exists && cur.Revision == *ifMatch) {
		return nil
	}
	if !exists {
		return mapArtifactStateDBError(&db.ArtifactStateConflictError{})
	}
	c := cur
	return mapArtifactStateDBError(&db.ArtifactStateConflictError{Current: &c})
}

func (h *Hub) stagePendingArtifactStateOp(op *pendingArtifactStateOp, now time.Time) (*pendingArtifactStateOp, error) {
	maxPending := h.artifactLimits().MaxPendingDraftsPerOwner
	if maxPending <= 0 {
		maxPending = 20
	}
	h.artifacts.statePendingMu.Lock()
	defer h.artifacts.statePendingMu.Unlock()
	h.pruneExpiredArtifactStateLocked(now)
	if h.artifacts.statePending == nil {
		h.artifacts.statePending = map[string]*pendingArtifactStateOp{}
	}
	if h.artifacts.statePendingByInteraction == nil {
		h.artifacts.statePendingByInteraction = map[string]string{}
	}
	ownerCount := 0
	for _, cur := range h.artifacts.statePending {
		if cur.Issuer == op.Issuer && cur.OwnerSubject == op.OwnerSubject {
			ownerCount++
		}
	}
	if ownerCount >= maxPending {
		return nil, &rpc.Error{Code: "quota_exceeded", Message: "too many pending page data confirmations"}
	}
	h.artifacts.statePending[op.PendingID] = op
	return op, nil
}

func (h *Hub) pruneExpiredArtifactStateLocked(now time.Time) {
	for id, op := range h.artifacts.statePending {
		if !op.ExpiresAt.After(now) {
			delete(h.artifacts.statePending, id)
			if op.InteractionID != "" && h.artifacts.statePendingByInteraction[op.InteractionID] == id {
				delete(h.artifacts.statePendingByInteraction, op.InteractionID)
			}
		}
	}
}

func (h *Hub) busArtifactsStateBindCard(ctx context.Context, c *busConn, p assistantwire.ArtifactStateBindCardParams) (buswire.None, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return buswire.None{}, err
	}
	if h.isMember() {
		var out buswire.None
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsStateBindCard.Name, p, &out); err != nil {
			return buswire.None{}, err
		}
		return out, nil
	}
	return h.handleArtifactsStateBindCard(artifactBusCaller{managerID: c.managerID()}, p)
}

func (h *Hub) handleArtifactsStateBindCard(caller artifactBusCaller, p assistantwire.ArtifactStateBindCardParams) (buswire.None, error) {
	if p.PendingID == "" || p.InteractionID == "" || p.ConfirmLabel == "" || p.DeclineLabel == "" {
		return buswire.None{}, &rpc.Error{Code: "invalid_request", Message: "pending_id, interaction_id, confirm_label and decline_label are required"}
	}
	if h.hubID() == "" {
		return buswire.None{}, errArtifactBusUnavailable()
	}
	now := time.Now().UTC()
	storedMgr := caller.storedManagerID()
	ixID := string(p.InteractionID)

	h.artifacts.statePendingMu.Lock()
	defer h.artifacts.statePendingMu.Unlock()
	h.pruneExpiredArtifactStateLocked(now)
	op, ok := h.artifacts.statePending[string(p.PendingID)]
	if !ok || op.Issuer != h.hubID() || op.SourceManager != storedMgr {
		return buswire.None{}, &rpc.Error{Code: "not_found", Message: "pending page data change not found"}
	}
	if op.InteractionID != "" {
		return buswire.None{}, &rpc.Error{Code: "invalid_state", Message: "confirmation card already bound"}
	}
	if _, taken := h.artifacts.statePendingByInteraction[ixID]; taken {
		return buswire.None{}, &rpc.Error{Code: "invalid_state", Message: "interaction id already bound"}
	}
	op.InteractionID = ixID
	op.QuestionText = p.QuestionText
	op.ConfirmLabel = p.ConfirmLabel
	op.DeclineLabel = p.DeclineLabel
	h.artifacts.statePendingByInteraction[ixID] = op.PendingID
	return buswire.None{}, nil
}

func (h *Hub) busArtifactsStateCancel(ctx context.Context, c *busConn, p assistantwire.ArtifactStateCancelParams) (buswire.None, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return buswire.None{}, err
	}
	if h.isMember() {
		var out buswire.None
		if err := h.forwardArtifactBusRPC(ctx, c, assistantwire.MethodArtifactsStateCancel.Name, p, &out); err != nil {
			return buswire.None{}, err
		}
		return out, nil
	}
	return h.handleArtifactsStateCancel(artifactBusCaller{managerID: c.managerID()}, p)
}

func (h *Hub) handleArtifactsStateCancel(caller artifactBusCaller, p assistantwire.ArtifactStateCancelParams) (buswire.None, error) {
	if p.PendingID == "" {
		return buswire.None{}, &rpc.Error{Code: "invalid_request", Message: "pending_id is required"}
	}
	storedMgr := caller.storedManagerID()
	var clearIxID string
	h.artifacts.statePendingMu.Lock()
	if op, ok := h.artifacts.statePending[string(p.PendingID)]; ok && op.SourceManager == storedMgr {
		clearIxID = op.InteractionID
		delete(h.artifacts.statePending, op.PendingID)
		if op.InteractionID != "" && h.artifacts.statePendingByInteraction[op.InteractionID] == op.PendingID {
			delete(h.artifacts.statePendingByInteraction, op.InteractionID)
		}
	}
	h.artifacts.statePendingMu.Unlock()
	if caller.isRelayed() && clearIxID != "" {
		h.clearRelayedArtifactCard(storedMgr, clearIxID, time.Time{})
	}
	return buswire.None{}, nil
}

func (h *Hub) cancelPendingArtifactStateByInteraction(storedManager, interactionID string) {
	if storedManager == "" || interactionID == "" {
		return
	}
	h.artifacts.statePendingMu.Lock()
	if pendingID, ok := h.artifacts.statePendingByInteraction[interactionID]; ok {
		if op, exists := h.artifacts.statePending[pendingID]; exists && op.SourceManager == storedManager {
			delete(h.artifacts.statePending, pendingID)
			delete(h.artifacts.statePendingByInteraction, interactionID)
		}
	}
	h.artifacts.statePendingMu.Unlock()
}

func (h *Hub) hasPendingArtifactStateInteraction(issuer, storedManager, interactionID string) bool {
	if issuer == "" || storedManager == "" || interactionID == "" {
		return false
	}
	now := time.Now().UTC()
	h.artifacts.statePendingMu.Lock()
	defer h.artifacts.statePendingMu.Unlock()
	h.pruneExpiredArtifactStateLocked(now)
	pendingID, ok := h.artifacts.statePendingByInteraction[interactionID]
	if !ok {
		return false
	}
	op, ok := h.artifacts.statePending[pendingID]
	return ok && op.Issuer == issuer && op.SourceManager == storedManager
}

func (h *Hub) peekPendingArtifactStateByInteraction(issuer, interactionID string, now time.Time) (*pendingArtifactStateOp, bool) {
	h.artifacts.statePendingMu.Lock()
	defer h.artifacts.statePendingMu.Unlock()
	h.pruneExpiredArtifactStateLocked(now)
	pendingID, ok := h.artifacts.statePendingByInteraction[interactionID]
	if !ok {
		return nil, false
	}
	op, ok := h.artifacts.statePending[pendingID]
	if !ok || op.Issuer != issuer {
		return nil, false
	}
	cp := *op
	return &cp, true
}

func (h *Hub) takePendingArtifactStateByInteraction(issuer, interactionID, pendingID string, now time.Time) (*pendingArtifactStateOp, bool) {
	h.artifacts.statePendingMu.Lock()
	defer h.artifacts.statePendingMu.Unlock()
	h.pruneExpiredArtifactStateLocked(now)
	id, ok := h.artifacts.statePendingByInteraction[interactionID]
	if !ok || id != pendingID {
		return nil, false
	}
	op, ok := h.artifacts.statePending[id]
	if !ok || op.Issuer != issuer {
		return nil, false
	}
	delete(h.artifacts.statePending, id)
	delete(h.artifacts.statePendingByInteraction, interactionID)
	return op, true
}

// artifactStateInteractionGate intercepts POST /api/v1/interactions/{id}/resolve when id is a
// Hub-tracked public-read state confirmation card. It enforces live interactive human owner
// admission and applies the staged write/delete only after explicit confirmation.
func (h *Hub) artifactStateInteractionGate(w http.ResponseWriter, r *http.Request, interactionID string, res proto.Resolution) bool {
	if interactionID == "" || h.hubID() == "" {
		return false
	}
	now := time.Now().UTC()
	peek, ok := h.peekPendingArtifactStateByInteraction(h.hubID(), interactionID, now)
	if !ok {
		return false
	}

	caller, s, admitErr := h.admitArtifactHumanOwner(r)
	if admitErr != nil {
		h.writeArtifactAdmissionErr(w, r, admitErr)
		return true
	}
	if caller.OwnerSubject != peek.OwnerSubject {
		h.artifactErr(w, r, http.StatusForbidden, "human_owner_required", "artifacts.human_owner_required")
		return true
	}

	var choice string // "confirm" | "decline"
	if res.Cancel || res.Dismiss {
		choice = "decline"
	} else if len(res.Answers) == 1 {
		var chosen string
		for q, a := range res.Answers {
			if peek.QuestionText == "" || q == peek.QuestionText {
				chosen = a
			}
		}
		switch {
		case chosen != "" && chosen == peek.ConfirmLabel:
			choice = "confirm"
		case chosen != "" && chosen == peek.DeclineLabel:
			choice = "decline"
		}
	}
	if choice == "" {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return true
	}

	op, taken := h.takePendingArtifactStateByInteraction(h.hubID(), interactionID, peek.PendingID, now)
	if !taken {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return true
	}

	ev := assistantwire.ArtifactStateSettledEvent{
		PendingID:      assistantwire.ArtifactStatePendingID(op.PendingID),
		InteractionID:  wireids.InteractionID(op.InteractionID),
		ConversationID: wireids.ConversationID(op.SourceSession),
		ArtifactID:     assistantwire.ArtifactID(op.ArtifactID),
		Scope:          assistantwire.ArtifactStateScope(op.Scope),
		Op:             op.Op,
		Key:            op.Key,
	}

	if choice == "decline" {
		ev.Status = assistantwire.ArtifactStateSettledDeclined
		h.notifyArtifactStateSettled(op, ev)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		var applyErr error
		switch op.Op {
		case assistantwire.ArtifactStateOpSet:
			item, err := s.SetArtifactState(ctx, caller.Issuer, caller.OwnerSubject, op.ArtifactID, db.ArtifactStateWrite{
				Scope:   op.Scope,
				Key:     op.Key,
				Value:   op.Value,
				IfMatch: op.IfMatch,
				By:      db.ArtifactStateByAssistant,
				Limits:  h.artifactStateLimits(),
				Now:     now,
			})
			applyErr = err
			if err == nil {
				wireItem := toWireArtifactStateItem(item, true)
				ev.Item = &wireItem
			}
		case assistantwire.ArtifactStateOpDelete:
			deleted, err := s.DeleteArtifactState(ctx, caller.Issuer, caller.OwnerSubject, op.ArtifactID, db.ArtifactStateDelete{
				Scope:   op.Scope,
				Key:     op.Key,
				IfMatch: op.IfMatch,
				By:      db.ArtifactStateByAssistant,
				Now:     now,
			})
			applyErr = err
			if err == nil {
				ev.Deleted = deleted
			}
		case assistantwire.ArtifactStateOpEnableGuestAppend:
			_, applyErr = s.SetArtifactGuestAppend(ctx, caller.Issuer, caller.OwnerSubject, op.ArtifactID, true, now)
		default:
			applyErr = errors.New("unknown state op")
		}
		if applyErr != nil {
			rpcErr := mapArtifactStateDBError(applyErr)
			ev.Status = assistantwire.ArtifactStateSettledFailed
			var re *rpc.Error
			if errors.As(rpcErr, &re) {
				ev.ErrorCode = re.Code
				ev.ErrorMessage = re.Message
			} else {
				ev.ErrorCode = "unavailable"
				ev.ErrorMessage = "web publishing is temporarily unavailable"
			}
			h.notifyArtifactStateSettled(op, ev)
			h.writeArtifactStateApplyErr(w, r, applyErr)
			return true
		}
		ev.Status = assistantwire.ArtifactStateSettledApplied
		h.notifyArtifactStateSettled(op, ev)
	}

	_, pending := h.pendingInteraction(interactionID)
	if pending && op.SourceManager != "" && h.busConnOf(op.SourceManager) != nil {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, artifactStateInteractionResolveResponse{
		OK:         true,
		Status:     ev.Status,
		ArtifactID: assistantwire.ArtifactID(op.ArtifactID),
		Scope:      assistantwire.ArtifactStateScope(op.Scope),
		Key:        op.Key,
	})
	return true
}

type artifactStateInteractionResolveResponse struct {
	OK         bool                                     `json:"ok"`
	Status     assistantwire.ArtifactStateSettledStatus `json:"status"`
	ArtifactID assistantwire.ArtifactID                 `json:"artifact_id"`
	Scope      assistantwire.ArtifactStateScope         `json:"scope"`
	Key        string                                   `json:"key"`
}

func (h *Hub) writeArtifactStateApplyErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, db.ErrArtifactStateLocked):
		h.artifactErr(w, r, http.StatusForbidden, "state_locked", "artifacts.state_locked")
	case errors.Is(err, db.ErrArtifactStateConflict):
		h.artifactErr(w, r, http.StatusConflict, "conflict", "artifacts.state_conflict")
	case errors.Is(err, db.ErrArtifactStateQuotaExceeded):
		h.artifactErr(w, r, http.StatusConflict, "quota_exceeded", "artifacts.quota_exceeded")
	case errors.Is(err, db.ErrArtifactStateValueTooLarge):
		h.artifactErr(w, r, http.StatusRequestEntityTooLarge, "value_too_large", "artifacts.state_value_too_large")
	case errors.Is(err, db.ErrArtifactNotFound):
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
	default:
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
	}
}

func (h *Hub) notifyArtifactStateSettled(op *pendingArtifactStateOp, ev assistantwire.ArtifactStateSettledEvent) {
	if op == nil || op.SourceManager == "" {
		return
	}
	if memberHubID, memberMgrID, relayed := parseArtifactPeerManagerKey(op.SourceManager); relayed {
		if op.InteractionID != "" {
			h.clearRelayedArtifactCard(op.SourceManager, op.InteractionID, time.Time{})
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = h.meshCall(ctx, memberHubID, meshMethodArtifactsStateSettled, meshArtifactStateSettled{
				ManagerID: memberMgrID,
				Event:     ev,
			}, nil)
		}()
		return
	}
	_ = h.notifyBus(op.SourceManager, assistantwire.EventArtifactStateSettled, ev)
}

func (h *Hub) meshHandleArtifactsStateSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	if !h.isMember() || from == "" || from != h.centerID() {
		return nil, &rpc.Error{Code: "forbidden", Message: "unauthorized state settlement"}
	}
	var req meshArtifactStateSettled
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, &rpc.Error{Code: "invalid_request", Message: "invalid state settlement payload"}
	}
	_ = h.notifyBus(req.ManagerID, assistantwire.EventArtifactStateSettled, req.Event)
	return map[string]any{"ok": true}, nil
}
