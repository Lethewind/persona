package main

import (
	"fmt"
	"strings"
)

// Lang is a closed set of supported UI languages.
type Lang string

const (
	LangEn     Lang = "en"
	LangZhHans Lang = "zh-Hans"
	LangJa     Lang = "ja"
)

func langOf(locale string) Lang {
	s := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case strings.HasPrefix(s, "zh"):
		return LangZhHans
	case strings.HasPrefix(s, "ja"):
		return LangJa
	default:
		return LangEn
	}
}

type textKey string

const (
	txTitle              textKey = "title"
	txOverviewTitle      textKey = "overview_title"
	txTabDeck            textKey = "tab_deck"
	txTabDeferred        textKey = "tab_deferred"
	txTabHistory         textKey = "tab_history"
	txTabTaste           textKey = "tab_taste"
	txStatPending        textKey = "stat_pending"
	txStatApproved       textKey = "stat_approved"
	txStatSaved          textKey = "stat_saved"
	txSectionCurrent     textKey = "section_current"
	txSectionActions     textKey = "section_actions"
	txSectionNextUp      textKey = "section_next_up"
	txSectionDeferNote   textKey = "section_defer_note"
	txBtnApprove         textKey = "btn_approve"
	txBtnReject          textKey = "btn_reject"
	txBtnDefer           textKey = "btn_defer"
	txBtnUndo            textKey = "btn_undo"
	txBtnToggleEvidence  textKey = "btn_toggle_evidence"
	txBtnHideEvidence    textKey = "btn_hide_evidence"
	txBtnRequeue         textKey = "btn_requeue"
	txBtnApproveWithNote textKey = "btn_approve_with_note"
	txBtnSeedSample      textKey = "btn_seed_sample"
	txPlaceholderNote    textKey = "placeholder_note"
	txEmptyDeckTitle     textKey = "empty_deck_title"
	txEmptyDeckSub       textKey = "empty_deck_sub"
	txEmptyHistory       textKey = "empty_history"
	txToastApproved      textKey = "toast_approved"
	txToastRejected      textKey = "toast_rejected"
	txToastDeferred      textKey = "toast_deferred"
	txToastUndone        textKey = "toast_undone"
	txToastRequeued      textKey = "toast_requeued"
	txToastSeeded        textKey = "toast_seeded"
	txUndoBannerTitle    textKey = "undo_banner_title"
	txCooldownBadge      textKey = "cooldown_badge"
	txEstimate           textKey = "estimate"
	txRecordOnly         textKey = "record_only"
	txRecord             textKey = "record"
	txRecordConfirm      textKey = "record_confirm"
	txRecorded           textKey = "recorded"
	txNotRun             textKey = "not_run"
	txUnconfirmed        textKey = "unconfirmed"
	txConfirmMedium      textKey = "confirm_medium"
)

var messages = map[Lang]map[textKey]string{
	LangEn: {
		txEstimate:           "Potential savings",
		txRecordOnly:         "Only your choice is saved. No action will run.",
		txRecord:             "Record approval",
		txRecordConfirm:      "Record approval without taking any action?",
		txRecorded:           "Choice saved. No action taken.",
		txNotRun:             "Not run",
		txUnconfirmed:        "Result unknown",
		txTitle:              "Quick Pick",
		txOverviewTitle:      "Quick Pick",
		txTabDeck:            "Deck",
		txTabDeferred:        "Deferred",
		txTabHistory:         "History",
		txTabTaste:           "Taste",
		txStatPending:        "Pending",
		txStatApproved:       "Approved",
		txStatSaved:          "Saved",
		txSectionCurrent:     "Top Proposal",
		txSectionActions:     "Proposed steps",
		txSectionNextUp:      "Up next",
		txSectionDeferNote:   "Adjust & follow up",
		txBtnApprove:         "Approve",
		txBtnReject:          "Skip",
		txBtnDefer:           "Defer / Chat",
		txBtnUndo:            "Undo Last",
		txBtnToggleEvidence:  "Show evidence",
		txBtnHideEvidence:    "Hide evidence",
		txBtnRequeue:         "Put back in deck",
		txBtnApproveWithNote: "Approve with note",
		txBtnSeedSample:      "Generate sample batch",
		txPlaceholderNote:    "Optional note (e.g. move to 4pm instead)...",
		txEmptyDeckTitle:     "All caught up",
		txEmptyDeckSub:       "No pending proposals right now. Persona will push new cards when high-confidence opportunities arrive.",
		txEmptyHistory:       "No records yet.",
		txToastApproved:      "Approval recorded.",
		txToastRejected:      "Skipped. Preference recorded.",
		txToastDeferred:      "Moved to Deferred.",
		txToastUndone:        "Undone and restored to top of deck.",
		txToastRequeued:      "Returned to top of deck.",
		txToastSeeded:        "Added proactive proposals to deck.",
		txUndoBannerTitle:    "You can still undo this choice",
		txCooldownBadge:      "Cooldown",
		txConfirmMedium:      "This proposal involves sending a message or changing a shared schedule. Approve it?",
	},
	LangZhHans: {
		txEstimate:           "预计省时",
		txRecordOnly:         "这里只记录你的选择，不会执行操作。",
		txRecord:             "仅记录同意",
		txRecordConfirm:      "只记录同意，不执行操作吗？",
		txRecorded:           "已记录选择，未执行操作。",
		txNotRun:             "未执行",
		txUnconfirmed:        "结果未确认",
		txTitle:              "快选模式",
		txOverviewTitle:      "今日待速配",
		txTabDeck:            "牌堆",
		txTabDeferred:        "稍后",
		txTabHistory:         "历史",
		txTabTaste:           "口味",
		txStatPending:        "待速配",
		txStatApproved:       "已批准",
		txStatSaved:          "已省时",
		txSectionCurrent:     "当前提案",
		txSectionActions:     "建议操作",
		txSectionNextUp:      "队列中下一批",
		txSectionDeferNote:   "稍后微调 / 补充条件",
		txBtnApprove:         "同意",
		txBtnReject:          "忽略跳过",
		txBtnDefer:           "稍后 / 详聊",
		txBtnUndo:            "撤销上一张",
		txBtnToggleEvidence:  "查看判断依据",
		txBtnHideEvidence:    "收起判断依据",
		txBtnRequeue:         "放回牌堆",
		txBtnApproveWithNote: "按补充条件批准",
		txBtnSeedSample:      "生成示例主动提案",
		txPlaceholderNote:    "补充一句条件（例如：改成明天下午 4 点）...",
		txEmptyDeckTitle:     "本轮速配已清空",
		txEmptyDeckSub:       "当前没有待决策卡片。Persona 检测到高确定性机会时会自动推送。",
		txEmptyHistory:       "暂无记录。",
		txToastApproved:      "已记录同意。",
		txToastRejected:      "已跳过，已记录你的偏好。",
		txToastDeferred:      "已移入稍后列表。",
		txToastUndone:        "已撤回并放回牌堆顶部。",
		txToastRequeued:      "已放回牌堆顶部。",
		txToastSeeded:        "已生成新一轮主动提案。",
		txUndoBannerTitle:    "还可以撤销这次选择",
		txCooldownBadge:      "冷静期",
		txConfirmMedium:      "该提案涉及对外发消息或调整日程，确认同意吗？",
	},
	LangJa: {
		txEstimate:           "節約見込み",
		txRecordOnly:         "選択のみを記録し、実行はしません。",
		txRecord:             "承認を記録",
		txRecordConfirm:      "実行せずに承認のみを記録しますか？",
		txRecorded:           "選択を記録しました。実行していません。",
		txNotRun:             "未実行",
		txUnconfirmed:        "結果不明",
		txTitle:              "クイックピック",
		txOverviewTitle:      "クイックピック",
		txTabDeck:            "デッキ",
		txTabDeferred:        "後で",
		txTabHistory:         "履歴",
		txTabTaste:           "好み",
		txStatPending:        "待機中",
		txStatApproved:       "承認済み",
		txStatSaved:          "節約時間",
		txSectionCurrent:     "現在の提案",
		txSectionActions:     "提案された手順",
		txSectionNextUp:      "次の候補",
		txSectionDeferNote:   "条件を調整して相談",
		txBtnApprove:         "承認する",
		txBtnReject:          "スキップ",
		txBtnDefer:           "後で / 相談",
		txBtnUndo:            "元に戻す",
		txBtnToggleEvidence:  "判断根拠を表示",
		txBtnHideEvidence:    "判断根拠を隠す",
		txBtnRequeue:         "デッキに戻す",
		txBtnApproveWithNote: "条件付きで承認",
		txBtnSeedSample:      "サンプル提案を生成",
		txPlaceholderNote:    "補足条件（例：明日の16時に変更）...",
		txEmptyDeckTitle:     "すべて処理済み",
		txEmptyDeckSub:       "現在待機中の提案はありません。",
		txEmptyHistory:       "履歴はまだありません。",
		txToastApproved:      "承認を記録しました。",
		txToastRejected:      "スキップしました。",
		txToastDeferred:      "後で処理リストに移動しました。",
		txToastUndone:        "取り消してデッキに戻しました。",
		txToastRequeued:      "デッキの先頭に戻しました。",
		txToastSeeded:        "提案カードを追加しました。",
		txUndoBannerTitle:    "この選択はまだ取り消せます",
		txCooldownBadge:      "クールダウン",
		txConfirmMedium:      "外部送信または予定変更を伴う提案です。承認しますか？",
	},
}

func tr(l Lang, k textKey) string {
	if m, ok := messages[l]; ok {
		if s, ok := m[k]; ok {
			return s
		}
	}
	return messages[LangEn][k]
}

func categoryLabel(l Lang, c Category) string {
	switch l {
	case LangZhHans:
		switch c {
		case CategoryCodeGuard:
			return "代码守护"
		case CategoryCalendar:
			return "日历协调"
		case CategoryInboxReply:
			return "收件箱建议"
		case CategoryAgentResume:
			return "Agent 续跑"
		case CategoryCleanup:
			return "降噪清理"
		case CategoryFocus:
			return "专注保护"
		case CategoryOpportunity:
			return "主动机会"
		}
	case LangJa:
		switch c {
		case CategoryCodeGuard:
			return "コード管理"
		case CategoryCalendar:
			return "カレンダー調整"
		case CategoryInboxReply:
			return "受信トレイ返信"
		case CategoryAgentResume:
			return "Agent 再開"
		case CategoryCleanup:
			return "整理"
		case CategoryFocus:
			return "集中モード"
		case CategoryOpportunity:
			return "おすすめ提案"
		}
	}
	switch c {
	case CategoryCodeGuard:
		return "Code Guard"
	case CategoryCalendar:
		return "Calendar"
	case CategoryInboxReply:
		return "Inbox Reply"
	case CategoryAgentResume:
		return "Agent Resume"
	case CategoryCleanup:
		return "Cleanup"
	case CategoryFocus:
		return "Focus"
	case CategoryOpportunity:
		return "Opportunity"
	default:
		return string(c)
	}
}

func riskLabel(l Lang, r RiskLevel) string {
	switch l {
	case LangZhHans:
		switch r {
		case RiskMinimal:
			return "极低风险"
		case RiskLow:
			return "低风险"
		case RiskMedium:
			return "中风险"
		}
	case LangJa:
		switch r {
		case RiskMinimal:
			return "極低リスク"
		case RiskLow:
			return "低リスク"
		case RiskMedium:
			return "中リスク"
		}
	}
	switch r {
	case RiskMinimal:
		return "Minimal risk"
	case RiskLow:
		return "Low risk"
	case RiskMedium:
		return "Medium risk"
	default:
		return string(r)
	}
}

func formatMins(l Lang, mins int) string {
	switch l {
	case LangZhHans:
		return fmt.Sprintf("%d 分钟", mins)
	case LangJa:
		return fmt.Sprintf("%d 分", mins)
	default:
		return fmt.Sprintf("%d min", mins)
	}
}
