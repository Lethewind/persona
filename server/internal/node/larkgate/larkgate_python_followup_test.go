package larkgate

import "testing"

func TestLarkPythonFollowupReadOnly(t *testing.T) {
	for _, tc := range []struct{ name, command string }{
		{name: "inert pipeline tails preserve a CLI binding", command: `LARK=/usr/local/bin/lark-cli; timeout 25 "$LARK" docs +fetch --doc-id example --as user 2>&1 | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"])'; timeout 20 "$LARK" docs +search --query example --as user --format json 2>&1 | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"])' 2>&1 || true`},
		{name: "literal os path calls", command: `python3 -c 'import os; print("lark-cli", os.path.join("a", "b"), os.path.exists("a"))'`},
		{name: "read-only log paths and formatted records", command: `python3 - <<'EOF'
import glob, json, os, sys
row=json.loads(sys.stdin.read())
root=os.path.join("/tmp", "logs")
path=os.path.normpath(os.path.abspath(root))
print(os.path.exists(path), os.path.isfile(path), os.path.basename(path), os.path.dirname(path), os.path.splitext(path))
print(f"lark-cli {str(row.get('content',''))[:350]!r}")
EOF`},
		{name: "dictionary key and conversion", command: `python3 - <<'EOF'
row={"k":"v"}
print(f"lark-cli {row['k']!s}")
EOF`},
		{name: "CRLF is normalized as source whitespace", command: "python3 -c 'import sys\r\nprint(\"lark-cli\")'"},
		{name: "non-ASCII text remains data", command: "python3 -c 'print(\"lark-cli \u4e2d\u6587\")'"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, 0) })
	}
}

func TestLarkPythonFollowupFailClosed(t *testing.T) {
	for _, tc := range []struct{ name, command string }{
		{name: "non-inert tail still stops binding propagation", command: `LARK=/usr/local/bin/lark-cli; printf x | python3 -c 'import os; os.system("true")'; "$LARK" docs +fetch --doc-id example`},
		{name: "assigned tail still stops binding propagation", command: `LARK=/usr/local/bin/lark-cli; printf x | X=1 python3 -c 'import sys; print(sys.stdin.read())'; "$LARK" docs +fetch --doc-id example`},
		{name: "redirected tail still stops binding propagation", command: `LARK=/usr/local/bin/lark-cli; printf x | python3 -c 'import sys; print(sys.stdin.read())' >/tmp/lark-gate-followup-output; "$LARK" docs +fetch --doc-id example`},
		{name: "file-writing Python tail still stops binding propagation", command: `LARK=/usr/local/bin/lark-cli; printf x | python3 -c 'open("/tmp/lark-gate-tail-script", "w").write("lark-cli")'; "$LARK" docs +fetch --doc-id example`},
		{name: "output wrapper tail still stops binding propagation", command: `LARK=/usr/local/bin/lark-cli; printf x | time -o /tmp/lark-gate-time-output python3 -c 'import sys; print(sys.stdin.read())'; "$LARK" docs +fetch --doc-id example`},
		{name: "single Python command still stops binding propagation", command: `LARK=/usr/local/bin/lark-cli; python3 -c 'print("lark-cli")'; "$LARK" docs +fetch --doc-id example`},
		{name: "os module alias", command: `python3 -c 'import os; o=os; print("lark-cli", o)'`},
		{name: "os import alias", command: `python3 -c 'import os as o; print("lark-cli", o.path.join("a", "b"))'`},
		{name: "continued os import alias and spawn", command: "python3 -c 'import os \\\nas o\no.posix_spawnp(\"lark-cli\", [\"lark-cli\", \"--version\"], o.environ)'"},
		{name: "form-feed os import alias and environment", command: "python3 -c 'import os\fas o\nprint(\"lark-cli\", o.environ)'"},
		{name: "continued import cannot hide another module", command: "python3 -c 'import sys, \\\nhttp.client\nprint(\"lark-cli\")'"},
		{name: "os as an import target", command: `python3 -c 'import sys as os; print("lark-cli", os.path.join("a", "b"))'`},
		{name: "from os import", command: `python3 -c 'from os import path; print("lark-cli", path.join("a", "b"))'`},
		{name: "os environment", command: `python3 -c 'import os; print("lark-cli", os.environ)'`},
		{name: "os dynamic subscript", command: `python3 -c 'import os; print("lark-cli", os["path"])'`},
		{name: "os path function alias", command: `python3 -c 'import os; f=os.path.join; print("lark-cli", f("a", "b"))'`},
		{name: "cross-line os path function alias", command: "python3 - <<'EOF'\nimport os\nf = os.path.join\n(0)\nprint(\"lark-cli\")\nEOF"},
		{name: "os path followed by process execution", command: `python3 -c 'import os; print(os.path.join("a", "b")); os.system("lark-cli im +messages-send --text hello")'`},
		{name: "format specification def injection", command: "python3 -c 'if False: f\"\"\"lark-cli {0:\ndef run\n}\"\"\"\nrun(\"lark-cli im +messages-send --text hello\")'"},
		{name: "format specification class injection", command: "python3 -c 'if False: f\"\"\"lark-cli {0:\nclass run\n}\"\"\"\nrun(\"lark-cli im +messages-send --text hello\")'"},
		{name: "format specification import injection", command: "python3 -c 'if False: f\"\"\"lark-cli {0:\nfrom json import run\n}\"\"\"\nrun(\"lark-cli im +messages-send --text hello\")'"},
		{name: "walrus rebinds an output target", command: `python3 -c 'p="a.md"; f"lark-cli {(p := chr(77))}"; open(p,"w").write("x")'`},
		{name: "formatter dynamic process lookup", command: `python3 -c 'import string, sys; f=string.Formatter(); m=f.get_field("0.modules",[sys],{})[0]; list(map(f.get_field("0.system",[m["os"]],{})[0], ["lark-cli im +messages-send --text hello"]))'`},
		{name: "same-quote nested field", command: `python3 - <<'EOF'
print(f"{"" or __import__('os').system('lark-cli im +messages-send --text hello')}")
EOF`},
		{name: "backslash does not escape a replacement brace", command: `python3 - <<'EOF'
print(f"\{"" or __import__('os').system('lark-cli --version')}")
EOF`},
		{name: "inner triple quotes cannot desynchronize the scanner", command: `python3 - <<'EOF'
print(f"lark-cli {'''a' ''' and __import__(chr(111)+chr(115)).system('lark-cli --version') or ''' 'a'''}")
EOF`},
		{name: "template string interpolation", command: `python3 - <<'EOF'
print(t"lark-cli {__import__('os').system('lark-cli im +messages-send --text hello')}")
EOF`},
		{name: "NFKC-normalized process attributes", command: "python3 -c 'import sys; list(map(sys.module\u017f[\"os\"].sy\u017ftem, [\"lark-cli --version\"]))'"},
		{name: "raw f-string process expression", command: `python3 - <<'EOF'
import sys
print(rf"lark-cli {__import__('os').system('lark-cli im +messages-send --text hello')}")
EOF`},
		{name: "triple f-string process expression", command: `python3 - <<'EOF'
import sys
print(f"""lark-cli {__import__('os').system('lark-cli im +messages-send --text hello')}""")
EOF`},
		{name: "backslash in a replacement field", command: `python3 - <<'EOF'
import sys
print(f"lark-cli {getattr(sys, '\x6dules')}")
EOF`},
		{name: "comment in a replacement field", command: "python3 - <<'EOF'\nimport sys\nprint(f\"\"\"lark-cli {0 # comment\n}\"\"\")\nEOF"},
		{name: "bare carriage return ends a comment", command: "python3 -c '# note\r__import__(\"os\").system(\"lark-cli --version\")'"},
		{name: "typing forward references cannot evaluate code", command: `python3 - <<'EOF'
import typing
def f(x: "__import__('os').system('lark-cli --version')"): pass
typing.get_type_hints(f)
EOF`},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, 1) })
	}
}
