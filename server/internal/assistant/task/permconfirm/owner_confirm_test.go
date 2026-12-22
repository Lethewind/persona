package permconfirm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// unverifiedRow is a plan row on a resolved target whose launcher's agent is unproven: a shell wrapper of Claude Code
// on a herdr computer, asked to start with Full access.
func unverifiedRow() assistantwire.TaskPermissionPreview {
	return assistantwire.TaskPermissionPreview{
		Requested: proto.ModeBypass, Source: "launcher", Reason: "unverified", UnverifiedCause: permconfirm.CauseAgentUnknown, AllowedModes: []string{},
		Machine: "mac", Launcher: "cc-wrap", Agent: "claude", Host: proto.EngineHerdr, Workspace: "/Users/me", Revision: "rev-1",
	}
}

func TestOwnerConfirmsAnUnverifiedRowOnTheReview(t *testing.T) {
	fresh := []assistantwire.TaskPermissionPreview{unverifiedRow()}
	if err := permconfirm.CheckConfirmedReview(fresh, fresh, 0, 1, false); err == nil {
		t.Fatal("an unverified row started without the owner's confirmation")
	}
	confirmed := permconfirm.MarkOwnerConfirmed(fresh, []int{0, 7})
	if confirmed[0].Source != permconfirm.OwnerConfirmedSource || fresh[0].Source != "launcher" {
		t.Fatalf("marked %q, submitted left %q", confirmed[0].Source, fresh[0].Source)
	}
	if err := permconfirm.CheckConfirmedReview(confirmed, fresh, 0, 1, false); err != nil {
		t.Fatalf("the owner's confirmation of the row they saw was refused: %v", err)
	}

	stale := unverifiedRow()
	stale.Revision = "rev-0"
	if err := permconfirm.CheckConfirmedReview(permconfirm.MarkOwnerConfirmed([]assistantwire.TaskPermissionPreview{stale}, []int{0}), fresh, 0, 1, false); err == nil {
		t.Fatal("a confirmation of an earlier preview was accepted")
	}
	unresolved := unverifiedRow()
	unresolved.Agent, unresolved.Host = "", ""
	if permconfirm.OwnerConfirmable(unresolved) {
		t.Fatal("a row whose target did not resolve is confirmable")
	}
	rows := []assistantwire.TaskPermissionPreview{unresolved}
	if err := permconfirm.CheckConfirmedReview(permconfirm.MarkOwnerConfirmed(rows, []int{0}), rows, 0, 1, false); err == nil {
		t.Fatal("an unresolved row started on the owner's confirmation")
	}
	// A client from before owner_confirmable sends the preview back without it: the ready rows still start.
	ready := unverifiedRow()
	ready.Reason, ready.Effective, ready.AllowedModes, ready.Agent = "", proto.ModeBypass, []string{proto.ModeBypass}, "codex"
	offered := unverifiedRow()
	offered.OwnerConfirmable = true
	if err := permconfirm.CheckConfirmedReview([]assistantwire.TaskPermissionPreview{ready, unverifiedRow()},
		[]assistantwire.TaskPermissionPreview{ready, offered}, 1, 1, true); err != nil {
		t.Fatalf("an older client's start of the ready row was refused: %v", err)
	}
	unsupported := unverifiedRow()
	unsupported.Reason = "unsupported"
	if got := permconfirm.MarkOwnerConfirmed([]assistantwire.TaskPermissionPreview{unsupported}, []int{0}); got[0].Source == permconfirm.OwnerConfirmedSource {
		t.Fatal("a row blocked for another reason was marked as confirmed")
	}
}

// A resolved target whose launcher's agent nothing proves previews as unverified at the mode the task asks for, so
// the owner may confirm it without editing the task first; a read-only task's row is not offered, a task with no
// permission intent stays on the agent's own default, and a mode above a workspace-capped task's ceiling reads
// unsupported, as on the verified path, so no confirmation can start it there.
func TestUnprovenAgentRowNamesTheTasksMode(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{LegacyLauncher: "cc-wrap", Preset: "dev", LegacyMode: proto.ModeBypass}
	wrapper := models.StartAgent{Agent: "claude", Source: "zshrc"} // no Snapshot: what the launcher runs is unproven
	preview := func(readonly bool, taskPerm, taskCap string, managed bool) assistantwire.TaskPermissionPreview {
		p := assistantwire.TaskPermissionPreview{Source: "device", Reason: "unverified", AllowedModes: []string{}, Workspace: "/Users/me"}
		permconfirm.FillTarget(&p, "mac", proto.EngineHerdr, r, wrapper)
		permconfirm.EvaluateResolvedPermission(&p, "mac", proto.EngineHerdr, r, wrapper, readonly, false, false, taskPerm, taskCap, "", "", "", "", nil,
			func() string { return proto.ModeDefault }, func() bool { return managed })
		return p
	}
	if p := preview(false, proto.ModeBypass, "", false); p.Reason != "unverified" || p.Requested != proto.ModeBypass || p.Effective != "" ||
		len(p.AllowedModes) != 0 || !permconfirm.OwnerConfirmable(p) {
		t.Fatalf("the unproven wrapper's row = %+v, want unverified at %s and confirmable", p, proto.ModeBypass)
	}
	if p := preview(true, proto.ModePlan, "", false); p.Reason != "unverified" || permconfirm.OwnerConfirmable(p) {
		t.Fatalf("a read-only task's row = %+v, want unverified and not confirmable", p)
	}
	if p := preview(false, "", "", true); p.Reason != "" || p.Source != "native" || permconfirm.OwnerConfirmable(p) {
		t.Fatalf("a task with no permission intent = %+v, want the agent's own default", p)
	}
	if p := preview(false, proto.ModeBypass, "workspace", false); p.Reason != "unsupported" || p.Requested != proto.ModeBypass ||
		permconfirm.OwnerConfirmable(p) {
		t.Fatalf("a workspace-capped task asking for Full access = %+v, want unsupported and not confirmable", p)
	}
	if p := preview(false, "acceptEdits", "workspace", false); p.Reason != "unverified" || !permconfirm.OwnerConfirmable(p) {
		t.Fatalf("a workspace-capped task asking for a mode under its ceiling = %+v, want unverified and confirmable", p)
	}

	// Rows no start would take are not offered either: a mode the launcher's agent does not take, and any mode of a
	// continuation bound to an execution grant, whose start needs a proven agent.
	cursorWrap := models.StartAgent{Agent: "cursor", Source: "zshrc"}
	if models.PermissionModeSupported("cursor", 0, "auto") {
		t.Fatal("the fixture needs a mode the cursor agent does not take")
	}
	p := assistantwire.TaskPermissionPreview{Source: "device", Reason: "unverified", AllowedModes: []string{}, Workspace: "/Users/me"}
	permconfirm.FillTarget(&p, "mac", proto.EngineHerdr, r, cursorWrap)
	permconfirm.EvaluateResolvedPermission(&p, "mac", proto.EngineHerdr, r, cursorWrap, false, false, false, "auto", "", "", "", "", "", nil,
		func() string { return proto.ModeDefault }, func() bool { return false })
	if p.Reason != "unsupported" || permconfirm.OwnerConfirmable(p) {
		t.Fatalf("a cursor wrapper asking for auto = %+v, want unsupported and not confirmable", p)
	}
	p = assistantwire.TaskPermissionPreview{Source: "device", Reason: "unverified", AllowedModes: []string{}, Workspace: "/Users/me"}
	permconfirm.FillTarget(&p, "mac", proto.EngineHerdr, r, wrapper)
	permconfirm.EvaluateResolvedPermission(&p, "mac", proto.EngineHerdr, r, wrapper, false, false, false, proto.ModeBypass, "", "dec_1", "owner", "", "", nil,
		func() string { return proto.ModeDefault }, func() bool { return false })
	if p.Reason != "unsupported" || permconfirm.OwnerConfirmable(p) {
		t.Fatalf("a continuation bound to an execution grant = %+v, want unsupported and not confirmable", p)
	}
}

// The review says why each unverified row is blocked, and only a row blocked because its launcher's agent is unproven
// is offered for the owner's confirmation; a client that drops the cause when it sends the preview back still starts.
func TestReviewNamesWhyARowIsUnverified(t *testing.T) {
	offline := permconfirm.Unverified(assistantwire.TaskPermissionPreview{Machine: "mac", AllowedModes: []string{}, Revision: "rev-2"}, permconfirm.CauseComputerOffline)
	hostMoved := unverifiedRow() // resolved, but blocked by a review step that named no cause (a backend host that moved)
	hostMoved.UnverifiedCause, hostMoved.Revision = "", "rev-3"
	ready := assistantwire.TaskPermissionPreview{Requested: proto.ModeBypass, Effective: proto.ModeBypass, AllowedModes: []string{proto.ModeBypass}, UnverifiedCause: permconfirm.CauseTargetUnresolved, Revision: "rev-4"}
	rows := []assistantwire.TaskPermissionPreview{unverifiedRow(), offline, hostMoved, ready}
	rev, err := permconfirm.BuildPlanReview(rows, nil, nil, false,
		func(assistantwire.TaskPermissionPreview) bool { return false }, func(assistantwire.TaskPermissionPreview) bool { return false },
		func(_ int, p assistantwire.TaskPermissionPreview) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			return p, nil, nil
		},
		func(assistantwire.TaskPermissionPreview) []string { return nil }, func(assistantwire.TaskPermissionPreview) string { return "" },
		func(assistantwire.TaskPermissionPreview) string { return "" }, func(assistantwire.TaskPermissionPreview) string { return "" },
		func(int, []int, []int) (map[int]bool, map[int]bool, error) {
			return map[int]bool{}, map[int]bool{}, nil
		},
		func(err error) error { return err })
	if err != nil {
		t.Fatal(err)
	}
	got := rev.Review().Permissions
	want := []struct {
		cause       string
		confirmable bool
	}{{permconfirm.CauseAgentUnknown, true}, {permconfirm.CauseComputerOffline, false}, {permconfirm.CauseTargetUnresolved, false}, {"", false}}
	for i, w := range want {
		if got[i].UnverifiedCause != w.cause || got[i].OwnerConfirmable != w.confirmable {
			t.Fatalf("row %d = cause %q, confirmable %v; want %q, %v", i, got[i].UnverifiedCause, got[i].OwnerConfirmable, w.cause, w.confirmable)
		}
	}
	echoed := slices.Clone(got) // an app from before unverified_cause sends the rows back without it
	for i := range echoed {
		echoed[i].UnverifiedCause = ""
	}
	if err := permconfirm.CheckConfirmedReview(permconfirm.MarkOwnerConfirmed(echoed, []int{0}), got, 1, 3, true); err != nil {
		t.Fatalf("the owner's confirmation from an app that drops the cause was refused: %v", err)
	}
}

func TestHandleStartMarksTheRowsTheOwnerConfirmed(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"permissions": []assistantwire.TaskPermissionPreview{unverifiedRow()}, "confirm_unverified": []int{0}})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/permission-start", strings.NewReader(string(body)))
	var got []assistantwire.TaskPermissionPreview
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return true }, func(ctx context.Context) context.Context { return ctx },
		func(*http.Request) i18n.Lang { return i18n.Lang("en") },
		func(_ context.Context, _ string, _ []struct{}, _ bool, _, _ []int, perms []assistantwire.TaskPermissionPreview, _ bool) (any, error) {
			got = perms
			return map[string]bool{"ok": true}, nil
		}, func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadRequest)
		})
	if w.Code != http.StatusOK || len(got) != 1 || got[0].Source != permconfirm.OwnerConfirmedSource {
		t.Fatalf("start = %d, permissions %+v", w.Code, got)
	}
}

func TestOwnerConfirmedRowStartsAtItsRequestedModeOnTheSameTarget(t *testing.T) {
	type task struct {
		deferred bool
		kept     *assistantwire.TaskPermissionPreview
	}
	tasks := []task{{}, {}}
	rev, err := permconfirm.BuildPlanReview(tasks, nil, nil, false,
		func(task) bool { return false }, func(tk task) bool { return tk.deferred },
		func(int, task) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			return unverifiedRow(), nil, nil
		},
		func(task) []string { return nil }, func(task) string { return "" }, func(task) string { return "" }, func(task) string { return "" },
		func(int, []int, []int) (map[int]bool, map[int]bool, error) {
			return map[int]bool{}, map[int]bool{}, nil
		},
		func(err error) error { return err })
	if err != nil {
		t.Fatal(err)
	}
	if p := rev.Review().Permissions[0]; !p.OwnerConfirmable {
		t.Fatalf("the review does not offer the owner's confirmation: %+v", p)
	}
	submitted := permconfirm.MarkOwnerConfirmed(rev.Review().Permissions, []int{0})
	excluded := map[int]bool{}
	err = permconfirm.ConfirmPlanTasks(t.Context(), submitted, rev, true, false, tasks,
		func(tk *task) bool { return tk.deferred }, func(*task) bool { return false }, nil,
		func(i int) { excluded[i] = true }, func(tk *task, d bool) { tk.deferred = d },
		func(int, *task, assistantwire.RolePipelineStage) {},
		func(tk *task, fresh assistantwire.TaskPermissionPreview) { tk.kept = &fresh })
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if !tasks[1].deferred || !excluded[1] || tasks[1].kept != nil {
		t.Fatalf("the row the owner did not confirm was not deferred: %+v", tasks[1])
	}
	kept := tasks[0].kept
	if tasks[0].deferred || kept == nil || kept.Effective != proto.ModeBypass || kept.Source != permconfirm.OwnerConfirmedSource ||
		kept.Reason != "unverified" || len(kept.AllowedModes) != 1 || kept.AllowedModes[0] != proto.ModeBypass {
		t.Fatalf("kept confirmation = %+v (deferred %v)", kept, tasks[0].deferred)
	}

	mode := proto.ModeBypass
	if err := permconfirm.CheckStartPreconditions(false, kept, mode, &mode); err != nil {
		t.Fatalf("preconditions refused the owner's confirmation: %v", err)
	}
	r := assistantwire.ResolvedLaunchWire{LegacyLauncher: "cc-wrap", LegacyMode: mode}
	wrapper := models.StartAgent{Agent: "claude", Source: "zshrc"} // no Snapshot: what the launcher runs is unproven
	if err := permconfirm.ValidateTaskPermissionStart(kept, false, mode, "", "mac", proto.EngineHerdr, "/Users/me", "", r, wrapper); err != nil {
		t.Fatalf("the start refused the owner's confirmation: %v", err)
	}
	moved := assistantwire.ResolvedLaunchWire{LegacyLauncher: "other-wrap", LegacyMode: mode}
	if err := permconfirm.ValidateTaskPermissionStart(kept, false, mode, "", "mac", proto.EngineHerdr, "/Users/me", "", moved, wrapper); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("a changed target started on the owner's confirmation: %v", err)
	}
	plain := unverifiedRow()
	plain.Effective, plain.AllowedModes = mode, []string{mode}
	if err := permconfirm.ValidateTaskPermissionStart(&plain, false, mode, "", "mac", proto.EngineHerdr, "/Users/me", "", r, wrapper); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("an unverified row without the owner's confirmation started: %v", err)
	}
}
