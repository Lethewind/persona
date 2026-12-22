package runtimepkg

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestStripJSComments(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"line comments, line breaks kept", "const a = 1 // one\n// alone\nconst b = 2\n", "const a = 1\n\nconst b = 2\n"},
		{"block comment keeps its line breaks", "f(1)\n  /**\n   * doc\n   */\nf(2)\n", "f(1)\n\n\n\nf(2)\n"},
		{"inline block comment keeps tokens apart", "const x = a/**/+b\nfunction f() { return/* c */x }", "const x = a +b\nfunction f() { return x }"},
		{"strings", "const s = '// not' + \"/* not */\" // yes\n", "const s = '// not' + \"/* not */\"\n"},
		{"templates", "const t = `// not ${a /* yes */ + `/* not ${b}*/`} // not` // yes\n", "const t = `// not ${a + `/* not ${b}*/`} // not`\n"},
		{"regular expressions", "const r = /\\/\\/ not/.test(s) && /[/*]/.exec(s) // yes\n", "const r = /\\/\\/ not/.test(s) && /[/*]/.exec(s)\n"},
		{"division before a comment", "const q = a / b // yes\nconst p = (a) / 2 /* yes */\n", "const q = a / b\nconst p = (a) / 2\n"},
		{"regex after keywords and punctuation", "function f(s) { return /\\/\\//.test(s) } // yes\nx = [1, /a\\/\\//]\n", "function f(s) { return /\\/\\//.test(s) }\nx = [1, /a\\/\\//]\n"},
		{"regex in a template expression", "const t = `${/\\/\\//.source}` // yes\n", "const t = `${/\\/\\//.source}`\n"},
		{"kept comments", "/*! keep */\n/* @license keep */\n// @preserve keep\n// drop\n", "/*! keep */\n/* @license keep */\n// @preserve keep\n\n"},
		{"hashbang", "#!/usr/bin/env node\n// drop\nrun()\n", "#!/usr/bin/env node\n\nrun()\n"},
		{"automatic semicolons stay", "function f() {\n  return /*\n  */ 1\n}\n", "function f() {\n  return\n1\n}\n"},
		{"nothing to strip", "export const a = 1\n", "export const a = 1\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := stripJSComments([]byte(tc.src), false)
			if !ok || string(got) != tc.want {
				t.Fatalf("stripJSComments(%q) = %q, %v; want %q, true", tc.src, got, ok, tc.want)
			}
			if bytes.Count(got, []byte("\n")) != bytes.Count([]byte(tc.src), []byte("\n")) {
				t.Fatalf("line count changed: %q -> %q", tc.src, got)
			}
		})
	}
}

// HTML-like comments are code in a module, yet the parser stripJSComments checks with takes them for comments: they
// must never be removed.
func TestStripJSCommentsKeepsHTMLLikeComments(t *testing.T) {
	src := "x = 1\n--> not a comment in a module\n<!-- nor this\n// drop\n"
	got, ok := stripJSComments([]byte(src), false)
	if !ok || !bytes.Contains(got, []byte("--> not a comment in a module")) || !bytes.Contains(got, []byte("<!-- nor this")) || bytes.Contains(got, []byte("drop")) {
		t.Fatalf("stripJSComments(%q) = %q, %v", src, got, ok)
	}
}

// A file that does not parse, or whose stripped text would not parse to the same tree, is packed as it is.
func TestStripJSCommentsFallsBack(t *testing.T) {
	for _, src := range []string{
		"const a = // drop\n", // does not parse
		"`unterminated // template\n",
		"const s = '// unterminated\n",
	} {
		got, ok := stripJSComments([]byte(src), false)
		if ok || string(got) != src {
			t.Fatalf("stripJSComments(%q) = %q, %v; want it unchanged and false", src, got, ok)
		}
	}
	if sameSyntax([]byte("a.b(1)"), []byte("a.c(1)")) || !sameSyntax([]byte("a.b(1) // x"), []byte("a.b(1)")) {
		t.Fatal("sameSyntax must tell code apart and ignore comments")
	}
}

func TestPackedJSOnlyTouchesJavaScript(t *testing.T) {
	for _, rel := range []string{"pi/package.json", "dsh/README.md", "x/notes.txt"} {
		data := []byte("// not code\n")
		if got := packedJS(rel, data); !bytes.Equal(got, data) {
			t.Fatalf("packedJS(%s) changed %q to %q", rel, data, got)
		}
	}
	if got := packedJS("pi/lib/a.mjs", []byte("run() // drop\n")); string(got) != "run()\n" {
		t.Fatalf("packedJS(.mjs) = %q", got)
	}
}

// Every JavaScript file of the runtime packages in integrations/ strips cleanly: a file that falls back would be packed
// with its comments without anyone noticing, and the budget (TestDistBudget) would carry them again.
func TestRuntimePackagesStripCleanly(t *testing.T) {
	root := filepath.Join("..", "..", "..", "integrations")
	if _, err := os.Stat(filepath.Join(root, "runtime-sdk", "package.json")); err != nil {
		t.Skipf("no integrations checkout beside server/: %v", err)
	}
	seen := map[string]bool{}
	for name, patterns := range Packages {
		for _, pattern := range patterns {
			matches, err := matchPattern(root, pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range matches {
				if ext := filepath.Ext(m); seen[m] || (ext != ".js" && ext != ".mjs") {
					continue
				}
				seen[m] = true
				data, err := os.ReadFile(m)
				if err != nil {
					t.Fatal(err)
				}
				rel, err := filepath.Rel(root, m)
				if err != nil {
					t.Fatal(err)
				}
				out, ok := stripJSComments(data, compactJS(filepath.ToSlash(rel)))
				if !ok {
					t.Errorf("%s (%s): its comments could not be stripped safely, so it would be packed with them; see jscomments.go", m, name)
				}
				if bytes.Count(out, []byte("\n")) != bytes.Count(data, []byte("\n")) {
					t.Errorf("%s: stripping changed its line count", m)
				}
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("no runtime package JavaScript found")
	}
}

func TestPackedRuntimeIndentation(t *testing.T) {
	src := []byte("#!/usr/bin/env node\n/*! keep */\n  const value = `a\n  b`\n\tread(value) // drop\n")
	want := "#!/usr/bin/env node\n/*! keep */\nconst value = `a\n  b`\nread(value)\n"
	for _, rel := range []string{
		"antigravity/lib/runtime.js", "antigravity/lib/map.js", "antigravity/mcp-proxy.mjs",
		"opencode/lib/companion.js", "paseo/lib/bridge.js", "pi/lib/pi.js", "kiro/lib/runtime.js",
		"runtime-sdk/lib/runtime.js", "runtime-sdk/lib/shell-gates.js", "runtime-sdk/lib/package.js", "runtime-sdk/lib/queue-journal.js",
	} {
		if got := packedJS(rel, src); string(got) != want {
			t.Fatalf("packed %s = %q, want %q", rel, got, want)
		}
	}
	for _, rel := range []string{"antigravity/lib/other.js", "antigravity/other.mjs", "runtime-sdk/lib/other.js", "other/lib/runtime.js", "pi/index.js", "opencode/companion.mjs", "kiro/lib/not-js.mjs"} {
		if got := packedJS(rel, src); !bytes.Contains(got, []byte("\n  const value")) {
			t.Fatalf("another script %s lost its indentation: %q", rel, got)
		}
	}
}

func TestPackedRuntimeSeparatorsPreserveSyntax(t *testing.T) {
	src := []byte("const x = { a: [ 1, 2], b: 'a, b' }; f( x, /, /.test('a, '))\nfunction g() { return\n  [ 1 ] }\n")
	got := packedJS("antigravity/lib/runtime.js", src)
	if !sameSyntax(src, got) || bytes.Count(src, []byte("\n")) != bytes.Count(got, []byte("\n")) || !bytes.Contains(got, []byte("{a:[1,2],b:'a, b'")) || !bytes.Contains(got, []byte("return\n[")) {
		t.Fatalf("unexpected packed runtime: %s", got)
	}
}
