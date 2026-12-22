package settle

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestNormCoordFastPathParityAndZeroAllocs(t *testing.T) {
	samples := []string{
		"",
		"persona",
		"project-alpha",
		"space work",
		"agents/task-001",
		"\x00unrelated",
		"\x00other-space",
		"  Project  Alpha  ",
		"UPPER_CASE",
		"tab\there",
		"line\nbreak",
		"multi   space   inside",
		"leading ",
		" trailing",
		"   ",
		"Cafe\u00a0Latte",
		"ÜBER",
	}
	for _, s := range samples {
		want := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
		if got := normCoord(s); got != want {
			t.Fatalf("normCoord(%q) = %q, want %q", s, got, want)
		}
	}

	alreadyNorm := []string{"", "persona", "project-alpha", "space work", "agents/task-001", "\x00unrelated"}
	for _, s := range alreadyNorm {
		allocs := testing.AllocsPerRun(100, func() {
			if got := normCoord(s); got != s {
				t.Fatalf("normCoord(%q) = %q", s, got)
			}
		})
		if allocs != 0 {
			t.Fatalf("normCoord(%q) allocs = %.1f, want 0", s, allocs)
		}
	}
}

func TestClaimSupersededFastPathAndCondGrouping(t *testing.T) {
	// 1. Default reading (supersede=false) returns nil with zero allocations.
	rNoSup := readOne(t, buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-sup-1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-sup-2", day: "2026-12-05", chg: true, rows: []entry.ClaimCoord{wsRow("project-alpha")}},
	), ClaimsContext{ID: "synth-sup-off", KnownProjects: []string{"project-alpha"}})
	sessBeta := sessionPlaceNode(sessProject("project-beta", now15))
	if got := claimSuperseded(rNoSup, sessBeta, now15); got != nil {
		t.Fatalf("claimSuperseded with supersede=false = %v, want nil", got)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = claimSuperseded(rNoSup, sessBeta, now15)
	}); allocs != 0 {
		t.Fatalf("claimSuperseded fast-path allocs = %.1f, want 0", allocs)
	}

	// 2. supersede=true but no direct TriLimited group with ChangeDay returns nil.
	rNoLimited := readClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-sup-3", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true}, unit: "chats/synth-sup-4", day: "2026-12-05", chg: true, rows: []entry.ClaimCoord{wsRow("project-alpha")}},
	), ClaimsContext{ID: "synth-sup-nolim"}, true)
	if got := claimSuperseded(rNoLimited, sessBeta, now15); got != nil {
		t.Fatalf("claimSuperseded without TriLimited direct group = %v, want nil", got)
	}

	// 3. supersede=true with multiple conditions (K.C) only supersedes matching condition.
	cMultiCond := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, sit: "when deploying release builds", unit: "chats/synth-sup-c1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, sit: "when reviewing documentation", unit: "chats/synth-sup-c2", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}, sit: "when deploying release builds", unit: "chats/synth-sup-c3", day: "2026-12-05", chg: true, rows: []entry.ClaimCoord{wsRow("project-alpha")}},
	)
	rMultiCond := readClaims(cMultiCond, ClaimsContext{ID: "synth-sup-cond", KnownProjects: []string{"project-alpha"}}, true)
	var deployCond string
	for _, g := range rMultiCond.Groups {
		if g.App.Place.Value == TriLimited {
			deployCond = g.Group.K.C
			break
		}
	}
	if deployCond == "" {
		t.Fatal("expected non-empty condition key on limited group")
	}
	supBeta := claimSuperseded(rMultiCond, sessBeta, now15)
	if supBeta == nil {
		t.Fatal("expected supersession at project-beta for matching condition")
	}
	supCount := 0
	for i, s := range supBeta {
		if s {
			supCount++
			if rMultiCond.Groups[i].Group.K.C != deployCond || rMultiCond.Groups[i].App.Place.Value != TriUnlimited {
				t.Fatalf("unexpected superseded group %d: K.C=%q place=%s", i, rMultiCond.Groups[i].Group.K.C, rMultiCond.Groups[i].App.Place.Value)
			}
		}
	}
	if supCount != 1 {
		t.Fatalf("superseded group count = %d, want 1", supCount)
	}
	// On the limited line (project-alpha), nothing is superseded.
	sessAlpha := sessionPlaceNode(sessProject("project-alpha", now15))
	if got := claimSuperseded(rMultiCond, sessAlpha, now15); got != nil {
		t.Fatalf("claimSuperseded on limited line = %v, want nil", got)
	}
}

type largeContainerOpts struct {
	addTimedSame   bool
	addTimedDiff   bool
	addMultiActors bool
	addCorrections bool
	narrowingFlip  bool
	withSpaceWs    bool
	withMainRoot   bool
}

func buildLargeSyntheticContainer(t *testing.T, totalGroups, distinctTasks int, opts largeContainerOpts) (ClaimsReading, []ClaimsCorrection) {
	t.Helper()
	var specs []obsSpec
	knownProjects := []string{"project-core", "project-timed", "project-ops", "project-beta"}

	for i := 0; i < totalGroups; i++ {
		taskID := fmt.Sprintf("agents/synth-task-%04d", i%distinctTasks)
		day := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		key := entry.ClaimKey{
			Ss: entry.ClaimStated,
		}
		sit := fmt.Sprintf("synthetic workflow condition %04d", i)
		coord := entry.ClaimCoord{
			S:   "S3",
			T:   taskID,
			RK:  "agents",
			Cls: string(entry.SessionCodingAgent),
			Ro:  "user",
		}
		if opts.withSpaceWs && i > 0 {
			sp := fmt.Sprintf("space-group-%02d", i%4)
			ws := fmt.Sprintf("project-work-%02d", i%32)
			coord = entry.ClaimCoord{
				S:   "S1",
				Sp:  sp,
				Ws:  ws,
				T:   taskID,
				RK:  "chats",
				Cls: string(entry.SessionDirectHuman),
				Ro:  "user",
			}
		}
		if opts.withMainRoot && i == 0 {
			coord = mainRow()
		}
		if opts.addMultiActors && i%50 == 0 {
			key.To = []string{string(ActorWorker)}
		}
		if opts.addTimedSame && i == 0 {
			key.D = true
			key.T = &entry.ClaimTime{F: "2026-12-01", U: "2026-12-31"}
			coord = mainRow()
		}
		if opts.addTimedDiff && i == 1 {
			key.D = true
			key.Sc = scProject("project-timed")
			key.T = &entry.ClaimTime{U: "2026-12-20"}
			coord = wsRow("project-timed")
		}
		if opts.addTimedDiff && i == 2 {
			key.D = true
			key.Sc = scProject("project-core")
			key.T = &entry.ClaimTime{U: "2026-12-25"}
			coord = wsRow("project-core")
		}
		specs = append(specs, obsSpec{
			key:  key,
			sit:  sit,
			unit: fmt.Sprintf("agents/synth-unit-%04d", i),
			day:  day,
			rows: []entry.ClaimCoord{coord},
		})
	}

	var corrs []ClaimsCorrection
	if opts.addCorrections {
		corrs = append(corrs,
			ClaimsCorrection{Event: ApplicabilityCorrection{
				ID:    "corr-lc-1",
				At:    "2026-12-02T00:00:00Z",
				Type:  ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Project: "project-ops"},
			}},
			ClaimsCorrection{Event: ApplicabilityCorrection{
				ID:    "corr-lc-2",
				At:    "2026-12-03T00:00:00Z",
				Type:  ApplicabilityHereToo,
				Place: &Place{System: SystemPersona, Project: "project-ops", Task: "agents/synth-reopen"},
			}},
		)
	}
	if opts.narrowingFlip {
		corrs = append(corrs,
			ClaimsCorrection{Event: ApplicabilityCorrection{
				ID:    "corr-nf-1",
				At:    "2026-12-02T00:00:00Z",
				Type:  ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Space: "space-ops"},
			}},
			ClaimsCorrection{Event: ApplicabilityCorrection{
				ID:    "corr-nf-2",
				At:    "2026-12-03T00:00:00Z",
				Type:  ApplicabilityHereToo,
				Place: &Place{System: SystemPersona, Space: "space-ops", Project: "project-beta"},
			}},
			ClaimsCorrection{Event: ApplicabilityCorrection{
				ID:    "corr-nf-3",
				At:    "2026-12-04T00:00:00Z",
				Type:  ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Space: "space-other", Project: "project-beta"},
			}},
			ClaimsCorrection{Event: ApplicabilityCorrection{
				ID:    "corr-nf-4",
				At:    "2026-12-05T00:00:00Z",
				Type:  ApplicabilityHereToo,
				Place: &Place{System: SystemPersona, Space: "space-other", Project: "project-beta", Task: "agents/synth-other-reopen"},
			}},
		)
	}

	c := buildClaims(t, specs...)
	r := ReadClaims(c, ClaimsContext{
		ID:            "synth-large-container",
		KnownProjects: knownProjects,
		Corrections:   corrs,
	})
	if len(r.Groups) != totalGroups {
		t.Fatalf("buildLargeSyntheticContainer produced %d groups, want %d", len(r.Groups), totalGroups)
	}
	return r, corrs
}

// Uncompressed full-matrix reference oracles for ClaimsEffectiveValidTime and
// ReadingUserPartialExclusionReasons (scanning claimCandidateSessions x claimCheckActorsList).
func claimsEffectiveValidTimeFullRef(r ClaimsReading, corrections []ClaimsCorrection, now string) (vt *entry.ValidTime, expired, notYetStarted bool) {
	now = strings.TrimSpace(now)
	if len(r.Groups) == 0 {
		return nil, false, false
	}
	live := claimLiveGroups(r)
	if len(live.Groups) == 0 {
		return nil, false, false
	}
	hasLimitedTime := false
	for _, g := range live.Groups {
		if g.App.Time.Value == TriLimited {
			hasLimitedTime = true
			break
		}
	}
	if !hasLimitedTime {
		return nil, false, false
	}
	var windows []WireWhen
	for _, p := range claimCandidateSessions(r, corrections) {
		for _, actor := range claimCheckActorsList {
			sbuf, sn := claimSessionsForBuf(p, actor, now)
			for si := 0; si < sn; si++ {
				f := sbuf[si]
				counts, _ := claimCounting(r, f)
				shown := false
				for _, c := range counts {
					if c {
						shown = true
						break
					}
				}
				if !shown {
					continue
				}
				windows = append(windows, claimEffectiveWindowAtWithCounts(r, f, counts))
			}
		}
	}
	if len(windows) == 0 {
		return nil, false, false
	}
	vt = claimsUnionValidTime(windows)
	if now == "" {
		return vt, false, false
	}
	tp := TimePoint(now)
	anyActive, anyNotStarted, anyPastEnd := false, false, false
	for _, ww := range windows {
		if ww.Mode != WireModeLimited {
			anyActive = true
			continue
		}
		endDate := ""
		if ww.End != nil {
			endDate = strings.TrimSpace(ww.End.Date)
		}
		wvt := &entry.ValidTime{F: strings.TrimSpace(ww.Start), T: endDate}
		if Valid(wvt, tp) {
			anyActive = true
			continue
		}
		if wvt.F != "" && !Valid(&entry.ValidTime{F: wvt.F}, tp) {
			anyNotStarted = true
		} else {
			anyPastEnd = true
		}
	}
	if anyActive {
		return vt, false, false
	}
	if anyNotStarted {
		return vt, false, true
	}
	return vt, anyPastEnd, false
}

func readingUserPartialWhenFullRef(r ClaimsReading, corrections []ClaimsCorrection, now string) bool {
	if len(r.Groups) == 0 {
		return false
	}
	live := claimLiveGroups(r)
	if len(live.Groups) == 0 {
		return false
	}
	hasUserLimitedTime := false
	for _, g := range live.Groups {
		if claimGroupRestrictionGrade(g.Group, claimDimWhen) == claimGradeUser {
			if g.App.Time.TodoEnd != nil && strings.TrimSpace(g.App.Time.TodoEnd.ResolvedAt) == "" {
				return true
			}
			if g.App.Time.Value == TriLimited {
				hasUserLimitedTime = true
			}
		}
	}
	now = strings.TrimSpace(now)
	if !hasUserLimitedTime || now == "" {
		return false
	}
	tp := TimePoint(now)
	hasUserBoundedWindow, anyActive, anyInactive := false, false, false
	for _, p := range claimCandidateSessions(live, corrections) {
		for _, actor := range claimCheckActorsList {
			sbuf, sn := claimSessionsForBuf(p, actor, now)
			for si := 0; si < sn; si++ {
				f := sbuf[si]
				counts, _ := claimCounting(live, f)
				shown := false
				for _, c := range counts {
					if c {
						shown = true
						break
					}
				}
				if !shown {
					continue
				}
				wIdx, nIdx := claimTimeChoose(live, sessionPlaceNode(f), counts)
				uw := WireWhen{Mode: WireModeUnstated}
				if wIdx >= 0 && !(nIdx >= 0 && Valid(&entry.ValidTime{F: live.Groups[nIdx].Group.LastDay()}, tp)) {
					if claimGroupRestrictionGrade(live.Groups[wIdx].Group, claimDimWhen) == claimGradeUser {
						uw = wireWhenOf(live.Groups[wIdx].App.Time)
						if uw.Mode == WireModeLimited {
							hasUserBoundedWindow = true
						}
					}
				}
				active := true
				if uw.Mode == WireModeLimited {
					endDate := ""
					if uw.End != nil {
						endDate = strings.TrimSpace(uw.End.Date)
					}
					wvt := &entry.ValidTime{F: strings.TrimSpace(uw.Start), T: endDate}
					active = Valid(wvt, tp)
				}
				if active {
					anyActive = true
				} else {
					anyInactive = true
				}
				if hasUserBoundedWindow && anyActive && anyInactive {
					return true
				}
			}
		}
	}
	return hasUserBoundedWindow && anyActive && anyInactive
}

// buildSystemRootLimitedCompetition constructs a ClaimsReading where group 0
// has Place=TriLimited([{System:"persona"}]) (placeKindSystemRoot) with no
// system-root UsedAt, competing against two UsedAt TriLimited groups (g1, g2).
func buildSystemRootLimitedCompetition(t *testing.T, equalLastDay bool) (ClaimsReading, []ClaimsCorrection) {
	t.Helper()
	var specs []obsSpec
	if equalLastDay {
		// All three groups share LastDay="2026-12-10"; tie-break is by FirstDay:
		// g1 (12-01) < g0 (12-03) < g2 (12-05).
		specs = []obsSpec{
			{key: entry.ClaimKey{Sc: scProject("project-root"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}}, sit: "root limited expired", unit: "chats/synth-r0a", day: "2026-12-03", rows: []entry.ClaimCoord{wsRow("project-root")}},
			{key: entry.ClaimKey{Sc: scProject("project-root"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}}, sit: "root limited expired", unit: "chats/synth-r0b", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-root")}},
			{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "project pa active", unit: "chats/synth-r1a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-pa")}},
			{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "project pa active", unit: "chats/synth-r1b", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-pa")}},
			{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "project pb active", unit: "chats/synth-r2a", day: "2026-12-05", rows: []entry.ClaimCoord{wsRow("project-pb")}},
			{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "project pb active", unit: "chats/synth-r2b", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-pb")}},
		}
	} else {
		// Distinct LastDays: g1 (12-01) < g0 (12-05) < g2 (12-10).
		specs = []obsSpec{
			{key: entry.ClaimKey{Sc: scProject("project-root"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}}, sit: "root limited expired", unit: "chats/synth-r0", day: "2026-12-05", rows: []entry.ClaimCoord{wsRow("project-root")}},
			{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "project pa active", unit: "chats/synth-r1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-pa")}},
			{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "project pb active", unit: "chats/synth-r2", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-pb")}},
		}
	}
	corrs := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			ID:    "corr-main-excl",
			At:    "2026-12-02T00:00:00Z",
			Type:  ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Space: "main"},
		},
	}}
	r := ReadClaims(buildClaims(t, specs...), ClaimsContext{
		ID:            "synth-root-lim-comp",
		KnownProjects: []string{"project-root", "project-pa", "project-pb"},
		Corrections:   corrs,
	})
	// Turn the "root limited expired" group into a pure system-root LimitedTo
	// with no UsedAt root (reproducing LimitedTo=[{System:"persona"}]).
	found := false
	for i := range r.Groups {
		if r.Groups[i].Group.Sit == "root limited expired" {
			r.Groups[i].App.Place.Value = TriLimited
			r.Groups[i].App.Place.LimitedTo = []Place{{System: SystemPersona}}
			r.Groups[i].App.Place.UsedAt = nil
			found = true
		}
	}
	if !found {
		t.Fatal("failed to locate root limited group")
	}
	return r, corrs
}

func makeUserExclusions(prefix string, count int) []ClaimsCorrection {
	out := make([]ClaimsCorrection, 0, count)
	for i := 0; i < count; i++ {
		p := Place{System: SystemPersona, Project: fmt.Sprintf("project-%s-%02d", prefix, i)}
		out = append(out, ClaimsCorrection{Event: ApplicabilityCorrection{
			ID:    fmt.Sprintf("%s-%02d", prefix, i),
			At:    fmt.Sprintf("2026-12-02T00:%02d:00Z", i),
			Type:  ApplicabilityNotHere,
			Place: &p,
		}})
	}
	return out
}

func TestFoldForWireOnlineVsFullSelfCheckParity(t *testing.T) {
	type parityCase struct {
		name                 string
		reading              ClaimsReading
		corrections          []ClaimsCorrection
		now                  string
		expectNarrowFlip     bool
		expectNoSend         bool
		expectNoSendCause    string
		allowStaticViolation bool
		expectReincKept      bool
	}

	cGlobal := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-p-g", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	cIndirectGlobal := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated},
		unit: "chats/synth-p-ig", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})

	// Exact 32, 33, 32+1-lifted, and 32+1-lifted-with-33-reincluded boundaries.
	user32 := makeUserExclusions("u32", 32)
	user33 := makeUserExclusions("u33", 33)

	user32Plus1Lifted := append(makeUserExclusions("u32l", 32),
		ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "u32l-extra", At: "2026-12-02T01:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Project: "project-u32l-extra"},
		}},
		ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "u32l-reopen", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo,
			Place: &Place{System: SystemPersona, Project: "project-u32l-extra", Task: "agents/synth-reopen-one"},
		}},
	)

	user32Plus1Over32Reinc := append(makeUserExclusions("u32r", 32),
		ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "u32r-extra", At: "2026-12-02T01:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Project: "project-u32r-extra"},
		}},
	)
	for i := 0; i < 33; i++ {
		user32Plus1Over32Reinc = append(user32Plus1Over32Reinc, ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: fmt.Sprintf("u32r-re-%02d", i), At: fmt.Sprintf("2026-12-03T00:%02d:00Z", i), Type: ApplicabilityHereToo,
			Place: &Place{System: SystemPersona, Project: "project-u32r-extra", Task: fmt.Sprintf("agents/synth-re-%02d", i)},
		}})
	}

	mixed35 := makeUserExclusions("mu", 30)
	for i := 0; i < 5; i++ {
		p := Place{System: SystemPersona, Project: fmt.Sprintf("project-r-%02d", i)}
		mixed35 = append(mixed35, ClaimsCorrection{
			Event: ApplicabilityCorrection{
				ID: fmt.Sprintf("mr-%02d", i), At: fmt.Sprintf("2026-12-02T01:%02d:00Z", i),
				Type: ApplicabilityNotHere, Place: &p,
			},
			Reading: true,
		})
	}

	// Reincluded without narrowing downgrade.
	corrReincClean := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "rc-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Project: "project-beta"}}},
		{Event: ApplicabilityCorrection{ID: "rc-2", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Project: "project-beta", Task: "agents/synth-reopen"}}},
	}

	// Reincluded WITH narrowing downgrade (4-event cross-space collision).
	corrReincNarrow := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "rn-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "space-ops"}}},
		{Event: ApplicabilityCorrection{ID: "rn-2", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Space: "space-ops", Project: "project-beta"}}},
		{Event: ApplicabilityCorrection{ID: "rn-3", At: "2026-12-04T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "space-other", Project: "project-beta"}}},
		{Event: ApplicabilityCorrection{ID: "rn-4", At: "2026-12-05T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Space: "space-other", Project: "project-beta", Task: "agents/synth-other-reopen"}}},
	}

	// Reading-grade Space+Project+Task exclusion + cross-space direct group + hubReincluded=true.
	corrReadingTaskNoDowngrade := []ClaimsCorrection{
		{
			Event: ApplicabilityCorrection{
				ID: "rt-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Space: "space-b", Project: "project-p2", Task: "agents/synth-t1"},
			},
			Reading: true,
		},
		{Event: ApplicabilityCorrection{ID: "rt-2", At: "2026-12-02T01:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "space-c"}}},
		{Event: ApplicabilityCorrection{ID: "rt-3", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Space: "space-c", Project: "project-p3"}}},
	}
	rReadingTaskCrossSpace := ReadClaims(buildClaims(t,
		obsSpec{
			key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject}, sit: "direct space a",
			unit: "chats/synth-rt-a", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-a", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
		obsSpec{
			key: entry.ClaimKey{Ss: entry.ClaimStated}, sit: "indirect space b",
			unit: "chats/synth-rt-b", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-b", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	), ClaimsContext{ID: "synth-rt-cross", Corrections: corrReadingTaskNoDowngrade})
	for i := range rReadingTaskCrossSpace.Groups {
		if rReadingTaskCrossSpace.Groups[i].Group.Sit == "direct space a" {
			rReadingTaskCrossSpace.Groups[i].App.Place.Value = TriLimited
			rReadingTaskCrossSpace.Groups[i].App.Place.LimitedTo = []Place{{System: SystemPersona, Space: "space-a"}}
		}
	}

	// ExcludeAll with no widening -> FoldNoSendExcludedEverywhere.
	corrExclAll := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "ea-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, All: true}},
	}
	corrActorExcl := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "ae-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Actor: ActorBackground}},
	}

	// System-root LimitedTo competition (both distinct LastDay and equal LastDay).
	rRootCompDiff, corrRootCompDiff := buildSystemRootLimitedCompetition(t, false)
	rRootCompEq, corrRootCompEq := buildSystemRootLimitedCompetition(t, true)

	// Pure external system + differing deadlines (no persona place in groups).
	rPureExt := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "global unlocated", unit: "threads/synth-ext-1", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "legacy-chat"}}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-ext"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-25"}}, sit: "external root", unit: "threads/synth-ext-2", day: "2026-12-05", rows: []entry.ClaimCoord{{S: "legacy-chat", Ws: "project-ext"}}},
	), ClaimsContext{ID: "synth-pure-ext", KnownProjects: []string{"project-ext"}})
	for i := range rPureExt.Groups {
		if rPureExt.Groups[i].Group.Sit == "global unlocated" {
			rPureExt.Groups[i].App.Place.Value = TriUnlimited
			rPureExt.Groups[i].App.Place.UsedAt = nil
		} else {
			rPureExt.Groups[i].App.Place.Value = TriLimited
			rPureExt.Groups[i].App.Place.LimitedTo = []Place{{System: "legacy-chat"}}
			rPureExt.Groups[i].App.Place.UsedAt = nil
		}
	}

	// Correction introducing an external system absent from all groups.
	corrNewExtSys := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			ID: "ext-corr-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: "external-tracker"},
		},
	}}
	rCorrExtSys := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "base timed", unit: "chats/synth-ce1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-a")}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-b"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-25"}}, sit: "proj timed", unit: "chats/synth-ce2", day: "2026-12-05", rows: []entry.ClaimCoord{wsRow("project-b")}},
	), ClaimsContext{ID: "synth-corr-ext-sys", KnownProjects: []string{"project-a", "project-b"}, Corrections: corrNewExtSys})

	// Mixed-case display values between UsedAt and LimitedTo for Deadlines parity.
	rMixedCase := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, sit: "mixed used", unit: "chats/synth-mc1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("Project-Alpha")}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-25"}}, sit: "mixed limited", unit: "chats/synth-mc2", day: "2026-12-05", rows: []entry.ClaimCoord{wsRow("project-beta")}},
	), ClaimsContext{ID: "synth-mixed-case", KnownProjects: []string{"project-alpha", "project-beta"}})

	// Inexact false-positive / false-negative counterexamples.
	// (a) Expired space-qualified limited group -> no FoldInexactSameNameProject.
	rExpiredSpaceLim := ReadClaims(buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject, T: &entry.ClaimTime{U: "2026-12-10"}},
		unit: "chats/synth-expsl", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Sp: "space-a", Ws: "project-p1", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	}), ClaimsContext{ID: "synth-exp-space-lim", KnownProjects: []string{"project-p1"}})

	// (b) Limited to space-a + NotHere space-a/project-p1 -> no FoldInexactSameNameProject.
	corrExclInSpace := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			ID: "ex-in-sp", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Space: "space-a", Project: "project-p1"},
		},
	}}
	rLimSpaceExclProj := ReadClaims(buildClaims(t, obsSpec{
		key: entry.ClaimKey{Ss: entry.ClaimStated, D: true}, unit: "chats/synth-lsp", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Sp: "space-a", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	}), ClaimsContext{ID: "synth-lim-sp-excl-pr", Corrections: corrExclInSpace})
	rLimSpaceExclProj.Groups[0].App.Place.Value = TriLimited
	rLimSpaceExclProj.Groups[0].App.Place.LimitedTo = []Place{{System: SystemPersona, Space: "space-a"}}

	// (c) Two TriUnstated groups sharing the same UsedAt with different actors -> no FoldInexactActorPlace.
	rSameUsedDiffActors := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{string(ActorMain)}}, unit: "chats/synth-suda1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-a")}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{string(ActorWorker)}}, unit: "agents/synth-suda2", day: "2026-12-02", rows: []entry.ClaimCoord{agentRow("project-a")}},
	), ClaimsContext{ID: "synth-same-used-diff-actors"})

	// (d) Unrestricted ancestor Space:space-a + ActorMain child Space:space-a/project-p1,
	// plus an unspaced ancestor project-a covering ActorMain child project-a/task-1.
	rAncestorActorCover := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-aac1", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "S1", Sp: "space-a", Cls: string(entry.SessionDirectHuman), Ro: "user"}}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{string(ActorMain)}}, unit: "chats/synth-aac2", day: "2026-12-02", rows: []entry.ClaimCoord{{S: "S1", Sp: "space-a", Ws: "project-p1", Cls: string(entry.SessionDirectHuman), Ro: "user"}}},
	), ClaimsContext{ID: "synth-ancestor-actor-cover"})
	rAncestorRootActorCover := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-arc1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{string(ActorMain)}}, unit: "chats/synth-arc2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-p1")}},
	), ClaimsContext{ID: "synth-ancestor-root-actor-cover"})

	// (e) Member-level NotApplicableAt not in top-level corrections -> FoldInexactWider.
	rMemberExclOnly := ReadClaimsMembers([]ClaimsMember{{
		ID:     "member-ex-1",
		Claims: cGlobal,
		Corrections: []ClaimsCorrection{{
			Event: ApplicabilityCorrection{
				ID: "mem-ex-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Project: "project-member-hidden"},
			},
		}},
	}}, ClaimsContext{ID: "synth-member-excl-only"})

	// (f) Supersession with LimitedTo=[{System:"persona"}] + external system -> FoldInexactWider on external system.
	rSupRootWithExt := readClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, sit: "sup root", unit: "threads/synth-sre1", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "legacy-chat"}}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-a"), Ss: entry.ClaimStated, D: true}, sit: "sup root", unit: "chats/synth-sre2", day: "2026-12-05", chg: true, rows: []entry.ClaimCoord{wsRow("project-a")}},
	), ClaimsContext{ID: "synth-sup-root-ext", KnownProjects: []string{"project-a"}}, true)
	for i := range rSupRootWithExt.Groups {
		if rSupRootWithExt.Groups[i].App.Place.Value == TriLimited {
			rSupRootWithExt.Groups[i].App.Place.LimitedTo = []Place{{System: SystemPersona}}
		}
	}

	// (g) Mixed TriLimited + TriUnstated with MainConversation excluded -> no false FoldInexactCiteDiffers.
	corrMainExcl := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			ID: "main-ex-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Space: "main"},
		},
	}}
	rMixedMainExcl := ReadClaims(buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-a"), Ss: entry.ClaimStated}, unit: "chats/synth-mme1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-a")}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-mme2", day: "2026-12-02", rows: []entry.ClaimCoord{{S: "S1", Sp: "space-a", Cls: string(entry.SessionDirectHuman), Ro: "user"}}},
	), ClaimsContext{ID: "synth-mixed-main-excl", KnownProjects: []string{"project-a"}, Corrections: corrMainExcl})

	// Large 350-group container with 250 distinct UsedAt tasks + differing deadlines.
	largeDiffR, largeDiffCorrs := buildLargeSyntheticContainer(t, 350, 250, largeContainerOpts{
		addTimedDiff: true, addMultiActors: true, addCorrections: true,
	})
	// Large 320-group container with narrowing downgrade under hubReincluded.
	largeNarrowR, largeNarrowCorrs := buildLargeSyntheticContainer(t, 320, 220, largeContainerOpts{
		addTimedSame: true, narrowingFlip: true,
	})

	cases := []parityCase{
		{
			name: "single_unstated_project",
			reading: readOne(t, buildClaims(t, obsSpec{
				key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-p1", day: "2026-12-01",
				rows: []entry.ClaimCoord{wsRow("project-alpha")},
			}), ClaimsContext{ID: "synth-p1", KnownProjects: []string{"project-alpha"}}),
			now: now15,
		},
		{
			name: "single_limited_project_in_space",
			reading: readOne(t, buildClaims(t, obsSpec{
				key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject}, unit: "chats/synth-p2", day: "2026-12-01",
				rows: []entry.ClaimCoord{{S: "S1", Sp: "space-work", Ws: "project-alpha", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
			}), ClaimsContext{ID: "synth-p2", KnownProjects: []string{"project-alpha"}}),
			now: now15,
		},
		{
			name: "multi_differing_deadlines_with_todo_end",
			reading: readOne(t, buildClaims(t,
				obsSpec{key: entry.ClaimKey{Sc: scProject("project-a"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, unit: "chats/synth-p3a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-a")}},
				obsSpec{key: entry.ClaimKey{Sc: scProject("project-b"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Todo: "todo-open-1"}}, unit: "chats/synth-p3b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-b")}},
				obsSpec{key: entry.ClaimKey{Sc: scProject("project-c"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Todo: "todo-done-2"}}, unit: "chats/synth-p3c", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-c")}},
			), ClaimsContext{
				ID:            "synth-p3",
				KnownProjects: []string{"project-a", "project-b", "project-c"},
				TodoClosed:    map[string]string{"todo-done-2": "2026-12-18"},
			}),
			now: now15,
		},
		{
			name: "timed_with_later_direct_restart",
			reading: readOne(t, buildClaims(t,
				obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}}, unit: "chats/synth-p4a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
				obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true}, unit: "chats/synth-p4b", day: "2026-12-12", rows: []entry.ClaimCoord{wsRow("project-reopen")}},
				obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true}, unit: "chats/synth-p4c", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-older")}},
			), ClaimsContext{ID: "synth-p4", KnownProjects: []string{"project-reopen", "project-older"}}),
			now: now15,
		},
		{
			name:        "system_root_limited_competition_distinct_lastday",
			reading:     rRootCompDiff,
			corrections: corrRootCompDiff,
			now:         now15,
		},
		{
			name:        "system_root_limited_competition_equal_lastday",
			reading:     rRootCompEq,
			corrections: corrRootCompEq,
			now:         now15,
		},
		{
			name:        "reincluded_no_narrowing_downgrade",
			reading:     ReadClaims(cGlobal, ClaimsContext{ID: "synth-p5", Corrections: corrReincClean}),
			corrections: corrReincClean,
			now:         now15,
		},
		{
			name:             "reincluded_triggers_narrowing_downgrade",
			reading:          ReadClaims(cGlobal, ClaimsContext{ID: "synth-p6", Corrections: corrReincNarrow}),
			corrections:      corrReincNarrow,
			now:              now15,
			expectNarrowFlip: true,
		},
		{
			name:                 "reading_space_project_task_excl_cross_space_no_false_downgrade",
			reading:              rReadingTaskCrossSpace,
			corrections:          corrReadingTaskNoDowngrade,
			now:                  now15,
			allowStaticViolation: true,
			expectReincKept:      true,
		},
		{
			name: "multi_actor_coupled_with_exclusion",
			reading: readOne(t, buildClaims(t,
				obsSpec{key: entry.ClaimKey{Sc: scProject("project-a"), Ss: entry.ClaimStated, D: true, To: []string{string(ActorMain)}}, unit: "chats/synth-p7a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-a")}},
				obsSpec{key: entry.ClaimKey{Sc: scProject("project-b"), Ss: entry.ClaimStated, D: true, To: []string{string(ActorWorker), string(ActorLeader)}, T: &entry.ClaimTime{U: "2026-12-28"}}, unit: "agents/synth-p7b", day: "2026-12-02", rows: []entry.ClaimCoord{agentRow("project-b")}},
			), ClaimsContext{ID: "synth-p7", KnownProjects: []string{"project-a", "project-b"}, Corrections: corrActorExcl}),
			corrections: corrActorExcl,
			now:         now15,
		},
		{
			name:              "no_groups_empty",
			reading:           ClaimsReading{ID: "synth-p8-empty"},
			now:               now15,
			expectNoSend:      true,
			expectNoSendCause: FoldNoSendNoGroups,
		},
		{
			name:              "no_group_user_rejected",
			reading:           ClaimsReading{ID: "synth-p8-rej", NoGroupReason: NoGroupUserRejected},
			now:               now15,
			expectNoSend:      true,
			expectNoSendCause: NoGroupUserRejected,
		},
		{
			name:              "no_group_expired",
			reading:           ClaimsReading{ID: "synth-p8-exp", NoGroupReason: NoGroupExpired},
			now:               now15,
			expectNoSend:      true,
			expectNoSendCause: NoGroupExpired,
		},
		{
			name:    "no_group_unstated_synthesizes",
			reading: ClaimsReading{ID: "synth-p8-uns", NoGroupReason: NoGroupUnstated},
			now:     now15,
		},
		{
			name:              "excluded_everywhere_no_live_groups",
			reading:           ReadClaims(cGlobal, ClaimsContext{ID: "synth-p9", Corrections: corrExclAll}),
			corrections:       corrExclAll,
			now:               now15,
			expectNoSend:      true,
			expectNoSendCause: FoldNoSendExcludedEverywhere,
		},
		{
			name:        "exact_32_user_exclusions_allowed",
			reading:     ReadClaims(cGlobal, ClaimsContext{ID: "synth-u32", Corrections: user32}),
			corrections: user32,
			now:         now15,
		},
		{
			name:        "32_user_plus_1_lifted_boundary",
			reading:     ReadClaims(cGlobal, ClaimsContext{ID: "synth-u32l", Corrections: user32Plus1Lifted}),
			corrections: user32Plus1Lifted,
			now:         now15,
		},
		{
			name:        "32_user_plus_1_over32_reincluded_fallback_allowed",
			reading:     ReadClaims(cGlobal, ClaimsContext{ID: "synth-u32r", Corrections: user32Plus1Over32Reinc}),
			corrections: user32Plus1Over32Reinc,
			now:         now15,
		},
		{
			name:              "over_32_user_exclusions_nosend",
			reading:           ReadClaims(cGlobal, ClaimsContext{ID: "synth-p10", Corrections: user33}),
			corrections:       user33,
			now:               now15,
			expectNoSend:      true,
			expectNoSendCause: FoldNoSendUserExclusionsOver32,
		},
		{
			name:        "mixed_30_user_5_reading_exclusions_drops_reading",
			reading:     ReadClaims(cIndirectGlobal, ClaimsContext{ID: "synth-p11", Corrections: mixed35}),
			corrections: mixed35,
			now:         now15,
		},
		{
			name: "supersession_enabled",
			reading: readClaims(buildClaims(t,
				obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-p12a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
				obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-p12b", day: "2026-12-05", chg: true, rows: []entry.ClaimCoord{wsRow("project-alpha")}},
			), ClaimsContext{ID: "synth-p12", KnownProjects: []string{"project-alpha"}}, true),
			now: now15,
		},
		{
			name:    "supersession_root_limited_with_external_system",
			reading: rSupRootWithExt,
			now:     now15,
		},
		{
			name:    "pure_external_system_no_spurious_persona_root",
			reading: rPureExt,
			now:     now15,
		},
		{
			name:        "correction_external_system_not_in_groups",
			reading:     rCorrExtSys,
			corrections: corrNewExtSys,
			now:         now15,
		},
		{
			name:    "mixed_case_deadlines_display_parity",
			reading: rMixedCase,
			now:     now15,
		},
		{
			name:    "expired_space_limited_no_false_same_name_inexact",
			reading: rExpiredSpaceLim,
			now:     now15,
		},
		{
			name:        "limited_space_with_inner_excl_no_false_same_name_inexact",
			reading:     rLimSpaceExclProj,
			corrections: corrExclInSpace,
			now:         now15,
		},
		{
			name:    "same_used_diff_actors_no_false_actor_place_inexact",
			reading: rSameUsedDiffActors,
			now:     now15,
		},
		{
			name:    "ancestor_unrestricted_covers_child_actor_no_false_inexact",
			reading: rAncestorActorCover,
			now:     now15,
		},
		{
			name:    "ancestor_root_covers_child_actor_no_inexact",
			reading: rAncestorRootActorCover,
			now:     now15,
		},
		{
			name:    "member_level_exclusion_reports_wider_inexact",
			reading: rMemberExclOnly,
			now:     now15,
		},
		{
			name:        "mixed_limited_unstated_main_excluded_no_false_cite_differs",
			reading:     rMixedMainExcl,
			corrections: corrMainExcl,
			now:         now15,
		},
		{
			name: "external_system_and_space_project_mixed",
			reading: readOne(t, buildClaims(t,
				obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "threads/synth-p13a", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "legacy-tracker", Ws: "project-old"}}},
				obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-p13b", day: "2026-12-02", rows: []entry.ClaimCoord{{S: "S1", Sp: "space-work", Ws: "project-new", Cls: string(entry.SessionDirectHuman), Ro: "user"}}},
			), ClaimsContext{ID: "synth-p13", KnownProjects: []string{"project-new"}}),
			now: now15,
		},
		{
			name:        "large_350_groups_250_tasks_differing_deadlines_and_corrections",
			reading:     largeDiffR,
			corrections: largeDiffCorrs,
			now:         now15,
		},
		{
			name:             "large_320_groups_220_tasks_narrowing_downgrade",
			reading:          largeNarrowR,
			corrections:      largeNarrowCorrs,
			now:              now15,
			expectNarrowFlip: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, hubReinc := range []bool{false, true} {
				got := FoldForWire(tc.reading, tc.corrections, tc.now, hubReinc)
				want := FoldForWireWithFullSelfCheck(tc.reading, tc.corrections, tc.now, hubReinc)

				if !reflect.DeepEqual(got.Where, want.Where) {
					t.Fatalf("hubReinc=%v Where mismatch:\ngot:  %+v\nwant: %+v", hubReinc, got.Where, want.Where)
				}
				if !reflect.DeepEqual(got.Who, want.Who) {
					t.Fatalf("hubReinc=%v Who mismatch:\ngot:  %+v\nwant: %+v", hubReinc, got.Who, want.Who)
				}
				if !reflect.DeepEqual(got.When, want.When) {
					t.Fatalf("hubReinc=%v When mismatch:\ngot:  %+v\nwant: %+v", hubReinc, got.When, want.When)
				}
				if !reflect.DeepEqual(got.Deadlines, want.Deadlines) {
					t.Fatalf("hubReinc=%v Deadlines mismatch:\ngot:  %+v\nwant: %+v", hubReinc, got.Deadlines, want.Deadlines)
				}
				if !reflect.DeepEqual(got.Inexact, want.Inexact) {
					t.Fatalf("hubReinc=%v Inexact mismatch:\ngot:  %v\nwant: %v", hubReinc, got.Inexact, want.Inexact)
				}
				if got.NoSend != want.NoSend || got.NoSendReason != want.NoSendReason {
					t.Fatalf("hubReinc=%v NoSend mismatch: got (%v, %q), want (%v, %q)",
						hubReinc, got.NoSend, got.NoSendReason, want.NoSend, want.NoSendReason)
				}
				if !reflect.DeepEqual(got.ReadingExcluded, want.ReadingExcluded) ||
					!reflect.DeepEqual(got.ReadingReincluded, want.ReadingReincluded) ||
					!reflect.DeepEqual(got.ReincludedParents, want.ReincludedParents) {
					t.Fatalf("hubReinc=%v sidecars mismatch:\ngot:  excl=%+v reinc=%+v parents=%+v\nwant: excl=%+v reinc=%+v parents=%+v",
						hubReinc, got.ReadingExcluded, got.ReadingReincluded, got.ReincludedParents,
						want.ReadingExcluded, want.ReadingReincluded, want.ReincludedParents)
				}
				if !reflect.DeepEqual(got.Violations, want.Violations) {
					t.Fatalf("hubReinc=%v Violations mismatch:\ngot:  %v\nwant: %v", hubReinc, got.Violations, want.Violations)
				}
				if hasViolation(got, FoldViolationNarrower) {
					t.Fatalf("hubReinc=%v unexpected narrowing violation: %v", hubReinc, got.Violations)
				}
				if !tc.allowStaticViolation && (len(got.Violations) != 0 || len(want.Violations) != 0) {
					t.Fatalf("hubReinc=%v unexpected violations: got=%v want=%v", hubReinc, got.Violations, want.Violations)
				}
				if tc.expectReincKept && hubReinc && len(got.Where.Reincluded) == 0 {
					t.Fatalf("hubReinc=true expected Reincluded preserved without false narrowing downgrade, got %+v", got.Where)
				}

				// Verify CheckFoldNoSend matches FoldForWire 100%.
				ns, nsReason := CheckFoldNoSend(tc.reading, tc.corrections, hubReinc)
				if ns != got.NoSend || nsReason != got.NoSendReason {
					t.Fatalf("hubReinc=%v CheckFoldNoSend = (%v, %q), want (%v, %q)",
						hubReinc, ns, nsReason, got.NoSend, got.NoSendReason)
				}
				if tc.expectNoSend && (!ns || nsReason != tc.expectNoSendCause) {
					t.Fatalf("hubReinc=%v expected NoSend (%q), got (%v, %q)", hubReinc, tc.expectNoSendCause, ns, nsReason)
				}
			}

			// Verify ClaimsEffectiveValidTime and ReadingUserPartialExclusionReasons
			// compressed paths match full uncompressed reference oracles 100%.
			gotVt, gotExp, gotNotYet := ClaimsEffectiveValidTime(tc.reading, tc.corrections, tc.now)
			wantVt, wantExp, wantNotYet := claimsEffectiveValidTimeFullRef(tc.reading, tc.corrections, tc.now)
			if !reflect.DeepEqual(gotVt, wantVt) || gotExp != wantExp || gotNotYet != wantNotYet {
				t.Fatalf("ClaimsEffectiveValidTime mismatch:\ngot:  vt=%+v exp=%v notYet=%v\nwant: vt=%+v exp=%v notYet=%v",
					gotVt, gotExp, gotNotYet, wantVt, wantExp, wantNotYet)
			}
			gotPartials := ReadingUserPartialExclusionReasons(tc.reading, tc.corrections, tc.now)
			gotWhenPartial := hasReason(gotPartials, UserPartialExclusionWhen)
			wantWhenPartial := readingUserPartialWhenFullRef(tc.reading, tc.corrections, tc.now)
			if gotWhenPartial != wantWhenPartial {
				t.Fatalf("ReadingUserPartialExclusionReasons when=%v (reasons=%v), want %v",
					gotWhenPartial, gotPartials, wantWhenPartial)
			}

			if tc.expectNarrowFlip {
				wTrue := FoldForWire(tc.reading, tc.corrections, tc.now, true)
				wFalse := FoldForWire(tc.reading, tc.corrections, tc.now, false)
				if len(wTrue.Where.Reincluded) != 0 {
					t.Fatalf("expected narrowing downgrade to drop Reincluded, got %+v", wTrue.Where.Reincluded)
				}
				if !reflect.DeepEqual(wTrue.Where, wFalse.Where) {
					t.Fatalf("narrowing downgrade must match hubReincluded=false Where:\ntrue:  %+v\nfalse: %+v", wTrue.Where, wFalse.Where)
				}
			}
		})
	}

	// Explicit boundary assertions for system-root competition, reading-grade task
	// exclusions, pure external systems, and 32-exclusion edge cases.
	t.Run("explicit_regression_invariants", func(t *testing.T) {
		// Active memory must NOT be marked expired when a LimitedTo system root competes.
		for _, tc := range []struct {
			name string
			r    ClaimsReading
			c    []ClaimsCorrection
		}{
			{"distinct_lastday", rRootCompDiff, corrRootCompDiff},
			{"equal_lastday", rRootCompEq, corrRootCompEq},
		} {
			exp, notYet := ClaimsAllExpired(tc.r, tc.c, now15)
			if exp || notYet {
				t.Fatalf("system-root competition %s: ClaimsAllExpired = (%v, %v), want (false, false)", tc.name, exp, notYet)
			}
			if rs := ReadingUserPartialExclusionReasons(tc.r, tc.c, now15); !hasReason(rs, UserPartialExclusionWhen) {
				t.Fatalf("system-root competition %s: expected %s in %v", tc.name, UserPartialExclusionWhen, rs)
			}
		}

		// Reading Space+Project+Task exclusion must NOT falsely downgrade hubReincluded=true.
		wRT := FoldForWire(rReadingTaskCrossSpace, corrReadingTaskNoDowngrade, now15, true)
		if len(wRT.Where.Reincluded) != 1 || wRT.Where.Reincluded[0].ID != "project-p3" {
			t.Fatalf("reading task exclusion: expected Reincluded=[project-p3] without downgrade, got %+v", wRT.Where)
		}

		// Pure external system must NOT inject {System:"persona"} into Deadlines.
		wExt := FoldForWire(rPureExt, nil, now15, true)
		for _, dl := range wExt.Deadlines {
			if dl.Place.System == SystemPersona && dl.Place.Project == "" {
				t.Fatalf("pure external system: unexpected bare persona place in Deadlines: %+v", wExt.Deadlines)
			}
		}

		// Exact 32+1 lifted exclusion: NoSend=true under hubReincluded=true, false under false.
		nsTrue, reasonTrue := CheckFoldNoSend(ReadClaims(cGlobal, ClaimsContext{ID: "synth-u32l", Corrections: user32Plus1Lifted}), user32Plus1Lifted, true)
		nsFalse, reasonFalse := CheckFoldNoSend(ReadClaims(cGlobal, ClaimsContext{ID: "synth-u32l", Corrections: user32Plus1Lifted}), user32Plus1Lifted, false)
		if !nsTrue || reasonTrue != FoldNoSendUserExclusionsOver32 {
			t.Fatalf("32+1 lifted hubReincluded=true: got (%v, %q), want (true, %q)", nsTrue, reasonTrue, FoldNoSendUserExclusionsOver32)
		}
		if nsFalse || reasonFalse != "" {
			t.Fatalf("32+1 lifted hubReincluded=false: got (%v, %q), want (false, \"\")", nsFalse, reasonFalse)
		}
	})
}

func TestFoldForWireLargeContainerPerfRegression(t *testing.T) {
	counting, selfCheck := withClaimPerfCounters(t)

	// 1. 400 groups x 300 distinct UsedAt task IDs with TriLimited time + corrections + reincluded.
	rTimed, corrs := buildLargeSyntheticContainer(t, 400, 300, largeContainerOpts{
		addTimedSame: true, addTimedDiff: true, addCorrections: true,
	})

	counting.Store(0)
	selfCheck.Store(0)
	start := time.Now()
	w := FoldForWire(rTimed, corrs, now15, true)
	elapsed := time.Since(start)

	if n := selfCheck.Load(); n != 0 {
		t.Fatalf("large container online FoldForWire full self-check calls = %d, want 0", n)
	}
	if c := counting.Load(); c > 150 {
		t.Fatalf("large container FoldForWire claimCounting calls = %d, want <= 150 (compression failed)", c)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("large container FoldForWire took %v, want < 2s", elapsed)
	}
	if w.NoSend || len(w.Violations) != 0 {
		t.Fatalf("large container unexpected NoSend=%v Violations=%v", w.NoSend, w.Violations)
	}

	// 2. Realistic 400-group container carrying Space + Workspace coordinates +
	// unconditional SystemPersona main root (exercises O(G) main-root short-circuit).
	rSpaceRoot, _ := buildLargeSyntheticContainer(t, 400, 300, largeContainerOpts{
		withSpaceWs: true, withMainRoot: true,
	})
	counting.Store(0)
	selfCheck.Store(0)
	srStart := time.Now()
	wSR := FoldForWire(rSpaceRoot, nil, now15, true)
	srElapsed := time.Since(srStart)
	if n := selfCheck.Load(); n != 0 {
		t.Fatalf("space+mainRoot large container full self-check calls = %d, want 0", n)
	}
	if c := counting.Load(); c != 0 {
		t.Fatalf("space+mainRoot large container claimCounting calls = %d, want 0 (expected main-root short-circuit)", c)
	}
	if srElapsed > 500*time.Millisecond {
		t.Fatalf("space+mainRoot large container took %v, want < 500ms", srElapsed)
	}
	if wSR.NoSend || len(wSR.Violations) != 0 {
		t.Fatalf("space+mainRoot unexpected NoSend=%v Violations=%v", wSR.NoSend, wSR.Violations)
	}
	if wSRRef := FoldForWireWithFullSelfCheck(rSpaceRoot, nil, now15, true); !reflect.DeepEqual(wSR, wSRRef) {
		t.Fatalf("space+mainRoot zero-probe fast path diverged from full self-check:\ngot:  %+v\nwant: %+v", wSR, wSRRef)
	}

	// 3. Realistic 400-group container with Space + Workspace + TriLimited time.
	rSpaceTimed, stCorrs := buildLargeSyntheticContainer(t, 400, 300, largeContainerOpts{
		withSpaceWs: true, addTimedDiff: true, addCorrections: true,
	})
	counting.Store(0)
	selfCheck.Store(0)
	stStart := time.Now()
	wST := FoldForWire(rSpaceTimed, stCorrs, now15, true)
	stElapsed := time.Since(stStart)
	if n := selfCheck.Load(); n != 0 {
		t.Fatalf("space+timed large container full self-check calls = %d, want 0", n)
	}
	if c := counting.Load(); c > 250 {
		t.Fatalf("space+timed large container claimCounting calls = %d, want <= 250", c)
	}
	if stElapsed > 2*time.Second {
		t.Fatalf("space+timed large container took %v, want < 2s", stElapsed)
	}
	if wST.NoSend || len(wST.Violations) != 0 {
		t.Fatalf("space+timed unexpected NoSend=%v Violations=%v", wST.NoSend, wST.Violations)
	}

	// 4. Verify CheckFoldNoSend runs zero claimCounting calls and sub-millisecond.
	counting.Store(0)
	nsStart := time.Now()
	noSend, reason := CheckFoldNoSend(rTimed, corrs, true)
	nsElapsed := time.Since(nsStart)
	if noSend || reason != "" {
		t.Fatalf("CheckFoldNoSend on live large container = (%v, %q), want (false, \"\")", noSend, reason)
	}
	if c := counting.Load(); c != 0 {
		t.Fatalf("CheckFoldNoSend claimCounting calls = %d, want 0", c)
	}
	if nsElapsed > 500*time.Millisecond {
		t.Fatalf("CheckFoldNoSend took %v, want < 500ms", nsElapsed)
	}
}
