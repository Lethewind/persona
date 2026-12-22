package shellread

import "testing"

func TestSequentialChain(t *testing.T) {
	wantTrue := []string{
		"cd sub && cat deep.txt",
		"cd sub; cat deep.txt",
		"cd sub\ncat deep.txt",
		"cd a && cd b && cat f",
		"cd -P /abs/dir && pwd",
		"LANG=C cd sub && ls",
		"cat f && sed -n '1p' g",
		"cd sub && cat f | head",
		// Shape is sequential even with a redirection; CheckedPipeline owns the
		// redirection verdict.
		"cd sub && cat f > out",
	}
	for _, line := range wantTrue {
		if !SequentialChain(line) {
			t.Errorf("SequentialChain(%q) = false, want true", line)
		}
	}
	wantFalse := []string{
		"cd sub | cat",
		"cat f | cd sub",
		"cd sub || cat f",
		"(cd sub && cat f)",
		"{ cd sub; cat f; }",
		"cd sub &",
		"! cd sub && cat f",
		"! cd sub; cat f",
		"for d in a b; do cd $d; done",
		"if cd sub; then cat f; fi",
		"",
	}
	for _, line := range wantFalse {
		if SequentialChain(line) {
			t.Errorf("SequentialChain(%q) = true, want false", line)
		}
	}
}
