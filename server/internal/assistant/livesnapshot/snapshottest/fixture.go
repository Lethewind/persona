// Package snapshottest shares the full-size snapshot fixture across rendering and service tests.
//
//persona:layer testkit
package snapshottest

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// BigSnapshot fills every section the snapshot can carry, in Chinese as the real one is (a character is three bytes,
// the budget counts characters), with lines as long as the sources let them be (#3203).
func BigSnapshot(now time.Time) prompts.Snapshot {
	line := strings.Repeat("构建在等评审结论", 20) // 160 characters, the agents' line limit // i18n-ignore: fixed Chinese snapshot test input
	agents := func(n int, machine string) []prompts.SnapshotAgent {
		out := make([]prompts.SnapshotAgent, n)
		for i := range out {
			out[i] = prompts.SnapshotAgent{Label: "assistant › 整理发布说明", Machine: machine, Session: "01a1c3f3", Line: line, // i18n-ignore: fixed Chinese snapshot test input
				Link: "http://hub.example:18660/s/hub-1/01a1c3f3", Plan: &prompts.SnapshotAgentPlan{Done: 2, Total: 5, Current: "跑全量测试"}} // i18n-ignore: fixed Chinese snapshot test input
		}
		return out
	}
	tasks := make([]prompts.SnapshotTask, 12)
	for i := range tasks {
		tasks[i] = prompts.SnapshotTask{ID: "todo_1", Title: "落一份很长的报告", State: "在做", Last: line[:80*3], Doing: line[:80*3]} // i18n-ignore: fixed Chinese snapshot test input
	}
	unaccepted := make([]prompts.SnapshotAccept, 8)
	for i := range unaccepted {
		unaccepted[i] = prompts.SnapshotAccept{Title: "上线了", Verdict: line[:120*3], Changed: line[:60*3], Since: now} // i18n-ignore: fixed Chinese snapshot test input
	}
	followups := make([]prompts.SnapshotFollowup, 8)
	for i := range followups {
		followups[i] = prompts.SnapshotFollowup{At: now.Add(time.Hour), Label: "看一眼构建结果"} // i18n-ignore: fixed Chinese snapshot test input
	}
	return prompts.Snapshot{
		Now: now, Zone: "Asia/Shanghai",
		Machines: []prompts.SnapshotMachine{{Name: "the hub machine", ID: "hub-1", Online: true}},
		Needs:    agents(6, "hub-1"), Unread: agents(6, "build-1"), Awaiting: agents(4, "build-1"),
		Waiting: agents(6, "build-2"), Done: agents(20, "build-3"), Muted: agents(4, "build-4"),
		Working:  agents(12, "hub-1"),
		Chats:    &prompts.SnapshotChats{AtMe: []prompts.SnapshotChat{{Name: "发布群", Unread: 3, Preview: line[:40*3]}}, Other: []prompts.SnapshotChat{{Name: "运维群", Unread: 9}}}, // i18n-ignore: fixed Chinese snapshot test input
		Calendar: &prompts.SnapshotCalendar{Events: []prompts.SnapshotEvent{{Start: now, End: now.Add(time.Hour), Title: "周会"}}},                                                // i18n-ignore: fixed Chinese snapshot test input
		KB:       strings.Repeat("知识库条目很长很长。\n", 30), Tasks: tasks, Unaccepted: unaccepted, UnacceptedTotal: 12,                                                                 // i18n-ignore: fixed Chinese snapshot test input
		Approvals: []prompts.SnapshotApproval{{ID: "todo_2", Title: "合并", Stage: "CI 绿", Gate: "等你点头"}}, // i18n-ignore: fixed Chinese snapshot test input
		Plans:     []prompts.SnapshotPlan{{At: now, Titles: []string{"a", "b"}, Tasks: 2}},
		Asked:     []prompts.SnapshotAsked{{TodoID: "todo_3", Question: "先发哪个？", At: now}}, // i18n-ignore: fixed Chinese snapshot test input
		Followups: followups, FollowupsTotal: 11, FollowingEnabled: true,
		Following: []prompts.SnapshotFollowing{{Title: "跟进的报价", Where: "项目群", Who: "评审", Next: "再问一次", CheckAt: now}}, FollowingTotal: 1, // i18n-ignore: fixed Chinese snapshot test input
		Routines: []prompts.SnapshotRoutine{{Label: "早报", Rule: "每天 09:00"}}, RoutinesTotal: 1, // i18n-ignore: fixed Chinese snapshot test input
		Missed: []prompts.SnapshotMiss{{At: now, Label: "清单", Why: line[:60*3]}}, MissedTotal: 1, // i18n-ignore: fixed Chinese snapshot test input
		Notified: []prompts.SnapshotNotified{{At: now, Level: "P1", Title: "构建完成了"}, {At: now, Level: "P0", Title: "发布卡住了", Held: true}}, NotifiedTotal: 2, // i18n-ignore: fixed Chinese snapshot test input
	}
}
