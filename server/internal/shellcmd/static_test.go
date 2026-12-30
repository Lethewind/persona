package shellcmd

import (
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

func TestStaticWordAndAssignRejectDollarQuotes(t *testing.T) {
	wordCases := []struct {
		name    string
		src     string
		wantVal string
		wantOK  bool
	}{
		{
			name:   "ansi_c_single_quoted_arg",
			src:    `$'\x65nv'`,
			wantOK: false,
		},
		{
			name:   "ansi_c_single_quoted_nul_in_word",
			src:    `$'http://127.0.0.1:8080\x00evil'`,
			wantOK: false,
		},
		{
			name:   "locale_double_quoted_word",
			src:    `$"locale"`,
			wantOK: false,
		},
		{
			name:    "plain_unquoted_word",
			src:     `plain`,
			wantVal: `plain`,
			wantOK:  true,
		},
		{
			name:    "plain_single_quoted_word",
			src:     `'literal'`,
			wantVal: `literal`,
			wantOK:  true,
		},
		{
			name:    "plain_double_quoted_word",
			src:     `"plain"`,
			wantVal: `plain`,
			wantOK:  true,
		},
	}

	for _, tc := range wordCases {
		t.Run("StaticWord/"+tc.name, func(t *testing.T) {
			file, err := ParseAST(tc.src)
			if err != nil {
				t.Fatalf("ParseAST(%q) error = %v", tc.src, err)
			}
			call := file.Stmts[0].Cmd.(*syntax.CallExpr)
			got, ok := StaticWord(call.Args[0])
			if ok != tc.wantOK || (tc.wantOK && got != tc.wantVal) {
				t.Fatalf("StaticWord(%q) = (%q, %v), want (%q, %v)", tc.src, got, ok, tc.wantVal, tc.wantOK)
			}
		})
	}

	assignCases := []struct {
		name     string
		src      string
		wantName string
		wantVal  string
		wantOK   bool
	}{
		{
			name:   "ansi_c_single_quoted_nul_assign",
			src:    `FOO=$'http://127.0.0.1:8080\x00evil'`,
			wantOK: false,
		},
		{
			name:   "ansi_c_single_quoted_hex_assign",
			src:    `FOO=$'\x65nv'`,
			wantOK: false,
		},
		{
			name:   "ansi_c_single_quoted_newline_assign",
			src:    `FOO=$'a\nb'`,
			wantOK: false,
		},
		{
			name:   "locale_double_quoted_assign",
			src:    `FOO=$"locale"`,
			wantOK: false,
		},
		{
			name:     "plain_single_quoted_assign",
			src:      `FOO='literal'`,
			wantName: "FOO",
			wantVal:  "literal",
			wantOK:   true,
		},
		{
			name:     "plain_double_quoted_assign",
			src:      `FOO="plain"`,
			wantName: "FOO",
			wantVal:  "plain",
			wantOK:   true,
		},
		{
			name:     "plain_unquoted_assign",
			src:      `FOO=bar`,
			wantName: "FOO",
			wantVal:  "bar",
			wantOK:   true,
		},
	}

	for _, tc := range assignCases {
		t.Run("StaticAssign/"+tc.name, func(t *testing.T) {
			file, err := ParseAST(tc.src)
			if err != nil {
				t.Fatalf("ParseAST(%q) error = %v", tc.src, err)
			}
			call := file.Stmts[0].Cmd.(*syntax.CallExpr)
			assign := call.Assigns[0]

			gotWord, okWord := StaticWord(assign.Value)
			if okWord != tc.wantOK || (tc.wantOK && gotWord != tc.wantVal) {
				t.Fatalf("StaticWord(assign.Value for %q) = (%q, %v), want (%q, %v)", tc.src, gotWord, okWord, tc.wantVal, tc.wantOK)
			}

			dst := map[string]string{}
			okAssign := StaticAssign(dst, assign)
			if okAssign != tc.wantOK {
				t.Fatalf("StaticAssign(%q) ok = %v, want %v (dst=%v)", tc.src, okAssign, tc.wantOK, dst)
			}
			if tc.wantOK {
				if dst[tc.wantName] != tc.wantVal || len(dst) != 1 {
					t.Fatalf("StaticAssign(%q) dst = %v, want map[%s:%q]", tc.src, dst, tc.wantName, tc.wantVal)
				}
			} else if len(dst) != 0 {
				t.Fatalf("StaticAssign(%q) mutated dst = %v on rejection", tc.src, dst)
			}
		})
	}
}
