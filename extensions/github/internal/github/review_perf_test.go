package github

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

const perfStamp = "2026-11-05T12:00:00.1234567Z "

// wholeLogStamp is how Unstamped found the times before it went line by line.
var wholeLogStamp = regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z ?`)

func TestUnstampedMatchesWholeLogReplace(t *testing.T) {
	same := func(log string) {
		t.Helper()
		if got, want := Unstamped(log), wholeLogStamp.ReplaceAllString(log, ""); got != want {
			t.Fatalf("Unstamped(%q) = %q, want %q", log, got, want)
		}
	}
	for _, log := range []string{
		"",
		"\n\n\n",
		"ok\nno stamp\n",
		perfStamp + "a\n" + perfStamp + "b\n" + perfStamp + "\n",
		perfStamp + "a\n" + perfStamp + "no final newline",
		perfStamp + "a\n" + perfStamp,
		perfStamp + perfStamp + "two in a row\n" + perfStamp + perfStamp,
		"2026-11-05T12:00:00Zno space\n2026-11-05T12:00:00Z one\n2026-11-05T12:00:00Z  two\n",
		"2026-11-05T12:00:00Z\n2026-11-05T12:00:00Z\n",
		"2026-11-05T12:00:00.Z a fraction with no digits\n",
		"mid-line " + perfStamp + "a\n " + perfStamp + "b\n",
		"\ufeff" + perfStamp + "after a BOM\n" + perfStamp + "b\n",
		perfStamp + "a\r\n" + perfStamp + "\r\n\r" + perfStamp + "after a lone CR\r\n",
		"\xff" + perfStamp + "\xe4\xbd\n" + perfStamp + "\xff\xfe\n",
	} {
		same(log)
	}
	parts := []string{perfStamp, perfStamp, "2026-11-05T12:00:00Z", "2026-11-05T12:00:00.Z ", "2026-11-05T12:00:0", "\n", "\n", "\r\n", "\r",
		" ", "  ", "Z", ".", "1", "##[error]x", "编码", "\ufeff", "\u2028", "\xff\xe4", "\x00"}
	rng := rand.New(rand.NewSource(1))
	for range 20000 {
		var log strings.Builder
		for range 1 + rng.Intn(9) {
			log.WriteString(parts[rng.Intn(len(parts))])
		}
		same(log.String())
		b := []byte(log.String())
		b[rng.Intn(len(b))] = "0Z.T:- \n\xff"[rng.Intn(9)] // a stamp with one wrong byte
		same(string(b))
	}
}

// Unstamped writes into one buffer, whatever the number of lines. The fewest allocations of many runs count: regexp
// works from a sync.Pool, which a collection empties and -race drops items from.
func TestUnstampedAllocatesOnce(t *testing.T) {
	for _, stamp := range []string{perfStamp, ""} {
		log := strings.Repeat(stamp+"ok  \texample.com/pkg\t0.012s\n", 8)
		least := testing.AllocsPerRun(1, func() { Unstamped(log) })
		for range 1000 {
			least = min(least, testing.AllocsPerRun(1, func() { Unstamped(log) }))
		}
		if least != 1 {
			t.Errorf("Unstamped on 8 lines with stamp %q: %v allocations, want 1", stamp, least)
		}
	}
}

// perfLog is the end of an Actions log as JobLog keeps it: 64 KB.
func perfLog(line string) string { return strings.Repeat(line, 64<<10/len(line)) }

func BenchmarkUnstamped(b *testing.B) {
	for _, bc := range []struct{ name, log string }{
		{"stamped", perfLog(perfStamp + "ok  \texample.com/internal/pkg\t编码 0.012s\n")},
		{"one-line", perfStamp + "##[error]Process completed with exit code 1."},
		{"plain", perfLog("ok  \texample.com/internal/pkg\t0.012s\n")},
		{"near-miss", perfLog("2026-11-05T12:00:00.1234567+08:00 x\n")},
		{"no-newline", perfLog("x")},
		{"only-newlines", perfLog("\n")},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.SetBytes(int64(len(bc.log)))
			b.ReportAllocs()
			for b.Loop() {
				Unstamped(bc.log)
			}
		})
	}
}

// BenchmarkFailedLog is what a failed check's page reads from its log.
func BenchmarkFailedLog(b *testing.B) {
	log := perfLog(perfStamp+"ok  \texample.com/internal/pkg\t0.012s\n") + perfStamp + "##[error]Process completed with exit code 1.\n"
	b.ReportAllocs()
	for b.Loop() {
		ErrorLines(log)
		LogAround(log, 200)
	}
}
