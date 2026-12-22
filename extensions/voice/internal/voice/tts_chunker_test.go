package voice

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func feedChunker(c *ttsChunker, deltas ...string) []string {
	var out []string
	for _, d := range deltas {
		out = append(out, c.Push(d)...)
	}
	out = append(out, c.Flush()...)
	return out
}

func TestTTSChunkerChineseEarlyFirstCut(t *testing.T) {
	c := newTTSChunker(defaultTTSChunkerConfig())

	// Too short (< 6 CJK chars) at the first comma: should hold.
	if got := c.Push("好的，"); len(got) != 0 {
		t.Fatalf("expected short opening clause to wait, got %v", got)
	}
	if got := c.Push("我马上帮你查"); len(got) != 0 {
		t.Fatalf("expected wait before weak pause, got %v", got)
	}
	// Weak pause once >= 6 CJK chars: cuts early for fast first audio.
	first := c.Push("一下，")
	wantFirst := []string{"好的，我马上帮你查一下，"}
	if !slices.Equal(first, wantFirst) {
		t.Fatalf("first cut = %v, want %v", first, wantFirst)
	}

	// Later pieces do not cut on weak pauses below upper bound; they wait for sentence ends.
	if got := c.Push("然后把结果，包括细节；"); len(got) != 0 {
		t.Fatalf("expected later piece not to cut on weak pause, got %v", got)
	}
	second := c.Push("都告诉你。")
	wantSecond := []string{"然后把结果，包括细节；都告诉你。"}
	if !slices.Equal(second, wantSecond) {
		t.Fatalf("second cut = %v, want %v", second, wantSecond)
	}

	// From the third piece on, short sentences merge until laterMinUnits; the turn's end flushes them.
	if third := c.Push("还有别的事吗？"); len(third) != 0 {
		t.Fatalf("third cut = %v, want the short sentence held for the next one", third)
	}
	if rem, want := c.Flush(), []string{"还有别的事吗？"}; !slices.Equal(rem, want) {
		t.Fatalf("flush = %v, want %v", rem, want)
	}
}

func TestTTSChunkerChineseWeakPauseVariants(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantFirst string
		wantAll   []string
	}{
		{
			name:      "semicolon",
			in:        "这个功能已经上线了；你可以直接试试。",
			wantFirst: "这个功能已经上线了；",
			wantAll:   []string{"这个功能已经上线了；", "你可以直接试试。"},
		},
		{
			name:      "enumeration comma",
			in:        "苹果、香蕉、橘子、葡萄，都很新鲜。",
			wantFirst: "苹果、香蕉、橘子、",
			wantAll:   []string{"苹果、香蕉、橘子、", "葡萄，都很新鲜。"},
		},
		{
			name:      "colon after short word waits for next weak pause",
			in:        "注意：请先保存文件，然后再重启。",
			wantFirst: "注意：请先保存文件，",
			wantAll:   []string{"注意：请先保存文件，", "然后再重启。"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTTSChunker(defaultTTSChunkerConfig())
			got := feedChunker(c, tc.in)
			if len(got) == 0 || got[0] != tc.wantFirst {
				t.Fatalf("first piece = %v, want %q", got, tc.wantFirst)
			}
			if !slices.Equal(got, tc.wantAll) {
				t.Fatalf("all pieces = %v, want %v", got, tc.wantAll)
			}
		})
	}
}

func TestTTSChunkerEnglishEarlyFirstCut(t *testing.T) {
	c := newTTSChunker(defaultTTSChunkerConfig())

	// One-word opening before comma should NOT cut.
	if got := c.Push("Sure, "); len(got) != 0 {
		t.Fatalf("expected single word before comma to hold, got %v", got)
	}
	// Once a few words accumulate (>= 3 words = 6 units), weak pause cuts early.
	first := c.Push("let me check that for you, ")
	wantFirst := []string{"Sure, let me check that for you,"}
	if !slices.Equal(first, wantFirst) {
		t.Fatalf("first = %v, want %v", first, wantFirst)
	}
	// Later sentence with commas stays intact until period.
	rest := feedChunker(c, "and once I have the numbers, including totals, I will share them.")
	wantRest := []string{"and once I have the numbers, including totals, I will share them."}
	if !slices.Equal(rest, wantRest) {
		t.Fatalf("rest = %v, want %v", rest, wantRest)
	}
}

func TestTTSChunkerUpperLengthBoundWordAndCharBoundary(t *testing.T) {
	t.Run("english cuts at word boundary", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		in := "Let me tell you a very detailed story about the four changing seasons across the northern mountain valley."
		got := feedChunker(c, in)
		if len(got) < 2 {
			t.Fatalf("expected long punctuation-free opening to split, got %v", got)
		}
		// Rejoined text must preserve every word intact (no mid-word split).
		joined := strings.Join(got, " ")
		if joined != in {
			t.Fatalf("joined = %q, want %q (pieces=%v)", joined, in, got)
		}
	})

	t.Run("chinese cuts at rune boundary", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		in := strings.Repeat("测试语音分段效果", 15) // 120 CJK chars, no punctuation
		got := feedChunker(c, in)
		if len(got) < 2 {
			t.Fatalf("expected long CJK run to split, got %v", got)
		}
		for i, p := range got {
			if !utf8.ValidString(p) {
				t.Fatalf("piece %d is invalid UTF-8: %q", i, p)
			}
		}
		if strings.Join(got, "") != in {
			t.Fatalf("rejoined CJK text lost characters")
		}
	})
}

func TestTTSChunkerDecimalsAbbreviationsAndURLs(t *testing.T) {
	t.Run("decimals and numeric punctuation", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c, "Pi is 3.14159 and v1.2.3 costs 1,234.56 at 14:30.")
		want := []string{"Pi is 3.14159 and v1.2.3 costs 1,234.56 at 14:30."}
		if !slices.Equal(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	t.Run("streamed decimal across delta boundary", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		if got := c.Push("Pi is 3."); len(got) != 0 {
			t.Fatalf("should not split streamed decimal at trailing dot, got %#v", got)
		}
		got := feedChunker(c, "14 today. Next sentence.")
		want := []string{"Pi is 3.14 today.", "Next sentence."}
		if !slices.Equal(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	t.Run("common abbreviations not split", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c,
			"Ask Dr.", " Smith about Fig. 2 at 3 p.m. today. ",
			"Meet Mr. Jones at St. Mary's Ave. in the U.S. for e.g. audio, etc. tomorrow. Done.",
		)
		want := []string{
			"Ask Dr. Smith about Fig. 2 at 3 p.m. today.",
			"Meet Mr. Jones at St. Mary's Ave. in the U.S. for e.g. audio, etc. tomorrow.",
			"Done.",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	t.Run("bare and streamed URLs not split", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c,
			"See https://", "tts.example.com/v1/guide.html?", "lang=en&x=1", " for details. ", "All done.",
		)
		want := []string{
			"See https://tts.example.com/v1/guide.html?lang=en&x=1 for details.",
			"All done.",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("sentence ending dot after URL splits next sentence", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c, "Visit https://tts.example.com/docs. Next check the logs.")
		want := []string{"Visit https://tts.example.com/docs.", "Next check the logs."}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestTTSChunkerMarkdownCleanup(t *testing.T) {
	c := newTTSChunker(defaultTTSChunkerConfig())
	in := strings.Join([]string{
		"## Summary",
		"- Check **important** *details* and `config.json`.",
		"1. Open [the guide](https://tts.example.com/a.b?c=1) right now.",
		"2) Keep snake_case_name and 2 * 3 intact.",
		"```",
		"go test",
		"```",
		"---",
		"> Final note here.",
	}, "\n")
	got := feedChunker(c, in)
	want := []string{
		"Summary",
		"Check important details and config.json.",
		"Open the guide right now.",
		"Keep snake_case_name and 2 * 3 intact.",
		"go test",
		"Final note here.",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
}

func TestTTSChunkerStreamedMarkdownLink(t *testing.T) {
	c := newTTSChunker(defaultTTSChunkerConfig())
	got := feedChunker(c, "Read [our ", "guide](https://", "tts.example.com/a?", "x=1) today.", " Thanks!")
	want := []string{"Read our guide today.", "Thanks!"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestTTSChunkerFlushAndWhitespaceOnly(t *testing.T) {
	t.Run("whitespace and symbol only pieces dropped without consuming first cut", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		if got := c.Push("   \n\t\n---\n***\n"); len(got) != 0 {
			t.Fatalf("expected non-speakable input to be dropped, got %v", got)
		}
		// Early first cut must still trigger on the first real sentence.
		got := c.Push("好的，我马上帮你查一下，")
		want := []string{"好的，我马上帮你查一下，"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("flush loses nothing", func(t *testing.T) {
		for _, in := range []string{"Trailing fragment without period", "Value is 3.", "Ask Dr."} {
			c := newTTSChunker(defaultTTSChunkerConfig())
			got := feedChunker(c, in)
			want := []string{in}
			if !slices.Equal(got, want) {
				t.Fatalf("input %q: got %v, want %v", in, got, want)
			}
		}
	})

	t.Run("empty and whitespace flush returns nil", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		if got := feedChunker(c, "", "   ", "\n\t  "); len(got) != 0 {
			t.Fatalf("expected nil, got %v", got)
		}
	})

	t.Run("reset restarts first-clause mode", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		_ = feedChunker(c, "First sentence.")
		c.Reset()
		got := c.Push("好的，我马上帮你查一下，")
		want := []string{"好的，我马上帮你查一下，"}
		if !slices.Equal(got, want) {
			t.Fatalf("after Reset: got %v, want %v", got, want)
		}
	})
}

func TestTTSChunkerMarkdownLinkLabelsIntact(t *testing.T) {
	t.Run("weak pause inside link label does not sever link", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c, "Check out [Hello, world](https://tts.example.com/guide) now.")
		want := []string{"Check out Hello, world now."}
		if !slices.Equal(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	t.Run("strong punctuation mid-label does not sever link", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c, "See [What's new? User guide](https://tts.example.com/guide) today. Done.")
		want := []string{"See What's new? User guide today.", "Done."}
		if !slices.Equal(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	t.Run("streamed boundary inside label and between bracket and paren", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c, "Read [Click ", "here!]", "(https://tts.example.com/a?b=1) today. Thanks!")
		want := []string{"Read Click here! today.", "Thanks!"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	t.Run("length cap inside link label cuts before opening bracket", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := feedChunker(c, "Let me tell you a very detailed story about [the four changing seasons](https://tts.example.com/story) today.")
		for _, p := range got {
			if strings.Contains(p, "[") || strings.Contains(p, "tts.example.com") {
				t.Fatalf("link severed into piece %q (all=%#v)", p, got)
			}
		}
		if joined := strings.Join(got, " "); joined != "Let me tell you a very detailed story about the four changing seasons today." {
			t.Fatalf("joined = %q (pieces=%#v)", joined, got)
		}
	})

	t.Run("plain brackets not followed by paren still allow early cut", func(t *testing.T) {
		c := newTTSChunker(defaultTTSChunkerConfig())
		got := c.Push("[注意：请先保存文件，然后再继续] 谢谢。")
		if len(got) == 0 || !strings.HasPrefix(got[0], "[注意：请先保存文件，") {
			t.Fatalf("expected early weak cut inside plain non-link brackets, got %#v", got)
		}
	})
}

func TestTTSChunkerLaterPiecesGrow(t *testing.T) {
	c := newTTSChunker(ttsChunkerConfig{})
	var got []string
	for _, r := range "好的，我来看一下。测试已经跑完了。全部通过。没有失败的用例。日志我也看过了。可以合并了。还有别的事情吗？" {
		got = append(got, c.Push(string(r))...)
	}
	got = append(got, c.Flush()...)
	want := []string{
		"好的，我来看一下。",              // first piece: ends at the first sentence end (too short for an earlier cut)
		"测试已经跑完了。全部通过。没有失败的用例。",  // second: sentences merge until at least 12 units
		"日志我也看过了。可以合并了。还有别的事情吗？", // later: would merge to 30 units; the turn's end flushes it
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pieces = %q, want %q", got, want)
	}

	// A run-on piece past laterMaxUnits cuts at its last sentence end, not mid-sentence.
	c = newTTSChunker(ttsChunkerConfig{laterMinUnits: 40, laterMaxUnits: 45})
	c.Push("一二三四五六七八，")
	c.Push("一二三四五六七八九十一二三四五。")
	long := c.Push("一二三四五六七八九十一二三四五六七八九十。一二三四五六七八九十一二三四五六七八九十一二三四五六七八九十")
	if len(long) == 0 || !strings.HasSuffix(long[len(long)-1], "。") {
		t.Fatalf("pieces %q: the over-long piece should end at its last sentence end", long)
	}
}

// TestTTSChunkerWholePieceShape: for an endpoint that answers whole pieces, the first piece ends at the first weak
// pause after 4 units and holds at most 10 (10 CJK characters or 5 words), never inside a word or number, and the
// second grows to about 1.5 times the first; an endpoint that streams keeps today's shape. Fed one character at a
// time, as a model streams, and all at once.
func TestTTSChunkerWholePieceShape(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		whole  []string
		stream []string
	}{
		{
			name:   "chinese: a hard cut at 10 characters, the rest is the second piece",
			in:     "好的，我已经把会议纪要发到群里了。",
			whole:  []string{"好的，我已经把会议纪要", "发到群里了。"},
			stream: []string{"好的，我已经把会议纪要发到群里了。"},
		},
		{
			name:   "chinese: the first weak pause after 4 characters, the second to 1.5 times",
			in:     "我看了一下，明天上午十点有一个产品评审会，在三楼的大会议室，大概开一个小时。",
			whole:  []string{"我看了一下，", "明天上午十点有一个产品评审会，", "在三楼的大会议室，大概开一个小时。"},
			stream: []string{"我看了一下，明天上午十点有一个产品评审会，", "在三楼的大会议室，大概开一个小时。"},
		},
		{
			name:   "chinese: a pause under 4 characters does not cut",
			in:     "好的，马上查。明天上午十点有一个产品评审会。",
			whole:  []string{"好的，马上查。", "明天上午十点有一个产品评审会。"},
			stream: []string{"好的，马上查。", "明天上午十点有一个产品评审会。"},
		},
		{
			name:   "english: five words at most, cut between words",
			in:     "Sure, I checked the build on every machine and all of the tests passed. The report is in your inbox.",
			whole:  []string{"Sure, I checked the build", "on every machine and all of the tests passed.", "The report is in your inbox."},
			stream: []string{"Sure, I checked the build on every machine and all of the", "tests passed. The report is in your inbox."},
		},
		{
			name:   "english: a number with its symbol stays whole",
			in:     "This month we spent about $12,345.67 on servers, which is less than before.",
			whole:  []string{"This month we spent about", "$12,345.67 on servers, which is less than before."},
			stream: []string{"This month we spent about $12,345.67 on servers,", "which is less than before."},
		},
		{
			name:   "mixed: a Latin word that fits stays in the first piece",
			in:     "这个服务现在跑在Kubernetes上面，重启以后一切正常。",
			whole:  []string{"这个服务现在跑在Kubernetes", "上面，重启以后一切正常。"},
			stream: []string{"这个服务现在跑在Kubernetes上面，", "重启以后一切正常。"},
		},
		{
			name:   "mixed: the cut falls before a Latin word, not inside it",
			in:     "这个服务现在跑在了Kubernetes集群上，重启以后一切正常。",
			whole:  []string{"这个服务现在跑在了", "Kubernetes集群上，重启以后一切正常。"},
			stream: []string{"这个服务现在跑在了Kubernetes集群上，", "重启以后一切正常。"},
		},
		{
			name:   "mixed: the cut falls before a number and its symbol, not inside them",
			in:     "这个月服务器一共花了$12,345.67，比上个月少。",
			whole:  []string{"这个月服务器一共花了", "$12,345.67，比上个月少。"},
			stream: []string{"这个月服务器一共花了$12,345.67，", "比上个月少。"},
		},
		{
			name:   "mixed: a decimal is never split",
			in:     "这个数字是3.14159，后面还有很多位。",
			whole:  []string{"这个数字是3.14159，", "后面还有很多位。"},
			stream: []string{"这个数字是3.14159，", "后面还有很多位。"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, whole := range []bool{true, false} {
				want := tc.stream
				if whole {
					want = tc.whole
				}
				byRune := newTTSChunker(defaultTTSChunkerConfig())
				byRune.whole = whole
				var got []string
				for _, r := range tc.in {
					got = append(got, byRune.Push(string(r))...)
				}
				got = append(got, byRune.Flush()...)
				if !slices.Equal(got, want) {
					t.Errorf("whole %v, one character at a time: pieces %q, want %q", whole, got, want)
				}
				atOnce := newTTSChunker(defaultTTSChunkerConfig())
				atOnce.whole = whole
				if got := feedChunker(atOnce, tc.in); !slices.Equal(got, want) {
					t.Errorf("whole %v, all at once: pieces %q, want %q", whole, got, want)
				}
			}
		})
	}

	// A new turn starts over: its first piece is small again.
	c := newTTSChunker(defaultTTSChunkerConfig())
	c.whole = true
	feedChunker(c, "好的，我已经把会议纪要发到群里了。")
	c.Reset()
	if got, want := feedChunker(c, "我看了一下，明天上午十点有一个产品评审会。"), []string{"我看了一下，", "明天上午十点有一个产品评审会。"}; !slices.Equal(got, want) {
		t.Fatalf("after Reset: pieces %q, want %q", got, want)
	}
}

// TestTTSChunkerHardCutNeverSplitsAWord: a piece that outgrows its bound with no space or pause to cut at ends before
// the word it reached, for every bound, so Latin words and numbers inside unspaced CJK text stay whole.
func TestTTSChunkerHardCutNeverSplitsAWord(t *testing.T) {
	in := "我们的服务在Kubernetes集群里跑了12345个小时再加上3.75天总共用掉$1,280.50的预算然后迁到了OpenStack上面继续跑"
	words := []string{"Kubernetes", "12345", "3.75", "$1,280.50", "OpenStack"}
	for _, whole := range []bool{true, false} {
		for _, cfg := range []ttsChunkerConfig{
			defaultTTSChunkerConfig(),
			{firstMaxUnits: 7, wholeFirstMaxUnits: 7, maxUnits: 9, laterMaxUnits: 9},
			{firstMaxUnits: 8, wholeFirstMaxUnits: 8, maxUnits: 11, laterMaxUnits: 11},
			{firstMaxUnits: 12, wholeFirstMaxUnits: 12, maxUnits: 6, laterMaxUnits: 6},
		} {
			c := newTTSChunker(cfg)
			c.whole = whole
			var got []string
			for _, r := range in {
				got = append(got, c.Push(string(r))...)
			}
			got = append(got, c.Flush()...)
			if strings.Join(got, "") != in {
				t.Fatalf("whole %v, %+v: pieces %q lost text", whole, cfg, got)
			}
			if len(got) < 2 {
				t.Fatalf("whole %v, %+v: pieces %q: the bounds should have cut the text", whole, cfg, got)
			}
			at := 0
			for _, p := range got[:len(got)-1] {
				at += len(p)
				for _, w := range words {
					if start := strings.Index(in, w); start < at && at < start+len(w) {
						t.Fatalf("whole %v, %+v: pieces %q cut %q", whole, cfg, got, w)
					}
				}
			}
		}
	}
}

// chunkDeltas cuts text as a turn's chunker would, fed in the given deltas.
func chunkDeltas(whole bool, deltas ...string) []string {
	c := newTTSChunker(defaultTTSChunkerConfig())
	c.whole = whole
	var out []string
	for _, d := range deltas {
		out = append(out, c.Push(d)...)
	}
	return append(out, c.Flush()...)
}

// splitEvery cuts s into deltas of n characters, as a model streams.
func splitEvery(s string, n int) []string {
	var out []string
	runes := []rune(s)
	for i := 0; i < len(runes); i += n {
		out = append(out, string(runes[i:min(i+n, len(runes))]))
	}
	return out
}

// TestTTSChunkerStreamedURLStaysWhole: a URL streamed in small deltas is never cut after its scheme ("https:" or
// "https:/" at the end of what has arrived), or at a dot, also right after CJK text, in either shape.
func TestTTSChunkerStreamedURLStaysWhole(t *testing.T) {
	for _, in := range []string{"Visit https://example.com/docs today.", "打开https://example.com/docs看看吧。", "Please visit HTTP://example.com/a.b now."} {
		url := in[strings.Index(strings.ToLower(in), "http"):]
		url = url[:strings.IndexFunc(url, func(r rune) bool { return r == ' ' || r > 0x7f })]
		feeds := map[string][]string{"one character": splitEvery(in, 1), "three characters": splitEvery(in, 3)}
		if at := strings.Index(in, "://"); at > 0 {
			feeds["after the colon"] = []string{in[:at+1], in[at+1 : at+2], in[at+2:]}
			feeds["after the first slash"] = []string{in[:at+2], in[at+2:]}
		}
		for name, deltas := range feeds {
			for _, whole := range []bool{true, false} {
				got := chunkDeltas(whole, deltas...)
				if strings.Join(got, " ") != in && strings.Join(got, "") != in {
					t.Fatalf("%q by %s, whole %v: pieces %q lost text", in, name, whole, got)
				}
				for _, p := range got {
					if strings.Contains(url, p) || !strings.Contains(p, url) && strings.Contains(p, url[:4]) {
						t.Errorf("%q by %s, whole %v: pieces %q split the URL %q", in, name, whole, got, url)
					}
				}
			}
		}
	}
}

// TestTTSChunkerWholeSecondPieceFloor: after a very short first piece ("好。", a heading), the second piece of a
// whole-piece voice still reaches 8 units before a pause cuts it, instead of a 2-4 unit fragment that costs a request
// of its own and leaves the third piece the rest.
func TestTTSChunkerWholeSecondPieceFloor(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{
			in:   "好。是的，明天上午十点有一个产品评审会，在三楼的大会议室，大概开一个小时。下午两点你约了客户的电话，对方会先发一份报价单过来。",
			want: []string{"好。", "是的，明天上午十点有一个产品评审会，", "在三楼的大会议室，大概开一个小时。下午两点你约了客户的电话，对方会先发一份报价单过来。"},
		},
		{
			in:   "## 结论\n先说结果，明天上午十点的评审会照常开，地点在三楼。",
			want: []string{"结论", "先说结果，明天上午十点的评审会照常开，", "地点在三楼。"},
		},
		{
			in:   "OK. So, the build passed on every machine, and the report is ready.",
			want: []string{"OK.", "So, the build passed on every machine,", "and the report is ready."},
		},
	} {
		for name, deltas := range map[string][]string{"one character": splitEvery(tc.in, 1), "all at once": {tc.in}} {
			if got := chunkDeltas(true, deltas...); !slices.Equal(got, tc.want) {
				t.Errorf("%q, %s: pieces %q, want %q", tc.in, name, got, tc.want)
			}
		}
	}
}

// TestTTSChunkerHardCutKeepsWhatIsStuckToAWord: a hard cut never moves a closing bracket, quote or "%" to the next
// piece, never leaves an opening bracket or quote at the end of a piece, never splits a word glued with "_", "/" or
// "@", and never splits an emoji sequence, however the text arrives.
func TestTTSChunkerHardCutKeepsWhatIsStuckToAWord(t *testing.T) {
	cases := []struct {
		in    string
		whole bool
		want  []string
	}{
		{"一二三四五六七八九（甲）Kubernetes稳定运行", true, []string{"一二三四五六七八九（甲）", "Kubernetes稳定运行"}},
		{"一二三四五六七八50%abc测试一下", true, []string{"一二三四五六七八50%", "abc测试一下"}},
		{"一二三四五六七八九十（说明）后续内容", true, []string{"一二三四五六七八九十", "（说明）后续内容"}},
		{"一二三四五六七八九十《三体》后续内容", true, []string{"一二三四五六七八九十", "《三体》后续内容"}},
		{"一二三四五六七八九十「你好」后续内容", true, []string{"一二三四五六七八九十", "「你好」后续内容"}},
		{`一二三四五六七八九十"你好"后续内容`, true, []string{"一二三四五六七八九十", `"你好"后续内容`}},
		{"一二三四五六七八foo_bar后续内容", true, []string{"一二三四五六七八", "foo_bar后续内容"}},
		{"一二三四五六七八2026/12/11后续内容", true, []string{"一二三四五六七八", "2026/12/11后续内容"}},
		{"一二三四五六七八me@example.com后续内容", true, []string{"一二三四五六七八", "me@example.com后续内容"}},
		// A glued run that starts the piece ends between two of its words, not inside the one that passes the bound.
		{"foo_bar_baz_qux_quux_corge后续内容", true, []string{"foo_bar_baz_qux_quux_", "corge后续内容"}},
		{"（foo_bar_baz_qux_quux_corge）后续内容", true, []string{"（foo_bar_baz_qux_quux_", "corge）后续内容"}},
		// A streaming voice's first piece is cut after the character that passes 24 units: what closes it comes along.
		{strings.Repeat("一二三四五六七八", 3) + "（甲）后续内容", false, []string{strings.Repeat("一二三四五六七八", 3) + "（甲）", "后续内容"}},
		{strings.Repeat("一二三四五六七八", 3) + "九十%后续内容", false, []string{strings.Repeat("一二三四五六七八", 3) + "九", "十%后续内容"}},
	}
	for _, tc := range cases {
		for name, deltas := range map[string][]string{"one character": splitEvery(tc.in, 1), "three characters": splitEvery(tc.in, 3), "all at once": {tc.in}} {
			if got := chunkDeltas(tc.whole, deltas...); !slices.Equal(got, tc.want) {
				t.Errorf("%q, whole %v, %s: pieces %q, want %q", tc.in, tc.whole, name, got, tc.want)
			}
		}
	}

	// The 120-character cap of a first piece falls inside an emoji sequence (a family: four people joined by U+200D).
	family := "👨‍👩‍👧‍👦"
	in := strings.Repeat("好"+family+family+family, 8) + "。"
	for _, whole := range []bool{true, false} {
		for name, deltas := range map[string][]string{"one character": splitEvery(in, 1), "all at once": {in}} {
			got := chunkDeltas(whole, deltas...)
			if len(got) < 2 {
				t.Fatalf("whole %v, %s: pieces %q: the cap should have cut the text", whole, name, got)
			}
			for _, p := range got {
				if rest := strings.ReplaceAll(p, family, ""); strings.ContainsAny(rest, "‍👨👩👧👦") {
					t.Errorf("whole %v, %s: piece %q splits an emoji sequence", whole, name, p)
				}
			}
		}
	}
}
