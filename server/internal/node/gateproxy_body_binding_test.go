//go:build !node_shard || node_extgate

package node

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A body the shell passes on as written stays bound to what the phone confirmed, even when it holds a literal $
// (single quotes, \$, a file's content): another body is refused, the confirmed one goes once. A body the shell fills
// in when the command runs ($VAR in double quotes or unquoted) still goes with whatever the shell made of it (#22201).
func TestGateBindsALiteralDollarBodyButNotAnExpandedOne(t *testing.T) {
	api := newFakeAPI(t)
	var mu sync.Mutex
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	n := h.n
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now())
	t.Cleanup(func() { n.gates().close() })
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cwd := t.TempDir()
	file := filepath.Join(cwd, "body.json")
	if err := os.WriteFile(file, []byte(`{"text":"file price $100"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	confirm := func(t *testing.T, cmd string) {
		t.Helper()
		ix := proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)}
		if d, reason, err := n.larkCheck(context.Background(), "s1", cwd, cmd, ix); err != nil || d != "allow" {
			t.Fatalf("%s: %s %q %v", cmd, d, reason, err)
		}
	}
	for _, c := range []struct {
		name, conv, cmd, confirmed string
	}{
		{"single quotes", "F1", `ex POST /conversations/F1/messages '{"text":"price $100"}'`, `{"text":"price $100"}`},
		{"escaped dollar in double quotes", "F2", `ex POST /conversations/F2/messages "{\"text\":\"price \$100\"}"`, `{"text":"price $100"}`},
		{"escaped dollar between single quotes", "F3", `ex POST /conversations/F3/messages '{"text":"price '\$'100"}'`, `{"text":"price $100"}`},
		{"data flag", "F4", `ex POST /conversations/F4/messages -d '{"text":"price $USD"}'`, `{"text":"price $USD"}`},
		{"file", "F5", `ex POST /conversations/F5/messages @` + file, `{"text":"file price $100"}`},
	} {
		t.Run("bound/"+c.name, func(t *testing.T) {
			confirm(t, c.cmd)
			msg := base + "/api/v1/conversations/" + c.conv + "/messages"
			if code, _ := send(t, http.MethodPost, msg, `{"text":"anything else"}`); code != http.StatusForbidden {
				t.Fatalf("another body than the literal one confirmed: %d", code)
			}
			if code, _ := send(t, http.MethodPost, msg, c.confirmed); code != http.StatusOK {
				t.Fatalf("the confirmed body: %d", code)
			}
			if code, _ := send(t, http.MethodPost, msg, c.confirmed); code != http.StatusForbidden {
				t.Fatalf("the confirmed body, sent again: %d", code)
			}
		})
	}
	for _, c := range []struct {
		name, conv, cmd string
	}{
		{"variable in double quotes", "D1", `ex POST /conversations/D1/messages "{\"text\":\"$MSG\"}"`},
		{"variable spliced between single quotes", "D2", `ex POST /conversations/D2/messages '{"text":"'"$MSG"'"}'`},
		{"braced variable in double quotes", "D3", `ex POST /conversations/D3/messages "{\"text\":\"${MSG}\"}"`},
		{"variable in a data flag", "D4", `ex POST /conversations/D4/messages --data "{\"text\":\"$MSG\"}"`},
	} {
		t.Run("dynamic/"+c.name, func(t *testing.T) {
			confirm(t, c.cmd)
			msg := base + "/api/v1/conversations/" + c.conv + "/messages"
			if code, _ := send(t, http.MethodPost, msg, `{"text":"what the shell filled in"}`); code != http.StatusOK {
				t.Fatalf("a confirmed body the shell fills in: %d", code)
			}
		})
	}
}

// A confirmed JSON body's numbers compare by their exact decimal value: integers past 2^53 that float64 would round
// together differ, while 1 and 1.0, 100 and 1e2, 0 and -0.0, key order and whitespace stay the same body. A number
// whose exponent is too large to compare cheaply, or a body with more after its JSON, matches nothing (#22201).
func TestGateBodyNumbersCompareByExactValue(t *testing.T) {
	api := newFakeAPI(t)
	n, _ := gateNode(t, api.URL)
	p := n.gates()
	base, release, err := p.open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	note := base + "/api/v1/notes/N1"
	grant := func(body string) {
		p.grant("ex", "", larkCall{Method: "POST", Path: "/notes/N1", Body: body}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	}
	pending := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.grants.Pending())
	}
	for _, c := range []struct {
		name, confirmed string
		refused         []string
		sent            string
	}{
		{"integers past 2^53", `{"id":9007199254740993}`,
			[]string{`{"id":9007199254740992}`, `{"id":9007199254740994}`, `{"id":9.007199254740992e15}`}, `{"id":9007199254740993}`},
		{"large negative integers", `[-18446744073709551617]`, []string{`[-18446744073709551616]`}, `[-18446744073709551617.000]`},
		{"long fractions", `{"x":0.10000000000000000001}`, []string{`{"x":0.1}`}, `{"x":1.0000000000000000001e-1}`},
		{"equivalent spellings", `{"a":1,"b":100,"c":0,"d":[1.5,"x1"],"e":{"f":null,"g":true}}`,
			[]string{`{"a":1,"b":100,"c":0,"d":[1.5,"x2"],"e":{"f":null,"g":true}}`, `{"a":1,"b":100,"c":0,"d":[1.5,"x1"],"e":{"f":null,"g":false}}`},
			`{ "e" : { "g" : true , "f" : null } , "d" : [ 15e-1 , "x1" ] , "c" : -0.0 , "b" : 1e2 , "a" : 1.0 }`},
		{"trailing data", `{"a":1}`, []string{`{"a":1} {"a":1}`, `{"a":1}}`, `{"a":1}x`}, ` {"a":1} `},
		{"exponent too large in the request", `{"n":1}`, []string{`{"n":1e1000000000}`, `{"n":10e-99999999999999999999}`}, `{"n":1}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			grant(c.confirmed)
			for _, body := range c.refused {
				if code, _ := send(t, http.MethodPost, note, body); code != http.StatusForbidden {
					t.Fatalf("%s for %s: %d, want 403", body, c.confirmed, code)
				}
			}
			if code, _ := send(t, http.MethodPost, note, c.sent); code != http.StatusOK {
				t.Fatalf("%s for %s: %d, want 200", c.sent, c.confirmed, code)
			}
			if got := pending(); got != 0 {
				t.Fatalf("%d grant(s) left after the confirmed body went", got)
			}
		})
	}
	t.Run("exponent too large in the confirmed body", func(t *testing.T) {
		grant(`{"n":1e100000}`)
		for _, body := range []string{`{"n":1e100000}`, `{"n":10e99999}`} {
			if code, _ := send(t, http.MethodPost, note, body); code != http.StatusForbidden {
				t.Fatalf("%s: %d, want 403", body, code)
			}
		}
		p.mu.Lock()
		p.grants.Clear()
		p.mu.Unlock()
	})
}

// bodyLiteral follows what the shell does with the body's word: wrappers and flags around a literal body keep it
// literal, an expansion in the word or in the outer words that carry the code (sh -c "…", eval "…", ssh) does not.
func TestGateBodyLiteralFollowsTheShell(t *testing.T) {
	gates := []proto.CommandGate{proxiedGate("http://example.invalid")}
	for _, c := range []struct {
		cmd     string
		literal bool
	}{
		{`ex POST /conversations/X/messages '{"text":"$5"}'`, true},
		{`timeout 5 ex POST /conversations/X/messages '{"text":"$5"}'`, true},
		{`env A=1 ex POST /conversations/X/messages '{"text":"$5"}'`, true},
		{`A=1 ex POST /conversations/X/messages '{"text":"$5"}' | jq .`, true},
		{`ex POST /conversations/X/messages --data='{"text":"$5"}'`, true},
		{`ex POST /conversations/X/messages -s -d '{"text":"$5"}'`, true},
		{`bash -c "ex POST /conversations/X/messages '{\"text\":\"\$5\"}'"`, true},
		{`sh -c 'ex POST /conversations/X/messages '\''{"text":"$5"}'\'`, true},
		{`ex POST /conversations/X/messages "{\"text\":\"$5\"}"`, false},
		{`ex POST /conversations/X/messages '{"text":"'"$5"'"}'`, false},
		{`ex POST /conversations/X/messages "{\"text\":\"${HOME}\"}"`, false},
		{`ex POST /conversations/X/messages --data="{\"text\":\"$5\"}"`, false},
		{`sh -c "ex POST /conversations/X/messages '{\"text\":\"$MSG\"}'"`, false},
		{`eval "ex POST /conversations/X/messages '{\"text\":\"$MSG\"}'"`, false},
		{`ssh host "ex POST /conversations/X/messages '{\"text\":\"$MSG\"}'"`, false},
		{`ex POST /conversations/X/messages '{"text":"no dollar"}'`, false}, // nothing to prove: bound as before
	} {
		v := classifyLark(c.cmd, gates, t.TempDir(), nil)
		if len(v.Calls) != 1 {
			t.Errorf("%s: %d calls (deny %q)", c.cmd, len(v.Calls), v.Deny)
			continue
		}
		if got := v.Calls[0].BodyLiteral; got != c.literal {
			t.Errorf("%s: bodyLiteral %v, want %v (body %q)", c.cmd, got, c.literal, v.Calls[0].Body)
		}
	}
}
