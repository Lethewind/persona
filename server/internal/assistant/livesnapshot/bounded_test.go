package livesnapshot

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot/snapshottest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/prompts"
)

var boundedNow = time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)

// oversizedSnapshot is snapshottest.BigSnapshot grown far past the budget in the three places #16606 names: hundreds of finished
// agents (unread and done), hundreds of unread chats, and a model profile with as many tiers as one may have, each
// described at full length. Two of the unread agents stopped on the user's decision, and what else waits for the user
// is snapshottest.BigSnapshot's. lookup is the tier lookup of the conversation that reads it ("" for one that has none).
func oversizedSnapshot(now time.Time, lookup string) prompts.Snapshot {
	s := snapshottest.BigSnapshot(now)
	line := strings.Repeat("回归跑完了全部通过", 20)[:160*3] // 160 characters, the agents' line limit
	finished := func(n int, what string) []prompts.SnapshotAgent {
		out := make([]prompts.SnapshotAgent, n)
		for i := range out {
			out[i] = prompts.SnapshotAgent{Label: fmt.Sprintf("%s的任务 %03d", what, i), Machine: "build-1", Session: fmt.Sprintf("f%07d", i),
				Line: line, Link: fmt.Sprintf("http://hub.example:18660/s/build-1/f%07d", i),
				Closeout: &prompts.SnapshotAgentCloseout{Merged: "yes", Deployed: "no"}, Plan: &prompts.SnapshotAgentPlan{Done: 5, Total: 5}}
		}
		return out
	}
	s.Unread, s.Done = finished(300, "做完没看"), finished(300, "一天内做完")
	for i, asks := range []string{"等你定：先拆表还是先迁数据", "等你定：要不要回滚昨晚的发布"} {
		s.Unread[40+i] = prompts.SnapshotAgent{Label: fmt.Sprintf("停在你决定上的重构 %d", i), Machine: "build-2", Session: fmt.Sprintf("a%07d", i),
			Line: asks, AsksUser: true}
	}
	s.Working = make([]prompts.SnapshotAgent, 40)
	s.Chats = &prompts.SnapshotChats{}
	for i := range 3 {
		s.Chats.AtMe = append(s.Chats.AtMe, prompts.SnapshotChat{Name: fmt.Sprintf("发布群 %d", i), Unread: 3, Preview: fmt.Sprintf("@你：第 %d 版今天能发吗", i)})
	}
	for i := range 200 {
		s.Chats.Other = append(s.Chats.Other, prompts.SnapshotChat{Name: fmt.Sprintf("普通闲聊群 %03d", i), Unread: 9})
	}
	s.ModelProfile = &prompts.SnapshotProfile{ID: "performance", Name: "Performance", Lookup: lookup}
	for i := range models.MaxModelTiers {
		tier := prompts.SnapshotTier{Name: fmt.Sprintf("tier-%02d", i), Launcher: "launcher-gateway", Model: fmt.Sprintf("provider/model-name-%02d", i),
			Effort: "high", Speed: "fast", PermissionMode: "acceptEdits", More: models.MaxTierCandidates - 1,
			Description: strings.Repeat("适合这一类活的用途说明", 10)}
		for j := range models.MaxTierAliases {
			tier.Aliases = append(tier.Aliases, fmt.Sprintf("old-name-%02d-%d", i, j))
		}
		s.ModelProfile.Tiers = append(s.ModelProfile.Tiers, tier)
	}
	return s
}

// ambientDetail is what an oversized snapshot must not carry: a finished agent's row, an ordinary unread chat's name,
// and what a tier runs on and is for where the conversation can look that up.
var ambientDetail = []string{"做完没看的任务", "一天内做完的任务", "session_id=f0", "回归跑完了全部通过", "普通闲聊群",
	"适合这一类活的用途说明", "launcher-gateway", "old-name-"}

// Hundreds of finished agents, hundreds of unread chats and a profile of long tier descriptions (#16606): the snapshot
// of a conversation that can look those up carries their counts and where to look, within the budget and uncut, and
// everything that waits for the user is still told. Before, the first six finished agents and eight chat names were
// listed and every tier was spelled out, which here left no room: every other section gave way and the block was cut
// before the failed scheduled runs.
func TestSnapshotBoundsAmbientDetail(t *testing.T) {
	s := oversizedSnapshot(boundedNow, "model_profiles_list")
	raw := runes(prompts.RenderSnapshot(s))
	got := fitSnapshot(s)
	t.Logf("oversized input, a conversation with a tier lookup: %d characters rendered, %d fitted (budget %d)", raw, runes(got), snapshotBudget)
	if n := runes(got); n > snapshotBudget {
		t.Fatalf("the fitted snapshot has %d characters, the budget is %d", n, snapshotBudget)
	}
	if strings.Contains(got, strings.TrimSpace(prompts.SnapshotCut())) {
		t.Errorf("the snapshot was cut short:\n%s", got)
	}
	for _, unwanted := range ambientDetail {
		if strings.Contains(got, unwanted) {
			t.Errorf("ambient detail stayed in the snapshot (%q):\n%s", unwanted, got)
		}
	}
	for _, want := range []string{
		"- Agents：需要你 6 个，完成未看 300 个，工作中 40 个（详情用 agents_list）",
		"  - 需要你：", "  - 在问用户、用户看过还没回的",
		"  - 完成未看：300 个，agents_list state=unread 查；其中停在等用户决定的：停在你决定上的重构 0（build-2，session_id=a0000000）：等你定：先拆表还是先迁数据；停在你决定上的重构 1",
		"等你定：要不要回滚昨晚的发布",
		"  - 做完的（24 小时内）：300 个，agents_list state=done 查",
		"- 模型档位：Performance (performance)；预设是快捷方式；每台电脑能跑什么用 a2a_sessions 或 machines_list 查：tier-00 (provider/model-name-00 · high)、tier-01 (provider/model-name-01 · high)、",
		"tier-11 (provider/model-name-11 · high)（各预设的用途和配置没列在这里，挑预设前先用 model_profiles_list 查）",
		"- 飞书未读会话 203 个",
		"  - @我：发布群 0（3 条）：@你：第 0 版今天能发吗；发布群 1（3 条）：@你：第 1 版今天能发吗；发布群 2（3 条）",
		"  - 其他：200 个会话，lark_chats 查",
		"等用户点「开始」的计划", "没成功的定时任务（昨天 18:00 以来；汇报时要说）：", "周会",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "session_id=01a1c3f3") < 6+4 {
		t.Errorf("an agent waiting for the user went missing:\n%s", got)
	}
}

// The same oversized input for a conversation with no tier lookup in its tool list (a background supervisor's round):
// what each tier runs on and is for stays, since the round picks a tier by it; the block still ends within the budget,
// and the global agent counts stay out of background rounds.
func TestSnapshotKeepsTierPurposesWithoutALookup(t *testing.T) {
	s := Scope(Background(oversizedSnapshot(boundedNow, "")), "")
	raw := runes(prompts.RenderSnapshot(s))
	got := fitSnapshot(s)
	t.Logf("oversized input, a round without a tier lookup: %d characters rendered, %d fitted (budget %d)", raw, runes(got), snapshotBudget)
	if n := runes(got); n > snapshotBudget {
		t.Fatalf("the fitted snapshot has %d characters, the budget is %d", n, snapshotBudget)
	}
	for _, want := range []string{
		"tier-00 = launcher-gateway · provider/model-name-00 · high · fast · acceptEdits，另有 5 个候选，旧名 old-name-00-0、",
		"tier-11 = launcher-gateway · provider/model-name-11",
		"（" + strings.Repeat("适合这一类活的用途说明", 3),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "适合这一类活的用途说明"); n < models.MaxModelTiers*10 {
		t.Errorf("%d tier descriptions' worth of text stayed, want every tier's:\n%s", n, got)
	}
	for _, unwanted := range []string{"- Agents", "  - 需要你：", "做完没看的任务", "一天内做完的任务", "session_id=f0", "普通闲聊群", "model_profiles_list 查", "model_profile_get 查"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("%q is in a round's snapshot:\n%s", unwanted, got)
		}
	}
}

// Under the budget too, a finished agent is a count and the ordinary unread chats are a count: the rows are left to
// the tools in every snapshot, not only when room runs out. An unread agent that stopped on the user's decision
// keeps its row, as the ones that need the user and the chats that @ the user do.
func TestSnapshotFinishedAgentsAndOtherChatsAreCounts(t *testing.T) {
	s := prompts.Snapshot{Now: boundedNow, Zone: "Asia/Shanghai",
		Needs: []prompts.SnapshotAgent{{Label: "等你批准发布", Machine: "build-1", Session: "need-1", Line: "可以合并吗"}},
		Unread: []prompts.SnapshotAgent{
			{Label: "已经修完的登录问题", Machine: "build-2", Session: "read-1", Line: "测试通过", Plan: &prompts.SnapshotAgentPlan{Done: 3, Total: 3}},
			{Label: "停在选型上的重构", Machine: "build-2", Session: "asks-1", Line: "等你定：先拆表还是先迁数据", AsksUser: true},
			{Label: "写完的周报", Machine: "build-3", Session: "read-2", Line: "已经发出"}},
		Chats: &prompts.SnapshotChats{AtMe: []prompts.SnapshotChat{{Name: "发布群", Unread: 3, Preview: "@你：今天能发吗"}},
			Other: []prompts.SnapshotChat{{Name: "运维闲聊群", Unread: 9}, {Name: "午饭群", Unread: 2}}}}
	got := fitSnapshot(s)
	if got != prompts.RenderSnapshot(s) {
		t.Fatalf("a snapshot under the budget changed:\n%s", got)
	}
	for _, want := range []string{
		"- Agents：需要你 1 个，完成未看 3 个，工作中 0 个（详情用 agents_list）",
		"  - 需要你：等你批准发布（build-1，session_id=need-1）：可以合并吗\n",
		"  - 完成未看：3 个，agents_list state=unread 查；其中停在等用户决定的：停在选型上的重构（build-2，session_id=asks-1）：等你定：先拆表还是先迁数据\n",
		"- 飞书未读会话 3 个（免打扰的不算；用 lark_chats / lark_messages 看）\n",
		"  - @我：发布群（3 条）：@你：今天能发吗\n",
		"  - 其他：2 个会话，lark_chats 查\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"已经修完的登录问题", "写完的周报", "read-1", "read-2", "测试通过", "已经发出", "运维闲聊群", "午饭群"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("a finished agent's row or an ordinary chat's name stayed (%q):\n%s", unwanted, got)
		}
	}
	// Nothing finished waits for the user: the row is the count and the lookup alone.
	s.Unread = s.Unread[:1]
	if got := prompts.RenderSnapshot(s); !strings.Contains(got, "  - 完成未看：1 个，agents_list state=unread 查\n") {
		t.Errorf("the unread row with no agent waiting for the user:\n%s", got)
	}
}
