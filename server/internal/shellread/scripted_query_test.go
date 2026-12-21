package shellread

import "testing"

func TestScriptedReadOnlyQuery(t *testing.T) {
	tests := []struct {
		name, command string
		want          bool
	}{
		{"variable path", `ol GET "/messages/$id"`, true},
		{"command substitution in path", `ol GET "/messages/$(date +%s)"`, true},
		{"python substitution in path", `$OL GET "/items/$(python3 date_part.py)"`, true},
		{"variable executable", `$OL GET /me`, true},
		{"named variable executable", `$OL_BIN GET /me`, true},
		{"assigned executable", `OL=$(which ol); $OL GET /me`, true},
		{"assigned absolute executable", `OL=/usr/local/bin/ol; "$OL" GET /me`, true},
		{"lookup executable", `$(which ol) GET /me`, true},
		{"loop", `for id in 1 2 3; do ol GET "/messages/$id" | jq -c .; done`, true},
		{"absolute executable", `/usr/local/bin/ol GET "/messages/$id"`, true},
		{"dynamic filter", `ol GET /me | $FMT`, true},
		{"interpreter filter", `ol GET /me | python3 format.py`, true},
		{"inline shell", `bash -ec 'ol GET "/messages/$id"'`, true},
		{"split string wrapper", `env -S 'ol GET "/messages/$id"'`, true},
		{"command substitution context", `printf '%s' "$(ol GET /me)"`, true},

		{"literal bash", `bash -c 'ol GET /me'`, true},
		{"literal sh", `sh -c 'ol GET /me'`, true},
		{"literal eval", `eval 'ol GET /me'`, true},
		{"literal split", `env -S 'ol GET /me'`, true},
		{"split trailing body", `env -S 'ol GET /me' -s payload`, false},
		{"env shell", `env bash -c 'ol GET "/items/$id"'`, true},
		{"stacked wrappers", `command timeout 5 env sh -c 'ol HEAD /me'`, true},
		{"unrelated shell", `bash -c 'echo hi'; ol GET /me`, false},
		{"wrapped write", `ol GET "/items/$id"; env bash -c 'rm -rf /'`, false},
		{"wrapped sink", `ol GET /me | env bash`, false},
		{"timeout write", `ol GET "/items/$id"; timeout 5 sh -c 'touch marker'`, false},
		{"while read", `while read -r id; do ol GET "/items/$id"; done`, true},
		{"while condition", `while [ "$i" -lt 3 ]; do ol HEAD /me; ((i++)); done`, true},
		{"while mutation", `while read -r id; do ol GET "/items/$id"; touch marker; done`, false},
		{"valued options", `ol GET -m 3 -H "accept: text/plain" "/items/$id" --url-query page=1 --request GET`, true},
		{"long options", `ol HEAD "/items/$id" --max-time=1 --header "accept: text/plain" -XHEAD`, true},
		{"unknown method first", `METHOD=POST; $OL "$METHOD" /messages && ol GET "/items/$id"`, false},
		{"unknown method last", `ol GET "/items/$id" && ol "$METHOD" /messages`, false},
		{"missing method", `ol && ol GET "/items/$id"`, false},
		{"missing path", `ol HEAD && ol GET "/items/$id"`, false},
		{"body after flag", `ol GET "/items/$id" -s '{"x":1}'`, false},
		{"variable body", `ol GET "/items/$id" "$BODY"`, false},
		{"plain body", `ol GET "/items/$id" --max-time 1 payload`, false},
		{"sort output", `ol GET "/items/$id" | sort -o result`, false},
		{"sort combined output", `ol GET "/items/$id" | sort -roresult`, false},
		{"sort long output", `ol GET "/items/$id" | sort --output=result`, false},
		{"sort program", `ol GET "/items/$id" | sort --compress-program=gzip`, false},
		{"sort read", `ol GET "/items/$id" | sort -r`, true},
		{"sed write", `ol GET "/items/$id" | sed -n 'w result'`, false},
		{"awk write", `ol GET "/items/$id" | awk '{print > "result"}'`, false},
		{"literal get", `ol GET /me`, false},
		{"literal head", `/usr/local/bin/ol HEAD /me`, false},
		{"literal get with filters", `ol GET /me | jq -r '.items[] | .id' | head -20 | grep id`, false},
		{"literal sequential gets", `ol GET /a && ol GET /b`, false},
		{"unrelated loop before literal get", `for id in 1 2; do echo "$id"; done; ol GET /me`, false},
		{"unrelated pipeline before literal get", `curl https://example.test | python3 format.py; ol GET /me`, false},
		{"post", `ol POST /messages '{}'`, false},
		{"put", `ol PUT /items/1 '{}'`, false},
		{"patch override", `ol GET /items/1 -X PATCH`, false},
		{"dynamic method", `ol "$METHOD" /items/1`, false},
		{"body", `ol GET /items/1 '{"x":1}'`, false},
		{"verbose flag keeps old flow", `ol GET "/items/$id" -v`, false},
		{"output file flag keeps old flow", `ol GET "/items/$id" -o /tmp/response.json`, false},
		{"output redirect", `ol GET /me > /tmp/response.json`, false},
		{"append redirect", `ol GET /me >> /tmp/response.json`, false},
		{"allowed null redirect", `ol GET /me 2>/dev/null | head -5`, false},
		{"tee", `ol GET /me | tee /tmp/response.json`, false},
		{"shell sink", `ol GET /me | bash`, false},
		{"separate write", `ol GET "/messages/$id"; rm -rf ./build`, false},
		{"separate interpreter", `ol GET "/messages/$id"; python3 cleanup.py`, false},
		{"touch in substitution", `ol GET "/messages/$(touch /tmp/marker)"`, false},
		{"commit message data", `git commit -m "ol GET /me"`, false},
		{"pull request body data", `gh pr create --body 'ol GET /me'`, false},
		{"search pattern data", `rg "ol GET /me" .`, false},
		{"echo data", `echo ol GET /me`, false},
		{"ordinary text with variable", `git commit -m "ol GET $MESSAGE"`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ScriptedReadOnlyQuery(tc.command, "ol"); got != tc.want {
				t.Fatalf("ScriptedReadOnlyQuery(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestScriptedQueryCommandVariableMatchesConfiguredName(t *testing.T) {
	for _, line := range []string{`$EX GET /me`, `${EX_BIN} HEAD /me`, `$MY_EX GET /me`} {
		if !ScriptedReadOnlyQuery(line, "ex") || ScriptedReadOnlyQuery(line, "ol") {
			t.Errorf("wrong command match for %q", line)
		}
	}
	if ScriptedReadOnlyQuery(`$OL GET /me`, "ex") {
		t.Error("unrelated command variable matched")
	}
}
