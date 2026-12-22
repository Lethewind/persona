package main

import (
	"encoding/xml"
	"regexp"
	"strings"
)

var closeoutTag = regexp.MustCompile(`(?i)</closeout\s*>|<closeout(?:\s+(?:[^<>"']|"[^<"]*"|'[^<']*')*)?>`)

// parseCloseoutStatus reads the last complete closeout. Tag attributes use XML parsing; the body is free-form text.
func parseCloseoutStatus(reply string) (status, waiting, missing string, ok bool) {
	text := closeoutProse(reply)
	type block struct {
		opening, body string
	}
	var blocks []block
	var opening string
	var bodyStart int
	for _, bounds := range closeoutTag.FindAllStringIndex(text, -1) {
		tag := text[bounds[0]:bounds[1]]
		if strings.HasPrefix(tag, "</") {
			if opening != "" {
				blocks = append(blocks, block{opening: opening, body: text[bodyStart:bounds[0]]})
				opening = ""
			}
		} else if !strings.HasSuffix(tag, "/>") {
			opening, bodyStart = tag, bounds[1]
		}
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		token, err := xml.NewDecoder(strings.NewReader(blocks[i].opening)).Token()
		start, isStart := token.(xml.StartElement)
		if err != nil || !isStart {
			continue
		}
		status, waiting, missing = "", "", ""
		for _, attr := range start.Attr {
			if attr.Name.Space == "" && strings.EqualFold(attr.Name.Local, "status") {
				status = strings.ToLower(strings.TrimSpace(attr.Value))
				if status == "not-done" {
					status = "not_done"
				}
				break
			}
		}
		for line := range strings.SplitSeq(blocks[i].body, "\n") {
			key, value, found := strings.Cut(line, ":")
			if !found {
				continue
			}
			value = strings.TrimSpace(value)
			switch strings.ToLower(value) {
			case "", "none", "n/a", "null", "-", "--", "无", "暂无":
				continue
			}
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "waiting":
				waiting = value
			case "missing":
				missing = value
			}
		}
		return status, waiting, missing, true
	}
	return "", "", "", false
}

func closeoutProse(reply string) string {
	var text strings.Builder
	var fence string
	for line := range strings.SplitAfterSeq(reply, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.TrimLeft(trimmed, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			rest := strings.TrimLeft(trimmed, trimmed[:1])
			if trimmed[0] != '`' || !strings.ContainsRune(rest, '`') {
				fence = trimmed[:len(trimmed)-len(rest)]
				continue
			}
		}
		if !strings.HasPrefix(trimmed, ">") {
			text.WriteString(withoutCodeSpans(line))
		}
	}
	return text.String()
}

// withoutCodeSpans drops single-line inline code spans (a run of backticks up to the next run of the same length) that
// contain a closeout tag, so a quoted example is not read as the reply's closeout. Other spans and unclosed runs stay.
func withoutCodeSpans(line string) string {
	var out strings.Builder
	for {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			break
		}
		n := len(line[start:]) - len(strings.TrimLeft(line[start:], "`"))
		end := -1
		for i := start + n; i < len(line); {
			j := strings.IndexByte(line[i:], '`')
			if j < 0 {
				break
			}
			j += i
			m := len(line[j:]) - len(strings.TrimLeft(line[j:], "`"))
			if m == n {
				end = j + m
				break
			}
			i = j + m
		}
		if end < 0 {
			out.WriteString(line[:start+n])
			line = line[start+n:]
			continue
		}
		if closeoutTag.MatchString(line[start:end]) {
			out.WriteString(line[:start])
		} else {
			out.WriteString(line[:end])
		}
		line = line[end:]
	}
	out.WriteString(line)
	return out.String()
}
