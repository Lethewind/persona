package screen

import (
	"os"
	"testing"
)

func TestPlain(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"❯ a draft\r\n", "❯ a draft\n"},
		{"\x1b[1;31mred\x1b[0m [0m\r", "red [0m"},
		{"\x1b]8;;https://example.com\x1b\\link\x1b]8;;\a", "link"},
		{"\x1b]0;\x1b[0mtitle\ax", "x"},
		{"a lone \x1b stays", "a lone \x1b stays"},
	} {
		if got := Plain(c.in); got != c.want {
			t.Errorf("Plain(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPlainDoesNotCopyPlainText(t *testing.T) {
	if n := testing.AllocsPerRun(100, func() { Plain("❯ a draft") }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

func BenchmarkScreenRead(b *testing.B) {
	for _, c := range []struct {
		name, file string
		read       func(string)
	}{
		{"codex/plain", "codex-0.163.0-empty-120.txt", func(s string) { ReadCodex(s) }},
		{"codex/colored", "codex-0.163.0-empty-120.ansi", func(s string) { ReadCodex(s) }},
		{"claude/plain", "claude-2.1.312-empty-162.txt", func(s string) { CheckClaude(s) }},
		{"claude/colored", "claude-2.1.312-empty-162.ansi", func(s string) { CheckClaude(s) }},
	} {
		b.Run(c.name, func(b *testing.B) {
			raw, err := os.ReadFile("testdata/" + c.file)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				c.read(string(raw))
			}
		})
	}
}
