package kb

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// foldReference is what fold is defined as: lowercased, then composed, whatever the text is made of.
func foldReference(s string) string { return norm.NFC.String(strings.ToLower(s)) }

// findTextReference is what newFindText found out about a text when it folded every text that is not plain ASCII;
// lower is the text folded.
func findTextReference(raw, lower string) (same bool, asciiChanges uint32) {
	if lower == raw {
		return true, 0
	}
	if len(lower) != len(raw) {
		return false, 0
	}
	for i := range len(raw) {
		if raw[i] == lower[i] {
			continue
		}
		if raw[i] < 'A' || raw[i] > 'Z' || lower[i] != raw[i]+('a'-'A') {
			return false, 0
		}
		asciiChanges |= 1 << (lower[i] - 'a')
	}
	return false, asciiChanges
}

// checkFoldParity runs millions of times, so it does without t.Helper; the failure names the text.
func checkFoldParity(t *testing.T, s string) {
	want := foldReference(s)
	if got := fold(s); got != want {
		t.Fatalf("fold(%+q) = %+q, want %+q", s, got, want)
	}
	same, changes := findTextReference(s, want)
	if tx := newFindText(fileStat{}, s); tx.raw != s || tx.same != same || tx.asciiChanges != changes {
		t.Fatalf("newFindText(%+q): same %v, changes %b; want %v, %b", s, tx.same, tx.asciiChanges, same, changes)
	}
}

// encodeAny is r in UTF-8's bit layout; unlike utf8.AppendRune it also writes the surrogates, which are not valid.
func encodeAny(r rune) string {
	if r >= 0xD800 && r <= 0xDFFF {
		return string([]byte{0xE0 | byte(r>>12), 0x80 | byte(r>>6)&0x3F, 0x80 | byte(r)&0x3F})
	}
	return string(r)
}

// Every rune, alone and beside what could combine with it or change it: an accent, the kana sound marks, the Hangul
// jamo, an ASCII capital, kana and an ideograph. Outside the first plane, where nothing is taken for granted, one
// text holds the neighbors.
func TestFoldParityForEveryRune(t *testing.T) {
	neighbors := []string{"\u0301", "\u0323", "\u3099", "\u309a", "\u1100", "\u1161", "\u11a8", "\uac00", "A", "z", "\u304b", "\u4e2d"}
	for plane := range rune(utf8.MaxRune>>16 + 1) {
		t.Run(fmt.Sprintf("plane %d", plane), func(t *testing.T) {
			t.Parallel()
			for r := plane << 16; r < (plane+1)<<16; r++ {
				s := encodeAny(r)
				checkFoldParity(t, s)
				if plane > 0 {
					checkFoldParity(t, "A"+s+"\u0301\u304b"+s+"\u3099"+s)
					continue
				}
				for _, n := range neighbors {
					checkFoldParity(t, s+n)
					checkFoldParity(t, "B"+n+s) // a text before the pair, which must not be cut between the two
				}
			}
		})
	}
}

// Bytes that are not UTF-8 become U+FFFD one by one, so none of them may pass for a rune.
func TestFoldParityForMalformedText(t *testing.T) {
	check := func(s string) {
		for _, in := range []string{s, "A" + s, s + "A", "\u4e2d" + s, s + "\u4e2d", "\u304b" + s + "\u3099", s + s} {
			checkFoldParity(t, in)
		}
	}
	edges := []byte{0x00, 'A', 0x7F, 0x80, 0xBF, 0xC0, 0xE4, 0xFF}
	for lead := 0x80; lead <= 0xFF; lead++ {
		check(string([]byte{byte(lead)}))
		for _, second := range edges {
			check(string([]byte{byte(lead), second}))
		}
	}
	for lead := 0xE0; lead <= 0xEF; lead++ {
		for second := range 256 {
			for _, third := range edges {
				checkFoldParity(t, string([]byte{byte(lead), byte(second), third}))
			}
		}
	}
	for _, s := range []string{
		"\xC0\x80", "\xC1\x81", "\xC1\xBF", "\xE0\x80\x80", "\xE0\x81\x81", "\xE0\x9F\xBF", "\xF0\x80\x80\x80", // overlong
		"\xF0\x84\xB8\xAD", "\xF0\x8F\xBF\xBF", // overlong in four bytes, the first of them U+4E2D
		"\xED\xA0\x80", "\xED\xAF\xBF", "\xED\xB0\x80", "\xED\xBF\xBF", "\xED\xA0\xBD\xED\xB8\x80", // surrogates
		"\xF4\x90\x80\x80", "\xF8\x88\x80\x80\x80", "\xFE", "\xFF", // beyond the last rune
	} {
		check(s)
	}
	whole := "A\u4e2d\u304b\u3099B\u00e9e\u0301\uff21\ud55c\u1100\u1161\U0001f600\u3001Z"
	for i := range len(whole) + 1 {
		check(whole[:i])
		check(whole[i:])
		for j := i; j <= len(whole); j++ {
			checkFoldParity(t, whole[:i]+whole[j:])
		}
	}
}

// Random texts of the pieces an archive has, of those that fold to something else, and of broken ones.
func TestFoldParityForRandomText(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 1812))
	between := func(lo, hi rune) func() string {
		return func() string { return string(lo + rng.Int32N(hi-lo+1)) }
	}
	oneOf := func(all ...string) func() string { return func() string { return all[rng.IntN(len(all))] } }
	plain := []func() string{
		between(' ', '~'), between('a', 'z'), oneOf("\n", " ", "0", "T", "Z"), between(0x4E00, 0x9FFF), between(0x3400, 0x4DBF),
		between(0x3041, 0x3096), between(0x309B, 0x30FF), between(0x3000, 0x3029), between(0x2010, 0x205E), between(0xFF01, 0xFF20),
		between(0xFF3B, 0xFF65),
	}
	rest := []func() string{
		oneOf("\u0301", "\u0308", "\u0323", "\u0345", "\u3099", "\u309a", "\u302a", "\u302e"), between(0x00C0, 0x024F),
		between(0x0370, 0x03FF), between(0x1E00, 0x1FFF), between(0x1100, 0x11FF), between(0xAC00, 0xD7A3), between(0xFF21, 0xFF5A),
		between(0xF900, 0xFAFF), between(0x2F800, 0x2FA1D), between(0x1F300, 0x1FAFF), between(0x2100, 0x2BFF),
		oneOf("\u0130", "\u212a", "\u2126", "\u212b", "\u1e9e", "\u2000", "\ufffd", "\u034f", "\ufeff"),
		func() string { return string([]byte{byte(0x80 + rng.IntN(128))}) },
		func() string { return encodeAny(0xD800 + rng.Int32N(0x800)) },
		func() string { return strings.Repeat("\u0323\u0301", 20) }, // more marks than one segment holds
	}
	for range 40_000 {
		var sb strings.Builder
		odd := rng.IntN(3) // none of the rest, one piece at the end, or some anywhere
		for range rng.IntN(48) {
			if odd == 2 && rng.IntN(6) == 0 {
				sb.WriteString(rest[rng.IntN(len(rest))]())
			} else {
				sb.WriteString(plain[rng.IntN(len(plain))]())
			}
		}
		if odd == 1 {
			sb.WriteString(rest[rng.IntN(len(rest))]())
		}
		checkFoldParity(t, sb.String())
	}
}

// coldReadFiles writes files of every way a read text is made searchable, shorter and longer ones in turn, and
// returns their paths with the texts a search should see.
func coldReadFiles(t *testing.T) (paths []string, want map[string]string) {
	t.Helper()
	dir, want := t.TempDir(), map[string]string{}
	add := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
		want[p] = string(searchableReplayText(p, []byte(body)))
	}
	marked := "- 2026-12-23 10:00 done" + replayLogMarker + opIDReceiptSum("op-1") + " -->\n"
	for i := range 12 {
		tag := fmt.Sprintf("%02d", i)
		add("docs/"+tag+".md", strings.Repeat(tag+" \u4f1a\u8bae\u8bb0\u5f55 Build\n", 1+i*i*7))
		add("docs/"+tag+"-accent.md", strings.Repeat(tag+" \u4f1a\u8bae\n", 1+(11-i)*40)+"cafe\u0301")
		add("docs/"+tag+".json", `{"id":"`+tag+`","title":"\u6d77\u5cb8 Plan"}`)
		add("docs/"+tag+"-applied.json", `{"title":"Plan `+tag+strings.Repeat("x", i*90)+`","`+replayMetadataKey+`":{"a":true}}`)
		add("docs/"+tag+"-broken.json", `{"title":"\u00e9`+tag)
		add("projects/p"+tag+"/log.md", strings.Repeat("- "+tag+" note\n", i)+marked)
	}
	add("docs/empty.md", "")
	add("docs/letter.md", "A")
	add("docs/large.md", strings.Repeat("large \u6771\u4eac ", 60_000))
	if want[paths[3]] == "" || strings.Contains(want[paths[3]], replayMetadataKey) || want[paths[4]] != "" || strings.Contains(want[paths[5]], replayLogMarker) {
		t.Fatalf("the files do not cover what searchableReplayText can return: %+q", paths[:6])
	}
	return paths, want
}

// A text handed out stays what its file said however many files are read after it, by however many readers.
func TestColdReadTextsOutliveLaterReads(t *testing.T) {
	paths, want := coldReadFiles(t)
	missing, folder := filepath.Join(filepath.Dir(paths[0]), "missing.md"), filepath.Dir(paths[0])
	c := &findCache{}
	var wg sync.WaitGroup
	for reader := range 8 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(reader), 5))
			var held []*findText
			for range 3 {
				for _, i := range rng.Perm(len(paths)) {
					fi, err := os.Stat(paths[i])
					if err != nil {
						t.Error(err)
						return
					}
					tx, _, ok := c.readText(paths[i], 1, fileStat{path: paths[i], mod: fi.ModTime().UnixNano(), size: fi.Size()}, nil)
					if !ok {
						t.Errorf("%s was not read", filepath.Base(paths[i]))
						return
					}
					held = append(held, tx)
					// A read that fails between two others hands out nothing.
					for _, p := range []string{missing, folder} {
						if tx, _, ok := c.readText(p, 1, fileStat{path: p}, nil); ok || tx != nil {
							t.Errorf("read %s", filepath.Base(p))
						}
					}
				}
			}
			for _, tx := range held {
				text := want[tx.stat.path]
				same, changes := findTextReference(text, foldReference(text))
				if tx.raw != text || tx.same != same || tx.asciiChanges != changes {
					t.Errorf("%s changed after it was read", filepath.Base(tx.stat.path))
				}
			}
		})
	}
	wg.Wait()
}

// dropText makes the next read of p go to the disk.
func dropText(c *findCache, p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeTextLocked(p)
}

// A file that gets longer or shorter between its stat and its read gives the text it has then, with nothing of the
// file read before it, and is not kept.
func TestColdReadOfAChangingFile(t *testing.T) {
	dir := t.TempDir()
	long, p := filepath.Join(dir, "long.md"), filepath.Join(dir, "changing.md")
	writeAt(t, long, []byte(strings.Repeat("earlier text ", 4096)), time.Now().Add(-time.Hour))
	c := &findCache{}
	prior := findReadHook
	t.Cleanup(func() { findReadHook = prior })
	for _, next := range []string{"", "B", strings.Repeat("shorter\n", 20), strings.Repeat("\u66f4\u957f Longer\n", 30_000)} {
		findReadHook = nil
		if tx, _, ok := c.text(long, 1); !ok || !strings.HasPrefix(tx.raw, "earlier text ") {
			t.Fatal("the first file was not read")
		}
		dropText(c, long)
		writeAt(t, p, []byte(strings.Repeat("written first\n", 100)), time.Now().Add(-time.Hour))
		findReadHook = func(string) { writeAt(t, p, []byte(next), time.Now().Add(-time.Minute)) }
		tx, _, ok := c.text(p, 1)
		if !ok || tx.raw != next {
			t.Fatalf("read %d bytes, want the %d the file has now", len(tx.raw), len(next))
		}
		if c.texts[p] != nil {
			t.Fatal("kept a text that changed while it was read")
		}
	}
}

// foldBenchTexts are texts of about n bytes: those most of an archive is made of, and those that must be folded in
// full, one of which only its last letter tells apart.
func foldBenchTexts(n int) []struct{ name, text string } {
	fill := func(s string) string { return strings.Repeat(s, max(1, n/len(s))) }
	chinese := "10:24 \u5f20\u4e09\uff1a\u4eca\u5929\u7684\u4f1a\u8bae\u8bb0\u5f55\u5df2\u7ecf\u6574\u7406\u597d\u4e86\uff0c\u8bf7\u67e5\u770b build 42\u3002\n"
	return []struct{ name, text string }{
		{"ascii", fill("10:24 alex: the notes of today are ready, build 42\n")},
		{"ascii-capitals", fill("10:24 Alex: The notes of today are ready, Build 42\n")},
		{"chinese", fill(chinese)},
		{"chinese-capitals", fill(strings.ReplaceAll(chinese, "build", "Build"))},
		{"japanese", fill("\u6771\u4eac\u306e\u4f1a\u8b70\u306f\u30ad\u30e3\u30f3\u30bb\u30eb\u3067\u3059\u3002\n")},
		{"chinese-late-accent", fill(chinese) + "caf\u00e9"},
		{"chinese-late-mark", fill(chinese) + "cafe\u0301"},
		{"accented", fill("10:24 Ren\u00e9: les r\u00e9sum\u00e9s sont pr\u00eats, build 42\n")},
	}
}

func BenchmarkFold(b *testing.B) {
	for _, size := range []int{100, 64 << 10} {
		for _, tc := range foldBenchTexts(size) {
			b.Run(fmt.Sprintf("%s/%d", tc.name, size), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(tc.text)))
				for b.Loop() {
					fold(tc.text)
				}
			})
		}
	}
}

func BenchmarkNewFindText(b *testing.B) {
	for _, tc := range foldBenchTexts(64 << 10) {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.text)))
			for b.Loop() {
				newFindText(fileStat{}, tc.text)
			}
		})
	}
}

// Files no cache has: each iteration reads the next one from disk, day files and longer documents in turn.
func BenchmarkColdReadText(b *testing.B) {
	for _, tc := range foldBenchTexts(1 << 10) {
		b.Run(tc.name, func(b *testing.B) {
			dir, total := b.TempDir(), int64(0)
			var files []fileStat
			for i := range 64 {
				p := filepath.Join(dir, fmt.Sprintf("%02d.md", i))
				body := strings.Repeat(tc.text, 1+i%16)
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					b.Fatal(err)
				}
				fi, err := os.Stat(p)
				if err != nil {
					b.Fatal(err)
				}
				files = append(files, fileStat{path: p, mod: fi.ModTime().UnixNano(), size: fi.Size()})
				total += fi.Size()
			}
			c := &findCache{}
			c.maxTextBytes.Store(1) // keeps no text
			b.ReportAllocs()
			b.SetBytes(total / int64(len(files)))
			for i := 0; b.Loop(); i++ {
				st := files[i%len(files)]
				if _, _, ok := c.readText(st.path, 1, st, nil); !ok {
					b.Fatal("not read")
				}
			}
		})
	}
}
