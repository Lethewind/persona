package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	shareDelegationTurnTTL   = 30 * time.Minute
	shareDelegationMaxClaims = 16
	sharePlanGrantTTL        = 5 * time.Minute
	sharePlanMaxGrants       = 64
	turnStartProofTTL        = 60 * time.Second
	turnStartProofMaxEntries = 2048
)

type shareDelegationStore interface {
	PutShareDelegationTurn(ctx context.Context, rawToken string, turn db.ShareDelegationTurn) error
	RevokeShareDelegationTurn(ctx context.Context, rawToken string) error
	VerifyShareDelegationTurn(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (db.ShareDelegationTurnIdentity, bool, error)
	PutSharePlanStartGrants(ctx context.Context, grants []db.SharePlanStartGrant) error
	ConsumeSharePlanStartGrant(ctx context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (db.ShareDelegationTurnIdentity, bool, error)
}

func (h *Hub) shareDelegationStore() shareDelegationStore {
	s, _ := h.store.(shareDelegationStore)
	return s
}

type shareTurnTokenKey struct{}
type shareTurnStartProofKey struct{}
type sharePlanStartProofKey struct{}
type verifiedDelegatedShareKey struct{}
type legacyTodoStartKey struct{}
type allowTodoCreationIDKey struct{}

type verifiedDelegatedShare struct {
	Caller    devicewire.Caller
	Authority devicewire.ShareAuthority
	Mode      devicewire.ShareCreationMode
}

func withShareTurnToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, shareTurnTokenKey{}, token)
}

func shareTurnTokenOf(ctx context.Context) string {
	tok, _ := ctx.Value(shareTurnTokenKey{}).(string)
	return tok
}

func withShareTurnStartProof(r *http.Request, proof string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), shareTurnStartProofKey{}, proof))
}

func shareTurnStartProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(shareTurnStartProofKey{}).(string)
	return proof
}

func withSharePlanStartProof(r *http.Request, proof string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sharePlanStartProofKey{}, proof))
}

func sharePlanStartProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(sharePlanStartProofKey{}).(string)
	return proof
}

func withVerifiedDelegatedShare(ctx context.Context, res devicewire.ShareVerifyDelegationResult) context.Context {
	return context.WithValue(ctx, verifiedDelegatedShareKey{}, verifiedDelegatedShare{
		Caller:    res.Caller,
		Authority: res.Authority,
		Mode:      res.Mode,
	})
}

func verifiedDelegatedShareOf(ctx context.Context) (verifiedDelegatedShare, bool) {
	v, ok := ctx.Value(verifiedDelegatedShareKey{}).(verifiedDelegatedShare)
	return v, ok
}

func withLegacyTodoStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyTodoStartKey{}, true)
}

func isLegacyTodoStart(ctx context.Context) bool {
	v, _ := ctx.Value(legacyTodoStartKey{}).(bool)
	return v
}

func withAllowTodoCreationID(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowTodoCreationIDKey{}, true)
}

func isAllowTodoCreationID(ctx context.Context) bool {
	v, _ := ctx.Value(allowTodoCreationIDKey{}).(bool)
	return v
}

type turnStartProofEntry struct {
	managerID string
	planID    string
	tokenHash string
	caller    devicewire.Caller
	expiresAt time.Time
}

type turnStartProofBook struct {
	mu      sync.Mutex
	entries map[string]turnStartProofEntry
}

func (b *turnStartProofBook) mintEntry(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	if managerID == "" || tokenHash == "" || caller.Kind != devicewire.CallerKindDevice || caller.OwnerSubject == "" {
		return ""
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]turnStartProofEntry{}
	}
	for k, e := range b.entries {
		if !e.expiresAt.After(now) {
			delete(b.entries, k)
		}
	}
	if len(b.entries) >= turnStartProofMaxEntries {
		oldestKey := ""
		var oldestAt time.Time
		for k, e := range b.entries {
			if oldestKey == "" || e.expiresAt.Before(oldestAt) {
				oldestKey, oldestAt = k, e.expiresAt
			}
		}
		if oldestKey != "" {
			delete(b.entries, oldestKey)
		}
	}
	token := rand.Text() + rand.Text()
	b.entries[token] = turnStartProofEntry{
		managerID: managerID,
		planID:    planID,
		tokenHash: tokenHash,
		caller:    caller,
		expiresAt: now.Add(turnStartProofTTL),
	}
	return token
}

func (b *turnStartProofBook) mint(managerID, tokenHash string, caller devicewire.Caller) string {
	return b.mintEntry(managerID, "", tokenHash, caller)
}

func (b *turnStartProofBook) mintPlan(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	if planID == "" {
		return ""
	}
	return b.mintEntry(managerID, planID, tokenHash, caller)
}

func (b *turnStartProofBook) consume(token, managerID string) (turnStartProofEntry, bool) {
	if token == "" || managerID == "" {
		return turnStartProofEntry{}, false
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[token]
	if !ok {
		return turnStartProofEntry{}, false
	}
	if !e.expiresAt.After(now) {
		delete(b.entries, token)
		return turnStartProofEntry{}, false
	}
	if e.managerID != managerID || e.planID != "" {
		return turnStartProofEntry{}, false
	}
	delete(b.entries, token)
	return e, true
}

func (b *turnStartProofBook) consumePlan(token, managerID, planID string) (turnStartProofEntry, bool) {
	if token == "" || managerID == "" || planID == "" {
		return turnStartProofEntry{}, false
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[token]
	if !ok {
		return turnStartProofEntry{}, false
	}
	if !e.expiresAt.After(now) {
		delete(b.entries, token)
		return turnStartProofEntry{}, false
	}
	if e.managerID != managerID || e.planID == "" || e.planID != planID {
		return turnStartProofEntry{}, false
	}
	delete(b.entries, token)
	return e, true
}

func (b *turnStartProofBook) delete(token string) {
	if token == "" {
		return
	}
	b.mu.Lock()
	delete(b.entries, token)
	b.mu.Unlock()
}

func (h *Hub) mintTurnStartProof(managerID, tokenHash string, caller devicewire.Caller) string {
	return h.shareTurnProofs.mint(managerID, tokenHash, caller)
}

func (h *Hub) deleteTurnStartProof(token string) {
	h.shareTurnProofs.delete(token)
}

func (h *Hub) mintPlanStartProof(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	return h.shareTurnProofs.mintPlan(managerID, planID, tokenHash, caller)
}

func (h *Hub) deletePlanStartProof(token string) {
	h.shareTurnProofs.delete(token)
}

func isShareCatalogRoute(r *http.Request) bool {
	if r == nil {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/sessions/")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, "/share-catalog")
	if !ok || rest == "" {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

func isShareClaimRoute(r *http.Request) bool {
	if r == nil {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/sessions/")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, "/ownership-claim")
	if !ok || rest == "" {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

func (h *Hub) admitOwnerDevice(r *http.Request) (devicewire.Caller, string, bool) {
	p, ok := r.Context().Value(principalKey{}).(principal)
	if !ok || p.ID == "" || p.Role != roleFull || h.store == nil || h.isMember() {
		return devicewire.Caller{}, "", false
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 {
		return devicewire.Caller{}, "", false
	}
	hash := hashToken(strings.TrimPrefix(auth, "Bearer "))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	token, err := h.store.DeviceTokenByHash(ctx, hash)
	if err != nil || token == nil || token.ID != p.ID || token.Role != roleFull || token.Kind == "link" {
		return devicewire.Caller{}, "", false
	}
	s := h.ownerAuthStore()
	if s == nil {
		return devicewire.Caller{}, "", false
	}
	binding, release, err := s.AdmitOwner(ctx, h.hubID(), hash)
	if err != nil || binding.Subject == nil || *binding.Subject == "" || binding.Revision < 1 {
		if release != nil {
			release()
		}
		return devicewire.Caller{}, "", false
	}
	release()
	return devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          h.hubID(),
		CredentialID:    devicewire.CredentialID(binding.CredentialID),
		OwnerSubject:    *binding.Subject,
		BindingRevision: binding.Revision,
		AdmissionID:     devicewire.AdmissionID(rand.Text()),
	}, hash, true
}

func (h *Hub) verifyShareDelegation(ctx context.Context, managerID, machineID string, req devicewire.ShareDelegationRequest) devicewire.ShareVerifyDelegationResult {
	var zero devicewire.ShareVerifyDelegationResult
	if h.isMember() || managerID == "" || machineID == "" || h.machineOwner(machineID) != managerID || h.machineUntrusted(machineID) || h.isRevokedID(machineID) || h.localMachine(machineID) == nil {
		return zero
	}
	delStore := h.shareDelegationStore()
	routeStore := h.shareRoutingStore()
	issuer := h.hubID()
	if delStore == nil || routeStore == nil || issuer == "" || req.Token == "" {
		return zero
	}
	var (
		ident db.ShareDelegationTurnIdentity
		ok    bool
		err   error
		mode  devicewire.ShareCreationMode
	)
	switch req.Kind {
	case devicewire.ShareDelegationTurnCandidate:
		if req.ConversationMachine == "" || req.ConversationSession == "" || req.ClientMsgID == "" {
			return zero
		}
		ident, ok, err = delStore.VerifyShareDelegationTurn(
			ctx,
			req.Token,
			managerID,
			string(req.ConversationMachine),
			string(req.ConversationSession),
			string(req.ClientMsgID),
			issuer,
		)
		mode = devicewire.ShareCreationCandidate
	case devicewire.ShareDelegationPlanStart:
		if !req.PlanID.Valid() || req.TaskIndex < 0 || req.TodoID == "" {
			return zero
		}
		ident, ok, err = delStore.ConsumeSharePlanStartGrant(
			ctx,
			req.Token,
			managerID,
			string(req.PlanID),
			req.TaskIndex,
			string(req.TodoID),
			issuer,
			machineID,
		)
		mode = devicewire.ShareCreationDirect
	default:
		return zero
	}
	if err != nil || !ok {
		return zero
	}
	route, err := routeStore.ShareRouting(ctx, issuer, machineID, managerID)
	if err != nil {
		return zero
	}
	return devicewire.ShareVerifyDelegationResult{
		Verified: true,
		Caller: devicewire.Caller{
			Kind:            devicewire.CallerKindDevice,
			Issuer:          ident.Issuer,
			CredentialID:    devicewire.CredentialID(ident.CredentialID),
			OwnerSubject:    ident.OwnerSubject,
			BindingRevision: ident.BindingRevision,
			AdmissionID:     devicewire.AdmissionID(ident.AdmissionID),
		},
		Authority: route.Authority,
		Mode:      mode,
	}
}

func rawParamsHaveResume(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return true
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return true
	}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return true
		}
		key, ok := ktok.(string)
		if !ok {
			return true
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return true
		}
		if strings.EqualFold(key, "resume_session_id") {
			var resume string
			if err := json.Unmarshal(val, &resume); err != nil || resume != "" {
				return true
			}
		}
	}
	return false
}

func (h *Hub) busShareBindTurn(ctx context.Context, c *busConn, p assistantwire.ShareBindTurnParams) (assistantwire.ShareBindTurnResult, error) {
	var zero assistantwire.ShareBindTurnResult
	if h.isMember() || c == nil || c.ident.ID == "" || p.Proof == "" || p.ConversationMachine == "" || p.ConversationSession == "" || p.ClientMsgID == "" {
		return zero, nil
	}
	entry, ok := h.shareTurnProofs.consume(p.Proof, c.ident.ID)
	if !ok {
		return zero, nil
	}
	authStore := h.ownerAuthStore()
	delStore := h.shareDelegationStore()
	issuer := h.hubID()
	if authStore == nil || delStore == nil || issuer == "" || entry.caller.Issuer != issuer {
		return zero, nil
	}
	binding, release, err := authStore.AdmitOwner(ctx, issuer, entry.tokenHash)
	if err != nil {
		return zero, nil
	}
	release()
	if binding.Subject == nil || binding.CredentialID != string(entry.caller.CredentialID) ||
		*binding.Subject != entry.caller.OwnerSubject || binding.Revision != entry.caller.BindingRevision {
		return zero, nil
	}
	rawTok := rand.Text() + rand.Text()
	err = delStore.PutShareDelegationTurn(ctx, rawTok, db.ShareDelegationTurn{
		ManagerID:           c.ident.ID,
		ConversationMachine: string(p.ConversationMachine),
		ConversationSession: string(p.ConversationSession),
		ClientMsgID:         string(p.ClientMsgID),
		Issuer:              entry.caller.Issuer,
		CredentialID:        string(entry.caller.CredentialID),
		OwnerSubject:        entry.caller.OwnerSubject,
		BindingRevision:     entry.caller.BindingRevision,
		AdmissionID:         string(entry.caller.AdmissionID),
		MaxClaims:           shareDelegationMaxClaims,
		ExpiresAt:           time.Now().UTC().Add(shareDelegationTurnTTL),
	})
	if err != nil {
		return zero, nil
	}
	return assistantwire.ShareBindTurnResult{
		Bound:  true,
		Token:  rawTok,
		Caller: entry.caller,
	}, nil
}

func (h *Hub) busShareIssuePlanGrants(ctx context.Context, c *busConn, p assistantwire.ShareIssuePlanGrantsParams) (assistantwire.ShareIssuePlanGrantsResult, error) {
	var zero assistantwire.ShareIssuePlanGrantsResult
	if h.isMember() || c == nil || c.ident.ID == "" || p.Proof == "" || !p.PlanID.Valid() || len(p.Items) == 0 || len(p.Items) > sharePlanMaxGrants {
		return zero, nil
	}
	entry, ok := h.shareTurnProofs.consumePlan(p.Proof, c.ident.ID, string(p.PlanID))
	if !ok {
		return zero, nil
	}
	authStore := h.ownerAuthStore()
	delStore := h.shareDelegationStore()
	issuer := h.hubID()
	if authStore == nil || delStore == nil || issuer == "" || entry.caller.Issuer != issuer {
		return zero, nil
	}
	binding, release, err := authStore.AdmitOwner(ctx, issuer, entry.tokenHash)
	if err != nil {
		return zero, nil
	}
	release()
	if binding.Subject == nil || binding.CredentialID != string(entry.caller.CredentialID) ||
		*binding.Subject != entry.caller.OwnerSubject || binding.Revision != entry.caller.BindingRevision {
		return zero, nil
	}
	// Cross-owner guard (Option B): if the plan recorded an originator and a
	// different owner clicked Start, refuse direct grant issuance without blocking start.
	if (p.OriginIssuer != "" || p.OriginOwnerSubject != "") &&
		(p.OriginIssuer != issuer || p.OriginOwnerSubject != *binding.Subject) {
		return assistantwire.ShareIssuePlanGrantsResult{Issued: false, Reason: "origin_mismatch"}, nil
	}
	expiresAt := time.Now().UTC().Add(sharePlanGrantTTL)
	seen := make(map[int]bool, len(p.Items))
	dbGrants := make([]db.SharePlanStartGrant, 0, len(p.Items))
	wireGrants := make([]assistantwire.ShareIssuedPlanGrant, 0, len(p.Items))
	for _, it := range p.Items {
		if it.TaskIndex < 0 || it.TodoID == "" || seen[it.TaskIndex] {
			return zero, nil
		}
		seen[it.TaskIndex] = true
		rawTok := rand.Text() + rand.Text()
		dbGrants = append(dbGrants, db.SharePlanStartGrant{
			RawToken:        rawTok,
			ManagerID:       c.ident.ID,
			PlanID:          string(p.PlanID),
			TaskIndex:       it.TaskIndex,
			TodoID:          string(it.TodoID),
			Issuer:          entry.caller.Issuer,
			CredentialID:    string(entry.caller.CredentialID),
			OwnerSubject:    entry.caller.OwnerSubject,
			BindingRevision: entry.caller.BindingRevision,
			AdmissionID:     string(entry.caller.AdmissionID),
			ExpiresAt:       expiresAt,
		})
		wireGrants = append(wireGrants, assistantwire.ShareIssuedPlanGrant{
			TaskIndex: it.TaskIndex,
			TodoID:    it.TodoID,
			Token:     rawTok,
			ExpiresAt: expiresAt,
		})
	}
	if err := delStore.PutSharePlanStartGrants(ctx, dbGrants); err != nil {
		return zero, nil
	}
	return assistantwire.ShareIssuePlanGrantsResult{
		Issued: true,
		Grants: wireGrants,
	}, nil
}

func (h *Hub) busShareVerifyDelegation(ctx context.Context, c *busConn, p devicewire.ShareVerifyDelegationParams) (devicewire.ShareVerifyDelegationResult, error) {
	if c == nil || c.ident.ID == "" {
		return devicewire.ShareVerifyDelegationResult{}, nil
	}
	return h.verifyShareDelegation(ctx, c.ident.ID, string(p.MachineID), p.Delegation), nil
}

func init() {
	handleTypedBus(assistantwire.ShareBindTurnMethod, "invalid share turn bind: ", (*Hub).busShareBindTurn)
	handleTypedBus(assistantwire.ShareIssuePlanGrantsMethod, "invalid share plan grants issue: ", (*Hub).busShareIssuePlanGrants)
	handleTypedBus(devicewire.ShareVerifyDelegationMethod, "invalid share delegation verify: ", (*Hub).busShareVerifyDelegation)
}
