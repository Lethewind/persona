package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func fixture075(t *testing.T, name string, v *wire.View) {
	t.Helper()
	if dir := os.Getenv("JOURNAL075_DIR"); dir != "" {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "journal075-"+name+".json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// Reproduce aggregate timing and the six former runs with invented speech.
// The first turn lacks a note, then two isolated live labels punctuate video.
func evening075(day time.Time) []line {
	start := day.Add(23*time.Hour + 14*time.Minute + 38*time.Second)
	xs := denseLunch(start)
	var notes []*digestNote
	for i := range xs {
		if xs[i].Note != nil {
			notes = append(notes, xs[i].Note)
		}
		xs[i].Note = nil
		xs[i].At = start.UnixMilli() + int64(i)*2305000/326
		xs[i].End = start.UnixMilli() + int64(i+1)*2305000/326
	}
	for j, n := range notes {
		i := 1 + j*10
		n.Scene = "video"
		if i == 61 || i == 141 {
			n.Scene = "live"
		}
		n.Keys = nil
		for _, x := range xs[i : i+10] {
			n.Keys = append(n.Keys, x.Key)
		}
		xs[i].Note = n
	}
	return xs
}

func Test075ContinuousMedia(t *testing.T) {
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.models, s.host, s.cfg.Summarize = true, h, true
	day := todayInZone(zoneOf("Asia/Shanghai")).AddDate(0, 0, -1)
	xs := evening075(day)
	var prior []int
	last, scene := 0, ""
	for i, x := range xs {
		if x.Note != nil && scene != x.Note.Scene {
			prior = append(prior, i-last)
			last, scene = i, x.Note.Scene
		}
		saveSyntheticLine(t, s, x)
	}
	prior = append(prior, len(xs)-last)
	if !slices.Equal(prior, []int{1, 60, 10, 70, 10, 175}) {
		t.Fatal(prior)
	}
	gs, err := s.day(day)
	if err != nil || len(gs) != 1 {
		t.Fatal("jitter", err, len(gs))
	}
	g := gs[0]
	if len(g.Notes) != 29 || g.Scene != "media" || g.Key != xs[0].Key || g.To-g.From != 2305000 {
		t.Fatal("scope or caution", g.Scene)
	}
	var sizes []int
	var ordered []string
	for _, c := range g.chapters() {
		sizes = append(sizes, len(c.Lines))
		for _, x := range c.Lines {
			ordered = append(ordered, x.Key)
		}
	}
	if !slices.Equal(g.keys(), ordered) || len(sizes) != 3 {
		t.Fatal("chapters", sizes)
	}
	if !s.likelyPlayback([]record{{Session: xs[0].Session, Speaker: "self", At: g.To + 3000, Text: "合成跟进内容"}}, digestNote{Scene: "chat"}) {
		t.Fatal("media review gate")
	}
	t.Logf("23:14:38–23:53:03: inferred runs %v -> 1 media episode, 326 ordered lines, 29 notes, chapter lengths %v", prior, sizes)
	calls := 0
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		var turns []map[string]string
		if len(p.Messages) != 1 || p.Label != "rayneo-summary" || len(p.Models)+len(p.Candidates) != 0 || p.MaxTokens > 900 || p.TimeoutSeconds > 18 ||
			!strings.Contains(p.System, "chapter_titles") || json.Unmarshal([]byte(p.Messages[0].Content), &turns) != nil || len(turns) != 160 || turns[0]["章节序号"] != "1" || turns[159]["章节序号"] != "3" || strings.Contains(p.Messages[0].Content, xs[0].Key) {
			t.Fatal("model scope")
		}
		return wire.ModelCompleteResult{StopReason: "end_turn", Text: `{"title":"三项活动进展","summary":"核对安排和费用。","scene":"chat","chapter_titles":[{"ordinal":3,"title":"海岛轮渡费用"},{"ordinal":1,"title":"露台花园遮阳"}]}`}, nil
	}
	var detail *wire.View
	for _, platform := range []string{"android", "ios", "web"} {
		call := func(st, a string, values map[string]string) *wire.View {
			return journalCall(t, s, platform, st, a, values)
		}
		root := call("", "date", map[string]string{"date": day.Format(time.DateOnly)})
		if len(detailRows(root)) != 1 {
			t.Fatal(platform, "cards")
		}
		detail = call(jump(t, root, "detail"), "", nil)
		chapters := call(detail.State, "tab", map[string]string{"tab": "chapters"})
		if !strings.Contains(allText(chapters), "媒体内容仅供回顾") || len(chapters.Sections) != 4 || calls != 0 {
			t.Fatal("browse/risk")
		}
		if platform == "android" {
			fixture075(t, "evening-day", root)
			fixture075(t, "evening-summary", detail)
			fixture075(t, "evening-chapters", chapters)
		}
	}
	updated := readPage(t, s, detail.State, "recap")
	reloaded := readPage(t, s, updated.State, "")
	named := readRequest(t, s, reloaded.State, "tab", map[string]string{"tab": "chapters"})
	if calls != 1 || !strings.Contains(allText(named), "媒体内容仅供回顾") || named.Sections[1].Items[0].Title != "露台花园遮阳" || named.Sections[3].Items[0].Title != "海岛轮渡费用" {
		t.Fatal("recap naming", calls)
	}
	for i, c := range g.chapters() {
		r := named.Sections[i+1].Items[0]
		if r.Action.Values["chapter"] != c.Lines[0].Key || r.Subtitle != span(c.bounds(), day.Location()) {
			t.Fatal("changed range")
		}
	}
	t.Log("3 SDK platforms, 0 browsing model calls, explicit recap once; titles survived reopen with original keys, ranges and media warning")
}

func Test075EditsAndTransitions(t *testing.T) {
	xs := evening075(time.Now().Truncate(24 * time.Hour))
	prior := makeSegment(xs[61:71])
	edit := annotation{Label: "meeting", Through: xs[70].Key, Recap: &digestNote{Keys: prior.keys(), Summary: "旧版人工重总结"}}
	gs := episodes(xs, map[string]annotation{prior.Key: edit})
	if len(gs) != 3 || gs[1].Key != prior.Key || gs[1].Override != "meeting" || gs[1].summary() != "旧版人工重总结" || len(gs[1].Lines) != 10 || gs[0].Override != "" || gs[2].Override != "" {
		t.Fatal("manual boundary", len(gs))
	}
	for i, x := range xs {
		if x.Note != nil {
			x.Note.Scene = "chat"
			if i == 61 {
				x.Note.Scene = "live"
			}
			if i == 81 {
				x.Note.Scene = "video"
			}
			if i >= 151 {
				x.Note.Scene = "meeting"
			}
		}
	}
	gs = splitLines(xs)
	if len(gs) != 2 || gs[1].Key != xs[151].Key || gs[1].Scene != "meeting" || !playback(gs[0].Scene) {
		t.Fatal("weak guesses vs sustained scene", len(gs))
	}
	xs[151].Session = "ccddeeff"
	if len(splitLines(xs)) < 3 {
		t.Fatal("real session change ignored")
	}
}

func Test075ManualNamesAreOptional(t *testing.T) {
	g := makeSegment(syntheticLunch(time.Now()))
	cs := g.chapters()
	for _, bad := range []string{
		`null`, `"unstructured"`, `[{"ordinal":0,"title":"温室"}]`, `[{"ordinal":4,"title":"温室"}]`,
		`[{"ordinal":1,"title":"温室"},{"ordinal":1,"title":"育苗"}]`, `[{"ordinal":1,"title":"温室","start":23}]`,
		`[{"ordinal":1,"title":"温室 23:59"}]`, `[{"ordinal":1,"title":"温室 https://example.invalid"}]`,
		`[{"ordinal":1,"title":"外星采矿"}]`, `[{"ordinal":1,"title":"温室\n换行"}]`, `[{"ordinal":1,"title":"温室\\n换行"}]`, `[{"ordinal":2,"title":"合唱节"}]`,
	} {
		var n digestNote
		reply := fmt.Sprintf(`{"summary":"保留有效总结","chapter_titles":%s}`, bad)
		if !decodeRecap(reply, &n, recapInput{chapters: cs, covered: map[int]bool{1: true, 3: true}}) || n.Summary != "保留有效总结" || len(n.ChapterNames) != 0 {
			t.Fatal("malformed optional data", bad)
		}
		if decodeScene(reply, &n, nil) {
			t.Fatal("sync parser broadened")
		}
	}
	var n digestNote
	if decodeRecap(`{"summary":"ok","unknown":1}`, &n, recapInput{chapters: cs}) || decodeRecap(`{"summary":"ok","summary":"duplicate"}`, &n, recapInput{chapters: cs}) {
		t.Fatal("unexpected envelope")
	}
}

func Test075UniqueTitle(t *testing.T) {
	g := makeSegment(syntheticLunch(time.Now())[:20])
	c := chapter{Lines: g.Lines, Notes: []digestNote{{Title: "其他"}, {Title: "车辆调度"}, {Title: "温室番茄光照"}, {Title: "风筝制作"}}}
	if title := c.headline(); title != "温室番茄光照" {
		t.Fatal("lost informative unique title", title)
	}
}

func Test075ShortMediaIntroductions(t *testing.T) {
	xs := evening075(time.Now().Truncate(24 * time.Hour))
	for i := range xs {
		xs[i].Note = nil
	}
	xs[1].Text = "本期视频我们看看植物"
	xs[61].Text = "欢迎来到直播间"
	xs[71].Text = "本期视频我们介绍果树"
	xs[141].Text = "欢迎来到直播间"
	xs[151].Text = "本期视频我们再来看看育苗盘"
	if gs := splitLines(xs); len(gs) != 1 || !playback(gs[0].Scene) {
		t.Fatal("transient introductions", len(gs))
	}
}
