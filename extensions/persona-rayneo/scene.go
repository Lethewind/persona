package main

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

var sceneNames = map[string]string{"live": "直播", "video": "视频", "media": "媒体外放", "meeting": "会议", "chat": "交谈", "solo": "个人口述", "unknown": "待判断"}

func validScene(id string) bool { return sceneNames[id] != "" }
func playback(id string) bool   { return id == "live" || id == "video" || id == "media" }
func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n-1]) + "…"
	}
	return s
}

var liveClue = regexp.MustCompile("欢迎.{0,12}(进入|来到).{0,8}直播间|直播间的(家人|朋友|兄弟|观众|宝宝)|感谢.{0,20}(送的|送出|上舰|打赏).{0,12}(礼物|火箭|嘉年华|支持|飞机|鲜花|舰长|灯牌)|感谢.{0,14}(上舰|打赏)|弹幕(里|上|刷|扣)|新进来的.{0,10}(点|关注)|下播了.{0,5}(拜拜|明天见)")
var videoClue = regexp.MustCompile("本期视频(我们|将|来|带|到|聊|说)|这期视频(就到|我们|带大家)|下期视频(再见|我们)|欢迎(收看|回到).{0,12}(频道|节目)|片尾曲|前情提要|一键三连|记得点赞.{0,8}(订阅|收藏|转发)")
var softClues = []*regexp.Regexp{regexp.MustCompile("主播|直播间|下播|开播"), regexp.MustCompile("弹幕|公屏|水友"), regexp.MustCompile("点点关注|点个关注|粉丝团|小黄车|加个粉丝牌"), regexp.MustCompile("点赞|订阅|转发|收藏"), regexp.MustCompile("解说|镜头给到|欢迎收看|感谢收看|下期再见")}
var meetingClue = regexp.MustCompile("会议议程|我共享一下屏幕|今天的例会|会议纪要|下一个议题|例会开始")

// Anonymous narration is not evidence that the owner dictated a note.
func compatibleScene(id string, xs []line) bool {
	if id != "solo" {
		return validScene(id)
	}
	if len(xs) == 0 {
		return false
	}
	for _, x := range xs {
		if x.Speaker != "self" {
			return false
		}
	}
	return true
}

func detect(xs []line, ns []digestNote) (string, string) {
	var signals [5]bool
	self, other, meeting := 0, 0, 0
	for _, x := range xs {
		if x.Speaker == "self" {
			self++
		} else if x.Speaker != "" && x.Speaker != "mixed" && x.Speaker != "unknown" {
			other++
		}
		// All current phrase clues contain Han text. Avoid repeatedly
		// scanning large ASCII-only transcripts with each expression.
		if len(x.Text) == utf8.RuneCountInString(x.Text) {
			continue
		}
		if liveClue.MatchString(x.Text) {
			return "live", "有面向直播间观众的用语"
		}
		if videoClue.MatchString(x.Text) {
			return "video", "有节目或视频播报用语"
		}
		for i, r := range softClues {
			if r.MatchString(x.Text) {
				signals[i] = true
			}
		}
		if meetingClue.MatchString(x.Text) {
			meeting++
		}
	}
	hits := 0
	for _, v := range signals {
		if v {
			hits++
		}
	}
	if hits >= 2 && self == 0 {
		return "media", "相邻片段有多种面向观众的用语"
	}
	media := ""
	for _, n := range ns {
		if playback(n.Scene) {
			if media != "" && media != n.Scene {
				return "media", "片段包含不同的媒体来源推测，来源未核实"
			}
			media = n.Scene
		}
	}
	if media != "" {
		return media, "摘要模型从语境判断，来源未核实"
	}
	if meeting > 0 {
		return "meeting", "出现例会或会议流程用语"
	}
	for _, n := range ns {
		if compatibleScene(n.Scene, xs) && n.Scene != "unknown" {
			return n.Scene, "根据片段语境推测"
		}
	}
	if self > 0 && other > 0 && len(xs) >= 3 {
		return "chat", "有本人和其他说话人的交替片段"
	}
	return "unknown", "缺少能区分环境对话和外放的证据"
}

// Never resubmit previous utterances for automatic processing. Only local
// signals within the same recording contribute to the review gate.
func (s *importer) likelyPlayback(rs []record, n digestNote) bool {
	if playback(n.Scene) {
		return true
	}
	var recent []line
	for _, r := range rs {
		recent = append(recent, line{At: r.At, Text: r.Text, Speaker: r.Speaker, Session: r.Session})
	}
	if scene, _ := detect(recent, nil); playback(scene) {
		return true
	}
	if s.archive() == "" {
		return false
	}
	days := map[string][]segment{}
	for _, r := range rs {
		if r.Session == "" {
			continue
		}
		t := time.UnixMilli(r.At).UTC()
		for _, d := range []time.Time{t.Truncate(24 * time.Hour), t.Add(-5 * time.Minute).Truncate(24 * time.Hour)} {
			k := d.Format(time.DateOnly)
			if _, ok := days[k]; !ok {
				gs, e := s.day(d)
				if e != nil {
					return true
				}
				days[k] = gs
			}
			for _, g := range days[k] {
				if g.Lines[0].Session != r.Session || g.From > r.At || g.To < r.At-5*60_000 {
					continue
				}
				if playback(g.Scene) {
					return true
				}
				for _, x := range g.Lines {
					if x.At >= r.At-5*60_000 && x.At < r.At {
						recent = append(recent, x)
					}
				}
			}
		}
	}
	scene, _ := detect(recent, nil)
	return playback(scene)
}

const scenePrompt = ` 输出严格 JSON，字段 summary 为中文具体摘要，title 为 16 字以内的具体主题，scene 仅能是 live（直播）、video（录播视频）、media（媒体外放）、meeting（会议）、chat（交谈）、solo（个人口述，仅全部发言都标为疑似本人时允许）、unknown（证据不足）。只根据实际说出的信息整理有依据的要点、分歧和结论。不要重复录音编号或罗列说话人代号。不确定时只简短说明能听清的内容。不可把背景声音、电视、主播的话归为机主观点。结合上下句判断，向观众致谢、弹幕互动等才支持直播，片头片尾可提示视频，仅多人、口语碎片或谈及直播都不足为证，宁选 unknown。匿名说话人连续讲述、有明显旁白和面向观众的节目结构时可选 media，单人说话不足以证明媒体来源。媒体场景的 items 必须为空。不要输出代码围栏。`

type sceneReply struct {
	Summary string `json:"summary"`
	Title   string `json:"title,omitempty"`
	Scene   string `json:"scene,omitempty"`
	Items   []clue `json:"items,omitempty"`
}

func decodeScene(raw string, n *digestNote, out *extraction) bool {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "\x60\x60\x60json\n") && strings.HasSuffix(text, "\n\x60\x60\x60") {
		text = strings.TrimSpace(text[8 : len(text)-3])
	}
	var a sceneReply
	if jsonv2.Unmarshal([]byte(text), &a, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(a.Summary) == "" || len(a.Items) > 3 || strings.ContainsRune(a.Summary, 0) || strings.ContainsRune(a.Title, 0) || (a.Scene != "" && !validScene(a.Scene)) {
		return false
	}
	if n != nil {
		*n = digestNote{Title: short(a.Title, 22), Scene: a.Scene, Summary: strings.TrimSpace(a.Summary)}
	}
	if out != nil {
		out.Summary = a.Summary
		out.Items = a.Items
		if playback(a.Scene) {
			out.Items = nil
		}
	}
	return true
}

func recapBudget(count int) int { return min(1600, 14000/count) }

// Explicit whole-segment analysis cannot write to the inbox or KB.
func recap(ctx context.Context, h hub, g segment) (*digestNote, bool) {
	if h == nil || len(g.Lines) == 0 {
		return nil, false
	}
	// Keep model input bounded even when the episode spans hours.
	count := min(160, len(g.Lines))
	texts := make([]map[string]string, 0, count)
	budget := recapBudget(count)
	sampled := count < len(g.Lines)
	chapters := g.chapters()
	naming := len(chapters) > 1 && len(chapters) <= maxRecapChapters
	covered := make(map[int]bool)
	input := recapInput{lines: g.Lines, chapters: chapters, covered: covered}
	chapterIndex, until := 0, len(chapters[0].Lines)
	for i := range count {
		index := i * (len(g.Lines) - 1) / max(1, count-1)
		x := g.Lines[index]
		if utf8.RuneCountInString(x.Text) > budget {
			sampled = true
		}
		turn := map[string]string{"说话人估计": record{Speaker: x.Speaker}.voiceLabel(), "转写": short(x.Text, budget)}
		if count >= 6 {
			turn["摘选序号"] = strconv.Itoa(i + 1)
			input.samples = append(input.samples, index)
		}
		if naming {
			for index >= until {
				chapterIndex++
				until += len(chapters[chapterIndex].Lines)
			}
			turn["章节序号"] = strconv.Itoa(chapterIndex + 1)
			covered[chapterIndex+1] = true
		}
		texts = append(texts, turn)
	}
	b, _ := json.Marshal(texts)
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	system := instructions + " 这是同一会话按时间排列的转写摘选，先用一句话概括主要话题，再按话题自然分段，合并重复内容。保留有依据的细节、时间、数字、分歧和变化，区分暂定与已确认的内容。不要假设摘选之间连续，证据不足的地方请明示。"
	if len(input.samples) > 0 {
		system += chapterPlanPrompt
	}
	if naming {
		system += chapterNamingPrompt
	}
	r, e := h.ModelComplete(ctx, wire.ModelCompleteParams{System: system, Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: string(b)}}, Label: "rayneo-summary", MaxTokens: 900, TimeoutSeconds: 18})
	n := new(digestNote)
	if e != nil || r.StopReason != "end_turn" || len(r.Text) > 8192 || !decodeRecap(r.Text, n, input) {
		return nil, false
	}
	// A title-only response refers to the displayed chapters, which may
	// already come from a previous explicit recap. Retain those anchors.
	if len(n.ChapterNames) > 0 && len(n.ChapterStarts) == 0 && g.savedCuts() != nil {
		n.ChapterStarts = slices.Clone(g.Recap.ChapterStarts)
		for _, c := range chapters {
			if _, ok := n.ChapterNames[c.anchor()]; !ok {
				n.ChapterNames[c.anchor()] = c.Title
			}
		}
	}
	if sampled {
		n.Summary = "基于会话摘选整理。\n\n" + n.Summary
	}
	if len(g.Lines) > 4096 {
		n.Coverage = g.coverage()
	} else {
		n.Keys = g.keys()
	}
	return n, true
}

func opening(text string) string {
	if len(text) == utf8.RuneCountInString(text) {
		return ""
	}
	switch {
	case strings.Contains(text, "欢迎") && liveClue.MatchString(text):
		return "live"
	case (strings.Contains(text, "本期视频") || strings.Contains(text, "欢迎") || strings.Contains(text, "这期视频")) && videoClue.MatchString(text):
		return "video"
	case strings.Contains(text, "今天的例会") || strings.Contains(text, "例会开始") || strings.Contains(text, "我共享一下屏幕"):
		return "meeting"
	}
	return ""
}

// A model annotation describes one batch. Treat playback subtypes as
// one activity and wait for independent corroboration before changing it.
// An explicit recording introduction carries more weight than a label.
func sceneBoundaries(xs []line) []bool {
	cuts := make([]bool, len(xs))
	if len(xs) < 2 {
		return cuts
	}
	keys := make(map[string]bool, len(xs))
	for _, x := range xs {
		keys[x.Key] = true
	}
	// A short burst of alternating introductions can be a quotation
	// or a clip inside one program. Keep the playback warning either way.
	openers := make([]string, len(xs))
	next := len(xs) - 1
	for i := len(xs) - 1; i >= 0; i-- {
		scene := opening(xs[i].Text)
		if scene == "" {
			continue
		}
		if !playback(scene) || xs[next].End-xs[i].At >= 120000 {
			openers[i] = scene
		}
		next = i
	}
	var current, pending string
	var start, since, votes int
	for i, x := range xs {
		scene := openers[i]
		direct := scene != ""
		if !direct {
			if x.Note == nil {
				continue
			}
			n := x.Note
			if len(n.Keys) == 0 || !slices.Contains(n.Keys, x.Key) || slices.ContainsFunc(n.Keys, func(k string) bool { return !keys[k] }) {
				continue
			}
			scene = n.Scene
			if playback(scene) {
				scene = "media"
			}
			if scene != "media" && scene != "meeting" && scene != "chat" {
				pending = ""
				continue
			}
		}
		if scene == current || playback(scene) && playback(current) && (!direct || current == "media") {
			if direct {
				current = scene
			}
			pending = ""
			continue
		}
		at := i
		if !direct {
			// Two isolated labels separated by a stretch of unannotated
			// speech do not corroborate each other.
			if pending != scene || i-since > 24 || x.At-xs[since].At > 5*60_000 {
				pending, since, votes = scene, i, 1
				continue
			}
			votes++
			if votes < 3 && i-since < 8 && x.At-xs[since].At < 60000 {
				continue
			}
			at = since
		}
		pending = ""
		// Do not carve off the unclassified opening or a tiny tail. Session,
		// silence and explicit user boundaries are enforced independently.
		if (current != "" || direct) && at-start >= 3 && len(xs)-at >= 3 &&
			xs[at].At-xs[start].At >= 45000 && xs[len(xs)-1].End-xs[at].At >= 45000 {
			cuts[at] = true
			start = at
		}
		current = scene
	}
	return cuts
}
