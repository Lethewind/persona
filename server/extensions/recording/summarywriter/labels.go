package summarywriter

import (
	"strings"

	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
	recapalgo "github.com/nwverse/persona/server/extensions/recording/recapalgo"
)

// langCode normalizes a stored language code to the rendering vocabulary
// ("zh-Hans", "en", "ja"); anything else renders Chinese.
func langCode(code string) string {
	switch {
	case strings.HasPrefix(strings.ToLower(code), "en"):
		return "en"
	case strings.HasPrefix(strings.ToLower(code), "ja"):
		return "ja"
	default:
		return "zh-Hans"
	}
}

// minuteLabels are the kb-minutes.* strings for one language.
type minuteLabels struct {
	points, decisions, actions, open, conclusions, decided, references, aiNote, partial, materialsTruncated, listSep string
	whoF, whenF, whereF, attendeesF, ownerF, byF                                                                     func(string) string
	photoF, materialF                                                                                                func(int) string
	materialNamedF                                                                                                   func(int, string) string
	materialUnreadableF                                                                                              func(string) string
	debateHeading, debateOpen, debateSettled, debateOutcome                                                          string
}

var minuteLabelTable = map[string]minuteLabels{
	"zh-Hans": {
		points: "讨论要点", decisions: "结论与决定", actions: "待办", open: "未决问题",
		conclusions: "核心结论", decided: "已决定：", references: "引用材料",
		aiNote:             "由 AI 根据录音生成，重要内容请核对。",
		partial:            "转写太长，结尾部分没有整理进纪要。",
		materialsTruncated: "分享材料内容较长，纪要仅纳入了前段正文；完整内容请查看引用材料。",
		listSep:            "、",
		whoF:               func(s string) string { return "（" + s + "）" },
		whenF:              func(s string) string { return "时间：" + s },
		whereF:             func(s string) string { return "地点：" + s },
		attendeesF:         func(s string) string { return "参会：" + s },
		ownerF:             func(s string) string { return s + "：" },
		byF:                func(s string) string { return "（" + s + "）" },
		photoF:             func(n int) string { return "（照片 " + itoa(n) + "）" },
		materialF:          func(n int) string { return "（材料 " + itoa(n) + "）" },
		materialNamedF: func(n int, title string) string {
			return "（材料 " + itoa(n) + "：" + title + "）"
		},
		materialUnreadableF: func(reason string) string { return "正文不可读：" + reason },
		debateHeading:       "分歧", debateOpen: "仍有分歧", debateSettled: "已谈拢", debateOutcome: "结果：",
	},
	"en": {
		points: "Key points", decisions: "Decisions", actions: "Action items", open: "Open questions",
		conclusions: "Core conclusions", decided: "Decided: ", references: "Referenced material",
		aiNote:             "AI-generated from the recording. Check anything important.",
		partial:            "The transcript was too long: its end is not in these minutes.",
		materialsTruncated: "Shared materials were trimmed to fit these minutes; open the referenced materials for full text.",
		listSep:            ", ",
		whoF:               func(s string) string { return " (" + s + ")" },
		whenF:              func(s string) string { return "When: " + s },
		whereF:             func(s string) string { return "Location: " + s },
		attendeesF:         func(s string) string { return "Attendees: " + s },
		ownerF:             func(s string) string { return s + ": " },
		byF:                func(s string) string { return " (" + s + ")" },
		photoF:             func(n int) string { return " (photo " + itoa(n) + ")" },
		materialF:          func(n int) string { return " (material " + itoa(n) + ")" },
		materialNamedF: func(n int, title string) string {
			return " (material " + itoa(n) + ": " + title + ")"
		},
		materialUnreadableF: func(reason string) string { return "content unavailable: " + reason },
		debateHeading:       "Disagreements", debateOpen: "still disagreed", debateSettled: "settled", debateOutcome: "Outcome: ",
	},
	"ja": {
		points: "要点", decisions: "決定事項", actions: "アクション項目", open: "未解決の質問",
		conclusions: "主な結論", decided: "決定：", references: "参照資料",
		aiNote:             "録音から AI が作成しました。重要な内容は確認してください。",
		partial:            "文字起こしが長すぎたため、最後の部分は議事録に入っていません。",
		materialsTruncated: "共有資料が長いため一部のみを議事録に反映しました。全文は参照資料を確認してください。",
		listSep:            "、",
		whoF:               func(s string) string { return "（" + s + "）" },
		whenF:              func(s string) string { return "日時：" + s },
		whereF:             func(s string) string { return "場所：" + s },
		attendeesF:         func(s string) string { return "参加者：" + s },
		ownerF:             func(s string) string { return s + "：" },
		byF:                func(s string) string { return "（" + s + "）" },
		photoF:             func(n int) string { return "（写真 " + itoa(n) + "）" },
		materialF:          func(n int) string { return "（資料 " + itoa(n) + "）" },
		materialNamedF: func(n int, title string) string {
			return "（資料 " + itoa(n) + "：" + title + "）"
		},
		materialUnreadableF: func(reason string) string { return "本文を取得できませんでした：" + reason },
		debateHeading:       "意見の相違", debateOpen: "未合意", debateSettled: "合意済み", debateOutcome: "結果：",
	},
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// minutesRenderOptions builds the algorithm render options for a language.
func minutesRenderOptions(lang string, clock func(float64) string, esc func(string) string, who func(minutesalgo.StoredPosition) string) minutesalgo.RenderOptions {
	lb := minuteLabelTable[langCode(lang)]
	opts := minutesalgo.RenderOptions{
		Labels: minutesalgo.RenderLabels{
			Points: lb.points, Decisions: lb.decisions, Actions: lb.actions, Open: lb.open,
			Conclusions: lb.conclusions, Decided: lb.decided, References: lb.references,
			AINote: lb.aiNote, Partial: lb.partial, MaterialsTruncated: lb.materialsTruncated,
			ListSep: lb.listSep,
			Who:     lb.whoF, When: lb.whenF, Where: lb.whereF, Attendees: lb.attendeesF,
			Owner: lb.ownerF, By: lb.byF, Photo: lb.photoF, Material: lb.materialF,
			MaterialNamed: lb.materialNamedF, MaterialUnreadable: lb.materialUnreadableF,
		},
		Clock:  clock,
		Escape: esc,
		Debate: minutesalgo.DebateRenderOptions{
			Labels: minutesalgo.DebateLabels{
				Heading:       lb.debateHeading,
				StatusOpen:    "（" + lb.debateOpen + "）",
				StatusSettled: "（" + lb.debateSettled + "）",
				Outcome:       lb.debateOutcome,
			},
			Clock: clock,
			Esc:   esc,
			Who:   who,
		},
	}
	return opts
}

// recapLabels are the kb-day-recap.* strings.
type recapLabelSet struct {
	titleF                                                                            func(string) string
	coversF                                                                           func(string, string) string
	gapF                                                                              func(string, string, string) string
	notRecordedF, asideF, ownerF, gapReasonF                                          func(string) string
	covers, soFar, listSep, meetings, outside, actions, partial                       string
	gapPaused, gapInterrupted, gapStopped, gapPending, gapLost, gapErased, gapUnknown string
}

var recapLabelTable = map[string]recapLabelSet{
	"zh-Hans": {
		covers: "时段：{from}–{to}", soFar: "（截至目前）", listSep: "、",
		meetings: "会议", outside: "会议以外", actions: "建议待办",
		partial: "这一天太长，中间有些时段没有整理进回顾。",
		titleF:  func(day string) string { return day + " 全天回顾" },
		coversF: func(from, to string) string {
			return strings.ReplaceAll(strings.ReplaceAll("时段：{from}–{to}", "{from}", from), "{to}", to)
		},
		gapF:         func(from, to, reason string) string { return from + "–" + to + "（" + reason + "）" },
		notRecordedF: func(gaps string) string { return "没有录到：" + gaps },
		asideF:       func(t string) string { return "（" + t + "）" },
		ownerF:       func(w string) string { return w + "：" },
		gapReasonF:   func(r string) string { return recapGapReasonZH[r] },
		gapPaused:    "暂停", gapInterrupted: "被打断", gapStopped: "停止", gapPending: "还没传完",
		gapLost: "丢失", gapErased: "已擦除", gapUnknown: "原因不明",
	},
	"en": {
		covers: "Recorded: {from}–{to}", soFar: " (so far)", listSep: ", ",
		meetings: "Meetings", outside: "Outside meetings", actions: "Suggested to-dos",
		partial: "This day was too long: some of its middle is not in this recap.",
		titleF:  func(day string) string { return "Day recap · " + day },
		coversF: func(from, to string) string {
			return strings.ReplaceAll(strings.ReplaceAll("Recorded: {from}–{to}", "{from}", from), "{to}", to)
		},
		gapF:         func(from, to, reason string) string { return from + "–" + to + " (" + reason + ")" },
		notRecordedF: func(gaps string) string { return "Not recorded: " + gaps },
		asideF:       func(t string) string { return " (" + t + ")" },
		ownerF:       func(w string) string { return w + ": " },
		gapReasonF:   func(r string) string { return recapGapReasonEN[r] },
		gapPaused:    "paused", gapInterrupted: "interrupted", gapStopped: "stopped", gapPending: "not uploaded yet",
		gapLost: "lost", gapErased: "erased", gapUnknown: "reason unknown",
	},
	"ja": {
		covers: "時間帯：{from}–{to}", soFar: "（現時点まで）", listSep: "、",
		meetings: "会議", outside: "会議以外", actions: "提案されたToDo",
		partial: "この日は長すぎたため、途中の一部の時間帯はまとめに入っていません。",
		titleF:  func(day string) string { return day + " の1日のまとめ" },
		coversF: func(from, to string) string {
			return strings.ReplaceAll(strings.ReplaceAll("時間帯：{from}–{to}", "{from}", from), "{to}", to)
		},
		gapF:         func(from, to, reason string) string { return from + "–" + to + "（" + reason + "）" },
		notRecordedF: func(gaps string) string { return "録音なし：" + gaps },
		asideF:       func(t string) string { return "（" + t + "）" },
		ownerF:       func(w string) string { return w + "：" },
		gapReasonF:   func(r string) string { return recapGapReasonJA[r] },
		gapPaused:    "一時停止", gapInterrupted: "中断", gapStopped: "停止", gapPending: "未アップロード",
		gapLost: "消失", gapErased: "消去済み", gapUnknown: "原因不明",
	},
}

var recapGapReasonZH = map[string]string{
	"paused": "暂停", "interrupted": "被打断", "stopped": "停止", "pending": "还没传完",
	"lost": "丢失", "erased": "已擦除",
}
var recapGapReasonEN = map[string]string{
	"paused": "paused", "interrupted": "interrupted", "stopped": "stopped", "pending": "not uploaded yet",
	"lost": "lost", "erased": "erased",
}
var recapGapReasonJA = map[string]string{
	"paused": "一時停止", "interrupted": "中断", "stopped": "停止", "pending": "未アップロード",
	"lost": "消失", "erased": "消去済み",
}

// recapRenderOptions builds the recap render options for a language.
func recapRenderOptions(lang string, clock func(float64) string) recapalgo.RenderOptions {
	lb := recapLabelTable[langCode(lang)]
	reason := func(r recapalgo.GapReason) string {
		if v := lb.gapReasonF(string(r)); v != "" {
			return v
		}
		return string(r)
	}
	return recapalgo.RenderOptions{
		Labels: recapalgo.Labels{
			SoFar: lb.soFar, ListSep: lb.listSep, Meetings: lb.meetings, Outside: lb.outside,
			Actions: lb.actions, Partial: lb.partial,
			Title:       lb.titleF,
			Covers:      lb.coversF,
			Gap:         lb.gapF,
			NotRecorded: lb.notRecordedF,
			Aside:       lb.asideF,
			Owner:       lb.ownerF,
			GapReason:   reason,
		},
		Clock: clock,
	}
}
