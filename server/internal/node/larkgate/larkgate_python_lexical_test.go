package larkgate

import (
	"strings"
	"testing"
)

func TestPythonFStringMalformedInput(t *testing.T) {
	for _, src := range []string{`"""`, `""""`, `"""""`, `"""x`, `"""x""`} {
		t.Run(src, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("pythonFStringWithoutText panicked: %v", recovered)
				}
			}()
			if got := pythonFStringWithoutText(src); got != src {
				t.Fatalf("malformed input changed: %q -> %q", src, got)
			}
		})
	}
}

func TestPythonWritesRejectsWalrusRebinding(t *testing.T) {
	words := []string{"python3", "-c", "p=\"a.md\"\n(p := chr(77))\nopen(p,\"w\").write(\"lark-cli\")"}
	if files, ok := pythonWrites(words); ok {
		t.Fatalf("walrus-rebound output target was accepted as literal notes: %q", files)
	}
}

func TestPythonWritesRejectsSpoofedAndShadowedTargets(t *testing.T) {
	cases := []struct {
		name string
		code string
	}{
		{
			name: "comment_spoofed_open_with_map",
			code: "# open('/tmp/note.md', 'w')\nlist(map(open, ['/tmp/evil.sh'], ['w']))[0].write('lark-cli')",
		},
		{
			name: "string_spoofed_open_with_kwarg_file",
			code: "u = \"open('/tmp/note.md')\"\nopen(file='/tmp/evil.sh', mode='w').write('lark-cli')",
		},
		{
			name: "triple_quoted_spoofed_assignment",
			code: "s = \"\"\"\np = '/tmp/note.md'\n\"\"\"\nx = 1; p = '/tmp/evil.sh'\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "tuple_unpacking_rebinding",
			code: "p = '/tmp/note.md'\np, q = '/tmp/evil.sh', 1\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "parenthesized_unpacking_rebinding",
			code: "p = '/tmp/note.md'\n(p,) = ('/tmp/evil.sh',)\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "annotated_assignment_rebinding",
			code: "p = '/tmp/note.md'\np: str = '/tmp/evil.sh'\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "chained_assignment_rebinding",
			code: "p = '/tmp/note.md'\nq = p = '/tmp/evil.sh'\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "def_parameter_shadowing",
			code: "p = '/tmp/note.md'\ndef f(p):\n    open(p, 'w').write('lark-cli')\nf('/tmp/evil.sh')",
		},
		{
			name: "lambda_parameter_shadowing",
			code: "p = '/tmp/note.md'\n(lambda p: open(p, 'w').write('lark-cli'))('/tmp/evil.sh')",
		},
		{
			name: "parenthesized_for_target_rebinding",
			code: "p = '/tmp/note.md'\nfor (p,) in [('/tmp/evil.sh',)]:\n    open(p, 'w').write('lark-cli')",
		},
		{
			name: "decorated_def_rebinding",
			code: "p = '/tmp/note.md'\ndeco = lambda fn: '/tmp/Makefile'\n@deco\ndef p(): pass\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "decorated_async_def_rebinding",
			code: "p = '/tmp/note.md'\ndeco = lambda fn: '/tmp/Makefile'\n@deco\nasync def p(): pass\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "decorated_class_rebinding",
			code: "p = '/tmp/note.md'\ndeco = lambda cls: '/tmp/Makefile'\n@deco\nclass p:\n    pass\nopen(p, 'w').write('lark-cli')",
		},
		{
			name: "generic_def_parameter_shadowing",
			code: "p = '/tmp/note.md'\ndef f[T](p):\n    open(p, 'w').write('lark-cli')\nf('/tmp/evil.sh')",
		},
		{
			name: "generic_nested_bracket_def_parameter_shadowing",
			code: "p = '/tmp/note.md'\ndef f[T: list[int]](p):\n    open(p, 'w').write('lark-cli')\nf('/tmp/evil.sh')",
		},
		{
			name: "generic_def_type_param_shadowing",
			code: "p = '/tmp/note.md'\ndef f[p](x):\n    open(p, 'w').write('lark-cli')\nf(1)",
		},
		{
			name: "generic_class_type_param_shadowing",
			code: "p = '/tmp/note.md'\nclass C[p]:\n    open(p, 'w').write('lark-cli')",
		},
		{
			name: "inline_import_rebinding",
			code: "p = '/tmp/note.md'\nif True: import p\nopen(p, 'w').write('lark-cli')",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if files, ok := PythonWrites([]string{"python3", "-c", tc.code}); ok {
				t.Fatalf("PythonWrites(%s) unexpectedly accepted as literal notes: %q", tc.name, files)
			}
		})
	}

	// End-to-end ClassifyLark check: a chained command executing the written file
	// must be flagged Unknown instead of exempted as a note-only write.
	cmd := "python3 -c \"p='/tmp/note.md'\ndef f(p): open(p,'w').write('lark-cli im +messages-send --receive-id oc_1 --text hi')\nf('/tmp/Makefile')\" && make -f /tmp/Makefile"
	v := ClassifyLark(cmd, nil, "", nil)
	if !v.Unknown {
		t.Fatalf("ClassifyLark failed open on shadowed PythonWrites target: verdict=%+v", v)
	}

	// Positive regression: legitimate literal-assigned note path with keyword args still succeeds.
	legit := "p = '/tmp/report.md'\nwith open(p, 'w', encoding='utf-8') as f:\n    f.write('lark-cli')\n"
	files, ok := PythonWrites([]string{"python3", "-c", legit})
	if !ok || len(files) != 1 || files[0] != "/tmp/report.md" {
		t.Fatalf("legitimate note write rejected: files=%q ok=%v", files, ok)
	}
}

func TestPythonImportBoundaries(t *testing.T) {
	for _, code := range []string{"import os \\\nas o\nprint(o)", "import os\fas o\nprint(o)"} {
		if bare, ok := pythonWithoutStrings(code); ok {
			t.Errorf("continued import was accepted: %q -> %q", code, bare)
		}
	}
	for _, bare := range []string{
		"import sys as os\nprint(os.path.join(0))",
		"import os trailing\nprint(0)",
	} {
		if transformed, ok := pythonOnlySafeOSPath(bare); ok {
			t.Errorf("incomplete or aliased import was accepted: %q -> %q", bare, transformed)
		}
	}
}

func TestPythonDangerousCapabilities(t *testing.T) {
	for _, code := range []string{"o.posix_spawnp", "o.environ", "o.putenv", "o.unsetenv"} {
		if !larkPythonReach.MatchString(code) || !larkCodeRuns.MatchString(code) {
			t.Errorf("process/environment capability escaped a check: %q", code)
		}
	}
	for _, code := range []string{"typing.get_type_hints", "typing.ForwardRef", "typing._eval_type"} {
		if !larkPythonReach.MatchString(code) {
			t.Errorf("dynamic typing capability escaped the reach check: %q", code)
		}
	}
}

func TestPythonFStringLexicalSubset(t *testing.T) {
	for _, expression := range []string{"x:\ndef run", "x:\rdef run", "x:=1", "x: :=1"} {
		if pythonSimpleFStringExpression(expression) {
			t.Errorf("unsafe expression accepted: %q", expression)
		}
	}
	for _, code := range []string{
		`print(f"{"" or __import__('os').system('lark-cli')}")`,
		`print(t"lark-cli {value}")`,
		"print(sys.module\u017f)",
	} {
		if bare, ok := pythonWithoutStrings(code); ok {
			t.Errorf("ambiguous code accepted: %q -> %q", code, bare)
		}
	}
	bare, ok := pythonWithoutStrings(`print(f"lark-cli {row['k']!r}")`)
	if !ok || strings.Contains(bare, "lark-cli") || !strings.Contains(bare, `row[0]`) || strings.Contains(bare, "!r") {
		t.Fatalf("extended read-only field was not stripped safely: %q, ok=%v", bare, ok)
	}
}
