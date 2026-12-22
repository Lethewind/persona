package proto

import (
	"regexp"
	"testing"
)

func TestWatchRegexMatchTrailingLineEndings(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		output  string
		want    bool
	}{
		{name: "exact single line", pattern: `^(finished|failed|done)$`, output: "finished", want: true},
		{name: "trailing LF from echo", pattern: `^(finished|failed|done)$`, output: "finished\n", want: true},
		{name: "trailing CRLF", pattern: `^(finished|failed|done)$`, output: "finished\r\n", want: true},
		{name: "lone CR ending", pattern: `^(finished|failed|done)$`, output: "finished\r", want: true},
		{name: "multiple trailing LF", pattern: `^(finished|failed|done)$`, output: "finished\n\n", want: true},
		{name: "multiple trailing CRLF", pattern: `^(finished|failed|done)$`, output: "finished\r\n\r\n", want: true},
		{name: "unrelated trailing text still misses", pattern: `^finished$`, output: "finished\nok\n", want: false},
		{name: "leading line still requires multiline", pattern: `^finished$`, output: "ok\nfinished\n", want: false},
		{name: "multiline flag matches every LF line", pattern: `(?m)^(finished|failed)$`, output: "ok\nfinished\n", want: true},
		{name: "multiline flag tolerates CRLF", pattern: `(?m)^(finished|failed)$`, output: "ok\r\nfinished\r\n", want: true},
		{name: "multiline CRLF middle line", pattern: `(?m)^finished$`, output: "start\r\nfinished\r\nend\r\n", want: true},
		{name: "whole-output LF with trailing newline", pattern: `^step1\nfinished$`, output: "step1\nfinished\n", want: true},
		{name: "whole-output CRLF with trailing newline", pattern: `^step1\nfinished$`, output: "step1\r\nfinished\r\n", want: true},
		{name: "whole-output CRLF with multiple trailing newlines", pattern: `^step1\n(finished|failed)$`, output: "step1\r\nfinished\r\n\r\n", want: true},
		{name: "whole-output lone CR with trailing CR", pattern: `^step1\nfinished$`, output: "step1\rfinished\r", want: true},
		{name: "whole-output CRLF rejects extra line", pattern: `^step1\nfinished$`, output: "step1\r\nfinished\r\nextra\r\n", want: false},
		{name: "strict whole-string anchor still rejects multiline", pattern: `^finished$`, output: "ok\nfinished\n", want: false},
		{name: "explicit newline pattern still honored raw", pattern: `finished\n`, output: "finished\n", want: true},
		{name: "explicit newline pattern does not match bare line", pattern: `finished\n`, output: "finished", want: false},
		{name: "substring style unaffected", pattern: `failed`, output: "the job failed\n", want: true},
		{name: "alternation without anchors", pattern: `(?:success|failed)$`, output: "very-long-padding-failed\n", want: true},
		{name: "no match", pattern: `^(finished|failed)$`, output: "pending\n", want: false},
		{name: "empty output", pattern: `^$`, output: "", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			re := regexp.MustCompile(tc.pattern)
			if got := WatchRegexMatch(re, []byte(tc.output)); got != tc.want {
				t.Fatalf("WatchRegexMatch(%q, %q) = %v, want %v", tc.pattern, tc.output, got, tc.want)
			}
		})
	}
}

func TestWatchRegexMatchNil(t *testing.T) {
	if WatchRegexMatch(nil, []byte("finished\n")) {
		t.Fatal("nil regex must not match")
	}
}
