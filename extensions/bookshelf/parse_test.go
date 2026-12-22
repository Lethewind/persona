package main

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDecodeText(t *testing.T) {
	cases := []struct {
		name, enc string
		raw       []byte
	}{
		{"utf8", "UTF-8", []byte("第一章 你好")},
		{"bom", "UTF-8", append([]byte{0xEF, 0xBB, 0xBF}, []byte("第一章 你好")...)},
		{"gbk", "GBK", gbk(t, "第一章 你好")},
		{"utf16", "UTF-16", []byte{0xFF, 0xFE, 0x2C, 0x7B, 0x00, 0x4E}}, // 第一
	}
	for _, c := range cases {
		got, enc, err := DecodeText(c.raw)
		if err != nil || enc != c.enc || !strings.HasPrefix(got, "第一") {
			t.Errorf("%s: %q %s %v", c.name, got, enc, err)
		}
	}
}

func TestParseTXTChineseGBK(t *testing.T) {
	text := zhNovel(3, 20)
	b, err := ParseTXT("/x/测试小说.txt", gbk(t, text))
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "测试小说" || b.Author != "张三" {
		t.Fatalf("title %q author %q", b.Title, b.Author)
	}
	// "开头" (the front matter: title, author) + 3 chapters
	if len(b.Chapters) != 4 || b.Chapters[0].Title != "开头" || b.Chapters[1].Title != "第一章 风起" || b.Chapters[3].Title != "第三章 风起" {
		t.Fatalf("chapters: %+v", titles(b))
	}
	if n := len(b.Chapters[2].Paragraphs); n != 20 {
		t.Fatalf("chapter 2 has %d paragraphs", n)
	}
	if p := b.Chapters[1].Paragraphs[0]; strings.HasPrefix(p, "　") {
		t.Fatalf("indent kept: %q", p)
	}
}

func TestParseTXTGutenbergStyle(t *testing.T) {
	var s strings.Builder
	s.WriteString("The Tale\n\nAuthor: Jane Roe\n\n")
	for c := 1; c <= 3; c++ {
		s.WriteString("CHAPTER " + []string{"", "I.", "II.", "III."}[c] + "\nA Name\n\n")
		for p := 0; p < 10; p++ {
			s.WriteString("It was a dark and stormy night, and the rain fell\nin torrents, except at occasional intervals.\n\n")
		}
	}
	b, err := ParseTXT("tale.txt", []byte(strings.ReplaceAll(s.String(), "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if b.Author != "Jane Roe" || len(b.Chapters) != 4 || b.Chapters[1].Title != "CHAPTER I. A Name" {
		t.Fatalf("author %q chapters %v", b.Author, titles(b))
	}
	if p := b.Chapters[1].Paragraphs[0]; p != "It was a dark and stormy night, and the rain fell in torrents, except at occasional intervals." {
		t.Fatalf("hard wrap not joined: %q", p)
	}
}

func TestParseTXTWithoutHeadings(t *testing.T) {
	text := strings.Repeat(strings.Repeat("没有章节的文字。", 100)+"\n", 40) // 32000 runes
	b, err := ParseTXT("a.txt", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Chapters) != 3 || b.Chapters[0].Title != "第 1 部分" {
		t.Fatalf("chapters %v", titles(b))
	}
}

func TestParseEPUB3(t *testing.T) {
	raw := makeEPUB3(t)
	b, err := ParseEPUB(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "古文三篇" || b.Author != "佚名" {
		t.Fatalf("meta %q %q", b.Title, b.Author)
	}
	want := []string{"桃花源记", "爱莲说", "陋室铭"}
	if got := titles(b); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chapters %v", got)
	}
	c1 := b.Chapters[0].Paragraphs
	if c1[0] != "晋太元中，武陵人捕鱼为业。缘溪行，忘路之远近。" || !strings.Contains(c1[1], "桃花林&夹岸") {
		t.Fatalf("chapter 1 %q", c1)
	}
	for _, p := range c1 {
		if strings.Contains(p, "不要") {
			t.Fatal("script text leaked")
		}
	}
	if got := b.Chapters[2].Paragraphs; len(got) != 2 || got[1] != "水不在深，有龙则灵。" {
		t.Fatalf("chapter 3 %q", got)
	}
	title, author, err := EpubMeta(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || title != "古文三篇" || author != "佚名" {
		t.Fatalf("EpubMeta %q %q %v", title, author, err)
	}
}

func TestParseEPUB2NCX(t *testing.T) {
	raw := makeEPUB2(t)
	b, err := ParseEPUB(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "Tiny Tales" || strings.Join(titles(b), "|") != "The Fox|The Crow" {
		t.Fatalf("%q %v", b.Title, titles(b))
	}
	if b.Chapters[0].Paragraphs[0] != "A fox saw some grapes." {
		t.Fatalf("%q", b.Chapters[0].Paragraphs)
	}
}

func TestParseEPUBBroken(t *testing.T) {
	if _, err := ParseEPUB(bytes.NewReader([]byte("not a zip")), 9); err == nil {
		t.Fatal("no error")
	}
}

func TestPaginate(t *testing.T) {
	c := Chapter{Title: "x", Paragraphs: []string{
		strings.Repeat("短", 100),
		strings.Repeat("长句子。", 400), // 1600 runes: cut across pages
		strings.Repeat("尾", 50),
	}}
	pages := Paginate(c, MeasureFor(600, 40))
	total := 0
	for i, p := range pages {
		for _, s := range p.Paragraphs {
			total += utf8.RuneCountInString(s)
		}
		if i > 0 && p.Start <= pages[i-1].Start {
			t.Fatalf("starts not increasing: %d", p.Start)
		}
	}
	if total != 1750 {
		t.Fatalf("lost text: %d", total)
	}
	// a cut inside the long paragraph lands after a sentence end, and the page after goes on without an indent
	if s := pages[0].Paragraphs[len(pages[0].Paragraphs)-1]; !strings.HasSuffix(s, "。") {
		t.Fatalf("cut mid-sentence: %q", s)
	}
	if !pages[1].Cont || strings.HasPrefix(pages[1].Text(), indent) || !strings.HasPrefix(pages[0].Text(), indent) {
		t.Fatalf("indents: %q / %q", clip(pages[0].Text(), 8), clip(pages[1].Text(), 8))
	}
	for i, p := range pages {
		if PageOf(pages, p.Start) != i || PageOf(pages, p.Start+1) != i {
			t.Fatalf("PageOf(%d)", p.Start)
		}
	}
	if got := Paginate(Chapter{}, MeasureFor(600, 40)); len(got) != 1 {
		t.Fatalf("empty chapter: %d pages", len(got))
	}
}

func TestCleanParagraph(t *testing.T) {
	cases := map[string]string{
		"缘溪行，\n  忘路之远近。": "缘溪行，忘路之远近。",
		"a  fox\n saw":   "a fox saw",
		"　　缩进":           "缩进",
		"中文 English 混排":  "中文 English 混排",
	}
	for in, want := range cases {
		if got := cleanParagraph(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}

func titles(b *Book) []string {
	var out []string
	for _, c := range b.Chapters {
		out = append(out, c.Title)
	}
	return out
}
