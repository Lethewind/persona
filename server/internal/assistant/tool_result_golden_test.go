//go:build !assistant_shard || assistant_tools_prompts

package assistant

// Golden tests for the text a tool answers the model with (docs/assistant/prompts.md, "Tool results"): each tool's
// main outcomes and refusals, whole, compared byte for byte with testdata/prompts/tool_results/<tool>.golden. The
// model reads this text like a prompt, so it is locked here once; behaviour tests assert what the tool did (the
// task's state, the cards and pushes that went out, whether it was refused) and leave the wording to these files.
// After changing a tool's answer on purpose, regenerate with
//
//	UPDATE_GOLDEN=1 go test ./internal/assistant -run Golden
//
// and read the diff before committing it. All inputs are placeholders.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

// toolResults collects one tool's answers, one section per outcome, for its golden file.
type toolResults struct {
	t        *testing.T
	tool     string
	planned  int
	sections []string
	names    map[string]bool
}

func newToolResults(t *testing.T, tool string) *toolResults {
	return &toolResults{t: t, tool: tool, names: map[string]bool{}}
}

var (
	toolResultTodoID = regexp.MustCompile(`\btodo_[0-9a-f]{6,}\b`)
	toolResultTime   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2} [A-Z][a-z]{2} \d{2}:\d{2}\b`) // toolTimeLayout
)

// add records outcome name's answer, or, when err is set, its refusal: the error text the model gets as an error
// result, marked [error] in the heading. Ids and clock times are replaced with placeholders: they differ on every run.
func (r *toolResults) add(name, res string, err error) {
	r.t.Helper()
	if r.names[name] {
		r.t.Fatalf("%s: outcome %q twice", r.tool, name)
	}
	r.names[name] = true
	heading, text := "## "+name, res
	if err != nil {
		heading, text = heading+" [error]", err.Error()
	}
	text = toolResultTodoID.ReplaceAllString(text, "todo_<id>")
	text = toolResultTime.ReplaceAllString(text, "<time>")
	r.sections = append(r.sections, heading+"\n"+text+"\n")
}

// run runs one outcome in its own subtest, so each has its own service and cleanup.
func (r *toolResults) run(name string, f func(t *testing.T) (string, error)) {
	r.t.Helper()
	r.planned++
	r.t.Run(name, func(t *testing.T) {
		res, err := f(t)
		r.add(name, res, err)
	})
}

// check compares every outcome with the tool's golden file once all of them ran; a narrower -run leaves the file
// alone.
func (r *toolResults) check() {
	r.t.Helper()
	if r.t.Failed() {
		return
	}
	if len(r.sections) != r.planned {
		r.t.Logf("%s: %d of %d outcomes ran; the golden is compared only when all do", r.tool, len(r.sections), r.planned)
		return
	}
	golden(r.t, "tool_results/"+r.tool, strings.Join(r.sections, "\n"))
}

// task_review's answers to a decision for the owner (needs_user, or a rework past its rounds that becomes one): how
// it reached the owner (a Lark card, a push, held for the briefing, the main conversation told) and when a default is
// taken; and its refusals of a decision.
func TestGoldenTaskReviewResults(t *testing.T) {
	needsLarkLayer(t)
	r := newToolResults(t, "task_review")
	rollout := func() map[string]any {
		return map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "reason": "先灰度还是直接全量", "recommend": "先灰度 10%"}
	}
	r.run("needs_user, a Lark card and a push", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, rollout()), nil
	})
	r.run("needs_user, no Lark bot, a push", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, rollout()), nil
	})
	r.run("needs_user on priority, its default taken after a day", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewErr(s, todo.ID, rolloutDecision())
	})
	r.run("needs_user, a reversible deadline", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		args := rollout()
		args["deadline"], args["reversible"] = "2h", true
		return reviewTask(t, s, todo.ID, args), nil
	})
	r.run("needs_user, a deadline that cannot be undone", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "要删掉旧的生产库表吗？")
		args := dropTableDecision()
		args["deadline"], args["reversible"] = "20h", false
		return reviewErr(s, todo.ID, args)
	})
	r.run("needs_user that is never taken by default", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "要删掉旧的生产库表吗？")
		return reviewErr(s, todo.ID, dropTableDecision())
	})
	r.run("can_wait, held for the briefing", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, waitingDecision()), nil
	})
	r.run("can_wait, held with no briefing on", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, false)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewTask(t, s, todo.ID, waitingDecision()), nil
	})
	canWaitIgnored := func(briefing func(*Service), args func() map[string]any) func(t *testing.T) (string, error) {
		return func(t *testing.T) (string, error) {
			s, f, todo, _, _ := conclusionService(t, false)
			briefing(s)
			waitsForReview(t, s, f, todo.ID, "两种走法。")
			return reviewTask(t, s, todo.ID, args()), nil
		}
	}
	on := func(s *Service) { briefingOn(s, true) }
	r.run("can_wait ignored, it cannot be undone", canWaitIgnored(on, func() map[string]any {
		a := dropTableDecision()
		a["can_wait"] = true
		return a
	}))
	r.run("can_wait ignored, a deadline within 12 hours", canWaitIgnored(on, func() map[string]any {
		a := waitingDecision()
		a["deadline"], a["reversible"] = "11h", true
		return a
	}))
	r.run("can_wait ignored, the briefing comes too late", canWaitIgnored(func(s *Service) { briefingIn(s, 14*time.Hour, true) }, waitingDecision))
	r.run("can_wait ignored, no briefing within 24 hours", canWaitIgnored(func(s *Service) {
		day := int(time.Now().Add(48 * time.Hour).In(s.location(context.Background())).Weekday())
		if day == 0 {
			day = 7
		}
		setTasks(s, schedule.Task{ID: "morning", Title: "morning", Prompt: "p", Repeat: schedule.RepeatDaily, Time: "12:00", Weekdays: []int{day}, Enabled: true, Facts: true})
	}, func() map[string]any {
		a := waitingDecision()
		a["deadline"], a["reversible"] = "120h", true
		return a
	}))
	r.run("can_wait ignored, the hold could not be kept", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		s.accept.mu.Lock()
		s.loadAcceptLocked(context.Background())
		s.accept.mu.Unlock()
		st := acceptPutFails()
		if err := st.memStore.PutSetting(context.Background(), settingsKey, s.settings(context.Background())); err != nil {
			t.Fatal(err)
		}
		s.setStore(func() Store { return st })
		setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
		return reviewTask(t, s, todo.ID, waitingDecision()), nil
	})
	r.run("can_wait, held for a direction lead", func(t *testing.T) (string, error) {
		s, f, todo := newLeaderService(t)
		briefingOn(s, true)
		waitsForReview(t, s, f, todo.ID, "两种走法。")
		return reviewAs(s, "lead1", todo.ID, waitingDecision())
	})
	background := func(bot bool) func(t *testing.T) (string, error) {
		return func(t *testing.T) (string, error) {
			var s *Service
			var f *fakeHub
			var todo Todo
			if bot {
				s, f, todo, _, _ = conclusionService(t, false)
				s.noBackground = false
				f.mu.Lock()
				f.made = 100
				f.mu.Unlock()
			} else {
				s, f, todo = newBackgroundService(t)
			}
			waitsForReview(t, s, f, todo.ID, "Two ways: roll out to 10% first, or to everyone.")
			bg := withBackgroundBG1(t, s, f)
			wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "legacy-review"})
			waitFor(t, "the background supervisor's message", func() bool { return len(f.noticesTo(bg)) == 1 })
			raw, _ := json.Marshal(map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": todo.ID, "verdict": "needs_user",
				"why_owner": "priority", "reason": "Roll out to 10% first or to everyone", "recommend": "10% first",
				"options": []map[string]string{{"label": "10% first", "leads_to": "a day of watching before everyone gets it"},
					{"label": "Everyone now", "leads_to": "ships today, a bad build reaches everyone"}},
				"cost_of_waiting": "the fix ships a day later"})
			res := s.Tool(context.Background(), ToolCall{Name: "task_review", Arguments: raw, MachineID: "server", SessionID: bg})
			if res.IsError {
				return "", fmt.Errorf("%s", toolText(res))
			}
			return toolText(res), nil
		}
	}
	r.run("needs_user from the background supervisor, a Lark card", background(true))
	r.run("needs_user from the background supervisor, no Lark bot", background(false))
	r.run("rework past its rounds with a decision, a Lark card", func(t *testing.T) (string, error) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "补了一部分")
		if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool { v.Round = maxReworkRounds; return true }); err != nil {
			t.Fatal(err)
		}
		return reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "rework", "note": "把深色截图补上，再跑一遍 CI",
			"why_owner": "priority", "reason": "返工了 2 轮还没做完，接下来怎么办", "recommend": "再返工一轮",
			"options":         []map[string]string{{"label": "就这样收下", "leads_to": "缺深色截图，直接合并"}, {"label": "再返工一轮", "leads_to": "再等大约半小时"}},
			"cost_of_waiting": "PR 一直开着"}), nil
	})
	r.run("rework past the overall safety cap with a decision", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "round 10 done")
		if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool { v.Round = maxTotalReworkRounds; return true }); err != nil {
			t.Fatal(err)
		}
		return reviewTask(t, s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "rework", "rework_kind": reworkExternalInput, "note": "yet another PR review cycle",
			"why_owner": "priority", "reason": "Reached 10 rework rounds on this PR; continue or close?", "recommend": "Pause and review scope",
			"cost_of_waiting": "PR stays open",
			"options": []map[string]string{{"label": "Pause and review scope", "leads_to": "Owner resets direction"},
				{"label": "Drop PR", "leads_to": "Cancel task"}}}), nil
	})
	r.run("needs_user the owner already answered in the Agent conversation", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "Waiting on owner reply.")
		askedAt := time.Now().Add(time.Second).UTC()
		f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
			return map[string]any{"items": []proto.Item{
				{ID: "i1", Role: "assistant", Kind: proto.KindText, Text: "Should we enable the daily schedule after the maintenance window?", TS: askedAt},
				{ID: "i2", Role: "user", Kind: proto.KindText, Text: "Yes, enable it right after maintenance.", TS: askedAt.Add(time.Second)},
			}}, nil
		})
		return reviewErr(s, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": "needs_user", "why_owner": whyPriority,
			"reason": "Should we enable the daily schedule after the maintenance window?", "recommend": "Enable",
			"cost_of_waiting": "Delays schedule.",
			"options":         []map[string]string{{"label": "Enable", "leads_to": "Starts daily run."}, {"label": "Hold", "leads_to": "Stays manual."}}})
	})
	r.run("needs_user that is no decision", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		return reviewErr(s, todo.ID, map[string]any{"verdict": "needs_user", "note": "等用户恢复工具权限"})
	})
	r.run("needs_user without its reason", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		args := rolloutDecision()
		delete(args, "reason")
		return reviewErr(s, todo.ID, args)
	})
	r.run("the decision the owner handed back, asked again", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
		if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
			t.Fatal(err)
		}
		before := len(f.notices())
		if rec := answerAsk(s, todo.ID, map[string]string{"response": "decide_yourself"}); rec.Code != http.StatusOK {
			t.Fatalf("answer: %d %s", rec.Code, rec.Body.String())
		}
		waitFor(t, "the owner_cannot_answer message", func() bool { return len(f.notices()) > before })
		return reviewErr(s, todo.ID, rolloutDecision())
	})
	r.run("a review from a conversation that did not hand the task out", func(t *testing.T) (string, error) {
		s, _, todo := newSupervisedService(t)
		return reviewAs(s, "conv2", todo.ID, waitingPark())
	})
	r.run("can_wait on accepted", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "做完了。")
		return reviewErr(s, todo.ID, map[string]any{"verdict": "accepted", "can_wait": true})
	})
	r.run("accepted while the work waits on the owner", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		stopOnOwner(t, s, f, todo.ID)
		return reviewErr(s, todo.ID, map[string]any{"verdict": "accepted", "note": "草稿写好了"})
	})
	r.run("needs_user while the work waits on the owner", func(t *testing.T) (string, error) {
		s, f, todo := newSupervisedService(t)
		stopOnOwner(t, s, f, todo.ID)
		return s.runTool(context.Background(), "server", "conv1", "task_review", ownerDecision(todo.ID))
	})
	r.check()
}

// report_to_supervisor's answers to an Agent's report (noted, sent, held for the briefing or sent after all, nobody
// receives it, a subagent's done) and its refusals. Unlike task_review's, most outcomes run in order on one supervised
// task, each leaving the state the next one reads: a service per outcome would add lines the assistant root package's
// ratchet does not admit (docs/server/architecture.md "The assistant root package"). The calls are spread over the
// task's Agent s1 (7) and its subagent sub-1 (3), so neither comes near reportLimit.
func TestGoldenReportToSupervisorResults(t *testing.T) {
	needsBriefingModule(t) // the golden holds the queued answers of urgent:false, which need the module that lists them
	r := newToolResults(t, "report_to_supervisor")
	say := func(s *Service, session, args string) func(*testing.T) (string, error) {
		return func(*testing.T) (string, error) { // what the Agent gets: nobody to receive it is no error (agentTool)
			res := s.agentTool(context.Background(), "box", session, "report_to_supervisor", json.RawMessage(args))
			if res.IsError {
				return "", fmt.Errorf("%s", toolText(res))
			}
			return toolText(res), nil
		}
	}
	s, _, todo := newSupervisedService(t)
	if err := s.linkTodoAgentWithSource(context.Background(), todo.ID, "box", "sub-1", "Subagent", "/code/app", "claude", "", sourceSpawned, "box/s1"); err != nil {
		t.Fatal(err)
	}
	const later = `{"kind":"question","text":"Canary first, or all at once?","urgent":false}`
	r.run("progress, noted", say(s, "s1", `{"kind":"progress","text":"Running the migration","step":1,"steps":3}`))
	r.run("a question, sent", say(s, "s1", `{"kind":"question","text":"Canary first, or all at once?"}`))
	r.run("urgent on a blocked report, sent as usual", say(s, "sub-1", `{"kind":"blocked","text":"CI is red","urgent":false}`))
	r.run("nobody receives it, not a supervised task", say(s, "s9", `{"kind":"done","text":"Done."}`))
	r.run("nobody receives it, outside an agent session", say(s, "", `{"kind":"done","text":"Done."}`))
	r.run("an unknown kind", say(s, "s1", `{"kind":"chat","text":"x"}`))
	r.run("an empty text", say(s, "s1", `{"kind":"progress","text":"  "}`))
	briefingOn(s, true)
	r.run("urgent:false, queued for the briefing", say(s, "s1", later))
	r.run("urgent:false, already queued", say(s, "s1", later))
	for i := range laterMax {
		s.laterQueue(context.Background(), todo.ID, "box", "s1", fmt.Sprintf("Question %d", i), time.Now())
	}
	r.run("urgent:false, the queue is full", say(s, "s1", `{"kind":"question","text":"One more","urgent":false}`))
	briefingOn(s, false)
	r.run("urgent:false, no briefing lists it", say(s, "s1", `{"kind":"question","text":"Another one","urgent":false}`))
	r.run("an external wait without until", say(s, "sub-1", `{"kind":"progress","phase":"waiting","text":"Waiting for the build","wait_state":{"waiting_on":"external","wait_target":{"ref":"the build"},"reason":"The build must finish"}}`))
	r.run("findings on a task not started with multi_issue_report", say(s, "s1", `{"kind":"done","text":"Found one.","findings":[{"id":"logs","summary":"Missing detailed log","next":"Diagnose the missing log","source":"report#logs"}]}`))
	r.run("a subagent's done while its primary works", say(s, "sub-1", `{"kind":"done","text":"Sub-part finished"}`))
	rs, _ := reportingWithTask(t)
	agentTasksOn(t, rs)
	r.run("urgent:false on a reporting conversation's task", say(rs, "s1", later))
	r.check()
}
