package node

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// A node's port probe of the example API is not counted as a request the gate passed on: on a machine where Persona
// runs the agents, the node probes the tests' servers too, and a count of the API's requests saw one more.
func TestFakeAPIIgnoresPortProbes(t *testing.T) {
	api := newFakeAPI(t)
	if got := localport.Probe(context.Background(), portOf(t, api.URL), "127.0.0.1"); !got.HTTP() {
		t.Fatalf("the probe did not reach the API: %+v", got)
	}
	// A node installed before the rename probes the same way under its old name.
	for _, agent := range portProbeAgents {
		if code, _ := send(t, "GET", api.URL+"/", "", "User-Agent", agent); code != http.StatusOK {
			t.Fatalf("the probe as %s: %d", agent, code)
		}
	}
	if seen := api.requests(); len(seen) != 0 {
		t.Fatalf("a port probe counted as the gate's request: %+v", seen)
	}
	// Any other GET / still counts.
	if code, _ := send(t, "GET", api.URL+"/", ""); code != http.StatusOK || len(api.requests()) != 1 {
		t.Fatalf("a GET / that is not the probe: %d, %d requests", code, len(api.requests()))
	}
}

// The assistant's process gets its own address at the node's proxy for a gate with Auth, never the credentials;
// the proxy adds them, and the address goes when the process does (#1317).
func TestGateCredentialsStayInTheNode(t *testing.T) {
	api := newFakeAPI(t)
	n, cwd := gateNode(t, api.URL)
	n.editPolicy(func(c *proto.AssistantLark) { c.Gates[0].Env["EXAMPLE_ACCOUNT"] = "2" })
	env, release := n.assistantLarkEnv(cwd, "")
	if all := strings.Join(env, "\n"); strings.Contains(all, "test-token") || strings.Contains(all, "EXAMPLE_TOKEN") {
		t.Fatalf("the credentials reached the assistant's environment:\n%s", all)
	}
	if v, _ := envOf(env, "EXAMPLE_ACCOUNT"); v != "2" {
		t.Fatalf("EXAMPLE_ACCOUNT %q: the gate's other env goes in as before", v)
	}
	base, _ := envOf(env, "EXAMPLE_BASE")
	if !regexp.MustCompile(`^http://127\.0\.0\.1:\d+/[0-9a-f]{32}$`).MatchString(base) {
		t.Fatalf("EXAMPLE_BASE %q: not the process's own address at the proxy", base)
	}
	if code, body := send(t, "GET", base+"/api/v1/me?x=1", ""); code != http.StatusOK || body != `{"ok":true}` {
		t.Fatalf("a read: %d %s", code, body)
	}
	got := api.requests()
	if len(got) != 1 || got[0].Path != "/api/v1/me" || got[0].Query != "x=1" || got[0].Auth != "Bearer test-token" ||
		got[0].Host != strings.TrimPrefix(api.URL, "http://") {
		t.Fatalf("the API got %+v", got)
	}
	env2, release2 := n.assistantLarkEnv(cwd, "")
	defer release2()
	if base2, _ := envOf(env2, "EXAMPLE_BASE"); base2 == base {
		t.Fatal("two processes share an address")
	}
	release()
	if code, _ := send(t, "GET", base+"/api/v1/me", ""); code != http.StatusNotFound {
		t.Fatalf("the address of a process that ended: %d", code)
	}
	if len(api.requests()) != 1 {
		t.Fatal("a request went through an address taken back")
	}
}

// The proxy holds every request to the gate's rules, whoever sends it: reads go, a write goes once after the gate let
// that very call through, a rule's deny stays denied, and the sender's own credentials and cookies stay behind.
func TestGateProxyHoldsRequestsToTheRules(t *testing.T) {
	api := newFakeAPI(t)
	n, _ := gateNode(t, api.URL, proto.LarkRule{Method: "DELETE", Path: "/messages/*", Action: "deny"})
	p := n.gates()
	base, release, err := p.open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	root := base[:strings.LastIndex(base, "/")]
	msg := base + "/api/v1/conversations/F1/messages"

	if code, _ := send(t, "GET", base+"/api/v1/me", "", "Authorization", "Bearer mine", "Cookie", "s=1", "X-Example-Account", "3", "X-Other", "1"); code != http.StatusOK {
		t.Fatalf("a read: %d", code)
	}
	if r := api.requests()[0]; r.Auth != "Bearer test-token" || r.Cookie != "" || r.Other != "" || r.Account != "3" {
		t.Fatalf("the headers the API got: %+v", r)
	}
	if code, body := send(t, "POST", msg, `{"text":"hi"}`); code != http.StatusForbidden || !strings.Contains(body, "手机上确认") {
		t.Fatalf("a write nobody confirmed: %d %s", code, body)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations", `{"type":"p2p"}`); code != http.StatusOK {
		t.Fatalf("a write the rules allow: %d", code)
	}
	p.grant("ex", "", larkCall{Method: "POST", Path: "/conversations/F1/messages", Body: `{"text":"hi"}`}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	if code, _ := send(t, "POST", msg, `{"text":"bye"}`); code != http.StatusForbidden {
		t.Fatalf("another body than the one confirmed: %d", code)
	}
	if code, _ := send(t, "POST", msg, `{ "text" : "hi" }`, "Origin", root); code != http.StatusOK {
		t.Fatalf("the confirmed write: %d", code)
	}
	if code, _ := send(t, "POST", msg, `{"text":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("the confirmed write, sent again: %d", code)
	}
	p.grant("ex", "", larkCall{Method: "DELETE", Path: "/messages/M1"}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	if code, body := send(t, "DELETE", base+"/api/v1/messages/M1", ""); code != http.StatusForbidden || !strings.Contains(body, "不允许") {
		t.Fatalf("a call the rules deny: %d %s", code, body)
	}
	p.grant("ex", "", larkCall{Method: "POST", Path: "/conversations/F2/messages", Body: `{"text":"$MSG"}`}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F2/messages", `{"text":"what the shell filled in"}`); code != http.StatusOK {
		t.Fatalf("a confirmed body the shell fills in: %d", code)
	}
	p.issue(n.policy.Snapshot(), n.policyConfig().Gates[0], "", larkCall{Method: "POST", Path: "/conversations/F3/messages"}, proto.LarkLetThrough{Kind: proto.LarkThroughCard}, time.Now().Add(-execpolicy.GrantLifetime))
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F3/messages", `{}`); code != http.StatusForbidden {
		t.Fatalf("a grant past its time: %d", code)
	}
	if code, _ := send(t, "GET", root+"/"+strings.Repeat("0", 32)+"/api/v1/me", ""); code != http.StatusNotFound {
		t.Fatalf("an address nobody was given: %d", code)
	}
	var writes []apiSeen
	for _, r := range api.requests() {
		if r.Method != "GET" {
			writes = append(writes, r)
		}
	}
	if len(writes) != 3 || writes[1].Path != "/api/v1/conversations/F1/messages" || writes[1].Body != `{ "text" : "hi" }` {
		t.Fatalf("the writes the API got: %+v", writes)
	}
	if writes[1].Origin != api.URL {
		t.Fatalf("Origin %q: the API's own, not the proxy's", writes[1].Origin)
	}
}

// A confirmed body of exactly JSON null binds the grant to null, not to any body: another JSON body or one that is not
// JSON is refused and leaves the grant, which the confirmed null then uses once (#8973).
func TestGateGrantOfAJSONNullBodyTakesOnlyNull(t *testing.T) {
	api := newFakeAPI(t)
	n, _ := gateNode(t, api.URL)
	p := n.gates()
	base, release, err := p.open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	note := base + "/api/v1/notes/N1"
	p.grant("ex", "", larkCall{Method: "POST", Path: "/notes/N1", Body: "null"}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	if code, _ := send(t, "POST", note, `{"text":"changed"}`); code != http.StatusForbidden {
		t.Fatalf("another JSON body than the null confirmed: %d", code)
	}
	if code, _ := send(t, "POST", note, "changed", "Content-Type", "text/plain"); code != http.StatusForbidden {
		t.Fatalf("a body that is not JSON for the null confirmed: %d", code)
	}
	if code, _ := send(t, "POST", note, " null "); code != http.StatusOK {
		t.Fatalf("the confirmed null: %d", code)
	}
	if code, _ := send(t, "POST", note, "null"); code != http.StatusForbidden {
		t.Fatalf("the confirmed null, sent again: %d", code)
	}
	var writes []apiSeen
	for _, r := range api.requests() {
		if r.Method != "GET" {
			writes = append(writes, r)
		}
	}
	if len(writes) != 1 || writes[0].Path != "/api/v1/notes/N1" || writes[0].Body != " null " {
		t.Fatalf("the writes the API got: %+v", writes)
	}
}

// What the phone confirms is what the proxy lets through, once; a refusal lets nothing through; "Always allow for this session" lets
// the same route through again without asking.
func TestGateLetsThroughWhatThePhoneConfirmed(t *testing.T) {
	api := newFakeAPI(t)
	var mu sync.Mutex
	answer := proto.Resolution{Allow: boolp(false), Message: "不发"}
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return answer, nil
	}, notifyOK)
	n := h.n
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now())
	t.Cleanup(func() { n.gates().close() })
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	check := func(cmd string) (string, string) {
		t.Helper()
		ix := proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)}
		d, reason, err := n.larkCheck(context.Background(), "s1", t.TempDir(), cmd, ix)
		if err != nil {
			t.Fatal(err)
		}
		return d, reason
	}
	asked := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.created)
	}
	write := `ex POST /conversations/F1/messages '{"text":"hi"}'`
	if d, reason := check(write); d != "deny" || reason != "不发" {
		t.Fatalf("refused on the phone: %s %q", d, reason)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F1/messages", `{"text":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("a write the phone refused went through: %d", code)
	}
	mu.Lock()
	answer = proto.Resolution{Allow: boolp(true), Always: true}
	mu.Unlock()
	if d, _ := check(write); d != "allow" {
		t.Fatalf("confirmed on the phone: %s", d)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F1/messages", `{"text":"hi"}`); code != http.StatusOK {
		t.Fatalf("the write the phone confirmed: %d", code)
	}
	cards := asked()
	// Owner-identity sends are never session-Always remembered (#28424): the blanked
	// `POST /conversations/*/messages` key would cover every conversation's send, so F2 raises a fresh card
	// even though F1 was answered Always. The hub auto-approves this test's card, so the one-use grant still lets
	// the F2 request through once.
	if d, _ := check(`ex POST /conversations/F2/messages '{"text":"again"}'`); d != "allow" || asked() != cards+1 {
		t.Fatalf("owner send must confirm per use: %s, %d cards (was %d)", d, asked(), cards)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F2/messages", `{"text":"again"}`); code != http.StatusOK {
		t.Fatalf("a freshly confirmed write goes through once: %d", code)
	}
	if got := api.requests(); len(got) != 2 {
		t.Fatalf("the API got %+v", got)
	}
}

// A write the gate cannot follow (a loop) through a gate whose credentials are at the proxy is refused at once, with
// how to send it instead; through a gate that still puts its credentials in the environment it is put to the phone
// whole, as before.
func TestGateWriteItCannotFollow(t *testing.T) {
	// state: the gate asks whether the conversation is a guest's (larkCheckOutcome), as every node has it.
	n := &Node{dir: t.TempDir(), state: newState(), logger: log.New(io.Discard, "", 0)}
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate("http://api.example.test")}}, time.Now())
	loop := `for i in 1 2; do ex POST /conversations/F$i/messages '{"text":"hi"}'; done`
	ix := proto.Interaction{ExpiresAt: time.Now().Add(time.Minute)}
	if d, reason, err := n.larkCheck(context.Background(), "s1", t.TempDir(), loop, ix); err != nil || d != "deny" || !strings.Contains(reason, "单独一条") {
		t.Fatalf("a write in a loop: %s %q %v", d, reason, err)
	}
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{exampleGate("http://api.example.test")}}, n.policy.Snapshot().FetchedAt())
	// No hub to ask here: put to the phone, and not confirmed.
	if d, reason, _ := n.larkCheck(context.Background(), "s1", t.TempDir(), loop, ix); d != "deny" || strings.Contains(reason, "单独一条") {
		t.Fatalf("a write in a loop, credentials in the environment: %s %q", d, reason)
	}
}

// A resident node's next connection lets through what a conversation kept from the last one sends, with the
// credentials it has now: the proxy is the process's, not the connection's.
func TestKeptConversationSendsThroughTheNextConnection(t *testing.T) {
	api := newFakeAPI(t)
	keeper := newAssistantKeeper()
	discard := log.New(io.Discard, "", 0)
	first := &Node{dir: t.TempDir(), keeperState: keeper, logger: discard}
	first.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now())
	t.Cleanup(func() { first.gates().close() })
	base, release, err := first.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	next := &Node{dir: t.TempDir(), keeperState: keeper, logger: discard}
	next.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now())
	next.editPolicy(func(c *proto.AssistantLark) { c.Gates[0].Env["EXAMPLE_TOKEN"] = "rotated" })
	next.grantGateCalls(next.policy.Snapshot(), next.policyConfig(), "", []larkCall{{Gate: 0, Method: "POST", Path: "/conversations/F1/messages", Body: `{"text":"hi"}`}}, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F1/messages", `{"text":"hi"}`); code != http.StatusOK {
		t.Fatalf("a kept conversation's write the next connection let through: %d", code)
	}
	if got := api.requests(); len(got) != 1 || got[0].Auth != "Bearer rotated" {
		t.Fatalf("the API got %+v", got)
	}
}

// End to end, as a runtime's assistant runs the gated command: the skill's script (curl here) reaches the API only
// through the proxy and never has the credentials; the write the phone confirms goes, the one it refuses does not.
func TestGatedToolSendsThroughTheProxy(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	api := newFakeAPI(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	skills := filepath.Join(n.home, ".persona", "skills")
	t.Setenv("PERSONA_SKILLS_DIR", skills)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n.dir = filepath.Join(n.home, ".persona")
	script := filepath.Join(skills, "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skills, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(`#!/bin/bash
echo "token:${EXAMPLE_TOKEN:-none}"
if [ -n "${3:-}" ]; then
  curl -sS -X "$1" -H 'content-type: application/json' --data-raw "$3" "$EXAMPLE_BASE/api/v1$2"
else
  curl -sS -X "$1" "$EXAMPLE_BASE/api/v1$2"
fi
`), 0o755); err != nil {
		t.Fatal(err)
	}
	prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	g := proxiedGate(api.URL)
	g.Tool = &proto.GateTool{Name: "example_api", Description: "Run ex."}
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{g}}, time.Now().Add(time.Hour))
	t.Cleanup(func() { n.gates().close() })
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)
	n.noteModes(sid, proto.ModeDefault, "") // the card is the point: Full access would let the write through (#25228)
	run := func(args ...string) proto.ToolResult {
		t.Helper()
		var res proto.ToolResult
		if err := host.peer.Call(context.Background(), "mcp.call", map[string]any{"name": "example_api", "args": map[string]any{"args": args}, "session_id": sid, "assistant": true}, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run("GET", "/me"); res.IsError || !strings.Contains(res.Content[0].Text, "token:none") || !strings.Contains(res.Content[0].Text, `{"ok":true}`) {
		t.Fatalf("a read: %+v", res)
	}
	resolve := func(allow bool, msg string) {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(allow), Message: msg} }
	}
	resolve(true, "")
	if res := run("POST", "/conversations/oc_test/messages", `{"text":"hi"}`); res.IsError || !strings.Contains(res.Content[0].Text, `{"ok":true}`) {
		t.Fatalf("a confirmed write: %+v", res)
	}
	resolve(false, "not now")
	if res := run("POST", "/conversations/oc_test/messages", `{"text":"again"}`); !res.IsError || !strings.Contains(res.Content[0].Text, "not now") {
		t.Fatalf("a refused write: %+v", res)
	}
	got := api.requests()
	if len(got) != 2 || got[0].Auth != "Bearer test-token" || got[1].Method != "POST" || got[1].Body != `{"text":"hi"}` {
		var b []byte
		b, _ = json.Marshal(got)
		t.Fatalf("the API got %s", b)
	}
}

// A write the proxy forwarded and the API answered with a 2xx is told to the manager, with how the gate let it
// through (a rule, a card, "Always allow") and the conversation it belongs to. A read, a write the proxy refused and
// one the API failed are not.
func TestGateProxyTellsTheManagerOfWritesTheAPITook(t *testing.T) {
	api := newFakeAPI(t)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/notes/**", Action: "allow"})
	p := n.gates()
	base, release, err := p.open("ex", "s-proc")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// A process the node knew no conversation of takes the grant of any, and is told as the grant's.
	anon, releaseAnon, err := p.open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseAnon()
	card := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "ix_1", AnsweredBy: proto.AnsweredByAssistant}

	if code, _ := send(t, "GET", base+"/api/v1/me", ""); code != http.StatusOK {
		t.Fatalf("a read: %d", code)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F0/messages", `{"text":"nobody asked"}`); code != http.StatusForbidden {
		t.Fatalf("a write nobody confirmed: %d", code)
	}
	if code, _ := send(t, "POST", base+"/api/v1/notes/n1/boom", `{"text":"the API fails"}`); code != http.StatusInternalServerError {
		t.Fatalf("a rule's write the API failed: %d", code)
	}
	p.grant("ex", "s-card", larkCall{Method: "POST", Path: "/conversations/F9/boom"}, card)
	if code, _ := send(t, "POST", anon+"/api/v1/conversations/F9/boom", `{"text":"fails too"}`); code != http.StatusInternalServerError {
		t.Fatalf("a confirmed write the API failed: %d", code)
	}

	if code, _ := send(t, "POST", base+"/api/v1/notes/n1", `{"text":"from a rule","n":1}`); code != http.StatusOK {
		t.Fatalf("a rule's write: %d", code)
	}
	p.grant("ex", "s-card", larkCall{Method: "POST", Path: "/conversations/F1/messages", Body: `{"text":"hi"}`}, card)
	if code, _ := send(t, "POST", anon+"/api/v1/conversations/F1/messages", `{"text":"hi"}`); code != http.StatusOK {
		t.Fatalf("a confirmed write: %d", code)
	}
	p.grant("ex", "s-always", larkCall{Method: "POST", Path: "/conversations/F2/messages"}, proto.LarkLetThrough{Kind: proto.LarkThroughAlways})
	if code, _ := send(t, "POST", anon+"/api/v1/conversations/F2/messages", `{"text":"again"}`); code != http.StatusOK {
		t.Fatalf("a write Always allow covers: %d", code)
	}
	// A rule's allow that the gate also confirmed (a health conversation confirms every write) was let through by the
	// card, which is used up by it: the next such write is the rule's.
	p.grant("ex", "s-proc", larkCall{Method: "POST", Path: "/notes/n2"}, card)
	for i := 0; i < 2; i++ {
		if code, _ := send(t, "POST", base+"/api/v1/notes/n2", `{"text":"twice"}`); code != http.StatusOK {
			t.Fatalf("a rule's write the card also covers: %d", code)
		}
	}

	got := hub.reports(t, 5)
	if r := got["/notes/n1"]; r.Command != "ex" || r.Method != "POST" || r.Text != "from a rule" || r.SessionID != "s-proc" || r.LetThrough.Kind != proto.LarkThroughRule ||
		r.LetThrough.Rule == nil || r.LetThrough.Rule.Method != "POST" || r.LetThrough.Rule.Path != "/notes/**" || r.LetThrough.Rule.Action != "allow" {
		t.Fatalf("the rule's write: %+v", r)
	}
	if r := got["/conversations/F1/messages"]; r.Method != "POST" || r.Text != "hi" || r.SessionID != "s-card" || r.LetThrough != card {
		t.Fatalf("the confirmed write: %+v", r)
	}
	if r := got["/conversations/F2/messages"]; r.Text != "again" || r.SessionID != "s-always" || r.LetThrough != (proto.LarkLetThrough{Kind: proto.LarkThroughAlways}) {
		t.Fatalf("the write Always allow covers: %+v", r)
	}
	// Both /notes/n2 writes are in got under one key: the later one, the rule's, is what it holds (reports by path).
	hub.mu.Lock()
	var n2 []proto.LarkSent
	for _, s := range hub.got {
		if s.Path == "/notes/n2" {
			n2 = append(n2, s)
		}
	}
	hub.mu.Unlock()
	kinds := map[string]string{}
	for _, s := range n2 {
		kinds[s.LetThrough.Kind] = s.SessionID
	}
	if len(n2) != 2 || kinds[proto.LarkThroughCard] != "s-proc" || kinds[proto.LarkThroughRule] != "s-proc" {
		t.Fatalf("the writes a card and a rule both cover: %+v", n2)
	}
	// Agent API gates carry the resolved routed account selector onto proto.LarkSent.Account.
	n.editPolicy(func(c *proto.AssistantLark) { c.Gates[0].PathPrefix = "/agent/v1" })
	if code, _ := send(t, "POST", base+"/agent/v1/notes/n3", `{"text":"hdr"}`, "X-Example-Account", "acct-work"); code != http.StatusOK {
		t.Fatalf("header-routed agent write: %d", code)
	}
	if code, _ := send(t, "POST", base+"/agent/v1/notes/n4?ol_account=2", `{"text":"qry"}`); code != http.StatusOK {
		t.Fatalf("query-routed agent write: %d", code)
	}
	gotAcct := hub.reports(t, 7)
	if gotAcct["/notes/n3"].Account != "acct-work" || gotAcct["/notes/n4"].Account != "2" {
		t.Fatalf("routed LarkSent.Account = (%q, %q), want (acct-work, 2)", gotAcct["/notes/n3"].Account, gotAcct["/notes/n4"].Account)
	}
}

// What the report says it wrote is the body's words cut to 4000 characters, and reading the body for it does not
// change what the API gets; a body that is not JSON says none.
func TestGateProxyReportCutsTheText(t *testing.T) {
	api := newFakeAPI(t)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/notes/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	long := strings.Repeat("好", 5000)
	if code, _ := send(t, "POST", base+"/api/v1/notes/long", `{"title":"t","body":"`+long+`","text":"not this one"}`); code != http.StatusOK {
		t.Fatalf("a long write: %d", code)
	}
	if code, _ := send(t, "POST", base+"/api/v1/notes/plain", "plain words", "Content-Type", "text/plain"); code != http.StatusOK {
		t.Fatalf("a write that is not JSON: %d", code)
	}
	got := hub.reports(t, 2)
	if r := got["/notes/long"]; r.Text != strings.Repeat("好", gateTextMost) || r.SessionID != "" {
		t.Fatalf("the long write told as %d characters, session %q", len([]rune(r.Text)), r.SessionID)
	}
	if r := got["/notes/plain"]; r.Text != "" {
		t.Fatalf("the plain write told as %q", r.Text)
	}
	seen := api.requests()
	if len(seen) != 2 || strings.Count(seen[0].Body, "好") != 5000 || seen[1].Body != "plain words" {
		t.Fatalf("what the API got changed: %d requests", len(seen))
	}
}

// The report never holds the command's response, and a manager that fails it only leaves a line in the log.
func TestGateProxyReportDoesNotHoldTheResponse(t *testing.T) {
	api := newFakeAPI(t)
	n, hub, logs := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/notes/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	hub.mu.Lock()
	hub.hold = make(chan struct{})
	hub.mu.Unlock()
	if code, body := send(t, "POST", base+"/api/v1/notes/slow", `{"text":"hi"}`); code != http.StatusOK || body != `{"ok":true}` {
		t.Fatalf("a write while the manager is slow: %d %s", code, body)
	}
	hub.mu.Lock()
	told := len(hub.got)
	close(hub.hold)
	hub.hold = nil
	hub.mu.Unlock()
	if told != 0 {
		t.Fatalf("%d reports before the manager answered", told)
	}
	hub.reports(t, 1)

	hub.mu.Lock()
	hub.fail = true
	hub.mu.Unlock()
	if code, body := send(t, "POST", base+"/api/v1/notes/failing", `{"text":"secret words"}`); code != http.StatusOK || body != `{"ok":true}` {
		t.Fatalf("a write whose report fails: %d %s", code, body)
	}
	waitFor(t, "the failure in the log", func() bool { return strings.Contains(logs.String(), "telling the manager of POST /notes/failing") })
	if strings.Contains(logs.String(), "secret words") {
		t.Fatalf("the words reached the log: %s", logs)
	}
}

// larkCheck's side of it: the card a write was confirmed on, who answered it and the conversation come to the proxy
// with the grant. Owner-identity sends are confirmed per use (#28424), so even an "Always allow" answer does not
// cover the next send: each conversation's send gets its own card and its own card-scoped grant.
func TestGateReportNamesTheCardAndTheConversation(t *testing.T) {
	api := newFakeAPI(t)
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true), Always: true, AnsweredBy: proto.AnsweredByAssistant}, nil
	}, notifyOK)
	n := h.n
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now())
	t.Cleanup(func() { n.gates().close() })
	base, release, err := n.gates().open("ex", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, c := range []struct{ path, text string }{{"F1", "first"}, {"F2", "second"}} {
		ix := proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)}
		cmd := `ex POST /conversations/` + c.path + `/messages '{"text":"` + c.text + `"}'`
		if d, _, err := n.larkCheck(context.Background(), "s1", t.TempDir(), cmd, ix); err != nil || d != "allow" {
			t.Fatalf("%s: %s %v", c.path, d, err)
		}
		if code, _ := send(t, "POST", base+"/api/v1/conversations/"+c.path+"/messages", `{"text":"`+c.text+`"}`); code != http.StatusOK {
			t.Fatalf("%s: %d", c.path, code)
		}
	}
	waitFor(t, "the reports", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.larkSent) == 2
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.created) != 2 || h.created[0].ID == "" || h.created[1].ID == "" {
		t.Fatalf("cards %+v: owner sends need one card each, with their own ids", h.created)
	}
	first, second := h.larkSent[0], h.larkSent[1]
	if first.Path == "/conversations/F2/messages" {
		first, second = second, first
	}
	wantFirst := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: h.created[0].ID, AnsweredBy: proto.AnsweredByAssistant}
	wantSecond := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: h.created[1].ID, AnsweredBy: proto.AnsweredByAssistant}
	if first.Path != "/conversations/F1/messages" || first.Text != "first" || first.SessionID != "s1" || first.LetThrough != wantFirst {
		t.Fatalf("the write the first card allowed: %+v, want %+v", first, wantFirst)
	}
	if second.Text != "second" || second.SessionID != "s1" || second.LetThrough != wantSecond {
		t.Fatalf("the second owner send must carry its own card grant, got %+v want %+v", second, wantSecond)
	}
}

// The status the API answered with decides: any 2xx is a write that went out (201 and 204 as much as 200); a
// redirect, 304 and the failures are not.
func TestGateProxyReportsOnly2xx(t *testing.T) {
	api := newFakeAPI(t)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/notes/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, c := range []struct {
		path string
		code int
		told bool
	}{
		{"/notes/a", 200, true},
		{"/notes/b/status/201", 201, true},
		{"/notes/c/status/204", 204, true},
		{"/notes/d/status/301", 301, false},
		{"/notes/e/status/304", 304, false},
		{"/notes/f/status/404", 404, false},
		{"/notes/g/status/503", 503, false},
	} {
		if code, _ := send(t, "POST", base+"/api/v1"+c.path, `{"text":"x"}`); code != c.code {
			t.Fatalf("%s: the command got %d", c.path, code)
		}
	}
	got := hub.reports(t, 3)
	for _, path := range []string{"/notes/a", "/notes/b/status/201", "/notes/c/status/204"} {
		if _, ok := got[path]; !ok {
			t.Errorf("%s was not told: %+v", path, got)
		}
	}
}

// An answer the proxy could not finish passing on (the API sent its headers, a 2xx, and dropped the body) is a write the
// API took all the same: it is told, though ReverseProxy aborts the response with a panic.
func TestGateProxyReportsAWriteWhoseBodyBroke(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush() // and goes: the connection ends short of what it said
	}))
	t.Cleanup(api.Close)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/notes/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	req, _ := http.NewRequest("POST", base+"/api/v1/notes/cut", strings.NewReader(`{"text":"half an answer"}`))
	req.Header.Set("Content-Type", "application/json")
	if res, err := http.DefaultClient.Do(req); err == nil { // the command may see the headers or only the break
		_, _ = io.ReadAll(res.Body)
		res.Body.Close()
	}
	got := hub.reportList(t, 1)
	if r := got[0]; r.Path != "/notes/cut" || r.Text != "half an answer" || r.SessionID != "s1" || r.LetThrough.Kind != proto.LarkThroughRule {
		t.Fatalf("told %+v", got)
	}
}

// A grant belongs to the conversation larkCheck let the call through for: another conversation's identical call does not
// use it up, and the ledger names the conversation and the card of the one that did. A process the node knew no
// conversation of takes any, and is told as the grant's.
func TestGateGrantsStayWithTheirConversation(t *testing.T) {
	api := newFakeAPI(t)
	n, hub, _ := ledgerNode(t, api.URL)
	p := n.gates()
	open := func(session string) string {
		t.Helper()
		base, release, err := p.open("ex", session)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		return base
	}
	a, b, anon := open("sA"), open("sB"), open("")
	call := larkCall{Method: "POST", Path: "/conversations/F1/messages"}
	cardA := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "ix_A"}
	cardB := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "ix_B", AnsweredBy: proto.AnsweredByAssistant}
	p.grant("ex", "sA", call, cardA)
	p.grant("ex", "sB", call, cardB)
	write := func(base string) int {
		code, _ := send(t, "POST", base+"/api/v1/conversations/F1/messages", `{"text":"same call"}`)
		return code
	}
	if code := write(b); code != http.StatusOK {
		t.Fatalf("B with its own grant: %d", code)
	}
	if code := write(b); code != http.StatusForbidden {
		t.Fatalf("B with only A's grant left: %d", code)
	}
	if code := write(a); code != http.StatusOK {
		t.Fatalf("A with its own grant: %d", code)
	}
	p.grant("ex", "sA", call, cardA)
	if code := write(anon); code != http.StatusOK {
		t.Fatalf("a process with no conversation known: %d", code)
	}
	bySession := map[string][]proto.LarkLetThrough{}
	for _, r := range hub.reportList(t, 3) {
		bySession[r.SessionID] = append(bySession[r.SessionID], r.LetThrough)
	}
	if len(bySession["sB"]) != 1 || bySession["sB"][0] != cardB || len(bySession["sA"]) != 2 || bySession["sA"][0] != cardA || bySession["sA"][1] != cardA {
		t.Fatalf("the ledger got %+v", bySession)
	}
}

// Reports in flight are limited; one over waits a moment for a place and then is given up on with a line in the log,
// while the command's response is not held back more than that.
func TestGateReportWaitsForAPlaceThenGivesUp(t *testing.T) {
	api := newFakeAPI(t)
	n, hub, logs := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/notes/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	hub.mu.Lock()
	hub.hold = make(chan struct{})
	hub.mu.Unlock()
	for i := 0; i < gateReportsMax+1; i++ {
		start := time.Now()
		if code, _ := send(t, "POST", base+"/api/v1/notes/n"+strconv.Itoa(i), `{"text":"hi"}`); code != http.StatusOK {
			t.Fatalf("write %d: %d", i, code)
		}
		if i < gateReportsMax && time.Since(start) >= gateReportWait {
			t.Fatalf("write %d waited %v with places left", i, time.Since(start))
		}
	}
	// The response is not held for it: the command has its answer while the report still waits for a place.
	waitFor(t, "the line about the one over the limit", func() bool {
		return strings.Contains(logs.String(), "too many reports in flight")
	})
	hub.mu.Lock()
	close(hub.hold)
	hub.hold = nil
	hub.mu.Unlock()
	hub.reportList(t, gateReportsMax)
}

// A write the manager let through from an "Always allow" it kept (it says so: remembered) was not let through by a card,
// whatever the card's id: the ledger says conversation_always.
func TestGateReportRememberedAlwaysIsNotACard(t *testing.T) {
	api := newFakeAPI(t)
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true), Always: true, Remembered: true}, nil
	}, notifyOK)
	n := h.n
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now())
	t.Cleanup(func() { n.gates().close() })
	base, release, err := n.gates().open("ex", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ix := proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)}
	if d, _, err := n.larkCheck(context.Background(), "s1", t.TempDir(), `ex POST /conversations/F1/messages '{"text":"hi"}'`, ix); err != nil || d != "allow" {
		t.Fatalf("%s %v", d, err)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F1/messages", `{"text":"hi"}`); code != http.StatusOK {
		t.Fatalf("the write: %d", code)
	}
	waitFor(t, "the report", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.larkSent) == 1
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.larkSent[0]; r.SessionID != "s1" || r.LetThrough != (proto.LarkLetThrough{Kind: proto.LarkThroughAlways}) {
		t.Fatalf("told %+v", r)
	}
}

// reply is what a fake API answers one path with.
type reply struct {
	status int
	header map[string]string
	body   []byte
}

// replyingAPI answers each path (without the gate's /api/v1 prefix) with its reply: 200 and JSON when it names none.
func replyingAPI(t *testing.T, answers map[string]reply) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		a, ok := answers[strings.TrimPrefix(r.URL.Path, "/api/v1")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for k, v := range a.header {
			w.Header().Set(k, v)
		}
		if a.status != 0 {
			w.WriteHeader(a.status)
		}
		_, _ = w.Write(a.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// rawSend is send that keeps the answer as it came: the status, the headers and the body's bytes, nothing decoded.
// The request says it takes gzip, as many clients do, so the API's gzip answer reaches it compressed.
func rawSend(t *testing.T, url, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil { // an answer cut short is not a shorter one
		t.Errorf("%s: the answer broke off after %d bytes: %v", url, len(b), err)
	}
	return res, b
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return b.Bytes()
}

// The id the API's answer gave for the message a write made goes to the manager with the report, in the shapes a
// gateway's receipt and the Open Platform's answer have. An answer that has none, or cannot be read (not JSON, not
// JSON by its Content-Type, cut off, compressed in a way the proxy does not read, over the copy's limit), is told all the
// same, with no id; the command got its answer unchanged in every case.
func TestGateProxyTellsTheMessageIDTheAPIGave(t *testing.T) {
	pad := strings.Repeat("a", gateReplyMax)
	answers := map[string]reply{}
	wants := map[string]string{}
	add := func(name string, a reply, ref string) {
		answers["/conversations/"+name+"/messages"] = a
		wants["/conversations/"+name+"/messages"] = ref
	}
	json200 := func(s string) reply { return reply{body: []byte(s)} }
	add("open-platform", json200(`{"code":0,"msg":"success","data":{"chat_id":"oc_1","message_id":"om_1"}}`), "om_1")
	add("gateway", json200(`{"messageId":"om_2","clientId":"c1"}`), "om_2")
	add("receipt", json200(`{"ok":true,"message_id":"om_3"}`), "om_3")
	add("data-camel", json200(`{"data":{"messageId":"om_4"}}`), "om_4")
	add("both", json200(`{"message_id":"top","data":{"message_id":"inner"}}`), "inner")
	add("opaque", json200(`{"message_id":"x:123/45"}`), "x:123/45")
	add("created", reply{status: http.StatusCreated, body: []byte(`{"messageId":"om_5"}`)}, "om_5")
	add("vendor-json", reply{header: map[string]string{"Content-Type": "application/vnd.api+json"}, body: []byte(`{"message_id":"om_6"}`)}, "om_6")
	add("exactly the most", json200(`{"message_id":"`+strings.Repeat("长", proto.MessageRefMost)+`"}`), strings.Repeat("长", proto.MessageRefMost))
	add("over the most is none, not cut", json200(`{"message_id":"`+strings.Repeat("长", proto.MessageRefMost+1)+`"}`), "")
	add("padded to the most", json200(`{"message_id":" `+strings.Repeat("a", proto.MessageRefMost)+` "}`), strings.Repeat("a", proto.MessageRefMost))
	add("gzip", reply{header: map[string]string{"Content-Encoding": "gzip"}, body: gzipped(t, `{"data":{"message_id":"om_7"}}`)}, "om_7")
	add("none", json200(`{"ok":true}`), "")
	add("empty-id", json200(`{"data":{"message_id":" "},"message_id":""}`), "")
	add("number", json200(`{"message_id":5}`), "")
	add("array", json200(`["om_x"]`), "")
	add("null", json200(`null`), "")
	add("cut-off", json200(`{"message_id":"om_8"`), "")
	add("not-json", reply{header: map[string]string{"Content-Type": "text/plain"}, body: []byte(`{"message_id":"om_9"}`)}, "")
	add("no-content", reply{status: http.StatusNoContent}, "")
	add("brotli", reply{header: map[string]string{"Content-Encoding": "br"}, body: []byte(`{"message_id":"om_10"}`)}, "")
	add("broken-gzip", reply{header: map[string]string{"Content-Encoding": "gzip"}, body: []byte(`{"message_id":"om_11"}`)}, "")
	add("too-long", json200(`{"message_id":"om_12","pad":"`+pad+`"}`), "")
	// Whole JSON in the first gateReplyMax bytes and more after it (blanks): over the limit all the same, not read.
	add("too-long-by-blanks", json200(`{"message_id":"om_14"}`+strings.Repeat(" ", gateReplyMax)), "")
	add("gzip-too-long", reply{header: map[string]string{"Content-Encoding": "gzip"}, body: gzipped(t, `{"message_id":"om_13","pad":"`+pad+`"}`)}, "")
	api := replyingAPI(t, answers)

	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/conversations/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for path, a := range answers {
		res, got := rawSend(t, base+"/api/v1"+path, `{"text":"hi"}`)
		wantStatus := a.status
		if wantStatus == 0 {
			wantStatus = http.StatusOK
		}
		if res.StatusCode != wantStatus || !bytes.Equal(got, a.body) {
			t.Errorf("%s: the command got %d with %d bytes, want %d with the API's %d bytes", path, res.StatusCode, len(got), wantStatus, len(a.body))
		}
	}
	reports := hub.reports(t, len(answers))
	for path, ref := range wants {
		if r, ok := reports[path]; !ok || r.MessageRef != ref || r.Text != "hi" {
			t.Errorf("%s: told %+v, want message_ref %q", path, r, ref)
		}
	}
}

// What the proxy keeps of an answer is a copy: the command gets the bytes the API sent, headers and status included, as
// they come: an answer that is still being written reaches the command before it is finished (streams go as they come),
// and the id is read from the copy of all of it, however the API split it. An answer longer than the copy's limit passes
// whole.
func TestGateProxyWatchesTheAnswerWithoutChangingIt(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	defer letGo()
	big := `{"message_id":"om_big","pad":"` + strings.Repeat("b", 3*gateReplyMax) + `"}`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // not the gate's: a Persona node on this machine probes the ports tests listen on (ports.go)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Answer", "as sent")
		switch strings.TrimPrefix(r.URL.Path, "/api/v1") {
		case "/conversations/stream/messages":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"data":{"messa`))
			w.(http.Flusher).Flush()
			<-release
			_, _ = w.Write([]byte(`ge_id":"om_s"}}`))
		case "/conversations/big/messages":
			_, _ = w.Write([]byte(big))
		}
	}))
	t.Cleanup(api.Close)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/conversations/**", Action: "allow"})
	base, rel, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// A proxy that held the answer back would leave the command waiting for the API, which waits for the test: the
	// deadline turns that into a failure.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/api/v1/conversations/stream/messages", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	first := make([]byte, len(`{"data":{"messa`))
	if _, err := io.ReadFull(res.Body, first); err != nil || string(first) != `{"data":{"messa` { // the API is still writing
		t.Fatalf("the first part of the answer: %q %v", first, err)
	}
	if res.StatusCode != http.StatusCreated || res.Header.Get("X-Answer") != "as sent" {
		t.Fatalf("status %d, X-Answer %q", res.StatusCode, res.Header.Get("X-Answer"))
	}
	if told := len(hub.reportsNow()); told != 0 {
		t.Fatalf("%d reports while the answer was still coming", told)
	}
	letGo()
	rest, _ := io.ReadAll(res.Body)
	if string(rest) != `ge_id":"om_s"}}` {
		t.Fatalf("the rest of the answer: %q", rest)
	}

	if _, got := rawSend(t, base+"/api/v1/conversations/big/messages", `{"text":"hi"}`); string(got) != big {
		t.Fatalf("an answer over the copy's limit: %d bytes, want %d", len(got), len(big))
	}
	reports := hub.reports(t, 2)
	if r := reports["/conversations/stream/messages"]; r.MessageRef != "om_s" {
		t.Errorf("the answer written in two parts: told %+v", r)
	}
	if r := reports["/conversations/big/messages"]; r.MessageRef != "" || r.Text != "hi" {
		t.Errorf("the answer over the limit: told %+v", r)
	}
}

// lateBody is a request's body that, once read to its end, holds any further read until the answer has begun to go
// out: what a goroutine that is slow to get to the body does to the proxy's request on its way to the API.
type lateBody struct {
	io.ReadCloser
	answered <-chan struct{}
	ended    atomic.Bool
}

func (b *lateBody) Read(p []byte) (int, error) {
	if b.ended.Load() {
		select {
		case <-b.answered:
		case <-time.After(10 * time.Second):
		}
	}
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.ended.Store(true)
	}
	return n, err
}

// answerSignal closes answered when the first of the answer has been flushed to the command, by when net/http has closed
// the request's body.
type answerSignal struct {
	http.ResponseWriter
	once     sync.Once
	answered chan struct{}
}

func (a *answerSignal) Flush() {
	a.ResponseWriter.(http.Flusher).Flush()
	a.once.Do(func() { close(a.answered) })
}

// Once the proxy has begun to answer, net/http no longer lets a handler read the request's body (a read fails with
// "http: invalid Read on closed Body"), so what the proxy sends on to the API must not read the server's body past the
// end of the request: a transport that reads it after the API's answer has begun, as it does to see that the body had
// no more than its length, closes the connection to the API with the answer half read, and the command gets half an
// answer. The API here answers at once and then holds the rest until the connection is cut or a moment has gone by.
// Each shape of request goes another way through the proxy: a JSON body read whole, one over what is read to match it
// (by one byte, and by more), a body that is not JSON, and each of them sent without a length (chunked); the API must
// get each body as it was sent.
func TestGateProxyDoesNotCutAnAnswerWhenTheRequestBodyIsClosed(t *testing.T) {
	const first, rest = `{"data":{"message_id":"om_late","note":"`, `all of it"}}`
	var mu sync.Mutex
	took := map[string]string{} // the body the API got, by path
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // not the gate's: a Persona node on this machine probes the ports tests listen on (ports.go)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		took[r.URL.Path] = string(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(first))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done(): // the proxy let go of the connection
		case <-time.After(300 * time.Millisecond):
		}
		_, _ = w.Write([]byte(rest))
	}))
	t.Cleanup(api.Close)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/conversations/**", Action: "allow"})
	gp := n.gates()
	base, release, err := gp.open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// The proxy behind a server of the test's own, to hold what the proxy's request reads of the body.
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered := make(chan struct{}) // one for each request
		r.Body = &lateBody{ReadCloser: r.Body, answered: answered}
		gp.ServeHTTP(&answerSignal{ResponseWriter: w, answered: answered}, r)
	}))
	t.Cleanup(front.Close)

	// A JSON body of n bytes.
	jsonOf := func(n int) string { return `{"text":"` + strings.Repeat("a", n-len(`{"text":""}`)) + `"}` }
	const (
		jsonType  = "application/json"
		otherType = "application/octet-stream"
	)
	cases := []struct {
		name, contentType, body string
		chunked                 bool
		text                    string // what the ledger line says the write said: none for a body not read whole
	}{
		{"json", jsonType, `{"text":"hi"}`, false, "hi"},
		{"json one over the most", jsonType, jsonOf(gateBodyMax + 1), false, ""},
		{"json over the most", jsonType, jsonOf(gateBodyMax + 100), false, ""},
		{"json chunked", jsonType, `{"text":"hi"}`, true, "hi"},
		{"json chunked over the most", jsonType, jsonOf(gateBodyMax + 100), true, ""},
		{"not json", otherType, "0123456789", false, ""},
		{"not json chunked", otherType, "0123456789", true, ""},
		{"form", "application/x-www-form-urlencoded", "text=hi", false, ""},
	}
	pathOf := func(i int) string { return "/conversations/late" + strconv.Itoa(i) + "/messages" }
	t.Run("requests", func(t *testing.T) {
		for i, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				req, err := http.NewRequest("POST", front.URL+base[strings.LastIndex(base, "/"):]+"/api/v1"+pathOf(i), strings.NewReader(c.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", c.contentType)
				if c.chunked {
					req.ContentLength = -1
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				got, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != http.StatusOK || string(got) != first+rest {
					t.Errorf("the command got %d with %q (%v), want 200 with %q", res.StatusCode, got, err, first+rest)
				}
				mu.Lock()
				body := took["/api/v1"+pathOf(i)]
				mu.Unlock()
				if body != c.body {
					t.Errorf("the API got a body of %d bytes, want the %d bytes sent", len(body), len(c.body))
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	reports := hub.reports(t, len(cases))
	for i, c := range cases {
		if r := reports[pathOf(i)]; r.MessageRef != "om_late" || r.Text != c.text {
			t.Errorf("%s: told %+v, want message_ref om_late and text %q", c.name, r, c.text)
		}
	}
}

// A command that does not ask for gzip gets an answer the proxy's own transport decompressed, and the id is read from
// that all the same.
func TestGateProxyReadsAnAnswerItsTransportDecompressed(t *testing.T) {
	api := replyingAPI(t, map[string]reply{"/conversations/c1/messages": {header: map[string]string{"Content-Encoding": "gzip"},
		body: gzipped(t, `{"data":{"message_id":"om_z"}}`)}})
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/conversations/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	req, _ := http.NewRequest("POST", base+"/api/v1/conversations/c1/messages", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got, _ := io.ReadAll(res.Body); string(got) != `{"data":{"message_id":"om_z"}}` || res.Header.Get("Content-Encoding") != "" {
		t.Fatalf("the command got %q (Content-Encoding %q)", got, res.Header.Get("Content-Encoding"))
	}
	if r := hub.reports(t, 1)["/conversations/c1/messages"]; r.MessageRef != "om_z" {
		t.Fatalf("told %+v", r)
	}
}

// hangup is a client that took the first part of an answer and went away: its later writes fail.
type hangup struct {
	*httptest.ResponseRecorder
	took   chan struct{} // closed once the first part was taken
	writes int
}

func (h *hangup) Write(b []byte) (int, error) {
	if h.writes++; h.writes > 1 {
		return 0, errors.New("the client went away")
	}
	n, err := h.ResponseRecorder.Write(b)
	close(h.took)
	return n, err
}

// A command that goes away while the API is still writing its answer ends the proxy's copy of it there: the write is
// told to the manager all the same, with what it said, and with no id (the copy is of what the command got, which was
// half an answer), and nothing panics.
func TestGateProxyReportsAWriteWhoseCommandWentAway(t *testing.T) {
	var apiWrote sync.WaitGroup
	apiWrote.Add(1)
	took := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // not the gate's: a Persona node on this machine probes the ports tests listen on (ports.go)
			return
		}
		defer apiWrote.Done()
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"message_id":"om_x"`))
		w.(http.Flusher).Flush()
		select { // the command takes that and goes: the rest is for nobody
		case <-took:
		case <-time.After(5 * time.Second):
		}
		_, _ = w.Write([]byte(`}}`))
	}))
	t.Cleanup(api.Close)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/conversations/**", Action: "allow"})
	p := n.gates()
	base, release, err := p.open("ex", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	key := strings.TrimPrefix(base[strings.LastIndex(base, "/"):], "/")

	// The proxy's own handler, driven with a writer that fails: this is the proxy's view of a command that went away,
	// whatever the network says first.
	w := &hangup{ResponseRecorder: httptest.NewRecorder(), took: took}
	req := httptest.NewRequest("POST", "/"+key+"/api/v1/conversations/c1/messages", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("the proxy panicked: %v", r)
			}
		}()
		p.ServeHTTP(w, req)
	}()
	apiWrote.Wait()
	if w.writes != 2 || w.Body.String() != `{"data":{"message_id":"om_x"` {
		t.Fatalf("the command got %q after %d write(s)", w.Body.String(), w.writes)
	}
	got := hub.reportList(t, 1)
	if r := got[0]; r.Path != "/conversations/c1/messages" || r.Text != "hi" || r.MessageRef != "" {
		t.Fatalf("told %+v: the write, with what it said and no id", got)
	}
}

// The same on a real connection: the command reads the first part of the answer and closes it while the API goes on.
func TestGateProxyReportsAWriteWhoseCommandClosedTheConnection(t *testing.T) {
	woke := make(chan string, 1) // what ended the API's wait: the proxy letting go of its request, or the timeout
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // not the gate's: a Persona node on this machine probes the ports tests listen on (ports.go)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"message_id":"om_y"`))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			woke <- "the proxy let go of the request"
		case <-time.After(5 * time.Second):
			woke <- "the timeout"
		}
	}))
	t.Cleanup(api.Close)
	n, hub, _ := ledgerNode(t, api.URL, proto.LarkRule{Method: "POST", Path: "/conversations/**", Action: "allow"})
	base, release, err := n.gates().open("ex", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/api/v1/conversations/c2/messages", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	first := make([]byte, len(`{"data":{"message_id":"om_y"`))
	if _, err := io.ReadFull(res.Body, first); err != nil || string(first) != `{"data":{"message_id":"om_y"` {
		t.Fatalf("the first part of the answer: %q %v", first, err)
	}
	res.Body.Close() // the command goes away with the answer unfinished
	select {
	case why := <-woke: // at once if the proxy cancels what it asked the API (its timer is 5 s)
		if why != "the proxy let go of the request" {
			t.Fatalf("the API's wait ended by %s: the proxy went on with an answer nobody takes", why)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the API's wait never ended")
	}
	got := hub.reportList(t, 1)
	if r := got[0]; r.Path != "/conversations/c2/messages" || r.Text != "hi" || r.SessionID != "s1" || r.MessageRef != "" {
		t.Fatalf("told %+v", got)
	}
}

// The process always learns its own address at the gate proxy, even when the gate names no environment of its own or
// lacks the base variable, and never gets it twice (#13540).
func TestGateAddressAlwaysInEnv(t *testing.T) {
	api := newFakeAPI(t)
	n, cwd := gateNode(t, api.URL)
	envOfName := func(env []string, name string) int {
		n := 0
		for _, kv := range env {
			if k, _, _ := strings.Cut(kv, "="); k == name {
				n++
			}
		}
		return n
	}
	// No environment at all: the address is still there, once.
	n.editPolicy(func(c *proto.AssistantLark) { c.Gates[0].Env = nil })
	env, release := n.assistantLarkEnv(cwd, "")
	release()
	if base, ok := envOf(env, "EXAMPLE_BASE"); !ok || envOfName(env, "EXAMPLE_BASE") != 1 ||
		!regexp.MustCompile(`^http://127\.0\.0\.1:\d+/[0-9a-f]{32}$`).MatchString(base) {
		t.Fatalf("EXAMPLE_BASE %q in %v", base, env)
	}
	// The gate's other variables go in as before, and the address is not repeated.
	n.editPolicy(func(c *proto.AssistantLark) {
		c.Gates[0].Env = map[string]string{"EXAMPLE_BASE": "old", "EXAMPLE_ACCOUNT": "2"}
	})
	env, release = n.assistantLarkEnv(cwd, "")
	release()
	if base, _ := envOf(env, "EXAMPLE_BASE"); envOfName(env, "EXAMPLE_BASE") != 1 || base == "old" || func() bool { v, _ := envOf(env, "EXAMPLE_ACCOUNT"); return v != "2" }() {
		t.Fatalf("environment %v", env)
	}
}

// A gate whose API a sandboxed extension names as host.persona.internal is dialed on this machine's loopback (#13540).
func TestGateProxyHostPersonaInternal(t *testing.T) {
	api := newFakeAPI(t)
	n, cwd := gateNode(t, api.URL)
	u, err := url.Parse(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	n.editPolicy(func(c *proto.AssistantLark) {
		c.Gates[0].Env["EXAMPLE_BASE"] = "http://host.persona.internal:" + u.Port()
	})
	env, release := n.assistantLarkEnv(cwd, "")
	defer release()
	base, _ := envOf(env, "EXAMPLE_BASE")
	if code, body := send(t, "GET", base+"/api/v1/me", ""); code != http.StatusOK || body != `{"ok":true}` {
		t.Fatalf("%d %s", code, body)
	}
	got := api.requests()
	if len(got) != 1 || got[0].Host != "127.0.0.1:"+u.Port() {
		t.Fatalf("dialed as %+v", got)
	}
}

// A gate the node does not know yet, or one whose address is not in its environment, is asked for again at once (at
// most every gateRefreshInterval), not after assistantLark's minute (#13540).
func TestAssistantLarkForGateRefreshes(t *testing.T) {
	hub := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	n := hub.n
	stale := proto.CommandGate{Command: "ex", BaseEnv: "EX_BASE", Auth: &proto.GateAuth{}, Env: map[string]string{}}
	fresh := stale
	fresh.Env = map[string]string{"EX_BASE": "http://127.0.0.1:1"}
	hub.mu.Lock()
	hub.lark = proto.AssistantLark{Gates: []proto.CommandGate{fresh}}
	hub.mu.Unlock()
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{stale}}, time.Now().Add(-5*time.Second))
	cfg := n.gatePolicy(t.Context(), "ex").Config()
	if len(cfg.Gates) != 1 || cfg.Gates[0].Env["EX_BASE"] != "http://127.0.0.1:1" {
		t.Fatalf("refreshed: %+v", cfg)
	}
}

// An attempt just made throttles the next one even without an answer yet, so a hub outage is not dialled on every gate
// request; once the interval has passed it is tried again (#13540).
func TestAssistantLarkForGateThrottlesAnAttempt(t *testing.T) {
	hub := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	n := hub.n
	stale := proto.CommandGate{Command: "ex", BaseEnv: "EX_BASE", Auth: &proto.GateAuth{}, Env: map[string]string{}}
	fresh := stale
	fresh.Env = map[string]string{"EX_BASE": "http://127.0.0.1:1"}
	hub.mu.Lock()
	hub.lark = proto.AssistantLark{Gates: []proto.CommandGate{fresh}}
	hub.mu.Unlock()
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{stale}}, time.Now().Add(-5*time.Second))
	n.policy.BeginRefresh(time.Now(), gateRefreshInterval)
	if cfg := n.gatePolicy(t.Context(), "ex").Config(); cfg.Gates[0].Env["EX_BASE"] != "" {
		t.Fatalf("a recent attempt still called the hub: %+v", cfg)
	}
	n.setPolicy(n.policyConfig(), time.Now().Add(-5*time.Second))
	if cfg := n.gatePolicy(t.Context(), "ex").Config(); cfg.Gates[0].Env["EX_BASE"] != "http://127.0.0.1:1" {
		t.Fatalf("a later request refreshed: %+v", cfg)
	}
}

// requireCurlURLQuery skips a test that sends --url-query through the real curl: the flag arrived in curl 7.87, and
// an older curl (Debian 10 ships 7.64) rejects it with exit status 2 before any request leaves.
func requireCurlURLQuery(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	if out, err := exec.Command("curl", "--url-query", "a=b", "--version").CombinedOutput(); err != nil {
		t.Skipf("curl has no --url-query (7.87 or newer): %s", strings.TrimSpace(string(out)))
	}
}

func TestReviewConfirmedURLQueryFlag(t *testing.T) {
	requireCurlURLQuery(t)
	r := newSpaceRig(t)
	cwd := t.TempDir()
	base := r.processIn(cwd, "s1")
	const body = `{"text":"n"}`
	command := `ex POST '/notes/N1?a=1' '{"text":"n"}' --url-query 'b=2'`
	if decision := r.check(cwd, "s1", command); decision != "allow" {
		t.Fatalf("larkCheck = %q, want allow", decision)
	}
	if card := r.hub.lastCreated(t); !strings.Contains(card.Summary, "?a=1&b=2") {
		t.Errorf("confirmation card does not show the full query: %q", card.Summary)
	}

	curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
		"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", body,
		"--url-query", "b=2", base+"/api/v1/notes/N1?a=1")
	out, err := curl.CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "200" {
		t.Errorf("confirmed command with --url-query returned %s, want 200", got)
	}
	got := r.api.requests()
	if len(got) != 1 || got[0].Query != "a=1&b=2" {
		t.Errorf("upstream requests = %+v, want the confirmed request once", got)
	}
}

func TestGateGetDataReadsKeepActualCurlSemantics(t *testing.T) {
	requireCurlURLQuery(t)
	tests := []struct {
		name, method, pathQuery string
		flags                   []string
		query                   string
	}{
		{name: "GET appends multiple data flags to an existing query", method: http.MethodGet, pathQuery: "existing=0",
			flags: []string{"--data-raw", "a=1", "--data", "b=2"}, query: "existing=0&a=1&b=2"},
		{name: "GET data replaces url-query additions", method: http.MethodGet,
			flags: []string{"--url-query", "u=1", "--data-raw", "d=2"}, query: "d=2"},
		{name: "GET data-urlencode uses form escaping", method: http.MethodGet,
			flags: []string{"--data-urlencode", "a=hello world", "--data-urlencode", "=x&y"}, query: "a=hello+world&x%26y"},
		{name: "HEAD also moves data into the query", method: http.MethodHead,
			flags: []string{"--data-raw", "a=1"}, query: "a=1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			path := "/notes/N1"
			if tc.pathQuery != "" {
				path += "?" + tc.pathQuery
			}
			command := fmt.Sprintf("ex %s %q -G", tc.method, path)
			for _, flag := range tc.flags {
				command += fmt.Sprintf(" %q", flag)
			}
			if decision := r.check(cwd, "s1", command); decision != "allow" {
				t.Fatalf("larkCheck = %q, want allow for a read", decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("read created %d cards, want zero", cards)
			}
			args := []string{"-sS", "-o", os.DevNull, "-w", "%{http_code}", "-X", tc.method, "-G"}
			if tc.method == http.MethodHead {
				args = append(args, "--head") // -X HEAD alone makes curl wait for a response body it will never receive.
			}
			args = append(args, tc.flags...)
			args = append(args, base+"/api/v1"+path)
			out, err := exec.Command("curl", args...).CombinedOutput()
			if err != nil {
				t.Fatalf("curl: %v: %s", err, out)
			}
			if code := strings.TrimSpace(string(out)); code != "200" {
				t.Errorf("read returned %s, want 200", code)
			}
			got := r.api.requests()
			if len(got) != 1 || got[0].Method != tc.method || got[0].Query != tc.query || got[0].Body != "" {
				t.Errorf("upstream requests = %+v, want %s with query %q and no body", got, tc.method, tc.query)
			}
		})
	}
}

func TestGateGetDataWritesAreRefused(t *testing.T) {
	tests := []struct {
		name, path string
		flags      []string
	}{
		{name: "explicit POST", path: "/notes/N1", flags: []string{"--data-raw", "a=1"}},
		{name: "multiple data flags", path: "/notes/N1", flags: []string{"--data-raw", "a=1", "--data", "b=2"}},
		{name: "existing raw query", path: "/notes/N1?existing=0", flags: []string{"--data-raw", "a=1"}},
		{name: "url-query", path: "/notes/N1", flags: []string{"--url-query", "u=1", "--data-raw", "d=2"}},
		{name: "data-urlencode", path: "/notes/N1", flags: []string{"--data-urlencode", "a=hello world"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			r.processIn(cwd, "s1")
			command := fmt.Sprintf("ex POST %q -G", tc.path)
			for _, flag := range tc.flags {
				command += fmt.Sprintf(" %q", flag)
			}
			if decision := r.check(cwd, "s1", command); decision != "deny" {
				t.Errorf("larkCheck = %q, want deny: -G moves the confirmed body into an unbound query", decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("-G data write created %d approval cards, want zero", cards)
			}
		})
	}
}

func TestGateNonAuthGetDataBodyScopedRule(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	const body = `{"text":"n"}`
	for _, tc := range []struct {
		name, decision string
		rule           proto.LarkRule
	}{
		{name: "body rule no longer matches", decision: "deny",
			rule: proto.LarkRule{Method: http.MethodPost, Path: "/notes/**", Body: map[string]any{"text": "n"}, Action: "allow"}},
		{name: "non-body rule still allows", decision: "allow",
			rule: proto.LarkRule{Method: http.MethodPost, Path: "/notes/**", Action: "allow"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			gate := exampleGate(r.api.URL)
			gate.Rules = []proto.LarkRule{tc.rule}
			r.n.mu.Lock()
			r.n.editPolicy(func(c *proto.AssistantLark) { c.Gates = []proto.CommandGate{gate} })
			r.n.mu.Unlock()
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			if decision := r.check(cwd, "s1", `ex POST '/notes/N1' '{"text":"n"}' -G`); decision != tc.decision {
				t.Errorf("larkCheck = %q, want %s", decision, tc.decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("rule-allowed -G parse created %d cards, want zero", cards)
			}
			if _, ok := firstLark(gate.Rules, larkCall{Method: http.MethodPost, Path: "/notes/N1", Body: body}); !ok {
				t.Fatal("test rule did not match the parsed body")
			}
			// Byte-level control only: a non-Auth script would send directly with its own token. larkCheck above is what
			// must stop the body-scoped case; this curl proves what the actual request body would have been.
			curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
				"-X", http.MethodPost, "-H", "content-type: application/json", "-H", "Authorization: Bearer test-token",
				"-G", "--data-raw", body, base+"/api/v1/notes/N1")
			out, err := curl.CombinedOutput()
			if err != nil {
				t.Fatalf("curl: %v: %s", err, out)
			}
			if code := strings.TrimSpace(string(out)); code != "200" {
				t.Fatalf("direct byte-control curl = %s, want 200", code)
			}
			got := r.api.requests()
			if len(got) != 1 || got[0].Body != "" || got[0].Query == "" {
				t.Fatalf("direct -G request = %+v, want data in query and an empty body", got)
			}
			actual := larkCall{Method: http.MethodPost, Path: "/notes/N1", Body: got[0].Body}
			_, actualMatches := firstLark(gate.Rules, actual)
			if tc.decision == "deny" && actualMatches {
				t.Errorf("empty actual body still satisfies the body-scoped rule")
			}
			if tc.decision == "allow" && !actualMatches {
				t.Errorf("non-body rule no longer matches the actual empty body")
			}
		})
	}
}

func TestGateAuthGetDataBodyScopedGETRule(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	const body = `{"text":"n"}`
	for _, tc := range []struct {
		name, decision, code string
		rule                 proto.LarkRule
	}{
		{name: "body rule no longer matches", decision: "deny", code: "403",
			rule: proto.LarkRule{Method: http.MethodGet, Path: "/notes/**", Body: map[string]any{"text": "n"}, Action: "allow"}},
		{name: "non-body rule still allows", decision: "allow", code: "200",
			rule: proto.LarkRule{Method: http.MethodGet, Path: "/notes/**", Action: "allow"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			gate := proxiedGate(r.api.URL)
			gate.Rules = []proto.LarkRule{tc.rule}
			r.n.mu.Lock()
			r.n.editPolicy(func(c *proto.AssistantLark) { c.Gates = []proto.CommandGate{gate} })
			r.n.mu.Unlock()
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			if decision := r.check(cwd, "s1", `ex GET '/notes/N1' '{"text":"n"}' -G`); decision != tc.decision {
				t.Errorf("larkCheck = %q, want %s", decision, tc.decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("rule-allowed -G parse created %d cards, want zero", cards)
			}
			curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
				"-X", http.MethodGet, "-H", "content-type: application/json", "-G", "--data-raw", body, base+"/api/v1/notes/N1")
			out, err := curl.CombinedOutput()
			if err != nil {
				t.Fatalf("curl: %v: %s", err, out)
			}
			if code := strings.TrimSpace(string(out)); code != tc.code {
				t.Errorf("proxy GET = %s, want %s", code, tc.code)
			}
			got := r.api.requests()
			if tc.decision == "deny" && len(got) != 0 {
				t.Errorf("empty-body GET reached upstream: %+v", got)
			}
			if tc.decision == "allow" && (len(got) != 1 || got[0].Body != "") {
				t.Errorf("non-body rule GET upstream = %+v, want one empty-body request", got)
			}
		})
	}
}

func TestGateGetDataRuleAllowedWriteStillAllow(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	r := newSpaceRig(t, proto.LarkRule{Method: http.MethodPost, Path: "/notes/**", Action: "allow"})
	cwd := t.TempDir()
	base := r.processIn(cwd, "s1")
	const command = `ex POST '/notes/N1?a=1' -G --data-raw 'b=2'`
	if decision := r.check(cwd, "s1", command); decision != "allow" {
		t.Fatalf("larkCheck = %q, want allow for a rule-allowed write", decision)
	}
	if cards := r.cards(); cards != 0 {
		t.Errorf("rule-allowed -G write created %d cards, want zero", cards)
	}
	curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
		"-X", http.MethodPost, "-G", "--data-raw", "b=2", base+"/api/v1/notes/N1?a=1")
	out, err := curl.CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	if code := strings.TrimSpace(string(out)); code != "200" {
		t.Errorf("rule-allowed -G write returned %s, want 200", code)
	}
	got := r.api.requests()
	if len(got) != 1 || got[0].Query != "a=1&b=2" || got[0].Body != "" {
		t.Errorf("upstream requests = %+v, want the actual -G query and no body", got)
	}
	p := r.n.gates()
	p.mu.Lock()
	grants := len(p.grants.Pending())
	p.mu.Unlock()
	if grants != 0 {
		t.Errorf("rule-allowed -G write created %d grants, want zero", grants)
	}
}

func TestGateGetDataWriteCannotLendGrantToNonGetBody(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	r := newSpaceRig(t)
	cwd := t.TempDir()
	base := r.processIn(cwd, "s1")
	const body = `{"text":"n"}`
	command := `ex POST '/notes/N1' '` + body + `' -G`
	if decision := r.check(cwd, "s1", command); decision != "deny" {
		t.Errorf("larkCheck = %q, want deny for a -G data write", decision)
	}
	// Without -G this is the same method, path, query and JSON body the old parser put on the grant. It must not consume
	// an approval for curl's very different -G request, which has the body in its query and no request body.
	curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
		"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", body, base+"/api/v1/notes/N1")
	out, err := curl.CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	if code := strings.TrimSpace(string(out)); code != "403" {
		t.Errorf("non--get consumer returned %s, want 403", code)
	}
	if got := r.api.requests(); len(got) != 0 {
		t.Errorf("non--get consumer reached upstream: %+v", got)
	}
}

func TestGateConfirmedURLQueryFlagMatching(t *testing.T) {
	requireCurlURLQuery(t)
	const body = `{"text":"n"}`
	queryFile := filepath.Join(t.TempDir(), "query.txt")
	if err := os.WriteFile(queryFile, []byte("a=from file+β\r\nb=two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyQueryFile := filepath.Join(filepath.Dir(queryFile), "empty.txt")
	if err := os.WriteFile(emptyQueryFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fragmentQueryFile := filepath.Join(filepath.Dir(queryFile), "fragment.txt")
	if err := os.WriteFile(fragmentQueryFile, []byte("x#y"), 0o600); err != nil {
		t.Fatal(err)
	}
	withQuery := func(raw string) string {
		if raw == "" {
			return ""
		}
		return "?" + raw
	}
	tests := []struct {
		name                      string
		confirmedPath, sentPath   string
		confirmedFlags, sentFlags []string
		confirmedQuery, sentQuery string
		match                     bool
	}{
		{name: "plain URL-only query", confirmedPath: "b=2&a=1", sentPath: "b=2&a=1", confirmedQuery: "b=2&a=1", sentQuery: "b=2&a=1", match: true},
		{name: "path and multiple flags", confirmedPath: "a=1", confirmedFlags: []string{"b=2", "c=3"}, sentPath: "a=1", sentFlags: []string{"b=2", "c=3"}, confirmedQuery: "a=1&b=2&c=3", sentQuery: "a=1&b=2&c=3", match: true},
		{name: "reordered keys", confirmedPath: "b=2", confirmedFlags: []string{"a=1"}, sentPath: "a=1", sentFlags: []string{"b=2"}, confirmedQuery: "b=2&a=1", sentQuery: "a=1&b=2", match: true},
		{name: "repeated values in order", confirmedPath: "a=1", confirmedFlags: []string{"a=2"}, sentPath: "a=1", sentFlags: []string{"a=2"}, confirmedQuery: "a=1&a=2", sentQuery: "a=1&a=2", match: true},
		{name: "repeated values reversed", confirmedPath: "a=1", confirmedFlags: []string{"a=2"}, sentPath: "a=2", sentFlags: []string{"a=1"}, confirmedQuery: "a=1&a=2", sentQuery: "a=2&a=1"},
		{name: "malformed query matches exactly", confirmedPath: "a=1;b=2", confirmedFlags: []string{"c=3"}, sentPath: "a=1;b=2", sentFlags: []string{"c=3"}, confirmedQuery: "a=1;b=2&c=3", sentQuery: "a=1;b=2&c=3", match: true},
		{name: "malformed query change differs", confirmedPath: "a=1;b=2", confirmedFlags: []string{"c=3"}, sentPath: "a=1;b=2", sentFlags: []string{"c=4"}, confirmedQuery: "a=1;b=2&c=3", sentQuery: "a=1;b=2&c=4"},
		{name: "fragment in query name ends the effective query", confirmedFlags: []string{"a#b=c"}, sentFlags: []string{"a#b=c"}, confirmedQuery: "a", sentQuery: "a", match: true},
		{name: "fragment in query name freezes all later flags", confirmedFlags: []string{"a#b=c", "c=3"}, sentFlags: []string{"a#b=c", "c=3"}, confirmedQuery: "a", sentQuery: "a", match: true},
		{name: "parser-only suffix cannot consume a fragment-frozen grant", confirmedFlags: []string{"a#b=c", "c=3"}, sentPath: "a&c=3", confirmedQuery: "a", sentQuery: "a&c=3"},
		{name: "encoded fragment cannot consume a truncated query grant", confirmedFlags: []string{"a#b=c"}, sentPath: "a%23b=c", confirmedQuery: "a", sentQuery: "a%23b=c"},
		{name: "fragment in query value is escaped before later flags", confirmedFlags: []string{"a=b#c", "c=3"}, sentFlags: []string{"a=b#c", "c=3"}, confirmedQuery: "a=b%23c&c=3", sentQuery: "a=b%23c&c=3", match: true},
		{name: "fragment in file contents is escaped before later flags", confirmedFlags: []string{"@" + fragmentQueryFile, "c=3"}, sentFlags: []string{"@" + fragmentQueryFile, "c=3"}, confirmedQuery: "x%23y&c=3", sentQuery: "x%23y&c=3", match: true},
		{name: "fragment in path query is stripped before appending", confirmedPath: "a=1#ignored", confirmedFlags: []string{"b=2"}, sentPath: "a=1#ignored", sentFlags: []string{"b=2"}, confirmedQuery: "a=1&b=2", sentQuery: "a=1&b=2", match: true},
		{name: "encoded path fragment cannot consume a truncated query grant", confirmedPath: "a=1#ignored", sentPath: "a=1%23ignored", confirmedQuery: "a=1", sentQuery: "a=1%23ignored"},
		{name: "fragment in preencoded query is stripped", confirmedFlags: []string{"+a=1#ignored"}, sentFlags: []string{"+a=1#ignored"}, confirmedQuery: "a=1", sentQuery: "a=1", match: true},
		{name: "preencoded fragment freezes all later flags", confirmedFlags: []string{"+a=1#ignored", "c=3"}, sentFlags: []string{"+a=1#ignored", "c=3"}, confirmedQuery: "a=1", sentQuery: "a=1", match: true},
		{name: "empty preencoded query fragment freezes all later flags", confirmedFlags: []string{"+#frag", "c=3"}, sentFlags: []string{"+#frag", "c=3"}, match: true},
		{name: "parser-only value cannot consume an empty-fragment grant", confirmedFlags: []string{"+#frag", "c=3"}, sentPath: "c=3", sentQuery: "c=3"},
		{name: "parser-only suffix cannot consume a preencoded-fragment grant", confirmedFlags: []string{"+a=1#ignored", "c=3"}, sentPath: "a=1&c=3", confirmedQuery: "a=1", sentQuery: "a=1&c=3"},
		{name: "escaped preencoded fragment does not freeze later flags", confirmedFlags: []string{"+a=1%23ignored", "c=3"}, sentFlags: []string{"+a=1%23ignored", "c=3"}, confirmedQuery: "a=1%23ignored&c=3", sentQuery: "a=1%23ignored&c=3", match: true},
		{name: "encoded preencoded fragment cannot consume a truncated query grant", confirmedFlags: []string{"+a=1#ignored"}, sentPath: "a=1%23ignored", confirmedQuery: "a=1", sentQuery: "a=1%23ignored"},
		{name: "empty file still separates an existing query", confirmedPath: "a=1;b=2", confirmedFlags: []string{"@" + os.DevNull}, sentPath: "a=1;b=2", sentFlags: []string{"@" + os.DevNull}, confirmedQuery: "a=1;b=2&", sentQuery: "a=1;b=2&", match: true},
		{name: "existing trailing separator is not doubled", confirmedPath: "a=1;b=2&", confirmedFlags: []string{"c=3"}, sentPath: "a=1;b=2&", sentFlags: []string{"c=3"}, confirmedQuery: "a=1;b=2&c=3", sentQuery: "a=1;b=2&c=3", match: true},
		{name: "empty parameter still separates an existing query", confirmedPath: "a=1", confirmedFlags: []string{""}, sentPath: "a=1", sentFlags: []string{""}, confirmedQuery: "a=1&", sentQuery: "a=1&", match: true},
		{name: "empty first parameter matches curl's leading separator", confirmedFlags: []string{"", "c=3"}, sentFlags: []string{"", "c=3"}, confirmedQuery: "&c=3", sentQuery: "&c=3", match: true},
		{name: "empty first file matches curl's leading separator", confirmedFlags: []string{"@" + emptyQueryFile, "c=3"}, sentFlags: []string{"@" + emptyQueryFile, "c=3"}, confirmedQuery: "&c=3", sentQuery: "&c=3", match: true},
		{name: "parser-only separator cannot consume a two-empty-parameter grant", confirmedPath: "a=1;b=2", confirmedFlags: []string{"", ""}, sentPath: "a=1;b=2&", confirmedQuery: "a=1;b=2&&", sentQuery: "a=1;b=2&"},
		{name: "parser-only separator cannot consume a two-empty-file grant", confirmedPath: "a=1;b=2", confirmedFlags: []string{"@" + os.DevNull, "@" + os.DevNull}, sentPath: "a=1;b=2&", confirmedQuery: "a=1;b=2&&", sentQuery: "a=1;b=2&"},
		{name: "empty flag after a trailing separator still adds a separator", confirmedPath: "a=1;b=2&", confirmedFlags: []string{"", "c=3"}, sentPath: "a=1;b=2&c=3", confirmedQuery: "a=1;b=2&&c=3", sentQuery: "a=1;b=2&c=3"},
		{name: "two empty first parameters precede a malformed value", confirmedFlags: []string{"", "", "+a=1;b=2"}, sentPath: "a=1;b=2", confirmedQuery: "&&a=1;b=2", sentQuery: "a=1;b=2"},
		{name: "flag plus is escaped and raw plus differs", confirmedFlags: []string{"a=1+2"}, sentPath: "a=1+2", confirmedQuery: "a=1%2b2", sentQuery: "a=1+2"},
		{name: "leading plus is removed and raw leading plus differs", confirmedFlags: []string{"+a=1"}, sentPath: "+a=1", confirmedQuery: "a=1", sentQuery: "+a=1"},
		{name: "space becomes plus", confirmedFlags: []string{"a=hello world"}, sentFlags: []string{"a=hello world"}, confirmedQuery: "a=hello+world", sentQuery: "a=hello+world", match: true},
		{name: "percent is escaped", confirmedFlags: []string{"a=100%"}, sentFlags: []string{"a=100%"}, confirmedQuery: "a=100%25", sentQuery: "a=100%25", match: true},
		{name: "existing escape is not preserved without leading plus", confirmedFlags: []string{"a=%2f"}, sentFlags: []string{"a=%2f"}, confirmedQuery: "a=%252f", sentQuery: "a=%252f", match: true},
		{name: "unicode uses lowercase hex", confirmedFlags: []string{"a=张三"}, sentFlags: []string{"a=张三"}, confirmedQuery: "a=%e5%bc%a0%e4%b8%89", sentQuery: "a=%e5%bc%a0%e4%b8%89", match: true},
		{name: "reserved bytes are escaped", confirmedFlags: []string{"a=x&b=y/z?z:1@2!$'()*,;=[]"}, sentFlags: []string{"a=x&b=y/z?z:1@2!$'()*,;=[]"}, confirmedQuery: "a=x%26b%3dy%2fz%3fz%3a1%402%21%24%27%28%29%2a%2c%3b%3d%5b%5d", sentQuery: "a=x%26b%3dy%2fz%3fz%3a1%402%21%24%27%28%29%2a%2c%3b%3d%5b%5d", match: true},
		{name: "unreserved bytes stay literal", confirmedFlags: []string{"a=AZaz09-_.~"}, sentFlags: []string{"a=AZaz09-_.~"}, confirmedQuery: "a=AZaz09-_.~", sentQuery: "a=AZaz09-_.~", match: true},
		{name: "repeated escaped values keep their order", confirmedPath: "a=0", confirmedFlags: []string{"a=1+2", "a=3 4"}, sentPath: "a=0", sentFlags: []string{"a=1+2", "a=3 4"}, confirmedQuery: "a=0&a=1%2b2&a=3+4", sentQuery: "a=0&a=1%2b2&a=3+4", match: true},
		{name: "leading plus preserves encoded bytes", confirmedFlags: []string{"+a=1+2&b=%2f"}, sentFlags: []string{"+a=1+2&b=%2f"}, confirmedQuery: "a=1+2&b=%2f", sentQuery: "a=1+2&b=%2f", match: true},
		{name: "file contents are encoded as one query argument", confirmedFlags: []string{"@" + queryFile}, sentFlags: []string{"@" + queryFile}, confirmedQuery: "a%3dfrom+file%2b%ce%b2%0d%0ab%3dtwo%0a", sentQuery: "a%3dfrom+file%2b%ce%b2%0d%0ab%3dtwo%0a", match: true},
		{name: "leading plus makes a file name literal", confirmedFlags: []string{"+@" + queryFile}, sentFlags: []string{"+@" + queryFile}, confirmedQuery: "@" + queryFile, sentQuery: "@" + queryFile, match: true},
		{name: "second equals belongs to the escaped value", confirmedFlags: []string{"a=b=c"}, sentFlags: []string{"a=b=c"}, confirmedQuery: "a=b%3dc", sentQuery: "a=b%3dc", match: true},
		{name: "name stays literal while value is escaped", confirmedFlags: []string{"a+b=c+d"}, sentFlags: []string{"a+b=c+d"}, confirmedQuery: "a+b=c%2bd", sentQuery: "a+b=c%2bd", match: true},
		{name: "malformed name keeps exact raw fallback", confirmedFlags: []string{"a%b=c%d"}, sentFlags: []string{"a%b=c%d"}, confirmedQuery: "a%b=c%25d", sentQuery: "a%b=c%25d", match: true},
		{name: "leading equals encodes unnamed content", confirmedFlags: []string{"=a b"}, sentFlags: []string{"=a b"}, confirmedQuery: "a+b", sentQuery: "a+b", match: true},
		{name: "at in a named value is literal", confirmedFlags: []string{"x@y=z"}, sentFlags: []string{"x@y=z"}, confirmedQuery: "x@y=z", sentQuery: "x@y=z", match: true},
		{name: "name at file prefixes encoded contents", confirmedFlags: []string{"name@" + queryFile}, sentFlags: []string{"name@" + queryFile}, confirmedQuery: "name=a%3dfrom+file%2b%ce%b2%0d%0ab%3dtwo%0a", sentQuery: "name=a%3dfrom+file%2b%ce%b2%0d%0ab%3dtwo%0a", match: true},
		{name: "empty file adds no query", confirmedFlags: []string{"@" + emptyQueryFile}, sentFlags: []string{"@" + emptyQueryFile}, match: true},
		{name: "named empty file adds no query", confirmedFlags: []string{"name@" + emptyQueryFile}, sentFlags: []string{"name@" + emptyQueryFile}, match: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			command := fmt.Sprintf("ex POST %q %q", "/notes/N1"+withQuery(tc.confirmedPath), body)
			for _, query := range tc.confirmedFlags {
				command += fmt.Sprintf(" --url-query %q", query)
			}
			if decision := r.check(cwd, "s1", command); decision != "allow" {
				t.Fatalf("larkCheck = %q, want allow", decision)
			}
			card := r.hub.lastCreated(t)
			if tc.confirmedQuery == "" {
				if strings.Contains(card.Summary, "?") {
					t.Errorf("confirmation card shows a query for an empty curl query argument: %q", card.Summary)
				}
			} else if !strings.Contains(card.Summary, "?"+tc.confirmedQuery) {
				t.Errorf("confirmation card does not show the full query %q: %q", tc.confirmedQuery, card.Summary)
			}

			run := func(pathQuery string, queryFlags []string) string {
				args := []string{"-sS", "-o", os.DevNull, "-w", "%{http_code}",
					"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", body}
				for _, query := range queryFlags {
					args = append(args, "--url-query", query)
				}
				args = append(args, base+"/api/v1/notes/N1"+withQuery(pathQuery))
				out, err := exec.Command("curl", args...).CombinedOutput()
				if err != nil {
					t.Fatalf("curl: %v: %s", err, out)
				}
				return strings.TrimSpace(string(out))
			}
			wantCode := "403"
			if tc.match {
				wantCode = "200"
			}
			if code := run(tc.sentPath, tc.sentFlags); code != wantCode {
				t.Errorf("request returned %s, want %s", code, wantCode)
			}
			if !tc.match {
				if got := r.api.requests(); len(got) != 0 {
					t.Errorf("changed query reached upstream: %+v", got)
				}
				if code := run(tc.confirmedPath, tc.confirmedFlags); code != "200" {
					t.Errorf("confirmed query after mismatch returned %s, want 200", code)
				}
			}
			got := r.api.requests()
			if len(got) != 1 {
				t.Fatalf("upstream requests = %+v, want exactly one", got)
			}
			wantQuery := tc.confirmedQuery
			if tc.match {
				wantQuery = tc.sentQuery
			}
			if got[0].Query != wantQuery {
				t.Errorf("upstream query = %q, want original forwarded bytes %q", got[0].Query, wantQuery)
			}
		})
	}
}

func TestGateURLQueryFragmentTwoOutstandingGrants(t *testing.T) {
	requireCurlURLQuery(t)
	r := newSpaceRig(t)
	cwd := t.TempDir()
	base := r.processIn(cwd, "s1")
	const body = `{"text":"n"}`
	if decision := r.check(cwd, "s1", `ex POST '/notes/N1?a' '{"text":"n"}'`); decision != "allow" {
		t.Fatalf("first larkCheck = %q, want allow", decision)
	}
	const fragmentCommand = `ex POST '/notes/N1' '{"text":"n"}' --url-query 'a#b=c' --url-query 'c=3'`
	if decision := r.check(cwd, "s1", fragmentCommand); decision != "allow" {
		t.Fatalf("fragment larkCheck = %q, want allow", decision)
	}
	if card := r.hub.lastCreated(t); !strings.Contains(card.Summary, "?a") || strings.Contains(card.Summary, "&c=3") {
		t.Errorf("fragment confirmation is not the final URL query ?a: %q", card.Summary)
	}
	if code, response := send(t, http.MethodPost, base+"/api/v1/notes/N1?a", body); code != http.StatusOK {
		t.Errorf("first outstanding ?a grant = %d %s, want 200", code, response)
	}
	curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
		"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", body,
		"--url-query", "a#b=c", "--url-query", "c=3", base+"/api/v1/notes/N1")
	out, err := curl.CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	if code := strings.TrimSpace(string(out)); code != "200" {
		t.Errorf("real fragment command returned %s, want the second outstanding ?a grant", code)
	}
	got := r.api.requests()
	if len(got) != 2 {
		t.Errorf("upstream requests = %+v, want two ?a requests", got)
	}
	for _, request := range got {
		if request.Query != "a" || request.Auth != "Bearer test-token" {
			t.Errorf("upstream request = %+v, want ?a with gate credential", request)
		}
	}
	p := r.n.gates()
	p.mu.Lock()
	remaining := len(p.grants.Pending())
	p.mu.Unlock()
	if remaining != 0 {
		t.Errorf("two ?a requests left %d grants, want both consumed", remaining)
	}
}

func TestGateURLQueryEmptyFragmentTwoOutstandingGrants(t *testing.T) {
	requireCurlURLQuery(t)
	r := newSpaceRig(t)
	cwd := t.TempDir()
	base := r.processIn(cwd, "s1")
	const body = `{"text":"n"}`
	if decision := r.check(cwd, "s1", `ex POST '/notes/N1' '{"text":"n"}'`); decision != "allow" {
		t.Fatalf("first larkCheck = %q, want allow", decision)
	}
	const fragmentCommand = `ex POST '/notes/N1' '{"text":"n"}' --url-query '+#frag' --url-query 'c=3'`
	if decision := r.check(cwd, "s1", fragmentCommand); decision != "allow" {
		t.Fatalf("fragment larkCheck = %q, want allow", decision)
	}
	if card := r.hub.lastCreated(t); strings.Contains(card.Summary, "?") {
		t.Errorf("empty-fragment confirmation shows a query: %q", card.Summary)
	}
	if code, response := send(t, http.MethodPost, base+"/api/v1/notes/N1?c=3", body); code != http.StatusForbidden {
		t.Errorf("parser-only c=3 consumer = %d %s, want 403", code, response)
	}
	if code, response := send(t, http.MethodPost, base+"/api/v1/notes/N1", body); code != http.StatusOK {
		t.Errorf("first empty-query grant = %d %s, want 200", code, response)
	}
	curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
		"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", body,
		"--url-query", "+#frag", "--url-query", "c=3", base+"/api/v1/notes/N1")
	out, err := curl.CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	if code := strings.TrimSpace(string(out)); code != "200" {
		t.Errorf("real empty-fragment command returned %s, want the second empty-query grant", code)
	}
	got := r.api.requests()
	if len(got) != 2 || got[0].Query != "" || got[1].Query != "" {
		t.Errorf("upstream requests = %+v, want exactly two empty-query requests", got)
	}
	p := r.n.gates()
	p.mu.Lock()
	remaining := len(p.grants.Pending())
	p.mu.Unlock()
	if remaining != 0 {
		t.Errorf("two empty-query requests left %d grants, want both consumed", remaining)
	}
}

func TestGateURLQueryVariableReferencesCannotBeConfirmed(t *testing.T) {
	for _, tc := range []struct{ name, quoted string }{
		{name: "double quoted", quoted: `"a=$value"`},
		{name: "single quoted", quoted: `'a=$value'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			// Shell quote information is gone when parseGateCall sees the argument. Even a previously known value cannot
			// make expansion safe: the single-quoted form must remain literal while the double-quoted form would expand.
			command := `value=expanded; ex POST '/notes/N1' '{"text":"n"}' --url-query ` + tc.quoted
			if decision := r.check(cwd, "s1", command); decision != "deny" {
				t.Errorf("larkCheck = %q, want deny for either quoting of a variable reference", decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("variable reference created %d cards, want zero", cards)
			}
			p := r.n.gates()
			p.mu.Lock()
			grants := len(p.grants.Pending())
			p.mu.Unlock()
			if grants != 0 {
				t.Errorf("variable reference created %d grants, want zero", grants)
			}
		})
	}
}

func TestGateCallBindsTheActualAgentAPIAccount(t *testing.T) {
	g := proxiedGate("http://example.invalid")
	g.PathPrefix = "/agent/v1"
	for _, tc := range []struct {
		name    string
		env     []string
		args    []string
		account string
	}{
		{name: "query", args: []string{"POST", "/messages?ol_account=2", `{}`}, account: "2"},
		{name: "environment", env: []string{"EXAMPLE_ACCOUNT=2"}, args: []string{"POST", "/messages?ol_account=3", `{}`}, account: "2"},
		{name: "header first", env: []string{"EXAMPLE_ACCOUNT=2"}, args: []string{"POST", "/messages?ol_account=4", `{}`, "-H", "x-example-account: 3"}, account: "3"},
		{name: "primary", env: []string{"EXAMPLE_ACCOUNT=1"}, args: []string{"POST", "/messages", `{}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, deny, ok := parseGateCall(g, tc.args, nil, tc.env, t.TempDir(), nil)
			if !ok || deny != "" || call.Account != tc.account {
				t.Fatalf("parseGateCall = %+v, ok=%v deny=%q, want account %q", call, ok, deny, tc.account)
			}
		})
	}
}

func TestGateURLQueryLiteralDollarNeedsNoExpansion(t *testing.T) {
	c, deny, ok := parseGateCall(proxiedGate("http://example.invalid"),
		[]string{"POST", "/notes/N1", `{"text":"n"}`, "--url-query", "a=cost$"}, nil, nil, t.TempDir(), nil)
	if !ok || deny != "" {
		t.Fatalf("parseGateCall = ok %v, deny %q", ok, deny)
	}
	if c.QueryUnknown || c.Query != "a=cost%24" {
		t.Errorf("parseGateCall query = %q, unknown %v; want literal dollar a=cost%%24", c.Query, c.QueryUnknown)
	}
}

func TestGateURLQueryPreencodedLiteralVariableBytes(t *testing.T) {
	requireCurlURLQuery(t)
	r := newSpaceRig(t)
	cwd := t.TempDir()
	base := r.processIn(cwd, "s1")
	// With no shell reference in the command, leading + preserves the percent-encoded dollar as literal query bytes.
	const command = `ex POST '/notes/N1' '{"text":"n"}' --url-query '+a=%24value'`
	if decision := r.check(cwd, "s1", command); decision != "allow" {
		t.Fatalf("larkCheck = %q, want allow for literal preencoded bytes", decision)
	}
	curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
		"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", `{"text":"n"}`,
		"--url-query", "+a=%24value", base+"/api/v1/notes/N1")
	out, err := curl.CombinedOutput()
	if err != nil {
		t.Fatalf("curl: %v: %s", err, out)
	}
	if code := strings.TrimSpace(string(out)); code != "200" {
		t.Errorf("preencoded literal query returned %s, want 200", code)
	}
	if got := r.api.requests(); len(got) != 1 || got[0].Query != "a=%24value" {
		t.Errorf("upstream requests = %+v, want literal a=%%24value", got)
	}
}

func TestGateURLQueryUnknownConfirmedAndAllowedGET(t *testing.T) {
	requireCurlURLQuery(t)
	queries := []struct {
		name, suffix, stdin, query string
		args                       []string
	}{
		{name: "-G data", suffix: ` -G --data-raw 'a=1'`, args: []string{"-G", "--data-raw", "a=1"}, query: "a=1"},
		{name: "unknown expansion", suffix: ` --url-query "a=$missing"`, args: []string{"--url-query", "a="}, query: "a="},
		{name: "stdin", suffix: ` --url-query '@-'`, args: []string{"--url-query", "@-"}, stdin: "a=1", query: "a%3d1"},
	}
	routes := []struct {
		name, path, decision, code string
	}{
		{name: "confirmed GET", path: "/links/open", decision: "deny", code: "403"},
		{name: "rule-allowed GET", path: "/me", decision: "allow", code: "200"},
	}
	for _, query := range queries {
		for _, route := range routes {
			t.Run(query.name+"/"+route.name, func(t *testing.T) {
				r := newSpaceRig(t)
				cwd := t.TempDir()
				base := r.processIn(cwd, "s1")
				command := fmt.Sprintf("ex GET %q%s", route.path, query.suffix)
				if decision := r.check(cwd, "s1", command); decision != route.decision {
					t.Errorf("larkCheck = %q, want %s", decision, route.decision)
				}
				if cards := r.cards(); cards != 0 {
					t.Errorf("unknown query created %d cards, want zero", cards)
				}
				args := []string{"-sS", "-o", os.DevNull, "-w", "%{http_code}", "-X", http.MethodGet}
				args = append(args, query.args...)
				args = append(args, base+"/api/v1"+route.path)
				curl := exec.Command("curl", args...)
				curl.Stdin = strings.NewReader(query.stdin)
				out, err := curl.CombinedOutput()
				if err != nil {
					t.Fatalf("curl: %v: %s", err, out)
				}
				if code := strings.TrimSpace(string(out)); code != route.code {
					t.Errorf("GET returned %s, want %s", code, route.code)
				}
				got := r.api.requests()
				if route.decision == "deny" {
					if len(got) != 0 {
						t.Errorf("unconfirmed GET reached upstream: %+v", got)
					}
				} else if len(got) != 1 || got[0].Query != query.query {
					t.Errorf("allowed GET upstream = %+v, want query %q", got, query.query)
				}
				p := r.n.gates()
				p.mu.Lock()
				grants := len(p.grants.Pending())
				p.mu.Unlock()
				if grants != 0 {
					t.Errorf("unknown query left %d grants, want zero", grants)
				}
			})
		}
	}
}

func TestGateNonAuthUnknownQueryNeedsConfirmation(t *testing.T) {
	commands := []struct{ name, command string }{
		{name: "-G data", command: `ex POST '/notes/N1' -G --data-raw 'a=1'`},
		{name: "unknown expansion", command: `ex POST '/notes/N1' '{"text":"n"}' --url-query "a=$missing"`},
		{name: "stdin", command: `ex POST '/notes/N1' '{"text":"n"}' --url-query '@-'`},
	}
	for _, tc := range commands {
		for _, ruleAllowed := range []bool{false, true} {
			name := tc.name + "/confirmation required"
			if ruleAllowed {
				name = tc.name + "/rule allowed"
			}
			t.Run(name, func(t *testing.T) {
				r := newSpaceRig(t)
				var rules []proto.LarkRule
				if ruleAllowed {
					rules = []proto.LarkRule{{Method: http.MethodPost, Path: "/notes/**", Action: "allow"}}
				}
				// A non-Auth gate's script owns the token and talks to the API directly: larkCheck is the only backstop.
				r.n.mu.Lock()
				r.n.editPolicy(func(c *proto.AssistantLark) { c.Gates = []proto.CommandGate{exampleGate(r.api.URL, rules...)} })
				r.n.mu.Unlock()
				cwd := t.TempDir()
				want := "deny"
				if ruleAllowed {
					want = "allow"
				}
				if decision := r.check(cwd, "s1", tc.command); decision != want {
					t.Errorf("larkCheck = %q, want %s for a non-Auth direct command", decision, want)
				}
				if cards := r.cards(); cards != 0 {
					t.Errorf("non-Auth unknown query created %d cards, want zero", cards)
				}
				if got := r.api.requests(); len(got) != 0 {
					t.Errorf("test unexpectedly executed a direct command: %+v", got)
				}
			})
		}
	}
}

func TestGateURLQueryUnresolvedExpansionCannotBeConfirmed(t *testing.T) {
	for _, query := range []string{"a=$missing", "a=$(printf expanded)", "a=`printf expanded`", "a=$1", "a=$@", "a=$?", "a=${value:-default}"} {
		t.Run(query, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			command := fmt.Sprintf(`ex POST '/notes/N1' '{"text":"n"}' --url-query %q`, query)
			if decision := r.check(cwd, "s1", command); decision != "deny" {
				t.Errorf("larkCheck = %q, want deny for an execution-time query expansion", decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("unresolved expansion created %d cards, want zero", cards)
			}
			if query == "a=$missing" {
				// The old parser granted the literal percent-encoded dollar. That request is not what a shell executes.
				if code, response := send(t, http.MethodPost, base+"/api/v1/notes/N1?a=%24missing", `{"text":"n"}`); code != http.StatusForbidden {
					t.Errorf("parser-only unresolved-variable query = %d %s, want 403", code, response)
				}
			}
			if got := r.api.requests(); len(got) != 0 {
				t.Errorf("unresolved-variable consumer reached upstream: %+v", got)
			}
			p := r.n.gates()
			p.mu.Lock()
			grants := len(p.grants.Pending())
			p.mu.Unlock()
			if grants != 0 {
				t.Errorf("unresolved expansion created %d grants, want zero", grants)
			}
		})
	}
}

func TestGateURLQueryUnresolvedExpansionRulesStillAllow(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			var rules []proto.LarkRule
			if method == http.MethodPost {
				rules = []proto.LarkRule{{Method: http.MethodPost, Path: "/notes/**", Action: "allow"}}
			}
			r := newSpaceRig(t, rules...)
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			command := fmt.Sprintf(`ex %s '/notes/N1'`, method)
			body := ""
			if method == http.MethodPost {
				command += ` '{"text":"n"}'`
				body = `{"text":"n"}`
			}
			command += ` --url-query "a=$missing"`
			if decision := r.check(cwd, "s1", command); decision != "allow" {
				t.Fatalf("larkCheck = %q, want allow for a call that needs no grant", decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("unresolved expansion without a grant created %d cards", cards)
			}
			// An unset shell variable expands to an empty value before curl sees a=.
			if code, response := send(t, method, base+"/api/v1/notes/N1?a=", body); code != http.StatusOK {
				t.Errorf("actual expanded %s = %d %s, want 200", method, code, response)
			}
			if got := r.api.requests(); len(got) != 1 || got[0].Query != "a=" {
				t.Errorf("upstream requests = %+v, want actual expanded a=", got)
			}
			p := r.n.gates()
			p.mu.Lock()
			grants := len(p.grants.Pending())
			p.mu.Unlock()
			if grants != 0 {
				t.Errorf("call without a grant created %d grants", grants)
			}
		})
	}
}

func TestGateURLQueryRelativeFile(t *testing.T) {
	requireCurlURLQuery(t)
	const body = `{"text":"n"}`
	for _, tc := range []struct{ name, flag, query string }{
		{name: "unnamed", flag: "@query.txt", query: "a%3drelative%2b%ce%b2%0a"},
		{name: "named", flag: "name@query.txt", query: "name=a%3drelative%2b%ce%b2%0a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			if err := os.WriteFile(filepath.Join(cwd, "query.txt"), []byte("a=relative+β\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			base := r.processIn(cwd, "s1")
			command := fmt.Sprintf(`ex POST '/notes/N1' '{"text":"n"}' --url-query %q`, tc.flag)
			if decision := r.check(cwd, "s1", command); decision != "allow" {
				t.Fatalf("larkCheck = %q, want allow", decision)
			}
			if card := r.hub.lastCreated(t); !strings.Contains(card.Summary, "?"+tc.query) {
				t.Errorf("confirmation card does not show the file's encoded query %q: %q", tc.query, card.Summary)
			}
			curl := exec.Command("curl", "-sS", "-o", os.DevNull, "-w", "%{http_code}",
				"-X", http.MethodPost, "-H", "content-type: application/json", "--data-raw", body,
				"--url-query", tc.flag, base+"/api/v1/notes/N1")
			curl.Dir = cwd
			out, err := curl.CombinedOutput()
			if err != nil {
				t.Fatalf("curl: %v: %s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != "200" {
				t.Errorf("confirmed relative-file query returned %s, want 200", got)
			}
			if got := r.api.requests(); len(got) != 1 || got[0].Query != tc.query {
				t.Errorf("upstream requests = %+v, want the confirmed file query once", got)
			}
		})
	}
}

func TestGateURLQueryStdinRulesStillAllow(t *testing.T) {
	requireCurlURLQuery(t)
	for _, tc := range []struct {
		name, method, path, flag, query string
		rules                           []proto.LarkRule
	}{
		{name: "read", method: http.MethodGet, path: "/me", flag: "@-", query: "a%3dstdin%2bx%0a"},
		{name: "named read", method: http.MethodGet, path: "/me", flag: "name@-", query: "name=a%3dstdin%2bx%0a"},
		{name: "rule-allowed write", method: http.MethodPost, path: "/notes/N1", flag: "@-", query: "a%3dstdin%2bx%0a",
			rules: []proto.LarkRule{{Method: http.MethodPost, Path: "/notes/**", Action: "allow"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpaceRig(t, tc.rules...)
			cwd := t.TempDir()
			base := r.processIn(cwd, "s1")
			command := fmt.Sprintf("ex %s %q", tc.method, tc.path)
			if tc.method == http.MethodPost {
				command += ` '{"text":"n"}'`
			}
			command += fmt.Sprintf(" --url-query %q", tc.flag)
			if decision := r.check(cwd, "s1", command); decision != "allow" {
				t.Fatalf("larkCheck = %q, want allow for a call that needs no query-bound grant", decision)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("rule-allowed stdin query created %d cards, want zero", cards)
			}
			args := []string{"-sS", "-o", os.DevNull, "-w", "%{http_code}", "-X", tc.method}
			if tc.method == http.MethodPost {
				args = append(args, "-H", "content-type: application/json", "--data-raw", `{"text":"n"}`)
			}
			args = append(args, "--url-query", tc.flag, base+"/api/v1"+tc.path)
			curl := exec.Command("curl", args...)
			curl.Stdin = strings.NewReader("a=stdin+x\n")
			out, err := curl.CombinedOutput()
			if err != nil {
				t.Fatalf("curl: %v: %s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != "200" {
				t.Errorf("rule-allowed stdin query returned %s, want 200", got)
			}
			if got := r.api.requests(); len(got) != 1 || got[0].Query != tc.query {
				t.Errorf("upstream requests = %+v, want the actual stdin query once", got)
			}
			p := r.n.gates()
			p.mu.Lock()
			grants := len(p.grants.Pending())
			p.mu.Unlock()
			if grants != 0 {
				t.Errorf("rule-allowed stdin query created %d grants, want zero", grants)
			}
		})
	}
}

func TestGateURLQueryStdinCannotBeConfirmed(t *testing.T) {
	for _, query := range []string{"@-", "name@-"} {
		t.Run(query, func(t *testing.T) {
			r := newSpaceRig(t)
			cwd := t.TempDir()
			r.processIn(cwd, "s1")
			command := fmt.Sprintf(`ex POST '/notes/N1' '{"text":"n"}' --url-query %q`, query)
			if decision := r.check(cwd, "s1", command); decision != "deny" {
				t.Errorf("larkCheck = %q, want deny: curl reads %s from stdin, which the approval cannot see", decision, query)
			}
			if cards := r.cards(); cards != 0 {
				t.Errorf("stdin query created %d approval cards, want zero", cards)
			}
			p := r.n.gates()
			p.mu.Lock()
			grants := len(p.grants.Pending())
			p.mu.Unlock()
			if grants != 0 {
				t.Errorf("stdin query created %d grants, want zero", grants)
			}
		})
	}
}

func TestGateProxyCannotSpendApprovalAfterRevalidation(t *testing.T) {
	api := newFakeAPI(t)
	n, _ := gateNode(t, api.URL)
	p := n.gates()
	base, release, err := p.open("ex", "s")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cfg := n.policyConfig()
	c := larkCall{Method: "POST", Path: "/conversations/F1/messages", Body: `{"text":"hi"}`}
	p.grant("ex", "s", c, proto.LarkLetThrough{Kind: proto.LarkThroughCard})
	if code, _ := send(t, c.Method, base+c.Path, c.Body); code != http.StatusForbidden || len(api.requests()) != 0 || len(p.grants.Pending()) != 1 {
		t.Fatalf("different API prefix spent the grant: status %d", code)
	}
	n.policy.Invalidate()
	n.setPolicy(cfg, time.Now())
	if code, _ := send(t, c.Method, base+"/api/v1"+c.Path, c.Body); code != http.StatusForbidden || len(api.requests()) != 0 {
		t.Fatalf("revalidated policy forwarded stale approval: status %d", code)
	}
}

func gateNode(t *testing.T, api string, user ...proto.LarkRule) (*Node, string) {
	t.Helper()
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n := &Node{dir: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api, user...)}}, time.Now())
	t.Cleanup(func() { n.gates().close() })
	cwd := t.TempDir()
	skill := filepath.Join(cwd, ".claude", "skills", "example", "scripts")
	_ = os.MkdirAll(skill, 0o755)
	_ = os.WriteFile(filepath.Join(skill, "ex.sh"), []byte("#!/bin/bash\n"), 0o755)
	return n, cwd
}

// ledgerHub is the manager as the gate proxy meets it: it takes lark.sent and keeps what it was told.
type ledgerHub struct {
	mu   sync.Mutex
	got  []proto.LarkSent
	hold chan struct{} // when set, a report waits for it to close before it is answered
	fail bool          // the manager answers with an error
}

// reportList waits for at least want reports and then a moment more, so one too many shows; they come in the order the
// manager took them, which is not the order of the writes.
func (h *ledgerHub) reportList(t *testing.T, want int) []proto.LarkSent {
	t.Helper()
	waitFor(t, "reports to the manager", func() bool { // catchup_test.go: on every platform, unlike fullWait (#5924)
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.got) >= want
	})
	time.Sleep(100 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.got) != want {
		t.Fatalf("%d reports, want %d: %+v", len(h.got), want, h.got)
	}
	return append([]proto.LarkSent(nil), h.got...)
}

// reportsNow is the reports taken so far, without waiting for more.
func (h *ledgerHub) reportsNow() []proto.LarkSent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.LarkSent(nil), h.got...)
}

// reports is reportList by path (the last report of a path stands for it).
func (h *ledgerHub) reports(t *testing.T, want int) map[string]proto.LarkSent {
	t.Helper()
	out := map[string]proto.LarkSent{}
	for _, s := range h.reportList(t, want) {
		out[s.Path] = s
	}
	return out
}
