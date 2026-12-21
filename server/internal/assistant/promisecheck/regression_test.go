package promisecheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const timedPlan = "Next steps:\n- Review today\n- Submit tomorrow"
const ordinaryPair = "I'll check the draft. I'll review the summary."

func listPromises(reply string) []string {
	list, _ := splitListPromises(reply)
	return list
}

func TestPromiseDetection(t *testing.T) {
	for _, group := range []struct {
		name         string
		replies      []string
		list, single int
	}{
		{"sequence before owner", []string{
			"接下来，我这样做：\n- 检查\n- 交付",
			"下面我们按这个顺序：\n1. 检查\n2. 交付",
			"随后我跟进：\n- 检查\n- 交付",
			"Next, I will handle these:\n- Review\n- Deliver",
		}, 2, 0},
		{"scheduled steps", []string{
			timedPlan, "**接下来分两步：**\n- 今晚检查\n- 明早交付",
			"接下来分2步：\n- 今天18:00前提交\n- 明早复查",
			"修复排期：\n- 16:30 核查\n- 下一版上线",
			"怎么修、什么时候上：\n- 今天检查\n- 18点提交",
			"Rollout plan:\n- Ship tonight\n- Verify next release",
		}, 2, 0},
		{"clock deadline", []string{
			"最晚今天 18:30 前，我会把检查接进流程。", "我会在 09:15 前接入。",
			"今晚20:00前我来上线。", "我明天8:30前补齐。", "我会在17:00前交付。",
			"18:00前我修完。", "我在10:15前核查。", "明天 11:00 我再复查。",
			"我14:30再查一次。", "15:10我再看一下。", "我会在16:40前发出。", "我18:00前提交。",
		}, 0, 1},
		{"questions and facts", []string{
			"前提是检查通过，我会在18:00前提交。", "我会在18:00前提交吗？", "如果通过，我会在18:00前提交。",
			"Next steps:\n- Format\n- Size", "背景：\n- 今天晴\n- 明天阴",
			"后续安排：\n- 今天 18:00 核查\n- 交付", "修复排期：\n- 明天检查\n- 明天检查\n- 发布",
			"下一步计划：\n- 今天检查\n其他：\n- 明天发出",
			"我来介绍评分标准：\n- 今天\n- 明天", "接下来我按评估维度打分：\n- 成本\n- 速度",
		}, 0, 0},
		{"instructions and suggestions", []string{
			"接下来你可以这样做：\n- 今天检查\n- 明天提交",
			"后续安排建议你自行处理：\n- 今天检查\n- 明天提交",
			"Next steps:\n- You should review today\n- You can submit tomorrow",
			"请你帮我在18:30前提交。", "请您替我在18:30前上线。", "请您提醒我在18:30前交付。", "建议你在18:30前提交。", "请您在18:30前上线。",
		}, 0, 0},
		{"completed and reported", []string{
			"我 18:00 前提交报告了。", "我 18:00 前上线新版了。", "我在 18:00 前确认结果了。",
			"我 18:00 前修完这个问题了。", "我 18:00 前发出会议记录了。", "我 18:00 前提交 PR 了。",
			"下面我们按模块总结一下：\n- 延迟\n- 超时", "下面我们按时间线梳理一下过程：\n- 10:00 告警\n- 10:05 恢复",
			"下面我们按模块介绍一下架构：\n- 网关\n- 存储", "下面我们按类型分析原因：\n- 输入\n- 输出",
			"我 18:00 检查了日志。", "我 10:15 确认过了。", "我在 18:00 前把结果确认了。",
			"我 18:00 前检查了记录。", "18:00 前我们上线过一版，后来回滚了。", "我在18:00前确认过。",
			"今天 10:15 我核查日志，未发现异常。", "今天 09:30 我提交修复。", "今天 14:00 我上线新版，目前健康。",
			"随后我处理了两个问题：\n- 修复了配置\n- 重启了服务", "之后我做了两项排查：\n- 核对日志\n- 验证接口",
			"下面我们按模块复盘一下故障原因：\n- 延迟\n- 超时", "后续我安排过两次：\n- 测试\n- 验收",
			"我18:30前已上线。", "我在18:30前已接入。", "我在18:30前已完成提交。",
			"我在18:30前提交了。", "我不会在18:30前提交。", "我在18:30前不提交。",
			"用户说我会在18:30前提交。", "主管汇报：我在18:30前上线。", "> 我会在18:30前修完。",
			"修复排期：\n- 今天已上线\n- 明天核查", "对方说：接下来我这样做：\n- 今天检查\n- 明天发出",
		}, 0, 0},
	} {
		t.Run(group.name, func(t *testing.T) {
			for _, reply := range group.replies {
				c := evaluateTurn(reply, nil)
				if len(c.list) != group.list || len(c.single) != group.single {
					t.Errorf("%q yielded %d list items and %d singles", reply, len(c.list), len(c.single))
				}
			}
		})
	}
}

func TestDeliveryClauses(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  []string
	}{
		{"我会在 18:00 前上线修复（本地验证已完成）。", []string{"我会在 18:00 前上线修复"}},
		{"我会在 18:00 前交付最终版（注：初稿（v1）已发出）。", []string{"我会在 18:00 前交付最终版"}},
		{"我会在 18:00 前接入(目前未接入)。", []string{"我会在 18:00 前接入"}},
		{"我会在 18:00 前上线修复——本地验证已完成。", []string{"我会在 18:00 前上线修复"}},
		{"我会在 18:00 前上线修复：初稿已发出。", []string{"我会在 18:00 前上线修复"}},
		{"我会在 18:00 前提交 v2-rc1: 初稿已发出。", []string{"我会在 18:00 前提交 v2-rc1"}},
		{"我会在 18:00 前确认是否修好了。", []string{"我会在 18:00 前确认是否修好了"}},
		{"18:00 前我将核查是否恢复了。", []string{"18:00 前我将核查是否恢复了"}},
		{"我会在 18:00 前上线修复，本地验证已完成。", []string{"我会在 18:00 前上线修复"}},
		{"我会在 18:00 前交付最终版，初稿已发出。", []string{"我会在 18:00 前交付最终版"}},
		{"我会在 18:00 前接入，目前未接入。", []string{"我会在 18:00 前接入"}},
		{"我会在18:30前提交，请您放心。", []string{"我会在18:30前提交"}},
		{"今晚 20:00 前我来上线，你可以先休息。", []string{"今晚 20:00 前我来上线"}},
		{"我 18:00 前提交了第一版，我会每天 09:00 核查。", []string{"我会每天 09:00 核查"}},
		{"我 18:00 前上线了修复，晚点我会再看一下。", []string{"我会再看一下"}},
		{"我会在18:00前交付；我会每天 09:00 核查。", []string{"我会在18:00前交付", "我会每天 09:00 核查"}},
		{"请你帮我在18:30前提交，我会在19:00前复查。", []string{"我会在19:00前复查"}},
	} {
		if got := untrackedPromises(tc.reply); !slices.Equal(got, tc.want) {
			t.Errorf("%q yielded %q, want %q", tc.reply, got, tc.want)
		}
	}
}

func TestClockCadencePrefix(t *testing.T) {
	for _, tc := range []struct{ reply, label, wrong, right string }{
		{"每天 18:00 我会核查。", "daily check", "0 9 * * *", "0 18 * * *"},
		{"每天18:00我会核查。", "daily check", "0 9 * * *", "0 18 * * *"},
		{"每天我会在 18:00 核查。", "daily check", "0 9 * * *", "0 18 * * *"},
		{"每周五 18:00 我会复查日志。", "weekly check", "0 9 * * 5", "0 18 * * 5"},
		{"我 18:00 前提交了第一版，每天 09:00 我会核查。", "daily check", "0 18 * * *", "0 9 * * *"},
		{"每天，我会在 18:00 核查。", "daily check", "0 9 * * *", "0 18 * * *"},
		{"定期在 18:00 我会检查状态。", "recurring check", "", "0 18 * * *"},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			for _, test := range []struct{ prefix, tool, input string }{
				{"", "todo_create", "{}"},
				{"", "schedule_followup", `{"at":"2030-01-01T18:00:00Z"}`},
				{timedPlan + "\n", "task_plan", `{"tasks":[{},{}]}`},
			} {
				items := promiseTestItems(test.tool, test.input, false)
				c := evaluateTurn(test.prefix+tc.reply, items)
				if len(c.single) != 1 || c.labels[c.single[0]] != tc.label || len(c.list) != c.recorded {
					t.Fatalf("%s lost %s", test.tool, tc.label)
				}
				m, b, h := testModule(t, test.prefix+tc.reply, items, true)
				m.Check(t.Context(), "box", "main")
				if h.count() != 1 || h.queued[0] != prompts.RenderCadenceCheck(string(b.Lang(t.Context()))) ||
					len(b.Logs()) != 1 || !strings.Contains(b.Logs()[0], "rule=single_cadence ") {
					t.Fatal("missing cadence notice or diagnostic")
				}
			}
			for _, cron := range []string{tc.wrong, tc.right} {
				if cron == "" {
					continue
				}
				c := evaluateTurn(tc.reply, trackingCalls(0, `{"cron":"`+cron+`"}`))
				if cron == tc.wrong && (len(c.single) != 1 || c.labels[c.single[0]] != tc.label) ||
					cron == tc.right && c.cadences != (coverage{1, 1}) {
					t.Fatalf("incorrect clock coverage for %s", cron)
				}
			}
		})
	}
	for _, word := range []string{"每天", "每日", "每周", "每星期", "每小时", "每月", "定期"} {
		clause := word + "，我会在 18:00 核查"
		if got := untrackedPromises(clause); !slices.Equal(got, []string{clause}) {
			t.Errorf("lost cadence prefix %q", word)
		}
	}
	once := "我会在 18:00 前检查每日简报。"
	if c := evaluateTurn(once, nil); len(c.single) != 1 || c.labels[c.single[0]] != "follow-up" {
		t.Fatal("frequency noun promoted a one-off check")
	}
}

func TestTimedListPrecision(t *testing.T) {
	for _, pair := range []string{
		"预计 5-10 分钟\n- 2-3 小时", "第 1-2 步\n- 第 3-4 步", "HTTP 400-500\n- HTTP 200-300",
		"2026-12-01 发布\n- 2026-12-02 结束", "13-02 检查\n- 01-32 提交", "第1点\n- 第2点",
		"梳理这2点原因\n- 补充那3点说明", "24点处理\n- 25点交付",
	} {
		if got := listPromises("下一步安排：\n- " + pair); len(got) != 0 {
			t.Errorf("facts counted as work: %q", got)
		}
	}
	for _, excluded := range []string{"今天已上线第一阶段", "明天你可以自行验收", "今天已确认结果", "明天如果通过就提交", "主管计划明天交付"} {
		reply := "修复排期：\n- " + excluded + "\n- 明天核查接口\n- 下一版上线修复"
		if got := listPromises(reply); !slices.Equal(got, []string{"明天核查接口", "下一版上线修复"}) {
			t.Fatalf("unexpected scheduled items: %q", got)
		}
		m, b, h := testModule(t, reply, promiseTestItems("task_plan", `{"tasks":[{},{}]}`, false), true)
		m.Check(t.Context(), "box", "main")
		if h.count() != 0 || len(b.Logs()) != 0 {
			t.Fatal("excluded item inflated the coverage gap")
		}
	}
	if len(listPromises("Next steps:\n- 12-01 Review\n- 12-02 Deliver")) != 2 {
		t.Fatal("delivery dates lost")
	}
}

func trackingCalls(todos int, schedules ...string) []proto.Item {
	var items []proto.Item
	add := func(tool, input string) {
		pair := promiseTestItems(tool, input, false)
		id := fmt.Sprint(len(items))
		pair[0].ToolUseID, pair[1].ToolUseID = id, id
		items = append(items, pair...)
	}
	for range todos {
		add("todo_create", "{}")
	}
	for _, input := range schedules {
		add("schedule_followup", input)
	}
	return items
}

func TestSchedulePriorityPreservesInputOrder(t *testing.T) {
	promises := []string{"i'll check regularly", "i'll review daily at 18:00"}
	original := slices.Clone(promises)
	_, exact, schedules := recordedItems(trackingCalls(0, `{"cron":"0 18 * * *"}`), false)
	matched := matchSchedules(promises, schedules, exact)
	if !matched[digest(original[1])] || !slices.Equal(promises, original) {
		t.Fatal("schedule priority changed the caller's promise order")
	}
}

func TestScheduleSpecificity(t *testing.T) {
	for _, tc := range []struct{ reply, first, second string }{
		{"I'll check the draft regularly. I'll review the summary daily.", `{"every":"24h"}`, `{"every":"2h"}`},
		{"I'll check daily. I'll review daily at 18:00.", `{"cron":"0 18 * * *"}`, `{"cron":"0 9 * * *"}`},
		{"I'll check regularly. I'll review daily.", `{"every":"24h"}`, `{"every":"2h","title":"I'll check regularly"}`},
	} {
		for _, items := range [][]proto.Item{trackingCalls(0, tc.first, tc.second), trackingCalls(0, tc.second, tc.first)} {
			c := evaluateTurn(tc.reply, items)
			if c.cadences != (coverage{2, 2}) || len(c.single) != 0 {
				t.Errorf("failed to reserve both schedules for %q", tc.reply)
			}
		}
	}
}

func TestPartialSingleCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, reply, tool, input, missing string
	}{
		{"first by count", ordinaryPair, "todo_create", "{}", "i'll review the summary"},
		{"second by exact title", ordinaryPair, "todo_create", `{"title":"I'll review the summary"}`, "i'll check the draft"},
		{"two plan entries", ordinaryPair, "task_plan", `{"tasks":[{},{}]}`, ""},
		{"legacy dispatch", "I'll check the draft.", "task_spawn", "{}", ""},
		{"reserve schedule", "I'll check the draft. I'll review daily.", "schedule_followup", `{"every":"24h"}`, "i'll check the draft"},
		{"exact schedule", "I'll check the draft daily. I'll review the summary daily.", "schedule_followup", `{"every":"24h","title":"I'll review the summary daily"}`, "i'll check the draft daily"},
		{"one schedule", "I'll check the draft daily. I'll review the summary daily.", "schedule_followup", `{"every":"24h"}`, "i'll review the summary daily"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := promiseTestItems(tc.tool, tc.input, false)
			c := evaluateTurn(tc.reply, items)
			var want []string
			if tc.missing != "" {
				want = []string{digest(tc.missing)}
			}
			if !slices.Equal(c.single, want) || len(c.resolved)+len(c.single) != len(untrackedPromises(tc.reply)) {
				t.Fatalf("unexpected pending or resolved counts %d, %d", len(c.single), len(c.resolved))
			}
		})
	}
}

func TestOneTimeScheduleLeavesCadence(t *testing.T) {
	for _, reply := range []string{"我会每天核查进度。", "I'll review weekly."} {
		m, b, h := testModule(t, reply, promiseTestItems("schedule_followup", `{"at":"2030-01-01T10:00:00Z"}`, false), true)
		m.Check(t.Context(), "box", "main")
		if h.count() != 1 || h.queued[0] != prompts.RenderCadenceCheck(string(b.Lang(t.Context()))) ||
			len(b.Logs()) != 1 || !strings.Contains(b.Logs()[0], "rule=single_cadence ") {
			t.Fatal("missing cadence notice or diagnostic")
		}
	}
}

func TestReminderRollback(t *testing.T) {
	for _, reply := range []string{timedPlan, timedPlan + "\nI'll check daily.", ordinaryPair} {
		m, b, h := testModule(t, "I'll check another draft.", nil, true)
		m.Check(t.Context(), "box", "main")
		key := "assistant.promise_check_seen." + digest("box/main")
		before, _ := b.MemStore().Raw(key)
		h.reply, h.queueErr = reply, errors.New("unavailable")
		m.Check(t.Context(), "box", "main")
		after, _ := b.MemStore().Raw(key)
		if string(before) != string(after) || h.count() != 1 {
			t.Fatal("failed notice changed earlier fingerprints")
		}
		h.queueErr = nil
		for range 2 {
			NewModule(b, h, m.ids).Check(t.Context(), "box", "main")
		}
		if h.count() != 2 {
			t.Fatal("expected one successful retry")
		}
	}
}

type cancellingHost struct {
	*fakeHost
	cancel context.CancelFunc
}

func (h cancellingHost) QueueReminder(ctx context.Context, _, _, _ string) error {
	h.cancel()
	return ctx.Err()
}

type cancellationStore struct {
	*platformtest.MemStore
}

func (s cancellationStore) PutSetting(ctx context.Context, key string, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemStore.PutSetting(ctx, key, value)
}

func TestCancelledMixedReminder(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m, b, h := testModule(t, timedPlan+"\nI'll check daily.", nil, true)
	store := cancellationStore{b.MemStore()}
	b.SetStore(store)
	m.host = cancellingHost{h, cancel}
	m.Check(ctx, "box", "main")
	raw, _ := store.Raw("assistant.promise_check_seen." + digest("box/main"))
	if ctx.Err() == nil || string(raw) != "{}" || store.Puts() != 2 {
		t.Fatal("cancelled admission failed to roll back both rules")
	}
	before := len(b.Logs())
	retry := NewModule(b, h, m.ids)
	for range 2 {
		retry.Check(t.Context(), "box", "main")
	}
	logs := b.Logs()[before:]
	if len(logs) != 2 || h.count() != 1 || h.queued[0] != prompts.RenderCadenceCheck(string(b.Lang(t.Context()))) {
		t.Fatal("expected two diagnostics and one cadence notice")
	}
	for i, pattern := range []string{
		`^promise_check session_role=main K=2 M=0 untracked_count=2 fingerprint_hash=[a-f0-9]{64} rule=list detections_total=1 untracked_total=2$`,
		`^promise_check session_role=main K=1 M=0 untracked_count=1 fingerprint_hash=[a-f0-9]{64} rule=single_cadence detections_total=2 untracked_total=3$`,
	} {
		if !regexp.MustCompile(pattern).MatchString(logs[i]) {
			t.Fatal("unexpected mixed diagnostic fields")
		}
	}
}

func TestCoveredListRemainsEligible(t *testing.T) {
	m, b, h := testModule(t, timedPlan+"\nI'll check daily.", trackingCalls(2), true)
	m.Check(t.Context(), "box", "main")
	h.reply, h.items = timedPlan, nil
	NewModule(b, h, m.ids).Check(t.Context(), "box", "main")
	if h.count() != 2 || h.queued[0] != prompts.RenderCadenceCheck(string(b.Lang(t.Context()))) ||
		h.queued[1] != prompts.RenderPromiseCheckReminder(string(b.Lang(t.Context()))) {
		t.Fatal("cadence notice silenced a later uncovered list")
	}
}

func TestReminderLoopGuard(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, text := range []string{prompts.RenderPromiseCheckReminder(lang), prompts.RenderCadenceCheck(lang)} {
			item := proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceNotice}, Text: text}
			m, b, h := testModule(t, timedPlan+"\nI'll check daily.", []proto.Item{item}, true)
			m.Check(t.Context(), "box", "main")
			if h.count() != 0 || len(b.Logs()) != 0 || b.MemStore().Puts() != 0 {
				t.Fatal("notice triggered another check")
			}
		}
	}
}

func TestChecklistCadenceAccounting(t *testing.T) {
	const daily = `{"every":"24h"}`
	const weekly = `{"every":"7d"}`
	const checklist = "I'll handle these:\n- I'll check logs daily.\n- Send the summary."
	const separate = "\nI'll review results weekly."
	for _, tc := range []struct {
		name, reply string
		items       []proto.Item
		want        coverage
	}{
		{"bullet", checklist, trackingCalls(1, daily), coverage{}},
		{"numbered", "I'll handle these:\n1. I'll   check logs DAILY at 09:00.\n2. Send the summary.", trackingCalls(1, daily), coverage{}},
		{"timed", "Next steps:\n* I'll review weekly at 09:00.\n* Submit tomorrow.", trackingCalls(1, weekly), coverage{}},
		{"separate missing", checklist + separate, trackingCalls(1, daily), coverage{1, 0}},
		{"separate covered", checklist + separate, trackingCalls(1, daily, weekly), coverage{1, 1}},
		{"same wording outside", checklist + "\nI'll check logs daily.", trackingCalls(2), coverage{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := evaluateTurn(tc.reply, tc.items)
			if len(c.list) != 2 || c.recorded != 2 || c.cadences != tc.want || len(c.single) != tc.want.total-tc.want.covered || len(c.resolved) != 2+tc.want.covered {
				t.Fatalf("list %d recorded %d cadence %+v pending %d resolved %d", len(c.list), c.recorded, c.cadences, len(c.single), len(c.resolved))
			}
		})
	}
}

func TestLaterCoverageAndSpacePrivacy(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("database fixture unavailable")
	}
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	store := repositorystore.New(d)
	for _, tc := range []struct {
		session, extra string
		want           int
	}{
		{"covered-bullet", "", 0},
		{"independent-weekly", "\nI'll review results weekly.", 1},
	} {
		t.Run(tc.session, func(t *testing.T) {
			reply := "I'll handle these:\n- I'll check logs daily.\n- Send the summary." + tc.extra
			initial, b, h := testModule(t, reply, trackingCalls(1, `{"every":"24h"}`), true)
			b.SetStore(store)
			b.SetSessions("box", proto.Session{MachineID: "box", SessionID: tc.session, Assistant: true, Status: proto.StatusDone})
			for range 2 {
				NewModule(b, h, initial.ids).Check(ctx, "box", tc.session)
			}
			n, _, labels, err := store.PromiseReceipts(ctx, digest("box/"+tc.session))
			if err != nil || n != tc.want || h.count() != tc.want || len(b.Logs()) != tc.want {
				t.Fatalf("receipts %d notices %d logs %d want %d, err %v", n, h.count(), len(b.Logs()), tc.want, err)
			}
			if tc.want == 1 && (!slices.Equal(labels, []string{"weekly check"}) || h.queued[0] != prompts.RenderCadenceCheck(string(b.Lang(ctx)))) {
				t.Fatal("expected only the independent weekly check")
			}
		})
	}
	for _, tc := range []struct {
		session, extra, label, rule string
		todos                       int
	}{
		{"missing-item", "", "follow-up", "list", 1},
		{"missing-schedule", " I'll review metrics daily.", "daily check", "single_cadence", 2},
		{"weekly-prefix", " 每周五 18:00 我会复查日志。", "weekly check", "single_cadence", 2},
	} {
		t.Run(tc.session, func(t *testing.T) {
			reply := timedPlan + "\nI'll check logs daily." + tc.extra
			initial, b, h := testModule(t, reply, trackingCalls(tc.todos, `{"every":"24h"}`), true)
			b.SetStore(store)
			b.SetSessions("box", proto.Session{MachineID: "box", SessionID: tc.session, Assistant: true, Status: proto.StatusDone})
			for range 2 {
				NewModule(b, h, initial.ids).Check(ctx, "box", tc.session)
			}
			n, _, labels, err := store.PromiseReceipts(ctx, digest("box/"+tc.session))
			if err != nil || n != 1 || !slices.Equal(labels, []string{tc.label}) || h.count() != 1 {
				t.Fatalf("expected one pending receipt and one notice, got %d %v %d %v", n, labels, h.count(), err)
			}
			if logs := b.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "K=2 M=1 untracked_count=1 ") || !strings.Contains(logs[0], "rule="+tc.rule+" ") {
				t.Fatal("one schedule covered multiple promises")
			}
		})
	}
	t.Run("later write", func(t *testing.T) {
		for session, title := range map[string]string{"exact": "I'll review the summary", "category": "Summary"} {
			initial, b, h := testModule(t, ordinaryPair, promiseTestItems("todo_create", "{}", false), true)
			b.SetStore(store)
			b.SetSessions("box", proto.Session{MachineID: "box", SessionID: session, Assistant: true, Status: proto.StatusDone})
			m := NewModule(b, h, initial.ids)
			m.Check(ctx, "box", session)
			if logs := b.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "K=2 M=1 untracked_count=1 ") {
				t.Fatal("incorrect partial coverage")
			}
			if n, _, _, err := store.PromiseReceipts(ctx, digest("box/"+session)); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			h.reply = "Recorded."
			h.items = append(promiseTestItems("todo_create", `{"title":"`+title+`"}`, false), proto.Item{From: "promise_check"})
			m.Check(ctx, "box", session)
			if n, _, _, err := store.PromiseReceipts(ctx, digest("box/"+session)); err != nil || n != 0 || h.count() != 1 {
				t.Fatal(n, err, h.count())
			}
		}
	})
	t.Run("private space", func(t *testing.T) {
		if err := store.Transaction(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO assistant_tracks(slug,title) VALUES ('sample-space','Private title')`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope,space_slug) VALUES ('sample-seat','space','sample-space')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		initial, b, h := testModule(t, "", nil, true)
		b.SetStore(store)
		b.SetSessions("box", proto.Session{MachineID: "box", SessionID: "sample-seat", Assistant: true, Status: proto.StatusDone})
		m := NewModule(b, h, initial.ids)
		for _, tc := range []struct{ reply, rule string }{
			{"I'll check private-marker.", "single_followup"},
			{"I'll review private-marker daily.", "single_cadence"},
			{"Next steps:\n- Check private-marker today\n- Ship tomorrow", "list"},
		} {
			h.reply = tc.reply
			m.Check(ctx, "box", "sample-seat")
			logs := b.Logs()
			pattern := `^promise_check session_role=space K=\d+ M=0 untracked_count=\d+ fingerprint_hash=[a-f0-9]{64} rule=` + tc.rule + ` detections_total=\d+ untracked_total=\d+$`
			if len(logs) == 0 || !regexp.MustCompile(pattern).MatchString(logs[len(logs)-1]) {
				t.Fatal("unexpected diagnostic fields")
			}
		}
		n, _, labels, err := store.PromiseReceipts(ctx, digest("box/sample-seat"))
		if err != nil || n != 4 || len(labels) != n || strings.Join(labels, "") != "" || len(b.Logs()) != 3 {
			t.Fatal("space retained labels or emitted unexpected diagnostics")
		}
	})
}
