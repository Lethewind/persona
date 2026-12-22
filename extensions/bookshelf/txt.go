package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

// DecodeText turns a text file's bytes into UTF-8: UTF-8 (with or without BOM), UTF-16 with a BOM, else GBK
// (decoded as GB18030, its superset). It names the encoding it used.
func DecodeText(b []byte) (string, string, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:]), "UTF-8", nil
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		out, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(b)
		return string(out), "UTF-16", err
	case utf8.Valid(b):
		return string(b), "UTF-8", nil
	}
	out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(b)
	if err != nil {
		return "", "", fmt.Errorf("neither UTF-8 nor GBK: %w", err)
	}
	return string(out), "GBK", nil
}

var (
	// Chinese chapter headings: 第十二章 …, 第3回, 卷一, plus the usual front and back matter.
	zhHeading = regexp.MustCompile(`^(第[0-9０-９零〇一二三四五六七八九十百千万两]+[章节回卷集部篇幕](\s|$|[:：、.．]).*|第[0-9０-９零〇一二三四五六七八九十百千万两]+[章节回卷集部篇幕]|卷[0-9零〇一二三四五六七八九十百千]+(\s.*)?|(序章|序言|序|楔子|引子|前言|后记|尾声|番外.*|终章)(\s.*)?)$`)
	// English ones: CHAPTER I., Chapter 12, PART TWO, BOOK III.
	enHeading  = regexp.MustCompile(`(?i)^(chapter|part|book)\s+([0-9]+|[ivxlcdm]+|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b[.:]?(\s.*)?$`)
	authorLine = regexp.MustCompile(`(?i)^\s*(作者|著者|author|by)\s*[:：]?\s*(.{1,40})$`)
)

// chunkRunes: a text without chapter headings is cut into parts about this long.
const chunkRunes = 12000

// ParseTXT reads a plain-text book; the title is the file name.
func ParseTXT(name string, raw []byte) (*Book, error) {
	text, _, err := DecodeText(raw)
	if err != nil {
		return nil, err
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")

	b := &Book{Title: strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)), Format: "txt"}
	for i, l := range lines {
		if i > 40 {
			break
		}
		if m := authorLine.FindStringSubmatch(strings.TrimSpace(l)); m != nil && !strings.Contains(strings.ToLower(m[2]), "http") {
			b.Author = strings.TrimSpace(m[2])
			break
		}
	}

	paras := paragraphs(lines)
	var heads []int
	for i, p := range paras {
		if utf8.RuneCountInString(p) <= 40 && (zhHeading.MatchString(p) || enHeading.MatchString(p)) {
			heads = append(heads, i)
		}
	}
	if len(heads) >= 2 {
		if heads[0] > 0 {
			b.Chapters = append(b.Chapters, Chapter{Title: "开头", Paragraphs: paras[:heads[0]]})
		}
		for k, h := range heads {
			end := len(paras)
			if k+1 < len(heads) {
				end = heads[k+1]
			}
			title := paras[h]
			body := paras[h+1 : end]
			// "CHAPTER I." followed by its name on the next line
			if enHeading.MatchString(title) && len(body) > 0 && utf8.RuneCountInString(body[0]) <= 60 && !strings.ContainsAny(body[0], ".!?") {
				title += " " + body[0]
				body = body[1:]
			}
			b.Chapters = append(b.Chapters, Chapter{Title: title, Paragraphs: body})
		}
		return b, nil
	}
	b.Chapters = chunk(paras)
	return b, nil
}

// paragraphs: one paragraph a line, unless the text is hard-wrapped (Project Gutenberg's style: short lines,
// paragraphs between blank lines), when the lines between blank lines are joined.
func paragraphs(lines []string) []string {
	var nonEmpty, blank, long int
	for _, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			blank++
		default:
			nonEmpty++
			if utf8.RuneCountInString(t) > 90 {
				long++
			}
		}
	}
	wrapped := nonEmpty > 20 && blank*8 > nonEmpty && long*20 < nonEmpty
	var out []string
	var cur []string
	add := func() {
		if p := cleanParagraph(strings.Join(cur, "\n")); p != "" {
			out = append(out, p)
		}
		cur = nil
	}
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if !wrapped {
			cur = []string{t}
			add()
			continue
		}
		if t == "" {
			add()
			continue
		}
		cur = append(cur, t)
	}
	add()
	return out
}

// chunk cuts paragraphs into parts of about chunkRunes.
func chunk(paras []string) []Chapter {
	var out []Chapter
	var cur []string
	n := 0
	for _, p := range paras {
		cur = append(cur, p)
		n += utf8.RuneCountInString(p)
		if n >= chunkRunes {
			out = append(out, Chapter{Title: fmt.Sprintf("第 %d 部分", len(out)+1), Paragraphs: cur})
			cur, n = nil, 0
		}
	}
	if len(cur) > 0 || len(out) == 0 {
		out = append(out, Chapter{Title: fmt.Sprintf("第 %d 部分", len(out)+1), Paragraphs: cur})
	}
	return out
}
