package memorydream

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLeaderProgressKeyIsScopedPerSession(t *testing.T) {
	if got := LeaderProgressKey("leader-a"); got != ProgressKey+".leader.leader-a" {
		t.Fatalf("leader key = %q", got)
	}
	if LeaderProgressKey("a") == LeaderProgressKey("b") || LeaderProgressKey("a") == ProgressKey {
		t.Fatal("leader watermark keys must be distinct from each other and from the main key")
	}
}

func TestPreferencesUsesPerScopeProgressKey(t *testing.T) {
	store := make(preferencesTestStore)
	mainBefore := Progress{Machine: "server", Session: "main", Seq: 1, CheckedAt: time.Now().Add(-48 * time.Hour)}
	leaderBefore := Progress{Machine: "server", Session: "leader-1", Seq: 2, CheckedAt: time.Now().Add(-48 * time.Hour)}
	if err := store.PutSetting(t.Context(), ProgressKey, mainBefore); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), LeaderProgressKey("leader-1"), leaderBefore); err != nil {
		t.Fatal(err)
	}
	h := &preferencesTestHost{page: Page{Items: []proto.Item{
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "Leader correction"},
	}}}
	p := PreferencesOn(store, h).
		WithProgressKey(LeaderProgressKey("leader-1")).
		WithScope(progressScopeLeader)
	p.Run(t.Context(), "server", "leader-1", "/home/example", "default")

	var mainGot Progress
	if ok, err := store.Setting(t.Context(), ProgressKey, &mainGot); err != nil || !ok {
		t.Fatalf("read main progress: ok=%v err=%v", ok, err)
	}
	if mainGot.Seq != 1 || mainGot.Session != "main" {
		t.Fatalf("main checkpoint must be untouched by a leader pass: %+v", mainGot)
	}
	var leaderGot Progress
	if ok, err := store.Setting(t.Context(), LeaderProgressKey("leader-1"), &leaderGot); err != nil || !ok {
		t.Fatalf("read leader progress: ok=%v err=%v", ok, err)
	}
	if leaderGot.Seq != 3 || leaderGot.Session != "leader-1" || leaderGot.Scope != progressScopeLeader {
		t.Fatalf("leader checkpoint = %+v, want seq 3 session leader-1 scope %q", leaderGot, progressScopeLeader)
	}
	if h.generated != 1 {
		t.Fatalf("leader pass should call the model once, got %d", h.generated)
	}
}

func TestSelectDreamLeadersFiltersAndCaps(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	busy := map[string]bool{"busy": true}
	isBusy := func(s string) bool { return busy[s] }
	in := []dreamLeaderTarget{
		{machine: "mac", session: "online-a", online: true},
		{machine: "mac", session: "online-b", online: true},
		{machine: "mac", session: "online-c", online: true}, // capped
		{machine: "mac", session: "main", online: true},     // excluded: main
		{machine: "mac", session: "offline", online: false}, // excluded
		{machine: "other", session: "remote", online: true}, // excluded: different machine
		{machine: "mac", session: "busy", online: true},     // excluded: busy
		{machine: "", session: "no-machine", online: true},  // excluded
	}
	got := selectDreamLeaders(in, "main", "mac", same, isBusy)
	if len(got) != maxLeaderDreamPasses {
		t.Fatalf("selected %d leaders, want cap %d: %+v", len(got), maxLeaderDreamPasses, got)
	}
	if got[0].session != "online-a" || got[1].session != "online-b" {
		t.Fatalf("unexpected selection order: %+v", got)
	}
}

func TestLeaderSpaceGateFailClosed(t *testing.T) {
	// A regular row that the authoritative space resolution positively confirms as known and empty is admitted.
	if !leaderSpaceAllowed(proto.Session{SessionID: "dir-1", Space: ""}, true, "", true) {
		t.Fatal("regular-space known row must be allowed")
	}
	cases := map[string]struct {
		row           proto.Session
		rowOK         bool
		authoritative string
		spaceKnown    bool
	}{
		"unknown live row":               {proto.Session{}, false, "", false},
		"unresolved logical placeholder": {proto.Session{SessionID: "logical-1"}, true, "", false},
		"authoritative space unknown":    {proto.Session{SessionID: "logical-2"}, true, "", false},
		"authoritative names a space":    {proto.Session{SessionID: "logical-3"}, true, "project-x", true},
		"health space":                   {proto.Session{SessionID: "h", Space: "health"}, true, "health", true},
		"other space":                    {proto.Session{SessionID: "sp", Space: "project-x"}, true, "project-x", true},
		"health via cwd":                 {proto.Session{SessionID: "h2", Cwd: "/home/u/.persona/health"}, true, "health", true},
	}
	for name, tc := range cases {
		if leaderSpaceAllowed(tc.row, tc.rowOK, tc.authoritative, tc.spaceKnown) {
			t.Fatalf("%s must be excluded fail closed", name)
		}
	}
}

// TestLeaderSpaceEligibleRequiresAuthoritativeKnownSpace pins the P1 root cause: a logical placeholder whose physical
// segment is unavailable can come back ok=true with empty Space/Cwd from the node row, so runSpace alone is empty; the
// component must still ask ConversationRowSpace and reject known=false.
func TestLeaderSpaceEligibleRequiresAuthoritativeKnownSpace(t *testing.T) {
	base := platformtest.NewBase(t)
	h := &fakeHost{FakeBase: base, rowSpace: "", rowSpaceKnown: false}
	comp := New(h)
	row := proto.Session{SessionID: "logical-unresolved"}
	if comp.leaderSpaceEligible(t.Context(), row, true) {
		t.Fatal("unresolved authoritative space must be rejected even though the row has empty Space/Cwd")
	}

	h.rowSpace, h.rowSpaceKnown = "", true
	if !comp.leaderSpaceEligible(t.Context(), proto.Session{SessionID: "regular"}, true) {
		t.Fatal("authoritatively known empty space must be admitted")
	}

	h.rowSpace, h.rowSpaceKnown = "health", true
	if comp.leaderSpaceEligible(t.Context(), proto.Session{SessionID: "health-row", Space: "health"}, true) {
		t.Fatal("health space must be rejected")
	}
}

func TestPickLeaderPassesDoesNotLetSkippedSeatsConsumeCap(t *testing.T) {
	targets := []dreamLeaderTarget{
		{session: "caught-up-1"}, // probe false: due? no / no new input
		{session: "caught-up-2"}, // probe false
		{session: "due-1"},
		{session: "due-2"},
		{session: "due-3"}, // beyond cap
	}
	probe := func(in dreamLeaderTarget) bool {
		return strings.HasPrefix(in.session, "due-")
	}
	got := pickLeaderPasses(targets, maxLeaderDreamPasses, probe)
	if len(got) != maxLeaderDreamPasses {
		t.Fatalf("got %d passes, want cap %d: %+v", len(got), maxLeaderDreamPasses, got)
	}
	if got[0].session != "due-1" || got[1].session != "due-2" {
		t.Fatalf("skipped heads must not consume cap; got %+v", got)
	}
}

func TestRecoveryResumeOnlyKeepsLeaderWritesFull(t *testing.T) {
	// A fresh leader run whose session differs from main must not be forced into resume-only by the main-drift
	// condition; other safety triggers still apply.
	if recoveryResumeOnly(false, true, false, false, true) {
		t.Fatal("leader scope with binding-main drift must not be resume-only")
	}
	if !recoveryResumeOnly(false, true, false, false, false) {
		t.Fatal("main-chat drift must still force resume-only")
	}
	for name, got := range map[string]bool{
		"aged":         recoveryResumeOnly(true, false, false, false, true),
		"cannotCommit": recoveryResumeOnly(false, false, true, false, true),
		"busy":         recoveryResumeOnly(false, false, false, true, true),
	} {
		if !got {
			t.Fatalf("%s must force resume-only", name)
		}
	}
	if recoveryResumeOnly(false, false, false, false, true) {
		t.Fatal("fresh committable leader run should apply in full")
	}
}

func TestRecoveryLeaderScopeUsesPersistedScope(t *testing.T) {
	// checkpoint-key routing: an explicit leader scope stays a leader even if the binding's current main has rotated.
	if !recoveryLeaderScope(&Progress{Scope: progressScopeLeader, Session: "old-main"}, "new-main") {
		t.Fatal("persisted leader scope must be recognized independently of the current main")
	}
	// An explicit main scope is never promoted to leader just because the owner rotated main.
	if recoveryLeaderScope(&Progress{Scope: progressScopeMain, Session: "old-main"}, "new-main") {
		t.Fatal("persisted main scope must remain main after a main rotation")
	}
	// Legacy records without Scope keep the session-vs-main heuristic for checkpoint routing.
	if !recoveryLeaderScope(&Progress{Session: "leader-1"}, "main") {
		t.Fatal("legacy session differing from main must be treated as leader for key routing")
	}
	if recoveryLeaderScope(&Progress{Session: "main"}, "main") {
		t.Fatal("legacy session equal to main must stay main")
	}
	if recoveryLeaderScope(nil, "main") {
		t.Fatal("nil progress must fail toward main protection")
	}

	// The drift exemption is strict: only an explicit leader scope qualifies. Legacy and explicit-main records stay
	// under the main-drift safeguard even when their session differs from the current main.
	if !explicitLeaderScope(&Progress{Scope: progressScopeLeader}) {
		t.Fatal("explicit leader scope must exempt drift")
	}
	for name, p := range map[string]*Progress{
		"explicit main":   {Scope: progressScopeMain, Session: "old-main"},
		"legacy no scope": {Session: "old-main"},
		"nil":             nil,
	} {
		if explicitLeaderScope(p) {
			t.Fatalf("%s must not qualify for the leader drift exemption", name)
		}
	}

	// checkpointKeyForRun honors the persisted main scope even under a rotated binding main.
	rotatedMain := Run{Change: &Change{Progress: &Progress{Scope: progressScopeMain, Session: "old-main"}}}
	if got := checkpointKeyForRun(rotatedMain, "new-main"); got != ProgressKey {
		t.Fatalf("rotated main run must checkpoint to the main key, got %q", got)
	}
	leader := Run{Change: &Change{Progress: &Progress{Scope: progressScopeLeader, Session: "leader-9"}}}
	if got := checkpointKeyForRun(leader, "new-main"); got != LeaderProgressKey("leader-9") {
		t.Fatalf("leader run must checkpoint to its own key, got %q", got)
	}
}

// TestMemoryDreamOutcomeMainRotationKeepsDriftSafeguard is the P2 end-to-end regression: an interrupted main preference
// run whose progress session is the old main while the binding now names a rotated main must still be recovered
// resume-only (no fresh full write), whereas an explicitly scoped leader run is recovered in full.
func TestMemoryDreamOutcomeMainRotationKeepsDriftSafeguard(t *testing.T) {
	base := platformtest.NewBase(t)
	fh := &fakeHost{FakeBase: base, idle: true, binding: NewBinding("server", "new-main", true, func(context.Context) string {
		return "server"
	})}
	var resumeOnlySeen []bool
	fh.HandleCalls(func(_ context.Context, _, _ string, params any) (any, error) {
		m := params.(map[string]any)
		resumeOnlySeen = append(resumeOnlySeen, m["resume_only"] == true)
		return WriteResult{State: Applied}, nil
	})
	comp := New(fh)

	mainRun := Run{
		ID:        "main-rotated",
		Kind:      assistantwire.MemoryDreamKindPreferences,
		StartedAt: time.Now(),
		Change: &Change{
			Before:   "before",
			After:    "after",
			Cwd:      "/home/me",
			Progress: &Progress{Scope: progressScopeMain, Machine: "server", Session: "old-main"},
		},
	}
	if _, _, err := comp.memoryDreamOutcome(t.Context(), mainRun); err != nil {
		t.Fatal(err)
	}
	if len(resumeOnlySeen) != 1 || !resumeOnlySeen[0] {
		t.Fatalf("rotated main run must apply resume_only=true, got %v", resumeOnlySeen)
	}

	resumeOnlySeen = nil
	leaderRun := Run{
		ID:        "leader-scoped",
		Kind:      assistantwire.MemoryDreamKindPreferences,
		StartedAt: time.Now(),
		Change: &Change{
			Before:   "before",
			After:    "after",
			Cwd:      "/home/me",
			Progress: &Progress{Scope: progressScopeLeader, Machine: "server", Session: "leader-1"},
		},
	}
	if _, _, err := comp.memoryDreamOutcome(t.Context(), leaderRun); err != nil {
		t.Fatal(err)
	}
	if len(resumeOnlySeen) != 1 || resumeOnlySeen[0] {
		t.Fatalf("explicit leader run must apply resume_only=false (full write), got %v", resumeOnlySeen)
	}

	// A pre-Scope intent whose session differs from the rotated current main is ambiguous between a rotated-away main
	// run and a legacy leader; it must stay resume-only (fail toward the main drift safeguard).
	resumeOnlySeen = nil
	legacyRun := Run{
		ID:        "legacy-ambiguous",
		Kind:      assistantwire.MemoryDreamKindPreferences,
		StartedAt: time.Now(),
		Change: &Change{
			Before:   "before",
			After:    "after",
			Cwd:      "/home/me",
			Progress: &Progress{Machine: "server", Session: "old-main"},
		},
	}
	if _, _, err := comp.memoryDreamOutcome(t.Context(), legacyRun); err != nil {
		t.Fatal(err)
	}
	if len(resumeOnlySeen) != 1 || !resumeOnlySeen[0] {
		t.Fatalf("legacy ambiguous run must stay resume_only=true under drift, got %v", resumeOnlySeen)
	}
}

func TestCheckpointKeyForRunScopesLeaderRecovery(t *testing.T) {
	main := "main-chat"
	mainRun := Run{Change: &Change{Progress: &Progress{Session: main}}}
	if got := checkpointKeyForRun(mainRun, main); got != ProgressKey {
		t.Fatalf("main run key = %q, want %q", got, ProgressKey)
	}
	leaderRun := Run{Change: &Change{Progress: &Progress{Session: "leader-9"}}}
	if got := checkpointKeyForRun(leaderRun, main); got != LeaderProgressKey("leader-9") {
		t.Fatalf("leader run key = %q", got)
	}
	noProgress := Run{}
	if got := checkpointKeyForRun(noProgress, main); got != ProgressKey {
		t.Fatalf("run without progress key = %q, want %q", got, ProgressKey)
	}
}

func TestLeadersSwitchDefaultsOff(t *testing.T) {
	ctx := context.Background()
	if leadersEnabled(ctx, nil) {
		t.Fatal("nil store must default the leader switch off")
	}
	store := make(preferencesTestStore)
	if leadersEnabled(ctx, store) {
		t.Fatal("missing key must default off")
	}
	if err := store.PutSetting(ctx, LeadersSwitchKey, true); err != nil {
		t.Fatal(err)
	}
	if !leadersEnabled(ctx, store) {
		t.Fatal("explicit true must enable the switch")
	}
}

// legacyRootSeatMapping is the exact pre-sink root mapping (memorydream_wire.go at the commit before the logic moved
// into this package), reduced to the seat→machine decision. It is the parity oracle: leaderTargetsFromSeats must
// enumerate the same ids and machines for the same directory records.
func legacyRootSeatMapping(seats []supervisionstore.Record, main, assistantMachine string, directionMachine func(context.Context, string) string) []dreamLeaderTarget {
	out := make([]dreamLeaderTarget, 0, len(seats))
	for _, seat := range seats {
		if seat.ID == "" || seat.ID == main || !seat.IsDirection() || len(seat.Outside) > 0 {
			continue
		}
		machine := seat.MachineID
		if machine == "" {
			machine = directionMachine(context.Background(), seat.ID)
		}
		if machine == "" {
			machine = assistantMachine
		}
		out = append(out, dreamLeaderTarget{machine: machine, session: seat.ID})
	}
	return out
}

// TestLeaderTargetsFromSeatsMatchesRootFiltering is the parity/negative-case check the task requires: the component
// mapping must admit exactly the direction seats the root used to admit and reject every seat that the shared
// supervised directory / scope rules exclude (main chat, space supervisor, outside direction, empty id). The safety
// filtering itself stays inside supervisionstore (the root constructs one Directory with its restricted closure);
// here we assert the scope and machine mapping on the records that directory returns, against the literal old root
// mapping as an oracle.
func TestLeaderTargetsFromSeatsMatchesRootFiltering(t *testing.T) {
	resolve := func(_ context.Context, id string) string {
		switch id {
		case "dir-resolved":
			return "resolved-host"
		case "dir-c", "dir-empty":
			return ""
		default:
			t.Fatalf("unexpected authoritative lookup for %q", id)
			return ""
		}
	}
	seats := []supervisionstore.Record{
		{ID: "dir-a", Scope: "direction", MachineID: "mac"},
		{ID: "dir-b", Scope: "direction", MachineID: "mac"},
		{ID: "main", Scope: "direction", MachineID: "mac"},                                      // excluded: main chat
		{ID: "space-1", Scope: "space", MachineID: "mac"},                                       // excluded: space supervisor
		{ID: "outside-1", Scope: "direction", MachineID: "mac", Outside: json.RawMessage(`{}`)}, // excluded: outside
		{ID: "", Scope: "direction", MachineID: "mac"},                                          // excluded: empty id
		{ID: "dir-c", Scope: "direction"},                                                       // empty projection: resolver returns "" → assistant machine
		{ID: "dir-resolved", Scope: "direction"},                                                // empty projection: authoritative lookup wins
		{ID: "dir-empty", Scope: "direction"},                                                   // empty projection + empty lookup → assistant machine
	}
	b := Binding{main: "main", machine: "mac", leaderMachine: resolve}
	got := leaderTargetsFromSeats(context.Background(), seats, b)
	want := legacyRootSeatMapping(seats, "main", "mac", resolve)
	if len(got) != len(want) {
		t.Fatalf("component mapped %d targets %+v, oracle %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parity mismatch at %d: component %+v, legacy root %+v", i, got[i], want[i])
		}
	}
	wantMachines := map[string]string{
		"dir-a": "mac", "dir-b": "mac", "dir-c": "mac",
		"dir-resolved": "resolved-host", "dir-empty": "mac",
	}
	if len(got) != len(wantMachines) {
		t.Fatalf("targets = %+v, want exactly %v", got, wantMachines)
	}
	for _, target := range got {
		if wantMachines[target.session] != target.machine {
			t.Fatalf("target %+v has unexpected machine", target)
		}
	}
}
