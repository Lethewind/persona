// Package listpush owns the session list bytes the hub last received, patch bases,
// answer epochs, incomplete-list throttling and coalesced build scheduling.
//
//persona:layer application
package listpush

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestListKeyRuntimeHints(t *testing.T) {
	seen := make(map[string]bool)
	for bits := range 16 {
		h := &proto.SessionHierarchy{RuntimeFollowup: bits&1 != 0, RuntimeDispatch: bits&2 != 0, ScheduledRun: bits&4 != 0, AgentIntroduced: bits&8 != 0}
		rows := []proto.Session{{SessionID: "worker", Hierarchy: h}}
		key := listKey(rows)
		if seen[key] || key != listKeyFmt(rows) {
			t.Fatalf("runtime evidence must republish independently of origin: %04b", bits)
		}
		seen[key] = true
	}
}

func TestListKeyQuietEnd(t *testing.T) {
	row := proto.Session{SessionID: "bot", Status: proto.StatusDone, LastText: "All merged."}
	plain := listKey([]proto.Session{row})
	row.SetQuietEnd(true, time.Unix(100, 0))
	quiet := listKey([]proto.Session{row})
	if quiet == plain || quiet != listKeyFmt([]proto.Session{row}) {
		t.Fatal("a quiet end must be told though the row's words stay")
	}
	row.SetQuietEnd(true, time.Unix(200, 0))
	later := listKey([]proto.Session{row})
	if later == quiet {
		t.Fatal("so must when the agent last said something")
	}
	row.Hierarchy.RuntimeReadAt = time.Unix(150, 0)
	if read := listKey([]proto.Session{row}); read == later || read != listKeyFmt([]proto.Session{row}) {
		t.Fatal("and how far the user read it in the runtime's own app, which decides whether it is unread")
	}
}

// A runtime can change just the receipt target or reminder without a new transcript or status.
func TestListKeyRuntimeReadReceipt(t *testing.T) {
	row := proto.Session{SessionID: "chat", SourceKind: proto.SourceRuntime, Status: proto.StatusDone,
		UpdatedAt: time.Unix(100, 0), Rev: 7}
	for _, incomplete := range []bool{false, true} {
		key := func(turn string, unread bool) string {
			t.Helper()
			row.Hierarchy = &proto.SessionHierarchy{RuntimeReadTurn: turn, RuntimeMarkedUnread: unread}
			rows := []proto.Session{row}
			got := ListKeyWithCompleteness(rows, 0, incomplete)
			if !incomplete && got != listKeyFmt(rows) {
				t.Fatal("receipt key differs from its formatting reference")
			}
			return got
		}
		legacy := key("", false)
		first := key("first", false)
		next := key("second", false)
		reminder := key("second", true)
		if legacy == first || first == next {
			t.Error("a changed receipt target must publish even when the revision stays fixed")
		}
		if next == reminder {
			t.Error("a manual unread mark alone must publish")
		}
		if key("second", true) != reminder || key("second", false) != next || key("", false) != legacy {
			t.Error("identical polls must stay quiet and clearing a mark must restore the previous key")
		}
		if key("", true) != legacy {
			t.Error("a reminder without a target has no effect")
		}
	}
}

func TestListKeyQueueDelivery(t *testing.T) {
	row := proto.Session{Queued: []string{"same", "same"}, Hierarchy: &proto.SessionHierarchy{QueuedUnconfirmed: []int{0}}}
	before := listKey([]proto.Session{row})
	row.Hierarchy.QueuedUnconfirmed = []int{1}
	if listKey([]proto.Session{row}) == before {
		t.Fatal("a change of delivery state must publish even when the text is unchanged")
	}
}

func TestListKeyQueueSnapshot(t *testing.T) {
	row := proto.Session{Capabilities: &proto.SessionCapabilities{}}
	key := func() string { return listKey([]proto.Session{row}) }
	empty := key()
	row.Capabilities.QueueUnverified = true
	if key() == empty {
		t.Fatal("unknown queue must publish separately from a verified drain")
	}
	row.Capabilities.QueueUnverified = false
	row.Queued = []string{"same"}
	row.Capabilities.QueueRevision = "a"
	first := key()
	row.Capabilities.QueueRevision = "b"
	if key() == first {
		t.Fatal("a same-text replacement must publish its new revision")
	}
}

func TestListKeyWithdrawnQueuedIDs(t *testing.T) {
	row := proto.Session{SessionID: "s1", Status: proto.StatusWorking}
	before := listKey([]proto.Session{row})
	row.SetWithdrawnQueuedIDs([]wireids.ClientMsgID{"msg-1"})
	after := listKey([]proto.Session{row})
	if after == before {
		t.Fatal("adding withdrawn_queued_ids must change ListKey so clients settle deleted queued bubbles")
	}
	row.SetWithdrawnQueuedIDs([]wireids.ClientMsgID{"msg-1", "msg-2"})
	if listKey([]proto.Session{row}) == after {
		t.Fatal("appending another withdrawn queued ID must change ListKey")
	}
}

func listKey(list []proto.Session) string { return ListKey(list, 0) }

// listKeyFmt is the formatting reference for the fields tracked by listKey.
func listKeyFmt(list []proto.Session) string {
	var b strings.Builder
	for _, s := range list {
		fmt.Fprintf(&b, "%s|%s|%s|%s|%s|%s|%s|%s|%d|%q|%s|%s\n", s.SessionID, s.Status, s.Title, s.PaneID, s.SpaceName, s.ParentSpaceID, s.SlotName, s.LastText, s.UpdatedAt.Unix()/10, s.Queued, s.Suggestion, s.SpawnFrom)
		fmt.Fprintf(&b, "hierarchy:%q/%q/%q/%q/%v/%q/%q/%q/%q/%q\n", s.ParentThreadID, s.ParentSessionID, s.ParentAgentID(), s.RootSessionID, s.IsSubagent, s.RepoRoot, s.Worktree, s.Branch, s.SpaceID, s.SpaceKind)
		if h := s.Hierarchy; h != nil && (h.CurrentCwd != "" || h.CurrentWorktree != "" || h.CurrentBranch != "") {
			fmt.Fprintf(&b, "current-place:%q/%q/%q\n", h.CurrentCwd, h.CurrentWorktree, h.CurrentBranch)
		}
		if h := s.Hierarchy; h != nil {
			fmt.Fprintf(&b, "lineage:%q/%d/", h.AskingParentSessionID, unixOf(&h.StartedAt))
			if h.RuntimeFollowup || h.RuntimeDispatch || h.ScheduledRun {
				fmt.Fprintf(&b, "%t/%t/%t/", h.RuntimeFollowup, h.RuntimeDispatch, h.ScheduledRun)
			}
			if h.QuietEnd {
				fmt.Fprintf(&b, "quiet:%d/%d/", unixOf(&h.SaidAt), unixOf(&h.RuntimeReadAt))
			}
			fmt.Fprintf(&b, "%t\n", h.AgentIntroduced)
		}
		if a := s.Aliases(); len(a) > 0 {
			fmt.Fprintf(&b, "aliases:%q\n", a)
		}
		if s.Activity != "" {
			fmt.Fprintf(&b, "activity:%s/%s/%d\n", s.Activity, s.ActivityOriginal(), unixOf(s.ActivityAt))
		}
		if s.SourceKind == "runtime" {
			fmt.Fprintf(&b, "runtime-state:%q/%q/%v/%q\n", s.Cwd, s.Launcher, s.StartedByPersona, s.WorkspaceID)
			if turn := s.RuntimeReadTurn(); turn != "" {
				fmt.Fprintf(&b, "runtime-read:%q/%t\n", turn, s.RuntimeMarkedUnread())
			}
		}
		fmt.Fprintf(&b, "attention:%q/%q/%s\n", s.AttentionReason, s.FailureReason, s.ExternalURL)
		if s.Chat != "" || len(s.Dispatched) > 0 {
			fmt.Fprintf(&b, "botmux:%s/%s/%q\n", s.Chat, s.Topic, s.Dispatched)
		}
		pane := "none"
		if s.PaneIndex != nil {
			pane = fmt.Sprint(*s.PaneIndex)
		}
		fmt.Fprintf(&b, "pane:%s/%d/%s\n", s.SlotID, s.SlotIndex, pane)
		if c := s.Compaction; c != nil {
			fmt.Fprintf(&b, "compaction:%s/%d\n", c.State, c.StartedAt.Unix())
		}
		if len(s.Efforts) > 0 {
			fmt.Fprintf(&b, "effort:%s/%v\n", s.Effort, s.Efforts)
		}
		if s.Model != "" || s.PermissionMode != "" || s.Effort != "" {
			fmt.Fprintf(&b, "modes:%q/%q/%q\n", s.Model, s.PermissionMode, s.Effort)
		}
		if s.PendingEffort != nil {
			fmt.Fprintf(&b, "pending-effort:%q/%v\n", *s.PendingEffort, s.EffortChangeFailed)
		}
		if s.OffLauncher {
			b.WriteString("off-launcher\n")
		}
		fmt.Fprintf(&b, "source:%s/%s/%s/%s/%v/%v/%s/%s\n", s.SourceKind, s.SourceThreadID, s.SourceInstanceID, s.ReadOnlyReason, capsFmt(s.Capabilities), s.Attached, s.CodexRoute, s.CodexRouteNote)
		for _, t := range s.Background {
			fmt.Fprintf(&b, "%s,%t,", t.ID, t.Daemon)
		}
		b.WriteString(fmt.Sprint(s.BackgroundWaiting) + ",")
		b.WriteString(fmt.Sprint(uint32(s.BackgroundStalledSince)) + "\n")
		if s.ForegroundStalledSince != 0 {
			fmt.Fprintf(&b, "foreground-stalled:%d\n", s.ForegroundStalledSince)
		}
		for _, t := range s.BackgroundEnded() {
			fmt.Fprintf(&b, "ended:%s/%s/%d\n", t.ID, t.Status, unixOf(t.EndedAt))
		}
		for _, w := range s.Workflows {
			fmt.Fprintf(&b, "workflow:%s/%s/%q/%d/%d/%d/%d\n", w.TaskID, w.Status, w.Phase, w.AgentsDone, w.AgentsStarted, w.AgentsRunning, w.AgentsFailed)
			for _, a := range w.Agents {
				name := ""
				if a.LatestTool != nil {
					name = a.LatestTool.Name
				}
				fmt.Fprintf(&b, "%s/%s/%d,", a.ID, name, a.Calls)
			}
		}
		if s.Loop != nil {
			fmt.Fprintf(&b, "loop%d", s.Loop.NextAt.Unix())
		}
		if g := s.Goal; g != nil {
			fmt.Fprintf(&b, "goal:%s/%q/%q\n", g.Status, g.Objective, g.Reason)
		}
		if p := s.Plan; p != nil {
			fmt.Fprintf(&b, "plan:%d/%d/%q", p.Done, p.Total, p.Current)
			if len(p.Items) > 0 {
				b.WriteByte('/')
				for _, it := range p.Items {
					fmt.Fprintf(&b, "%s:%q,", it.Status, it.Text)
				}
			}
			b.WriteByte('\n')
		}
		for _, a := range s.Subagents {
			tool := ""
			if a.LastTool != nil {
				tool = a.LastTool.ID + ":"
			}
			fmt.Fprintf(&b, "%s:%v:%d:%s%d,", a.ID, a.Running, a.Steps, tool, a.UpdatedAt.Unix()/10)
		}
		for _, p := range s.Ports {
			fmt.Fprintf(&b, "port%d/%d/%s,", p.Port, p.PID, p.Title)
		}
	}
	return b.String()
}

// capsFmt is the capabilities as %v printed them before Modes, with Modes by value (%v of the pointer is its address).
func capsFmt(c *proto.SessionCapabilities) string {
	if c == nil {
		return "<nil>"
	}
	modes := "<nil>"
	if c.Modes != nil {
		modes = fmt.Sprint(*c.Modes)
	}
	key := fmt.Sprintf("&{%v %v %v %v %v %v %s", c.Read, c.Send, c.Interrupt, c.Approve, c.Terminal, c.Attach, modes)
	if c.Model != nil {
		key += fmt.Sprintf(" model=%v", *c.Model)
	}
	if c.Close != nil {
		key += fmt.Sprintf(" close=%v", *c.Close)
	}
	if c.Rename != nil {
		key += fmt.Sprintf(" rename=%v", *c.Rename)
	}
	if c.Rewind != nil {
		key += fmt.Sprintf(" rewind=%v", *c.Rewind)
	}
	if c.RewindCode != nil {
		key += fmt.Sprintf(" rewind_code=%v", *c.RewindCode)
	}
	if c.QueueEdit != nil {
		key += fmt.Sprintf(" queue_edit=%v", *c.QueueEdit)
	}
	if c.QueueSendNow != nil {
		key += fmt.Sprintf(" queue_send_now=%v", *c.QueueSendNow)
	}
	if c.EditInPlace {
		key += " edit_in_place=true"
	}
	if c.PluginInput {
		key += " plugin_input=true"
	}
	if c.SupervisionPolicy {
		key += " supervision_policy=true"
	}
	return key + "}"
}

// Capabilities are keyed by value: two rows built apart with equal modes give one key (outsideCapabilities makes a new
// Modes pointer every poll), and a change of modes, absent included, is a change.
func TestListKeyCapabilitiesModes(t *testing.T) {
	key := func(modes *bool) string {
		return listKey([]proto.Session{{SessionID: "s1", Capabilities: &proto.SessionCapabilities{Read: true, Modes: modes}}})
	}
	if key(proto.CanModes(false)) != key(proto.CanModes(false)) {
		t.Fatal("two rows with modes false give different keys")
	}
	if key(proto.CanModes(true)) != key(proto.CanModes(true)) {
		t.Fatal("two rows with modes true give different keys")
	}
	if key(proto.CanModes(false)) == key(proto.CanModes(true)) {
		t.Fatal("modes false -> true does not change the key")
	}
	if key(nil) == key(proto.CanModes(false)) || key(nil) == key(proto.CanModes(true)) {
		t.Fatal("absent modes keys the same as a set one")
	}
}

// listKeyFixture is n sessions; every other one is busy (background tasks, subagents, ports, an activity, a pane).
func listKeyFixture(n int) []proto.Session {
	at := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	list := make([]proto.Session, n)
	for i := range list {
		s := proto.Session{SessionID: fmt.Sprintf("s%02d-0f3c9a1e-7b2d-4c5e-9a8b", i), Status: proto.StatusIdle,
			Title: fmt.Sprintf("修 listKey 的分配 %d", i), PaneID: fmt.Sprintf("%%%d", i), SpaceName: "persona",
			SlotID: "w1:t1", SlotName: "server", SlotIndex: int32(i % 4), LastText: "已建 issue 并认领，接着看 sessions.go 的 publish",
			UpdatedAt: at.Add(time.Duration(i) * time.Minute), SourceKind: "claude"}
		if i%2 == 1 {
			pane := i % 3
			act := at.Add(time.Duration(i) * time.Second)
			s.Status = proto.StatusWorking
			s.PaneIndex = &pane
			s.Activity, s.ActivityAt = "在跑测试", &act
			s.Background = []proto.BackgroundTask{{ID: "b85polnoj"}, {ID: "b85polnok"}}
			s.Workflows = []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowRunning, Phase: "Review", AgentsStarted: 4, AgentsDone: 1,
				AgentsFailed: 1, AgentsRunning: 2, Agents: []proto.WorkflowAgent{
					{ID: "a1", Status: "done", LatestTool: &proto.WorkflowTool{Name: "Read", Summary: "在读 a.go"}, Calls: 3},
					{ID: "a2", Status: "running"}}}}
			s.Subagents = []proto.Subagent{{ID: "agent-a1", Running: true, UpdatedAt: at}, {ID: "agent-a2", UpdatedAt: at}}
			s.Ports = []proto.Port{{Port: 5173, PID: 4242, Title: "Vite App"}}
		}
		list[i] = s
	}
	return list
}

// listKeyVariants returns a session and copies of it that each differ from it in one field the key covers (or in
// one that churns without meaning, which must not count).
func listKeyVariants() (proto.Session, map[string]proto.Session) {
	at := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	act := at.Add(2 * time.Second)
	pane := 1
	base := proto.Session{SessionID: "s1", Status: proto.StatusWorking, Title: "t", PaneID: "%1", SpaceName: "sp",
		ParentSpaceID: "p", SlotID: "w1:t1", SlotName: "server", SlotIndex: 2, PaneIndex: &pane, LastText: "先看代码",
		UpdatedAt: at, Queued: []string{"再跑一次"}, Suggestion: "继续", SpawnFrom: "todo_1@mac/parent",
		Activity: "在读 tasks.go", ActivityAt: &act, AttentionReason: "等你", FailureReason: "失败", ExternalURL: "https://example.com/t",
		Chat: "oc_1", Topic: "om_1", Dispatched: []string{"om_2"},
		Compaction: &proto.Compaction{State: "running", StartedAt: at},
		Effort:     "high", Efforts: []string{"low", "high"},
		SourceKind: "codex", SourceThreadID: "th", SourceInstanceID: "in", ReadOnlyReason: "ro",
		Capabilities: &proto.SessionCapabilities{}, Attached: true, CodexRoute: "app_server", CodexRouteNote: "n",
		Background: []proto.BackgroundTask{{ID: "b1"}}, Loop: &proto.LoopInfo{NextAt: at},
		Goal:      &proto.GoalInfo{Status: "active", Objective: "o", Reason: "r"},
		Plan:      &proto.PlanInfo{Done: 3, Total: 5, Current: "Reproducing the crash", At: at},
		Subagents: []proto.Subagent{{ID: "a1", Running: true, UpdatedAt: at}},
		Ports:     []proto.Port{{Port: 3000, PID: 7, Title: "dev"}}}
	v := map[string]func(*proto.Session){
		"parent_thread_id":  func(s *proto.Session) { s.ParentThreadID = "parent" },
		"parent_session_id": func(s *proto.Session) { s.ParentSessionID = "parent-public" },
		"root_session_id":   func(s *proto.Session) { s.RootSessionID = "root-public" },
		"is_subagent":       func(s *proto.Session) { s.IsSubagent = true },
		"repo_root":         func(s *proto.Session) { s.RepoRoot = "/work/project" },
		"worktree":          func(s *proto.Session) { s.Worktree = "/work/project-fix" },
		"branch":            func(s *proto.Session) { s.Branch = "fix/x" },
		"space_id":          func(s *proto.Session) { s.SpaceID = "project-id" },
		"space_kind":        func(s *proto.Session) { s.SpaceKind = "codex_app" },
		"asking_parent":     func(s *proto.Session) { s.SetAskingParentSessionID("parent-public") },
		"started_at":        func(s *proto.Session) { s.SetStartedAt(at.Add(-time.Hour)) },
		"aliases":           func(s *proto.Session) { s.SetAliases([]string{"agy-w1-p1"}) }, // #14395

		"caps_queue_edit": func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{QueueEdit: proto.CanModes(false)} },
		"caps_queue_send_now": func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{QueueSendNow: proto.CanModes(false)}
		},

		"session_id":              func(s *proto.Session) { s.SessionID = "s2" },
		"status":                  func(s *proto.Session) { s.Status = proto.StatusDone },
		"title":                   func(s *proto.Session) { s.Title = "t2" },
		"pane_id":                 func(s *proto.Session) { s.PaneID = "%2" },
		"space":                   func(s *proto.Session) { s.SpaceName = "sp2" },
		"parent_space":            func(s *proto.Session) { s.ParentSpaceID = "" },
		"slot_name":               func(s *proto.Session) { s.SlotName = "web" },
		"last_text":               func(s *proto.Session) { s.LastText = "跑测试" },
		"updated_10s":             func(s *proto.Session) { s.UpdatedAt = at.Add(11 * time.Second) },
		"updated_churn":           func(s *proto.Session) { s.UpdatedAt = at.Add(4 * time.Second) },
		"queued":                  func(s *proto.Session) { s.Queued = append(s.Queued, "x") },
		"queued_none":             func(s *proto.Session) { s.Queued = nil },
		"queued_empty":            func(s *proto.Session) { s.Queued = []string{""} },
		"suggestion":              func(s *proto.Session) { s.Suggestion = "" },
		"spawn_from":              func(s *proto.Session) { s.SpawnFrom = "todo_2@mac/parent" },
		"activity":                func(s *proto.Session) { s.Activity = "在跑测试" },
		"activity_none":           func(s *proto.Session) { s.Activity = "" },
		"activity_at":             func(s *proto.Session) { later := act.Add(3 * time.Second); s.ActivityAt = &later },
		"activity_nil":            func(s *proto.Session) { s.ActivityAt = nil },
		"activity_words":          func(s *proto.Session) { s.SetActivityParts("", "Send the group message") },
		"attention":               func(s *proto.Session) { s.AttentionReason = "等你\"确认\"" },
		"failure":                 func(s *proto.Session) { s.FailureReason = "" },
		"external_url":            func(s *proto.Session) { s.ExternalURL = "https://example.com/u" },
		"chat":                    func(s *proto.Session) { s.Chat = "oc_2" },
		"topic":                   func(s *proto.Session) { s.Topic = "om_9" },
		"dispatched":              func(s *proto.Session) { s.Dispatched = []string{"om_2", "om_3"} },
		"botmux_none":             func(s *proto.Session) { s.Chat, s.Dispatched = "", nil },
		"slot_id":                 func(s *proto.Session) { s.SlotID = "w1:t2" },
		"slot_index":              func(s *proto.Session) { s.SlotIndex = 0 },
		"pane_index":              func(s *proto.Session) { zero := 0; s.PaneIndex = &zero },
		"pane_none":               func(s *proto.Session) { s.PaneIndex = nil },
		"pane_same":               func(s *proto.Session) { one := 1; s.PaneIndex = &one },
		"compaction":              func(s *proto.Session) { s.Compaction = &proto.Compaction{State: "done", StartedAt: at} },
		"compact_at":              func(s *proto.Session) { s.Compaction = &proto.Compaction{State: "running", StartedAt: act} },
		"compact_none":            func(s *proto.Session) { s.Compaction = nil },
		"effort":                  func(s *proto.Session) { s.Effort = "low" },
		"model":                   func(s *proto.Session) { s.Model = "claude-opus-5" },        // #6334
		"permission_mode":         func(s *proto.Session) { s.PermissionMode = "plan" },        // #6334
		"off_launcher":            func(s *proto.Session) { s.OffLauncher = true },             // #11792
		"effort_alone":            func(s *proto.Session) { s.Efforts, s.Effort = nil, "max" }, // #6334
		"efforts":                 func(s *proto.Session) { s.Efforts = []string{"low", "medium", "high"} },
		"efforts_none":            func(s *proto.Session) { s.Efforts = nil },
		"source_kind":             func(s *proto.Session) { s.SourceKind = "claude" },
		"source_thread":           func(s *proto.Session) { s.SourceThreadID = "th2" },
		"source_inst":             func(s *proto.Session) { s.SourceInstanceID = "in2" },
		"read_only":               func(s *proto.Session) { s.ReadOnlyReason = "" },
		"caps":                    func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Send: true} },
		"caps_nil":                func(s *proto.Session) { s.Capabilities = nil },
		"caps_modes":              func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Modes: proto.CanModes(false)} },
		"caps_rewind":             func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Rewind: proto.CanModes(true)} },
		"caps_rewind_code":        func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{RewindCode: proto.CanModes(true)} },
		"caps_edit_in_place":      func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{EditInPlace: true} },
		"caps_model":              func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Model: proto.CanModes(false)} },
		"caps_close":              func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Close: proto.CanModes(true)} },
		"caps_rename":             func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Rename: proto.CanModes(true)} },
		"caps_supervision_policy": func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{SupervisionPolicy: true} },
		"attached":                func(s *proto.Session) { s.Attached = false },
		"codex_route":             func(s *proto.Session) { s.CodexRoute = "terminal" },
		"route_note":              func(s *proto.Session) { s.CodexRouteNote = "" },
		"background":              func(s *proto.Session) { s.Background = append(s.Background, proto.BackgroundTask{ID: "b2"}) },
		"background_daemon":       func(s *proto.Session) { s.Background[0].Daemon = true },
		"background_ended": func(s *proto.Session) {
			s.SetBackgroundEnded([]proto.BackgroundTask{{ID: "done", Status: "completed", EndedAt: &act}})
		},
		"bg_none":     func(s *proto.Session) { s.Background = nil },
		"loop":        func(s *proto.Session) { s.Loop = &proto.LoopInfo{NextAt: act} },
		"loop_none":   func(s *proto.Session) { s.Loop = nil },
		"goal_status": func(s *proto.Session) { s.Goal = &proto.GoalInfo{Status: "complete", Objective: "o", Reason: "r"} },
		"goal_reason": func(s *proto.Session) { s.Goal = &proto.GoalInfo{Status: "active", Objective: "o", Reason: "r\n2"} },
		"goal_none":   func(s *proto.Session) { s.Goal = nil },
		"plan_done": func(s *proto.Session) {
			s.Plan = &proto.PlanInfo{Done: 4, Total: 5, Current: "Reproducing the crash", At: at}
		},
		"plan_total": func(s *proto.Session) {
			s.Plan = &proto.PlanInfo{Done: 3, Total: 6, Current: "Reproducing the crash", At: at}
		},
		"plan_current": func(s *proto.Session) { s.Plan = &proto.PlanInfo{Done: 3, Total: 5, Current: "Fixing it", At: at} },
		"plan_items": func(s *proto.Session) {
			s.Plan = &proto.PlanInfo{Done: 3, Total: 5, Current: "Reproducing the crash", At: at, Items: []proto.PlanStep{{Text: "Fix", Status: proto.PlanStepFailed}}}
		},
		"plan_at_churn": func(s *proto.Session) {
			s.Plan = &proto.PlanInfo{Done: 3, Total: 5, Current: "Reproducing the crash", At: act}
		},
		"plan_none":    func(s *proto.Session) { s.Plan = nil },
		"subagent_run": func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "a1", UpdatedAt: at}} },
		"subagent_at": func(s *proto.Session) {
			s.Subagents = []proto.Subagent{{ID: "a1", Running: true, UpdatedAt: act.Add(9 * time.Second)}}
		},
		"subagent_new":       func(s *proto.Session) { s.Subagents = append(s.Subagents, proto.Subagent{ID: "a2"}) },
		"background_waiting": func(s *proto.Session) { s.BackgroundWaiting = !s.BackgroundWaiting },        // #6045
		"background_stalled": func(s *proto.Session) { s.BackgroundStalledSince = proto.UnixTime32Of(at) }, // #13744
		"foreground_stalled": func(s *proto.Session) { s.ForegroundStalledSince = proto.UnixTime32Of(at) },
		// a new call shows at once (#5602), not with the next 10 s of updated_at
		"subagent_step": func(s *proto.Session) {
			s.Subagents = []proto.Subagent{{ID: "a1", Running: true, UpdatedAt: at, Steps: 1, LastTool: &proto.WorkflowTool{ID: "toolu_1", Name: "Read"}}}
		},
		"port":       func(s *proto.Session) { s.Ports = []proto.Port{{Port: 3001, PID: 7, Title: "dev"}} },
		"port_pid":   func(s *proto.Session) { s.Ports = []proto.Port{{Port: 3000, PID: 8, Title: "dev"}} },
		"port_title": func(s *proto.Session) { s.Ports = []proto.Port{{Port: 3000, PID: 7, Title: "Vite"}} },
		"ports_none": func(s *proto.Session) { s.Ports = nil },
	}
	out := make(map[string]proto.Session, len(v))
	for name, f := range v {
		s := base
		s.Queued = append([]string(nil), base.Queued...)
		s.Background = append([]proto.BackgroundTask(nil), base.Background...)
		s.Subagents = append([]proto.Subagent(nil), base.Subagents...)
		f(&s)
		out[name] = s
	}
	return base, out
}

// The key changes exactly when the fmt one did: for every one-field change (and every no-op churn), alone and in a
// list of other sessions, both agree on changed / unchanged. It is also the same text, which keeps that easy to see.
func TestListKeyAgreesWithFmt(t *testing.T) {
	base, variants := listKeyVariants()
	others := listKeyFixture(6)
	in := func(s proto.Session) []proto.Session {
		return append(append(append([]proto.Session(nil), others[:3]...), s), others[3:]...)
	}
	for _, list := range [][]proto.Session{{base}, in(base), others, nil, {{}}} {
		if got, want := listKey(list), listKeyFmt(list); got != want {
			t.Fatalf("listKey differs from the fmt key:\n got %q\nwant %q", got, want)
		}
	}
	for name, v := range variants {
		for _, pair := range [][2][]proto.Session{{{base}, {v}}, {in(base), in(v)}} {
			was := listKeyFmt(pair[0]) != listKeyFmt(pair[1])
			now := listKey(pair[0]) != listKey(pair[1])
			if was != now {
				t.Errorf("%s: fmt key changed=%v, listKey changed=%v", name, was, now)
			}
		}
	}
	// The fixture covers both: changes the key must see and churn it must not.
	if listKeyFmt([]proto.Session{base}) == listKeyFmt([]proto.Session{variants["status"]}) ||
		listKeyFmt([]proto.Session{base}) != listKeyFmt([]proto.Session{variants["updated_churn"]}) {
		t.Fatal("fixture does not exercise both outcomes")
	}
}

// A workflow's progress and its agents' latest tool calls change the key (#5511: they are pushed as often as the
// workflow cache reads them); what rides along with them does not.
func TestListKeyWorkflowProgress(t *testing.T) {
	agents := func() []proto.WorkflowAgent {
		return []proto.WorkflowAgent{
			{ID: "a1", Status: "done", LatestTool: &proto.WorkflowTool{Name: "Read", Summary: "在读 a.go"}, Calls: 4, Tokens: 100, LastText: "done"},
			{ID: "a2", Status: "running", LatestTool: &proto.WorkflowTool{Name: "Bash", Summary: "在跑测试"}, Calls: 2, Tokens: 50},
			{ID: "a3", Status: "running"},
		}
	}
	base := proto.Workflow{TaskID: "w1", Status: proto.WorkflowRunning, Phase: "Review", AgentsStarted: 3, AgentsDone: 1, AgentsRunning: 2,
		Agents: agents()}
	key := func(runs ...proto.Workflow) string {
		return listKey([]proto.Session{{SessionID: "s1", Workflows: runs}})
	}
	want := key(base)
	for name, c := range map[string]struct {
		change  func(*proto.Workflow)
		changes bool
	}{
		"task_id":          {func(w *proto.Workflow) { w.TaskID = "w2" }, true},
		"status":           {func(w *proto.Workflow) { w.Status = proto.WorkflowCompleted }, true},
		"phase":            {func(w *proto.Workflow) { w.Phase = "Verify" }, true},
		"agents_done":      {func(w *proto.Workflow) { w.AgentsDone++ }, true},
		"agents_started":   {func(w *proto.Workflow) { w.AgentsStarted++ }, true},
		"agents_running":   {func(w *proto.Workflow) { w.AgentsRunning-- }, true},
		"agents_failed":    {func(w *proto.Workflow) { w.AgentsFailed++ }, true},
		"latest tool name": {func(w *proto.Workflow) { w.Agents[1].LatestTool = &proto.WorkflowTool{Name: "Grep"} }, true},
		"first tool call": {func(w *proto.Workflow) {
			w.Agents[2].LatestTool, w.Agents[2].Calls = &proto.WorkflowTool{Name: "Read"}, 1
		}, true},
		"same tool again":    {func(w *proto.Workflow) { w.Agents[1].Calls++ }, true},
		"retried agent":      {func(w *proto.Workflow) { w.Agents[2].ID = "a4" }, true}, // #2323: no count changes
		"timestamp":          {func(w *proto.Workflow) { w.UpdatedAt = time.Now() }, false},
		"tokens":             {func(w *proto.Workflow) { w.Agents[1].Tokens += 10; w.Tokens += 10 }, false},
		"last text":          {func(w *proto.Workflow) { w.Agents[1].LastText = "halfway" }, false},
		"tool summary alone": {func(w *proto.Workflow) { w.Agents[0].LatestTool = &proto.WorkflowTool{Name: "Read", Summary: "x"} }, false},
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			changed.Agents = agents()
			c.change(&changed)
			if got := key(changed) != want; got != c.changes {
				t.Fatalf("workflow %s: key changed = %v, want %v", name, got, c.changes)
			}
		})
	}
	if key() == want || key(base, base) == want {
		t.Fatal("adding or removing a workflow does not change the list key")
	}
}

// 40 sessions, half of them busy: what publish keys every second (grown to the last key's length, as publish does).
func BenchmarkListKey(b *testing.B) {
	list := listKeyFixture(40)
	size := len(listKey(list))
	b.ReportAllocs()
	for b.Loop() {
		_ = ListKey(list, size)
	}
}

func TestListKeyModelCapability(t *testing.T) {
	key := func(value *bool) string {
		return listKey([]proto.Session{{SessionID: "s1", Capabilities: &proto.SessionCapabilities{Model: value}}})
	}
	if key(proto.CanModes(true)) != key(proto.CanModes(true)) {
		t.Fatal("equal model capabilities differ")
	}
	if key(nil) == key(proto.CanModes(false)) || key(proto.CanModes(false)) == key(proto.CanModes(true)) {
		t.Fatal("model capability change was lost")
	}
}

func TestListKeyQueuedEffort(t *testing.T) {
	rows := []proto.Session{{SessionID: "s1", Status: proto.StatusIdle, Effort: "low"}}
	base := listKey(rows)
	rows[0].PendingEffort = new("high")
	pending := listKey(rows)
	rows[0].EffortChangeFailed = true
	failed := listKey(rows)
	if base == pending || pending == failed || failed != listKeyFmt(rows) {
		t.Fatal("the effort choice and its failure must each change the session list key")
	}
}

func TestListKeyModelFallbackPointerStable(t *testing.T) {
	t1 := time.Unix(1_700_000_000, 0).UTC()
	t2 := time.Unix(1_700_000_000, 0).UTC()
	t3 := time.Unix(1_700_000_600, 0).UTC()
	a := []proto.Session{{
		SessionID: "s1",
		ModelFallback: &proto.ModelRefusal{
			Subtype:           "fallback",
			OriginalModel:     "model-a",
			FallbackModel:     "model-b",
			RecoveryReset:     &t1,
			RecoveryExhausted: false,
			RecoveryTried:     "model-a → model-b",
		},
		ModelRestore: &proto.ModelRestore{State: proto.ModelRestoreNextStart, To: "model-a", At: t1},
	}}
	b := []proto.Session{{
		SessionID: "s1",
		ModelFallback: &proto.ModelRefusal{
			Subtype:           "fallback",
			OriginalModel:     "model-a",
			FallbackModel:     "model-b",
			RecoveryReset:     &t2,
			RecoveryExhausted: false,
			RecoveryTried:     "model-a → model-b",
		},
		ModelRestore: &proto.ModelRestore{State: proto.ModelRestoreNextStart, To: "model-a", At: t2},
	}}
	if listKey(a) != listKey(b) {
		t.Fatalf("distinct ModelFallback pointers with identical values produced different keys:\n%s\nvs\n%s", listKey(a), listKey(b))
	}
	b[0].ModelFallback.RecoveryReset = &t3
	if listKey(a) == listKey(b) {
		t.Fatal("changing ModelFallback.RecoveryReset did not change ListKey")
	}
}

// A native error probe can finish after the idle session is already on the
// hub. There may be no new transcript revision, timestamp, text or error code.
func TestListKeyLateTurnError(t *testing.T) {
	row := proto.Session{SessionID: "s1", Status: proto.StatusIdle, UpdatedAt: time.Unix(100, 0), Rev: 2}
	key := func() string { return ListKey([]proto.Session{row}, 0) }
	before := key()
	row.TurnError = "unexpected upstream response"
	failed := key()
	if failed == before || strings.Contains(failed, row.TurnError) || failed != key() {
		t.Fatal("a late error must publish once without keeping its text in the list key")
	}
	row.TurnErrorKind = proto.TurnErrorTransient
	typed := key()
	if typed == failed {
		t.Fatal("missed the error classification")
	}
	row.TurnErrorAfterWork = true
	worked := key()
	if worked == typed {
		t.Fatal("missed work before the failure")
	}
	row.TurnError = "unexpected response from the provider"
	if key() == worked {
		t.Fatal("missed a changed diagnosis")
	}
	row.TurnError, row.TurnErrorKind, row.TurnErrorAfterWork = "", "", false
	if key() != before {
		t.Fatal("clearing the error must restore the original list key")
	}
}

func TestListKeyContextInventory(t *testing.T) {
	bd := &proto.ContextBreakdown{Source: proto.ContextBreakdownEstimated, SystemAndRules: proto.Int(50)}
	rows := []proto.Session{{Hierarchy: &proto.SessionHierarchy{ContextBreakdown: bd}}}
	before := listKey(rows)
	bd.MCPServers = []proto.ContextMCPServer{{Name: "docs", LazyTools: 1}}
	after := listKey(rows)
	bd.RuleSources = []proto.ContextRuleSource{{Label: "AGENTS.md", EstimatedTokens: 20}}
	if before == after || after == listKey(rows) {
		t.Fatal("inventory changes must publish even at constant totals")
	}
}

func TestListKeyBotMark(t *testing.T) {
	row := proto.Session{SessionID: "s1", Status: proto.StatusDone, UpdatedAt: time.Unix(100, 0)}
	key := func() string { return ListKey([]proto.Session{row}, 0) }
	plain := key()

	row.SetBot(&proto.BotRef{ID: "b1", Name: "Helper", Home: true})
	home := key()
	if home == plain {
		t.Fatal("adding bot mark must change ListKey")
	}

	row.SetBot(&proto.BotRef{ID: "b1", Name: "Reviewer", Home: true})
	renamed := key()
	if renamed == home {
		t.Fatal("renaming bot must change ListKey")
	}

	row.SetBot(&proto.BotRef{ID: "b1", Name: "Reviewer", Home: false})
	side := key()
	if side == renamed {
		t.Fatal("changing bot home flag must change ListKey")
	}

	row.SetBot(&proto.BotRef{ID: "b2", Name: "Reviewer", Home: false})
	otherID := key()
	if otherID == side {
		t.Fatal("changing bot id must change ListKey")
	}

	row.SetBot(nil)
	if key() != plain {
		t.Fatal("clearing bot mark must restore the original ListKey")
	}
}

// parent_agent_id goes over the wire, and it or the aliases (#14395) changing alone changes the key.
func TestListKeyHierarchy(t *testing.T) {
	s := proto.Session{MachineID: "m", SessionID: "side", Title: "btw: why"}
	seen := map[string]bool{listKey([]proto.Session{s}): true}
	s.SetParentAgentID("main")
	b, err := s.MarshalJSON()
	var back proto.Session
	if err != nil || back.UnmarshalJSON(b) != nil || back.ParentAgentID() != "main" {
		t.Fatalf("parent_agent_id after a round trip = %q in %s: %v", back.ParentAgentID(), b, err)
	}
	for _, aliases := range [][]string{nil, {"agy-a"}, {"agy-b"}, {"agy-a", "agy-w1-p2"}} {
		s.SetAliases(aliases)
		if key := listKey([]proto.Session{s}); seen[key] || key != listKey([]proto.Session{s}) {
			t.Fatalf("aliases %v did not change the key, or do each time", aliases)
		}
		seen[listKey([]proto.Session{s})] = true
	}
	s.SetAliases(nil)
	if s.SetParentAgentID(""); s.Hierarchy != nil {
		t.Fatal("a hierarchy with nothing in it is kept")
	}
}
