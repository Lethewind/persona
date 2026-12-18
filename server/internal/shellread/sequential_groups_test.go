package shellread

import "testing"

func TestSequentialChainGroups(t *testing.T) {
	cases := []struct {
		line   string
		groups [][]string
	}{
		{"cd ./sub && cat deep.txt", [][]string{{"cd", "cat"}}},
		{"false && cd ./sub; cat deep.txt", [][]string{{"false", "cd"}, {"cat"}}},
		{"grep -q ZZZ f && cd ./sub\ncat f", [][]string{{"grep", "cd"}, {"cat"}}},
		{"cd ./sub && cat nope && cd ..; cat deep", [][]string{{"cd", "cat", "cd"}, {"cat"}}},
		{"cd ./a; cd ./b; cat f", [][]string{{"cd"}, {"cd"}, {"cat"}}},
		{"a && b && c", [][]string{{"a", "b", "c"}}},
	}
	for _, tc := range cases {
		got, ok := SequentialChainGroups(tc.line)
		if !ok {
			t.Errorf("SequentialChainGroups(%q) ok=false, want true", tc.line)
			continue
		}
		if len(got) != len(tc.groups) {
			t.Errorf("SequentialChainGroups(%q) groups=%v, want %v", tc.line, got, tc.groups)
			continue
		}
		for i := range tc.groups {
			if len(got[i]) != len(tc.groups[i]) {
				t.Errorf("SequentialChainGroups(%q) group %d=%v, want %v", tc.line, i, got[i], tc.groups[i])
				continue
			}
			for j := range tc.groups[i] {
				if got[i][j] != tc.groups[i][j] {
					t.Errorf("SequentialChainGroups(%q) group %d[%d]=%q, want %q (full=%v)",
						tc.line, i, j, got[i][j], tc.groups[i][j], got)
				}
			}
		}
	}

	bad := []string{
		"cd ./sub | cat",
		"cd ./sub || cat f",
		"(cd ./sub && cat f)",
		"! cd ./sub",
		"cd ./sub &",
		"if true; then cd ./sub; fi",
	}
	for _, line := range bad {
		if _, ok := SequentialChainGroups(line); ok {
			t.Errorf("SequentialChainGroups(%q) ok=true, want false", line)
		}
	}
}
