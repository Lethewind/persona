package autopull

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func TestDaemonDoesNotHoldLeader(t *testing.T) {
	s := proto.Session{Assistant: true, Status: proto.StatusIdle, Background: []proto.BackgroundTask{{Kind: "monitor", Daemon: true}}}
	if SessionInFlight(s) || !SessionIdle(s) || !SessionWakeable(s) {
		t.Fatal("daemon prevented a leader wake")
	}
}

func TestSessionInFlight(t *testing.T) {
	deleted := proto.Session{Status: proto.StatusWorking}
	deleted.SetDeleted(true)
	for _, test := range []struct {
		name string
		sess proto.Session
		want bool
	}{
		{"working", proto.Session{Status: proto.StatusWorking}, true},
		{"blocked", proto.Session{Status: proto.StatusBlocked}, false},
		{"needs_you", proto.Session{Status: proto.StatusIdle, State: proto.StateNeedsYou}, false},
		{"blocked_starting", proto.Session{Status: proto.StatusBlocked, Starting: true}, true},
		{"blocked_background", proto.Session{Status: proto.StatusBlocked, BackgroundWorking: true}, true},
		{"archived_working", proto.Session{Status: proto.StatusWorking, Archived: true}, false},
		{"archived_background", proto.Session{Archived: true, BackgroundWorking: true}, false},
		{"deleted", deleted, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SessionInFlight(test.sess); got != test.want {
				t.Fatalf("SessionInFlight = %t, want %t", got, test.want)
			}
		})
	}
}

func TestParseProjectDirHardening(t *testing.T) {
	invalid := []string{
		"", "   ", "/", "//", "///", "~", "~/", ".", "..",
		"https://example.com/a", "http://example.com/repo", "file:///workspace/a", "m1://foo",
		`\\server\share`, `m1:\\server\share`,
		"/.", "/./.", "~/.", "~/./", "/~", "~/~", "m1:/.", `m1:C:\.`, "m1:C:/.", `C:\`, "C:/",
		"~/.persona", "~/.Persona/assistant", "/home/u/.PERSONA/data", `m1:C:\Users\u\.PeRsOnA`,
		"/tmp/../etc", "~/code/../secret", "relative/path", "m1:relative/path",
	}
	for _, raw := range invalid {
		if m, p, ok := ParseProjectDir(raw); ok {
			t.Fatalf("ParseProjectDir(%q) = (%q, %q, true), want false", raw, m, p)
		}
	}
	valid := []struct {
		raw, wantMachine, wantPath string
	}{
		{"/workspace/svc", "", "/workspace/svc"},
		{"~/code/svc", "", "~/code/svc"},
		{"m1:/workspace/svc", "m1", "/workspace/svc"},
		{"m1:~/code/svc", "m1", "~/code/svc"},
		{`m1:C:\code\svc`, "m1", `C:\code\svc`},
		{"m1:D:/code/svc", "m1", "D:/code/svc"},
	}
	for _, tc := range valid {
		m, p, ok := ParseProjectDir(tc.raw)
		if !ok || m != tc.wantMachine || p != tc.wantPath {
			t.Fatalf("ParseProjectDir(%q) = (%q, %q, %v), want (%q, %q, true)",
				tc.raw, m, p, ok, tc.wantMachine, tc.wantPath)
		}
	}
}

func TestCollectBoundReposAndLessons(t *testing.T) {
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st}

	if err := e.Store.PutProject(&kb.Project{Slug: "proj-active", Name: "Active", Status: "active", Dirs: []string{"m1:/workspace/svc", "m1:~/.Persona/internal"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{Slug: "proj-merged", Name: "Merged", Status: "merged", MergedInto: "proj-active"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{Slug: "proj-paused", Name: "Paused", Status: "paused", Dirs: []string{"m1:/workspace/paused"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("proj-active", kb.ProjectMemoryRecord{
		ID: "l1", Type: kb.ProjectMemoryLesson, Kind: kb.LessonRepeatedMistake, Conclusion: "Guard retry loops",
	}); err != nil {
		t.Fatal(err)
	}

	got := CollectBoundRepos(e, "proj-merged", nil, false, repository.Catalog{})
	if len(got.targets) != 1 || got.targets[0].label != "m1:/workspace/svc" {
		t.Fatalf("merged active project targets = %+v", got.targets)
	}
	if !got.HasReachableHeadroom(nil, map[string]bool{"m1": true}) || got.HasReachableHeadroom(nil, map[string]bool{"m2": true}) {
		t.Fatal("HasReachableHeadroom mismatch for pinned dir machine")
	}
	if paused := CollectBoundRepos(e, "proj-paused", nil, false, repository.Catalog{}); paused.HasBoundRepo() {
		t.Fatalf("paused project must fail closed: %+v", paused)
	}
	if lessons := DirectionLessons(e, "proj-merged"); len(lessons) != 1 || lessons[0] != "[repeated_mistake] Guard retry loops" {
		t.Fatalf("lessons = %+v", lessons)
	}

	// Explicit catalog repository vs link-only vs empty-catalog removed vs catalog read failure.
	alphaID := repositorywire.Identity{CanonicalURL: "https://github.com/example/alpha-svc"}
	rows := []repository.TaskRepository{
		{RepoID: "repo_alpha", BindingOrigin: repository.RepositoryBindingExplicit, SourceSnapshot: repositorywire.SourceSnapshot{Identity: alphaID}},
		{RepoID: "linked_ref", BindingOrigin: repository.RepositoryBindingLink, SourceSnapshot: repositorywire.SourceSnapshot{Identity: repositorywire.Identity{CanonicalURL: "https://github.com/example/ref"}}},
	}
	presentCat := repository.Catalog{Repositories: []repository.CatalogEntry{{ID: "repo_alpha", Identity: alphaID}}}
	if r := CollectBoundRepos(nil, "", rows, true, presentCat); len(r.targets) != 1 || r.targets[0].label != alphaID.CanonicalURL {
		t.Fatalf("explicit catalog repo = %+v", r.targets)
	}
	if r := CollectBoundRepos(nil, "", rows, true, repository.Catalog{}); r.HasBoundRepo() {
		t.Fatalf("empty catalog must mark repo_alpha removed (fail closed): %+v", r)
	}
	if r := CollectBoundRepos(nil, "", rows, false, presentCat); r.HasBoundRepo() {
		t.Fatalf("catalogOK=false must fail closed: %+v", r)
	}
}

func TestMergedProjectRedirects(t *testing.T) {
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st}
	for _, p := range []kb.Project{
		{Slug: "self", Status: "merged", MergedInto: "self"},
		{Slug: "a", Status: "merged", MergedInto: "b"},
		{Slug: "b", Status: "merged", MergedInto: "a"},
		{Slug: "old", Status: "merged", MergedInto: "middle"},
		{Slug: "middle", Status: "merged", MergedInto: "live"},
		{Slug: "live", Status: "active"},
	} {
		p.Dirs = []string{"m1:/workspace/" + p.Slug}
		if err := st.PutProject(&p); err != nil {
			t.Fatal(err)
		}
		if err := e.AppendProjectMemory(p.Slug, kb.ProjectMemoryRecord{
			ID: "lesson-" + p.Slug, Type: kb.ProjectMemoryLesson,
			Kind: kb.LessonRepeatedMistake, Conclusion: "Check " + p.Slug,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, slug := range []string{"self", "a"} {
		t.Run(slug, func(t *testing.T) {
			if p := ResolveKBProject(e, slug); p != nil {
				t.Errorf("cycle resolved to %q", p.Slug)
			}
			if got := CollectBoundRepos(e, slug, nil, false, repository.Catalog{}); got.HasBoundRepo() {
				t.Errorf("stale targets: %+v", got.targets)
			}
			if got := DirectionLessons(e, slug); len(got) != 0 {
				t.Errorf("stale lessons: %q", got)
			}
		})
	}
	t.Run("multihop", func(t *testing.T) {
		got := CollectBoundRepos(e, "old", nil, false, repository.Catalog{})
		if len(got.targets) != 1 || got.targets[0].label != "m1:/workspace/live" {
			t.Errorf("targets = %+v", got.targets)
		}
		if lessons := DirectionLessons(e, "old"); len(lessons) != 1 || lessons[0] != "[repeated_mistake] Check live" {
			t.Errorf("lessons = %q", lessons)
		}
	})
}

func TestComputeQualityBackoffAndRecovery(t *testing.T) {
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c1, c2 := base.Add(1*time.Hour), base.Add(2*time.Hour)

	// RejectTime chooses max(supervisionUpdatedAt, updatedAt).
	tEarly, tLate := base.Add(1*time.Hour), base.Add(4*time.Hour)
	if got := RejectTime(QualityRecord{updatedAt: tLate, supervisionUpdatedAt: tEarly}, base); !got.Equal(tLate) {
		t.Fatalf("RejectTime = %v, want %v", got, tLate)
	}
	if got := RejectTime(QualityRecord{updatedAt: tEarly, supervisionUpdatedAt: tLate}, base); !got.Equal(tLate) {
		t.Fatalf("RejectTime = %v, want %v", got, tLate)
	}

	// 1 isolated rejection keeps 24h cooldown without backoff.
	q1 := computeQuality(replenishDirState{LastWakeAt: base}, []QualityRecord{
		{id: "t1", marked: true, rejected: true, cancelledAt: &c1},
	}, base.Add(2*time.Hour), ReplenishBaseCooldown)
	if q1.BackoffActive() || q1.EffectiveCooldown() != 24*time.Hour || !q1.InCooldown() {
		t.Fatalf("1 rejection state = %+v", q1)
	}

	// 2 consecutive rejections -> 48h backoff; 3 -> 96h cap.
	q2 := computeQuality(replenishDirState{LastWakeAt: base}, []QualityRecord{
		{id: "t1", marked: true, rejected: true, cancelledAt: &c1},
		{id: "t2", marked: true, rejected: true, cancelledAt: &c2},
	}, base.Add(26*time.Hour), ReplenishBaseCooldown)
	if !q2.BackoffActive() || q2.EffectiveCooldown() != 48*time.Hour || q2.ConsecutiveBad() != 2 || q2.Reason() == "" {
		t.Fatalf("2 rejections state = %+v", q2)
	}
	q3 := computeQuality(replenishDirState{LastWakeAt: base, DeletedEvents: []time.Time{base.Add(3 * time.Hour)}}, []QualityRecord{
		{id: "t1", marked: true, rejected: true, cancelledAt: &c1},
		{id: "t2", marked: true, rejected: true, cancelledAt: &c2},
	}, base.Add(60*time.Hour), ReplenishBaseCooldown)
	if !q3.BackoffActive() || q3.EffectiveCooldown() != 96*time.Hour || q3.ConsecutiveBad() != 3 {
		t.Fatalf("3 rejections state = %+v", q3)
	}

	// Natural recovery on newer landed completion; historical deletions <= landedAt stay ignored.
	landedAt := base.Add(61 * time.Hour)
	qRec := computeQuality(replenishDirState{LastWakeAt: base, DeletedEvents: []time.Time{c1, c2, base.Add(3 * time.Hour)}}, []QualityRecord{
		{id: "t_landed", landed: true, doneAt: &landedAt},
	}, base.Add(62*time.Hour), ReplenishBaseCooldown)
	if qRec.BackoffActive() || qRec.ConsecutiveBad() != 0 || qRec.EffectiveCooldown() != 24*time.Hour || qRec.InCooldown() {
		t.Fatalf("recovered state = %+v", qRec)
	}
}

func TestQuotaClockSkewAGYAndThroughputBounds(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	if !WithinRecentWindow(now.Add(2*time.Minute), now, 30*time.Minute) {
		t.Fatal("small future clock skew <=5m should count as within window")
	}
	if WithinRecentWindow(now.Add(10*time.Minute), now, 30*time.Minute) {
		t.Fatal("large future clock skew >5m must not lock window")
	}
	if WithinRecentWindow(time.Time{}, now, 30*time.Minute) {
		t.Fatal("zero timestamp must never count as within window")
	}

	future := now.Add(time.Hour)
	if SessionUsageLimited(proto.Session{Model: "opus", TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 13:00 UTC (in 1h)", TurnErrorResetsAt: &future}, now) {
		t.Fatal("one gateway model locked all directions")
	}
	delSess := proto.Session{SessionID: "del", Status: proto.StatusIdle, Launcher: "claude", TurnErrorKind: proto.TurnErrorUsageLimit, UpdatedAt: now}
	delSess.SetDeleted(true)
	if SessionUsageLimited(delSess, now) ||
		SessionUsageLimited(proto.Session{Launcher: "claude", TurnErrorKind: proto.TurnErrorUsageLimit, Archived: true, UpdatedAt: now}, now) ||
		SessionUsageLimited(proto.Session{Launcher: "claude", TurnErrorKind: proto.TurnErrorUsageLimit}, now) {
		t.Fatal("archived, deleted, or zero-timestamp usage limit must not lock")
	}
	if !SessionUsageLimited(proto.Session{Launcher: "claude", TurnErrorKind: proto.TurnErrorUsageLimit, UpdatedAt: now.Add(2 * time.Minute)}, now) {
		t.Fatal("clock-skewed session usage limit (+2m) must block")
	}
	if SessionUsageLimited(proto.Session{Agent: "agy", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &future}, now) {
		t.Fatal("AGY session must not globally lock non-AGY directions")
	}
	if !SessionUsageLimited(proto.Session{Agent: "claude", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &future}, now) {
		t.Fatal("active claude usage limit must block")
	}
	farFuture := now.Add(10 * 24 * time.Hour)
	if !SessionUsageLimited(proto.Session{Launcher: "claude", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &farFuture, UpdatedAt: now.Add(-10 * time.Minute)}, now) {
		t.Fatal("bogus >8d reset within 30m window must block")
	}
	if SessionUsageLimited(proto.Session{Launcher: "claude", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &farFuture, UpdatedAt: now.Add(-35 * time.Minute)}, now) {
		t.Fatal("bogus >8d reset past 30m window must recover")
	}
	if AccountQuotaActive(farFuture, now.Add(-2*time.Hour), now) {
		t.Fatal("misread far-future reset with old At must not lock forever")
	}
	if !HealthUsageLimited(&farFuture, nil, now.Add(-10*time.Minute), now) || HealthUsageLimited(&farFuture, nil, now.Add(-35*time.Minute), now) {
		t.Fatal("health bogus >8d reset window mismatch")
	}
	if !HealthUsageLimited(nil, map[string]time.Time{"window": future}, now.Add(-time.Minute), now) {
		t.Fatal("active LimitResets must block")
	}
	if !HealthUsageLimited(nil, nil, now.Add(2*time.Minute), now) {
		t.Fatal("clock-skewed health CheckedAt (+2m) must block")
	}
	if HealthUsageLimited(nil, nil, time.Time{}, now) {
		t.Fatal("zero CheckedAt must not lock")
	}

	// Whole-hour and sub-hour throughput bounds remain microsecond-strict across spring/fall DST and 500ns offsets.
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, until := range []time.Time{
		time.Date(2026, 3, 10, 14, 25, 0, 0, la).UTC(),
		time.Date(2026, 11, 3, 14, 25, 0, 0, la).UTC(),
		time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 14, 0, 0, 500, time.UTC),
		time.Date(2026, 12, 2, 14, 0, 0, 123456789, time.UTC),
	} {
		win7d := until.Add(-7 * 24 * time.Hour)
		win24h := until.Add(-24 * time.Hour)
		for _, pair := range [][2]int{{23 * 60, 9 * 60}, {22*60 + 30, 7*60 + 30}} {
			bounds := BuildThroughputUsageBounds(win7d, win24h, until, la, pair[0], pair[1])
			if len(bounds) < 10 || !bounds[0].Equal(win7d.UTC().Truncate(time.Microsecond)) || !bounds[len(bounds)-1].Equal(until.UTC().Truncate(time.Microsecond)) {
				t.Fatalf("invalid bounds endpoints for until=%s: len=%d", until, len(bounds))
			}
			want24h := win24h.UTC().Truncate(time.Microsecond)
			found24h := false
			for i := range bounds {
				if bounds[i].Equal(want24h) {
					found24h = true
				}
				if bounds[i].Nanosecond()%1000 != 0 {
					t.Fatalf("bound[%d]=%s has sub-microsecond precision", i, bounds[i])
				}
				if i > 0 && bounds[i].Sub(bounds[i-1]) < time.Microsecond {
					t.Fatalf("non-increasing bounds at %d: %s vs %s", i, bounds[i-1], bounds[i])
				}
			}
			if !found24h {
				t.Fatalf("bounds missing win24hStart=%s", want24h)
			}
		}
	}
}

func TestSupervisionAllowsIdleAndReplenish(t *testing.T) {
	for _, tc := range []struct {
		mode          string
		wantIdle      bool
		wantReplenish bool
	}{
		{"all", true, true},
		{"outcomes", true, false},
		{"off", false, false},
		{"", false, false},
		{"ALL", false, false},
		{"unknown", false, false},
	} {
		if got := SupervisionAllowsIdle(tc.mode); got != tc.wantIdle {
			t.Errorf("SupervisionAllowsIdle(%q) = %v, want %v", tc.mode, got, tc.wantIdle)
		}
		if got := SupervisionAllowsReplenish(tc.mode); got != tc.wantReplenish {
			t.Errorf("SupervisionAllowsReplenish(%q) = %v, want %v", tc.mode, got, tc.wantReplenish)
		}
	}
}

func TestSessionWakeableRestingLeader(t *testing.T) {
	resting := func(edit func(*proto.Session)) proto.Session {
		c := proto.Session{SessionID: "lead1", Assistant: true, Agent: "claude", Status: proto.StatusOffline, State: proto.StateOffline}
		if edit != nil {
			edit(&c)
		}
		return c
	}
	if !SessionWakeable(resting(nil)) {
		t.Fatal("a resting leader with nothing pending must be wakeable")
	}
	if SessionIdle(resting(nil)) {
		t.Fatal("a resting leader is not idle: only SessionWakeable admits it")
	}
	if idle := (proto.Session{Assistant: true, Status: proto.StatusIdle}); !SessionWakeable(idle) {
		t.Fatal("an idle leader stays wakeable")
	}
	for _, cause := range []proto.StopCause{proto.StopIdle, proto.StopTaskCompleted, proto.StopRestart, proto.StopUsageLimit, proto.StopTransientError, proto.StopTimeout} {
		if c := resting(func(c *proto.Session) { c.Capabilities = &proto.SessionCapabilities{StopCause: cause} }); !SessionWakeable(c) || StopBarsWake(c) {
			t.Errorf("stop cause %q must leave a resting leader wakeable", cause)
		}
	}
	// The stop causes a cold start for a message refuses, one at a time.
	for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit, proto.StopResumeFailed, proto.StopCompactFailed} {
		if c := resting(func(c *proto.Session) { c.Capabilities = &proto.SessionCapabilities{StopCause: cause} }); SessionWakeable(c) || !StopBarsWake(c) {
			t.Errorf("stop cause %q must keep a resting leader down", cause)
		}
	}
	for name, edit := range map[string]func(*proto.Session){
		"turn_stopped":        func(c *proto.Session) { c.TurnErrorKind = proto.TurnErrorStopped },
		"queued_input":        func(c *proto.Session) { c.Queued = []string{"next"} },
		"starting":            func(c *proto.Session) { c.Starting = true },
		"background_working":  func(c *proto.Session) { c.BackgroundWorking = true },
		"pending_interaction": func(c *proto.Session) { c.PendingInteractions = 1 },
		"awaits_reply":        func(c *proto.Session) { c.AwaitsReply = true },
		"needs_you":           func(c *proto.Session) { c.State = proto.StateNeedsYou },
		"state_working":       func(c *proto.Session) { c.State = proto.StateWorking },
		"not_assistant":       func(c *proto.Session) { c.Assistant = false },
		"archived":            func(c *proto.Session) { c.Archived = true },
	} {
		if SessionWakeable(resting(edit)) {
			t.Errorf("%s: a resting leader must not be wakeable", name)
		}
	}
	if busy := (proto.Session{Assistant: true, Status: proto.StatusWorking}); SessionWakeable(busy) {
		t.Fatal("a working leader is not wakeable")
	}
	if got := LeaderSessionStatus(proto.Session{}, false); got != assistantwire.SelfCheckAutopullLeaderOffline {
		t.Fatalf("unlisted leader status = %q, want leader_offline", got)
	}
	if got := LeaderSessionStatus(resting(nil), true); got != "" {
		t.Fatalf("resting leader status = %q, want empty (wakeable)", got)
	}
	if got := LeaderSessionStatus(resting(func(c *proto.Session) { c.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopUser} }), true); got != assistantwire.SelfCheckAutopullLeaderOffline {
		t.Fatalf("user-stopped leader status = %q, want leader_offline", got)
	}
	if got := LeaderSessionStatus(resting(func(c *proto.Session) { c.Queued = []string{"next"} }), true); got != assistantwire.SelfCheckAutopullLeaderBusy {
		t.Fatalf("queued resting leader status = %q, want leader_busy", got)
	}
	if got := LeaderSessionStatus(resting(func(c *proto.Session) { c.PendingInteractions = 1 }), true); got != assistantwire.SelfCheckAutopullPendingDecision {
		t.Fatalf("pending-interaction leader status = %q, want pending_decision", got)
	}
}
