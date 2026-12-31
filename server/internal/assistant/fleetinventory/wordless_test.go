package fleetinventory_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// fill gives every string that v holds a value which names its place, and everything else a value that is not its zero one.
func fill(v reflect.Value, place string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("<" + place + ">")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(7)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), place)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), place)
	case reflect.Map:
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(key, place)
		fill(value, place)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, value)
	case reflect.Struct:
		if at, ok := v.Addr().Interface().(*time.Time); ok {
			*at = time.Unix(1_700_000_000, 0).UTC()
			return
		}
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				fill(v.Field(i), strings.TrimPrefix(place+"."+f.Name, "."))
			}
		}
	}
}

// texts are the places of the strings that v holds, as fill has named them, and states what v holds besides, each with its place.
func texts(v reflect.Value, place string, found map[string]bool, states map[string]string) {
	switch v.Kind() {
	case reflect.String:
		if v.String() != "" {
			found[place] = true
		}
	case reflect.Pointer:
		if states[place] = fmt.Sprint(!v.IsNil()); !v.IsNil() {
			texts(v.Elem(), place, found, states)
		}
	case reflect.Slice:
		states[place] = fmt.Sprint(v.Len())
		for i := range v.Len() {
			texts(v.Index(i), place, found, states)
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			texts(v.MapIndex(key), place, found, states)
		}
	case reflect.Struct:
		if at, ok := v.Interface().(time.Time); ok {
			states[place] = at.String()
			return
		}
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				texts(v.Field(i), strings.TrimPrefix(place+"."+f.Name, "."), found, states)
			}
		}
	default:
		states[place] = fmt.Sprint(v.Interface())
	}
}

// What is kept of the words of a row that nobody is given: which session it is and whose, where it works, what runs it, and codes. A new field
// that holds words fails here until it is told apart: it is either emptied (wordless) or listed as one that says nothing of the chat. What is
// no word stays, as how the session stands goes by it, but for the parts that are named after the words they came with.
func TestARowWithoutItsWords(t *testing.T) {
	told := strings.Fields(`
		Manager MachineID SessionID SourceKind SourceThreadID SourceInstanceID ParentThreadID ParentSessionID RootSessionID ReadOnlyReason
		Cwd WorkspaceCwd RepoRoot Worktree Status State Agent AgentLabel AgentSurface Space Host Origin OriginRef OpenedBy SpawnFrom AlsoOpenIn
		PaneID TabID WorkspaceID SpaceKind SpaceID ParentSpaceID SlotID CodexRoute SpaceRole TitleSource
		Launcher Model RequestedModel PermissionMode Effort PendingEffort Efforts ServiceTier ServiceTiers.ID ServiceTiers.Name ServiceTiers.Description
		ModelPick.Launcher ModelPick.Model ModelPick.Effort ModelPick.Runtime ModelPick.Channel
		SessionPending.PendingPermissionMode SessionPending.PendingSwitch.Launcher SessionPending.PendingSwitch.Model SessionPending.PendingSwitch.Effort
		SessionPending.PendingSwitch.Agent SessionPending.PendingModel.Model SessionPending.PendingModel.Effort SessionPending.PendingModel.Error
		ModelFallback.Subtype ModelFallback.OriginalModel ModelFallback.FallbackModel ModelFallback.Category ModelFallback.Scope ModelFallback.RecoveryTried
		ModelRestore.State ModelRestore.To TurnError TurnErrorKind TurnErrorCode StartError StartErrorCode
		Capabilities.StopCause Capabilities.RestartInputHash Capabilities.PermissionModes Capabilities.QueueRevision Capabilities.QueueWithdraw.ClientMsgID
		Capabilities.Takeover.Reason Capabilities.ClaudeTakeover.Reason NativeArchive.State Compaction.State
		Todo.ID Todo.Title Undelivered.ID Undelivered.State Undelivered.Error Undelivered.Computer Undelivered.Reason Undelivered.BlockedBy Undelivered.Blocker
		Background.ID Background.Kind Background.RunID Background.Status
		Subagents.ID Subagents.SessionID Subagents.ToolUseID Subagents.ParentID Subagents.Model
		Workflows.TaskID Workflows.RunID Workflows.Status Workflows.ToolUseID
		Loop.Kind Loop.Cron Goal.Status
		Work.Phase Work.On Work.Closeout.Status Work.CloseoutAsk Work.InteractionID Work.By
		Hierarchy.QuotaScope Hierarchy.RuntimeReadTurn Hierarchy.ParentAgentID Hierarchy.CreationID Hierarchy.AskingParentSessionID Hierarchy.FoldedUnder
		Hierarchy.FoldedUnderMachineID Hierarchy.FoldedAs Hierarchy.FoldedSide Hierarchy.ParentMachineID Hierarchy.A2ATaskID Hierarchy.SubagentOrigin
		Hierarchy.CompletedTodo.ID Hierarchy.CompletedTodo.Title Hierarchy.EngineHistory.SessionID Hierarchy.EngineHistory.Agent Hierarchy.Aliases
		Hierarchy.BackgroundEnded.ID Hierarchy.BackgroundEnded.Kind Hierarchy.BackgroundEnded.RunID Hierarchy.BackgroundEnded.Status
		Hierarchy.CurrentCwd Hierarchy.CurrentWorktree Hierarchy.ExecutionMachineID Hierarchy.ReportedModels Hierarchy.PromptCache.Ttl Hierarchy.TopicSummary.Freshness
		Hierarchy.WithdrawnQueuedIDs Hierarchy.BotmuxExternalTriggerReason Hierarchy.Routes.Kind Hierarchy.Routes.ID Hierarchy.RouteLease.Epoch
		Hierarchy.RouteLease.Holder.Kind Hierarchy.RouteLease.Holder.ID Hierarchy.RouteLease.Pinned.Kind Hierarchy.RouteLease.Pinned.ID
		Hierarchy.ArchiveSource.Kind Hierarchy.ArchiveSource.Action Hierarchy.ArchiveSource.Client Hierarchy.ArchiveSource.Device Hierarchy.ArchiveSource.Tool
		Hierarchy.ArchiveSource.Extension Hierarchy.ArchiveSource.SessionID Hierarchy.ArchiveSource.TodoID Hierarchy.View.Phase Hierarchy.View.Reason.Code
		Hierarchy.View.Reason.Kind`)
	words := strings.Fields(`Dispatched Channels Tags Ports Plan.Items Work.Link Work.Artifacts Work.CI.Number Work.CI.Polls Work.CI.SourceErrors Work.CI.ObservedAt Work.Questions Workflows.Phases Workflows.PhaseStats Workflows.Agents
		Subagents.LastTool Work.Closeout.Did Work.Closeout.Checked Hierarchy.ContextBreakdown Undelivered.BackgroundTasks
		Hierarchy.View.Reason.Question Hierarchy.View.Reason.Args`)
	var row proto.Session
	fill(reflect.ValueOf(&row).Elem(), "")
	row.Archived, row.SourceKind, row.SourceInstanceID, row.Assistant, row.Hierarchy.Bot = true, proto.SourceRuntime, proto.EngineOrca, false, nil
	row.SessionID, row.Cwd = "row", "/bots/helper"
	before := fmt.Sprintf("%#v %#v", row, *row.Hierarchy)
	parts := func(s proto.Session) (map[string]bool, map[string]string) {
		found, states := map[string]bool{}, map[string]string{}
		texts(reflect.ValueOf(s), "", found, states)
		return found, states
	}
	_, stood := parts(row)
	bare := fleetinventory.TaskRow(ruledFolders{folder: "/bots/helper"}, "studio", row)
	found, stands := parts(bare)
	if bare.Work.Wait != "…" || bare.Work.CI == nil || bare.Work.Agent == nil {
		t.Errorf("that it waits for something, and until when, is how it stands: %+v", bare.Work)
	}
	for place := range found {
		if !slices.Contains(told, place) && place != "Work.Wait" {
			t.Errorf("%s is told", place)
		}
	}
	for place, value := range stood {
		if now := stands[place]; now != value && !slices.ContainsFunc(words, func(of string) bool { return place == of || strings.HasPrefix(place, of+".") }) {
			t.Errorf("%s was %q and is %q", place, value, now)
		}
	}
	if after := fmt.Sprintf("%#v %#v", row, *row.Hierarchy); after != before {
		t.Error("the row itself has changed")
	}
	if bare.StartError != "<StartErrorCode>" || bare.TurnError != "<TurnErrorCode>" {
		t.Errorf("its errors: %q, %q", bare.StartError, bare.TurnError)
	}
}

// The rows of several computers go each by the rules of its own.
func TestRowsOfTasksOnSeveralComputers(t *testing.T) {
	there := archivedRow("row", "/bots/helper")
	there.MachineID = "laptop"
	rows := fleetinventory.NewTaskVisibility(ruledFolders{folder: "/bots/helper"}, nil, nil).Rows([]proto.Session{archivedRow("row", "/bots/helper"), there, archivedRow("site", "/work/site")})
	if len(rows) != 3 || rows[0].Title != "" || rows[1].Title != "SECRET" || rows[2].Title != "SECRET" {
		t.Errorf("%+v", rows)
	}
}
