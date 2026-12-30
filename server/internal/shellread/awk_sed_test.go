package shellread

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestAwkSedStreamFilter(t *testing.T) {
	for want, cases := range map[bool][][]string{
		true: {
			{"awk", "{print label[NR > 1]}"},
			{"awk", `{printf "%s\n", m[$1 > 15]}`},
			{"awk", "{print a[x > 0 ? 1 : 2]}"},
			{"awk", "{if (x) {print $1} if (y > 0) print $2}"},
			{"awk", "{print 0 in a}"},
			{"awk", "{print $1\nif (NR > 1) print $2}"},
			{"awk", "{print}", "-"},
			{"sed", "-n", "--", "1p"},
			{"sed", "-n", "-e", "1p", "--"},
		},
		false: {
			{"awk", `{print $1 > "out.txt"}`},
			{"awk", `{print($1) > "out.txt"}`},
			{"awk", `{print m[$1 > 15] > "out.txt"}`},
			{"awk", `{printf "%s", m[$1 > 15] > "out.txt"}`},
			{"awk", "{print a[\n x > 0\n] > \"out.txt\"}"},
			{"awk", `{print { } $1 > "out.txt"}`},
			{"awk", `BEGIN{print 0 in a > "out.txt"}`},
			{"awk", "BEGIN{printf \"%d\", (k in a) && k in b > \"out.txt\"}"},
			{"awk", "BEGIN{print \"x\" \\\n> \"out.txt\"}"},
			{"awk", "BEGIN{print \"a\",\n\"b\" > \"out.txt\"}"},
			{"awk", "BEGIN{print \"a\", # comment\n\"b\" > \"out.txt\"}"},
			{"awk", "BEGIN{print 1 &&\n1 > \"out.txt\"}"},
			{"awk", "BEGIN{print 0 ||\n1 > \"out.txt\"}"},
			{"awk", "BEGIN{print 1 ?\n\"a\" :\n\"b\" > \"out.txt\"}"},
			{"awk", "{print}", "--"},
			{"awk", "--", "{print}", "-"},
			{"sed", "-n", "1p", "-"},
			{"sed", "-n", "1p", "--"},
		},
	} {
		for _, words := range cases {
			if StreamFilter(words) != want {
				t.Errorf("StreamFilter(%q) want %v", words, want)
			}
		}
	}
}

func TestAwkNewlineContinuationOutputRedirectionRejected(t *testing.T) {
	rejected := []string{
		"BEGIN { print 1 +\n 2 > \"/tmp/pwn\" }",
		"BEGIN { print x =\n 1 > \"/tmp/pwn\" }",
		"BEGIN { print 1 ==\n 2 > \"/tmp/pwn\" }",
		"BEGIN { print 1 *\n 2 > \"/tmp/pwn\" }",
		"BEGIN { print 1 >=\n 0 > \"/tmp/pwn\" }",
		"BEGIN { a[1]=1; print 1 in\n a > \"/dev/null\" }",
	}
	for _, prog := range rejected {
		if isSafeAwkProgram(prog) {
			t.Errorf("isSafeAwkProgram(%q) = true, want false", prog)
		}
		if AwkReads([]string{prog}) {
			t.Errorf("AwkReads(%q) = true, want false", prog)
		}
		if StreamFilter([]string{"awk", prog}) {
			t.Errorf("StreamFilter(%q) = true, want false", prog)
		}
	}

	if Command("echo hi | awk 'BEGIN { print 1 +\n 2 > \"/tmp/pwn\" }'") {
		t.Errorf("Command accepted awk newline continuation output redirection")
	}

	allowed := []string{
		"BEGIN { print 1 + 2; if (3 > 1) print \"ok\" }",
		"BEGIN { print \"ok\"\nif (3 > 1) print \"yes\" }",
		"BEGIN { print 1 >=\n 0 }",
		"BEGIN { print (1 > 0) }",
		"BEGIN { a[1]=1; print 1 in\n a }",
		"BEGIN { print\nif (3 > 1) print \"ok\" }",
		"BEGIN { print $1\nif (3 > 1) print \"ok\" }",
		"BEGIN { print x++\nif (3 > 1) print \"ok\" }",
		"BEGIN { print (a)\nif (3 > 1) print \"ok\" }",
		"BEGIN { print a[1]\nif (3 > 1) print \"ok\" }",
		"BEGIN { print \"str\"\nif (3 > 1) print \"ok\" }",
		"BEGIN { print /re/\nif (3 > 1) print \"ok\" }",
	}
	for _, prog := range allowed {
		if !isSafeAwkProgram(prog) {
			t.Errorf("isSafeAwkProgram(%q) = false, want true", prog)
		}
		if !AwkReads([]string{prog}) {
			t.Errorf("AwkReads(%q) = false, want true", prog)
		}
		if !StreamFilter([]string{"awk", prog}) {
			t.Errorf("StreamFilter(%q) = false, want true", prog)
		}
	}
}

func TestAwkSedFiles(t *testing.T) {
	for _, tc := range []struct {
		words []string
		want  []string
	}{
		{[]string{"awk", "1", "-", "data", "-"}, []string{"data"}},
		{[]string{"awk", "--", "1", "-report.txt", "--", "-"}, []string{"-report.txt", "--", "-"}},
		{[]string{"awk", "1", "--", "--", "-"}, []string{"--", "--", "-"}},
		{[]string{"awk", "1", "--", "data"}, []string{"--", "data"}},
		{[]string{"sed", "-n", "--", "1p", "-weird.txt", "--"}, []string{"-weird.txt", "--"}},
		{[]string{"sed", "1p", "--", "--", "-"}, []string{"--", "--", "-"}},
		{[]string{"sed", "-n", "1p", "--", "data"}, []string{"--", "data"}},
		{[]string{"sed", "-n", "-e", "1p", "data", "--"}, []string{"--", "data"}},
	} {
		extract := AwkFiles
		if tc.words[0] == "sed" {
			extract = SedFiles
		}
		if got, ok := extract(tc.words[1:]); !ok || !slices.Equal(got, tc.want) {
			t.Errorf("%q got %q, ok=%v, want %q", tc.words, got, ok, tc.want)
		}
	}
	for _, bad := range []string{"", "bad\x00path", "-f"} {
		if AwkReads([]string{"1", bad}) || SedReads([]string{"1p", bad}) {
			t.Errorf("accepted invalid operand %q", bad)
		}
	}
}

func TestAwkSedFilesRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		awk := rapid.Bool().Draw(t, "awk")
		early := rapid.Bool().Draw(t, "early")
		expression := !awk && rapid.Bool().Draw(t, "expression")
		words := []string{"sed", "-n"}
		script := "1p"
		extract, reads := SedFiles, SedReads
		if awk {
			words = []string{"awk", rapid.SampledFrom([]string{"-F:", "-vtag=x", "--assign=tag=x"}).Draw(t, "option")}
			script = "{print a[NR > 1]}"
			extract, reads = AwkFiles, AwkReads
		}
		if expression {
			words = append(words, "-e", script)
		}
		if early {
			words = append(words, "--")
		}
		if !expression {
			words = append(words, script)
		}
		var want []string
		if !early {
			before := rapid.SliceOfN(rapid.SampledFrom([]string{"data", "-"}), 0, 3).Draw(t, "before")
			words = append(words, before...)
			for _, f := range before {
				if !awk || f != "-" {
					want = append(want, f)
				}
			}
		}
		late := !early && rapid.Bool().Draw(t, "late")
		if late {
			words = append(words, "--")
		}
		if early || late {
			after := rapid.SliceOfN(rapid.SampledFrom([]string{"data", "-", "--", "-report.txt"}), 0, 4).Draw(t, "after")
			words = append(words, after...)
			want = append(want, after...)
		}
		// When `--` appears after the awk program, a positional sed script, or a sed file operand,
		// BSD awk/sed can open literal "./--" as a file.
		hadFileBeforeLate := false
		if !early && late && expression {
			for _, tok := range words[4:] {
				if tok == "--" {
					break
				}
				hadFileBeforeLate = true
			}
		}
		postPosDash := late && (awk || !expression || hadFileBeforeLate)
		wantFiles := want
		if postPosDash && len(wantFiles) > 0 {
			wantFiles = append([]string{"--"}, wantFiles...)
		}
		got, ok := extract(words[1:])
		stdin := len(want) == 0 && !postPosDash
		if !ok || !reads(words[1:]) || !slices.Equal(got, wantFiles) || StreamFilter(words) != stdin {
			t.Fatalf("%q got files=%q ok=%v stdin=%v, want files=%q stdin=%v", words, got, ok, StreamFilter(words), wantFiles, stdin)
		}
	})
}
