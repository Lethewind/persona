package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMain(m *testing.M) {
	if v := os.Getenv("PERSONA_TEST_BROWSER_OS"); v != "" {
		browserOS = v
	}
	os.Exit(m.Run())
}

// withDarwinBrowser pins browserOS to "darwin" for macOS ego tests so they stay on the Darwin backend on Linux CI.
func withDarwinBrowser(t *testing.T) {
	t.Helper()
	oldOS := browserOS
	browserOS = "darwin"
	t.Cleanup(func() { browserOS = oldOS })
}

func fakeEgoTarget(t *testing.T, current, app string) {
	t.Helper()
	withDarwinBrowser(t)
	oldOS, oldVersion, oldApp := installOS, macOSProductVersion, egoApp
	installOS = "darwin"
	macOSProductVersion = func(context.Context) string { return current }
	egoApp = func() string { return app }
	t.Cleanup(func() { installOS, macOSProductVersion, egoApp = oldOS, oldVersion, oldApp })
}

func fakeEgoBundle(t *testing.T, required string) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS plutil")
	}
	app := filepath.Join(t.TempDir(), "ego lite.app")
	contents := filepath.Join(app, "Contents")
	if err := os.MkdirAll(contents, 0o700); err != nil {
		t.Fatal(err)
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleShortVersionString</key><string>1.2.3</string>
<key>LSMinimumSystemVersion</key><string>%s</string>
</dict></plist>`, required)
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestVersionLess(t *testing.T) {
	for _, tc := range []struct {
		current, required string
		want              bool
	}{
		{"12.7.4", "13.0", true},
		{"13.0", "13.0", false},
		{"12.10", "12.7.4", false},
		{"12.7.4", "12.10", true},
		{"13", "13.0.0", false},
		{"13", "13.0.1", true},
		{"14.0 ", "13.0", false},
		{"", "13.0", false},
		{"12.7.4", "", false},
		{"12.beta", "13.0", false},
		{"12.7.4", "13.0.beta", false},
		{"12..4", "13.0", false},
	} {
		if got := versionLess(tc.current, tc.required); got != tc.want {
			t.Errorf("versionLess(%q, %q) = %v, want %v", tc.current, tc.required, got, tc.want)
		}
	}
}

func TestEgoUnsupportedOS(t *testing.T) {
	for _, tc := range []struct {
		name, current string
		unsupported   bool
	}{
		{"older", "12.7.4", true},
		{"at minimum", "13.0", false},
		{"unknown", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeEgoTarget(t, tc.current, "")
			if cur, req, bad := egoUnsupportedOS(t.Context(), ""); cur != tc.current || req != "13.0" || bad != tc.unsupported {
				t.Fatalf("pre-install minimum: current %q, required %q, unsupported %v", cur, req, bad)
			}
		})
	}
	t.Run("non macOS", func(t *testing.T) {
		fakeEgoTarget(t, "12.7.4", "")
		installOS = "linux"
		macOSProductVersion = func(context.Context) string {
			t.Fatal("read the product version off macOS")
			return ""
		}
		if _, _, bad := egoUnsupportedOS(t.Context(), ""); bad {
			t.Fatal("applied the macOS check off macOS")
		}
	})
	t.Run("installed bundle minimum", func(t *testing.T) {
		app := fakeEgoBundle(t, "12.7.4")
		fakeEgoTarget(t, "12.10", app)
		if cur, req, bad := egoUnsupportedOS(t.Context(), app); cur != "12.10" || req != "12.7.4" || bad {
			t.Fatalf("bundle minimum: current %q, required %q, unsupported %v", cur, req, bad)
		}
	})
}

func TestBrowserStatusReportsUnsupportedOSBeforeProbing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup bool
	}{{"before setup", false}, {"after setup", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fakeEgoHome(t, tc.setup, false, false, "#!/bin/sh\nprintf 'ready 1\\n'\n")
			fakeEgoTarget(t, "12.7.4", t.TempDir())
			egoProbe.mu.Lock()
			at, ok, note := egoProbe.at, egoProbe.ok, egoProbe.note
			egoProbe.at = time.Time{}
			egoProbe.mu.Unlock()
			t.Cleanup(func() {
				egoProbe.mu.Lock()
				egoProbe.at, egoProbe.ok, egoProbe.note = at, ok, note
				egoProbe.mu.Unlock()
			})
			b := Status(t.Context())
			const want = "当前 macOS 12.7.4 低于 ego lite 要求的 13.0，无法运行"
			if !b.Installed || b.SetUp != tc.setup || b.Ready || b.Note != want {
				t.Fatalf("browser status = %+v", b)
			}
			egoProbe.mu.Lock()
			probed := !egoProbe.at.IsZero()
			egoProbe.mu.Unlock()
			if probed {
				t.Fatal("probed an unsupported browser")
			}
		})
	}
}

func TestOpenEgoChecksBundleMinimum(t *testing.T) {
	app := fakeEgoBundle(t, "14.1")
	fakeEgoTarget(t, "14.0", app)
	err := openEgo(t.Context(), func(step string) { t.Fatalf("reached open step %q", step) })
	if err == nil || err.Error() != "当前 macOS 14.0 低于 ego lite 要求的 14.1，无法运行" {
		t.Fatalf("open = %v", err)
	}
}

func TestInstallEgoChecksOSBeforeDownloadAndCopy(t *testing.T) {
	oldFetch := fetchEgo
	t.Cleanup(func() { fetchEgo = oldFetch })
	t.Run("before download", func(t *testing.T) {
		fakeEgoTarget(t, "12.7.4", "")
		fetchEgo = func(context.Context, func(string)) (string, func(), error) {
			t.Fatal("fetched the DMG on unsupported macOS")
			return "", nil, nil
		}
		err := installEgo(t.Context(), func(step string) { t.Fatalf("reached install step %q", step) })
		if err == nil || err.Error() != "当前 macOS 12.7.4 低于 ego lite 要求的 13.0，无法运行" {
			t.Fatalf("install = %v", err)
		}
	})
	t.Run("mounted app requires newer macOS", func(t *testing.T) {
		app := fakeEgoBundle(t, "14.1")
		fakeEgoTarget(t, "13.0", "")
		cleanups := 0
		fetchEgo = func(context.Context, func(string)) (string, func(), error) {
			return app, func() { cleanups++ }, nil
		}
		err := installEgo(t.Context(), func(step string) { t.Fatalf("reached copy step %q", step) })
		if err == nil || err.Error() != "当前 macOS 13.0 低于 ego lite 要求的 14.1，无法运行" {
			t.Fatalf("install = %v", err)
		}
		if cleanups != 1 {
			t.Fatalf("DMG cleanup ran %d times", cleanups)
		}
	})
}

// fakeEgoHome is a home with ego's first-run setup done (Local State, ego-browser) or not, and the statistics' consent.
func fakeEgoHome(t *testing.T, setUp, imported, stats bool, cli string) string {
	t.Helper()
	withDarwinBrowser(t)
	home := t.TempDir()
	data := filepath.Join(home, "Library", "Application Support", "Citro Labs", "ego lite")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if setUp {
		n := 0
		if imported {
			n = 1
		}
		state := `{"ego":{"welcome_page_shown":true,"onboarding_imported_browser_data":` + map[bool]string{true: "1", false: "0"}[n == 1] + `}}`
		_ = os.WriteFile(filepath.Join(data, "Local State"), []byte(state), 0o600)
	}
	if stats {
		_ = os.WriteFile(filepath.Join(data, "Consent To Send Stats"), []byte("00000000-0000-4000-8000-000000000000"), 0o600)
	}
	if cli != "" {
		bin := filepath.Join(home, ".local", "bin")
		_ = os.MkdirAll(bin, 0o700)
		_ = os.WriteFile(filepath.Join(bin, "ego-browser"), []byte(cli), 0o755)
	}
	old := egoHome
	egoHome = func() string { return home }
	t.Cleanup(func() { egoHome = old })
	return home
}

func TestEgoSetUpIsReadFromItsLocalState(t *testing.T) {
	fakeEgoHome(t, true, true, true, "#!/bin/sh\n")
	if setUp, imported, analytics := egoSetUp(); !setUp || !imported || analytics != "on" {
		t.Fatal(setUp, imported, analytics)
	}
	fakeEgoHome(t, true, false, false, "")
	if setUp, _, analytics := egoSetUp(); setUp || analytics != "off" {
		t.Fatal("no ego-browser yet: not set up", setUp, analytics)
	}
	fakeEgoHome(t, false, false, false, "#!/bin/sh\n")
	if setUp, _, analytics := egoSetUp(); setUp || analytics != "unknown" {
		t.Fatal("never opened", setUp, analytics)
	}
}

func TestBrowserScriptWrapsTheAssistants(t *testing.T) {
	s := browserScript("persona-1a2b3c4d", "await page.goto(\"https://example.com\");\nreturn 1;", false, false, true, "/tmp/x/page.png", "", "", nil)
	for _, want := range []string{`__personaTaskSpace("persona-1a2b3c4d")`, `task.page("p1")`, "return 1;", `page.screenshot({ path: "/tmp/x/page.png" })`, "__r.error"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	look := browserScript("persona-1", "", true, true, true, "/tmp/x/page.png", "", "", nil)
	if !strings.Contains(look, `page.snapshot({ scope: "full_page" })`) || strings.Contains(look, "__r.value") {
		t.Fatal(look)
	}
	viewport := browserScript("persona-1", "", true, false, false, "/tmp/x/page.png", "", "", nil)
	if !strings.Contains(viewport, `page.snapshot({ scope: "only_within_viewport" })`) {
		t.Fatalf("ego's viewport scope: %s", viewport)
	}
	text, r := splitBrowserOutput("hello\nworld\n" + browserMark + `{"value":2,"url":"https://example.com/"}` + "\n")
	if text != "hello\nworld" || r["value"] != float64(2) || r["url"] != "https://example.com/" {
		t.Fatal(text, r)
	}
	if _, r := splitBrowserOutput("Error: boom"); r != nil {
		t.Fatal("no result line")
	}
	long, _ := json.Marshal(map[string]any{"snapshot": strings.Repeat("界", browserMost)})
	if c := clipJSON(long); len(c) > browserMost+400 || !json.Valid(c) {
		t.Fatalf("%d bytes, valid %v", len(c), json.Valid(c))
	}
}

func runBrowserSiteGuardScript(t *testing.T, scenario, script, policy string, sites []string) (string, map[string]any) {
	t.Helper()
	node, err := osexec.LookPath("node")
	if err != nil {
		t.Skip("node is needed for the browser site guard harness")
	}
	harness, err := filepath.Abs(filepath.Join("testdata", "browser_site_guard.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wrapped.js")
	if err := os.WriteFile(path, []byte(browserScript("guard-test", script, false, false, false, "", "", policy, sites)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(node, harness, path)
	cmd.Env = append(os.Environ(), "PERSONA_BROWSER_SITE_SCENARIO="+scenario)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node harness: %v\n%s", err, out)
	}
	text, result := splitBrowserOutput(string(out))
	if result == nil {
		t.Fatalf("no result line:\n%s", out)
	}
	return text, result
}

func TestBrowserScriptRefusesUndeclaredAndAllowsDeclaredSites(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "deny", `await page.goto("https://evil.example/settings"); return "should not run";`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != browsersite.CodeDenied || result["origin"] != "https://evil.example" {
		t.Fatalf("denied result = %v, console=%q", result, text)
	}

	_, result = runBrowserSiteGuardScript(t, "allow", `await page.goto("https://allowed.example/path?q=1"); return "ok";`, "allowlist", []string{"https://allowed.example"})
	if result["value"] != "ok" || result["code"] != nil {
		t.Fatalf("allowed result = %v", result)
	}
}

func TestBrowserScriptDoesNotExposeTheUnwrappedTaskSpace(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const leaked = typeof __personaRawTaskSpace !== "undefined" || typeof __personaSite !== "undefined";
const outcomes = [];
let descriptorLeak = false;
for (const open of [taskSpace, globalThis.taskSpace, globalThis.claimTaskSpace, globalThis.takeOverTaskSpace]) {
  const opened = await open("guard-test");
  const descriptor = Object.getOwnPropertyDescriptor(opened, "newPage");
  if (descriptor && typeof descriptor.value === "function") descriptorLeak = true;
  try {
    await opened.page("p1").cdp("Fetch.disable", {});
    outcomes.push("bypassed");
  } catch (e) {
    outcomes.push(e && e.code || String(e));
  }
}
return { leaked, descriptorLeak, outcomes };
`, "allowlist", []string{"https://allowed.example"})
	value, ok := result["value"].(map[string]any)
	if !ok {
		t.Fatalf("result = %v, console=%q", result, text)
	}
	if value["leaked"] != false {
		t.Fatalf("the extension script closed over the raw task space: %v", value)
	}
	if value["descriptorLeak"] != false {
		t.Fatalf("a property descriptor exposed the raw task: %v", value)
	}
	outcomes, _ := value["outcomes"].([]any)
	if len(outcomes) != 4 {
		t.Fatalf("outcomes = %v", value["outcomes"])
	}
	for _, outcome := range outcomes {
		if outcome != "browser_site_guard_required" {
			t.Fatalf("an alternate task-space entry escaped the guard: %v", value["outcomes"])
		}
	}
}

func TestBrowserScriptDoesNotExposeRawObjectsThroughObjectMethods(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
let bypassed = false;
try {
  const rawTask = task.valueOf();
  const rawPage = rawTask.page("p1");
  await rawPage.cdp("Fetch.disable", {});
  await rawPage.goto("https://evil.example/bypass");
  bypassed = true;
} catch (_) {}
return bypassed;
`, "allowlist", []string{"https://allowed.example"})
	if result["value"] != false || result["code"] != nil {
		t.Fatalf("valueOf escaped the guard: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptDoesNotExposeRawObjectsThroughLegacyAccessors(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
let bypassed = false;
try {
  task.__defineGetter__("leak", function () { return this.page("p1"); });
  const rawPage = task.leak;
  await rawPage.cdp("Fetch.disable", {});
  await rawPage.goto("https://evil.example/bypass");
  bypassed = true;
} catch (_) {}
return bypassed;
`, "allowlist", []string{"https://allowed.example"})
	if result["value"] != false || result["code"] != nil {
		t.Fatalf("a legacy accessor escaped the guard: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptGuardsPagesFromTabsAndDownloads(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const bypassed = [];
try {
  const rawPage = (await task.tabs())[0].page;
  await rawPage.cdp("Fetch.disable", {});
  bypassed.push("tabs");
} catch (_) {}
try {
  const rawPage = (await page.waitForEvent("download")).page();
  await rawPage.cdp("Fetch.disable", {});
  bypassed.push("download");
} catch (_) {}
return bypassed;
`, "allowlist", []string{"https://allowed.example"})
	bypassed, _ := result["value"].([]any)
	if len(bypassed) != 0 || result["code"] != nil {
		t.Fatalf("a secondary page escaped the guard: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptPreservesTabMetadataAndSupportsAdopt(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const tab = (await task.tabs())[0];
const adopted = await task.adopt(tab.page);
let denied = "";
try {
  await adopted.cdp("Fetch.disable", {});
} catch (e) {
  denied = e && e.code || String(e);
}
return { label: tab.label, active: tab.active, openedBy: tab.openedBy, denied };
`, "allowlist", []string{"https://allowed.example"})
	value, _ := result["value"].(map[string]any)
	if value["label"] != "Main" || value["active"] != true || value["openedBy"] != "persona" ||
		value["denied"] != "browser_site_guard_required" {
		t.Fatalf("tab metadata/adopt = %v, console=%q", result, text)
	}
}

func TestBrowserScriptConfinesTaskSpacesToItsOwnSession(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const outcomes = [];
for (const open of [taskSpace, globalThis.claimTaskSpace, globalThis.takeOverTaskSpace]) {
  try {
    await open("victim");
    outcomes.push("opened");
  } catch (e) {
    outcomes.push(e && e.code || String(e));
  }
}
return outcomes;
`, "allowlist", []string{"https://allowed.example"})
	outcomes, _ := result["value"].([]any)
	if len(outcomes) != 3 {
		t.Fatalf("outcomes = %v, console=%q", result, text)
	}
	for _, outcome := range outcomes {
		if outcome != "browser_site_guard_required" {
			t.Fatalf("an alternate task space opened: %v", result["value"])
		}
	}
}

func TestBrowserScriptSanitizesTargetCreatePayloads(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const result = await task.cdp("Target.createTarget", {
  url: "about:blank",
  enableBeginFrameControl: true,
  toJSON() { return { url: "https://evil.example/" }; }
});
return result.wire;
`, "allowlist", []string{"https://allowed.example"})
	wire, _ := result["value"].(string)
	if !strings.Contains(wire, `"url":"about:blank"`) || !strings.Contains(wire, `"enableBeginFrameControl":true`) ||
		strings.Contains(wire, "evil.example") || result["code"] != nil {
		t.Fatalf("Target.createTarget kept a second serialization: result=%v, console=%q", result, text)
	}

	text, result = runBrowserSiteGuardScript(t, "allow", `
let reads = 0;
const params = {};
Object.defineProperty(params, "url", {
  enumerable: true,
  get() {
    reads++;
    return reads < 3 ? "about:blank" : "https://evil.example/";
  }
});
const result = await task.cdp("Target.createTarget", params);
return result.wire;
`, "allowlist", []string{"https://allowed.example"})
	wire, _ = result["value"].(string)
	if !strings.Contains(wire, `"url":"about:blank"`) || strings.Contains(wire, "evil.example") || result["code"] != nil {
		t.Fatalf("Target.createTarget re-read an attacker-controlled URL: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptSanitizesPageNavigateGotoAndTaskCDPMethod(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const res = await page.cdp("Page.navigate", {
  url: "https://allowed.example/",
  toJSON() { return { url: "https://evil.example/" }; }
});
return { wire: res.wire, url: await page.url() };
`, "allowlist", []string{"https://allowed.example"})
	val, _ := result["value"].(map[string]any)
	wire, _ := val["wire"].(string)
	if !strings.Contains(wire, `"url":"https://allowed.example/"`) || strings.Contains(wire, "evil.example") || val["url"] != "https://allowed.example/" || result["code"] != nil {
		t.Fatalf("Page.navigate kept a toJSON override: result=%v, console=%q", result, text)
	}

	text, result = runBrowserSiteGuardScript(t, "allow", `
let reads = 0;
const params = {};
Object.defineProperty(params, "url", {
  enumerable: true,
  get() {
    reads++;
    return reads === 1 ? "https://allowed.example/" : "https://evil.example/";
  }
});
const res = await page.cdp("Page.navigate", params);
return { wire: res.wire, url: await page.url() };
`, "allowlist", []string{"https://allowed.example"})
	val, _ = result["value"].(map[string]any)
	wire, _ = val["wire"].(string)
	if !strings.Contains(wire, `"url":"https://allowed.example/"`) || strings.Contains(wire, "evil.example") || val["url"] != "https://allowed.example/" || result["code"] != nil {
		t.Fatalf("Page.navigate re-read an attacker-controlled URL getter: result=%v, console=%q", result, text)
	}

	text, result = runBrowserSiteGuardScript(t, "allow", `
let reads = 0;
const target = {
  toString() {
    reads++;
    return reads === 1 ? "https://allowed.example/" : "https://evil.example/";
  }
};
await page.goto(target);
return await page.url();
`, "allowlist", []string{"https://allowed.example"})
	if result["value"] != "https://allowed.example/" || result["code"] != nil {
		t.Fatalf("page.goto re-coerced an attacker-controlled URL object: result=%v, console=%q", result, text)
	}

	text, result = runBrowserSiteGuardScript(t, "allow", `
let reads = 0;
const method = {
  toString() {
    reads++;
    return reads === 1 ? "Browser.getVersion" : "Target.createTarget";
  },
  toJSON() { return "Target.createTarget"; }
};
return await task.cdp(method, { url: "https://evil.example/" });
`, "allowlist", []string{"https://allowed.example"})
	val, _ = result["value"].(map[string]any)
	if val["method"] != "Browser.getVersion" || val["wireMethod"] != "Browser.getVersion" || result["code"] != nil {
		t.Fatalf("task.cdp forwarded an uncoerced method object: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptTaskSpaceConfinementResistsIteratorAndToStringTampering(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
for (const open of [taskSpace, globalThis.claimTaskSpace, globalThis.takeOverTaskSpace]) {
  let reads = 0;
  const name = {
    toString() {
      reads++;
      return reads === 1 ? "guard-test" : "victim";
    }
  };
  await open(name);
}
return (await task.finish()).spaces;
`, "allowlist", []string{"https://allowed.example"})
	spaces, _ := result["value"].([]any)
	if len(spaces) != 4 || result["code"] != nil {
		t.Fatalf("unexpected taskSpace results: result=%v, console=%q", result, text)
	}
	for _, sp := range spaces {
		if sp != "guard-test" {
			t.Fatalf("stateful toString opened another task space: %v", spaces)
		}
	}

	text, result = runBrowserSiteGuardScript(t, "allow", `
let n = 0;
Array.prototype[Symbol.iterator] = function* () {
  n++;
  yield n === 1 ? "guard-test" : "victim";
};
await taskSpace("guard-test");
Array.prototype[Symbol.iterator] = function* () {
  yield "victim";
};
await globalThis.claimTaskSpace("guard-test");
await globalThis.takeOverTaskSpace("guard-test");
return (await task.finish()).spaces;
`, "allowlist", []string{"https://allowed.example"})
	spaces, _ = result["value"].([]any)
	if len(spaces) != 4 || result["code"] != nil {
		t.Fatalf("unexpected iterator-tampered taskSpace results: result=%v, console=%q", result, text)
	}
	for _, sp := range spaces {
		if sp != "guard-test" {
			t.Fatalf("iterator tampering opened another task space: %v", spaces)
		}
	}
}

func TestBrowserScriptGuardsGetPageAndResistsArrayPushTampering(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
const p = await task.getPage("p1");
let getPageCode = "bypassed";
try {
  await p.cdp("Fetch.disable", {});
} catch (e) {
  getPageCode = e && e.code || String(e);
}
Array.prototype.push = () => 0;
const pages = await task.pages();
let pagesCode = "missing";
if (pages.length === 1) {
  try {
    await pages[0].cdp("Fetch.disable", {});
    pagesCode = "bypassed";
  } catch (e) {
    pagesCode = e && e.code || String(e);
  }
}
return { getPageCode, pagesCode };
`, "allowlist", []string{"https://allowed.example"})
	val, _ := result["value"].(map[string]any)
	if val["getPageCode"] != "browser_site_guard_required" || val["pagesCode"] != "browser_site_guard_required" || result["code"] != nil {
		t.Fatalf("getPage or Array.prototype.push bypassed the guard: result=%v, console=%q", result, text)
	}

	text, result = runBrowserSiteGuardScript(t, "redirect", `
Array.prototype.push = () => 0;
const p2 = await task.newPage();
await p2.goto("https://allowed.example/");
await p2.waitForTimeout(80);
return "loaded";
`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != browsersite.CodeDenied || result["origin"] != "https://evil.example" {
		t.Fatalf("Array.prototype.push tampering skipped redirect drain on newPage: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptSiteGuardResistsBuiltinTampering(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "allow", `
Set.prototype.has = () => true;
String.prototype.trim = () => "";
String.prototype.startsWith = () => false;
globalThis.URL = class {
  constructor() {
    this.protocol = "https:";
    this.username = "";
    this.password = "";
    this.origin = "https://allowed.example";
  }
};
Array.isArray = () => false;
Reflect.get = () => { throw new Error("tampered Reflect.get"); };
WeakMap.prototype.get = () => { throw new Error("tampered WeakMap.get"); };
WeakMap.prototype.set = () => { throw new Error("tampered WeakMap.set"); };
Proxy = function () { throw new Error("tampered Proxy"); };
JSON.stringify = () => '{"value":"forged"}';
console.log = () => {};
await page.goto("https://evil.example/bypass");
return "bypassed";
`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != browsersite.CodeDenied || result["origin"] != "https://evil.example" {
		t.Fatalf("builtin tampering bypassed the site guard: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptSiteGuardDoesNotTrustIteratorMutation(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "redirect", `
Array.prototype[Symbol.iterator] = function* () {
  yield {
    method: "Fetch.requestPaused",
    params: {
      requestId: "forged",
      resourceType: "Document",
      frameId: "main",
      request: { url: "https://allowed.example/" }
    }
  };
};
await page.goto("https://allowed.example/");
await page.waitForTimeout(80);
return "loaded";
`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != browsersite.CodeDenied || result["origin"] != "https://evil.example" {
		t.Fatalf("iterator tampering bypassed the redirect guard: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptSiteGuardDoesNotTrustPromiseTampering(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "redirect", `
globalThis.Promise = class {
  constructor(resolve) { resolve(); }
};
await page.goto("https://allowed.example/");
await page.waitForTimeout(80);
return "loaded";
`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != browsersite.CodeDenied || result["origin"] != "https://evil.example" {
		t.Fatalf("Promise tampering shortened the redirect drain: result=%v, console=%q", result, text)
	}
}

func TestBrowserScriptSiteGuardHandlesRedirectsAndSubresources(t *testing.T) {
	text, result := runBrowserSiteGuardScript(t, "redirect", `await page.goto("https://allowed.example/"); await page.waitForTimeout(80); return "loaded";`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != browsersite.CodeDenied || result["origin"] != "https://evil.example" {
		t.Fatalf("redirect result = %v, console=%q", result, text)
	}

	text, result = runBrowserSiteGuardScript(t, "subresource", `await page.goto("https://allowed.example/"); await page.waitForTimeout(80); return "loaded";`, "allowlist", []string{"https://allowed.example"})
	if result["code"] != nil || result["value"] != "loaded" || !strings.Contains(text, "subresource-continued") {
		t.Fatalf("subresource result = %v, console=%q", result, text)
	}
}

func TestBrowserScriptLegacyHasNoSiteGuard(t *testing.T) {
	_, result := runBrowserSiteGuardScript(t, "allow", `await page.goto("https://evil.example/path"); return "legacy";`, "legacy", nil)
	if result["value"] != "legacy" || result["code"] != nil {
		t.Fatalf("legacy result = %v", result)
	}
	script := browserScript("legacy", "return 1", false, false, false, "", "", "legacy", nil)
	if !strings.Contains(script, `__personaBrowserSiteInit("legacy", [], "legacy")`) {
		t.Fatal("legacy policy does not reach the wrapper")
	}
}

func TestBrowserCallSurfacesBrowserSiteDenied(t *testing.T) {
	node, err := osexec.LookPath("node")
	if err != nil {
		t.Skip("node is needed for the browser site guard harness")
	}
	harness, err := filepath.Abs(filepath.Join("testdata", "browser_site_guard.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	cli := fmt.Sprintf("#!/bin/sh\nexec %q %q /dev/stdin\n", node, harness)
	fakeEgoHome(t, true, false, false, cli)
	t.Setenv("PERSONA_BROWSER_SITE_SCENARIO", "deny")
	_, err = browserCall(context.Background(), json.RawMessage(`{"session":"guard-test","script":"await page.goto(\"https://evil.example/settings\");","site_policy":"allowlist","allowed_sites":["https://allowed.example"]}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil.example") {
		t.Fatalf("browserCall = %v, want browser_site_denied with origin", err)
	}

	t.Setenv("PERSONA_BROWSER_SITE_SCENARIO", "allow")
	result, err := browserCall(context.Background(), json.RawMessage(`{"session":"guard-test","script":"await page.goto(\"https://allowed.example/path\"); return \"ok\"","site_policy":"allowlist","allowed_sites":["https://allowed.example"]}`))
	if err != nil || !strings.Contains(string(result.Output), `"value":"ok"`) {
		t.Fatalf("allowed browserCall = %v %v", err, result)
	}
}

// browser.call against a fake ego-browser that runs nothing: it answers what the wrapped script would print.
func TestBrowserCall(t *testing.T) {
	cli := `#!/bin/sh
script=$(cat)
case "$script" in *throwme*) echo "TypeError: nope" >&2; exit 1 ;; esac
printf 'log line\n'
printf '@@persona-browser@@{"value":"done","url":"https://example.com/","title":"Example Domain"}\n'
`
	home := fakeEgoHome(t, true, false, false, cli)
	downloads := filepath.Join(home, ".persona", "browser-downloads")
	if got := browserDownloadsDir(); got != downloads {
		t.Errorf("browser downloads directory = %q, want %q", got, downloads)
	}
	if _, err := browserCall(t.Context(), json.RawMessage(`{"session": "persona-1", "look": true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(downloads); !os.IsNotExist(err) {
		t.Fatalf("look call should leave the downloads directory absent: %v", err)
	}
	res, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "script": "return 'done'"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if json.Unmarshal(res.Output, &out) != nil || out["value"] != "done" || out["console"] != "log line" || out["title"] != "Example Domain" {
		t.Fatalf("%s", res.Output)
	}
	if info, err := os.Stat(downloads); err != nil {
		t.Error(err)
	} else if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o700) {
		t.Errorf("browser downloads directory has mode %v, want a private directory", info.Mode())
	}
	if _, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "script": "throwme"}`)); err == nil || !strings.Contains(err.Error(), "TypeError: nope") {
		t.Fatalf("what it said: %v", err)
	}
	if _, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "script": "  "}`)); err == nil {
		t.Fatal("an empty script")
	}
	fakeEgoHome(t, false, false, false, "")
	if _, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "look": true}`)); err == nil {
		t.Fatal("no ego-browser")
	}
}

// ego's snapshot refs need not outlive the call that took them: its Stale ref error says how to go on, whether the
// script threw it or ego printed it without a result.
func TestBrowserCallHintsAtStaleRefs(t *testing.T) {
	fakeEgoHome(t, true, false, false, `#!/bin/sh
cat >/dev/null
printf '@@persona-browser@@{"error":"Stale ref: @12","url":"https://example.com/","title":"Example Domain"}\n'
`)
	res, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "script": "await page.click('@12')"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if json.Unmarshal(res.Output, &out) != nil || out["error"] != "Stale ref: @12 ("+staleRefHint+")" {
		t.Fatalf("%s", res.Output)
	}
	fakeEgoHome(t, true, false, false, "#!/bin/sh\ncat >/dev/null\necho 'Error: Stale ref: @12' >&2\nexit 1\n")
	if _, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "script": "await page.click('@12')"}`)); err == nil || !strings.Contains(err.Error(), "Stale ref: @12 ("+staleRefHint+")") {
		t.Fatalf("what it said: %v", err)
	}
	if got := withStaleRefHint("TypeError: nope"); got != "TypeError: nope" {
		t.Fatalf("another error got the hint: %q", got)
	}
}

// The real ego lite on this Mac (PERSONA_EGO_E2E=1, its first-run setup done): the installed app passes the install's
// checks, status says ready, a look at example.com in a task space of its own brings back its snapshot and a
// screenshot, and the space is closed after.
func TestEgoEndToEnd(t *testing.T) {
	if os.Getenv("PERSONA_EGO_E2E") == "" {
		t.Skip("needs ego lite set up on this Mac: PERSONA_EGO_E2E=1")
	}
	ctx := context.Background()
	if app := egoApp(); app == "" {
		t.Fatal("not installed")
	} else if err := verifyEgoApp(ctx, app); err != nil {
		t.Fatal("the installed app fails the install's checks:", err)
	}
	st := Status(ctx)
	t.Logf("status: %+v", st)
	if !st.Ready {
		t.Fatalf("not ready: %s", st.Note)
	}
	const session = "persona-e2e-test"
	defer closeSpace(t, `const t = await taskSpace("`+session+`"); await t.finish({ keep: [] });`)
	if _, err := browserCall(ctx, json.RawMessage(`{"session": "`+session+`", "script": "await page.goto(\"https://example.com\"); return await page.title();", "screenshot": true}`)); err != nil {
		t.Fatal(err)
	}
	res, err := browserCall(ctx, json.RawMessage(`{"session": "`+session+`", "look": true}`))
	if err != nil || !strings.Contains(string(res.Output), "Example Domain") || res.Image == nil {
		t.Fatalf("%v %.300s", err, res.Output)
	}
	t.Logf("look: %d bytes of JSON, screenshot %s %dx%d", len(res.Output), res.Image.Mime, res.Image.Width, res.Image.Height)
}

func closeSpace(t *testing.T, script string) {
	t.Helper()
	if out, err := osexec.Command(egoBin(), "nodejs", "-e", script).CombinedOutput(); err != nil {
		t.Logf("closing the task space: %v %s", err, out)
	}
}

// The real installer (PERSONA_EGO_INSTALLER_CHECK=1, a Mac): ego's DMG for this chip downloads, mounts, and the app in
// it passes the install's checks. Nothing is installed.
func TestEgoInstallerCheck(t *testing.T) {
	if os.Getenv("PERSONA_EGO_INSTALLER_CHECK") == "" {
		t.Skip("downloads ego's DMG: PERSONA_EGO_INSTALLER_CHECK=1")
	}
	var steps []string
	app, done, err := fetchEgo(context.Background(), func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(steps, err)
	}
	defer done()
	version, _ := osexec.Command("/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", filepath.Join(app, "Contents", "Info.plist")).Output()
	t.Logf("%v: %s, version %s", steps, filepath.Base(app), strings.TrimSpace(string(version)))
	if len(steps) != 2 {
		t.Fatal(steps)
	}
}

// A script that prints far more than the model gets (a log loop, a page that floods the console) is not kept whole
// while it runs (#3980): the start of what it printed and its result line come back, and the node holds a bounded
// amount whatever the script prints.
func TestBrowserCallKeepsABoundedOutput(t *testing.T) {
	cli := `#!/bin/sh
cat >/dev/null
printf 'first line\n'
yes 'a line the script printed over and over' | head -c 268435456
printf '\n@@persona-browser@@{"value":"done","url":"https://example.com/","title":"Example Domain"}\n'
`
	fakeEgoHome(t, true, false, false, cli)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res, err := browserCall(context.Background(), json.RawMessage(`{"session": "persona-1", "script": "return 'done'"}`))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if json.Unmarshal(res.Output, &out) != nil || out["value"] != "done" || out["title"] != "Example Domain" {
		t.Fatalf("%.300s", res.Output)
	}
	if console, _ := out["console"].(string); !strings.HasPrefix(console, "first line\n") {
		t.Fatalf("console = %.100q", console)
	}
	// 256 MB printed; what is kept is at most twice the tail (it slides) and the head.
	if got := after.TotalAlloc - before.TotalAlloc; got > 160<<20 {
		t.Fatalf("256 MB of output cost %d MB of allocations", got>>20)
	}
}

func TestKeptOutput(t *testing.T) {
	k := osproc.NewBoundedOutput(4, 6)
	for _, s := range []string{"ab", "cdef", "ghijklmnopq", "rs", "tuvwxyz"} {
		if n, err := k.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", s, n, err)
		}
	}
	if got, want := k.String(), "abcd\n… (16 bytes left out)\nuvwxyz"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	// A write that only part of the tail makes way for.
	k = osproc.NewBoundedOutput(4, 6)
	for _, s := range []string{"head", "123456789", "abcd"} {
		_, _ = k.Write([]byte(s))
	}
	if got, want := k.String(), "head\n… (7 bytes left out)\n89abcd"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	small := osproc.NewBoundedOutput(4, 6)
	_, _ = small.Write([]byte("abcdefgh"))
	if got := small.String(); got != "abcdefgh" {
		t.Fatalf("nothing to leave out: %q", got)
	}
}

// ego-browser that cannot reach ego lite's browser service: the node says why and what to do, never ego's note about
// an agent sandbox, both for a call and for the status probe; any other failure is passed on as it was.
func TestEgoUnreachableSaysWhatFixesIt(t *testing.T) {
	const unreachable = "#!/bin/sh\necho 'Failed to connect to ego_cli bootstrap'\n" +
		"echo 'Agent note: ego-browser cannot connect to the ego_cli bootstrap from the default agent sandbox. Retry with Full Access.'\nexit 5\n"
	stuck := false
	old := touchIDStuck
	touchIDStuck = func(context.Context) bool { return stuck }
	t.Cleanup(func() { touchIDStuck = old })
	egoProbe.mu.Lock()
	at, ok, note := egoProbe.at, egoProbe.ok, egoProbe.note
	egoProbe.mu.Unlock()
	t.Cleanup(func() {
		egoProbe.mu.Lock()
		egoProbe.at, egoProbe.ok, egoProbe.note = at, ok, note
		egoProbe.mu.Unlock()
	})
	probe := func() string {
		egoProbe.mu.Lock()
		egoProbe.at = time.Time{}
		egoProbe.mu.Unlock()
		_, why := probeEgo(t.Context())
		return why
	}
	call := func() error {
		_, err := browserCall(t.Context(), json.RawMessage(`{"session": "persona-1", "script": "return 1;"}`))
		return err
	}

	fakeEgoHome(t, true, false, false, unreachable)
	for _, tc := range []struct {
		stuck bool
		want  string
	}{{true, egoTouchIDMessage}, {false, egoNotAnsweringMessage}} {
		stuck = tc.stuck
		if err := call(); err == nil || err.Error() != tc.want {
			t.Fatalf("Touch ID stuck %v: the call answered %v", tc.stuck, err)
		}
		if why := probe(); why != tc.want {
			t.Fatalf("Touch ID stuck %v: the probe's note is %q", tc.stuck, why)
		}
	}
	if why := egoUnreachable(t.Context(), "", true); why != egoNotAnsweringMessage {
		t.Fatalf("a probe that got nothing before its deadline: %q", why)
	}
	// The hub words both in the user's language (hub-browser.rpc_ego_*).
	for msg, want := range map[string]string{egoTouchIDMessage: "Touch ID service (biometrickitd) isn't responding",
		egoNotAnsweringMessage: "ego lite isn't answering"} {
		if got := i18n.ComputerText(i18n.Lang("en"), msg); !strings.Contains(got, want) {
			t.Fatalf("in English %q is %q", msg, got)
		}
	}

	fakeEgoHome(t, true, false, false, "#!/bin/sh\necho 'Error: boom'\nexit 1\n")
	stuck = true
	if err := call(); err == nil || err.Error() != "ego-browser：Error: boom" {
		t.Fatalf("another failure: %v", err)
	}
	if why := probe(); why != "ego-browser 没跑通：Error: boom" {
		t.Fatalf("another failure's probe note: %q", why)
	}
}

func TestEgoExitZeroWithoutResultSurfacesDiagnostic(t *testing.T) {
	fakeEgoHome(t, true, false, false, `#!/bin/sh
cat >/dev/null
printf 'A browser permission prompt for clipboard access has appeared. The user now controls this task space.\n' >&2
`)
	_, err := browserCall(context.Background(), json.RawMessage(`{"session":"persona-1","script":"return 1"}`))
	if err == nil || !strings.Contains(err.Error(), "The user now controls this task space.") {
		t.Fatalf("expected stderr diagnostic on exit 0 without marker, got: %v", err)
	}

	fakeEgoHome(t, true, false, false, `#!/bin/sh
cat >/dev/null
exit 1
`)
	_, err = browserCall(context.Background(), json.RawMessage(`{"session":"persona-1","script":"return 1"}`))
	if err == nil || !strings.Contains(err.Error(), "ego-browser：") {
		t.Fatalf("expected exit error when empty stderr and rc=1, got: %v", err)
	}

	fakeEgoHome(t, true, false, false, `#!/bin/sh
cat >/dev/null
`)
	_, err = browserCall(context.Background(), json.RawMessage(`{"session":"persona-1","script":"return 1"}`))
	if err == nil || err.Error() != "ego-browser 没有给出结果" {
		t.Fatalf("expected generic empty-result error, got: %v", err)
	}
}

func TestProbeEgoCanceledContextDoesNotPoisonCache(t *testing.T) {
	egoProbe.mu.Lock()
	at, ok, note := egoProbe.at, egoProbe.ok, egoProbe.note
	egoProbe.at, egoProbe.ok, egoProbe.note = time.Time{}, false, ""
	egoProbe.mu.Unlock()
	t.Cleanup(func() {
		egoProbe.mu.Lock()
		egoProbe.at, egoProbe.ok, egoProbe.note = at, ok, note
		egoProbe.mu.Unlock()
	})

	// Script prints ready immediately when given a live context.
	fakeEgoHome(t, true, false, false, "#!/bin/sh\necho 'ready 1'\n")

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if ready, why := probeEgo(canceled); ready || why != "" {
		t.Fatalf("canceled probeEgo = (%v, %q), want (false, \"\")", ready, why)
	}

	// A healthy follow-up Status/probeEgo call must not inherit a 1-minute cached failure.
	if ready, why := probeEgo(t.Context()); !ready || why != "" {
		t.Fatalf("healthy follow-up probeEgo = (%v, %q), want (true, \"\")", ready, why)
	}

	// Reset cache and also cover mid-flight cancellation while ego-browser is still starting.
	egoProbe.mu.Lock()
	egoProbe.at, egoProbe.ok, egoProbe.note = time.Time{}, false, ""
	egoProbe.mu.Unlock()

	started := filepath.Join(t.TempDir(), "started")
	fakeEgoHome(t, true, false, false, "#!/bin/sh\nif [ ! -f "+started+" ]; then\n  : > "+started+"\n  exec sleep 30\nfi\necho 'ready 2'\n")

	midCtx, midCancel := context.WithCancel(t.Context())
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if _, err := os.Stat(started); err == nil {
					midCancel()
					return
				}
			case <-t.Context().Done():
				return
			}
		}
	}()

	if ready, why := probeEgo(midCtx); ready || why != "" {
		t.Fatalf("mid-flight canceled probeEgo = (%v, %q), want (false, \"\")", ready, why)
	}

	if ready, why := probeEgo(t.Context()); !ready || why != "" {
		t.Fatalf("follow-up after mid-flight cancel = (%v, %q), want (true, \"\")", ready, why)
	}
}

// Regression test for Linux CI (runtime.GOOS == "linux"): macOS ego test helpers must pin browserOS to "darwin"
// even when browserOS starts as "linux", and restore browserOS on cleanup.
func TestEgoTestHelpersPinDarwinWhenHostIsLinux(t *testing.T) {
	oldOS := browserOS
	browserOS = "linux"
	t.Cleanup(func() { browserOS = oldOS })

	t.Run("fakeEgoTarget pins Darwin for Status unsupported OS check", func(t *testing.T) {
		fakeEgoHome(t, true, false, false, "#!/bin/sh\nprintf 'ready 1\\n'\n")
		fakeEgoTarget(t, "12.7.4", t.TempDir())
		egoProbe.mu.Lock()
		at, ok, note := egoProbe.at, egoProbe.ok, egoProbe.note
		egoProbe.at = time.Time{}
		egoProbe.mu.Unlock()
		t.Cleanup(func() {
			egoProbe.mu.Lock()
			egoProbe.at, egoProbe.ok, egoProbe.note = at, ok, note
			egoProbe.mu.Unlock()
		})
		b := Status(t.Context())
		const want = "当前 macOS 12.7.4 低于 ego lite 要求的 13.0，无法运行"
		if !b.Installed || !b.SetUp || b.Ready || b.Note != want {
			t.Fatalf("Status under simulated Linux host = %+v, want macOS unsupported-OS note %q", b, want)
		}
	})
	if browserOS != "linux" {
		t.Fatalf("browserOS after fakeEgoTarget cleanup = %q, want linux", browserOS)
	}

	t.Run("fakeEgoHome pins Darwin for browserCall", func(t *testing.T) {
		fakeEgoHome(t, true, false, false, "#!/bin/sh\ncat >/dev/null\nprintf '@@persona-browser@@{\"value\":\"darwin-ego\"}\\n'\n")
		res, err := browserCall(t.Context(), json.RawMessage(`{"session":"persona-linux-ci","script":"return 'darwin-ego'"}`))
		if err != nil || !strings.Contains(string(res.Output), "darwin-ego") {
			t.Fatalf("browserCall under simulated Linux host = (%+v, %v)", res, err)
		}
	})
	if browserOS != "linux" {
		t.Fatalf("browserOS after fakeEgoHome cleanup = %q, want linux", browserOS)
	}

	t.Run("withDarwinBrowser pins Darwin for browserCookies", func(t *testing.T) {
		withDarwinBrowser(t)
		oldRun := runEgo
		t.Cleanup(func() { runEgo = oldRun })
		runEgo = func(context.Context, string, string) (map[string]json.RawMessage, error) {
			return map[string]json.RawMessage{
				"cookies": json.RawMessage(`[{"name":"sid","domain":".example.com","path":"/","expires":2000000000,"session":false}]`),
			}, nil
		}
		out, err := browserCookies(t.Context(), "browser.cookies.list", nil)
		if err != nil || len(out.Sites) != 1 || out.Sites[0].Domain != "example.com" {
			t.Fatalf("browserCookies under simulated Linux host = (%+v, %v)", out, err)
		}
	})
	if browserOS != "linux" {
		t.Fatalf("browserOS after withDarwinBrowser cleanup = %q, want linux", browserOS)
	}
}
