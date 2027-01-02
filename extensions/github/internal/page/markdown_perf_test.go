package page

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

const (
	perfRoot = "https://github.com/o/r/blob/main/"
	perfDir  = perfRoot + "sub"
)

// plainCleanMarkdown is cleanMarkdown as it was: every pattern runs on every piece, one of them compiled each time.
func plainCleanMarkdown(text, base, root string) string {
	text = dropComments(text)
	defs := map[string]string{}
	for _, m := range mdRefDef.FindAllStringSubmatch(text, -1) {
		defs[strings.ToLower(m[1])] = m[2]
	}
	var out strings.Builder
	last := 0
	for _, loc := range mdFenced.FindAllStringIndex(text, -1) {
		out.WriteString(plainCleanProse(text[last:loc[0]], base, root, defs))
		out.WriteString(text[loc[0]:loc[1]])
		last = loc[1]
	}
	out.WriteString(plainCleanProse(text[last:], base, root, defs))
	return strings.TrimSpace(blankLines.ReplaceAllString(out.String(), "\n\n"))
}

func plainCleanProse(s, base, root string, defs map[string]string) string {
	s = mdRefDef.ReplaceAllString(s, "")
	s = htmlLink.ReplaceAllStringFunc(s, func(m string) string {
		g := htmlLink.FindStringSubmatch(m)
		words := strings.TrimSpace(htmlTag.ReplaceAllString(htmlImg.ReplaceAllStringFunc(g[2], imgAlt), ""))
		if words == "" {
			return ""
		}
		return "[" + words + "](" + g[1] + ")"
	})
	s = htmlImg.ReplaceAllStringFunc(s, imgAlt)
	s = htmlBreak.ReplaceAllString(s, "\n")
	s = htmlTag.ReplaceAllString(s, "")
	s = mdRefImg.ReplaceAllString(s, "$1")
	s = mdRefUse.ReplaceAllStringFunc(s, func(m string) string {
		g := mdRefUse.FindStringSubmatch(m)
		key := strings.ToLower(g[2])
		if key == "" {
			key = strings.ToLower(g[1])
		}
		if u, ok := defs[key]; ok {
			return "[" + g[1] + "](" + u + ")"
		}
		return m
	})
	s = mdImg.ReplaceAllStringFunc(s, func(m string) string {
		g := mdImg.FindStringSubmatch(m)
		alt := strings.TrimSpace(g[1])
		if u, ok := absolute(g[2], base, root); ok {
			return "[" + nonEmpty(alt, "图片") + "](" + u + ")"
		}
		return alt
	})
	s = regexp.MustCompile(`\[\[([^\]]*)\]\([^)]*\)\]`).ReplaceAllString(s, "[$1]")
	s = mdLinkFull.ReplaceAllStringFunc(s, func(m string) string {
		g := mdLinkFull.FindStringSubmatch(m)
		if u, ok := absolute(g[2], base, root); ok {
			return "[" + g[1] + "](" + u + ")"
		}
		return g[1]
	})
	return mdAuto.ReplaceAllStringFunc(s, func(m string) string {
		g := mdAuto.FindStringSubmatch(m)
		if u, ok := absolute(g[1], "", ""); ok {
			return "<" + u + ">"
		}
		return g[1]
	})
}

func TestCleanMarkdownMatchesPlain(t *testing.T) {
	same := func(text string) {
		t.Helper()
		if got, want := cleanMarkdown(text, perfDir, perfRoot), plainCleanMarkdown(text, perfDir, perfRoot); got != want {
			t.Fatalf("cleanMarkdown(%q) = %q, want %q", text, got, want)
		}
	}
	for _, text := range []string{
		"",
		"No definition, no link.",
		"[a]: https://x.example/a\n[x][a], [a][], [A][], [y][none] and ![i][a]",
		"[x][a]\n\n[a]: <https://x.example/a> \"title\"\n[a]: https://x.example/last\n",
		"[x][a]\n\n[a]:\n  https://x.example/next-line",
		"[x][a] `code`[a]: https://x.example/after-code", // starts a piece of prose, not a line
		"[x][a]\n[a]:`code`",                             // ends one
		"[x][a]\n[a]<!-- -->: https://x.example/comment", // a definition once the comment is out
		"`[a]: https://x.example/a` [x][a]\n```\n[b]: https://x.example/b\n```\n[x][b]",
		"See [x][a].\n\n [a]: https://x.example/a",
		"[x][1]\n\n[1]: https://x.example/1",
		"see [a]: b, arr[0]: 1, []: x, ]: and [x][a]",
		"[![build](https://img.example/b.svg)](https://ci.example/b) [![b](b.png)](../c.md) [[x](y)]",
		"[[](https://x.example/a)]",
		"[![b](https://img.example/b.svg)][ci]\n\n[ci]: https://ci.example/b",
		strings.Repeat("Use `ctx` and [x][a], not `err`; ", 40) + "\n[a]: https://x.example/a",
	} {
		same(text)
	}
	for indent := range 5 {
		same("[x][a]\n" + strings.Repeat(" ", indent) + "[a]: https://x.example/a\n")
	}
	parts := []string{"[a]: https://x.example/a\n", "   [b]:\n https://x.example/b \"t\"\n", "[a]:", "]:", "[a]", "[b][a]", "[x][]", "![i][a]",
		"[![b](https://i.example/b)](https://c.example)", "[[x](y)]", "[l](../d.md)", "<a href=\"https://x.example\">w</a>", "<img src='a' alt='alt'>",
		"<br>", "<https://x.example/q>", "`c`", "```\n", "~~~\n", "`", "\n", "\n\n\n", " ", "中文", "text", "<!-- ", "-->", "[", "]", "(", ")", ":", "\xff"}
	rng := rand.New(rand.NewSource(1))
	for range 4000 {
		var text strings.Builder
		for range 1 + rng.Intn(12) {
			text.WriteString(parts[rng.Intn(len(parts))])
		}
		same(text.String())
	}
}

// Text with no "]:" never runs the definition pattern: a nil one would panic.
func TestCleanMarkdownSkipsDefinitionPattern(t *testing.T) {
	refDef := mdRefDef
	defer func() {
		mdRefDef = refDef
		if r := recover(); r != nil {
			t.Errorf("the definition pattern ran: %v", r)
		}
	}()
	mdRefDef = nil
	cleanMarkdown("Plain words, `code` and [a link](a.md).", perfDir, perfRoot)
}

func TestCleanMarkdownCompilesNothing(t *testing.T) {
	const text = "Thanks, merging now."
	before := testing.AllocsPerRun(1000, func() { plainCleanMarkdown(text, perfDir, perfRoot) })
	got := testing.AllocsPerRun(1000, func() { cleanMarkdown(text, perfDir, perfRoot) })
	compile := testing.AllocsPerRun(10, func() { regexp.MustCompile(`\[\[([^\]]*)\]\([^)]*\)\]`) })
	if got > before-compile {
		t.Errorf("cleanMarkdown: %v allocations, %v when it compiled a pattern (%v) each time", got, before, compile)
	}
}

func BenchmarkCleanMarkdown(b *testing.B) {
	var body strings.Builder
	for i := range 60 {
		fmt.Fprintf(&body, "Step %d moves the cache 缓存 into the store, uses `cache.Get` and [link %d](../docs/a%d.md). ", i, i, i)
		if i%6 == 5 {
			body.WriteString("\n\n![screenshot](https://img.example/a.png)\n\n```sh\nmake test\n```\n\n")
		}
	}
	for _, bc := range []struct{ name, text string }{
		{"short", "Thanks, merging now."},
		{"comment", "Looks good, 但是这里再看一下: `store.Save` has no timeout.\n\nSee [the docs](https://example.com/docs)."},
		{"body", body.String()},
		{"body-with-definition", body.String() + "\n[1]: https://example.com/ref\n"},
		{"code-spans", strings.Repeat("Use `ctx` and `err`; ", 300)},
		{"definitions", strings.Repeat("[text][ref] and words\n[ref]: https://example.com/r\n", 100)},
		{"marks-without-definition", strings.Repeat("arr[0]: 1, `x`, arr[1]: 2\n", 100)},
		{"no-markup", strings.Repeat("Plain words in a long paragraph, 没有任何标记. ", 400)},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.SetBytes(int64(len(bc.text)))
			b.ReportAllocs()
			for b.Loop() {
				cleanMarkdown(bc.text, perfDir, perfRoot)
			}
		})
	}
}
