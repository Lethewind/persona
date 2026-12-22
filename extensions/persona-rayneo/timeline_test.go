package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func readRequest(t *testing.T, s *importer, state, action string, values map[string]string) *wire.View {
	t.Helper()
	req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "journal", Placement: "nav_page", UIVersion: 14, TZ: "Asia/Shanghai", State: state, Action: action, Values: values}}
	v, e := s.reader(t.Context(), req, action != "")
	if e != nil {
		t.Fatal(e)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	checkJournalNodes(t, v)
	if strings.Contains(v.State, "合成") {
		t.Fatal("text leaked in state")
	}
	return v
}
func readPage(t *testing.T, s *importer, state, action string) *wire.View {
	t.Helper()
	return readRequest(t, s, state, action, nil)
}
func actPage(t *testing.T, s *importer, state, action string, values map[string]string) *wire.ActionResult {
	t.Helper()
	req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "journal", Placement: "nav_page", UIVersion: 14, TZ: "Asia/Shanghai", State: state, Action: action, Values: values}}
	res, err := s.timelineAction(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.View == nil {
		t.Fatal("action returned no view")
	}
	if err := wire.Validate("ActionResult", res); err != nil {
		t.Fatal("invalid ActionResult:", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	checkJournalNodes(t, res.View)
	if strings.Contains(res.View.State, "合成") {
		t.Fatal("text leaked in state")
	}
	return res
}
func jump(t *testing.T, v *wire.View, id string) string {
	t.Helper()
	for _, ss := range v.Sections {
		for _, c := range ss.Items {
			if c.Action != nil && c.Action.ID == id && c.Action.Push != nil {
				return c.Action.Push.State
			}
		}
	}
	t.Fatal("missing navigation", id)
	return ""
}
func allText(v *wire.View) string {
	var b strings.Builder
	for _, ss := range v.Sections {
		b.WriteString(ss.Title)
		b.WriteByte('\n')
		b.WriteString(ss.Footer)
		b.WriteByte('\n')
		for _, c := range ss.Items {
			b.WriteString(c.Text)
			b.WriteByte('\n')
			b.WriteString(c.Title)
			b.WriteByte('\n')
			b.WriteString(c.Subtitle)
			b.WriteByte('\n')
			if c.Badge != nil {
				b.WriteString(c.Badge.Text)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}
func detailRows(v *wire.View) []wire.Component {
	var rows []wire.Component
	for _, ss := range v.Sections {
		for _, c := range ss.Items {
			if c.Type == "row" && c.Action != nil && c.Action.ID == "detail" {
				rows = append(rows, c)
			}
		}
	}
	return rows
}
func detailRowKeys(v *wire.View) []string {
	rows := detailRows(v)
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	return keys
}
func firstMore(v *wire.View) *wire.More {
	for i := range v.Sections {
		if v.Sections[i].More != nil {
			return v.Sections[i].More
		}
	}
	return nil
}
func pushState(v *wire.View, id string) (string, bool) {
	for _, ss := range v.Sections {
		for _, c := range ss.Items {
			if c.Type == "row" && c.Action != nil && c.Action.ID == id && c.Action.Push != nil {
				return c.Action.Push.State, true
			}
		}
	}
	return "", false
}

type rawEntry struct {
	who, text string
}

func parseRaw(v *wire.View) []rawEntry {
	var out []rawEntry
	for _, ss := range v.Sections {
		if ss.Key == "raw-head" {
			continue
		}
		for _, c := range ss.Items {
			if c.Type == "row" {
				continue
			}
			if c.Type == "text" && c.Style == "headline" {
				out = append(out, rawEntry{who: c.Text})
			} else if c.Type == "text" && len(out) > 0 {
				out[len(out)-1].text += c.Text
			}
		}
	}
	return out
}
func saveSyntheticLine(t *testing.T, s *importer, x line) {
	t.Helper()
	if err := saveLine(s.archive(), x); err != nil {
		t.Fatal(err)
	}
}
func TestTimelineFlows(t *testing.T) {
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.cfg.Summarize = true
	s.models = true
	s.host = h
	z := zoneOf("Asia/Shanghai")
	now := time.Now().In(z)
	base := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, z)
	for i := 0; i < 15; i++ {
		at := base.Add(time.Duration(i) * time.Second).UnixMilli()
		x := line{Key: hashID(fmt.Sprint(i)), At: at, End: at + 200, Text: fmt.Sprintf("合成转写第%d行", i), Speaker: []string{"self", "A", "mixed", "unknown"}[i%4], Session: "11223344"}
		if i == 14 {
			x.Text = strings.Repeat("文", 2800)
		}
		for range 2 {
			if e := saveLine(s.archive(), x); e != nil {
				t.Fatal(e)
			}
		}
		if f, e := os.Stat(filepath.Join(s.archive(), localDay(at, time.UTC), x.Key+".json")); e != nil || f.Mode().Perm() != 0600 {
			t.Fatal("unsafe mode")
		}
	}
	v := readPage(t, s, "", "")
	if len(v.Sections) != 2 || len(v.Sections[0].Items) != 2 || len(detailRows(v)) != 1 {
		t.Fatal("wrong day layout")
	}
	if v.Filter == nil || v.Filter.Name != "date" || v.Filter.Action.ID != "date" {
		t.Fatal("missing native date filter")
	}
	if v.Sections[0].Items[0].Style != "title" || v.Sections[0].Items[1].Badge == nil || v.Sections[0].Items[1].Badge.Text == "" || !strings.Contains(allText(v), v.Sections[0].Items[1].Badge.Text) {
		t.Fatal("missing time block or scene")
	}
	if strings.Contains(allText(v), "上一页") || strings.Contains(allText(v), "下一页") || strings.Contains(allText(v), "第 1 /") {
		t.Fatal("page buttons remain")
	}
	detail := readPage(t, s, jump(t, v, "detail"), "")
	if len(detail.Sections) < 3 {
		t.Fatal("missing detail sections")
	}
	readPage(t, s, detail.State, "edit_scene")
	raw := readPage(t, s, jump(t, detail, "raw"), "")
	if raw.Sections[0].Key != "raw-head" || len(raw.Sections[0].Items) != 1 {
		t.Fatal("raw header")
	}
	entries := parseRaw(raw)
	if len(entries) != 12 {
		t.Fatal("wrong initial raw page", len(entries))
	}
	for i, label := range []string{"我", "others · A", "多人重叠", "未辨认"} {
		if !strings.Contains(entries[i].who, label) {
			t.Fatal("speaker", i, entries[i].who)
		}
		if entries[i].text != fmt.Sprintf("合成转写第%d行", i) {
			t.Fatal("raw text", i)
		}
	}
	if firstMore(raw) == nil || firstMore(raw).Action.ID != "more" {
		t.Fatal("raw more missing")
	}
	moreRes := actPage(t, s, raw.State, "more", nil)
	more := moreRes.View
	for i := range 2 {
		if raw.Sections[i].Key != more.Sections[i].Key || raw.Sections[i].Title != more.Sections[i].Title || !reflect.DeepEqual(raw.Sections[i].Items, more.Sections[i].Items) {
			t.Fatal("raw more changed existing section", i)
		}
	}
	entries = parseRaw(more)
	if len(entries) != 15 || entries[14].text != strings.Repeat("文", 2800) {
		t.Fatal("lost long line", len(entries))
	}
	if firstMore(more) != nil || !strings.Contains(more.Sections[len(more.Sections)-1].Footer, "转写来源") {
		t.Fatal("raw end state")
	}
	prev := readPage(t, s, more.State, "prev")
	if len(parseRaw(prev)) != 15 {
		t.Fatal("stale prev shrank the snapshot")
	}
	readPage(t, s, detail.State, "mark_live")
	dayAfter := readPage(t, s, "", "")
	dayRow := dayAfter.Sections[0].Items[1]
	if dayRow.Badge == nil || !strings.Contains(dayRow.Badge.Text, "直播") || !strings.Contains(dayRow.Subtitle, "直播") {
		t.Fatal("label not persisted", dayRow.Badge)
	}
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if p.Label != "rayneo-summary" || len(p.Models)+len(p.Candidates) != 0 {
			t.Fatal("model")
		}
		return wire.ModelCompleteResult{StopReason: "end_turn", Text: string(encode(sceneReply{Title: "合成主题", Summary: "合成摘要", Scene: "meeting"}))}, nil
	}
	updated := readPage(t, s, detail.State, "recap")
	updatedText := allText(updated)
	if !strings.Contains(updated.Sections[0].Title, "直播") || !strings.Contains(updatedText, "合成摘要") || !strings.Contains(updatedText, "合成主题") {
		t.Fatal("explicit override lost")
	}
	readPage(t, s, detail.State, "mark_auto")
	yesterday := readPage(t, s, v.State, "earlier")
	if yesterday.Filter == nil || yesterday.Filter.Value != todayInZone(z).AddDate(0, 0, -1).Format(time.DateOnly) {
		t.Fatal("legacy earlier date")
	}
	if !strings.Contains(allText(yesterday), "这一天还没有同步的转写。") {
		t.Fatal("empty state")
	}
	today := readPage(t, s, yesterday.State, "today")
	if len(detailRows(today)) != 1 {
		t.Fatal("today did not restore")
	}
	copy := &importer{dir: s.dir, cfg: s.cfg}
	copy.cfg.Device = "synthetic-other"
	if strings.Contains(string(encode(readPage(t, copy, "", ""))), "合成") {
		t.Fatal("different device")
	}
	m := readPage(t, s, jump(t, v, "manage"), "")
	readPage(t, s, m.State, "purge")
	if _, err := os.Stat(s.archive()); !os.IsNotExist(err) {
		t.Fatal("purge")
	}
}
func todayInZone(z *time.Location) time.Time {
	now := time.Now().In(z)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, z)
}
func TestSceneInferenceAndSafeReview(t *testing.T) {
	for _, c := range []struct{ text, scene string }{{"欢迎来到直播间", "live"}, {"我今天看直播", "unknown"}, {"今天的例会", "meeting"}, {"本期视频聊绘画", "video"}, {"几个声音", "unknown"}} {
		if id, _ := detect([]line{{Text: c.text}}, nil); id != c.scene {
			t.Fatal(c, id)
		}
	}
	if scene, _ := detect([]line{{Text: "主播说"}, {Text: "点点关注"}}, nil); scene != "media" {
		t.Fatal(scene)
	}
	if scene, _ := detect([]line{{Speaker: "mixed"}, {Speaker: "A"}, {Speaker: "B"}}, nil); scene != "unknown" {
		t.Fatal(scene)
	}
	for _, reply := range []string{"live", "video", "media", "unknown"} {
		a := exampleRecord()
		a.At = time.Now().UnixMilli()
		a.End = a.At + 500
		a.Speaker = "self"
		a.Session = "aabb1122"
		a.Text = "我明天整理实验记录"
		if reply == "unknown" {
			a.Text += "，欢迎来到直播间"
		}
		s, h := fixture(t, a)
		s.dir = t.TempDir()
		s.statusEnabled = true
		s.cfg.Summarize = true
		s.cfg.Review = true
		s.models = true
		h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{StopReason: "end_turn", Text: string(encode(sceneReply{Summary: "环境片段", Scene: reply, Items: []clue{{1, "followup", a.Text}}}))}, nil
		}
		if _, e := s.run(t.Context(), h, false); e != nil {
			t.Fatal(e)
		}
		if len(h.docs) != 2 || len(s.inbox(time.Now()).Things) > 0 {
			t.Fatal("media became owner commitment")
		}
	}
}
func TestJournalDateBoundaries(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, z)
	root := t.TempDir()
	for i, m := range []int{-1, 0, 4, 10, 11, 1440} {
		at := day.Add(time.Duration(m) * time.Minute).UnixMilli()
		x := line{At: at, End: at + 80, Text: "模拟", Key: hashID(fmt.Sprint(i))}
		if m == 11 {
			x.Session = "12345678"
		}
		if err := saveLine(root, x); err != nil {
			t.Fatal(err)
		}
	}
	xs, e := dayLines(root, day)
	if e != nil || len(xs) != 4 || len(splitLines(xs)) != 3 {
		t.Fatal(e, len(xs), len(splitLines(xs)))
	}
	expireDays(root, day.AddDate(0, 0, 35))
	xs, e = dayLines(root, day)
	if e != nil || len(xs) != 0 {
		t.Fatal(e, len(xs))
	}
}
func TestJournalRejectBadStateAndNoSideEffects(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	for _, st := range []readerState{{Key: "../../.."}, {Day: "../"}, {Page: -1}, {Page: 100001}, {Offset: -1}, {Offset: 1000001}, {Mode: "bad"}, {Mode: "raw"}, {Key: "not-a-hex-key"}} {
		_, err := s.timeline(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{TZ: "Asia/Shanghai", State: ext.EncodeState(st)}})
		if err == nil {
			t.Fatal("invalid state accepted", st)
		}
	}
	var m wire.Manifest
	if e := json.Unmarshal(program().Manifest, &m); e != nil {
		t.Fatal(e)
	}
	if _, err := s.timelineAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: "purge"}}); err == nil {
		t.Fatal("unscoped purge")
	}
	_, err := s.timelineAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "journal", Placement: "nav_page", UIVersion: 14, TZ: "Asia/Shanghai", Action: "date", Values: map[string]string{"date": "bad"}}})
	var ee *ext.Error
	if !errors.As(err, &ee) || ee.Code != "invalid" {
		t.Fatal("invalid date accepted", err)
	}
}

func TestNoSoloWithoutSelf(t *testing.T) {
	for _, speaker := range []string{"A", "mixed", "unknown", "", "self"} {
		xs := []line{{Speaker: speaker, Key: "a"}, {Speaker: speaker, Key: "b"}}
		n := digestNote{Scene: "solo", Keys: []string{"a", "b"}}
		s, _ := detect(xs, []digestNote{n})
		if (s == "solo") != (speaker == "self") {
			t.Fatal(speaker, s)
		}
		g := segment{Lines: xs, Scene: "unknown"}
		g.apply(annotation{Recap: &n})
		if (g.Scene == "solo") != (speaker == "self") {
			t.Fatal(speaker, g.Scene)
		}
		g.apply(annotation{Label: "video"})
		if g.Scene != "video" {
			t.Fatal(g.Scene)
		}
	}
	if compatibleScene("solo", []line{{Speaker: "self"}, {Speaker: "A"}}) {
		t.Fatal("mixed")
	}
}
func TestSourceOnTranscript(t *testing.T) {
	z := time.UTC
	for _, id := range []string{"", "qwen", "local", "ark", "invalid"} {
		a := exampleRecord()
		a.Speaker, a.Session, a.ASR = "self", "1122aacc", id
		rs, ok := parseBatch(encode(map[string]any{"records": []record{a}}))
		if ok != (id != "invalid") {
			t.Fatal(id)
		}
		if !ok {
			continue
		}
		x := lineOf(wire.DeviceRelayDeviceID("test-device"), rs[0])
		v := new(wire.View)
		transcript(v, segment{Lines: []line{x}, From: x.At, To: x.End, Scene: "unknown"}, z, new(readerState))
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		entries := parseRaw(v)
		if len(entries) != 1 || !strings.Contains(entries[0].who, "我") || entries[0].text != a.Text {
			t.Fatal("raw speaker line", entries)
		}
		joined := allText(v)
		hasSource := strings.Contains(joined, "转写来源：")
		if id == "" && (hasSource || strings.Contains(joined, "千问") || strings.Contains(joined, "方舟") || strings.Contains(joined, "本机")) {
			t.Fatal("guessed old source")
		}
		if id != "" && (!hasSource || !strings.Contains(entries[0].who, asrLabel(id))) {
			t.Fatal(id, entries[0].who)
		}
	}
}

func TestJournalDayTimelineAndNativeMore(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	z := zoneOf("Asia/Shanghai")
	today := todayInZone(z)
	base := today.Add(8 * time.Hour)
	speakers := []string{"self", "A", "mixed", "unknown"}
	for i := 0; i < 20; i++ {
		at := base.Add(time.Duration(i) * 10 * time.Minute).UnixMilli()
		text := fmt.Sprintf("合成主题第%02d段的内容", i)
		if i == 5 {
			text = "今天的例会 合成主题第05段的内容"
		}
		saveSyntheticLine(t, s, line{Key: hashID(fmt.Sprintf("day-%d", i)), At: at, End: at + 30000, Text: text, Speaker: speakers[i%4], Session: "1122aabb"})
	}
	v := readPage(t, s, "", "")
	if v.Filter == nil || v.Filter.Name != "date" || v.Filter.Value != today.Format(time.DateOnly) || v.Filter.Action.ID != "date" || len(v.Filter.Choices) != timelineKeep {
		t.Fatal("native date filter")
	}
	if !slices.ContainsFunc(v.Filter.Choices, func(c wire.Choice) bool { return c.Value == today.Format(time.DateOnly) }) {
		t.Fatal("today missing from filter")
	}
	rows := detailRows(v)
	if len(rows) != segmentPage {
		t.Fatal("initial snapshot", len(rows))
	}
	for i := 0; i < segmentPage; i++ {
		sec := v.Sections[i]
		if len(sec.Items) != 2 || sec.Items[0].Style != "title" || sec.Items[1].Type != "row" {
			t.Fatal("time/topic section", i)
		}
		if !strings.Contains(sec.Items[0].Text, base.Add(time.Duration(i)*10*time.Minute).Format("15:04")) {
			t.Fatal("time block", i, sec.Items[0].Text)
		}
		if !strings.Contains(sec.Items[1].Title, fmt.Sprintf("第%02d段", i)) || sec.Items[1].Badge == nil {
			t.Fatal("topic row", i)
		}
		if i == 5 && !strings.Contains(sec.Items[1].Badge.Text, "会议") {
			t.Fatal("scene badge", sec.Items[1].Badge.Text)
		}
		if !strings.Contains(sec.Items[1].Subtitle, "条原文") || !strings.Contains(sec.Items[1].Subtitle, sec.Items[1].Badge.Text) {
			t.Fatal("topic subtitle", i)
		}
	}
	if v.Sections[len(v.Sections)-1].Key != "manage" || v.Sections[len(v.Sections)-1].Items[0].Key != "t-manage" {
		t.Fatal("stable management section")
	}
	if firstMore(v) == nil || firstMore(v).Action.ID != "more" || v.Sections[segmentPage-1].More == nil {
		t.Fatal("day more missing")
	}
	for _, bad := range []string{"上一页", "下一页", "第 1 /"} {
		if strings.Contains(allText(v), bad) {
			t.Fatal("page button remains", bad)
		}
	}
	cur := v
	seen := len(rows)
	for seen < 20 {
		res := actPage(t, s, cur.State, "more", nil)
		next := res.View
		nextKeys := detailRowKeys(next)
		prevKeys := detailRowKeys(cur)
		if len(nextKeys) <= len(prevKeys) || !slices.Equal(nextKeys[:len(prevKeys)], prevKeys) {
			t.Fatal("day more did not preserve the prefix")
		}
		for i := 0; i < len(prevKeys) && i < len(cur.Sections)-1; i++ {
			if cur.Sections[i].Key != next.Sections[i].Key || !reflect.DeepEqual(cur.Sections[i].Items, next.Sections[i].Items) {
				t.Fatal("day section identity changed", i)
			}
		}
		seen = len(nextKeys)
		cur = next
	}
	if firstMore(cur) != nil || len(detailRows(cur)) != 20 {
		t.Fatal("day more end")
	}
	for i, row := range detailRows(cur) {
		want := "t" + hashID(fmt.Sprintf("day-%d", i)) + "-topic"
		if row.Key != want || !strings.Contains(row.Title, fmt.Sprintf("第%02d段", i)) {
			t.Fatal("day order", i, row.Title)
		}
	}
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	res := actPage(t, s, cur.State, "date", map[string]string{"date": yesterday})
	if res.View.Filter == nil || res.View.Filter.Value != yesterday || len(res.View.Sections) != 2 || !strings.Contains(allText(res.View), "这一天还没有同步的转写。") {
		t.Fatal("date switch to empty day")
	}
	back := actPage(t, s, res.View.State, "date", map[string]string{"date": today.Format(time.DateOnly)})
	if back.View.Filter == nil || back.View.Filter.Value != today.Format(time.DateOnly) || len(detailRows(back.View)) != segmentPage {
		t.Fatal("date switch back")
	}
	for _, bad := range []string{"", "bad", today.AddDate(0, 0, 1).Format(time.DateOnly), today.AddDate(0, 0, -timelineKeep).Format(time.DateOnly)} {
		req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "journal", Placement: "nav_page", UIVersion: 14, TZ: "Asia/Shanghai", State: cur.State, Action: "date", Values: map[string]string{"date": bad}}}
		if result, err := s.timelineAction(t.Context(), req); err == nil || result != nil {
			t.Fatal("invalid date accepted", bad)
		}
	}
}

func TestJournalLongDayContinuation(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	z := zoneOf("Asia/Shanghai")
	today := todayInZone(z)
	base := today.Add(time.Hour)
	const total = 160
	var expected []string
	for i := 0; i < total; i++ {
		at := base.Add(time.Duration(i) * 6 * time.Minute).UnixMilli()
		key := hashID(fmt.Sprintf("longday-%03d", i))
		saveSyntheticLine(t, s, line{Key: key, At: at, End: at + 10000, Text: fmt.Sprintf("合成长日第%03d段", i), Speaker: "self", Session: "1122aabb"})
		expected = append(expected, "t"+key+"-topic")
	}
	cur := readPage(t, s, "", "")
	if len(detailRows(cur)) != segmentPage || firstMore(cur) == nil {
		t.Fatal("initial long day")
	}
	seen := map[string]bool{}
	var order []string
	add := func(keys []string) {
		for _, k := range keys {
			if seen[k] {
				t.Fatal("duplicate row", k)
			}
			seen[k] = true
			order = append(order, k)
		}
	}
	window := detailRowKeys(cur)
	add(window)
	tailSeen := false
	for guard := 0; guard < 100; guard++ {
		if firstMore(cur) != nil {
			res := actPage(t, s, cur.State, "more", nil)
			next := res.View
			nextKeys := detailRowKeys(next)
			if len(nextKeys) <= len(window) || !slices.Equal(nextKeys[:len(window)], window) {
				t.Fatal("long day more not stable")
			}
			add(nextKeys[len(window):])
			window, cur = nextKeys, next
			continue
		}
		if st, ok := pushState(cur, "interval"); ok {
			var state readerState
			if err := json.Unmarshal([]byte(st), &state); err != nil || state.Offset != len(order) {
				t.Fatal("bad continuation state", st, err, len(order))
			}
			next := readPage(t, s, st, "")
			nextKeys := detailRowKeys(next)
			if len(nextKeys) == 0 {
				t.Fatal("empty continuation")
			}
			add(nextKeys)
			window, cur = nextKeys, next
			tailSeen = true
			continue
		}
		break
	}
	if !tailSeen || !slices.Equal(order, expected) {
		t.Fatal("long day lost or reordered", len(order), tailSeen)
	}
}

func TestTranscriptProvenanceLongTurnsAndMore(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	z := zoneOf("Asia/Shanghai")
	today := todayInZone(z)
	base := today.Add(10 * time.Hour)
	longText := strings.Repeat("记", 2000) + strings.Repeat("z", 2000)
	if len([]rune(longText)) != 4000 {
		t.Fatal("fixture")
	}
	var expected []string
	var ats []int64
	for i := 0; i < 20; i++ {
		at := base.Add(time.Duration(i) * 5 * time.Second).UnixMilli()
		x := line{Key: hashID(fmt.Sprintf("raw-%02d", i)), At: at, End: at + 1000, Speaker: "self", Session: "1122aabb", ASR: "qwen", Text: fmt.Sprintf("合成逐句第%02d条", i)}
		switch i {
		case 0:
			x.ASR = "qwen"
		case 1:
			x.Speaker, x.ASR = "A", "ark"
		case 2:
			x.Speaker, x.ASR = "mixed", "local"
		case 3:
			x.Speaker, x.ASR = "unknown", ""
		case 5:
			x.ASR, x.Text = "local", longText
		}
		saveSyntheticLine(t, s, x)
		expected = append(expected, x.Text)
		ats = append(ats, at)
	}
	day := readPage(t, s, "", "")
	detail := readPage(t, s, jump(t, day, "detail"), "")
	raw := readPage(t, s, jump(t, detail, "raw"), "")
	entries := parseRaw(raw)
	if len(entries) != 12 {
		t.Fatal("initial raw snapshot", len(entries))
	}
	wantSpeakers := []struct{ text, source string }{
		{"我", "千问 3.1"},
		{"others · A", "方舟"},
		{"多人重叠", "本机"},
		{"未辨认", ""},
	}
	for i, want := range wantSpeakers {
		who := entries[i].who
		if !strings.Contains(who, want.text) || !strings.Contains(who, time.UnixMilli(ats[i]).In(z).Format("15:04:05")) {
			t.Fatal("speaker line", i, who)
		}
		if want.source == "" {
			if strings.Contains(who, "转写来源：") || strings.Contains(who, "千问") || strings.Contains(who, "方舟") || strings.Contains(who, "本机") {
				t.Fatal("guessed provenance", who)
			}
		} else if !strings.Contains(who, "转写来源："+want.source) {
			t.Fatal("missing provenance", i, who)
		}
	}
	if entries[5].text != longText {
		t.Fatal("long turn lost on first snapshot", len([]rune(entries[5].text)))
	}
	res := actPage(t, s, raw.State, "more", nil)
	more := res.View
	if len(more.Sections) <= len(raw.Sections) {
		t.Fatal("raw more did not append")
	}
	for i := range raw.Sections {
		if raw.Sections[i].Key != more.Sections[i].Key || raw.Sections[i].Title != more.Sections[i].Title || !reflect.DeepEqual(raw.Sections[i].Items, more.Sections[i].Items) {
			t.Fatal("raw more changed section", i)
		}
	}
	entries = parseRaw(more)
	if len(entries) != len(expected) {
		t.Fatal("raw more lines", len(entries))
	}
	for i, entry := range entries {
		if entry.text != expected[i] {
			t.Fatal("raw order or text lost", i, len([]rune(entry.text)))
		}
	}
	if entries[5].text != longText || len([]rune(entries[5].text)) != 4000 {
		t.Fatal("long turn lost after more")
	}
	if firstMore(more) != nil || !strings.Contains(more.Sections[len(more.Sections)-1].Footer, "转写来源") {
		t.Fatal("raw footer or more state")
	}
}

func TestTranscriptCapacityContinuation(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	z := zoneOf("Asia/Shanghai")
	today := todayInZone(z)
	base := today.Add(12 * time.Hour)
	const total = 60
	var expected []string
	for i := 0; i < total; i++ {
		at := base.Add(time.Duration(i) * 5 * time.Second).UnixMilli()
		text := fmt.Sprintf("%02d:", i) + strings.Repeat("字", 3997)
		expected = append(expected, text)
		saveSyntheticLine(t, s, line{Key: hashID(fmt.Sprintf("cap-%02d", i)), At: at, End: at + 1000, Speaker: "self", Session: "1122aabb", ASR: "qwen", Text: text})
	}
	day := readPage(t, s, "", "")
	detail := readPage(t, s, jump(t, day, "detail"), "")
	cur := readPage(t, s, jump(t, detail, "raw"), "")
	var collected []rawEntry
	check := func(v *wire.View, entries []rawEntry) {
		if len(entries) > total {
			t.Fatal("too many lines")
		}
		items := 0
		for _, sec := range v.Sections {
			items += len(sec.Items)
		}
		if items > wire.ItemsMost {
			t.Fatal("view exceeds item bound", items)
		}
	}
	window := parseRaw(cur)
	check(cur, window)
	collected = append(collected, window...)
	tailSeen := false
	for guard := 0; guard < 100; guard++ {
		if firstMore(cur) != nil {
			res := actPage(t, s, cur.State, "more", nil)
			next := res.View
			nextEntries := parseRaw(next)
			if len(nextEntries) <= len(window) || !reflect.DeepEqual(nextEntries[:len(window)], window) {
				t.Fatal("capacity more not stable")
			}
			check(next, nextEntries)
			collected = append(collected, nextEntries[len(window):]...)
			window, cur = nextEntries, next
			continue
		}
		if st, ok := pushState(cur, "interval"); ok {
			var state readerState
			if err := json.Unmarshal([]byte(st), &state); err != nil || state.Offset != len(collected) {
				t.Fatal("bad raw continuation state", st, err, len(collected))
			}
			next := readPage(t, s, st, "")
			nextEntries := parseRaw(next)
			if len(nextEntries) == 0 {
				t.Fatal("empty raw continuation")
			}
			check(next, nextEntries)
			collected = append(collected, nextEntries...)
			window, cur = nextEntries, next
			tailSeen = true
			continue
		}
		break
	}
	if !tailSeen || len(collected) != total {
		t.Fatal("capacity lost lines", len(collected), tailSeen)
	}
	for i, entry := range collected {
		if entry.text != expected[i] {
			t.Fatal("capacity order or text", i, len([]rune(entry.text)))
		}
	}
}

func TestNaturalOrderForEqualTimestamps(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	day := todayInZone(z)
	at := day.Add(10 * time.Hour).UnixMilli()
	root := t.TempDir()
	k1 := strings.Repeat("0", 63) + "1"
	k2 := strings.Repeat("0", 63) + "2"
	k3 := strings.Repeat("0", 63) + "3"
	k4 := strings.Repeat("0", 63) + "4"
	for _, x := range []line{
		{Key: k2, At: at, End: at + 100, Text: "乙"},
		{Key: k3, At: at, End: at + 100, Text: "丙"},
		{Key: k1, At: at, End: at + 500, Text: "甲"},
		{Key: k4, At: at - 100, End: at - 50, Text: "丁"},
	} {
		if err := saveLine(root, x); err != nil {
			t.Fatal(err)
		}
	}
	xs, err := dayLines(root, day)
	if err != nil || len(xs) != 4 {
		t.Fatal(err, len(xs))
	}
	want := []string{k4, k2, k3, k1}
	for i, key := range want {
		if xs[i].Key != key {
			t.Fatal("equal timestamp order", i, xs[i])
		}
	}
	v := new(wire.View)
	transcript(v, segment{Lines: []line{
		{Key: k1, At: at, End: at + 500, Text: "甲"},
		{Key: k3, At: at, End: at + 100, Text: "丙"},
		{Key: k2, At: at, End: at + 100, Text: "乙"},
	}, From: at, To: at + 500, Scene: "unknown"}, z, new(readerState))
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	entries := parseRaw(v)
	if len(entries) != 3 || entries[0].text != "乙" || entries[1].text != "丙" || entries[2].text != "甲" {
		t.Fatal("transcript natural order", entries)
	}
}
