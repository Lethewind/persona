package store

import (
	"bytes"
	"encoding/json"
	"testing"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func strPtr(s string) *byte {
	return unsafe.StringData(s)
}

func makeSyntheticColdClaimMember(refID, id, hotRefID string) entry.ColdClaimMember {
	return entry.ColdClaimMember{
		RefID:      refID,
		ID:         id,
		HotRefID:   hotRefID,
		DeadCause:  "superseded_by_newer",
		PersonFact: true,
		Groups: []entry.ClaimGroup{
			{
				ID:  "cg-alpha-0001",
				SN:  []string{"Project-Orchard", "Team-Canvas"},
				Sit: "weekly planning review",
				Exc: "urgent outage override",
				K: entry.ClaimKey{
					Sc: []entry.ClaimScope{
						{K: "project", N: "project-orchard"},
						{K: "space", N: "space-workbench"},
					},
					Ss: entry.ClaimStated,
					B:  entry.ClaimBornOnboarding,
					R:  "workspace",
					To: []string{"release-checklist", "qa-signoff"},
					T: &entry.ClaimTime{
						F:    "2026-01-15",
						U:    "2026-06-30",
						Todo: "todo-synthetic-42",
						H:    "medium",
					},
					C: "0123456789abcdef",
				},
				P: []entry.ClaimCoord{
					{
						S:   "chat",
						RK:  "group",
						T:   "2026-02-01",
						Sp:  "space-workbench",
						Ws:  "ws-sandbox",
						Cls: "work",
						Au:  "self",
						Ro:  "owner",
						Era: "era-2026",
					},
				},
				U: []entry.ClaimUnit{
					{
						R: "room-alpha-1",
						C: "2026-02-01",
						X: []entry.ClaimUnitCoord{
							{I: 0, D: "2026-02-01,2026-02-03"},
						},
					},
				},
			},
			{
				ID: "cg-empty-nonnil",
				K:  entry.ClaimKey{Ss: entry.ClaimStated},
				P:  []entry.ClaimCoord{},
				U: []entry.ClaimUnit{
					{R: "room-alpha-1", X: []entry.ClaimUnitCoord{}},
				},
			},
		},
		Seed: &entry.SeedInfo{
			Source:    "onboarding-form",
			Kind:      "rule",
			Category:  "workflow",
			Confirmed: "2026-01-10",
			Effective: "2026-01-10",
			Expiring:  "2026-12-31",
		},
		Fallback: &entry.ColdClaimFallback{
			Reach:   "project",
			Horizon: "long",
			Scopes: []entry.Scope{
				{Kind: "project", Name: "project-orchard"},
			},
			Vt: &entry.ValidTime{
				F: "2026-01-15",
				T: "2026-06-30",
				P: "day",
				B: "explicit",
			},
			Evidence: []entry.Evidence{
				{
					Source:       "chat",
					Ref:          "msg-synthetic-1",
					Day:          "2026-02-01",
					Who:          "alice",
					Workspace:    "ws-sandbox",
					Space:        "space-workbench",
					SessionClass: entry.SessionClass("work"),
					Authority:    entry.SpeakerAuthority("self"),
					Role:         "owner",
					Era:          "era-2026",
					Ch:           entry.Channel("direct"),
				},
			},
		},
		Members: []entry.ColdClaimMember{
			{
				ID:        "nested-cold-member-9",
				DeadCause: "superseded_by_newer",
				Groups: []entry.ClaimGroup{
					{
						ID:  "cg-alpha-0001",
						Sit: "weekly planning review",
						K:   entry.ClaimKey{Ss: entry.ClaimStated},
						P:   []entry.ClaimCoord{{S: "chat", Sp: "space-workbench", Ws: "ws-sandbox"}},
						U:   []entry.ClaimUnit{{R: "room-alpha-1", X: []entry.ClaimUnitCoord{{I: 0, D: "2026-02-01,2026-02-03"}}}},
					},
				},
			},
		},
	}
}

func TestColdClaimMemberLoadTimeInterningAndJSONParity(t *testing.T) {
	dir := t.TempDir()

	// Build two distinct containers carrying identical repeated ColdClaimMember
	// strings and overlapping member IDs, then persist via JSON and reload via Open
	// (which runs decodeStateStream + State.InternStrings with a temporary load-time pool).
	c1 := &entry.Entry{
		ID:      "container-1",
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Type:    "workflow",
		Text:    "Synthetic workflow container one",
		First:   "2026-01-15",
		Last:    "2026-02-03",
		Members: []string{"cold-member-shared", "nested-cold-member-9"},
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				makeSyntheticColdClaimMember("cold-ref-1", "cold-member-shared", "hot-target-1"),
			},
		},
	}
	c2 := &entry.Entry{
		ID:      "container-2",
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Type:    "workflow",
		Text:    "Synthetic workflow container two",
		First:   "2026-01-15",
		Last:    "2026-02-03",
		Members: []string{"cold-member-shared", "nested-cold-member-9"},
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				makeSyntheticColdClaimMember("cold-ref-1", "cold-member-shared", "hot-target-1"),
			},
		},
	}

	origMS1, err := json.Marshal(c1.MemberSummary)
	if err != nil {
		t.Fatalf("marshal original c1 MemberSummary: %v", err)
	}
	origMS2, err := json.Marshal(c2.MemberSummary)
	if err != nil {
		t.Fatalf("marshal original c2 MemberSummary: %v", err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open initial store: %v", err)
	}
	s.S.Entries[c1.ID] = c1
	s.S.Entries[c2.ID] = c2
	if err := s.Save(); err != nil {
		_ = s.Close()
		t.Fatalf("Save store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close initial store: %v", err)
	}

	reloaded, err := Open(dir)
	if err != nil {
		t.Fatalf("Open reloaded store: %v", err)
	}
	defer reloaded.Close()
	rc1 := reloaded.S.Entries[c1.ID]
	rc2 := reloaded.S.Entries[c2.ID]
	if rc1 == nil || rc2 == nil || rc1.MemberSummary == nil || rc2.MemberSummary == nil {
		t.Fatalf("expected reloaded containers with MemberSummary, got %v / %v", rc1, rc2)
	}

	// 1. Byte-for-byte JSON parity (including non-nil empty P, U, X slices).
	gotMS1, err := json.Marshal(rc1.MemberSummary)
	if err != nil {
		t.Fatalf("marshal reloaded c1 MemberSummary: %v", err)
	}
	gotMS2, err := json.Marshal(rc2.MemberSummary)
	if err != nil {
		t.Fatalf("marshal reloaded c2 MemberSummary: %v", err)
	}
	if !bytes.Equal(origMS1, gotMS1) {
		t.Fatalf("c1 MemberSummary JSON mismatch:\ngot:  %s\nwant: %s", gotMS1, origMS1)
	}
	if !bytes.Equal(origMS2, gotMS2) {
		t.Fatalf("c2 MemberSummary JSON mismatch:\ngot:  %s\nwant: %s", gotMS2, origMS2)
	}

	// 2. Repeated strings share backing storage across containers and between
	// Entry.Members and ColdClaimMember fields via the load-time temporary pool.
	m1 := &rc1.MemberSummary.ColdClaims[0]
	m2 := &rc2.MemberSummary.ColdClaims[0]
	assertShared := func(name, a, b string) {
		t.Helper()
		if a != b {
			t.Fatalf("%s value mismatch: %q vs %q", name, a, b)
		}
		if strPtr(a) != strPtr(b) {
			t.Fatalf("%s expected shared backing pointer across load-time pool, got distinct allocations for %q", name, a)
		}
	}

	assertShared("Members[0] vs ColdClaim.ID", rc1.Members[0], m1.ID)
	assertShared("Members[0] across containers", rc1.Members[0], rc2.Members[0])
	assertShared("ColdClaim.RefID", m1.RefID, m2.RefID)
	assertShared("ColdClaim.ID", m1.ID, m2.ID)
	assertShared("ColdClaim.HotRefID", m1.HotRefID, m2.HotRefID)
	assertShared("ColdClaim.DeadCause", m1.DeadCause, m2.DeadCause)

	g1, g2 := &m1.Groups[0], &m2.Groups[0]
	assertShared("Group.ID", g1.ID, g2.ID)
	assertShared("Group.Sit", g1.Sit, g2.Sit)
	assertShared("Group.Exc", g1.Exc, g2.Exc)
	assertShared("Group.SN[0]", g1.SN[0], g2.SN[0])
	assertShared("Group.K.Sc[0].N", g1.K.Sc[0].N, g2.K.Sc[0].N)
	assertShared("Group.K.Sc[1].N", g1.K.Sc[1].N, g2.K.Sc[1].N)
	assertShared("Group.K.To[0]", g1.K.To[0], g2.K.To[0])
	assertShared("Group.K.T.Todo", g1.K.T.Todo, g2.K.T.Todo)
	assertShared("Group.P[0].Sp", g1.P[0].Sp, g2.P[0].Sp)
	assertShared("Group.P[0].Ws", g1.P[0].Ws, g2.P[0].Ws)
	assertShared("Group.U[0].R", g1.U[0].R, g2.U[0].R)
	assertShared("Group.U[0].X[0].D", g1.U[0].X[0].D, g2.U[0].X[0].D)

	assertShared("Seed.Source", m1.Seed.Source, m2.Seed.Source)
	assertShared("Fallback.Scopes[0].Name", m1.Fallback.Scopes[0].Name, m2.Fallback.Scopes[0].Name)
	assertShared("Fallback.Evidence[0].Who", m1.Fallback.Evidence[0].Who, m2.Fallback.Evidence[0].Who)
	assertShared("Fallback.Evidence[0].Space", m1.Fallback.Evidence[0].Space, m2.Fallback.Evidence[0].Space)
	assertShared("Nested.ID vs Members[1]", m1.Members[0].ID, rc1.Members[1])
	assertShared("Nested.Group.Sit vs Parent.Group.Sit", m1.Members[0].Groups[0].Sit, g1.Sit)

	// 3. Slice capacities are tightly clipped after streaming decode.
	if cap(rc1.MemberSummary.ColdClaims) != len(rc1.MemberSummary.ColdClaims) {
		t.Fatalf("ColdClaims cap=%d != len=%d", cap(rc1.MemberSummary.ColdClaims), len(rc1.MemberSummary.ColdClaims))
	}
	if cap(m1.Groups) != len(m1.Groups) {
		t.Fatalf("Groups cap=%d != len=%d", cap(m1.Groups), len(m1.Groups))
	}
	if cap(g1.P) != len(g1.P) || cap(g1.U) != len(g1.U) {
		t.Fatalf("ClaimGroup slices not clipped: P cap=%d len=%d, U cap=%d len=%d", cap(g1.P), len(g1.P), cap(g1.U), len(g1.U))
	}
	if m1.Groups[1].P == nil || m1.Groups[1].U[0].X == nil {
		t.Fatalf("empty non-nil P/X slices must remain non-nil to preserve JSON parity")
	}
}
