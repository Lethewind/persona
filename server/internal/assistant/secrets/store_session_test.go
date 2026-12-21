package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

// storeLookupHost keeps the real card/provider fakes but replaces session
// lookup so Store's rejection and error-kind mapping can be observed.
type storeLookupHost struct {
	*fakeHost
	lookup   lookupFake
	guests   map[string]bool
	guestErr error
}

func (h *storeLookupHost) IsGuestSession(_ context.Context, _, session string) (bool, error) {
	return h.guests[session], h.guestErr
}

func (h *storeLookupHost) VerifySession(ctx context.Context, machine, session string, assumePresent bool) (proto.Session, bool, bool, error) {
	return h.lookup.VerifySession(ctx, machine, session, assumePresent)
}

func (h *storeLookupHost) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return h.lookup.Sessions(ctx, machine)
}

func storePrepareArgs(t *testing.T) json.RawMessage {
	t.Helper()
	target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Lookup test", Category: "API_CREDENTIAL",
		Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	raw, err := json.Marshal(storeToolArgs{Phase: "prepare", Target: target})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newStoreLookupHost(t *testing.T) (*storeLookupHost, *storageFake) {
	t.Helper()
	base := newFakeHost(t)
	base.SetHello(assistantwire.Hello{SecretHandoffGate: true})
	provider := &storageFake{}
	base.refs = provider
	return &storeLookupHost{fakeHost: base}, provider
}

func TestStoreRejectsUnknownAndUncertainSessionsBeforeProvider(t *testing.T) {
	for _, tc := range []struct {
		name        string
		probeAbsent bool
		sessionsErr error
		wantKind    string
		wantText    string
	}{
		{name: "unknown", probeAbsent: true, wantText: "known local Agent session"},
		{name: "probe timeout", wantKind: proto.ToolErrorUnavailable, wantText: "retry in a moment"},
		{name: "index gap", probeAbsent: true, sessionsErr: errors.New("index unavailable"), wantKind: proto.ToolErrorUnavailable, wantText: "retry in a moment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, provider := newStoreLookupHost(t)
			h.lookup.probeAbsent = tc.probeAbsent
			h.lookup.sessionsErr = tc.sessionsErr
			res := New(h, &Approvals{}).Store(t.Context(), "mac", "caller", storePrepareArgs(t), false)
			if !res.IsError || res.ErrorKind != tc.wantKind {
				t.Fatalf("Store = %+v, want error kind %q", res, tc.wantKind)
			}
			if text := res.Content[0].Text; !strings.Contains(text, tc.wantText) {
				t.Fatalf("error text %q missing %q", text, tc.wantText)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if len(provider.phases) != 0 {
				t.Fatalf("provider called before session verification: %v", provider.phases)
			}
		})
	}
}

func TestStoreAcceptsNodeAttestedFilteredSession(t *testing.T) {
	h, provider := newStoreLookupHost(t)
	h.lookup.ledgerOK = true
	ctx := assistantwire.WithVerifiedSecretStoreCaller(t.Context(), "managed-launcher-session")
	res := New(h, &Approvals{}).Store(ctx, "mac", "managed-launcher-session", storePrepareArgs(t), false)
	if !res.IsError || strings.Contains(res.Content[0].Text, "known local Agent session") {
		t.Fatalf("attested caller did not reach the approval gate: %+v", res)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.phases) != 1 || provider.phases[0] != "describe" {
		t.Fatalf("provider phases = %v, want describe after verification", provider.phases)
	}
}

// A guest's conversation reached under one of its aliases is still a guest's: Store checks the caller's id and the
// row's primary id, and an unreadable guest table is unavailable.
func TestStoreRejectsGuestSessionReachedByAlias(t *testing.T) {
	primary := proto.Session{MachineID: "mac", SessionID: "guest-primary"}
	primary.SetAliases([]string{"guest-alias"})
	for _, tc := range []struct {
		name     string
		guestErr error
		wantKind string
		wantText string
	}{
		{name: "guest", wantText: "unavailable in this session"},
		{name: "guest table unreadable", guestErr: errors.New("guest table unavailable"), wantKind: proto.ToolErrorUnavailable, wantText: "guest status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, provider := newStoreLookupHost(t)
			h.lookup.sessions, h.lookup.ledgerOK = []proto.Session{primary}, true
			h.guests, h.guestErr = map[string]bool{primary.SessionID: true}, tc.guestErr
			res := New(h, &Approvals{}).Store(t.Context(), "mac", "guest-alias", storePrepareArgs(t), false)
			if !res.IsError || res.ErrorKind != tc.wantKind || !strings.Contains(res.Content[0].Text, tc.wantText) {
				t.Fatalf("Store = %+v, want %q (kind %q)", res, tc.wantText, tc.wantKind)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if len(provider.phases) != 0 {
				t.Fatalf("provider called for a guest session: %v", provider.phases)
			}
		})
	}
}

// The provider's describe failures reach the caller as actionable errors of the right kind, never the opaque fallback.
func TestStoreDescribeSurfacesActionableLockAndOfflineErrors(t *testing.T) {
	for _, tc := range []struct {
		code     string
		want     string
		wantKind string
	}{
		{"authorization_required", "Check again", proto.ToolErrorUnavailable},
		{"locked", "locked or op is not authorized", proto.ToolErrorUnavailable},
		{"not_signed_in", "locked or op is not authorized", proto.ToolErrorUnavailable},
		{"offline", "offline", proto.ToolErrorUnavailable},
		{"not_found", "onepassword_search", ""},
		{"op_missing", "not installed", proto.ToolErrorUnavailable},
		{"rate_limited", "rate limit reached", proto.ToolErrorRateLimited},
		{"refused", "refused this storage target", ""},
	} {
		t.Run(tc.code, func(t *testing.T) {
			h, provider := newStoreLookupHost(t)
			h.lookup.listed = map[string]proto.Session{"writer": {MachineID: "mac", SessionID: "writer", Title: "Write test"}}
			provider.err = &extmgr.SecretError{Code: tc.code}
			res := New(h, &Approvals{}).Store(t.Context(), "mac", "writer", storePrepareArgs(t), false)
			if !res.IsError || res.ErrorKind != tc.wantKind {
				t.Fatalf("%s: %+v, want ErrorKind %q", tc.code, res, tc.wantKind)
			}
			got := res.Content[0].Text
			if !strings.Contains(got, tc.want) || strings.Contains(got, "could not describe the secret storage target") {
				t.Fatalf("%s: got %q, want substring %q and no opaque fallback", tc.code, got, tc.want)
			}
		})
	}
}
