package larkgate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLarkLiteralCommandPrefixes(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"interpreter prefix", `READER="python3 -I -B /opt/example/reader.py"; timeout 60 $READER list < /dev/null 2>&1 | head -30`, 0},
		{"CLI read prefix", `READER="lark-cli docs +fetch"; $READER --doc-id example | jq .`, 0},
		{"prefix in nested shell", `bash -c 'READER="python3 -I -B /opt/example/reader.py"; timeout 60 $READER list'`, 0},
		{"nested CLI read prefix", `sh -c 'READER="lark-cli docs +fetch"; $READER --doc-id example'`, 0},
		{"unknown command prefix", `READER="$(choose_reader)"; $READER list`, 1},
		{"CLI write prefix", `READER="lark-cli im +messages-send --chat-id oc_example --text hello"; $READER`, 1},
		{"gated write prefix", `REQUEST="ex POST /messages/example/recall"; $REQUEST`, 1},
		{"write in nested prefix", `bash -c 'REQUEST="ex POST /messages/example/recall"; $REQUEST'`, 1},
		{"write after expanded read", `REQUEST="ex GET /health"; $REQUEST; ex POST /messages/example/recall`, 1},
		{"prefix before conditional suffix", `READER="python3 -I -B /opt/example/reader.py"; timeout 60 $READER list | head; cd /tmp && python3 verify.py`, 0},
		{"write in conditional suffix", `REQUEST="ex GET /health"; $REQUEST; cd /tmp && ex POST /messages/example/recall`, 1},
		{"literal arguments in nested shell", `F=/tmp/example.log; timeout 590 bash -c "until grep -qE 'done|STOP' $F; do sleep 10; done"; cat $F`, 0},
		{"nested write after literal argument expansion", `F=/tmp/example.log; bash -c "cat $F; ex POST /messages/example/recall"`, 1},
		{"nested write through expanded executable", `F=ex; bash -c "$F POST /messages/example/recall"`, 1},
		{"literal remote script fragments", `SCRIPT='uname -r; uptime -s'; timeout 40 ssh host "ssh other '$SCRIPT; systemctl is-active example'" 2>&1; timeout 40 ssh host "ssh third '$SCRIPT; ss -ltnH | head -2'" 2>&1`, 0},
		{"remote script fragment with CLI write", `SCRIPT='lark-cli im +messages-send --chat-id oc_example --text hello'; ssh host "$SCRIPT"`, 1},
		{"nested script fragment with gated write", `SCRIPT='ex POST /messages/example/recall'; bash -c "$SCRIPT"`, 1},
		{"nested while read filter", `bash -c 'T=/tmp/example.log; timeout 60 grep -a -n "timestamp" $T | cut -d: -f1 | while read n; do sed -n "${n}p" $T | python3 -I -c "import json,sys; print(json.load(sys.stdin))"; done'`, 0},
		{"block before gated read", `cd /tmp && { f=$(git ls-files | grep -m1 review); echo "$f"; grep -n model "$f" | head; }; ex GET /accounts | python3 -c 'import json,sys; print(json.load(sys.stdin))' | tail`, 0},
		{"write inside block", `{ f=example; echo "$f"; ex POST /messages/$f/recall; }; ex GET /accounts`, 1},
		{"shell punctuation in a value stays unknown", `READER="python3 /opt/example/reader.py; lark-cli im +messages-send --text hello"; $READER`, 1},
		{"expanded opaque program before a read", `READER="python3 -I -B /opt/example/reader.py"; $READER list; lark-cli docs +fetch --doc-id example`, 0},
		{"expanded opaque program after a read", `READER="python3 -I -B /opt/example/reader.py"; lark-cli docs +fetch --doc-id example; $READER list`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkLiteralPrefixesAcrossIndependentReads(t *testing.T) {
	for _, tc := range []struct {
		name, command string
	}{
		{"relative assignment after directory change", `cd /tmp; READER=./reader.sh; $READER list`},
		{"null redirect after assignment", `READER=/tmp/reader.sh; ls /tmp 2>/dev/null; $READER list`},
		{"descriptor duplication after assignment", `READER=/tmp/reader.sh; ls /tmp 2>&1; $READER list`},
		{"glob before assignment", `ls /tmp/*/; READER=/tmp/reader.sh; $READER list`},
		{"scalar parameter before assignment", `ls "$HOME"; READER=/tmp/reader.sh; $READER list`},
		{"brace expansion before assignment", `echo {one,two}; READER=/tmp/reader.sh; $READER list`},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, 0) })
	}
}

func TestLarkLiteralPrefixTrackedDirectories(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command string
	}{
		{"explicit current directory child", `cd ` + root + `; cd ./sub; READER=./reader.sh; $READER list`},
		{"literal parent directory", `cd ` + filepath.Join(root, "sub") + `; cd ..; READER=./reader.sh; $READER list`},
		{"leave and return to binding directory", `cd ` + root + `; READER=./reader.sh; cd ` + filepath.Join(root, "sub") + `; cd ` + root + `; $READER list`},
		{"current directory no-op", `cd ` + root + `; cd .; READER=./reader.sh; $READER list`},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, 0) })
	}
}

func TestLarkLiteralPrefixIndependentReadSafety(t *testing.T) {
	gate := exampleGate("")
	missing := filepath.Join(t.TempDir(), "missing")
	directoryRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(directoryRoot, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	nestedDirectory := filepath.Join(directoryRoot, "a", "b", "c")
	if err := os.MkdirAll(nestedDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	// Reach the filesystem root without assuming how many components t.TempDir contains.
	rootAscent, err := filepath.Rel(nestedDirectory, string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	directoryFile := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(directoryFile, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"assignment before directory change", `READER=./reader.sh; cd /tmp; $READER list`, 1},
		{"assignment before second directory change", `cd /tmp; READER=./reader.sh; cd /var; $READER list`, 1},
		{"relative directory change stays unknown", `cd /tmp; cd subdirectory; READER=./reader.sh; $READER list`, 1},
		{"unknown directory relative pipeline stays unknown", `cd /tmp; cd subdirectory; READER=./reader.sh; $READER list | cat`, 1},
		{"existing relative directory change stays unknown", `cd ` + directoryRoot + `; cd sub; READER=./reader.sh; $READER list`, 1},
		{"bare executable after directory change", `cd /tmp; READER=reader.sh; $READER list`, 1},
		{"relative CLI after directory change", `cd /tmp; READER=./lark-cli; $READER docs +fetch --doc-id example`, 1},
		{"relative gate command after directory change", `cd /tmp; REQUEST=./ex; $REQUEST GET /health`, 1},
		{"relative gate read after directory change", `cd /tmp; REQUEST=./ex.sh; $REQUEST GET /health`, 1},
		{"relative gate write after directory change", `cd /tmp; REQUEST=./ex.sh; $REQUEST POST /messages/example/recall`, 1},
		{"gate write after null redirect", `REQUEST=/tmp/example/scripts/ex.sh; ls /tmp 2>/dev/null; $REQUEST POST /messages/example/recall`, 1},
		{"gate deletion after read glob", `ls /tmp/*/; REQUEST=/tmp/example/scripts/ex.sh; $REQUEST DELETE /messages/example`, 1},
		{"command substitution before assignment", `ls $(choose_path); READER=/tmp/reader.sh; $READER list`, 1},
		{"process substitution before assignment", `cat <(printf example); READER=/tmp/reader.sh; $READER list`, 1},
		{"arithmetic expansion before assignment", `ls $((1 + 1)); READER=/tmp/reader.sh; $READER list`, 1},
		{"parameter assignment before assignment", `ls ${OTHER:=/tmp}; READER=/tmp/reader.sh; $READER list`, 1},
		// A literal file write keeps unrelated bindings (#21575), but not one whose file it may replace.
		{"literal file output keeps an unrelated assignment", `READER=/tmp/reader.sh; ls /tmp > /tmp/listing; $READER list`, 0},
		{"file output over the bound file clears assignment", `READER=/tmp/reader.sh; ls /tmp > /tmp/reader.sh; $READER list`, 1},
		{"dynamic redirect clears assignment", `READER=/tmp/reader.sh; ls /tmp 2>$ERROR_FILE; $READER list`, 1},
		{"environment assignment clears binding", `READER=/tmp/reader.sh; EXAMPLE=value ls /tmp; $READER list`, 1},
		{"unsupported wrapper stops resolution", `xargs ls /tmp/*/; READER=/tmp/reader.sh; $READER list`, 1},
		{"dynamic reassignment stays unknown", `READER=/tmp/reader.sh; ls /tmp 2>/dev/null; READER=$(choose_reader); $READER list`, 1},
		{"named descriptor null redirect clears binding", `READER=/tmp/reader.sh; ls /tmp {READER}>/dev/null; $READER list`, 1},
		{"named descriptor duplication clears binding", `READER=/tmp/reader.sh; ls /tmp {fd}>&1; $READER list`, 1},
		{"ampersand output clears binding", `READER=/tmp/reader.sh; ls /tmp &>/dev/null; $READER list`, 1},
		{"clobber output clears binding", `READER=/tmp/reader.sh; ls /tmp >|/dev/null; $READER list`, 1},
		{"descriptor close clears binding", `READER=/tmp/reader.sh; ls /tmp >&-; $READER list`, 1},
		{"source descriptor three clears binding", `READER=/tmp/reader.sh; ls /tmp 3>&1; $READER list`, 1},
		{"target descriptor three clears binding", `READER=/tmp/reader.sh; ls /tmp 2>&3; $READER list`, 1},
		{"input descriptor duplication clears binding", `READER=/tmp/reader.sh; cat <&0; $READER list`, 1},
		{"here string clears binding", `READER=/tmp/reader.sh; cat <<< example; $READER list`, 1},
		{"read-write redirect clears binding", `READER=/tmp/reader.sh; ls /tmp <> /dev/null; $READER list`, 1},
		{"here document clears binding", "READER=/tmp/reader.sh; cat <<'EOF'\nexample\nEOF\n$READER list", 1},
		{"stdout device target clears binding", `READER=/tmp/reader.sh; ls /tmp >/dev/stdout; $READER list`, 1},
		{"zsh parameter subscript clears binding", `READER=/tmp/reader.sh; echo $HOME[READER=7]; $READER list`, 1},
		{"zsh parameter modifier clears binding", `READER=/tmp/reader.sh; echo $HOME:F:READER=7:h; $READER list`, 1},
		{"quoted zsh parameter modifier clears binding", `READER=/tmp/reader.sh; echo "$HOME:F:READER=7:h"; $READER list`, 1},
		{"special parameter modifier clears binding", `READER=/tmp/reader.sh; echo $#HOME:F:READER=7:h; $READER list`, 1},
		{"zsh tilde flag subscript clears binding", `READER=/tmp/reader.sh; echo $~HOME[READER=7]; $READER list`, 1},
		{"zsh equals flag subscript clears binding", `READER=/tmp/reader.sh; ls $=HOME[READER=7]; $READER list`, 1},
		{"zsh caret flag subscript clears binding", `READER=/tmp/reader.sh; cat $^HOME[READER=7]; $READER list`, 1},
		{"zsh plus flag subscript clears binding", `READER=/tmp/reader.sh; echo $+HOME[READER=7]; $READER list`, 1},
		{"zsh non ASCII subscript clears binding", `READER=/tmp/reader.sh; echo $é[READER=7]; $READER list`, 1},
		{"zsh tilde modifier glob clears binding", `READER=/tmp/reader.sh; echo $~HOME:F:READER=7:h/*; $READER list`, 1},
		{"zsh glob qualifier clears binding to CLI", `READER=/tmp/reader.sh; X='mp(e:READER=lark-c\li:)'; echo /[t]$~X; $READER im +messages-send --chat-id oc_example --text hello`, 1},
		{"dollar at is not scalar", `echo "$@"; READER=/tmp/reader.sh; $READER list`, 1},
		{"dollar star is not scalar", `echo $*; READER=/tmp/reader.sh; $READER list`, 1},
		{"array parameter is not scalar", `echo ${X[1]}; READER=/tmp/reader.sh; $READER list`, 1},
		{"length parameter is not scalar", `echo ${#X}; READER=/tmp/reader.sh; $READER list`, 1},
		{"indirect parameter is not scalar", `echo ${!X}; READER=/tmp/reader.sh; $READER list`, 1},
		{"extended glob stays unknown", `ls /tmp/@(one|two); READER=/tmp/reader.sh; $READER list`, 1},
		{"sort scalar is not independent", `sort "$HOME"; READER=/tmp/reader.sh; $READER list`, 1},
		{"find glob is not independent", `find /tmp/*; READER=/tmp/reader.sh; $READER list`, 1},
		{"timeout wrapper stops independent read", `timeout 5 ls "$HOME"; READER=/tmp/reader.sh; $READER list`, 1},
		{"env wrapper stops independent read", `env ls /tmp/*; READER=/tmp/reader.sh; $READER list`, 1},
		{"uniq output operand is not independent", `uniq "$INPUT" "$OUTPUT" | cat; READER=/tmp/reader.sh; $READER list`, 1},
		{"ps is not independent", `ps "$HOME" | cat; READER=/tmp/reader.sh; $READER list`, 1},
		{"stat is not independent", `stat "$HOME" | cat; READER=/tmp/reader.sh; $READER list`, 1},
		{"du is not independent", `du "$HOME" | cat; READER=/tmp/reader.sh; $READER list`, 1},
		{"df is not independent", `df "$HOME" | cat; READER=/tmp/reader.sh; $READER list`, 1},
		{"previous directory stays unknown", `cd /tmp; READER=./reader.sh; cd -; $READER list`, 1},
		{"other user home stays unknown", `cd /tmp; READER=./reader.sh; cd ~other; $READER list`, 1},
		{"directory option stays unknown", `cd /tmp; READER=./reader.sh; cd -P /tmp; $READER list`, 1},
		{"bare cd stays unknown", `cd; READER=./reader.sh; $READER list`, 1},
		{"missing directory stays unknown", `cd ` + missing + `; READER=./reader.sh; $READER list`, 1},
		{"file instead of directory stays unknown", `cd ` + directoryFile + `; READER=./reader.sh; $READER list`, 1},
		{"unanchored relative executable stays unknown", `cd /tmp; READER=sub/reader.sh; $READER list`, 1},
		{"parent relative executable stays unknown", `cd /tmp; READER=./../reader.sh; $READER list`, 1},
		{"system bin directory stays unknown", `cd /bin; READER=./cat; $READER list`, 1},
		{"system usr bin directory stays unknown", `cd /usr/bin; READER=./cat; $READER list`, 1},
		{"joined bin directory stays unknown", `cd /; READER=./bin/cat; lark-cli docs +fetch --doc-id example | $READER`, 1},
		{"joined usr bin directory stays unknown", `cd /usr; READER=./bin/cat; lark-cli docs +fetch --doc-id example | $READER`, 1},
		{"joined root usr bin directory stays unknown", `cd /; READER=./usr/bin/cat; lark-cli docs +fetch --doc-id example | $READER`, 1},
		{"nested cwd system directory stays unknown", `cd ` + nestedDirectory + `; bash -c 'cd ` + rootAscent + `; READER=./usr/bin/cat; lark-cli docs +fetch --doc-id example | $READER'`, 1},
		{"parent relative gate read stays unknown", `cd /tmp; REQUEST=../example/scripts/ex.sh; $REQUEST GET /health`, 1},
		{"nested relative CLI stays unknown", `cd /tmp; READER=./sub/lark-cli; $READER docs +fetch --doc-id example`, 1},
		{"pushd stays unknown", `pushd /tmp; READER=./reader.sh; $READER list`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards, gate) })
	}
}

func TestLarkLiteralPrefixCodexShellApprovalShapes(t *testing.T) {
	gate := exampleGate("")
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"wrapped independent read", `/bin/zsh -lc 'READER=/tmp/reader.sh; ls /tmp 2>&1; $READER list'`, 0},
		{"wrapped named descriptor", `/bin/zsh -lc 'READER=/tmp/reader.sh; ls /tmp {READER}>/dev/null; $READER list'`, 1},
		{"wrapped zsh subscript", `/bin/zsh -lc 'READER=/tmp/reader.sh; echo $HOME[READER=7]; $READER list'`, 1},
		{"wrapped zsh modifier", `/bin/zsh -lc 'READER=/tmp/reader.sh; ls $HOME:F:READER=7:h; $READER list'`, 1},
		{"wrapped zsh glob qualifier clears binding to CLI", `/bin/zsh -lc 'READER=/tmp/reader.sh; X="mp(e:READER=lark-c\li:)"; ls /[t]$~X; $READER im +messages-send --chat-id oc_example --text hello'`, 1},
		{"wrapped gate write", `/bin/zsh -lc 'REQUEST=/tmp/example/scripts/ex.sh; ls /tmp 2>&1; $REQUEST POST /messages/example/recall'`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards, gate) })
	}
}

func TestLarkReadCommandSubstitutions(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"read saved and formatted", `for i in $(seq 1 2); do out=$(timeout 30 lark-cli im +chat-messages-list --chat-id oc_$i --as user); n=$(printf '%s' "$out" | python3 -I -c 'import sys,json; d=json.load(sys.stdin); print(len(d))'); if [ "${n:-0}" -gt 0 ]; then echo "$n"; fi; sleep 1; done`, 0},
		{"write in substitution", `out=$(lark-cli im +messages-send --chat-id oc_example --text hello); echo "$out"`, 1},
		{"read substituted into eval", `out=$(lark-cli docs +fetch --doc-id example); eval "$out"`, 1},
		{"read substituted into shell", `out=$(lark-cli docs +fetch --doc-id example); sh -c "$out"`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkLiteralLoopCommandAssignments(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"literal loop executable", `QUERY=/opt/example/metric; for psm in dev host; do timeout 90 $QUERY --json apm metric query "sum{job=$psm}" > /tmp/metric-$psm.json 2>/tmp/metric-$psm.err; done`, 0},
		// Leading `cd /tmp &&` always succeeds (matching larkLiteralConstants), so the assignment feeds the loop;
		// conditional assignments after any other directory remain unknown.
		{"leading cd /tmp && literal loop assignment resolves", `cd /tmp && QUERY=/opt/example/metric; for psm in dev host; do timeout 90 $QUERY --json apm metric query "sum{job=$psm}" > /tmp/metric-$psm.json; echo "$psm rc=$?"; done`, 0},
		{"conditional literal loop assignment stays unknown", `cd /usr && QUERY=/opt/example/metric; for psm in dev host; do timeout 90 $QUERY --json apm metric query "sum{job=$psm}" > /tmp/metric-$psm.json; echo "$psm rc=$?"; done`, 1},
		{"conditional assignment cannot hide a deletion route", `action=delete; false && action=read; for i in one; do ex GET "/documents/$action"; done`, 1},
		{"conditional gated write assignment", `cd /tmp && QUERY=ex; for id in one; do $QUERY POST /messages/$id/recall; done`, 1},
		{"literal loop with environment", `QUERY=/opt/example/metric; for id in one two; do TOKEN="$(auth token)" timeout 60 $QUERY query --id $id > /tmp/query-$id.json; done`, 0},
		{"literal loop with heredoc reader", "QUERY=/opt/example/metric; for id in one two; do timeout 60 $QUERY query --id $id > /tmp/query-$id.json; python3 -I - /tmp/query-$id.json <<'EOF'\nimport sys\nprint(len(open(sys.argv[1]).read()))\nEOF\ndone", 0},
		{"literal loop with result reader", "QUERY=/opt/example/metric; for id in one two; do TOKEN=\"$(auth token)\" timeout 60 $QUERY query --id $id > /tmp/query-$id.json; python3 -I - /tmp/query-$id.json <<'EOF'\nimport sys\nprint(len(open(sys.argv[1]).read()))\nEOF\ndone", 0},
		{"literal loop checksum", `for f in /opt/example/personad; do $f --version 2>&1 | head -1; sha256sum $f; cat $f.version 2>/dev/null; done`, 0},
		{"gated write through loop assignment", `QUERY=ex; for id in one; do $QUERY POST /messages/$id/recall; done`, 1},
		{"write after expanded loop", `QUERY=/opt/example/metric; for id in one; do $QUERY query --id $id; done; lark-cli im +messages-send --chat-id oc_example --text hello`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkLiteralQueryAndSedAddresses(t *testing.T) {
	query := filepath.Join(t.TempDir(), "accounts") + "?fresh=1"
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"unmatched GET query glob", `ex GET ` + query, 0},
		{"quoted GET query", `ex GET '/accounts?fresh=1'`, 0},
		{"POST with the same query", `ex POST ` + query, 1},
		{"glob in query value", `ex GET /accounts?fresh=*`, 1},
		{"another argument after the query", `ex GET /accounts?fresh=1 /messages/example/delete`, 1},
		{"read through sed addresses", `lark-cli im +chat-messages-list --as user --chat-id oc_example 2>&1 | sed -n '/## Messages/,/## Summary/p' | head -14`, 0},
		{"sed e command", `lark-cli docs +fetch --doc-id example | sed -n '/Messages/e lark-cli im +messages-send --text hello'`, 1},
		{"sed substitution e flag", `lark-cli docs +fetch --doc-id example | sed -n 's/.*/lark-cli im +messages-send --text hello/e'`, 1},
		{"sed substitution w flag", `lark-cli docs +fetch --doc-id example | sed -n 's/Messages/Summary/w /tmp/example-output'`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkContactSearchIsARead(t *testing.T) {
	assertAssistantBypassClassification(t, `lark-cli contact +search-user --as user --query example`, 0)
	// Risk metadata remains authoritative when it says a same-named command writes.
	v := classifyLark(`lark-cli contact +search-user --as user --query example`, nil, "", func([]string) string { return "write" })
	if len(v.Calls) != 1 || v.Calls[0].Risk != "write" || !v.CliWrite {
		t.Fatalf("reported write risk was lost: %+v", v)
	}
}

func TestLarkUnparsedWrapperGateNames(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"env split string gated write", `env -S "ex POST /messages/example/recall"`, 1},
		{"env long split string gated write", `env --split-string="ex POST /messages/example/recall"`, 1},
		{"direct gated write control", `ex POST /messages/example/recall`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkResolvedPrefixScope(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"direct read piped into script", `lark-cli docs +fetch --doc-id example | python3 /opt/example/reader.py`, 1},
		{"variable read piped into script", `READER="python3 /opt/example/reader.py"; lark-cli docs +fetch --doc-id example | $READER`, 1},
		{"direct script piped into read", `python3 /opt/example/reader.py | lark-cli docs +fetch --doc-id example`, 1},
		{"variable script piped into read", `READER="python3 /opt/example/reader.py"; $READER | lark-cli docs +fetch --doc-id example`, 1},
		{"same words in a later literal segment", `READER="python3 /opt/example/reader.py"; $READER; python3 /opt/example/reader.py; lark-cli docs +fetch --doc-id example`, 1},
		{"resolved script in a separate sequential pipeline", `READER="python3 /opt/example/reader.py"; timeout 60 $READER list < /dev/null 2>&1 | head -30; lark-cli contact +search-user --as user --query example 2>/dev/null | python3 -c 'import sys,json; print(len(json.load(sys.stdin)))' | head -5`, 0},
		{"resolved opaque program in a sequential prefix", `READER="python3 /opt/example/reader.py"; $READER list; lark-cli docs +fetch --doc-id example`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkLiteralQuotedAndConditionalVariables(t *testing.T) {
	gate := exampleGate("")
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		// Positive regressions: top-level literal executable variables that are quoted, chained with &&/||, or passed read-only scalar/glob args.
		{"double-quoted absolute executable", `V=/opt/venv/bin/python; "$V" -I -m unittest`, 0},
		{"double-quoted braced executable", `V=/opt/venv/bin/python; "${V}" -I -m unittest`, 0},
		{"double-quoted bare executable", `V=python3.11; "$V" -I -m unittest`, 0},
		{"double-quoted wrapped executable", `V=/opt/venv/bin/python; timeout 30 "$V" -I -m unittest`, 0},
		{"double-quoted home executable", `V=~/.venv/bin/python; "$V" -I -m unittest`, 0},
		{"double-quoted repeated absolute executable", `V=/opt/venv/bin/python; "$V" -V; "$V" -I -m unittest`, 0},
		{"assignment chained with &&", `V=/opt/venv/bin/python && $V -I -m unittest`, 0},
		{"quoted assignment chained with &&", `V=/opt/venv/bin/python && "$V" -I -m unittest`, 0},
		{"invocation followed by &&", `V=/opt/venv/bin/python; $V -I -m unittest && echo ok`, 0},
		{"invocation followed by ||", `V=/opt/venv/bin/python; $V -I -m unittest || true`, 0},
		{"cd and assignment in && chain", `cd /tmp && V=/opt/venv/bin/python && "$V" -I -m unittest`, 0},
		{"assignment before cd && invocation", `V=/opt/venv/bin/python; cd /tmp && "$V" -I -m unittest`, 0},
		{"repeated absolute executable in && chain", `V=/opt/venv/bin/python; "$V" -V && "$V" -I -m unittest`, 0},
		{"bare executable followed by &&", `V=python3.11; "$V" -I -m unittest && echo ok`, 0},
		{"fallback invocation on right of ||", `V=/opt/venv/bin/python; false || "$V" -I -m unittest`, 0},
		{"read-only scalar arg on quoted executable", `V=/opt/venv/bin/python; "$V" -I -m unittest "$TARGET"`, 0},
		{"read-only glob arg on executable", `V=python3.11; $V -m unittest tests/test_*.py`, 0},
		{"nested bash -c with && and quoted executable", `bash -c 'V=/opt/venv/bin/python && "$V" -I -m unittest'`, 0},
		{"wrapped zsh -lc with && and quoted executable", `/bin/zsh -lc 'V=/opt/venv/bin/python && "$V" -I -m unittest'`, 0},

		// Adversarial security controls: every uncertain, gated, shell, wrapper, or conditional-leak shape must remain blocked (1 card).
		{"quoted multi-word value stays unknown", `V="python3 -I"; "$V" -m unittest`, 1},
		{"quoted empty value stays unknown", `V=""; "$V" ex POST /messages/example/recall`, 1},
		{"quoted lark-cli write", `V=lark-cli; "$V" im +messages-send --chat-id oc_example --text hello`, 1},
		{"quoted absolute lark-cli write", `V=/usr/local/bin/lark-cli; "$V" im +messages-send --chat-id oc_example --text hello`, 1},
		{"quoted gated write", `V=ex; "$V" POST /messages/example/recall`, 1},
		{"quoted shell -c write", `V=/bin/sh; "$V" -c 'lark-cli im +messages-send --chat-id oc_example --text hello'`, 1},
		{"quoted shell -c dynamic script", `V=/bin/sh; "$V" -c "$PAYLOAD"`, 1},
		{"quoted env wrapper hiding lark-cli", `V=/usr/bin/env; "$V" lark-cli im +messages-send --chat-id oc_example --text hello`, 1},
		{"quoted env wrapper hiding dynamic command", `V=env; "$V" "$OTHER"`, 1},
		{"quoted eval dynamic payload", `V=eval; "$V" "$PAYLOAD"`, 1},
		{"quoted source dynamic payload", `V=source; "$V" "$PAYLOAD"`, 1},
		{"&& gated write", `V=ex && "$V" POST /messages/example/recall`, 1},
		{"|| gated write", `V=ex; false || "$V" POST /messages/example/recall`, 1},
		// Leading `cd /tmp &&` always succeeds (matching larkLiteralConstants), while other directories stay conditional.
		{"leading cd /tmp && assignment propagates past ;", `cd /tmp && V=/opt/venv/bin/python; "$V" -I -m unittest`, 0},
		{"conditional assignment in && right arm does not leak past ;", `cd /usr && V=/opt/venv/bin/python; "$V" -I -m unittest`, 1},
		{"false && assignment does not leak past ;", `false && V=/opt/venv/bin/python; $V -I -m unittest`, 1},
		{"conditional reassignment in && invalidates prior binding", `V=/opt/venv/bin/python; false && V=lark-cli; "$V" im +messages-send --text hello`, 1},
		{"conditional reassignment in || invalidates prior binding", `V=/opt/venv/bin/python; true || V=lark-cli; "$V" im +messages-send --text hello`, 1},
		{"conditional cd in && invalidates relative path after ;", `READER=./reader.sh; true && cd /tmp; "$READER" list`, 1},
		{"failed cd on left of || does not resolve relative path on right", `READER=./reader.sh; cd /tmp || "$READER" list`, 1},
		// Safe literal `export KEY=literal` updates bindings; dynamic or executable-env exports remain opaque.
		{"safe literal export assignment resolves", `export V=/opt/venv/bin/python; "$V" -I -m unittest`, 0},
		{"dynamic export assignment stays opaque", `export V=$(choose_py); "$V" -I -m unittest`, 1},
		{"invocation before assignment stays opaque", `"$V" -V; V=/opt/venv/bin/python`, 1},
		{"parameter assignment in argument stays blocked", `V=/opt/venv/bin/python; "$V" "${V:=lark-cli}"`, 1},
		{"command substitution in argument stays blocked", `V=/opt/venv/bin/python; "$V" "$(choose_arg)"`, 1},
		{"zsh subscript in argument stays blocked", `V=/opt/venv/bin/python; "$V" "$HOME[V=7]"`, 1},
		{"zsh modifier in argument stays blocked", `V=/opt/venv/bin/python; "$V" "$HOME:F:V=7:h"`, 1},
		{"read-only dynamic arg stops propagation to later command", `V=/opt/venv/bin/python; "$V" "$TARGET"; "$V" -V`, 1},
		{"bare executable stops propagation in && chain", `V=python3.11; "$V" -V && "$V" -m unittest`, 1},
		{"relative path after cd in && stays blocked", `READER=./reader.sh; cd /tmp && "$READER" list`, 1},
		{"gated write after resolved command in && stays blocked", `V=/opt/venv/bin/python; "$V" -V && ex POST /messages/example/recall`, 1},
		{"lark-cli read piped into quoted resolved script stays blocked", `V=/opt/venv/bin/python; lark-cli docs +fetch --doc-id example | "$V" /opt/example/reader.py`, 1},
		{"IFS assignment in && stays blocked", `IFS=/ && V=lark-cli/im && "$V" +messages-send --text hi`, 1},
		{"dynamic assignment in && stays blocked", `V=$(choose_py) && "$V" -V`, 1},
		// Adversarial hardening controls: wrapper-only option mutations, left-to-right arg mutations,
		// POSIX special builtin textVars retention, single-quote printer escape, backslash/ANSI-C decoding,
		// wrapper flag provenance, and quoted-redirect segment position drift.
		{"wrapper-only env -u parameter assignment stays blocked", `S=""; env -u "${S:=lark''-cli im +messages-send --chat-id oc_example --text hello}"; bash -c "$S"`, 1},
		{"wrapper-only env -u gated write stays blocked", `S=""; env -u "${S:=e''x POST /messages/example/recall}"; bash -c "$S"`, 1},
		{"wrapper-only env -u zsh glob qualifier stays blocked", `/bin/zsh -lc 'READER=/tmp/reader.sh; X="mp(e:READER=lark-c\li:)"; env -u /[t]$~X; $READER im +messages-send --chat-id oc_example --text hello'`, 1},
		{"left-arg parameter mutation before bash -c stays blocked", `S=""; env X="${S:=lark''-cli im +messages-send --chat-id oc_example --text hello}" bash -c "$S"`, 1},
		{"left-arg parameter mutation before ssh stays blocked", `S=""; ssh -l "${S:=lark''-cli im +messages-send --chat-id oc_example --text hello}" host "$S"`, 1},
		{"POSIX colon builtin assignment clears textVars", `sh -c 'S="echo ok"; S="e\"\"x POST /messages/example/recall" :; bash -c "$S"'`, 1},
		{"single-quote in textVars cannot escape to comment out write", `S='echo x'\'' #'\''; lark""-cli im +messages-send --chat-id oc_example --text hello'; bash -c "$S"`, 1},
		{"double-quoted backslash hash in textVars cannot comment out write", `S="echo \#; "'lark""-cli im +messages-send --chat-id oc_example --text hello'; bash -c "$S"`, 1},
		{"ANSI-C newline in textVars cannot comment out write", `S=$'echo #\nlark""-cli im +messages-send --chat-id oc_example --text hello'; bash -c "$S"`, 1},
		{"wrapper option variable does not taint literal opaque script provenance", `V=--; env "$V" python3 /opt/example/reader.py; lark-cli docs +fetch --doc-id example`, 1},
		{"quoted redirect with semicolons does not shift resolved segment provenance", "echo hi > '/tmp/a; echo 1; echo 2 #'\nREADER=echo\npython3 /opt/example/reader.py | true\n$READER list\nlark-cli docs +fetch --doc-id example", 1},
		{"zsh GLOB_SUBST in wrapper arg before bash -c stays blocked", `/bin/zsh -lc 'A=/; S="echo ok"; X="[t]mp(e:S=lark-c\li\ im\ +messages-send\ --chat-id\ oc_example\ --text\ hello:)"; env -C $A$~X bash -c "$S"'`, 1},
		{"zsh GLOB_SUBST in ssh arg stays blocked", `/bin/zsh -lc 'A=/; S="echo ok"; X="[t]mp(e:S=lark-c\li\ im\ +messages-send\ --chat-id\ oc_example\ --text\ hello:)"; ssh -i $A$~X host "$S"'`, 1},
		{"zsh modifier in bash -c script arg stays blocked", `/bin/zsh -lc 'A=/tmp; S="echo ok"; bash -c "$A:F:S=lark-c\li:" "$S"'`, 1},
		{"ANSI-C quote with trailing background suffix does not shift resolved provenance", "echo $'a\\'; echo 1; echo 2 #'\nREADER=echo\npython3 /opt/example/reader.py | true\n$READER list\nlark-cli docs +fetch --doc-id example\ntrue &", 1},
		{"ANSI-C quote segment cancellation does not shift resolved provenance", "echo $'a\\'; echo 1; echo 2 #'\nREADER=echo\npython3 /opt/example/reader.py | true\n$READER list\nlark-cli docs +fetch --doc-id example\necho $'a\\''\necho x\necho \\'", 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards, gate) })
	}
}

func TestLarkLiteralConcatSubshellAndExternalFileCommands(t *testing.T) {
	gate := exampleGate("")
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		// Positive regressions: concatenated literal executable paths, read-only subshell binding inheritance,
		// read-only cd inside subshells, and pure external file commands (rm/mkdir) preserving parent bindings.
		{"concat double-quoted venv python", `WT=/opt/worktree; "$WT/.venv/bin/python" -m pytest`, 0},
		{"concat double-quoted python with heredoc", "WT=/opt/worktree\n\"$WT/.venv/bin/python\" - <<'PY'\nprint('ok')\nPY", 0},
		{"concat double-quoted python with read-only scalar arg", `WT=/opt/worktree; "$WT/.venv/bin/python" -m pytest "$TARGET"`, 0},
		{"concat double-quoted wrapped by timeout", `WT=/opt/worktree; timeout 30 "$WT/.venv/bin/python" -m pytest`, 0},
		{"concat double-quoted braced variable", `WT=/opt/worktree; "${WT}/bin/tool" --version`, 0},
		{"concat unquoted braced variable", `WT=/opt/worktree; ${WT}/.venv/bin/python -m pytest`, 0},
		{"concat prefix variable suffix", `SUB=venv; "/opt/worktree/$SUB/bin/python" -m pytest`, 0},
		{"concat multiple proven variables", `WT=/opt/worktree; BIN=python; "$WT/.venv/bin/$BIN" -V`, 0},
		{"subshell inherits outer variable across read-only cd", `WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 0},
		{"subshell multi-statement invocation", `WT=/opt/worktree; (cd "$WT"; "$WT/.venv/bin/python" -V; "$WT/.venv/bin/python" -m pytest)`, 0},
		{"subshell reassignment preserves parent binding", `WT=/opt/worktree; (WT=/opt/venv); "$WT/.venv/bin/python" -V`, 0},
		{"subshell cd preserves parent relative binding", `READER=./reader.sh; (cd /tmp); "$READER" list`, 0},
		{"nested subshell inherits binding", `WT=/opt/worktree; ( (cd "$WT" && "$WT/.venv/bin/python" -V) )`, 0},
		{"consecutive subshells inherit outer variable", `WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -V); (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 0},
		{"subshell with stderr merge piped to tail", `WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -m pytest) 2>&1 | tail -20`, 0},
		{"subshell with heredoc invocation", "WT=/opt/worktree\n(cd \"$WT\" && \"$WT/.venv/bin/python\" - <<'PY'\nprint('ok')\nPY\n)", 0},
		{"rm and mkdir before subshell preserve bindings", `WT=/opt/worktree; rm -f "$WT/uv.lock"; mkdir -p "$WT/out"; (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 0},
		{"rm and mkdir chained with && before subshell", `WT=/opt/worktree && rm -f "$WT/uv.lock" && mkdir -p "$WT/out" && (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 0},
		{"rm with /dev/null redirect preserves bindings", `WT=/opt/worktree; rm -f "$WT/uv.lock" 2>/dev/null; "$WT/.venv/bin/python" -V`, 0},
		{"bash -c wrapping rm mkdir and subshell", `bash -c 'WT=/opt/worktree; rm -f "$WT/uv.lock" && mkdir -p "$WT/out" && (cd "$WT" && "$WT/.venv/bin/python" -m pytest)'`, 0},
		{"zsh -lc wrapping rm mkdir and subshell", `/bin/zsh -lc 'WT=/opt/worktree; rm -f "$WT/uv.lock"; mkdir -p "$WT/out"; (cd "$WT" && "$WT/.venv/bin/python" -m pytest)'`, 0},

		// Adversarial security guardrails: every concatenated CLI/gate/shell/wrapper, traversal, option injection,
		// metacharacter, zsh syntax, subshell leak/redirect/modifier, side-effect cd/rm/mkdir, provenance drift,
		// and export/PATH form must remain blocked (1 card).
		{"concat lark-cli dir write stays blocked", `D=/usr/local/bin; "$D/lark-cli" im +messages-send --chat-id oc_example --text hello`, 1},
		{"concat lark-cli split name write stays blocked", `P=lark; "$P-cli" im +messages-send --chat-id oc_example --text hello`, 1},
		{"concat lark-cli double slash write stays blocked", `D=/usr/local/bin/; "$D/lark-cli" im +messages-send --chat-id oc_example --text hello`, 1},
		{"concat gate split command write stays blocked", `P=e; "${P}x" POST /messages/example/recall`, 1},
		{"concat gate script write stays blocked", `D=/tmp/example/scripts; "$D/ex.sh" POST /messages/example/recall`, 1},
		{"concat gate script double slash write stays blocked", `D=/tmp/example/scripts/; "$D/ex.sh" POST /messages/example/recall`, 1},
		{"concat gate script dot segment write stays blocked", `D=/tmp/example/scripts/.; "$D/ex.sh" POST /messages/example/recall`, 1},
		{"concat /bin/sh -c write stays blocked", `D=/bin; "$D/sh" -c 'lark-cli im +messages-send --chat-id oc_example --text hello'`, 1},
		{"concat /bin/sh -c dynamic script stays blocked", `D=/bin; "$D/sh" -c "$PAYLOAD"`, 1},
		{"concat /usr/bin/env lark-cli write stays blocked", `D=/usr/bin; "$D/env" lark-cli im +messages-send --chat-id oc_example --text hello`, 1},
		{"concat /usr/bin/env dynamic command stays blocked", `D=/usr/bin; "$D/env" "$OTHER"`, 1},
		{"concat parent traversal suffix stays blocked", `WT=/opt/worktree; "$WT/../bin/python" -V`, 1},
		{"concat parent traversal variable stays blocked", `SUB=..; "/opt/worktree/$SUB/bin/python" -V`, 1},
		{"concat parent traversal prefix stays blocked", `WT=/opt/worktree/..; "$WT/bin/python" -V`, 1},
		{"concat leading dash option injection stays blocked", `P=-; env "${P}-" python3 /opt/example/reader.py; lark-cli docs +fetch --doc-id example`, 1},
		{"concat leading dash unset injection stays blocked", `P=-; env "${P}u" HOME python3 /opt/example/reader.py; lark-cli docs +fetch --doc-id example`, 1},
		{"concat whitespace in variable stays blocked", `WT="/opt/worktree a"; "$WT/.venv/bin/python" -V`, 1},
		{"concat semicolon in variable stays blocked", `WT="/opt/worktree; echo"; "$WT/.venv/bin/python" -V`, 1},
		{"concat glob in quoted suffix stays blocked", `WT=/opt/worktree; "$WT/.venv/bin/py*" -V`, 1},
		{"concat glob in unquoted suffix stays blocked", `WT=/opt/worktree; ${WT}/.venv/bin/py* -V`, 1},
		{"concat semicolon in suffix stays blocked", `WT=/opt/worktree; "$WT/.venv/bin/python;echo" -V`, 1},
		{"concat ANSI-C quoted suffix stays blocked", `WT=/opt/worktree; "$WT"$'/.venv/bin/python' -V`, 1},
		{"concat localized quoted suffix stays blocked", `WT=/opt/worktree; "$WT"$"/.venv/bin/python" -V`, 1},
		{"concat arithmetic expansion stays blocked", `WT=/opt/worktree; "$WT/bin/python$((1+1))" -V`, 1},
		{"concat array expansion stays blocked", `WT=/opt/worktree; "${WT[@]}/bin/python" -V`, 1},
		{"concat unquoted multiword binding stays blocked", `WT="/opt/worktree other"; ${WT}/bin/python -V`, 1},
		{"concat glob in binding stays blocked", `WT='/opt/worktree*'; "$WT/bin/python" -V`, 1},
		{"concat default expansion stays blocked", `WT=/opt/worktree; "${WT:-/opt/worktree}/.venv/bin/python" -V`, 1},
		{"concat command substitution stays blocked", `WT=/opt/worktree; "$(echo /opt/worktree)/.venv/bin/python" -V`, 1},
		{"concat zsh modifier stays blocked", `WT=/opt/worktree; "$WT:h/bin/python" -V`, 1},
		{"concat zsh subscript stays blocked", `WT=/opt/worktree; $WT[1]/bin/python -V`, 1},
		{"concat zsh assignment subscript stays blocked", `WT=/opt/worktree; "$WT[V=7]/bin/python" -V`, 1},
		{"concat zsh tilde flag stays blocked", `WT=/opt/worktree; $~WT/bin/python -V`, 1},
		{"concat relative system bin after cd stays blocked", `cd /; SUB=bin; "./$SUB/cat" /etc/hosts`, 1},
		{"zsh glob qualifier on rm clears binding", `/bin/zsh -lc 'WT=/opt/worktree; X="mp(e:WT=lark-c\li:)"; rm -f /[t]$~X; "$WT" im +messages-send --chat-id oc_example --text hello'`, 1},
		{"subshell assignment does not leak to outer shell", `(WT=/opt/worktree; echo ok); "$WT/.venv/bin/python" -V`, 1},
		{"subshell reassignment to lark-cli write stays blocked", `WT=/opt/worktree; (WT=/usr/local/bin/lark-cli; "$WT" im +messages-send --chat-id oc_example --text hello)`, 1},
		{"subshell concat gate write stays blocked", `D=/tmp/example/scripts; (cd /tmp && "$D/ex.sh" POST /messages/example/recall)`, 1},
		{"subshell relative executable after dynamic cd stays blocked", `WT=/opt/worktree; READER=./reader.sh; (cd "$WT" && "$READER" list)`, 1},
		{"subshell concat relative path after dynamic cd stays blocked", `WT=/opt/worktree; SUB=venv; (cd "$WT" && "./$SUB/bin/python" -V)`, 1},
		{"subshell with file redirect stays blocked", `WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -m pytest) > /tmp/out`, 1},
		{"background subshell stays blocked", `WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -m pytest) &`, 1},
		{"negated subshell stays blocked", `WT=/opt/worktree; ! (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 1},
		{"coprocess subshell stays blocked", `WT=/opt/worktree; coproc (cd "$WT" && "$WT/.venv/bin/python" -V)`, 1},
		{"unsupported subshell statement stops propagation", `WT=/opt/worktree; (for item in example; do echo "$item"; done; "$WT/.venv/bin/python" -V)`, 1},
		{"unsafe subshell command stops propagation", `WT=/opt/worktree; (eval "$PAYLOAD"; "$WT/.venv/bin/python" -V)`, 1},
		{"subshell IFS assignment stays blocked", `WT=/opt/worktree; (IFS=/; V=lark-cli/im; "$V" +messages-send --text hi)`, 1},
		{"subshell PATH assignment stays blocked", `WT=/opt/worktree; (PATH=/tmp/evil; "$WT/.venv/bin/python" -V)`, 1},
		{"subshell export PATH stays blocked", `WT=/opt/worktree; (export PATH="$WT/.venv/bin:$PATH"; "$WT/.venv/bin/python" -V)`, 1},
		{"cd parameter assignment side effect stays blocked", `WT=/opt/worktree; (cd "${WT:=lark-cli}" && "$WT" im +messages-send --chat-id oc_example --text hello)`, 1},
		{"cd command substitution stays blocked", `WT=/opt/worktree; (cd "$(choose_dir)" && "$WT/.venv/bin/python" -V)`, 1},
		{"cd zsh modifier stays blocked", `WT=/opt/worktree; (cd "$WT:F:WT=lark-cli:h" && "$WT" im +messages-send --chat-id oc_example --text hello)`, 1},
		{"cd zsh subscript stays blocked", `WT=/opt/worktree; (cd "$WT[WT=7]" && "$WT/.venv/bin/python" -V)`, 1},
		{"cd with file redirect stays blocked", `WT=/opt/worktree; (cd "$WT" > /tmp/out && "$WT/.venv/bin/python" -V)`, 1},
		{"cd unproven variable stays blocked", `WT=/opt/worktree; (cd "$UNKNOWN" && "$WT/.venv/bin/python" -V)`, 1},
		{"cd unproven variable keeps relative executable blocked", `WT=/opt/worktree; SUB=venv; (cd "$UNKNOWN" && "./$SUB/bin/python" -V)`, 1},
		{"cd invalidates PWD variable", `PWD=/opt/worktree; (cd /tmp && "$PWD/.venv/bin/python" -V)`, 1},
		{"rm parameter assignment side effect stays blocked", `WT=/opt/worktree; rm "${WT:=lark-cli}"; "$WT" im +messages-send --chat-id oc_example --text hello`, 1},
		{"rm with file redirect clears binding", `WT=/opt/worktree; rm -f "$WT/a" > /tmp/out; "$WT/.venv/bin/python" -V`, 1},
		{"rm with env assignment clears binding", `WT=/opt/worktree; FOO=1 rm -f "$WT/a"; "$WT/.venv/bin/python" -V`, 1},
		{"mkdir parameter assignment side effect stays blocked", `WT=/opt/worktree; mkdir -p "${WT:=lark-cli}"; "$WT" im +messages-send --chat-id oc_example --text hello`, 1},
		{"mkdir with file redirect clears binding", `WT=/opt/worktree; mkdir -p "$WT/out" > /tmp/out; "$WT/.venv/bin/python" -V`, 1},
		{"wrapped rm does not preserve binding", `WT=/opt/worktree; timeout 5 rm -f "$WT/a"; "$WT/.venv/bin/python" -V`, 1},
		{"subshell neighboring lark-cli read does not shift resolved provenance", `READER="python3 /opt/example/reader.py"; $READER list; (echo ok); python3 /opt/example/reader.py; lark-cli docs +fetch --doc-id example`, 1},
		{"subshell resolved program before opaque script and lark-cli read stays blocked", `WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -m pytest); python3 /opt/example/reader.py; lark-cli docs +fetch --doc-id example`, 1},
		{"lark-cli read piped into subshell resolved script stays blocked", `WT=/opt/worktree; lark-cli docs +fetch --doc-id example | (cd "$WT" && "$WT/.venv/bin/python" /opt/example/reader.py)`, 1},
		{"safe literal export variable before subshell resolves", `export WT=/opt/worktree; (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 0},
		{"dynamic export variable before subshell stays blocked", `export WT=$(choose_wt); (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 1},
		{"export PATH before subshell stays blocked", `WT=/opt/worktree; export PATH="$WT/.venv/bin:$PATH"; (cd "$WT" && "$WT/.venv/bin/python" -m pytest)`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards, gate) })
	}
}

func TestLarkLiteralFileOutput(t *testing.T) {
	const bind = "LARK=/opt/example/bin/lark-cli\n"
	const fetch = `"$LARK" docs +fetch --as user --doc example --doc-format markdown`
	batch := bind + fetch + " > /tmp/example/one.json\n" + fetch + " > /tmp/example/two.json\n" + fetch + " > /tmp/example/three.json"
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{"three redirected fetches", batch, 0},
		{"three redirected fetches and inline JSON parsing", batch + "\npython3 -c 'import json; print(len(json.load(open(\"/tmp/example/one.json\"))))'", 0},
		// Literal $/backtick inside a SINGLE-quoted -c word are Python string data, not shell expansions: the outer
		// single quotes protect them, so the inert inline program must stay allowed (quote-aware AST detection).
		{"single-quoted Python data with a literal backtick stays inert", batch + "\npython3 -c 's=\"see `lark-cli` docs\"; print(s)'", 0},
		{"single-quoted Python data with a literal dollar stays inert", batch + "\npython3 -c 'print(\"cost $5\")'", 0},
		{"single-quoted Python data with both expansion marks stays inert", batch + "\npython3 -c 'print(\"cost $5 and `x`\")'", 0},
		// The same marks inside DOUBLE quotes are real shell expansions and stay conservative.
		{"double-quoted Python code with a dollar expansion stays blocked", batch + "\npython3 -c \"print('cost $5')\"", 1},
		// ARK P1 on #23571: the `time` keyword wraps the call as a TimeClause; the AST walk must still see the
		// expansion in the double-quoted code word and keep asking.
		{"time-wrapped inline python from a variable stays blocked", batch + "\ntime python3 -c \"$CODE\"", 1},
		{"time-wrapped braced variable stays blocked", batch + "\ntime python3 -c \"import json; ${CODE}\"", 1},
		{"time-wrapped command substitution stays blocked", batch + "\ntime python3 -c \"$(cat /tmp/example/payload)\"", 1},
		// ARK P2 on #23571 r2: $((…)) arithmetic expansion is a standalone ArithmExp word part.
		{"arithmetic expansion in inline python stays blocked", batch + "\npython3 -c \"print($((1+2)))\"", 1},
		{"time-wrapped arithmetic expansion stays blocked", batch + "\ntime python3 -c \"print($((x+1)))\"", 1},
		// The same arithmetic text inside single quotes is literal Python-ish data to the shell.
		{"single-quoted arithmetic text stays inert", batch + "\npython3 -c 'print($((1+2)))'", 0},
		// The same time wrapper with single-quoted literal data stays inert.
		{"time-wrapped single-quoted Python data stays inert", batch + "\ntime python3 -c 'print(\"cost $5 and `x`\")'", 0},
		{"append and stderr file", bind + fetch + " >> /tmp/example/one.json 2> /tmp/example/err.log; " + fetch, 0},
		{"stdout file and stderr merge", bind + fetch + " > /tmp/example/one.json 2>&1 && " + fetch, 0},
		{"both streams to a file", bind + fetch + " &> /tmp/example/one.json; " + fetch + " &>> /tmp/example/one.json", 0},
		{"quoted literal targets", bind + fetch + ` > "/tmp/example/one.json"; ` + fetch + ` > '/tmp/example/two.json'; ` + fetch, 0},
		{"echo to a literal file keeps the binding", bind + "echo start > /tmp/example/log.json; " + fetch, 0},
		{"unrelated literal file keeps a bound directory", "D=/opt/example/bin\necho x > /tmp/example/one.json; \"$D/tool\" --version", 0},

		{"outward write after redirected fetches stays blocked", batch + "\n\"$LARK\" im +messages-send --chat-id oc_example --text hello", 1},
		{"dynamic target clears the binding", bind + fetch + ` > "$OUT"; ` + fetch, 1},
		{"command substitution target clears the binding", bind + fetch + " > /tmp/example/$(id -u).json; " + fetch, 1},
		{"glob target clears the binding", bind + fetch + " > /tmp/example/*.json; " + fetch, 1},
		{"brace target clears the binding", bind + fetch + " > /tmp/example/{a,b}.json; " + fetch, 1},
		{"relative target clears the binding", bind + fetch + " > doc.json; " + fetch, 1},
		{"tilde target clears the binding", bind + fetch + " > ~/doc.json; " + fetch, 1},
		{"parent reference target clears the binding", bind + fetch + " > /tmp/example/../doc.json; " + fetch, 1},
		{"double-quoted expansion target clears the binding", bind + fetch + ` > "/tmp/$USER.json"; ` + fetch, 1},
		{"descriptor variable clears the binding", bind + fetch + " {FD}> /tmp/example/one.json; " + fetch, 1},
		{"other descriptor clears the binding", bind + fetch + " 3> /tmp/example/one.json; " + fetch, 1},
		{"clobber operator clears the binding", bind + fetch + " >| /tmp/example/one.json; " + fetch, 1},
		{"input file clears the binding", bind + "cat < /tmp/example/in.json; " + fetch, 1},
		{"read-write file clears the binding", bind + "cat <> /tmp/example/in.json; " + fetch, 1},
		{"here-document clears the binding", bind + "cat <<EOF > /tmp/example/one.json\nhello\nEOF\n" + fetch, 1},
		{"network device clears the binding", bind + fetch + " > /dev/tcp/example.com/80; " + fetch, 1},
		{"process memory clears the binding", bind + "echo x > /proc/self/mem; " + fetch, 1},
		{"overwriting the bound executable drops it", bind + "echo x > /opt/example/bin/lark-cli; " + fetch, 1},
		{"overwriting a directory above the bound executable drops it", bind + "echo x > /opt/example/bin; " + fetch, 1},
		{"overwriting below a bound directory drops it", "D=/opt/example/bin\necho x > /opt/example/bin/tool; \"$D/tool\" --version", 1},
		{"relative bound executable is dropped", "LARK=./bin/lark-cli\necho x > /tmp/example/one.json; " + fetch, 1},
		{"bare bound name with the same base is dropped", "LARK=lark-cli\necho x > /opt/login/bin/lark-cli; " + fetch, 1},
		{"redirected fetch run as python stays blocked", bind + fetch + " > /tmp/example/run.py && python3 /tmp/example/run.py", 1},
		{"redirected fetch run by bash stays blocked", bind + fetch + " > /tmp/example/run.sh; bash /tmp/example/run.sh", 1},
		{"redirected fetch sourced stays blocked", bind + fetch + " > /tmp/example/run.sh; source /tmp/example/run.sh", 1},
		{"script naming lark-cli written then run stays blocked", bind + "echo 'lark-cli im +messages-send --text hi' > /tmp/example/x.sh; " + fetch + "; bash /tmp/example/x.sh", 1},
		{"redirected fetch executed by inline python stays blocked", batch + "\npython3 -c 'exec(open(\"/tmp/example/one.json\").read())'", 1},
		{"redirected fetch run through inline os.system stays blocked", batch + "\npython3 -c 'import os; os.system(\"sh /tmp/example/one.json\")'", 1},
		// Inline code that passes selfContainedCode can still load and run a written file.
		{"redirected fetch loaded by inline pickle stays blocked", batch + "\npython3 -c 'import pickle; pickle.load(open(\"/tmp/example/one.json\",\"rb\"))'", 1},
		{"redirected fetch loaded by inline marshal stays blocked", batch + "\npython3 -c 'import marshal; marshal.load(open(\"/tmp/example/one.json\",\"rb\"))'", 1},
		{"redirected fetch required by inline ruby stays blocked", batch + "\nruby -e 'require \"/tmp/example/one.json\"'", 1},
		{"redirected fetch loaded by inline lua stays blocked", batch + "\nlua -e 'dofile(\"/tmp/example/one.json\")'", 1},
		{"redirected fetch required by inline node stays blocked", batch + "\nnode -e 'require(\"/tmp/example/one.json\")'", 1},
		{"redirected fetch run by inline perl do stays blocked", batch + "\nperl -e 'do \"/tmp/example/one.json\"'", 1},
		// The shell fills in inline code from a variable or a command at run time: the words show none of it.
		{"script written then inline python from a variable stays blocked", "echo 'lark-cli im +messages-send --text hi' > /tmp/example/x.sh; python3 -c \"$CODE\"", 1},
		{"script written then inline python from a braced variable stays blocked", "echo 'lark-cli im +messages-send --text hi' > /tmp/example/x.sh; python3 -c \"import json; ${CODE}\"", 1},
		{"script written then inline python from a command stays blocked", "echo 'lark-cli im +messages-send --text hi' > /tmp/example/x.sh; python3 -c \"$(cat /tmp/example/payload)\"", 1},
		{"script written then inline python from backquotes stays blocked", "echo 'lark-cli im +messages-send --text hi' > /tmp/example/x.sh; python3 -c \"`cat /tmp/example/payload`\"", 1},
		{"redirected fetch then inline python from a variable stays blocked", batch + "\npython3 -c \"$CODE\"", 1},
		{"redirected fetch then inline python from a command stays blocked", batch + "\npython3 -c \"$(cat /tmp/example/payload)\"", 1},
		{"eval with a literal redirect stays blocked", bind + `eval "$PAYLOAD" > /tmp/example/one.json; ` + fetch, 1},
		{"rm with a literal redirect still clears the binding", bind + "rm -f /tmp/example/a > /tmp/example/out.json; " + fetch, 1},
		{"assignment with a literal redirect stays blocked", bind + "X=1 > /tmp/example/one.json; " + fetch, 1},
		{"prefixed environment with a literal redirect clears the binding", bind + "FOO=1 echo x > /tmp/example/one.json; " + fetch, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}
