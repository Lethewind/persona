package secrets

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// lookupFake answers only the session-presence calls. Host's other methods
// remain nil because these tests stop before cards, providers and guests.
type lookupFake struct {
	Host
	listed      map[string]proto.Session
	sessions    []proto.Session
	sessionsErr error
	probeAbsent bool
	probeCalls  int
	ledgerRow   proto.Session
	ledgerOK    bool
	ledgerErr   error
	ledgerCalls int
}

func (h *lookupFake) Sessions(context.Context, string) ([]proto.Session, error) {
	return h.sessions, h.sessionsErr
}

func (h *lookupFake) VerifySession(_ context.Context, machine, session string, assumePresent bool) (proto.Session, bool, bool, error) {
	if row, ok := h.listed[session]; ok {
		return row, true, false, nil
	}
	if !assumePresent { // the root's live probe decides absence only: a live hit without a row stays uncertain
		h.probeCalls++
		return proto.Session{}, false, h.probeAbsent, nil
	}
	h.ledgerCalls++
	if h.ledgerErr != nil {
		return proto.Session{}, false, false, h.ledgerErr
	}
	if h.ledgerRow.SessionID == "" {
		h.ledgerRow = localCallerRow(machine, session)
	}
	return h.ledgerRow, h.ledgerOK, !h.ledgerOK, nil
}

func TestResolveCallerSessionKnownForEveryLocalLauncher(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "agy", "external-launcher"} {
		t.Run(agent, func(t *testing.T) {
			row := proto.Session{MachineID: "mac", SessionID: "live-" + agent, Agent: agent, Title: "Managed by " + agent}
			h := &lookupFake{listed: map[string]proto.Session{row.SessionID: row}}
			got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", row.SessionID, false)
			if !known || uncertain || got.SessionID != row.SessionID {
				t.Fatalf("resolve = (%+v, known=%v, uncertain=%v), want %s", got, known, uncertain, row.SessionID)
			}
			if h.probeCalls != 0 {
				t.Fatalf("cached session made %d probes", h.probeCalls)
			}
		})
	}
}

func TestResolveCallerSessionExactAlias(t *testing.T) {
	primary := proto.Session{MachineID: "mac", SessionID: "01234567-89ab-cdef-0123-456789abcdef"}
	primary.SetAliases([]string{"agy-conversation-1"})
	h := &lookupFake{sessions: []proto.Session{primary}, probeAbsent: true, ledgerOK: true}
	got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "agy-conversation-1", false)
	if !known || uncertain || got.SessionID != primary.SessionID {
		t.Fatalf("alias: %+v known=%v uncertain=%v, want the primary row known", got, known, uncertain)
	}
}

func TestResolveCallerSessionPrefixAndAmbiguousAliasesFailClosed(t *testing.T) {
	primary := proto.Session{MachineID: "mac", SessionID: "01234567-89ab-cdef-0123-456789abcdef"}
	t.Run("prefix is not an alias", func(t *testing.T) {
		h := &lookupFake{sessions: []proto.Session{primary}, probeAbsent: true}
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "01234567", false)
		if known || uncertain {
			t.Fatalf("prefix: known=%v uncertain=%v, want authoritative rejection", known, uncertain)
		}
	})
	t.Run("ambiguous alias", func(t *testing.T) {
		a := proto.Session{MachineID: "mac", SessionID: "a"}
		a.SetAliases([]string{"shared-alias"})
		b := proto.Session{MachineID: "mac", SessionID: "b"}
		b.SetAliases([]string{"shared-alias"})
		h := &lookupFake{sessions: []proto.Session{a, b}, probeAbsent: true}
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "shared-alias", false)
		if known || uncertain {
			t.Fatalf("ambiguous alias: known=%v uncertain=%v, want authoritative rejection", known, uncertain)
		}
	})
}

func TestResolveCallerSessionNodeListCoversCacheGap(t *testing.T) {
	row := proto.Session{MachineID: "mac", SessionID: "node-live"}
	h := &lookupFake{sessions: []proto.Session{row}, ledgerOK: true}
	got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "node-live", false)
	if !known || uncertain || got.SessionID != "node-live" || h.probeCalls != 0 {
		t.Fatalf("listed row = (%+v, known=%v, uncertain=%v, probes=%d)", got, known, uncertain, h.probeCalls)
	}
	// Without the machine's list an alias cannot be told from a primary id: unavailable, never a guess.
	h.sessionsErr = errors.New("logical index unavailable")
	if _, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "node-live", false); known || !uncertain {
		t.Fatalf("node hit without the list: known=%v uncertain=%v, want unavailable", known, uncertain)
	}
}

// An alias of an archived, deleted or guest's conversation never reaches a pass: the archive-only and tombstone rows
// refuse it before any probe, and an alias no list names (a tombstone keeps no aliases) is at most uncertain, since a
// live hit cannot say which conversation it names.
func TestResolveCallerSessionAliasOfArchivedOrDeletedIsRefused(t *testing.T) {
	archived := proto.Session{MachineID: "mac", SessionID: "primary-archived", Archived: true}
	archived.SetAliases([]string{"alias-archived"})
	deleted := proto.Session{MachineID: "mac", SessionID: "primary-deleted"}
	deleted.SetAliases([]string{"alias-deleted"})
	deleted.SetDeleted(true)
	for _, attested := range []bool{false, true} {
		for _, alias := range []string{"alias-archived", "alias-deleted"} {
			h := &lookupFake{sessions: []proto.Session{archived, deleted}, ledgerOK: true}
			ctx := t.Context()
			if attested {
				ctx = assistantwire.WithVerifiedSecretStoreCaller(ctx, alias)
			}
			_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(ctx, "mac", alias, false)
			if known || uncertain || h.probeCalls != 0 || h.ledgerCalls != 0 {
				t.Fatalf("%s (attested=%v): known=%v uncertain=%v probes=%d ledger=%d, want refused before any probe",
					alias, attested, known, uncertain, h.probeCalls, h.ledgerCalls)
			}
		}
	}
	h := &lookupFake{ledgerOK: true} // cache miss; the node's sessions.exists would say yes for the alias
	if _, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "alias-of-tombstone", false); known || !uncertain {
		t.Fatalf("unlisted alias with a live hit: known=%v uncertain=%v, want unavailable", known, uncertain)
	}
}

func TestResolveCallerSessionAttestationCoversFilteredAndUnpushedSession(t *testing.T) {
	h := &lookupFake{ledgerOK: true, sessionsErr: errors.New("session list unavailable")}
	ctx := assistantwire.WithVerifiedSecretStoreCaller(t.Context(), "managed-launcher-session")
	got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(ctx, "mac", "managed-launcher-session", false)
	if !known || uncertain || got.SessionID != "managed-launcher-session" {
		t.Fatalf("attested caller = (%+v, known=%v, uncertain=%v)", got, known, uncertain)
	}
	if h.probeCalls != 0 {
		t.Fatalf("attested caller made %d live probes", h.probeCalls)
	}

	// An attestation for one id never authorizes another id.
	_, known, uncertain = New(h, &Approvals{}).resolveCallerSession(ctx, "mac", "forged-session", false)
	if known || !uncertain {
		t.Fatalf("mismatched attestation: known=%v uncertain=%v, want uncertain fail-closed", known, uncertain)
	}
}

func TestResolveCallerSessionEmptyIDIsRejectedWithoutRPC(t *testing.T) {
	h := &lookupFake{}
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "", false)
	if known || uncertain || h.probeCalls != 0 || h.ledgerCalls != 0 {
		t.Fatalf("empty id: known=%v uncertain=%v probes=%d ledger=%d", known, uncertain, h.probeCalls, h.ledgerCalls)
	}
}

func TestResolveCallerSessionUnknownIsConfirmedAbsent(t *testing.T) {
	h := &lookupFake{probeAbsent: true}
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "not-registered", false)
	if known || uncertain {
		t.Fatalf("unknown session: known=%v uncertain=%v, want stable rejection", known, uncertain)
	}
}

func TestResolveCallerSessionTransientFailuresAreUncertain(t *testing.T) {
	t.Run("probe timeout", func(t *testing.T) {
		h := &lookupFake{} // neither present nor absent: the root probe is uncertain
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "live", false)
		if known || !uncertain {
			t.Fatalf("probe error: known=%v uncertain=%v, want unavailable", known, uncertain)
		}
	})
	t.Run("index read failure after absence", func(t *testing.T) {
		h := &lookupFake{probeAbsent: true, sessionsErr: errors.New("logical index unavailable")}
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "logical-root", false)
		if known || !uncertain {
			t.Fatalf("index error: known=%v uncertain=%v, want unavailable", known, uncertain)
		}
	})
}

func TestResolveCallerSessionArchivedOnlyRowDoesNotPass(t *testing.T) {
	row := proto.Session{MachineID: "mac", SessionID: "archived-caller", Archived: true}
	h := &lookupFake{sessions: []proto.Session{row}, probeAbsent: true}
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", row.SessionID, false)
	if known || uncertain {
		t.Fatalf("archive-only row: known=%v uncertain=%v, want fail-closed rejection", known, uncertain)
	}
}

func TestResolveCallerSessionDeletedButRunningIsRejectedByLedger(t *testing.T) {
	h := &lookupFake{ledgerOK: false}
	ctx := assistantwire.WithVerifiedSecretStoreCaller(t.Context(), "deleted-running")
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(ctx, "mac", "deleted-running", false)
	if known || uncertain {
		t.Fatalf("deleted live process: known=%v uncertain=%v, want authoritative rejection", known, uncertain)
	}
}

func TestResolveCallerSessionUnreadableLedgerWithAttestationIsUnavailable(t *testing.T) {
	h := &lookupFake{ledgerErr: errors.New("deletion ledger unavailable")}
	ctx := assistantwire.WithVerifiedSecretStoreCaller(t.Context(), "attested-live")
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(ctx, "mac", "attested-live", false)
	if known || !uncertain {
		t.Fatalf("ledger error: known=%v uncertain=%v, want unavailable", known, uncertain)
	}
}
