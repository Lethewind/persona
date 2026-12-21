package fleetinventory

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func quietRow(id string, edit func(*proto.Session)) proto.Session {
	s := proto.Session{
		SessionID: id,
		Title:     "Session " + id,
		Status:    proto.StatusDone,
		State:     proto.StateUnread,
		LastText:  "Completed all checks cleanly.",
		UpdatedAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	}
	s.SetView(&agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseDone})
	if edit != nil {
		edit(&s)
	}
	return s
}

func TestValidateUnreadQuietSettings(t *testing.T) {
	origins, err := ValidateUnreadQuietOrigins([]string{" lark_agent ", "extension", "lark_agent", "channel"})
	if err != nil || len(origins) != 3 || origins[0] != "lark_agent" || origins[1] != "extension" || origins[2] != "channel" {
		t.Fatalf("origins = %v, %v", origins, err)
	}
	if _, err := ValidateUnreadQuietOrigins([]string{"task"}); err == nil {
		t.Fatal("accepted unsupported origin task")
	}
	if _, err := ValidateUnreadQuietOrigins([]string{""}); err == nil {
		t.Fatal("accepted empty origin")
	}

	prefixes, err := ValidateUnreadQuietPrefixes([]string{" /cmd · ", "@bot ·", "/cmd ·"})
	if err != nil || len(prefixes) != 2 || prefixes[0] != "/cmd ·" || prefixes[1] != "@bot ·" {
		t.Fatalf("prefixes = %v, %v", prefixes, err)
	}
	if _, err := ValidateUnreadQuietPrefixes([]string{"   "}); err == nil {
		t.Fatal("accepted empty prefix")
	}
	if _, err := ValidateUnreadQuietPrefixes([]string{"bad\nline"}); err == nil {
		t.Fatal("accepted control character prefix")
	}
	if _, err := ValidateUnreadQuietPrefixes([]string{"bad\u0085c1"}); err == nil {
		t.Fatal("accepted C1 control character prefix")
	}
	if _, err := ValidateUnreadQuietPrefixes([]string{strings.Repeat("a", MaxUnreadQuietPrefixRunes+1)}); err == nil {
		t.Fatal("accepted overlong prefix")
	}
	many := make([]string, MaxUnreadQuietPrefixes+1)
	for i := range many {
		many[i] = strings.Repeat("p", 1) + string(rune('a'+i))
	}
	if _, err := ValidateUnreadQuietPrefixes(many); err == nil {
		t.Fatal("accepted more than max prefixes")
	}

	if h, err := ValidateUnreadSettleHours(72); err != nil || h != 72 {
		t.Fatalf("settle hours = %d, %v", h, err)
	}
	for _, bad := range []int{-1, MaxUnreadSettleHours + 1} {
		if _, err := ValidateUnreadSettleHours(bad); err == nil {
			t.Fatalf("accepted settle hours %d", bad)
		}
	}
}

func TestDeliveredResultUsesExactTurnAndQuietSafeguards(t *testing.T) {
	row := quietRow("result", func(s *proto.Session) {
		s.Rev = 17
		s.Hierarchy.RuntimeFollowup = true
	})
	ctx := NewUnreadQuietContext(time.Time{}, UnreadQuietPolicy{HideBackgroundUnread: true},
		func(string) (time.Time, bool) { return time.Time{}, true }, nil, nil, nil)
	if ShouldQuietUnread(&row, ctx) {
		t.Fatal("completion without a receipt folded")
	}
	ctx = ctx.WithDelivery(func(id string, rev int64, at time.Time) bool {
		return id == row.SessionID && rev == row.Rev && at.Equal(row.UpdatedAt)
	})
	if ok, why := ClassifyUnreadQuiet(&row, ctx); !ok || why != "delivered" {
		t.Fatalf("delivered final turn: %v, %q", ok, why)
	}
	for name, edit := range map[string]func(*proto.Session){
		"new revision":      func(s *proto.Session) { s.Rev++ },
		"new timestamp":     func(s *proto.Session) { s.UpdatedAt = s.UpdatedAt.Add(time.Nanosecond) },
		"different session": func(s *proto.Session) { s.SessionID = "other" },
		"external activity": func(s *proto.Session) { s.SetExternalTurn(true) },
		"direct assistant":  func(s *proto.Session) { s.Assistant = true },
		"handoff":           func(s *proto.Session) { s.Title = "Handover: take over" },
		"question":          func(s *proto.Session) { s.LastText = "Continue?" },
		"working":           func(s *proto.Session) { s.Status = proto.StatusWorking },
		"approval":          func(s *proto.Session) { s.PendingInteractions = 1 },
		"failure":           func(s *proto.Session) { s.TurnError = "failed" },
		"undelivered":       func(s *proto.Session) { s.Undelivered = &[]proto.UndeliveredMessage{{Text: "retry"}} },
	} {
		candidate := row
		edit(&candidate)
		if ShouldQuietUnread(&candidate, ctx) {
			t.Errorf("%s folded", name)
		}
	}
	for _, known := range []bool{true, false} {
		ctx.ownerMsgAt = func(string) (time.Time, bool) { return row.UpdatedAt.Add(time.Minute), known }
		if ShouldQuietUnread(&row, ctx) {
			t.Fatalf("owner engagement known=%t did not veto delivery", known)
		}
	}
}

func TestHideRoutineTaskUnread(t *testing.T) {
	unattended := func(string) (time.Time, bool) { return time.Time{}, true }
	unprotected := func(string) (bool, bool) { return false, true }
	ctx := NewUnreadQuietContext(time.Time{}, UnreadQuietPolicy{HideRoutineTaskUnread: true}, unattended, nil, nil, unprotected)

	// Clean routine task runs fold for both assistant=true and assistant=false.
	for _, asst := range []bool{true, false} {
		row := quietRow("task-run", func(s *proto.Session) {
			s.Origin = "task"
			s.Assistant = asst
		})
		if ok, reason := ClassifyUnreadQuiet(&row, ctx); !ok || reason != "routine_task" {
			t.Fatalf("assistant=%v: got (%v, %q), want (true, routine_task)", asst, ok, reason)
		}
	}

	// Fail-open vetoes keep routine task runs visible.
	vetoes := map[string]func(*proto.Session){
		"turn error":          func(s *proto.Session) { s.TurnError = "timeout" },
		"start error":         func(s *proto.Session) { s.StartError = "failed" },
		"failure reason":      func(s *proto.Session) { s.FailureReason = "crashed" },
		"undelivered":         func(s *proto.Session) { u := []proto.UndeliveredMessage{{Text: "retry"}}; s.Undelivered = &u },
		"pending interaction": func(s *proto.Session) { s.PendingInteractions = 1 },
		"awaits reply":        func(s *proto.Session) { s.AwaitsReply = true },
		"asks":                func(s *proto.Session) { s.Asks = "Proceed?" },
		"work failed":         func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkDone, Failed: 1} },
		"closeout waiting": func(s *proto.Session) {
			s.Work = &proto.WorkState{Phase: proto.WorkDone, Closeout: &proto.Closeout{Status: proto.CloseoutBlocked}}
		},
		"open todo":          func(s *proto.Session) { s.Todo = &proto.TodoRef{ID: "t1", Title: "Check release"} },
		"handoff heading":    func(s *proto.Session) { s.LastText = "Handoff: ready for review." },
		"trailing question":  func(s *proto.Session) { s.LastText = "Should I deploy?" },
		"cjk question":       func(s *proto.Session) { s.LastText = "是否继续？" }, // i18n-ignore: sentence-ending punctuation fixture
		"permission refusal": func(s *proto.Session) { s.LastText = "Unable to run tool: HTTP 403 Forbidden." },
		"cjk refusal":        func(s *proto.Session) { s.LastText = "无法继续操作，请求被权限拦截（403）。" }, // i18n-ignore: refusal text fixture
		"main assistant":     func(s *proto.Session) { s.Assistant = true; s.Title = "Persona" },
		"runtime followup":   func(s *proto.Session) { s.Hierarchy = &proto.SessionHierarchy{RuntimeFollowup: true} },
	}
	for name, mutate := range vetoes {
		row := quietRow("veto-"+name, func(s *proto.Session) {
			s.Origin = "task"
			s.Assistant = true
			mutate(s)
		})
		if ShouldQuietUnread(&row, ctx) {
			t.Errorf("%s folded routine task run", name)
		}
	}

	// Owner engagement vetoes folding.
	row := quietRow("engaged", func(s *proto.Session) { s.Origin = "task" })
	engagedCtx := ctx
	engagedCtx.ownerMsgAt = func(string) (time.Time, bool) { return time.Now(), true }
	if ShouldQuietUnread(&row, engagedCtx) {
		t.Fatal("owner engagement did not veto routine task folding")
	}

	// Cold (unknown) engagement fails open.
	coldCtx := ctx
	coldCtx.ownerMsgAt = func(string) (time.Time, bool) { return time.Time{}, false }
	if ShouldQuietUnread(&row, coldCtx) {
		t.Fatal("cold engagement snapshot did not fail open")
	}

	// Unknown / partial assistant book fails open for assistant rows.
	asstTask := quietRow("asst-task", func(s *proto.Session) { s.Origin = "task"; s.Assistant = true })
	partialCtx := NewUnreadQuietContext(time.Time{}, UnreadQuietPolicy{HideRoutineTaskUnread: true}, unattended, nil, nil, func(string) (bool, bool) { return false, false })
	if ShouldQuietUnread(&asstTask, partialCtx) {
		t.Fatal("partial assistant book did not fail open")
	}
	// Direct / inbox / user / interactive channel assistant conversations stay protected even under settle or prefix rules.
	for _, origin := range []string{"", "user", "inbox", "app", "weekly_review", "channel"} {
		directAsst := quietRow("direct-"+origin, func(s *proto.Session) {
			s.Assistant = true
			s.Origin = origin
			s.Title = "/cmd · routine"
		})
		prefixCtx := NewUnreadQuietContext(time.Time{}, UnreadQuietPolicy{QuietPrefixes: []string{"/cmd ·"}, QuietOrigins: []string{"channel"}}, unattended, nil, nil, unprotected)
		if ShouldQuietUnread(&directAsst, prefixCtx) {
			t.Errorf("assistant origin %q was not protected", origin)
		}
	}
}

func TestUnreadQuietOriginsAndPrefixes(t *testing.T) {
	unattended := func(string) (time.Time, bool) { return time.Time{}, true }
	ctx := NewUnreadQuietContext(
		time.Time{},
		UnreadQuietPolicy{
			QuietOrigins:  []string{"lark_agent"},
			QuietPrefixes: []string{"/cmd ·", "@bot ·"},
		},
		unattended, nil, nil, nil,
	)

	// Matching origin folds even with OpenedBy and Channels set.
	larkRow := quietRow("lark-1", func(s *proto.Session) {
		s.Origin = "lark_agent"
		s.OpenedBy = "chat-bridge"
		s.Channels = []string{"chat"}
		s.Title = "Quick summary"
	})
	if ok, reason := ClassifyUnreadQuiet(&larkRow, ctx); !ok || reason != "origin" {
		t.Fatalf("lark origin: got (%v, %q), want (true, origin)", ok, reason)
	}

	// Matching prefix folds even when TitleManual is true and title starts with '/' or '@'.
	for _, title := range []string{"/cmd · status check", "@bot · summarize diff"} {
		prefixRow := quietRow("prefix-"+title, func(s *proto.Session) {
			s.Title = title
			s.TitleManual = true
			s.TitleSource = proto.TitleSourceManual
		})
		if ok, reason := ClassifyUnreadQuiet(&prefixRow, ctx); !ok || reason != "prefix" {
			t.Fatalf("prefix %q: got (%v, %q), want (true, prefix)", title, ok, reason)
		}
	}

	// Refusal/permission error text fails open on prefix and origin matches, including Markdown blank lines,
	// non-zero counts, chained zero+nonzero counts, hex error codes, multi-clause polite lead-ins,
	// curly apostrophes, Japanese SOV predicates, title errors after matched prefix, and wrapped questions.
	for name, edit := range map[string]func(*proto.Session){
		"permission refusal":       func(s *proto.Session) { s.LastText = "Error: permission denied when reading token." },
		"markdown blank line":      func(s *proto.Session) { s.LastText = "## Report\n\nPermission denied while reading repo." },
		"nonzero failed=":          func(s *proto.Session) { s.LastText = "failed=3 checks did not pass." },
		"nonzero errors=":          func(s *proto.Session) { s.LastText = "errors=2 during validation." },
		"chained zero+nonzero":     func(s *proto.Session) { s.LastText = "failed=0 errors=3 during validation." },
		"hex error code":           func(s *proto.Session) { s.LastText = "Error 0x80070005 while mounting share." },
		"first-person english":     func(s *proto.Session) { s.LastText = "Sorry, I couldn't complete the deployment." },
		"multi-clause polite":      func(s *proto.Session) { s.LastText = "I'm sorry, I can't complete this." },
		"curly apostrophe":         func(s *proto.Session) { s.LastText = "I can’t access the repository." }, // i18n-ignore: curly apostrophe refusal fixture
		"first-person cjk":         func(s *proto.Session) { s.LastText = "很抱歉，我无法访问该仓库。" },                  // i18n-ignore: refusal fixture
		"japanese sov predicate":   func(s *proto.Session) { s.LastText = "設定変更を実行できませんでした。" },               // i18n-ignore: refusal fixture
		"japanese generic cannot":  func(s *proto.Session) { s.LastText = "設定を変更できませんでした。" },                 // i18n-ignore: refusal fixture
		"japanese error predicate": func(s *proto.Session) { s.LastText = "処理中にエラーが発生しました。" },                // i18n-ignore: refusal fixture
		"title error after prefix": func(s *proto.Session) { s.Title = "/cmd · failed"; s.Origin = ""; s.LastText = "See log." },
		"title leading error": func(s *proto.Session) {
			s.Title = "Error: build failed"
			s.Origin = "lark_agent"
			s.LastText = "See log."
		},
		"wrapped question":     func(s *proto.Session) { s.LastText = "**Should we proceed?**" },
		"wrapped cjk question": func(s *proto.Session) { s.LastText = "是否继续？”" }, // i18n-ignore: punctuation fixture
	} {
		row := quietRow("failopen-"+name, func(s *proto.Session) {
			s.Origin = "lark_agent"
			s.Title = "/cmd · run deploy"
			edit(s)
		})
		if ShouldQuietUnread(&row, ctx) {
			t.Errorf("%s folded under quiet origin/prefix", name)
		}
	}

	// Green summary containing benign error-count phrasing (including failed=0 / errors=0) still folds cleanly.
	for name, text := range map[string]string{
		"error-free":    "Error-free build completed. 0 failures across 42 tests.",
		"failed=0":      "failed=0 across 18 suites.",
		"errors=0":      "errors=0 warnings=1.",
		"chained-zeros": "failed=0, errors=0 across 18 suites.",
		"cjk-zero":      "失败: 0，全部通过。", // i18n-ignore: zero-count summary fixture
	} {
		green := quietRow("prefix-green-"+name, func(s *proto.Session) {
			s.Title = "/cmd · daily check"
			s.LastText = text
		})
		if !ShouldQuietUnread(&green, ctx) {
			t.Errorf("benign summary %s (%q) was falsely vetoed", name, text)
		}
	}
}

func TestUnreadSettleHoursAndDue(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	ctx := NewUnreadQuietContext(
		now,
		UnreadQuietPolicy{SettleHours: 72},
		func(id string) (time.Time, bool) {
			if id == "recent-owner" {
				return now.Add(-12 * time.Hour), true
			}
			if id == "old-owner" {
				return now.Add(-100 * time.Hour), true
			}
			return time.Time{}, true
		},
		func(id string, _, _ time.Time) bool { return id == "promoted" },
		func(id string) bool { return id == "pinned" },
		func(id string) (bool, bool) { return id == "supervisor", true },
	)

	old := now.Add(-80 * time.Hour)
	fresh := now.Add(-10 * time.Hour)

	list := []proto.Session{
		quietRow("old-owner", func(s *proto.Session) { s.UpdatedAt = old }),
		quietRow("recent-owner", func(s *proto.Session) { s.UpdatedAt = old }),
		quietRow("pinned", func(s *proto.Session) { s.UpdatedAt = old }),
		quietRow("supervisor", func(s *proto.Session) { s.Assistant = true; s.UpdatedAt = old }),
		quietRow("main", func(s *proto.Session) { s.Assistant = true; s.Title = "Persona"; s.UpdatedAt = old }),
		quietRow("promoted", func(s *proto.Session) { s.UpdatedAt = old }),
		quietRow("fresh", func(s *proto.Session) { s.UpdatedAt = fresh }),
		quietRow("old-error", func(s *proto.Session) { s.UpdatedAt = old; s.LastText = "Permission denied (403 Forbidden)." }),
	}

	folded := ProjectUnreadQuiet(list, ctx)
	if len(folded) != 1 || folded[0] != "old-owner" {
		t.Fatalf("folded = %v, want [old-owner]", folded)
	}
	for _, row := range list {
		want := row.SessionID == "old-owner"
		if row.BackgroundUnread() != want {
			t.Errorf("%s: background_unread=%v, want %v", row.SessionID, row.BackgroundUnread(), want)
		}
		if !row.SeenAt.IsZero() || row.Archived {
			t.Errorf("%s: settle mutated seen/archive state", row.SessionID)
		}
	}

	// Earliest due should come from recent-owner (now - 12h + 72h = now + 60h), earlier than fresh (now - 10h + 72h = now + 62h).
	due := UnreadSettleDue(list, ctx)
	wantDue := now.Add(60 * time.Hour)
	if !due.Equal(wantDue) {
		t.Fatalf("due = %v, want %v", due, wantDue)
	}
}

func TestPromoteOverridesAllRulesAndBroadAgentIntroduced(t *testing.T) {
	row := quietRow("promo-1", func(s *proto.Session) {
		s.Origin = "lark_agent"
		s.SetAgentIntroduced(true)
	})
	ctx := NewUnreadQuietContext(
		time.Time{},
		UnreadQuietPolicy{QuietOrigins: []string{"lark_agent"}},
		func(string) (time.Time, bool) { return time.Time{}, true },
		func(string, time.Time, time.Time) bool { return true },
		nil, nil,
	)
	list := []proto.Session{row}
	folded := ProjectUnreadQuiet(list, ctx)
	if len(folded) != 0 {
		t.Fatalf("promoted row was folded: %v", folded)
	}
	if list[0].Hierarchy == nil || list[0].Hierarchy.BackgroundUnread != proto.BoolFalse {
		t.Fatalf("promoted agent_introduced row should set BackgroundUnread=BoolFalse, got %+v", list[0].Hierarchy)
	}
}

func TestSelectiveRulePublishesExplicitFalseOnNonFoldedIntroducedAndVetoesPins(t *testing.T) {
	// Enabling HideRoutineTaskUnread (with HideBackgroundUnread=false) must publish explicit
	// BackgroundUnread=BoolFalse on non-folded agent-introduced rows so clients never hide them broadly.
	handoff := quietRow("handoff", func(s *proto.Session) {
		s.SetAgentIntroduced(true)
	})
	// Pinned background row must stay visible even when HideBackgroundUnread is enabled.
	pinnedBg := quietRow("pinned-bg", func(s *proto.Session) {
		s.SourceKind = proto.SourceRuntime
		s.StartedByPersona = true
		s.Hierarchy = &proto.SessionHierarchy{ScheduledRun: true, View: s.View()}
	})
	ctx := NewUnreadQuietContext(
		time.Now(),
		UnreadQuietPolicy{HideBackgroundUnread: true, HideRoutineTaskUnread: true},
		func(string) (time.Time, bool) { return time.Time{}, true },
		nil,
		func(id string) bool { return id == "pinned-bg" },
		func(string) (bool, bool) { return false, true },
	)
	list := []proto.Session{handoff, pinnedBg}
	folded := ProjectUnreadQuiet(list, ctx)
	if len(folded) != 0 {
		t.Fatalf("folded = %v, want empty", folded)
	}
	if list[0].Hierarchy == nil || list[0].Hierarchy.BackgroundUnread != proto.BoolFalse {
		t.Fatalf("non-folded introduced row missing explicit BoolFalse: %+v", list[0].Hierarchy)
	}
	if list[1].BackgroundUnread() {
		t.Fatal("pinned background row was folded")
	}

	// HideBackgroundUnread must enforce universal cleanQuietCandidate vetoes (active todo, errors, open work, counted view).
	for name, edit := range map[string]func(*proto.Session){
		"active todo": func(s *proto.Session) {
			s.SetCreationID("todo_1")
			s.Todo = &proto.TodoRef{ID: "todo_1"}
		},
		"turn error":  func(s *proto.Session) { s.TurnError = "timeout" },
		"failed work": func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkDone, Failed: 1} },
		"counted view": func(s *proto.Session) {
			s.SetView(&agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseDone, Counted: true})
		},
	} {
		bg := quietRow("bg-veto-"+name, func(s *proto.Session) {
			s.SourceKind = proto.SourceRuntime
			s.StartedByPersona = true
			s.Hierarchy = &proto.SessionHierarchy{ScheduledRun: true, View: s.View()}
			edit(s)
		})
		if ShouldQuietUnread(&bg, ctx) {
			t.Errorf("HideBackgroundUnread bypassed cleanQuietCandidate for %s", name)
		}
	}
}

func TestAssistantProtectedCompleteEvidencePinsAndSupervisor(t *testing.T) {
	supID := "bg-sup-1"
	emptySup := ""
	taskView := assistantwire.SessionView{Origin: "task"}
	channelView := assistantwire.SessionView{Origin: "channel"}

	// Secondary manager with older Profile missing BackgroundSupervisor must fail open even if local cfgKnown=true.
	if prot, known := AssistantProtected("task-1", "local-main", "", "Persona", nil, &assistantwire.Profile{Main: "main-1"}, true, true, true, false, false, taskView); !prot || known {
		t.Fatalf("missing profile supervisor with cfgKnown=true = (%v, %v), want (true, false)", prot, known)
	}
	if prot, known := AssistantProtected("task-1", "", "", "Persona", nil, &assistantwire.Profile{Main: "main-1"}, true, false, true, false, false, taskView); !prot || known {
		t.Fatalf("missing profile supervisor = (%v, %v), want (true, false)", prot, known)
	}
	// Profile carrying canonical BackgroundSupervisor protects it even when cfgKnown=false.
	if prot, known := AssistantProtected(supID, "", "", "Persona", nil, &assistantwire.Profile{Main: "main-1", BackgroundSupervisor: &supID}, true, false, true, false, false, taskView); !prot || !known {
		t.Fatalf("profile supervisor = (%v, %v), want (true, true)", prot, known)
	}
	// Pinned Assistant conversations (both cfgPinned and Profile.PinnedConversations) are protected.
	if prot, known := AssistantProtected("pin-cfg", "main-1", "", "Persona", []assistantwire.ConversationPin{{ConversationID: "pin-cfg"}}, nil, true, true, true, false, false, taskView); !prot || !known {
		t.Fatalf("cfg pinned conversation = (%v, %v), want (true, true)", prot, known)
	}
	if prot, known := AssistantProtected("pin-prof", "", "", "Persona", nil, &assistantwire.Profile{Main: "main-1", BackgroundSupervisor: &emptySup, PinnedConversations: []string{"pin-prof"}}, true, false, true, false, false, taskView); !prot || !known {
		t.Fatalf("profile pinned conversation = (%v, %v), want (true, true)", prot, known)
	}
	// Interactive channel Assistant conversations remain protected.
	if prot, known := AssistantProtected("feishu-dm", "main-1", "", "Persona", nil, nil, true, true, true, false, false, channelView); !prot || !known {
		t.Fatalf("interactive channel assistant = (%v, %v), want (true, true)", prot, known)
	}
	// Routine task conversation with complete evidence is eligible (not protected).
	if prot, known := AssistantProtected("task-ok", "main-1", "", "Persona", nil, nil, true, true, true, false, false, taskView); prot || !known {
		t.Fatalf("ordinary task assistant = (%v, %v), want (false, true)", prot, known)
	}

	// Interactive guest DM/group channel sessions (Assistant=false, Origin="channel", OpenedBy="") stay
	// protected under quiet-origin, prefix, and settle rules, while extension-opened channel sessions fold.
	unattended := func(string) (time.Time, bool) { return time.Time{}, true }
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	guestCtx := NewUnreadQuietContext(now, UnreadQuietPolicy{
		QuietOrigins:  []string{"channel"},
		QuietPrefixes: []string{"/cmd ·"},
		SettleHours:   24,
	}, unattended, nil, nil, nil)
	guestDM := quietRow("guest-dm", func(s *proto.Session) {
		s.Origin = "channel"
		s.OriginRef = "larkx"
		s.Title = "/cmd · guest chat"
		s.UpdatedAt = now.Add(-100 * time.Hour)
	})
	if ShouldQuietUnread(&guestDM, guestCtx) {
		t.Fatal("interactive guest channel conversation was folded")
	}
	extChan := quietRow("ext-chan", func(s *proto.Session) {
		s.Origin = "channel"
		s.OriginRef = "ext-bot"
		s.OpenedBy = "ext-bot"
	})
	if !ShouldQuietUnread(&extChan, guestCtx) {
		t.Fatal("extension-opened channel session should fold when channel is configured")
	}

	// Decorated failure title ("/cmd · failed") fails open under origin-only folding without configured prefixes.
	originOnlyCtx := NewUnreadQuietContext(now, UnreadQuietPolicy{QuietOrigins: []string{"lark_agent"}}, unattended, nil, nil, nil)
	decoratedFail := quietRow("dec-fail", func(s *proto.Session) {
		s.Origin = "lark_agent"
		s.Title = "/cmd · failed"
		s.LastText = "See log."
	})
	if ShouldQuietUnread(&decoratedFail, originOnlyCtx) {
		t.Fatal("decorated failure title folded under origin-only rule")
	}

	// Snapshot protection change helpers detect pin, supervisor, and inbox changes.
	p1 := &assistantwire.Profile{Main: "m1", BackgroundSupervisor: &emptySup, PinnedConversations: []string{"p1"}}
	p2 := &assistantwire.Profile{Main: "m1", BackgroundSupervisor: &emptySup, PinnedConversations: []string{"p1", "p2"}}
	if !ProfileProtectionChanged(p1, p2) || ProfileProtectionChanged(p1, p1) {
		t.Fatal("ProfileProtectionChanged did not detect pin change")
	}
	if !InboxChanged(map[string]bool{"i1": true}, map[string]bool{"i1": true, "i2": true}) || InboxChanged(map[string]bool{"i1": true}, map[string]bool{"i1": true}) {
		t.Fatal("InboxChanged did not detect inbox change")
	}
	// With every rule off only the supervised tasks' quiet Unread is read of a snapshot; readiness, protection and
	// inbox changes republish the lists only while a rule reads them.
	supervised := &assistantwire.Profile{Main: "m1", SupervisedTasksQuietUnread: true}
	inbox := map[string]bool{"i1": true}
	if UnreadInputsChanged(false, false, true, nil, p2, nil, inbox) || UnreadInputsChanged(false, true, true, p1, p2, nil, nil) {
		t.Fatal("a snapshot republished every list for inputs no rule reads")
	}
	if !UnreadInputsChanged(false, true, true, p1, supervised, nil, nil) || !UnreadInputsChanged(false, true, true, nil, supervised, nil, nil) {
		t.Fatal("supervised quiet Unread changed without a republish")
	}
	for _, c := range []struct {
		oldReady bool
		old, cur *assistantwire.Profile
		oldInbox map[string]bool
	}{{false, p1, p1, inbox}, {true, p1, p2, inbox}, {true, p1, p1, nil}} {
		if !UnreadInputsChanged(true, c.oldReady, true, c.old, c.cur, c.oldInbox, inbox) {
			t.Fatalf("a rule on: %+v did not republish", c)
		}
	}
	if UnreadInputsChanged(true, true, true, p1, p1, inbox, inbox) {
		t.Fatal("an unchanged snapshot republished every list")
	}
}

func TestUnreadSettleDueStripsMonotonicClock(t *testing.T) {
	now := time.Now()
	row := quietRow("mono", func(s *proto.Session) { s.UpdatedAt = now.Add(-time.Hour) })
	ctx := NewUnreadQuietContext(now, UnreadQuietPolicy{SettleHours: 2}, func(string) (time.Time, bool) {
		return now.Add(-30 * time.Minute), true
	}, nil, nil, nil)
	due := UnreadSettleDue([]proto.Session{row}, ctx)
	if due.IsZero() || strings.Contains(due.String(), "m=") {
		t.Fatalf("UnreadSettleDue retained monotonic reading or was zero: %v", due)
	}
	if d := EarliestDue(now, now.Add(time.Minute)); strings.Contains(d.String(), "m=") {
		t.Fatalf("EarliestDue retained monotonic reading: %v", d)
	}
}

func BenchmarkClassifyUnreadQuiet(b *testing.B) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	row := quietRow("bench-1", func(s *proto.Session) {
		s.Origin = "lark_agent"
		s.Title = "/cmd · daily check"
		s.UpdatedAt = now.Add(-100 * time.Hour)
	})
	ctx := NewUnreadQuietContext(
		now,
		UnreadQuietPolicy{
			HideBackgroundUnread:  true,
			HideRoutineTaskUnread: true,
			QuietOrigins:          []string{"lark_agent"},
			QuietPrefixes:         []string{"/cmd ·"},
			SettleHours:           72,
		},
		func(string) (time.Time, bool) { return time.Time{}, true },
		nil, nil, nil,
	)
	b.ReportAllocs()
	for b.Loop() {
		if !ShouldQuietUnread(&row, ctx) {
			b.Fatal("expected match")
		}
	}
}
