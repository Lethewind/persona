package proposalbrief

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestDocPrecheckCodeClosedEnum(t *testing.T) {
	for _, code := range AllDocPrecheckCodes() {
		if !code.Valid() || code.String() == "" {
			t.Fatalf("invalid code %+v", code)
		}
		parsed, ok := ParseDocPrecheckCode(code.String())
		if !ok || parsed != code {
			t.Fatalf("ParseDocPrecheckCode(%q) = (%v, %v)", code.String(), parsed, ok)
		}
		raw, err := json.Marshal(code)
		if err != nil {
			t.Fatalf("marshal %q: %v", code.String(), err)
		}
		var dec DocPrecheckCode
		if err := json.Unmarshal(raw, &dec); err != nil || dec != code {
			t.Fatalf("unmarshal %q: (%v, %v)", code.String(), dec, err)
		}
	}
	if _, ok := ParseDocPrecheckCode("bogus_code"); ok {
		t.Fatal("expected unknown DocPrecheckCode to fail parsing")
	}
	var invalid DocPrecheckCode
	if _, err := json.Marshal(invalid); err == nil {
		t.Fatal("expected invalid DocPrecheckCode marshal to fail")
	}
}

func TestPrecheckBareIDInBackgroundAndExclusions(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	doc := `# Settlement Reconciliation Proposal

## 背景
本次改造解决 73829104 与工单 89102345 的对账异常。
合法日期 20261216、版本号 1.20261216、延迟 1500000 ms、吞吐 2000000 条、大小 1048576 KB 均不应误报。
带业务名标注的 结算工单（66554433） 与 55443322（退款批次） 也不应误报。
链接 [Ticket 99887766](https://docs.example.org/issues/99887766) 和 https://docs.example.org/doc/44332211 以及行内代码 ` + "`91234567`" + ` 均应跳过。

` + "```go\nconst rawID = 88776655\n```" + `

## 详细设计
正文里的 11223344 不属于背景段，不应在背景规则误报。
`
	rep := PrecheckProposalDoc(doc, nil, nil, now)
	wantBare := []string{"73829104", "89102345"}
	if !slices.Equal(rep.FlaggedBareIDs(), wantBare) {
		t.Fatalf("FlaggedBareIDs = %v, want %v (findings=%+v)", rep.FlaggedBareIDs(), wantBare, rep.Findings())
	}
	if !slices.Contains(rep.Codes(), DocPrecheckBareIDInBackground.String()) {
		t.Fatalf("expected %s in codes %v", DocPrecheckBareIDInBackground, rep.Codes())
	}
}

func TestPrecheckBareIDUnicodeByteOffsetSafety(t *testing.T) {
	// Include Turkish İ (expands in UTF-8 under strings.ToLower) and Ⱥ (changes byte length under Unicode folding)
	// before an HTTP URL and a bare ID to verify 1:1 asciiLower never panics or mis-slices.
	doc := "## Background\nPrefix İİİ ȺȺȺ https://docs.example.org/doc/99988877 and bare 77665544 in opening.\n## Details\nBody."
	rep := PrecheckProposalDoc(doc, nil, nil, time.Now().UTC())
	if !slices.Equal(rep.FlaggedBareIDs(), []string{"77665544"}) {
		t.Fatalf("Unicode byte-offset test FlaggedBareIDs = %v, want [77665544]", rep.FlaggedBareIDs())
	}
}

func TestPrecheckUndefinedCodename(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	doc := `# Rollout Proposal

## Background
Migrate traffic from Chain 1 to Track B and 链路 1, while keeping Region-A and KRONOS enabled.
Module X（实时对账模块） is already defined inline.
Pipeline A: handles async settlement batches.
Cohort B refers to new enterprise tenants.
HTTP, HTTPS, JSON, GRPC, SQLITE, POSTGRES, REDIS, KAFKA, P95, P99, UUID, HMAC, ASCII, OOM are standard.

| Name | Meaning |
| --- | --- |
| Tier 2 | Secondary archive storage |
| VORTEX | Internal batch scheduler |

## Plan
Keep Cluster A running (already discussed in human chat).
`
	humanCorpus := []string{
		"Yesterday we agreed Cluster A stays online during Q4.",
		"Let's verify Region-A failover next week.",
	}
	rep := PrecheckProposalDoc(doc, humanCorpus, nil, now)
	got := rep.UndefinedCodenames()
	want := []string{"Chain 1", "Track B", "链路 1", "KRONOS"}
	if !slices.Equal(got, want) {
		t.Fatalf("UndefinedCodenames = %v, want %v", got, want)
	}
	// Verify defined terms and human-corpus terms were NOT flagged.
	for _, excluded := range []string{"Module X", "Pipeline A", "Cohort B", "Tier 2", "VORTEX", "Cluster A", "Region-A", "HTTP", "POSTGRES"} {
		if slices.Contains(got, excluded) {
			t.Fatalf("codename %q should NOT be flagged (got %v)", excluded, got)
		}
	}
}

func TestPrecheckUndefinedCodenameRequiresCorpus(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	doc := "# Rollout Proposal\n\n## Background\nMigrate KRONOS and Track Z9 this quarter.\n"

	// Nil corpus = history unavailable: the rule must not fire, because it cannot
	// distinguish "never mentioned" from "corpus not supplied".
	noCorpus := PrecheckProposalDoc(doc, nil, nil, now)
	if got := noCorpus.UndefinedCodenames(); len(got) != 0 {
		t.Fatalf("nil corpus must skip undefined_codename, got %v", got)
	}
	if slices.Contains(noCorpus.Codes(), DocPrecheckUndefinedCodename.String()) {
		t.Fatalf("nil corpus must not emit undefined_codename code: %v", noCorpus.Codes())
	}

	// A supplied but empty corpus is available: genuinely undefined codenames fire.
	emptyCorpus := PrecheckProposalDoc(doc, []string{}, nil, now)
	if got := emptyCorpus.UndefinedCodenames(); !slices.Contains(got, "KRONOS") || !slices.Contains(got, "Track Z9") {
		t.Fatalf("empty-but-present corpus should still detect codenames, got %v", got)
	}

	// A real corpus that mentions the codename suppresses it (existing behavior).
	withHistory := PrecheckProposalDoc(doc, []string{"KRONOS was discussed last week."}, nil, now)
	if got := withHistory.UndefinedCodenames(); slices.Contains(got, "KRONOS") {
		t.Fatalf("codename present in corpus must not be flagged, got %v", got)
	}
}

func TestPrecheckDecisionMissingRationale(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	doc := `# Migration Plan

## Overview
Switching settlement batch window.

## 待拍板
- 默认采用 24 小时回溯窗口
- 是否开启双写灰度：建议采用双写 7 天
  - 理由：可对比新旧链路差异，否则回滚代价过高
- 确认是否下线旧版导出接口

## 实施计划
- 建议采用自动重试 3 次，无异议则周四上线。
- Recommend keeping fallback enabled because rollback cost is high if partner latency spikes.
`
	rep := PrecheckProposalDoc(doc, nil, nil, now)
	if rep.MissingRationaleCount() != 3 {
		t.Fatalf("MissingRationaleCount = %d, want 3 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
	}
	if !slices.Contains(rep.Codes(), DocPrecheckDecisionMissingRationale.String()) {
		t.Fatalf("expected %s in codes %v", DocPrecheckDecisionMissingRationale, rep.Codes())
	}
}

func TestPrecheckStaleAgentDocOnlyFlagsAgentGt7Days(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	doc := "## Background\nClean business overview.\n"

	// 1. Nil local record: never false-positive.
	if rep := PrecheckProposalDoc(doc, nil, nil, now); rep.StaleAgentDoc() || rep.HasFindings() {
		t.Fatalf("nil record flagged stale: %+v", rep.Findings())
	}

	// 2. Human-authored doc older than 30 days: NEVER false-positive.
	humanRec := NewDocWriteRecord("feishu:docx/doc_human", now.Add(-30*24*time.Hour), "rev1", DocOriginHuman, "human")
	if rep := PrecheckProposalDoc(doc, nil, &humanRec, now); rep.StaleAgentDoc() || rep.HasFindings() {
		t.Fatalf("human doc falsely flagged stale: %+v", rep.Findings())
	}

	// 3. Agent-authored doc updated exactly 7 days ago: NOT stale (strictly > 7d).
	exact7d := NewDocWriteRecord("feishu:docx/doc_7d", now.Add(-7*24*time.Hour), "rev2", DocOriginAgent, "lark.docx.write")
	if rep := PrecheckProposalDoc(doc, nil, &exact7d, now); rep.StaleAgentDoc() {
		t.Fatalf("agent doc at exact 7d should not be flagged stale: %+v", rep.Findings())
	}

	// 4. Agent-authored doc unchanged for 8 days: flagged!
	stale8d := NewDocWriteRecord("feishu:docx/doc_8d", now.Add(-8*24*time.Hour), "rev3", DocOriginAgent, "lark.docx.write")
	rep := PrecheckProposalDoc(doc, nil, &stale8d, now)
	if !rep.StaleAgentDoc() || rep.StaleDays() != 8 {
		t.Fatalf("expected stale 8d, got stale=%v days=%d", rep.StaleAgentDoc(), rep.StaleDays())
	}
	if !slices.Contains(rep.Codes(), DocPrecheckStaleAgentDoc.String()) {
		t.Fatalf("missing stale code in %v", rep.Codes())
	}
	if len(rep.Findings()) != 1 || rep.Findings()[0].Token() != "8d" {
		t.Fatalf("unexpected stale findings: %+v", rep.Findings())
	}
}

func TestPrecheckPass1HardeningRegressions(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("sentence_ending_bare_id_and_cjk_boundaries", func(t *testing.T) {
		doc := "## Background\n" +
			"Resolve reconciliation mismatch on 73829104.\n" +
			"Keep decimals 1.20261217 and 20261217.5 excluded.\n" +
			"背景，结算工单（66554433）已补充业务名称，但背景，ID（77889900）仍无业务名。\n" +
			"针对 88991122 分析与 88991133 人工复核以及 88991144 行为异常都需要翻译为业务名。\n" +
			"允许 1500000 分钟 与 2000000 条、正常计数。\n" +
			"```inline_code_not_fence``` 后续正文里的 99112233 必须仍然被检出。\n" +
			"## Details\nBody.\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		want := []string{"73829104", "77889900", "88991122", "88991133", "88991144", "99112233"}
		if !slices.Equal(rep.FlaggedBareIDs(), want) {
			t.Fatalf("FlaggedBareIDs = %v, want %v", rep.FlaggedBareIDs(), want)
		}
	})

	t.Run("codename_false_positive_reductions", func(t *testing.T) {
		doc := "## Background\n" +
			"Services MUST and SHOULD NEVER expose PROD or STAGE secrets; ONLY MTLS, OIDC, JWKS, GDPR, MTTR, RTO, RPO, FIFO, LIFO apply.\n" +
			"Track RISKS, OPTION, DECISION, and METRIC carefully.\n" +
			"Timeout stays at chain 5s and lane 2s; compare track A/B and stream I/O with the model I tested and the track I'm running.\n" +
			"Still flag genuine undefined codenames like Track 2B and ZORRO.\n"
		// An explicitly supplied (even empty) corpus means history is available;
		// nil is the separate "corpus unavailable" case covered below.
		rep := PrecheckProposalDoc(doc, []string{}, nil, now)
		want := []string{"Track 2B", "ZORRO"}
		if !slices.Equal(rep.UndefinedCodenames(), want) {
			t.Fatalf("UndefinedCodenames = %v, want %v", rep.UndefinedCodenames(), want)
		}
	})

	t.Run("structured_sibling_decision_bullets_and_past_tense_and_table", func(t *testing.T) {
		doc := "## Background\n" +
			"- 上周已拍板采用异步重试方案。\n" +
			"- 财务团队已签字确认发布窗口。\n" +
			"- Security gave sign-off on TLS settings last Friday.\n" +
			"- The rollout schedule was approved in Q3.\n" +
			"- We kept the recommended default timeout for partners.\n\n" +
			"## Decisions\n" +
			"- Question: Enable 7-day dual-write?\n" +
			"- **Options**: Dual-write vs direct switch.\n" +
			"- **Recommendation**: Enable 7-day dual-write.\n" +
			"- **Rationale**: Daily parity diff avoids expensive manual backfill.\n" +
			"- Question: Drop legacy CSV export?\n" +
			"- Options: Keep 30 days vs drop immediately.\n" +
			"- Recommendation: Drop immediately.\n\n" +
			"| Decision | Options | Rationale |\n" +
			"| --- | --- | --- |\n" +
			"| Window | Night vs Weekend | Lower peak impact |\n" +
			"| Cleanup | Now vs Later | tbd |\n" +
			"| Alerting | Slack vs Feishu | n/a |\n" +
			"| Retention | 7d vs 30d | 待定 |\n" +
			"| Archive | Cold vs Warm | 暂无 |\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		// Expected missing rationale: 1 sibling bullet group ("Drop legacy CSV export") + 4 empty-placeholder table rows (tbd, n/a, 待定, 暂无) = 5.
		if rep.MissingRationaleCount() != 5 {
			t.Fatalf("MissingRationaleCount = %d, want 5 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})
}

func TestPrecheckSiblingDecisionItemsDoNotMergeAcrossRepeatedLabels(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("consecutive Decision bullets split cleanly", func(t *testing.T) {
		doc := "## Decisions\n" +
			"- Decision: Use Postgres for primary storage\n" +
			"- Rationale: Strong ACID guarantees for billing transactions\n" +
			"- Decision: Switch search backend to Elasticsearch\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 1 {
			t.Fatalf("MissingRationaleCount = %d, want 1 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})

	t.Run("consecutive Options/Recommendation groups split cleanly", func(t *testing.T) {
		doc := "## Decisions\n" +
			"- **Options**: Postgres vs SQLite\n" +
			"- **Recommendation**: Use Postgres\n" +
			"- **Rationale**: ACID transactions for billing\n" +
			"- **Options**: Redis vs Memcached\n" +
			"- **Recommendation**: Use Redis\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 1 {
			t.Fatalf("MissingRationaleCount = %d, want 1 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})

	t.Run("consecutive CJK decision bullets split cleanly", func(t *testing.T) {
		doc := "## 待拍板\n" +
			"- 结论：启用 7 天双写\n" +
			"- 理由：便于对比新旧链路差异\n" +
			"- 结论：下线旧版导出接口\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 1 {
			t.Fatalf("MissingRationaleCount = %d, want 1 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})

	t.Run("distinct attributes including Risk and Cost stay in one decision block", func(t *testing.T) {
		doc := "## Decisions\n" +
			"- Question: Enable 7-day dual-write?\n" +
			"- Options: Dual-write vs direct cutover\n" +
			"- Decision: Enable 7-day dual-write\n" +
			"- Risk: Extra database write load\n" +
			"- Cost: 15% temporary write overhead\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 0 {
			t.Fatalf("MissingRationaleCount = %d, want 0 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})
}
