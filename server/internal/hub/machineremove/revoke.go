package machineremove

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// RevokeMethod is the mesh RPC the center sends online members on one-click machine revocation.
	RevokeMethod = "machine.revoke"
	// UnrevokeMethod is the mesh RPC the center sends online members when a machine is unrevoked.
	UnrevokeMethod = "machine.unrevoke"
)

// meshRevokeTimeout bounds best-effort member propagation so a slow or partitioned member never stalls center revocation.
var meshRevokeTimeout = 5 * time.Second

// RevocationRecord is one persisted or in-memory compromised-node revocation entry.
type RevocationRecord = devicewire.MachineRevocationRecord

// RevokeResult summarizes a one-click compromised-node revocation.
type RevokeResult = devicewire.MachineRevokeResult

// UnrevokeResult summarizes removing a machine from the revocation blacklist (old credentials remain revoked).
type UnrevokeResult = devicewire.MachineUnrevokeResult

// MemberRevokeTarget describes one member hub to notify during mesh revocation propagation.
type MemberRevokeTarget = memberRevokeTarget

type memberRevokeTarget struct {
	HubID     wireids.HubID
	MachineID wireids.MachineID // member's local machine ID if known from paths; falls back to center ID when empty
	Online    bool
}

type syncVersion struct {
	epoch int64
	rev   int64
}

func (v syncVersion) newerThan(other syncVersion) bool {
	if v.epoch != other.epoch {
		return v.epoch > other.epoch
	}
	return v.rev > other.rev
}

func (v syncVersion) olderThan(other syncVersion) bool {
	if v.epoch != other.epoch {
		return v.epoch < other.epoch
	}
	return v.rev < other.rev
}

// RevokeBook holds the Hub's in-memory fail-closed machine revocation blacklist.
type RevokeBook struct {
	mu                  sync.RWMutex
	loaded              bool
	loadFailed          bool
	byID                map[wireids.MachineID]RevocationRecord
	byUID               map[devicewire.NodeUID]wireids.MachineID
	syncMu              sync.Mutex
	syncVer             syncVersion
	directUnrevokeFloor map[wireids.MachineID]syncVersion
}

// Load replaces the in-memory blacklist from persisted rows. If loadErr is non-nil, the book enters
// fail-closed mode (IsRevoked returns true for all machines) and returns loadErr.
func (b *RevokeBook) Load(list []RevocationRecord, loadErr error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if loadErr != nil {
		b.loaded = false
		b.loadFailed = true
		return loadErr
	}
	b.byID = make(map[wireids.MachineID]RevocationRecord, len(list))
	b.byUID = make(map[devicewire.NodeUID]wireids.MachineID, len(list))
	for _, rec := range list {
		if rec.MachineID != "" {
			b.byID[rec.MachineID] = rec
		}
		if rec.MachineUID != "" {
			b.byUID[rec.MachineUID] = rec.MachineID
		}
	}
	b.loaded = true
	b.loadFailed = false
	return nil
}

// LoadFailed reports whether the most recent startup/reload DB read failed (fail-closed mode).
func (b *RevokeBook) LoadFailed() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.loadFailed
}

// Add inserts or updates one revocation record in the in-memory blacklist, pruning any stale UID mapping
// if rec.MachineID previously carried a different MachineUID.
func (b *RevokeBook) Add(rec RevocationRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byID == nil {
		b.byID = map[wireids.MachineID]RevocationRecord{}
	}
	if b.byUID == nil {
		b.byUID = map[devicewire.NodeUID]wireids.MachineID{}
	}
	if rec.MachineID != "" {
		if prev, had := b.byID[rec.MachineID]; had && prev.MachineUID != "" && prev.MachineUID != rec.MachineUID {
			delete(b.byUID, prev.MachineUID)
			for otherID, other := range b.byID {
				if otherID != rec.MachineID && other.MachineUID == prev.MachineUID {
					b.byUID[prev.MachineUID] = otherID
					break
				}
			}
		}
		b.byID[rec.MachineID] = rec
	}
	if rec.MachineUID != "" {
		b.byUID[rec.MachineUID] = rec.MachineID
	}
}

// Lookup returns the active revocation record for id, if present.
func (b *RevokeBook) Lookup(id wireids.MachineID) (RevocationRecord, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	rec, ok := b.byID[id]
	return rec, ok
}

// MachinesByUID returns all revoked machine IDs currently recorded with uid.
func (b *RevokeBook) MachinesByUID(uid devicewire.NodeUID) []wireids.MachineID {
	if uid == "" {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []wireids.MachineID
	for id, rec := range b.byID {
		if rec.MachineUID == uid {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// SnapshotEntries returns deterministic structured (MachineID, MachineUID) pairs for Center mesh records.
func (b *RevokeBook) SnapshotEntries(aliasesFor func(devicewire.NodeUID) []wireids.MachineID) []devicewire.RevokedNodeEntry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.byID) == 0 {
		return nil
	}
	out := make([]devicewire.RevokedNodeEntry, 0, len(b.byID))
	for _, rec := range b.byID {
		if rec.MachineID == "" {
			continue
		}
		entry := devicewire.RevokedNodeEntry{
			MachineID:  rec.MachineID,
			MachineUID: rec.MachineUID,
		}
		if rec.MachineUID != "" && aliasesFor != nil {
			for _, a := range aliasesFor(rec.MachineUID) {
				if a != "" && a != rec.MachineID && !slices.Contains(entry.Aliases, a) {
					entry.Aliases = append(entry.Aliases, a)
				}
			}
			slices.Sort(entry.Aliases)
		}
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b devicewire.RevokedNodeEntry) int {
		return cmp.Compare(a.MachineID, b.MachineID)
	})
	return out
}

func (b *RevokeBook) noteDirectRevokeLocked(id wireids.MachineID) {
	if id == "" {
		return
	}
	if b.directUnrevokeFloor == nil {
		b.directUnrevokeFloor = map[wireids.MachineID]syncVersion{}
	}
	b.directUnrevokeFloor[id] = b.syncVer
}

func (b *RevokeBook) clearDirectFloorLocked(id wireids.MachineID) {
	delete(b.directUnrevokeFloor, id)
}

// AddUID records a revoked node UID even when no local machine ID matches yet.
func (b *RevokeBook) AddUID(uid devicewire.NodeUID, id wireids.MachineID) {
	if uid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byUID == nil {
		b.byUID = map[devicewire.NodeUID]wireids.MachineID{}
	}
	if cur, exists := b.byUID[uid]; !exists || cur == "" {
		b.byUID[uid] = id
	}
}

// PruneStandaloneUIDs removes UID-only entries (synced without a local machine ID) not present in keep.
func (b *RevokeBook) PruneStandaloneUIDs(keep map[devicewire.NodeUID]bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	removed := false
	for uid, owner := range b.byUID {
		if owner == "" && !keep[uid] {
			delete(b.byUID, uid)
			removed = true
		}
	}
	return removed
}

// Remove deletes id from the in-memory blacklist, rebuilding UID links from remaining entries.
func (b *RevokeBook) Remove(id wireids.MachineID) (RevocationRecord, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, ok := b.byID[id]
	if !ok {
		return RevocationRecord{}, false
	}
	delete(b.byID, id)
	if rec.MachineUID != "" {
		delete(b.byUID, rec.MachineUID)
		for otherID, other := range b.byID {
			if other.MachineUID == rec.MachineUID {
				b.byUID[rec.MachineUID] = otherID
				break
			}
		}
	}
	return rec, true
}

// IsRevoked reports whether id or non-empty uid is blocked. Fails closed if startup load failed.
func (b *RevokeBook) IsRevoked(id wireids.MachineID, uid devicewire.NodeUID) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.loadFailed {
		return true
	}
	if id != "" {
		if _, ok := b.byID[id]; ok {
			return true
		}
	}
	if uid != "" {
		if _, ok := b.byUID[uid]; ok {
			return true
		}
	}
	return false
}

// Snapshot returns sorted copies of all revoked machine IDs and revoked node UIDs.
func (b *RevokeBook) Snapshot() ([]wireids.MachineID, []devicewire.NodeUID) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var ids []wireids.MachineID
	if len(b.byID) > 0 {
		ids = make([]wireids.MachineID, 0, len(b.byID))
		for id := range b.byID {
			ids = append(ids, id)
		}
		slices.Sort(ids)
	}
	var uids []devicewire.NodeUID
	if len(b.byUID) > 0 {
		uids = make([]devicewire.NodeUID, 0, len(b.byUID))
		for uid := range b.byUID {
			uids = append(uids, uid)
		}
		slices.Sort(uids)
	}
	return ids, uids
}

// List returns all active revocation records sorted newest first, breaking ties by machine ID.
func (b *RevokeBook) List() []RevocationRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]RevocationRecord, 0, len(b.byID))
	for _, rec := range b.byID {
		out = append(out, rec)
	}
	slices.SortFunc(out, func(a, b RevocationRecord) int {
		if !a.RevokedAt.Equal(b.RevokedAt) {
			if a.RevokedAt.After(b.RevokedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.MachineID, b.MachineID)
	})
	return out
}

// RevokePort is the Hub surface required by compromised-node revocation and unrevocation.
type RevokePort interface {
	Book() *RevokeBook
	ResolveUID(id wireids.MachineID) devicewire.NodeUID
	MachinesWithUID(uid devicewire.NodeUID) []wireids.MachineID
	PersistRevoke(ctx context.Context, id wireids.MachineID, uid devicewire.NodeUID, reason, actor string) (RevocationRecord, []wireids.DeviceID, bool, bool, error)
	PersistUnrevoke(ctx context.Context, id wireids.MachineID) (bool, error)
	RetireShare(ctx context.Context, id wireids.MachineID) error
	RevokeCredential(credID wireids.DeviceID)
	CloseMachineLinks(id wireids.MachineID) int
	NotifyManagersRevoke(ctx context.Context, id wireids.MachineID, uid devicewire.NodeUID, reason string)
	PushDevicesConfig()
	BroadcastChanged()
	Audit(ctx context.Context, id wireids.MachineID, action, actor string, detail json.RawMessage)
	Logf(format string, args ...any)
	IsCenter() bool
	Primary(hubID wireids.HubID) bool
	MemberTargets(id wireids.MachineID) []MemberRevokeTarget
	CallMesh(ctx context.Context, hubID wireids.HubID, method string, params, out any) error
}

type meshRevokeCall struct {
	MachineID  wireids.MachineID  `json:"machine_id"`
	OriginID   wireids.MachineID  `json:"origin_id,omitempty"`
	MachineUID devicewire.NodeUID `json:"machine_uid,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	Actor      string             `json:"actor,omitempty"`
}

type meshRevokeAnswer struct {
	Revoked            bool `json:"revoked"`
	CredentialsRevoked int  `json:"credentials_revoked,omitempty"`
	ConnectorRevoked   bool `json:"connector_revoked,omitempty"`
}

type meshUnrevokeCall struct {
	MachineID  wireids.MachineID  `json:"machine_id"`
	OriginID   wireids.MachineID  `json:"origin_id,omitempty"`
	MachineUID devicewire.NodeUID `json:"machine_uid,omitempty"`
	Actor      string             `json:"actor,omitempty"`
}

type meshUnrevokeAnswer struct {
	Unrevoked bool `json:"unrevoked"`
}

type revokeAuditDetail struct {
	Reason             string             `json:"reason,omitempty"`
	MachineUID         devicewire.NodeUID `json:"machine_uid,omitempty"`
	CredentialsRevoked int                `json:"credentials_revoked"`
	ConnectorRevoked   bool               `json:"connector_revoked,omitempty"`
	Via                string             `json:"via,omitempty"`
	MembersNotified    []wireids.HubID    `json:"members_notified,omitempty"`
	MembersDeferred    []wireids.HubID    `json:"members_deferred,omitempty"`
}

type unrevokeAuditDetail struct {
	Unrevoked       bool            `json:"unrevoked"`
	RePairRequired  bool            `json:"re_pair_required"`
	Via             string          `json:"via,omitempty"`
	MembersNotified []wireids.HubID `json:"members_notified,omitempty"`
	MembersDeferred []wireids.HubID `json:"members_deferred,omitempty"`
}

// RevokeMachine performs one-click compromised-node revocation:
//  1. Persists machine_revocations + invalidates link tokens, pair_tokens, and connector_credentials (service).
//  2. Updates in-memory fail-closed blacklist immediately.
//  3. Retires sharing authority and kills active Hub WS/Link connections (CloseRevoked 4002).
//  4. Notifies connected Managers via devicewire.RevokeMachineMethod + pushDevicesConfigNow().
//  5. Concurrently propagates machine.revoke best-effort to online Members (never blocks on offline Members).
//  6. Writes a machine_audit record.
func RevokeMachine(ctx context.Context, p RevokePort, id wireids.MachineID, uid devicewire.NodeUID, reason, actor, via string) (RevokeResult, error) {
	id = wireids.MachineID(strings.TrimSpace(string(id)))
	if id == "" {
		return RevokeResult{}, errors.New("machine_id is required")
	}
	uid = devicewire.NodeUID(strings.TrimSpace(string(uid)))
	if uid == "" {
		uid = p.ResolveUID(id)
	}
	reason = strings.TrimSpace(reason)
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "hub"
	}

	rec, credIDs, connRevoked, already, err := p.PersistRevoke(ctx, id, uid, reason, actor)
	if err != nil {
		return RevokeResult{}, err
	}
	if rec.MachineUID != "" && uid == "" {
		uid = rec.MachineUID
	}
	if rec.MachineID == "" {
		rec.MachineID = id
	}
	if rec.RevokedAt.IsZero() {
		rec.RevokedAt = time.Now().UTC()
	}

	book := p.Book()
	book.Add(rec)

	affectedIDs := []wireids.MachineID{id}
	if uid != "" {
		for _, aliasID := range p.MachinesWithUID(uid) {
			if aliasID == "" || slices.Contains(affectedIDs, aliasID) {
				continue
			}
			affectedIDs = append(affectedIDs, aliasID)
			if aRec, aCreds, aConn, _, aErr := p.PersistRevoke(ctx, aliasID, uid, reason, actor); aErr == nil {
				book.Add(aRec)
				credIDs = append(credIDs, aCreds...)
				connRevoked = connRevoked || aConn
			} else {
				p.Logf("machines: revoke alias %q for uid %q: %v", aliasID, uid, aErr)
			}
		}
	}

	for _, mid := range affectedIDs {
		if err := p.RetireShare(ctx, mid); err != nil {
			p.Logf("machines: retire share for revoked %q: %v", mid, err)
		}
	}
	for _, credID := range credIDs {
		p.RevokeCredential(credID)
	}
	for _, mid := range affectedIDs {
		p.CloseMachineLinks(mid)
	}

	p.NotifyManagersRevoke(ctx, id, uid, reason)
	for _, mid := range affectedIDs[1:] {
		p.NotifyManagersRevoke(ctx, mid, uid, reason)
	}
	p.BroadcastChanged()

	var notified, deferred []wireids.HubID
	if p.IsCenter() && via != viaCenter {
		notified, deferred = propagateRevokeToMembers(ctx, p, id, uid, reason, actor)
	}

	detail, _ := json.Marshal(revokeAuditDetail{
		Reason:             reason,
		MachineUID:         uid,
		CredentialsRevoked: len(credIDs),
		ConnectorRevoked:   connRevoked,
		Via:                via,
		MembersNotified:    notified,
		MembersDeferred:    deferred,
	})
	p.Audit(ctx, id, "revoke", actor, detail)
	p.Logf("machines: [%s] revoked by %s (uid=%q creds=%d connector=%v members_notified=%d members_deferred=%d)",
		id, actor, uid, len(credIDs), connRevoked, len(notified), len(deferred))

	return RevokeResult{
		Record:             rec,
		CredentialsRevoked: len(credIDs),
		ConnectorRevoked:   connRevoked,
		AlreadyRevoked:     already,
		MembersNotified:    notified,
		MembersDeferred:    deferred,
	}, nil
}

func propagateRevokeToMembers(ctx context.Context, p RevokePort, id wireids.MachineID, uid devicewire.NodeUID, reason, actor string) (notified, deferred []wireids.HubID) {
	targets := p.MemberTargets(id)
	if len(targets) == 0 {
		return nil, nil
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, target := range targets {
		if target.HubID == "" {
			continue
		}
		if !target.Online {
			mu.Lock()
			deferred = append(deferred, target.HubID)
			mu.Unlock()
			continue
		}
		memberMID := target.MachineID
		if memberMID == "" {
			memberMID = id
		}
		wg.Add(1)
		go func(t MemberRevokeTarget, mid wireids.MachineID) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, meshRevokeTimeout)
			defer cancel()
			var ans meshRevokeAnswer
			err := p.CallMesh(cctx, t.HubID, RevokeMethod, meshRevokeCall{
				MachineID:  mid,
				OriginID:   id,
				MachineUID: uid,
				Reason:     reason,
				Actor:      actor,
			}, &ans)
			mu.Lock()
			if err != nil {
				p.Logf("machines: best-effort revoke to member %s failed (will sync on reconnect): %v", t.HubID, err)
				deferred = append(deferred, t.HubID)
			} else {
				notified = append(notified, t.HubID)
			}
			mu.Unlock()
		}(target, memberMID)
	}
	wg.Wait()
	slices.Sort(notified)
	slices.Sort(deferred)
	return notified, deferred
}

// UnrevokeMachine removes id (and any co-revoked alias rows sharing the same MachineUID) from
// machine_revocations without resurrecting any previously revoked credentials; the node must re-pair.
func UnrevokeMachine(ctx context.Context, p RevokePort, id wireids.MachineID, actor, via string) (UnrevokeResult, error) {
	id = wireids.MachineID(strings.TrimSpace(string(id)))
	if id == "" {
		return UnrevokeResult{}, errors.New("machine_id is required")
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "hub"
	}
	book := p.Book()
	var uid devicewire.NodeUID
	if existing, ok := book.Lookup(id); ok && existing.MachineUID != "" {
		uid = existing.MachineUID
	}
	if uid == "" {
		uid = p.ResolveUID(id)
	}
	removed, err := p.PersistUnrevoke(ctx, id)
	if err != nil {
		return UnrevokeResult{}, err
	}
	book.Remove(id)
	if uid != "" {
		aliases := book.MachinesByUID(uid)
		for _, m := range p.MachinesWithUID(uid) {
			if m != "" && m != id && book.IsRevoked(m, "") && !slices.Contains(aliases, m) {
				aliases = append(aliases, m)
			}
		}
		for _, aliasID := range aliases {
			if aliasID == "" || aliasID == id {
				continue
			}
			if aRemoved, aErr := p.PersistUnrevoke(ctx, aliasID); aErr != nil {
				p.Logf("machines: unrevoke alias %q (uid=%q): %v", aliasID, uid, aErr)
			} else if aRemoved {
				removed = true
			}
			book.Remove(aliasID)
		}
	}
	p.PushDevicesConfig()
	p.BroadcastChanged()

	var notified, deferred []wireids.HubID
	if p.IsCenter() && via != viaCenter {
		notified, deferred = propagateUnrevokeToMembers(ctx, p, id, uid, actor)
	}

	detail, _ := json.Marshal(unrevokeAuditDetail{
		Unrevoked:       removed,
		RePairRequired:  true,
		Via:             via,
		MembersNotified: notified,
		MembersDeferred: deferred,
	})
	p.Audit(ctx, id, "unrevoke", actor, detail)
	p.Logf("machines: [%s] unrevoked by %s (removed=%v re_pair_required=true)", id, actor, removed)
	return UnrevokeResult{
		MachineID:       id,
		Unrevoked:       removed,
		RePairRequired:  true,
		MembersNotified: notified,
		MembersDeferred: deferred,
	}, nil
}

func propagateUnrevokeToMembers(ctx context.Context, p RevokePort, id wireids.MachineID, uid devicewire.NodeUID, actor string) (notified, deferred []wireids.HubID) {
	targets := p.MemberTargets(id)
	if len(targets) == 0 {
		return nil, nil
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, target := range targets {
		if target.HubID == "" {
			continue
		}
		if !target.Online {
			mu.Lock()
			deferred = append(deferred, target.HubID)
			mu.Unlock()
			continue
		}
		memberMID := target.MachineID
		if memberMID == "" {
			memberMID = id
		}
		wg.Add(1)
		go func(t MemberRevokeTarget, mid wireids.MachineID) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, meshRevokeTimeout)
			defer cancel()
			var ans meshUnrevokeAnswer
			err := p.CallMesh(cctx, t.HubID, UnrevokeMethod, meshUnrevokeCall{
				MachineID:  mid,
				OriginID:   id,
				MachineUID: uid,
				Actor:      actor,
			}, &ans)
			mu.Lock()
			if err != nil {
				p.Logf("machines: best-effort unrevoke to member %s failed (will sync on reconnect): %v", t.HubID, err)
				deferred = append(deferred, t.HubID)
			} else {
				notified = append(notified, t.HubID)
			}
			mu.Unlock()
		}(target, memberMID)
	}
	wg.Wait()
	slices.Sort(notified)
	slices.Sort(deferred)
	return notified, deferred
}

// ServeRevoke handles machine.revoke on a member hub (direct authenticated center link only).
func ServeRevoke(ctx context.Context, p RevokePort, from wireids.HubID, params json.RawMessage) (any, error) {
	if !p.Primary(from) {
		return nil, errors.New("only this hub's primary may revoke its computers")
	}
	var c meshRevokeCall
	if err := json.Unmarshal(params, &c); err != nil {
		return nil, err
	}
	id := c.MachineID
	if id == "" {
		id = c.OriginID
	}
	if id == "" {
		return nil, errors.New("machine.revoke: machine_id is required")
	}
	book := p.Book()
	book.syncMu.Lock()
	defer book.syncMu.Unlock()
	res, err := RevokeMachine(ctx, p, id, c.MachineUID, c.Reason, viaCenter, viaCenter)
	if err != nil {
		return nil, err
	}
	book.noteDirectRevokeLocked(id)
	noteUIDAliases := func(uid devicewire.NodeUID) {
		if uid == "" {
			return
		}
		for _, aliasID := range book.MachinesByUID(uid) {
			book.noteDirectRevokeLocked(aliasID)
		}
	}
	noteUIDAliases(c.MachineUID)
	noteUIDAliases(res.Record.MachineUID)
	if c.OriginID != "" && c.OriginID != id {
		if oRes, err := RevokeMachine(ctx, p, c.OriginID, c.MachineUID, c.Reason, viaCenter, viaCenter); err != nil {
			p.Logf("machines: member revoke origin %q: %v", c.OriginID, err)
		} else {
			book.noteDirectRevokeLocked(c.OriginID)
			noteUIDAliases(oRes.Record.MachineUID)
		}
	}
	return meshRevokeAnswer{
		Revoked:            true,
		CredentialsRevoked: res.CredentialsRevoked,
		ConnectorRevoked:   res.ConnectorRevoked,
	}, nil
}

// ServeUnrevoke handles machine.unrevoke on a member hub (direct authenticated center link only).
func ServeUnrevoke(ctx context.Context, p RevokePort, from wireids.HubID, params json.RawMessage) (any, error) {
	if !p.Primary(from) {
		return nil, errors.New("only this hub's primary may unrevoke its computers")
	}
	var c meshUnrevokeCall
	if err := json.Unmarshal(params, &c); err != nil {
		return nil, err
	}
	id := c.MachineID
	if id == "" {
		id = c.OriginID
	}
	if id == "" {
		return nil, errors.New("machine.unrevoke: machine_id is required")
	}
	book := p.Book()
	book.syncMu.Lock()
	defer book.syncMu.Unlock()
	idUID := c.MachineUID
	if existing, ok := book.Lookup(id); ok && existing.MachineUID != "" {
		idUID = existing.MachineUID
	}
	if idUID == "" {
		idUID = p.ResolveUID(id)
	}
	idAliases := book.MachinesByUID(idUID)
	res, err := UnrevokeMachine(ctx, p, id, viaCenter, viaCenter)
	if err != nil {
		return nil, err
	}
	book.clearDirectFloorLocked(id)
	for _, aliasID := range idAliases {
		book.clearDirectFloorLocked(aliasID)
	}
	unrevoked := res.Unrevoked
	if c.OriginID != "" && c.OriginID != id {
		originUID := c.MachineUID
		if existing, ok := book.Lookup(c.OriginID); ok && existing.MachineUID != "" {
			originUID = existing.MachineUID
		}
		if originUID == "" {
			originUID = p.ResolveUID(c.OriginID)
		}
		originAliases := book.MachinesByUID(originUID)
		if oRes, oErr := UnrevokeMachine(ctx, p, c.OriginID, viaCenter, viaCenter); oErr != nil {
			p.Logf("machines: member unrevoke origin %q: %v", c.OriginID, oErr)
		} else {
			if oRes.Unrevoked {
				unrevoked = true
			}
			book.clearDirectFloorLocked(c.OriginID)
			for _, aliasID := range originAliases {
				book.clearDirectFloorLocked(aliasID)
			}
		}
	}
	if c.MachineUID != "" {
		for _, aliasID := range book.MachinesByUID(c.MachineUID) {
			if aliasID == "" || aliasID == id || aliasID == c.OriginID {
				continue
			}
			if aRes, aErr := UnrevokeMachine(ctx, p, aliasID, viaCenter, viaCenter); aErr != nil {
				p.Logf("machines: member unrevoke uid alias %q: %v", aliasID, aErr)
			} else if aRes.Unrevoked {
				unrevoked = true
			}
			book.clearDirectFloorLocked(aliasID)
		}
	}
	return meshUnrevokeAnswer{Unrevoked: unrevoked}, nil
}

// SyncFromCenter reconciles a member hub's revocation blacklist against its center's authoritative
// direct hubRecord snapshot after an offline period or reconnect. Serialized with ServeRevoke/ServeUnrevoke
// and guarded by monotonic center (epoch, rev) so out-of-order snapshots never undo newer revocations.
func SyncFromCenter(ctx context.Context, p RevokePort, epoch, rev int64, entries []devicewire.RevokedNodeEntry, centerIDs []wireids.MachineID, centerUIDs []devicewire.NodeUID) {
	book := p.Book()
	book.syncMu.Lock()
	defer book.syncMu.Unlock()

	ver := syncVersion{epoch: epoch, rev: rev}
	versioned := epoch != 0 || rev != 0
	if versioned && ver.olderThan(book.syncVer) {
		return
	}
	if versioned && ver.newerThan(book.syncVer) {
		book.syncVer = ver
	}

	wantIDs := make(map[wireids.MachineID]bool, len(centerIDs)+len(entries))
	wantUIDs := make(map[devicewire.NodeUID]bool, len(centerUIDs)+len(entries))
	uidByID := make(map[wireids.MachineID]devicewire.NodeUID, len(entries))
	var orderedIDs []wireids.MachineID
	addID := func(id wireids.MachineID, uid devicewire.NodeUID) {
		if id == "" {
			return
		}
		if !wantIDs[id] {
			wantIDs[id] = true
			orderedIDs = append(orderedIDs, id)
		}
		if uid != "" {
			uidByID[id] = uid
			wantUIDs[uid] = true
		}
	}
	for _, e := range entries {
		addID(e.MachineID, e.MachineUID)
		for _, alias := range e.Aliases {
			addID(alias, e.MachineUID)
		}
	}
	for _, id := range centerIDs {
		addID(id, "")
	}
	for _, uid := range centerUIDs {
		if uid != "" {
			wantUIDs[uid] = true
		}
	}

	changed := false
	for _, id := range orderedIDs {
		uid := uidByID[id]
		if existing, ok := book.Lookup(id); ok {
			// Clear direct-revoke floor once Center's hubRecord includes this machine.
			book.clearDirectFloorLocked(id)
			if uid == "" || existing.MachineUID == uid {
				continue
			}
		}
		if _, err := RevokeMachine(ctx, p, id, uid, "synced from center", viaCenter, viaCenter); err != nil {
			p.Logf("machines: sync revoke %q from center: %v", id, err)
		} else {
			book.clearDirectFloorLocked(id)
			changed = true
		}
	}
	for uid := range wantUIDs {
		if !book.IsRevoked("", uid) {
			book.AddUID(uid, "")
			changed = true
		}
		for _, localID := range p.MachinesWithUID(uid) {
			if localID == "" {
				continue
			}
			if existing, ok := book.Lookup(localID); ok && existing.MachineUID == uid {
				continue
			}
			if _, err := RevokeMachine(ctx, p, localID, uid, "synced from center", viaCenter, viaCenter); err != nil {
				p.Logf("machines: sync revoke %q (uid=%q) from center: %v", localID, uid, err)
			} else {
				changed = true
			}
		}
	}
	for _, existing := range book.List() {
		if existing.RevokedBy != viaCenter {
			continue
		}
		if !wantIDs[existing.MachineID] && (existing.MachineUID == "" || !wantUIDs[existing.MachineUID]) {
			if versioned {
				if floor, hasFloor := book.directUnrevokeFloor[existing.MachineID]; hasFloor && !ver.newerThan(floor) {
					continue
				}
			}
			if _, err := UnrevokeMachine(ctx, p, existing.MachineID, viaCenter, viaCenter); err != nil {
				p.Logf("machines: sync unrevoke %q from center: %v", existing.MachineID, err)
			} else {
				book.clearDirectFloorLocked(existing.MachineID)
				changed = true
			}
		}
	}
	if book.PruneStandaloneUIDs(wantUIDs) {
		changed = true
	}
	if changed {
		p.PushDevicesConfig()
	}
}
