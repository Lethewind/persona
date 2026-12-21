package agentprefs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agentsUnreadPromotedKey  = "agents.unread_promoted"
	maxUnreadPromotedEntries = 2048
	promotedStoreTimeout     = 5 * time.Second
	promotedRetryCooldown    = 3 * time.Second
)

type unreadPromoteEntry struct {
	MachineID     string    `json:"machine_id"`
	SessionID     string    `json:"session_id"`
	PromotedAt    time.Time `json:"promoted_at"`
	TurnUpdatedAt time.Time `json:"turn_updated_at,omitempty"`
	Revision      int64     `json:"revision,omitempty"`
}

func unreadPromoteKey(machine, session string) string {
	// PostgreSQL jsonb rejects NUL bytes in object keys.
	return strconv.Itoa(len(machine)) + ":" + machine + session
}

func (c *Component) now() time.Time {
	if c.clock != nil {
		return c.clock().UTC().Round(0)
	}
	return time.Now().UTC().Round(0)
}

func (c *Component) canonMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if machine == "" || c.canonical == nil {
		return machine
	}
	if canon := strings.TrimSpace(c.canonical(machine)); canon != "" {
		return canon
	}
	return machine
}

func (c *Component) lookupLiveSession(ctx context.Context, canonMid, sid string) (proto.Session, bool) {
	if c.liveSession != nil {
		return c.liveSession(canonMid, sid)
	}
	return c.host.Session(ctx, canonMid, sid)
}

// ParseSeenObservedAt decodes an optional server-issued turn updated_at from a POST /seen body.
func (*Component) ParseSeenObservedAt(body io.Reader) time.Time {
	return ParseSeenObservedAt(body)
}

// ParseSeenObservedAt decodes an optional server-issued turn updated_at from a POST /seen body.
func ParseSeenObservedAt(body io.Reader) time.Time {
	if body == nil {
		return time.Time{}
	}
	raw, err := io.ReadAll(io.LimitReader(body, 4096))
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return time.Time{}
	}
	var payload struct {
		ObservedAt time.Time `json:"observed_at,omitzero"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.ObservedAt.IsZero() {
		return time.Time{}
	}
	return payload.ObservedAt.Round(0)
}

// StaleSeenReceiptFor reports whether a receipt carrying observedAt is stale against the live
// rowUpdatedAt or against a newer promoted turn, or carries a timestamp while authoritative
// inventory is unavailable (fail closed so delayed receipts never stamp seen_at over unseen turns).
func (c *Component) StaleSeenReceiptFor(machine, session string, observedAt []time.Time, rowUpdatedAt time.Time, rowPresent bool) (time.Time, bool) {
	var obs time.Time
	if len(observedAt) > 0 {
		obs = observedAt[0].Round(0)
	}
	if obs.IsZero() {
		return time.Time{}, false
	}
	if !rowPresent {
		return obs, true
	}
	if StaleSeenReceipt(obs, rowUpdatedAt) {
		return obs, true
	}
	canon := c.canonMachine(machine)
	if snap := c.promotedSnap.Load(); snap != nil && canon != "" && session != "" {
		if e, ok := (*snap)[unreadPromoteKey(canon, session)]; ok && !e.TurnUpdatedAt.IsZero() && e.TurnUpdatedAt.Round(0).After(obs) {
			return obs, true
		}
	}
	return obs, false
}

// StaleSeenReceipt reports whether a receipt carrying observedAt describes a turn strictly older
// than rowUpdatedAt and must be dropped before updating seen_at or clearing promotions.
func StaleSeenReceipt(observedAt, rowUpdatedAt time.Time) bool {
	return !observedAt.IsZero() && !rowUpdatedAt.IsZero() && rowUpdatedAt.Round(0).After(observedAt.Round(0))
}

// LoadPromoted warms per-session Unread promotions from the settings store.
func (c *Component) LoadPromoted(ctx context.Context) {
	if c.host.Store() == nil {
		return
	}
	c.promotedWriteMu.Lock()
	defer c.promotedWriteMu.Unlock()
	_ = c.loadPromotedLocked(ctx)
}

func (c *Component) loadPromotedLocked(ctx context.Context) error {
	if c.promotedSnap.Load() != nil {
		return nil
	}
	m := map[string]unreadPromoteEntry{}
	if st := c.host.Store(); st != nil {
		rctx, cancel := context.WithTimeout(ctx, promotedStoreTimeout)
		_, err := st.Setting(rctx, agentsUnreadPromotedKey, &m)
		cancel()
		if err != nil {
			return err
		}
	}
	if m == nil {
		m = map[string]unreadPromoteEntry{}
	}
	trimPromotedCap(m, "", c.now())
	c.promotedSnap.Store(&m)
	return nil
}

func (c *Component) promotedReady() bool {
	return c.host.Store() == nil || c.promotedSnap.Load() != nil
}

func (c *Component) retryPromotedLoad() {
	if c.promotedReady() {
		return
	}
	nowNano := c.now().UnixNano()
	if retryAfter := c.promotedRetryAt.Load(); retryAfter != 0 && nowNano < retryAfter {
		return
	}
	if !c.promotedRetrying.CompareAndSwap(false, true) {
		return
	}
	baseCtx := c.host.RunCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		defer c.promotedRetrying.Store(false)
		c.promotedWriteMu.Lock()
		wasLoaded := c.promotedSnap.Load() != nil
		err := c.loadPromotedLocked(baseCtx)
		nowLoaded := c.promotedSnap.Load() != nil
		c.promotedWriteMu.Unlock()
		if err != nil {
			c.promotedRetryAt.Store(c.now().Add(promotedRetryCooldown).UnixNano())
			return
		}
		c.promotedRetryAt.Store(0)
		// Republish only lists a fail-open answer decided; a list no answer read is already what the load would tell.
		if !wasLoaded && nowLoaded && c.promotedFailOpen.Swap(false) {
			c.host.UnreadChanged(true)
		}
	}()
}

// IsUnreadPromoted reports whether (machine, session) has an active promotion that vetoes all
// quiet and auto-settle rules. Reads are lock-free against an immutable snapshot so DB writes
// never stall fleet-wide publication. While backed by a store whose promotions failed to load,
// this fails open (true) and schedules a cooldown-bounded retry.
func (c *Component) IsUnreadPromoted(machine, session string, seenAt, updatedAt time.Time) bool {
	machine = c.canonMachine(machine)
	if machine == "" || session == "" || assistantwire.ValidateSubagentStartField(session, 256, "session_id") != nil {
		return false
	}
	snap := c.promotedSnap.Load()
	if snap == nil {
		if c.host.Store() != nil {
			c.promotedFailOpen.Store(true)
			c.retryPromotedLoad()
			return true
		}
		return false
	}
	e, ok := (*snap)[unreadPromoteKey(machine, session)]
	if !ok {
		return false
	}
	seenAt = seenAt.Round(0)
	updatedAt = updatedAt.Round(0)
	// Under keep_seen_unread, viewing the promoted turn keeps it promoted in Unread until a newer turn arrives.
	if !seenAt.IsZero() && (!c.KeepSeenUnread() || (!updatedAt.IsZero() && updatedAt.After(seenAt))) {
		if !seenAt.Before(e.PromotedAt) {
			return false
		}
		if !updatedAt.IsZero() && !seenAt.Before(updatedAt) {
			return false
		}
	}
	return true
}

// PromotedMatcher returns a per-machine predicate suitable for fleetinventory.UnreadQuietContext.
func (c *Component) PromotedMatcher(machine string) func(sessionID string, seenAt, updatedAt time.Time) bool {
	canon := c.canonMachine(machine)
	return func(sessionID string, seenAt, updatedAt time.Time) bool {
		return c.IsUnreadPromoted(canon, sessionID, seenAt, updatedAt)
	}
}

// PinnedMatcher returns a per-machine session-pin predicate from the hub's latest Pins snapshot.
func (c *Component) PinnedMatcher(machine string) func(sessionID string) bool {
	pins := c.PinsNow()
	if len(pins.Sessions) == 0 {
		return nil
	}
	canon := c.canonMachine(machine)
	var set map[string]struct{}
	for _, entry := range pins.Sessions {
		mid, sid, ok := strings.Cut(entry, "/")
		if !ok || sid == "" || c.canonMachine(mid) != canon {
			continue
		}
		if set == nil {
			set = make(map[string]struct{}, 4)
		}
		set[sid] = struct{}{}
	}
	if len(set) == 0 {
		return nil
	}
	return func(sessionID string) bool {
		_, ok := set[sessionID]
		return ok
	}
}

// ProjectQuietUnread projects list under c's UnreadQuietPolicy, records currently folded rows
// for auto-promote on owner reply, and returns any pending settle deadline.
func (c *Component) ProjectQuietUnread(
	machine string,
	list []proto.Session,
	now time.Time,
	ownerMsgAt func(id string) (time.Time, bool),
	protectedAssistant func(id string) (protected bool, known bool),
) time.Time {
	canon := c.canonMachine(machine)
	if !c.promotedReady() {
		c.retryPromotedLoad()
	}
	pol := c.UnreadQuietPolicy()
	qctx := fleetinventory.NewUnreadQuietContext(
		now,
		pol,
		ownerMsgAt,
		c.PromotedMatcher(canon),
		c.PinnedMatcher(canon),
		protectedAssistant,
	).WithDelivery(c.deliveryMatcher(canon))
	folded := fleetinventory.ProjectUnreadQuiet(list, qctx)
	if !pol.Any() && c.BroadHideAgentIntroducedUnread() {
		for i := range list {
			row := &list[i]
			if row.State == proto.StateUnread && row.IsAgentIntroduced() && !c.IsUnreadPromoted(canon, row.SessionID, row.SeenAt, row.UpdatedAt) {
				folded = append(folded, row.SessionID)
			}
		}
	}
	c.NoteFolded(canon, folded)
	return fleetinventory.UnreadSettleDue(list, qctx)
}

func trimPromotedCap(next map[string]unreadPromoteEntry, keepKey string, now time.Time) {
	if len(next) <= maxUnreadPromotedEntries {
		return
	}
	cutoff := now.Add(-90 * 24 * time.Hour)
	for k, v := range next {
		if k != keepKey && !v.PromotedAt.IsZero() && v.PromotedAt.Before(cutoff) {
			delete(next, k)
		}
	}
	if len(next) <= maxUnreadPromotedEntries {
		return
	}
	keys := make([]string, 0, len(next))
	for k := range next {
		if k != keepKey {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		if cmpAt := next[a].PromotedAt.Compare(next[b].PromotedAt); cmpAt != 0 {
			return cmpAt
		}
		return strings.Compare(a, b)
	})
	for i := 0; len(next) > maxUnreadPromotedEntries && i < len(keys); i++ {
		delete(next, keys[i])
	}
}

// SetUnreadPromoted persists or clears a per-session Unread promotion and triggers a list republish.
func (c *Component) SetUnreadPromoted(ctx context.Context, machine, session string, promoted bool, rev int64) (time.Time, error) {
	if machine == "" || session == "" {
		return time.Time{}, errors.New("machine_id and session_id are required")
	}
	if err := assistantwire.ValidateSubagentStartField(machine, 128, "machine_id"); err != nil {
		return time.Time{}, err
	}
	if err := assistantwire.ValidateSubagentStartField(session, 256, "session_id"); err != nil {
		return time.Time{}, err
	}
	machine = c.canonMachine(machine)
	if err := assistantwire.ValidateSubagentStartField(machine, 128, "machine_id"); err != nil {
		return time.Time{}, err
	}
	st := c.host.Store()
	if st == nil {
		return time.Time{}, errors.New("Unread promotion needs a database")
	}
	var turnUpdatedAt time.Time
	if promoted {
		if row, ok := c.lookupLiveSession(ctx, machine, session); ok && !row.UpdatedAt.IsZero() {
			turnUpdatedAt = row.UpdatedAt.UTC().Round(0)
		}
	}
	key := unreadPromoteKey(machine, session)
	var promotedAt time.Time

	c.promotedWriteMu.Lock()
	if err := c.loadPromotedLocked(ctx); err != nil {
		c.promotedWriteMu.Unlock()
		return time.Time{}, err
	}
	now := c.now()
	cur := *c.promotedSnap.Load()
	next := make(map[string]unreadPromoteEntry, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	changed := false
	if promoted {
		prev, existed := next[key]
		if existed && ((rev != 0 && prev.Revision == rev) || (rev == 0 && !prev.PromotedAt.IsZero() && now.Equal(prev.PromotedAt) && prev.TurnUpdatedAt.Equal(turnUpdatedAt))) {
			promotedAt = prev.PromotedAt
		} else {
			if rev == 0 {
				rev = prev.Revision
			}
			promotedAt = now
			next[key] = unreadPromoteEntry{
				MachineID:     machine,
				SessionID:     session,
				PromotedAt:    promotedAt,
				TurnUpdatedAt: turnUpdatedAt,
				Revision:      rev,
			}
			changed = true
		}
	} else if _, existed := next[key]; existed {
		delete(next, key)
		changed = true
	}
	if changed {
		trimPromotedCap(next, key, now)
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), promotedStoreTimeout)
		err := st.PutSetting(wctx, agentsUnreadPromotedKey, next)
		cancel()
		if err != nil {
			c.promotedWriteMu.Unlock()
			return time.Time{}, err
		}
		c.promotedSnap.Store(&next)
	}
	c.promotedWriteMu.Unlock()
	if changed {
		c.host.UnreadChanged(true)
	}
	return promotedAt, nil
}

func (c *Component) ensureKeepSeenReady(ctx context.Context) bool {
	if c.sharedKeepSeen.Load() != 0 || c.keepSeenLoaded.Load() {
		return true
	}
	st := c.host.Store()
	if st == nil {
		return true
	}
	var keepSeen bool
	rctx, cancel := context.WithTimeout(ctx, promotedStoreTimeout)
	_, err := st.Setting(rctx, agentsKeepSeenUnreadKey, &keepSeen)
	cancel()
	if err != nil {
		return false
	}
	c.backgroundMu.Lock()
	if !c.keepSeenLoaded.Load() {
		c.localKeepSeen.Store(keepSeen)
		c.keepSeenLoaded.Store(true)
	}
	c.backgroundMu.Unlock()
	return true
}

// ClearUnreadPromoted removes a session's promotion once it is marked seen at seenAt (for turn
// observedAt when known), avoiding store writes when not promoted or when keep_seen_unread retains
// read rows, and preserving any newer promotion or newer turn.
func (c *Component) ClearUnreadPromoted(ctx context.Context, machine, session string, seenAt, observedAt time.Time) {
	if !c.ensureKeepSeenReady(ctx) || c.KeepSeenUnread() {
		return
	}
	machine = c.canonMachine(machine)
	if machine == "" || session == "" || assistantwire.ValidateSubagentStartField(session, 256, "session_id") != nil {
		return
	}
	seenAt = seenAt.Round(0)
	observedAt = observedAt.Round(0)
	key := unreadPromoteKey(machine, session)
	if snap := c.promotedSnap.Load(); snap != nil {
		e, exists := (*snap)[key]
		if !exists || (!seenAt.IsZero() && seenAt.Before(e.PromotedAt)) ||
			(!observedAt.IsZero() && !e.TurnUpdatedAt.IsZero() && e.TurnUpdatedAt.Round(0).After(observedAt)) {
			return
		}
	}
	st := c.host.Store()
	c.promotedWriteMu.Lock()
	defer c.promotedWriteMu.Unlock()
	if err := c.loadPromotedLocked(ctx); err != nil {
		return
	}
	cur := *c.promotedSnap.Load()
	e, still := cur[key]
	if !still || (!seenAt.IsZero() && seenAt.Before(e.PromotedAt)) ||
		(!observedAt.IsZero() && !e.TurnUpdatedAt.IsZero() && e.TurnUpdatedAt.Round(0).After(observedAt)) {
		return
	}
	next := make(map[string]unreadPromoteEntry, len(cur))
	for k, v := range cur {
		if k != key {
			next[k] = v
		}
	}
	if st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), promotedStoreTimeout)
		err := st.PutSetting(wctx, agentsUnreadPromotedKey, next)
		cancel()
		if err != nil {
			return
		}
	}
	c.promotedSnap.Store(&next)
}

// NoteFolded records the session IDs currently quiet-folded for machine on the last list publish.
func (c *Component) NoteFolded(machine string, sessionIDs []string) {
	machine = c.canonMachine(machine)
	if machine == "" {
		return
	}
	c.foldedMu.Lock()
	defer c.foldedMu.Unlock()
	if len(sessionIDs) == 0 {
		delete(c.folded, machine)
		return
	}
	if c.folded == nil {
		c.folded = map[string]map[string]struct{}{}
	}
	set := make(map[string]struct{}, len(sessionIDs))
	for _, id := range sessionIDs {
		set[id] = struct{}{}
	}
	c.folded[machine] = set
}

// IsFolded reports whether (machine, session) was quiet-folded on the last list publish. Callers
// capture this before mutating engagement so a concurrent publish cannot drop folded membership.
func (c *Component) IsFolded(machine, session string) bool {
	machine = c.canonMachine(machine)
	if machine == "" || session == "" {
		return false
	}
	c.foldedMu.RLock()
	_, folded := c.folded[machine][session]
	c.foldedMu.RUnlock()
	return folded
}

// PromoteCaptured promotes (machine, session) when wasFolded is true (captured before engagement mutation).
func (c *Component) PromoteCaptured(ctx context.Context, machine, session string, wasFolded bool) bool {
	if !wasFolded {
		return false
	}
	_, err := c.SetUnreadPromoted(ctx, machine, session, true, 0)
	return err == nil
}

// PromoteIfFolded automatically promotes a currently folded/settled session when the owner sends
// a new message in Persona. Non-folded sessions return false with zero store writes.
func (c *Component) PromoteIfFolded(ctx context.Context, machine, session string) bool {
	return c.PromoteCaptured(ctx, machine, session, c.IsFolded(machine, session))
}

func (c *Component) liveActiveSession(ctx context.Context, canonMid, sid string) (proto.Session, bool) {
	row, ok := c.lookupLiveSession(ctx, canonMid, sid)
	if !ok || row.IsDeleted() || row.HiddenByDirectory() || row.Archived || c.SessionHiddenByHubDeletion(canonMid, row) {
		return proto.Session{}, false
	}
	return row, true
}

func (c *Component) extensionOpenedSession(ctx context.Context, ext, canonMid, sid string) (bool, error) {
	st := c.host.Store()
	if st == nil {
		return false, errors.New("Unread promotion needs a database")
	}
	rctx, cancel := context.WithTimeout(ctx, promotedStoreTimeout)
	defer cancel()
	var asst struct {
		Main                 string `json:"main"`
		BackgroundSupervisor string `json:"background_supervisor"`
	}
	if _, err := st.Setting(rctx, "assistant", &asst); err != nil {
		return false, err
	}
	if (asst.Main != "" && asst.Main == sid) || (asst.BackgroundSupervisor != "" && asst.BackgroundSupervisor == sid) {
		return false, nil
	}
	// Verify the target currently exists in live visible non-deleted, non-archived, non-hidden, non-private inventory.
	row, ok := c.liveActiveSession(rctx, canonMid, sid)
	if !ok || row.Space != "" || identity.InSpace(row.Cwd) {
		return false, nil
	}
	var extOrigins map[string]*struct {
		SessionID  string `json:"session_id"`
		MachineID  string `json:"machine_id"`
		Role       string `json:"role"`
		Ext        string `json:"ext"`
		CreatorExt string `json:"creator_ext"`
		Origin     string `json:"origin"`
		OriginRef  string `json:"origin_ref"`
	}
	if _, err := st.Setting(rctx, "assistant.external_agent_origins", &extOrigins); err != nil {
		return false, err
	}
	for _, o := range extOrigins {
		if o == nil || o.SessionID != sid || o.Origin == "" || o.MachineID == "" {
			continue
		}
		if c.canonMachine(o.MachineID) != canonMid {
			continue
		}
		creator := o.CreatorExt
		if creator == "" {
			// Legacy records written before creator_ext: fall back to origin_ref, or ext when role is extension.
			if o.OriginRef != "" {
				creator = o.OriginRef
			} else if o.Role == string(assistantwire.AgentExternalRoleExtension) {
				creator = o.Ext
			}
		}
		if creator == ext {
			return true, nil
		}
	}
	var convOrigins map[string]*struct {
		MachineID string `json:"machine_id"`
		Origin    string `json:"origin"`
		Ext       string `json:"ext"`
	}
	if _, err := st.Setting(rctx, "assistant.origins", &convOrigins); err != nil {
		return false, err
	}
	if o := convOrigins[sid]; o != nil && o.Ext == ext && o.Origin != "" && o.Origin != "user" &&
		o.MachineID != "" && c.canonMachine(o.MachineID) == canonMid {
		return true, nil
	}
	return false, nil
}

func decodePromoteBody(body []byte, requireExplicit bool) (bool, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		if requireExplicit {
			return false, errors.New("promoted=true is required")
		}
		return true, nil
	}
	if trimmed[0] != '{' {
		return false, errors.New("request body must be a JSON object")
	}
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&obj); err != nil {
		return false, err
	}
	if obj == nil {
		return false, errors.New("request body must be a JSON object")
	}
	if dec.More() {
		return false, errors.New("unexpected trailing JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return false, errors.New("unexpected trailing JSON")
	}
	for k := range obj {
		if k != "promoted" {
			return false, errors.New("unknown field " + k)
		}
	}
	raw, hasPromoted := obj["promoted"]
	if !hasPromoted {
		if requireExplicit {
			return false, errors.New("promoted=true is required")
		}
		return true, nil
	}
	raw = bytes.TrimSpace(raw)
	if bytes.Equal(raw, []byte("null")) {
		return false, errors.New("promoted must be a boolean")
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, errors.New("promoted must be a boolean")
	}
	return v, nil
}

func (c *Component) promoteRoutes() {
	c.host.Handle("POST /api/v1/sessions/{mid}/{sid}/unread-promote", func(w http.ResponseWriter, r *http.Request) {
		extHeader := strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
		isFull := requestrole.Full(r) && extHeader == ""
		isExt := r.Header.Get(assistantwire.RoleHeader) == "extension" && extHeader != ""
		if !isFull && !isExt {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may change Unread promotion"))
			return
		}
		mid := r.PathValue("mid")
		sid := r.PathValue("sid")
		if mid == "" || sid == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("machine_id and session_id are required"))
			return
		}
		if err := assistantwire.ValidateSubagentStartField(mid, 128, "machine_id"); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := assistantwire.ValidateSubagentStartField(sid, 256, "session_id"); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		mid = c.canonMachine(mid)
		body, err := io.ReadAll(io.LimitReader(r.Body, 4096+1))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(body) > 4096 {
			apierr.Write(w, http.StatusRequestEntityTooLarge, errors.New("request body is too large"))
			return
		}
		promoted, err := decodePromoteBody(body, isExt)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if isExt {
			if !promoted {
				apierr.Write(w, http.StatusForbidden, errors.New("only full access may clear Unread promotion"))
				return
			}
			opened, err := c.extensionOpenedSession(r.Context(), extHeader, mid, sid)
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, err)
				return
			}
			if !opened {
				apierr.Write(w, http.StatusForbidden, errors.New("extensions may only promote Unread sessions they opened"))
				return
			}
		} else if promoted {
			if _, ok := c.liveActiveSession(r.Context(), mid, sid); !ok {
				apierr.Write(w, http.StatusNotFound, errors.New("session is not available"))
				return
			}
		}
		at, err := c.SetUnreadPromoted(r.Context(), mid, sid, promoted, 0)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		out := struct {
			OK         bool       `json:"ok"`
			MachineID  string     `json:"machine_id"`
			SessionID  string     `json:"session_id"`
			Promoted   bool       `json:"promoted"`
			PromotedAt *time.Time `json:"promoted_at,omitempty"`
		}{
			OK:        true,
			MachineID: mid,
			SessionID: sid,
			Promoted:  promoted,
		}
		if promoted && !at.IsZero() {
			out.PromotedAt = &at
		}
		apierr.WriteJSON(w, out)
	})
}
