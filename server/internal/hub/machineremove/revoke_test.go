package machineremove

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeRevokePort struct {
	mu           sync.Mutex
	book         RevokeBook
	isCenter     bool
	primary      wireids.HubID
	uids         map[wireids.MachineID]devicewire.NodeUID
	creds        map[wireids.MachineID][]wireids.DeviceID
	connectors   map[wireids.MachineID]bool
	persisted    map[wireids.MachineID]RevocationRecord
	targets      []MemberRevokeTarget
	meshErrs     map[wireids.HubID]error
	meshCalls    []string
	revokedCreds []wireids.DeviceID
	closedLinks  []wireids.MachineID
	retiredShare []wireids.MachineID
	mgrNotified  []wireids.MachineID
	configPushes int
	broadcasts   int
	audits       []string
}

func newFakeRevokePort() *fakeRevokePort {
	return &fakeRevokePort{
		isCenter:   true,
		uids:       map[wireids.MachineID]devicewire.NodeUID{},
		creds:      map[wireids.MachineID][]wireids.DeviceID{},
		connectors: map[wireids.MachineID]bool{},
		persisted:  map[wireids.MachineID]RevocationRecord{},
		meshErrs:   map[wireids.HubID]error{},
	}
}

func (f *fakeRevokePort) Book() *RevokeBook { return &f.book }
func (f *fakeRevokePort) ResolveUID(id wireids.MachineID) devicewire.NodeUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uids[id]
}
func (f *fakeRevokePort) MachinesWithUID(uid devicewire.NodeUID) []wireids.MachineID {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wireids.MachineID
	for id, u := range f.uids {
		if u == uid && uid != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
func (f *fakeRevokePort) PersistRevoke(_ context.Context, id wireids.MachineID, uid devicewire.NodeUID, reason, actor string) (RevocationRecord, []wireids.DeviceID, bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, already := f.persisted[id]
	rec := RevocationRecord{MachineID: id, MachineUID: uid, Reason: reason, RevokedBy: actor, RevokedAt: time.Now().UTC()}
	f.persisted[id] = rec
	creds := f.creds[id]
	delete(f.creds, id)
	conn := f.connectors[id]
	delete(f.connectors, id)
	return rec, creds, conn, already, nil
}
func (f *fakeRevokePort) PersistUnrevoke(_ context.Context, id wireids.MachineID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.persisted[id]
	delete(f.persisted, id)
	return ok, nil
}
func (f *fakeRevokePort) RetireShare(_ context.Context, id wireids.MachineID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retiredShare = append(f.retiredShare, id)
	return nil
}
func (f *fakeRevokePort) RevokeCredential(credID wireids.DeviceID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokedCreds = append(f.revokedCreds, credID)
}
func (f *fakeRevokePort) CloseMachineLinks(id wireids.MachineID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closedLinks = append(f.closedLinks, id)
	return 1
}
func (f *fakeRevokePort) NotifyManagersRevoke(_ context.Context, id wireids.MachineID, _ devicewire.NodeUID, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mgrNotified = append(f.mgrNotified, id)
	f.configPushes++
}
func (f *fakeRevokePort) PushDevicesConfig() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configPushes++
}
func (f *fakeRevokePort) BroadcastChanged() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broadcasts++
}
func (f *fakeRevokePort) Audit(_ context.Context, id wireids.MachineID, action, actor string, _ json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, string(id)+":"+action+":"+actor)
}
func (f *fakeRevokePort) Logf(string, ...any) {}
func (f *fakeRevokePort) IsCenter() bool      { return f.isCenter }
func (f *fakeRevokePort) Primary(hubID wireids.HubID) bool {
	return !f.isCenter && hubID == f.primary
}
func (f *fakeRevokePort) MemberTargets(wireids.MachineID) []MemberRevokeTarget {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.targets)
}
func (f *fakeRevokePort) CallMesh(_ context.Context, hubID wireids.HubID, method string, _ any, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meshCalls = append(f.meshCalls, string(hubID)+":"+method)
	return f.meshErrs[hubID]
}

func TestRevokeBookFailClosedOnLoadError(t *testing.T) {
	var b RevokeBook
	if b.IsRevoked("m1", "u1") {
		t.Fatal("fresh empty book should not report revoked")
	}
	if err := b.Load(nil, errors.New("db unavailable")); err == nil {
		t.Fatal("expected load error")
	}
	if !b.LoadFailed() {
		t.Fatal("expected LoadFailed() == true")
	}
	if !b.IsRevoked("any-machine", "") {
		t.Fatal("book must fail closed when startup DB load fails")
	}
	if err := b.Load([]RevocationRecord{{MachineID: "m1", MachineUID: "u1"}}, nil); err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if b.LoadFailed() || !b.IsRevoked("m1", "") || !b.IsRevoked("other", "u1") || b.IsRevoked("other", "u2") {
		t.Fatal("unexpected blacklist state after reload")
	}
}

func TestRevokeMachineOfflineMemberDoesNotBlockCenter(t *testing.T) {
	p := newFakeRevokePort()
	p.uids["laptop"] = "uid-laptop"
	p.creds["laptop"] = []wireids.DeviceID{"dev-link-1"}
	p.connectors["laptop"] = true
	p.targets = []MemberRevokeTarget{
		{HubID: "member-online", MachineID: "laptop-m", Online: true},
		{HubID: "member-offline", MachineID: "laptop-off", Online: false},
		{HubID: "member-flaky", MachineID: "laptop-flaky", Online: true},
	}
	p.meshErrs["member-flaky"] = errors.New("dial timeout")

	res, err := RevokeMachine(t.Context(), p, "laptop", "", "compromised", "admin", "admin")
	if err != nil {
		t.Fatalf("RevokeMachine failed despite best-effort mesh policy: %v", err)
	}
	if res.CredentialsRevoked != 1 || !res.ConnectorRevoked {
		t.Fatalf("unexpected creds/connector revocation counts: %+v", res)
	}
	if !slices.Equal(res.MembersNotified, []wireids.HubID{"member-online"}) {
		t.Fatalf("MembersNotified = %v, want [member-online]", res.MembersNotified)
	}
	if !slices.Equal(res.MembersDeferred, []wireids.HubID{"member-flaky", "member-offline"}) {
		t.Fatalf("MembersDeferred = %v, want [member-flaky member-offline]", res.MembersDeferred)
	}
	if !p.Book().IsRevoked("laptop", "") || !p.Book().IsRevoked("different-id", "uid-laptop") {
		t.Fatal("center blacklist missing revoked id or uid")
	}
	if !slices.Contains(p.revokedCreds, wireids.DeviceID("dev-link-1")) {
		t.Fatalf("expected dev-link-1 revoked, got %v", p.revokedCreds)
	}
	if !slices.Contains(p.closedLinks, wireids.MachineID("laptop")) {
		t.Fatalf("expected active links closed, got %v", p.closedLinks)
	}
	if !slices.Contains(p.mgrNotified, wireids.MachineID("laptop")) {
		t.Fatalf("expected manager notified immediately, got %v", p.mgrNotified)
	}
	if !slices.Contains(p.audits, "laptop:revoke:admin") {
		t.Fatalf("expected audit entry, got %v", p.audits)
	}
	// Offline member must not even be dialed.
	for _, call := range p.meshCalls {
		if call == "member-offline:machine.revoke" {
			t.Fatalf("offline member must not be called synchronously: %v", p.meshCalls)
		}
	}

	// Unrevoke removes blacklist row and requires re-pair.
	unres, err := UnrevokeMachine(t.Context(), p, "laptop", "admin", "admin")
	if err != nil || !unres.Unrevoked || !unres.RePairRequired {
		t.Fatalf("UnrevokeMachine = %+v err=%v", unres, err)
	}
	if p.Book().IsRevoked("laptop", "uid-laptop") {
		t.Fatal("expected unrevoked machine cleared from in-memory blacklist")
	}
	if len(p.creds["laptop"]) != 0 || p.connectors["laptop"] {
		t.Fatal("unrevoke must never resurrect old credentials")
	}
}

func TestSyncFromCenterReconcilesOfflineMember(t *testing.T) {
	member := newFakeRevokePort()
	member.isCenter = false
	member.primary = "hub-center"
	member.uids["local-alias"] = "uid-comp"
	member.creds["local-alias"] = []wireids.DeviceID{"member-link-1"}

	// Non-primary hub call rejected.
	if _, err := ServeRevoke(t.Context(), member, "hub-stranger", json.RawMessage(`{"machine_id":"local-alias"}`)); err == nil {
		t.Fatal("expected non-primary hub to be rejected")
	}

	// Member reconnects and receives center's hubRecord carrying revoked machine + UIDs (mapped and unseen).
	SyncFromCenter(t.Context(), member, 1, 2, []devicewire.RevokedNodeEntry{
		{MachineID: "center-id", MachineUID: "uid-comp", Aliases: []wireids.MachineID{"local-alias"}},
	}, []wireids.MachineID{"center-id"}, []devicewire.NodeUID{"uid-comp", "uid-unseen"})
	if !member.Book().IsRevoked("center-id", "") || !member.Book().IsRevoked("local-alias", "") || !member.Book().IsRevoked("", "uid-comp") || !member.Book().IsRevoked("", "uid-unseen") {
		t.Fatal("member failed to enforce center revocation sync by ID and UID")
	}
	// Verify Member persisted MachineUID on center-id so Member restart while offline from Center retains UID ban.
	if rec, ok := member.Book().Lookup("center-id"); !ok || rec.MachineUID != "uid-comp" {
		t.Fatalf("expected member persisted MachineUID on center-id, got %+v ok=%v", rec, ok)
	}
	if !slices.Contains(member.revokedCreds, wireids.DeviceID("member-link-1")) {
		t.Fatalf("expected member link token revoked on UID sync, got %v", member.revokedCreds)
	}

	// Out-of-order older hubRecord (epoch=1, rev=1 < current rev=2) MUST NOT undo newer revocations.
	SyncFromCenter(t.Context(), member, 1, 1, nil, nil, nil)
	if !member.Book().IsRevoked("center-id", "") || !member.Book().IsRevoked("local-alias", "") || !member.Book().IsRevoked("", "uid-comp") {
		t.Fatal("stale older hubRecord wrongly wiped revocations")
	}

	// Direct ServeRevoke at rev=2 sets directUnrevokeFloor=(1,2): a replay of rev=2 without "fresh-id" must NOT unrevoke it.
	if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"fresh-id","machine_uid":"uid-fresh","reason":"urgent"}`)); err != nil {
		t.Fatalf("ServeRevoke: %v", err)
	}
	SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)
	if !member.Book().IsRevoked("fresh-id", "uid-fresh") {
		t.Fatal("in-flight hubRecord at same (epoch,rev) undid fresh direct ServeRevoke")
	}

	// Center later unrevokes while member was offline; strictly newer hubRecord (epoch=1, rev=3) reconciles all center-originated rows and standalone UIDs.
	SyncFromCenter(t.Context(), member, 1, 3, nil, nil, nil)
	if member.Book().IsRevoked("center-id", "") || member.Book().IsRevoked("local-alias", "") || member.Book().IsRevoked("fresh-id", "uid-fresh") || member.Book().IsRevoked("", "uid-unseen") {
		t.Fatal("expected center-originated revocations cleared on newer unrevoke sync")
	}
}

func TestMultiAliasUnrevokeAndBookUIDUpdate(t *testing.T) {
	// 1. RevokeBook.Add prunes old byUID when MachineUID changes on an existing MachineID.
	var book RevokeBook
	book.Add(RevocationRecord{MachineID: "m1", MachineUID: "uid-old"})
	book.Add(RevocationRecord{MachineID: "m1", MachineUID: "uid-new"})
	if book.IsRevoked("", "uid-old") {
		t.Fatal("stale uid-old survived MachineUID update")
	}
	if !book.IsRevoked("m1", "uid-new") {
		t.Fatal("expected uid-new active")
	}

	// 2. UnrevokeMachine cleans up co-revoked alias rows sharing the same MachineUID so re-pairing is unblocked.
	p := newFakeRevokePort()
	p.isCenter = true
	p.uids["laptop-center"] = "uid-shared"
	p.uids["laptop-alias"] = "uid-shared"
	if _, err := RevokeMachine(t.Context(), p, "laptop-center", "", "compromised", "admin", "admin"); err != nil {
		t.Fatalf("RevokeMachine: %v", err)
	}
	if !p.Book().IsRevoked("laptop-center", "") || !p.Book().IsRevoked("laptop-alias", "") || !p.Book().IsRevoked("", "uid-shared") {
		t.Fatal("expected both center ID and alias ID revoked")
	}
	if _, err := UnrevokeMachine(t.Context(), p, "laptop-center", "admin", "admin"); err != nil {
		t.Fatalf("UnrevokeMachine: %v", err)
	}
	if p.Book().IsRevoked("laptop-center", "") || p.Book().IsRevoked("laptop-alias", "") || p.Book().IsRevoked("", "uid-shared") {
		t.Fatal("co-revoked alias row left uid-shared blocked after unrevoke")
	}

	// 3. ServeUnrevoke with OriginID + MachineUID clears all alias rows on Member too.
	member := newFakeRevokePort()
	member.isCenter = false
	member.primary = "hub-center"
	member.uids["m-local"] = "uid-m"
	member.uids["m-origin"] = "uid-m"
	if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"m-local","origin_id":"m-origin","machine_uid":"uid-m"}`)); err != nil {
		t.Fatalf("ServeRevoke: %v", err)
	}
	if _, err := ServeUnrevoke(t.Context(), member, "hub-center", json.RawMessage(`{"machine_id":"m-local","origin_id":"m-origin","machine_uid":"uid-m"}`)); err != nil {
		t.Fatalf("ServeUnrevoke: %v", err)
	}
	if member.Book().IsRevoked("m-local", "") || member.Book().IsRevoked("m-origin", "") || member.Book().IsRevoked("", "uid-m") {
		t.Fatal("ServeUnrevoke left alias or UID revoked on member")
	}
}

func TestServeRevokeProtectsCoRevokedUIDAliasesFromSameVersionSync(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{
			name:    "explicit machine_uid",
			payload: `{"machine_id":"m-center","machine_uid":"uid-shared","reason":"compromised"}`,
		},
		{
			name:    "resolved machine_uid",
			payload: `{"machine_id":"m-center","reason":"compromised"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := newFakeRevokePort()
			member.isCenter = false
			member.primary = "hub-center"
			member.uids["m-center"] = "uid-shared"
			member.uids["m-alias"] = "uid-shared"

			// Establish baseline center sync version (epoch=1, rev=2) before direct revocation.
			SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)

			if _, err := ServeRevoke(t.Context(), member, "hub-center", json.RawMessage(tc.payload)); err != nil {
				t.Fatalf("ServeRevoke: %v", err)
			}
			if !member.Book().IsRevoked("m-center", "") || !member.Book().IsRevoked("m-alias", "") || !member.Book().IsRevoked("", "uid-shared") {
				t.Fatal("expected ServeRevoke to revoke primary ID, local UID alias, and UID")
			}

			// Replay of the same center snapshot (1, 2) must not unrevoke the co-revoked alias or cascade-unrevoke the primary machine.
			SyncFromCenter(t.Context(), member, 1, 2, nil, nil, nil)
			if !member.Book().IsRevoked("m-center", "") || !member.Book().IsRevoked("m-alias", "") || !member.Book().IsRevoked("", "uid-shared") {
				t.Fatal("same-version SyncFromCenter unrevoked directly revoked machine or its local UID alias")
			}

			// Strictly newer snapshot (1, 3) from center without the machine must still reconcile and unrevoke both.
			SyncFromCenter(t.Context(), member, 1, 3, nil, nil, nil)
			if member.Book().IsRevoked("m-center", "") || member.Book().IsRevoked("m-alias", "") || member.Book().IsRevoked("", "uid-shared") {
				t.Fatal("newer SyncFromCenter failed to reconcile unrevocation")
			}
		})
	}
}
