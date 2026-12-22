package larkgate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadBodyFileRejectsUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.json")
	if err := os.WriteFile(realFile, []byte(`{"type":"p2p"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A regular file literally named "-" must not satisfy "@-" (stdin in curl).
	if err := os.WriteFile(filepath.Join(dir, "-"), []byte(`{"type":"p2p"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	exactLimit := filepath.Join(dir, "exact.txt")
	if err := os.WriteFile(exactLimit, []byte(strings.Repeat("a", 1<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	overLimit := filepath.Join(dir, "over.txt")
	if err := os.WriteFile(overLimit, []byte(strings.Repeat("a", (1<<20)+1)), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := readBodyFile("real.json", dir); got != `{"type":"p2p"}` {
		t.Fatalf("regular file = %q, want JSON body", got)
	}
	if got := readBodyFile("-", dir); !strings.HasPrefix(got, "（读不到 ") {
		t.Fatalf("stdin sentinel = %q, want unreadable marker", got)
	}
	if got := readBodyFile("subdir", dir); !strings.HasPrefix(got, "（读不到 ") {
		t.Fatalf("directory = %q, want unreadable marker", got)
	}
	if got := readBodyFile(overLimit, dir); !strings.HasPrefix(got, "（读不到 ") {
		t.Fatalf("oversized file = %q, want unreadable marker", got)
	}
	if got := readBodyFile(exactLimit, dir); !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != 4001 {
		t.Fatalf("1 MiB boundary file = len %d runes, ends %q; want 4001 runes ending with ellipsis", utf8.RuneCountInString(got), got[max(0, len(got)-6):])
	}

	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(realFile, link); err == nil {
		if got := readBodyFile(link, dir); !strings.HasPrefix(got, "（读不到 ") {
			t.Fatalf("symlink = %q, want unreadable marker", got)
		}
	} else if runtime.GOOS != "windows" {
		t.Fatalf("symlink fixture failed: %v", err)
	}

	if runtime.GOOS != "windows" {
		for _, virtual := range []string{"/dev/null", "/proc/self/environ", "/sys/kernel/notes"} {
			if got := readBodyFile(virtual, dir); !strings.HasPrefix(got, "（读不到 ") {
				t.Fatalf("virtual path %q = %q, want unreadable marker", virtual, got)
			}
		}
	}

	// --url-query @file must enforce the same regular-file, size, symlink, and virtual-FS guards while
	// preserving os.DevNull as curl's empty-file sentinel.
	gates := olGate("")
	if v := classifyLark(`ex GET /health --url-query @`+os.DevNull, gates, dir, nil); v.Deny != "" || len(v.Calls) != 1 {
		t.Fatalf("--url-query @DevNull rejected: %+v", v)
	}
	for _, tc := range []struct {
		name string
		arg  string
	}{
		{"empty path", "@"},
		{"directory", "@subdir"},
		{"oversized file", "@" + overLimit},
	} {
		if v := classifyLark(`ex GET /health --url-query `+tc.arg, gates, dir, nil); v.Deny == "" {
			t.Fatalf("--url-query %s (%q) was not denied: %+v", tc.name, tc.arg, v)
		}
	}
	if _, err := os.Lstat(link); err == nil {
		if v := classifyLark(`ex GET /health --url-query @`+link, gates, dir, nil); v.Deny == "" {
			t.Fatalf("--url-query symlink was not denied: %+v", v)
		}
	}
	if runtime.GOOS != "windows" {
		for _, virtual := range []string{"/dev/zero", "/proc/self/environ", "/sys/kernel/notes"} {
			if v := classifyLark(`ex GET /health --url-query @`+virtual, gates, dir, nil); v.Deny == "" {
				t.Fatalf("--url-query virtual %q was not denied: %+v", virtual, v)
			}
		}
	}
}

func TestLarkFiltersRejectWritingAndExecutionFlags(t *testing.T) {
	gates := olGate("")
	dir := t.TempDir()
	type filterCase struct{ name, cmd string }
	unsafeFilterCmds := []filterCase{
		{"sort -o", `sort -o /tmp/out`},
		{"sort -o joined", `sort -o/tmp/out`},
		{"sort -uo", `sort -uo /tmp/out`},
		{"sort -ruo joined", `sort -ruo/tmp/out`},
		{"sort --output", `sort --output /tmp/out`},
		{"sort --output=", `sort --output=/tmp/out`},
		{"sort --out= abbrev", `sort --out=/tmp/out`},
		{"sort --compress-program", `sort --compress-program sh`},
		{"sort --compress-program=", `sort --compress-program=sh`},
		{"sort --comp= abbrev", `sort --comp=sh`},
		{"sort -T then -o", `sort -T /tmp -o /tmp/out`},
		{"date -s", `date -s '2026-01-01'`},
		{"date -s joined", `date -s2026-01-01`},
		{"date -us", `date -us '2026-01-01'`},
		{"date --set", `date --set '2026-01-01'`},
		{"date --set=", `date --set=2026-01-01`},
		{"date --se= abbrev", `date --se=2026-01-01`},
		{"date positional timestamp", `date 112612002026`},
		{"date end-of-options positional", `date -- -s`},
		{"uniq two operands", `uniq /tmp/in /tmp/out`},
		{"uniq flags then two operands", `uniq -c -f 1 /tmp/in /tmp/out`},
		{"uniq stdin to output file", `uniq - /tmp/out`},
		{"uniq end of options two operands", `uniq -- a b`},
	}
	benignFilterCmds := []filterCase{
		{"sort -u", `sort -u`},
		{"sort -rn", `sort -rn`},
		{"sort -k -t", `sort -k 2,2 -t ,`},
		{"sort -t -o value", `sort -t -o`},
		{"sort -t-o value", `sort -t-o`},
		{"sort --key -o value", `sort --key -o`},
		{"sort end of options", `sort -- -o`},
		{"date plain", `date`},
		{"date -u format", `date -u +%Y-%m-%d`},
		{"date -I", `date -I`},
		{"date -Iseconds", `date -Iseconds`},
		{"date -uIseconds", `date -uIseconds`},
		{"date -d -s value", `date -d -s`},
		{"date -d-s value", `date -d-s`},
		{"date --date -s value", `date --date -s`},
		{"date end of options format", `date -- +%Y-%m-%d`},
		{"uniq stdin", `uniq`},
		{"uniq flags only", `uniq -c -i`},
		{"uniq single input file", `uniq -f 1 /tmp/in`},
		{"uniq joined -f single file", `uniq -f1 /tmp/in`},
		{"uniq single dash", `uniq -`},
		{"uniq end of options single file", `uniq -- -in`},
	}

	check := func(group string, cases []filterCase, safe bool) {
		for _, tc := range cases {
			t.Run(group+"/"+tc.name, func(t *testing.T) {
				pipeline := `ex GET /health | ` + tc.cmd
				v := classifyLark(pipeline, gates, dir, nil)
				if v.Other == safe || safe && len(v.Calls) != 1 {
					t.Fatalf("pipeline %q: %+v", pipeline, v)
				}
				if larkLoneGateCall(pipeline, gates) != safe {
					t.Fatalf("larkLoneGateCall(%q) want %v", pipeline, safe)
				}
				if larkFilterSubstitution(tc.cmd) != safe {
					t.Fatalf("larkFilterSubstitution(%q) want %v", tc.cmd, safe)
				}
			})
		}
	}
	check("unsafe", unsafeFilterCmds, false)
	check("benign", benignFilterCmds, true)

	t.Run("sort --compress-program with lark-cli is opaque", func(t *testing.T) {
		v := classifyLark(`lark-cli im +chat-messages-list --chat-id oc_a | sort --compress-program=/tmp/helper`, nil, dir, nil)
		if !v.Other || !v.Unknown {
			t.Fatalf("verdict = %+v, want other=true and unknown=true", v)
		}
	})

	t.Run("loop rejects unsafe sort and date flags", func(t *testing.T) {
		for _, cmd := range []string{
			`for id in 1111; do ex GET "/messages/$id/thread" | sort -o /tmp/out; done`,
			`for id in 1111; do ex GET "/messages/$id/thread" | sort --compress-program=sh; done`,
			`for id in 1111; do date -s '2026-01-01'; ex GET "/messages/$id/thread"; done`,
		} {
			if v := classifyLark(cmd, gates, dir, nil); !v.Unknown {
				t.Fatalf("%q: verdict = %+v, want unknown=true", cmd, v)
			}
		}
	})
}
