//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/prompts"
)

func mainHandoffCheck(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

// assistant.main_handoff_skips_background leaves background rounds out; off by default, old nodes return every round.
func TestDirectionHandoffAsksToSkipTheBackgroundRounds(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	var asked []map[string]any
	f.answerNode(DeviceAssistantHandoff, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		asked = append(asked, p)
		return mainHandoff{Summary: "the plan so far"}, nil
	})
	h, _, err := directionHandoffHost{s}.ReadContext(t.Context(), "server", "conv1")
	mainHandoffCheck(t, err == nil && h == "the plan so far", "default handoff: %q %v", h, err)
	setSettings(t, s, func(v *Settings) { v.MainHandoffSkipsBackground = true })
	h, _, err = directionHandoffHost{s}.ReadContext(t.Context(), "server", "conv1")
	mainHandoffCheck(t, err == nil && h == "the plan so far", "skipping handoff: %q %v", h, err)
	mainHandoffCheck(t, len(asked) == 2, "handoff reads: %+v", asked)
	_, set := asked[0]["skip_background"]
	mainHandoffCheck(t, !set, "off by default, the handoff is asked as before: %+v", asked[0])
	mainHandoffCheck(t, asked[1]["skip_background"] == true && asked[1]["session_id"] == "conv1", "on, the handoff is asked to skip the background rounds: %+v", asked[1])
}

const mainHandoffKey = "assistant.main_handoff"

func leaveMainHandoff(ctx context.Context, s *Service, h mainHandoff) error {
	return s.store().PutSetting(ctx, mainHandoffKey, h)
}

// leftMainHandoff is what is stored for the next main conversation.
func leftMainHandoff(t *testing.T, s *Service) mainHandoff {
	return grouptest.Read[mainHandoff](t, s.store(), mainHandoffKey)
}

// mainchat keeps its own record of a handoff; a segment switch and a direction's replacement read the root's. Both are
// stored and answered by nodes under the same fields: one that only the other has would be dropped on the way through.
func TestMainHandoffRecordsShareTheirFields(t *testing.T) {
	at := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	h := mainHandoff{From: "old", MachineID: "server", Until: at, For: "f", FromEngine: "codex", NativeSessionID: "n", TranscriptPath: "/t",
		FromLauncher: "l", FromModel: "m", Summary: "s", SummarySource: "x", SummaryFallback: "b", OpenTodos: "o", WorkflowProtocols: "w", Partial: true, HistoryMissing: true,
		Older: []prompts.EngineHandoffTranscript{{Engine: "claude", Session: "e", Path: "/e"}},
		Pick:  &models.ModelPick{MachineID: "server", Launcher: "claude", Model: "p", At: at}}
	mustDo(t, json.Unmarshal([]byte(`{"recent":[{"role":"user","text":"hi"}]}`), &h))
	for i, v := 0, reflect.ValueOf(h); i < v.NumField(); i++ {
		mainHandoffCheck(t, !v.Field(i).IsZero(), "fill %s here and in mainchat's record", v.Type().Field(i).Name)
	}
	s := newTestService(t, newFakeHub().withMachine())
	mustDo(t, leaveMainHandoff(t.Context(), s, h))
	sess, err := s.mainConversation().Start(t.Context(), StartParams{Launcher: "claude"}) // empty: the handoff waits in it
	mustDo(t, err)
	h.For, h.Pick = sess.SessionID, nil
	var raw json.RawMessage
	_, err = s.store().Setting(t.Context(), mainHandoffKey, &raw)
	mainHandoffCheck(t, err == nil && string(raw) == string(mustJSON(h)), "stored %s (%v)\nwant   %s", raw, err, mustJSON(h))
}

func TestSupersededMainStartKeepsTheNewerSelection(t *testing.T) {
	ctx, f := t.Context(), newFakeHub().withMachine()
	s := newTestService(t, f)
	idleRotationFixture(t, s, f, time.Now().UTC())
	task, err := s.newTodo(ctx, "Review the draft", "", "conv1", "", true)
	mustDo(t, err)
	_, _, err = s.mainConversation().Renew(ctx, true, "conv1")
	mustDo(t, err)
	before := leftMainHandoff(t, s)
	f.mu.Lock()
	f.beforeAssistantSend = func() { setSettings(t, s, func(v *Settings) { v.Main, v.MainMachineID = "chosen", "server" }) }
	f.mu.Unlock()
	_, err = s.mainConversation().Start(ctx, StartParams{Text: "Continue"})
	mustDo(t, err)
	mainHandoffCheck(t, s.settings(ctx).Main == "chosen", "the start overwrote the selection: %q", s.settings(ctx).Main)
	mainHandoffCheck(t, before.From == "conv1" && reflect.DeepEqual(leftMainHandoff(t, s), before), "the start consumed the handoff: %+v", leftMainHandoff(t, s))
	mainHandoffCheck(t, todoNow(s, task.ID).Origin == "conv1", "the start took the task: %q", todoNow(s, task.ID).Origin)
}
