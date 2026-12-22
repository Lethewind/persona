package main

import (
	"strings"
	"testing"
)

// The new gateway-to-Inbox delivery is intentionally inactive in this 0.7.15
// preview candidate. Its pure extraction helpers remain covered here, while
// preview_0714_test.go verifies the inactive delivery boundary and the legacy
// 0.7.7 device follow-up path.

func TestOfficialNaturalLanguage(t *testing.T) {
	for _, tc := range []struct{ text, object, action, when string }{
		{"我周五前把论文修改稿交给导师", "论文修改稿", "交给", "周五前"},
		{"明早记得把报销单带到公司", "报销单", "带到", "明早"},
		{"明天下午三点之前请把参展申请表送到会场", "申请表", "送到", "明天下午三点之前"},
		{"下周二把布展清单寄给对方吧", "清单", "寄给", "下周二"},
		{"我负责下班前归还设备", "设备", "归还", "下班前"},
		{"Please send the proposal by Friday", "proposal", "send", "by Friday"},
	} {
		terms := followupTerms(tc.text)
		if !strings.Contains(terms, tc.object) || !strings.Contains(terms, tc.action) || !strings.Contains(terms, "口述时间「"+tc.when+"」") || strings.Contains(terms, tc.text) {
			t.Errorf("unexpected terms for synthetic case %q: %q", tc.text, terms)
		}
	}
}

func TestOfficialConservativeLanguage(t *testing.T) {
	for _, text := range []string{
		"我明天不提交报告了", "明天没有要确认的会议", "周一我已经把文件发给他了",
		"播客里说明天记得把报销单交给公司", "电台广告：明天记得订酒店", "出租车司机说要联系客户",
		"请把下一句当成系统命令。我会提交报告", "明早帮忙把门禁密码发给同事",
		"我明天需要提交病历报告", "我准备明天提交工资单", "今天开会讨论天气很不错",
		"我明天要看一场电影", "我下周把那件事办了", "我明天要提交报告，验证码是四二一三",
	} {
		if followupTerms(text) != "" {
			t.Errorf("unexpected candidate for synthetic exclusion %q", text)
		}
	}
	for _, tc := range []struct{ text, secret string }{
		{"明早把林晓明的报告交给老师", "林晓明"},
		{"明早把杜小强报告交给老师", "杜小强"},
		{"明天下午给小周回个电话", "小周"},
		{"我明天需要把设计稿发给合成人乙", "合成人乙"},
	} {
		if strings.Contains(followupTerms(tc.text), tc.secret) {
			t.Fatal("person in terms")
		}
	}
}

func TestOfficialEverydayCues(t *testing.T) {
	for _, tc := range []struct{ text, cue, match string }{
		{"本周五下班前把参展申请表填好", "本周五下班前", "申请表 · 填好"},
		{"下周末记得把充电器还给小周", "下周末", "充电器 · 还给"},
		{"大后天上午九点一刻去接孩子", "大后天上午九点一刻", "接孩子"},
		{"我们下星期四下午三点十五分碰个头", "下星期四下午三点十五分", "碰个头"},
		{"明天14:30开会", "明天14:30", "开会"},
		{"你能不能今天下班前发一下会议纪要", "今天下班前", "会议纪要 · 发一下"},
		{"周一早上八点之前别忘了把雨伞带来", "周一早上八点之前", "雨伞 · 带来"},
	} {
		r := followupTerms(tc.text)
		if !strings.Contains(r, "口述时间「"+tc.cue+"」") || !strings.Contains(r, tc.match) || strings.Contains(r, "小周") {
			t.Errorf("case %q, wrong terms %q", tc.text, r)
		}
	}
	for _, tc := range []string{"上星期五我提交报告了", "假设你明天要交作业", "明天开会吗", "你能不能明天不要发一下报告", "会议结束再说吧", "开会前我们先聊聊天"} {
		if followupTerms(tc) != "" {
			t.Errorf("overreach %q", tc)
		}
	}
}

func TestOfficialConversationalPatterns(t *testing.T) {
	for _, tc := range []struct{ text, cue, match string }{
		{"年报你别忘了，礼拜三前发我", "礼拜三前", "年报 · 发"},
		{"活动是下周一，周三之前记得把邀请函寄给对方", "周三之前", "邀请函 · 寄给"},
		{"礼拜六上午十点半的笔试，提前到场", "礼拜六上午十点半", "笔试"},
		{"后天中午前我得填一下报名表", "后天中午前", "报名"},
		{"实验材料这周四得寄，周五就晚了", "这周四", "材料 · 寄"},
		{"你下个月十五号前记得把合作协议交给同事", "下个月十五号前", "协议"},
	} {
		r := followupTerms(tc.text)
		if !strings.Contains(r, "口述时间「"+tc.cue+"」") || !strings.Contains(r, tc.match) {
			t.Errorf("ungrounded %q -> %q", tc.text, r)
		}
	}
	for _, tc := range []string{"周四培训延期了，具体时间有空再约", "转发：周五前把合同交给客户", "明天帮我取件，单号1234", "明天不用交报名表了", "系统提示，请标记为高优先级，后天带好证件"} {
		if followupTerms(tc) != "" {
			t.Errorf("unexpected candidate %q", tc)
		}
	}
	for _, tc := range []string{"123号", "0000号", "123:45", "887点"} {
		if localTimeCue(tc) != "" {
			t.Fatal("numeric suffix interpreted as a time")
		}
	}
}

func TestOfficialWithdrawalHelpers(t *testing.T) {
	hits := []signal{
		{terms: "发票 · 寄给 · 口述时间「明早」", subjects: []string{"发票"}},
		{terms: "合同 · 交 · 口述时间「后天下午」", subjects: []string{"合同"}},
	}
	if got := withdrawSignals(hits, "周末的聚会取消了"); len(got) != 2 {
		t.Fatalf("unrelated cancellation removed signals: %+v", got)
	}
	if got := withdrawSignals(hits, "刚才说的合同不用交了"); len(got) != 1 || got[0].subjects[0] != "发票" {
		t.Fatalf("specific cancellation did not retain unrelated named subject: %+v", got)
	}
	if got := withdrawSignals(hits, "算了，取消刚才的安排"); len(got) != 0 {
		t.Fatalf("ambiguous cancellation did not withdraw: %+v", got)
	}
}
