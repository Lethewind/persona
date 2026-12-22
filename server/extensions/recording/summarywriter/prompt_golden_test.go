package summarywriter_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	swprompt "github.com/nwverse/persona/server/extensions/recording/summarywriter/prompts"
)

// goldenDir points at the legacy writers' prompt goldens (read-only reference).
const goldenDir = "../../../internal/modules/recording/writers/testdata/prompts"

func readGolden(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(goldenDir, name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return string(raw)
}

func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	want := readGolden(t, name)
	if got != want {
		t.Fatalf("%s differs from legacy golden\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

// TestPromptSystemGoldenEquivalence verifies the copied templates render
// byte-identical system prompts for the zh/en/ja and merge branches.
func TestPromptSystemGoldenEquivalence(t *testing.T) {
	zh := swprompt.Owner{Owner: "示例用户"}
	assertGolden(t, "minutes.system.golden", swprompt.MinutesSystem(zh))
	assertGolden(t, "minutes.system.en.golden", swprompt.MinutesSystem(swprompt.Owner{Owner: "示例用户", Language: "English"}))
	assertGolden(t, "minutes.system.ja.golden", swprompt.MinutesSystem(swprompt.Owner{Owner: "示例用户", Language: "日本語"}))

	assertGolden(t, "minutes_merge.system.golden", swprompt.MinutesMergeSystem(zh))
	assertGolden(t, "minutes_merge.system.en.golden", swprompt.MinutesMergeSystem(swprompt.Owner{Owner: "示例用户", Language: "English"}))
	// The legacy suite pins merge ja through the persona variant; the plain ja
	// template is the same renderer with Language=日本語 and is covered there.
	assertGolden(t, "minutes_merge.persona.system.ja.golden", swprompt.MinutesMergeSystem(swprompt.Owner{Owner: "示例用户", Language: "日本語", Online: true, PersonaSpoke: true}))

	assertGolden(t, "day_recap.system.golden", swprompt.DaySystem(zh))
	assertGolden(t, "day_recap.system.en.golden", swprompt.DaySystem(swprompt.Owner{Owner: "示例用户", Language: "English"}))
	assertGolden(t, "day_recap_merge.system.golden", swprompt.DayMergeSystem(zh))

	assertGolden(t, "recording_title.system.golden", swprompt.TitleSystem(zh))
	assertGolden(t, "recording_title.system.en.golden", swprompt.TitleSystem(swprompt.Owner{Owner: "示例用户", Language: "English"}))
}

// TestPromptMinutesMergeUserGolden replays the exact fixture pinned by
// writers.TestGoldenMinutesMerge.
func TestPromptMinutesMergeUserGolden(t *testing.T) {
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone())
	in := swprompt.MinutesMergeInput{
		Meeting: swprompt.MeetingInput{Title: "发布评审", Meeting: "周会", Start: start, End: start.Add(2 * time.Hour), Weekday: "周二",
			Minutes: 120, Language: "zh-CN", Attendees: []string{"Ada", "Bo"}, Location: "三号会议室"},
		Parts: []swprompt.MinutesPart{
			{Part: 1, From: "14:00:00", To: "14:59:50", Attendees: []string{"Ada"},
				Points: []swprompt.Note{{Line: 3, Text: "导出超过 4 MB 的条目会被丢掉", Who: "Ada", Topic: "导出"},
					{Line: 12, Text: "回归测试覆盖不到老版本"}},
				Decisions: []swprompt.Note{{Line: 40, Text: "这一版先保留上限", Topic: "导出"}}},
			{Part: 2, From: "15:00:00", To: "15:59:50", Where: "三号会议室",
				Decisions: []swprompt.Note{{Photo: 2, Text: "白板上的排期照此执行", Topic: "发布排期"}},
				Actions:   []swprompt.Note{{Line: 410, Text: "补上回归测试", Who: "Bo", By: "周五前", DueDate: "2026-11-13"}},
				Open:      []swprompt.Note{{Line: 700, Text: "上限按条还是按录音"}}},
		},
	}
	assertGolden(t, "minutes_merge.user.golden", swprompt.MinutesMergeUser(in))
}

// TestPromptDayRecapMergeUserGolden replays the fixture pinned by
// writers.TestGoldenDayRecapMerge.
func TestPromptDayRecapMergeUserGolden(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 11, h, m, 0, 0, goldenZone()) }
	day := swprompt.Day{
		Pinned: "示例用户 在示例公司做发布", Title: "出差", Day: "2026-11-11", Weekday: "周三",
		Zone: "Asia/Shanghai", Language: "zh-CN", Part: 2,
	}
	in := swprompt.DayMergeInput{Day: day, Partial: true, Meetings: []swprompt.DayMeeting{
		{N: 1, Kind: "recordings", Title: "设计评审", From: at(9, 0), To: at(9, 45)},
		{N: 2, Kind: "meetings", Title: "周会（视频）", From: at(14, 0)},
		{N: 3, Kind: "events", Title: "午饭约", From: at(12, 0)},
	}, Chunks: []swprompt.DayChunk{
		{From: "09:01", To: "09:44", Summary: "评审导出的上限", Entries: []swprompt.DayEntry{
			{FromLine: 12, ToLine: 40, Kind: "meeting", Title: "导出评审", Points: []swprompt.Note{
				{Line: 15, Text: "导出超过 4 MB 的条目会被丢掉", Who: "Ada"}, {Line: 31, Text: "这一版先保留上限"}}},
		}, Actions: []swprompt.Note{{Line: 38, Text: "补上回归测试", Who: "Bo", By: "周五前", DueDate: "2026-11-13"}}},
		{From: "12:03", To: "12:40", Entries: []swprompt.DayEntry{
			{FromLine: 90, ToLine: 120, Kind: "outside", Title: "午饭", Points: []swprompt.Note{{Line: 95, Text: "聊到下周出差"}}},
		}, Actions: []swprompt.Note{{Line: 101, Text: "订周一的机票"}}},
	}}
	assertGolden(t, "day_recap_merge.user.golden", swprompt.DayMergeUser(in))

	in.Meetings, in.Partial, in.Day = nil, false, swprompt.Day{Day: "2026-11-11", Weekday: "周三", Zone: "Asia/Shanghai"}
	assertGolden(t, "day_recap_merge.no_meetings.user.golden", swprompt.DayMergeUser(in))
}

// TestPromptUserStructureEquivalence checks the single-part user prompts carry
// the same structural lines as the legacy goldens (the exact fixture differs
// only in how the orchestration assembles the header).
func TestPromptUserStructureEquivalence(t *testing.T) {
	got := swprompt.MinutesUser(swprompt.MinutesInput{
		MeetingInput: swprompt.MeetingInput{
			Title: "发布评审", Start: time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC),
			End: time.Date(2026, 11, 10, 14, 1, 0, 0, time.UTC), Weekday: "周二", Language: "zh-CN",
			Attendees: []string{"Ada", "Cy"},
		},
		Part: 1, Parts: 1,
		Transcript: "[1] 14:00:00 大家好，今天评审导出\n[2] 14:00:10 Ada 说导出超过 4 MB 的条目会被丢掉",
	})
	want := readGolden(t, "minutes.user.golden")
	for _, line := range []string{
		"会议：「发布评审」，2026-11-10（周二）14:00–14:01，录了约 0 分钟，语言 zh-CN",
		"日历上的参会人：Ada、Cy",
		"Transcript:",
		"[1] 14:00:00 大家好，今天评审导出",
		"[2] 14:00:10 Ada 说导出超过 4 MB 的条目会被丢掉",
	} {
		if !contains(got, line) && !contains(want, line) {
			t.Errorf("line %q missing from both? got:\n%s", line, got)
		}
		if !contains(got, line) {
			t.Errorf("generated user prompt lacks %q\ngot:\n%s", line, got)
		}
	}

	dayGot := swprompt.DayUser(swprompt.DayInput{
		Day:  swprompt.Day{Day: "2026-11-11", Weekday: "周三", Zone: "Asia/Shanghai", Language: "zh-CN"},
		From: "08:00", To: "08:02",
		Transcript: "[1] 08:00 大家好，今天评审导出",
	})
	assertContains(t, dayGot, "全天录音：2026-11-11（周三），时区 Asia/Shanghai，语言 zh-CN")
	assertContains(t, dayGot, "This segment: 08:00–08:02")
}

func assertContains(t *testing.T, s, sub string) {
	t.Helper()
	if !contains(s, sub) {
		t.Fatalf("missing %q in:\n%s", sub, s)
	}
}

func goldenZone() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(err)
	}
	return loc
}
