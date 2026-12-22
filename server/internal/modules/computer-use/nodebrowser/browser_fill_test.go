package nodebrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The values filled in these tests: no tool result may carry them, nor the script the assistant's code runs in.
const (
	fillTestUser     = "synthetic-user@example.com"
	fillTestPassword = "synthetic-password-7c41e2a9"
	// RFC 6238's SHA-1 secret ("12345678901234567890"), as 1Password keeps a one-time password field.
	fillTestOTP = "otpauth://totp/Example:me@example.com?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Example"
	fillRefUser = "op://Personal/Example Login/username"
	fillRefPass = "op://Personal/Example Login/password"
	fillRefOTP  = "op://Personal/Example Login/one-time password"
	fillSite    = "https://login.example.com"
)

func TestCurrentCodeFollowsRFC6238(t *testing.T) {
	at := func(unix int64) time.Time { return time.Unix(unix, 0) }
	// RFC 6238 appendix B, 8 digits, for SHA-1, SHA-256 and SHA-512 (their secrets are the ASCII seeds, base32 here).
	for _, c := range []struct {
		value string
		when  int64
		want  string
	}{
		{"otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&digits=8", 59, "94287082"},
		{"otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&digits=8", 1111111109, "07081804"},
		{"otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZA&digits=8&algorithm=SHA256", 59, "46119246"},
		{"otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQGEZDGNA&digits=8&algorithm=SHA512", 59, "90693936"},
		{"otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", 59, "287082"}, // 6 digits by default
		{"gezd gnbv gy3t qojq gezd gnbv gy3t qojq", 59, "287082"},                  // a bare secret, as some items keep it
		{"123456", 59, "123456"}, // a code the provider computed (?attribute=otp)
	} {
		got, err := currentCode([]byte(c.value), at(c.when))
		if err != nil || got != c.want {
			t.Errorf("currentCode(%q, %d) = %q, %v; want %q", c.value, c.when, got, err, c.want)
		}
	}
	for _, bad := range []string{"hunter2", "otpauth://hotp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&counter=1",
		"otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&algorithm=MD5", "otpauth://totp/x?secret=GEZD", "12345"} {
		if code, err := currentCode([]byte(bad), at(59)); !errors.Is(err, errNotOTP) {
			t.Errorf("currentCode(%q) = %q, %v; want errNotOTP", bad, code, err)
		}
	}
}

// fakeEgo is ego for one test: the fake in testdata over a state file of pages, with p1 on the site's sign-in page.
type fakeEgo struct {
	t                    *testing.T
	state, scripts, logf string
}

func newFakeEgo(t *testing.T, p1 string) *fakeEgo {
	t.Helper()
	withDarwinBrowser(t)
	nodeBin, err := osexec.LookPath("node")
	if err != nil {
		t.Skip("node is needed for the fake ego")
	}
	harness, err := filepath.Abs(filepath.Join("testdata", "browser_fill_ego.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "ego-browser")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec '"+nodeBin+"' '"+harness+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := egoHome
	egoHome = func() string { return home }
	t.Cleanup(func() { egoHome = old })
	f := &fakeEgo{t: t, state: filepath.Join(home, "state.json"), scripts: filepath.Join(home, "scripts"), logf: filepath.Join(home, "log")}
	t.Setenv("PERSONA_FAKE_EGO_STATE", f.state)
	t.Setenv("PERSONA_FAKE_EGO_SCRIPTS", f.scripts)
	t.Setenv("PERSONA_FAKE_EGO_LOG", f.logf)
	login := []map[string]any{
		{"id": "user", "name": "user", "type": "email"},
		{"id": "pw", "name": "pw", "type": "password"},
		{"id": "otp", "name": "otp", "type": "text"},
		{"id": "q", "name": "q", "type": "search"},
		{"id": "show", "tag": "BUTTON", "reveal": "pw"},
		{"id": "go", "tag": "BUTTON", "navigate": fillSite + "/home"},
		{"tag": "IFRAME", "id": "widget", "origin": "https://widget.example", "src": "https://widget.example/sign-in", "fields": []map[string]any{{"id": "wpw", "name": "wpw", "type": "password"}}},
		// A sign-in form served from another host of the site (browser_fill_frame_test.go), and a frame of another
		// site, which runs in a renderer of its own.
		{"tag": "IFRAME", "id": "signin", "origin": fillFrameSite, "fields": []map[string]any{
			{"id": "fuser", "name": "fuser", "type": "email"}, {"id": "fpw", "name": "fpw", "type": "password"},
			{"id": "fq", "name": "fq", "type": "search"}}},
		{"tag": "IFRAME", "id": "remote", "origin": "https://login.example.org", "oopif": true, "fields": []map[string]any{
			{"id": "rpw", "name": "rpw", "type": "password"}}},
	}
	sites := map[string]any{
		fillSite + "/":               map[string]any{"title": "Sign in", "fields": login},
		fillSite + "/home":           map[string]any{"title": "Home", "fields": []map[string]any{}},
		"https://login.example.net/": map[string]any{"title": "Sign in", "fields": login},
	}
	start := sites[p1].(map[string]any)
	f.write(map[string]any{"sites": sites, "refs": map[string]any{}, "nextRef": 1,
		"pages": map[string]any{"p1": map[string]any{"url": p1, "title": start["title"], "fields": start["fields"]}}})
	return f
}

func (f *fakeEgo) write(state map[string]any) {
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(f.state, raw, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeEgo) read() map[string]any {
	raw, err := os.ReadFile(f.state)
	if err != nil {
		f.t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		f.t.Fatal(err)
	}
	return s
}

// value is what field id of page p1 holds now.
func (f *fakeEgo) value(id string) string {
	for _, raw := range f.read()["pages"].(map[string]any)["p1"].(map[string]any)["fields"].([]any) {
		if fl := raw.(map[string]any); fl["id"] == id {
			v, _ := fl["value"].(string)
			return v
		}
	}
	return ""
}

// assistantScripts are the scripts the fake ran with the assistant's code in them (the wrapped call).
func (f *fakeEgo) assistantScripts() []string {
	entries, _ := os.ReadDir(f.scripts)
	var out []string
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(f.scripts, e.Name()))
		if strings.Contains(string(raw), "__personaRun") {
			out = append(out, string(raw))
		}
	}
	return out
}

func fillItems() []proto.BrowserSecretItem {
	return []proto.BrowserSecretItem{{Ref: fillRefUser, Kind: proto.SecretKindText}, {Ref: fillRefPass, Kind: proto.SecretKindConcealed},
		{Ref: fillRefOTP, Kind: proto.SecretKindOTP}}
}

func callWithFills(t *testing.T, tickets *fakeFillTickets, script string) (*proto.ComputerResult, map[string]any, error) {
	t.Helper()
	staged := stageFillForTest(t, tickets, fillTestUser, fillTestPassword, fillTestOTP)
	return callBrowser(t, map[string]any{"session": "persona-fill", "script": script, "screenshot": true,
		"secrets": proto.BrowserSecretFill{Ticket: staged.Ticket, Site: fillSite, Items: fillItems()}})
}

func callBrowser(t *testing.T, params map[string]any) (*proto.ComputerResult, map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	res, err := browserCall(context.Background(), raw)
	if err != nil {
		return nil, nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("output %s: %v", res.Output, err)
	}
	return res, out, nil
}

// noValues fails when text holds a filled value or the code of this moment.
func noValues(t *testing.T, what, text string) {
	t.Helper()
	code, _ := currentCode([]byte(fillTestOTP), time.Now())
	for _, v := range []string{fillTestUser, fillTestPassword, "GEZDGNBVGY3TQOJQ", code} {
		if strings.Contains(text, v) {
			t.Fatalf("%s holds a filled value (%q):\n%s", what, v, text)
		}
	}
}

func TestBrowserFillFillsFromTheNodeAndHidesTheValues(t *testing.T) {
	ego := newFakeEgo(t, fillSite+"/")
	tickets := installFillTestSeam(t)
	res, out, err := callWithFills(t, tickets, `
await page.fill("#user", {secret: "op://Personal/Example Login/username"});
await page.fill("#pw", {secret: "op://Personal/Example Login/password"});
await page.fill("#otp", {secret: "op://Personal/Example Login/one-time password", otp: true});
const blocked = [];
for (const f of [() => page.evaluate(() => document.querySelector("#pw").value), () => page.cdp("Runtime.evaluate", {}),
  () => page.screenshot({path: "/tmp/x.png"}), () => page.waitForFunction(() => true), () => task.cdp("Target.getTargets"),
  () => page.keyboard.press("Meta+C"), () => page.press("ControlOrMeta+a"), () => page.keyboard.paste("x"), () => page.fetch("https://x.example"),
  () => task.page("p1").evaluate(() => 1), async () => (await task.pages())[0].evaluate(() => 1),
  async () => (await taskSpace("persona-fill")).page("p1").evaluate(() => 1)]) {
  try { await f(); blocked.push("open"); } catch (e) { blocked.push(e.code || e.message); }
}
const values = await (async () => { const s = await page.snapshot(); console.log(s); return s; })();
await page.click("#show");
return { blocked, snapshot: values, after: await page.snapshot() };`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	noValues(t, "the call's result", string(raw))
	if out["secret_fills"] != float64(3) || out["secret_fields_cleared"] != float64(3) || out["secret_clear_error"] != nil {
		t.Fatalf("fills = %v, cleared = %v, error = %v; result %s", out["secret_fills"], out["secret_fields_cleared"], out["secret_clear_error"], raw)
	}
	value := out["value"].(map[string]any)
	for i, b := range value["blocked"].([]any) {
		if b != "browser_secret_mode" {
			t.Errorf("restricted call %d answered %v", i, b)
		}
	}
	if !strings.Contains(value["snapshot"].(string), "***") || !strings.Contains(out["console"].(string), "***") {
		t.Fatalf("the snapshot did not show the hidden text field:\n%s", raw)
	}
	if res.Image == nil {
		t.Fatal("no screenshot came back")
	}
	for _, id := range []string{"user", "pw", "otp"} {
		if v := ego.value(id); v != "" {
			t.Fatalf("field %s still holds %q after the call", id, v)
		}
	}
	// The values went in from the node's own processes, never through the one that ran the assistant's code.
	scripts := ego.assistantScripts()
	if len(scripts) != 1 {
		t.Fatalf("%d assistant scripts", len(scripts))
	}
	noValues(t, "the assistant's script", scripts[0])
	logRaw, _ := os.ReadFile(ego.logf)
	if strings.Count(string(logRaw), `"fill":"p1"`) != 3 {
		t.Fatalf("fills seen by the fake: %s", logRaw)
	}
	// Outside frames the node never uses the debugging protocol, which makes ego forget the page's snapshot refs.
	if used := ego.cdpBy(); len(used) != 0 {
		t.Fatalf("a fill outside frames used %v", used)
	}
	// A later look in the conversation is scrubbed too.
	state := ego.read()
	fields := state["pages"].(map[string]any)["p1"].(map[string]any)["fields"].([]any)
	fields[0].(map[string]any)["value"] = fillTestUser // the page echoes the user name somewhere
	ego.write(state)
	_, look, err := callBrowser(t, map[string]any{"session": "persona-fill", "look": true})
	if err != nil {
		t.Fatal(err)
	}
	lookRaw, _ := json.Marshal(look)
	noValues(t, "a later look", string(lookRaw))
}

func TestBrowserFillRefusesTheWrongSiteFieldOrReference(t *testing.T) {
	for _, c := range []struct {
		name, p1, script, code string
	}{
		{"another site", "https://login.example.net/", `await page.fill("#pw", {secret: "op://Personal/Example Login/password"});`, "site"},
		{"not a password field", fillSite + "/", `await page.fill("#q", {secret: "op://Personal/Example Login/password"});`, "type"},
		{"a user name into a password field", fillSite + "/", `await page.fill("#pw", {secret: "op://Personal/Example Login/username"});`, "type"},
		{"a frame of another site", fillSite + "/", `await page.fill("#wpw", {secret: "op://Personal/Example Login/password"});`, "frame of another origin (https://widget.example)"},
		{"focus on a button", fillSite + "/", `await page.fill("#show", {secret: "op://Personal/Example Login/password"});`, "focus was on a <BUTTON>, not an <input>"},
		{"a reference not approved", fillSite + "/", `const r = "op://Personal/Other/password"; await page.fill("#pw", {secret: r});`, "string literal"},
		{"a reference built at run time", fillSite + "/", `await page.fill("#pw", {secret: "op://Personal/Example Login/" + "password "});`, "string literal"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ego := newFakeEgo(t, c.p1)
			tickets := installFillTestSeam(t)
			_, out, err := callWithFills(t, tickets, c.script+"\nreturn 'should not get here';")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(out)
			noValues(t, "the result", string(raw))
			if msg, _ := out["error"].(string); !strings.Contains(msg+" "+anyString(out["code"]), c.code) {
				t.Fatalf("result %s; want an error with %q", raw, c.code)
			}
			t.Logf("%s: %v (code %v)", c.name, out["error"], out["code"])
			if out["secret_fills"] != float64(0) {
				t.Fatalf("filled: %s", raw)
			}
			for _, id := range []string{"pw", "q", "user"} {
				if ego.value(id) != "" {
					t.Fatalf("field %s holds a value", id)
				}
			}
		})
	}
}

func anyString(v any) string { s, _ := v.(string); return s }

// A field in an open shadow root: focus shows on its host in the document, and the fill and the clearing find the
// field inside.
func TestBrowserFillReachesAFieldInAnOpenShadowRoot(t *testing.T) {
	ego := newFakeEgo(t, fillSite+"/")
	tickets := installFillTestSeam(t)
	state := ego.read()
	p1 := state["pages"].(map[string]any)["p1"].(map[string]any)
	p1["fields"] = append(p1["fields"].([]any), map[string]any{"id": "signin", "tag": "SIGN-IN",
		"shadow": []map[string]any{{"id": "spw", "name": "spw", "type": "password"}}})
	ego.write(state)
	_, out, err := callWithFills(t, tickets, `await page.fill("#spw", {secret: "op://Personal/Example Login/password"}); return 1;`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	noValues(t, "the result", string(raw))
	if out["error"] != nil || out["secret_fills"] != float64(1) || out["secret_fields_cleared"] != float64(1) {
		t.Fatalf("result %s; want one field filled and cleared", raw)
	}
	logRaw, _ := os.ReadFile(ego.logf)
	if !strings.Contains(string(logRaw), `"id":"spw"`) {
		t.Fatalf("fills seen by the fake: %s", logRaw)
	}
	stateRaw, _ := os.ReadFile(ego.state)
	if strings.Contains(string(stateRaw), fillTestPassword) {
		t.Fatal("the field in the shadow root still holds the value after the call")
	}
}

func TestBrowserFillTicketWorksOnce(t *testing.T) {
	newFakeEgo(t, fillSite+"/")
	tickets := installFillTestSeam(t)
	staged := stageFillForTest(t, tickets, fillTestUser, fillTestPassword, fillTestOTP)
	params := map[string]any{"session": "persona-fill", "script": "return 1;",
		"secrets": proto.BrowserSecretFill{Ticket: staged.Ticket, Site: fillSite, Items: fillItems()}}
	if _, _, err := callBrowser(t, params); err != nil {
		t.Fatal(err)
	}
	_, _, err := callBrowser(t, params)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeSecretEnvGone {
		t.Fatalf("second use = %v", err)
	}
	for _, bad := range []string{"http://login.example.com", "https://login.example.com/path", "login.example.com"} {
		staged := stageFillForTest(t, tickets, fillTestUser, fillTestPassword, fillTestOTP)
		params["secrets"] = proto.BrowserSecretFill{Ticket: staged.Ticket, Site: bad, Items: fillItems()}
		if _, _, err := callBrowser(t, params); err == nil || !strings.Contains(err.Error(), "https origin") {
			t.Fatalf("site %q: %v", bad, err)
		}
	}
}

func TestBrowserFillClearsBeforeTheNextCallWhenItCouldNot(t *testing.T) {
	ego := newFakeEgo(t, fillSite+"/")
	tickets := installFillTestSeam(t)
	state := ego.read()
	state["failClear"] = true
	ego.write(state)
	_, out, err := callWithFills(t, tickets, `await page.fill("#pw", {secret: "op://Personal/Example Login/password"}); return 1;`)
	if err != nil {
		t.Fatal(err)
	}
	if out["secret_clear_error"] == nil || ego.value("pw") != fillTestPassword {
		t.Fatalf("result %v, field filled %v: the clearing was meant to fail", out, ego.value("pw") != "")
	}
	// The next call, without secrets, runs restricted while the clearing still fails...
	_, out, err = callBrowser(t, map[string]any{"session": "persona-fill",
		"script": `try { return await page.evaluate(() => document.querySelector("#pw").value); } catch (e) { return e.code; }`})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	noValues(t, "the next call", string(raw))
	if out["value"] != "browser_secret_mode" || out["secret_clear_error"] == nil {
		t.Fatalf("next call: %s", raw)
	}
	// ...and clears first once it can.
	state = ego.read()
	delete(state, "failClear")
	ego.write(state)
	_, out, err = callBrowser(t, map[string]any{"session": "persona-fill", "script": `return 1;`})
	if err != nil || out["secret_clear_error"] != nil || ego.value("pw") != "" {
		t.Fatalf("after: %v, %v, field holds a value: %v", out, err, ego.value("pw") != "")
	}
}

func TestBrowserProbeReadsOnlyTheAddress(t *testing.T) {
	newFakeEgo(t, fillSite+"/")
	res, out, err := callBrowser(t, map[string]any{"session": "persona-fill", "probe": true})
	if err != nil {
		t.Fatal(err)
	}
	if out["url"] != fillSite+"/" || out["snapshot"] != nil || out["value"] != nil || res.Image != nil {
		t.Fatalf("probe = %v (image %v)", out, res.Image != nil)
	}
}

func TestBrowserFillStopDrainsAcceptedConnectionsAndRejectsLateFills(t *testing.T) {
	ego := newFakeEgo(t, fillSite+"/")
	tickets := installFillTestSeam(t)
	staged := stageFillForTest(t, tickets, fillTestPassword)
	f, err := startBrowserFill(egoBin(), t.TempDir(), "persona-fill-stop", proto.BrowserSecretFill{
		Ticket: staged.Ticket,
		Site:   fillSite,
		Items:  []proto.BrowserSecretItem{{Ref: fillRefPass, Kind: proto.SecretKindConcealed}},
	})
	if err != nil {
		t.Fatal(err)
	}
	go f.serve(t.Context())

	// Open a connection and send an incomplete line so answer() is already running when stop() is called.
	slowConn, err := net.Dial("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	defer slowConn.Close()
	if _, err := slowConn.Write([]byte(`{"label":"p1"`)); err != nil {
		t.Fatal(err)
	}

	// Synchronize via a second connection: the Unix listen backlog is FIFO, so receiving a reply on
	// probeConn guarantees serve() already accepted slowConn.
	probeConn, err := net.Dial("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probeConn.Write([]byte("bad\n")); err != nil {
		probeConn.Close()
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(probeConn).ReadBytes('\n'); err != nil {
		probeConn.Close()
		t.Fatal(err)
	}
	probeConn.Close()

	// stop() must close active connections and drain all answer goroutines promptly instead of
	// returning while slowConn is still live or hanging until the 25s read deadline.
	stopDone := make(chan struct{})
	go func() {
		f.stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("browserFill.stop() did not drain an idle accepted connection promptly")
	}

	// Finishing the request after stop() must not run a fill script with zeroed values.
	_, _ = slowConn.Write([]byte(`,"nonce":"f0123456789abcdef0123456789abcdef","ref":"` + fillRefPass + `"}` + "\n"))
	_ = slowConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	reply, readErr := bufio.NewReader(slowConn).ReadBytes('\n')
	if readErr == nil {
		t.Fatalf("accepted connection still received a fill reply after stop(): %s", strings.TrimSpace(string(reply)))
	}
	if entries, err := os.ReadDir(ego.scripts); err == nil && len(entries) != 0 {
		t.Fatalf("fill script executed after stop(): %d script(s)", len(entries))
	}

	// stop() must also be idempotent so callers can stop before clearFills() while keeping defer fill.stop().
	f.stop()
}

func TestBrowserFillStopRejectsQueuedRequestBehindInFlightFill(t *testing.T) {
	ego := newFakeEgo(t, fillSite+"/")
	tickets := installFillTestSeam(t)
	staged := stageFillForTest(t, tickets, fillTestPassword)
	f, err := startBrowserFill(egoBin(), t.TempDir(), "persona-fill-queued", proto.BrowserSecretFill{
		Ticket: staged.Ticket,
		Site:   fillSite,
		Items:  []proto.BrowserSecretItem{{Ref: fillRefPass, Kind: proto.SecretKindConcealed}},
	})
	if err != nil {
		t.Fatal(err)
	}
	go f.serve(t.Context())

	// Hold f.mu to simulate an in-flight fill, then queue a valid fill request behind it.
	f.mu.Lock()
	queuedConn, err := net.Dial("unix", f.sock)
	if err != nil {
		f.mu.Unlock()
		t.Fatal(err)
	}
	defer queuedConn.Close()
	if _, err := queuedConn.Write([]byte(`{"label":"p1","nonce":"f0123456789abcdef0123456789abcdef","ref":"` + fillRefPass + `"}` + "\n")); err != nil {
		f.mu.Unlock()
		t.Fatal(err)
	}
	// FIFO listen-queue barrier: probeConn only touches bad_request without f.mu.
	probeConn, err := net.Dial("unix", f.sock)
	if err != nil {
		f.mu.Unlock()
		t.Fatal(err)
	}
	if _, err := probeConn.Write([]byte("bad\n")); err != nil {
		probeConn.Close()
		f.mu.Unlock()
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(probeConn).ReadBytes('\n'); err != nil {
		probeConn.Close()
		f.mu.Unlock()
		t.Fatal(err)
	}
	probeConn.Close()

	stopDone := make(chan struct{})
	go func() {
		f.stop()
		close(stopDone)
	}()
	// Wait until stop() has closed the listener (after marking stopped) before releasing f.mu.
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, dialErr := net.Dial("unix", f.sock)
		if dialErr != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			f.mu.Unlock()
			t.Fatal("browserFill.stop() did not close listener promptly")
		}
		runtime.Gosched()
	}

	// Values must remain intact while the simulated in-flight fill holds f.mu.
	if got := string(f.values[0]); got != fillTestPassword {
		f.mu.Unlock()
		t.Fatalf("values zeroed while in-flight fill held lock: %q", got)
	}
	f.mu.Unlock()

	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("browserFill.stop() did not finish after in-flight fill released lock")
	}

	// Wait for queuedConn to observe EOF/reply so any leaked goroutine would have finished too.
	_ = queuedConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = bufio.NewReader(queuedConn).ReadBytes('\n')

	if entries, err := os.ReadDir(ego.scripts); err == nil && len(entries) != 0 {
		t.Fatalf("queued fill script executed after stop(): %d script(s)", len(entries))
	}
	for i, b := range f.values[0] {
		if b != 0 {
			t.Fatalf("secret byte %d was not zeroed after stop()", i)
		}
	}
}
