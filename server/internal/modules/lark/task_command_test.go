package lark

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
)

func TestTaskCommandDoesNotRequireATopicGroupOrChangeOrdinaryNew(t *testing.T) {
	s := newTestService(t, newFakeHub())
	for _, words := range []string{"/new --task Research a topic", "/new --task\nPlan a trip"} {
		handled, rest := s.chat().botCommand(context.Background(), FeishuFeatures{Main: true}, "om_example", words, "", "")
		if handled || strings.Contains(rest, "--task") || s.layer.Route("", "").Kind != targetMain {
			t.Fatalf("task command changed the intake or required a group: handled=%v rest=%q target=%+v", handled, rest, s.layer.Route("", ""))
		}
	}
	if handled, rest := s.chat().botCommand(context.Background(), FeishuFeatures{Main: true}, "om_example", "/new ordinary chat", "", ""); handled || rest != "ordinary chat" || s.layer.Route("", "").Kind != targetPersona {
		t.Fatal("ordinary /new lost its established behavior")
	}
}

func TestTaskCommandRequiresItsOwnFirstInstruction(t *testing.T) {
	s := newTestService(t, newFakeHub())
	if handled, _ := s.chat().botCommand(context.Background(), FeishuFeatures{Main: true}, "om_example", "/new --task", "", ""); !handled {
		t.Fatal("an empty task started a conversation")
	}
}

func TestTaskCommandInOldCardDoesNotImportItsQuote(t *testing.T) {
	f := newFakeHub()
	s := newTestService(t, f)
	s.layer.RememberThread("om_old_card", botTarget{Kind: targetPersona, MachineID: "server", SessionID: "old-task"}, "Old task")
	var event botcard.MessageEvent
	event.Message.MessageID, event.Message.ChatID, event.Message.ChatType = "om_new_request", "oc_example", "p2p"
	event.Message.RootID, event.Message.ParentID = "om_old_card", "om_old_card"
	event.Message.MessageType, event.Message.Content = "text", `{"text":"/new --task Plan a trip"}`
	s.chat().feishuMessage(event, FeishuStatus{Features: FeishuFeatures{Main: true}}, "")
	runs := s.ch().started
	if len(runs) != 1 || !runs[0].t.Task || runs[0].t.SessionID != "" || runs[0].t.TaskText != "Plan a trip" || len(f.appParams(AppFeishu, FeishuMessages)) != 0 {
		t.Fatalf("new task inherited an older card: runs=%+v reads=%+v", runs, f.appParams(AppFeishu, FeishuMessages))
	}
}

func TestBareTaskCommandSurvivesLayerReloadAndKeepsOldRepliesSeparate(t *testing.T) {
	s := newTestService(t, newFakeHub())
	s.layer.RememberThread("om_old_card", botTarget{Kind: targetPersona, MachineID: "server", SessionID: "old-task"}, "Old task")
	if handled, _ := s.chat().botCommand(context.Background(), FeishuFeatures{Main: true}, "om_new", "/new --task", "", ""); !handled {
		t.Fatal("bare task command was not handled")
	}
	s.layer = New(s)
	if got := s.layer.Route("", ""); !got.Task || got.SessionID != "" {
		t.Fatalf("new task intent did not survive reload: %+v", got)
	}
	if old := s.layer.Route("om_old_card", "om_old_card"); old.Task || old.SessionID != "old-task" || !s.layer.Route("", "").Task {
		t.Fatalf("an old card reply consumed the new task intent: %+v", old)
	}
}

func TestTaskTopicCannotFallBackToMain(t *testing.T) {
	s := newTestService(t, newFakeHub())
	s.ch().routes = []botTarget{{Kind: targetPersona, MachineID: "server", SessionID: "unavailable-task"}}
	s.ch().resolve = func(target botTarget) (resolvedTarget, error) {
		if target.Kind == targetMain {
			return resolvedTarget{}, nil
		}
		return resolvedTarget{}, errors.New("task unavailable")
	}
	if routes, err := s.chat().threadRoutes(context.Background(), "task-a", FeishuFeatures{Main: true}, true); err == nil || len(routes) != 0 {
		t.Fatalf("isolated task fell back to main: %+v %v", routes, err)
	}
}
