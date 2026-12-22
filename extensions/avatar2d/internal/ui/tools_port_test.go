package ui

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPortStatusNeverCarriesAKey(t *testing.T) {
	ext := portNewFake(t, "")
	res := portCallTool(t, ext, Doc{"contribution": StatusTool, "args": Doc{}})
	if len(res) != 1 {
		t.Fatalf("result keys = %v, want only text", res)
	}
	raw := asString(res["text"])
	if strings.Contains(raw, "fake-service-key-for-tests") {
		t.Fatal("raw tool text leaks the service key")
	}
	doc := portToolJSON(t, res)
	extDoc := asDoc(doc["extension"])
	if asString(extDoc["state"]) != "ready" {
		t.Fatalf("extension state = %v", extDoc["state"])
	}
	engine := asDoc(doc["engine"])
	if asString(engine["pack"]) != "geo" {
		t.Fatalf("engine pack = %v", engine["pack"])
	}
	service := asDoc(engine["service"])
	if asString(service["url"]) != "http://127.0.0.1:18792/launch" {
		t.Fatalf("service url = %v", service["url"])
	}
	if _, ok := service["key"]; ok {
		t.Fatal("service.key must be redacted")
	}
	if service["key_set"] != true {
		t.Fatalf("key_set = %v", service["key_set"])
	}
	if asString(doc["notice"]) != OpenH264Notice {
		t.Fatalf("notice = %q", doc["notice"])
	}
	if c := asDoc(doc["openh264"]); c == nil || asString(c["state"]) != "ready" {
		t.Fatalf("openh264 block = %v", doc["openh264"])
	}
}

func TestPortPacksAndVersions(t *testing.T) {
	ext := portNewFake(t, "")
	doc := portToolJSON(t, portCallTool(t, ext, Doc{"contribution": PacksTool}))
	if portAsIntMust(t, doc["count"]) != 2 {
		t.Fatalf("count = %v", doc["count"])
	}
	packs := doc["packs"].([]any)
	if asString(asDoc(packs[0])["id"]) != "geo" || asString(asDoc(packs[1])["id"]) != "geo-night" {
		t.Fatalf("order = %v", packs)
	}
	if _, ok := asDoc(packs[0])["versions"]; ok {
		t.Fatal("versions must be absent without the flag")
	}
	if doc["pack_path_in_use"] != false {
		t.Fatalf("pack_path_in_use = %v", doc["pack_path_in_use"])
	}
	doc = portToolJSON(t, portCallTool(t, ext,
		Doc{"contribution": PacksTool, "args": Doc{"versions": true}}))
	packs = doc["packs"].([]any)
	versions := asDoc(packs[0])["versions"].([]any)
	if portAsIntMust(t, versions[0]) != 2 {
		t.Fatalf("versions = %v", versions)
	}
	// The ui requested the versions query.
	var found bool
	for _, c := range ext.Calls() {
		if c.method == "GET" && c.path == "/packs?versions=1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing versions request: %+v", ext.Calls())
	}
}

func TestPortPacksLocalDirectoryInForce(t *testing.T) {
	ext := portNewFake(t, "/srv/packs/local")
	doc := portToolJSON(t, portCallTool(t, ext, Doc{"contribution": PacksTool}))
	if doc["pack_path_in_use"] != true {
		t.Fatalf("pack_path_in_use = %v", doc["pack_path_in_use"])
	}
	packs := doc["packs"].([]any)
	sources := []string{
		asString(asDoc(packs[0])["source"]),
		asString(asDoc(packs[1])["source"]),
		asString(asDoc(packs[2])["source"]),
	}
	if strings.Join(sources, ",") != "upload,upload,local" {
		t.Fatalf("sources = %v", sources)
	}
}

func TestPortBadArgumentsAndUnknownTools(t *testing.T) {
	ext := portNewFake(t, "")
	cases := []struct {
		name any
		args any
		code string
	}{
		{StatusTool, Doc{"x": 1}, "invalid_args"},
		{PacksTool, Doc{"versions": "yes"}, "invalid_args"},
		{PacksTool, Doc{"pack": "geo"}, "invalid_args"},
		{PacksTool, []any{1}, "invalid_args"},
		{"avatar2d_pack", Doc{}, "no_contribution"},
		{nil, Doc{}, "no_contribution"},
	}
	for _, tc := range cases {
		params := Doc{"contribution": tc.name}
		if tc.args != nil {
			params["args"] = tc.args
		}
		_, err := Handle(ext, "mcp_tools.call", params)
		portAssertErrorCode(t, err, tc.code)
	}
}

func TestPortNotReady(t *testing.T) {
	ext := &portFakeBackend{
		ready:    false,
		settings: Doc{},
		status:   Doc{"state": "installing", "message": "正在安装", "done": 2, "total": 16},
	}
	doc := portToolJSON(t, portCallTool(t, ext, Doc{"contribution": StatusTool, "args": Doc{}}))
	want := Doc{"state": "installing", "message": "正在安装", "done": 2, "total": 16}
	if got := asDoc(doc["extension"]); !portDocsEqual(got, want) {
		t.Fatalf("extension = %v, want %v", got, want)
	}
	if _, err := Handle(ext, "mcp_tools.call", Doc{"contribution": PacksTool}); err == nil {
		t.Fatal("packs while not ready must fail")
	} else {
		ue, ok := err.(*Error)
		if !ok || ue.Code != "not_ready" {
			t.Fatalf("err = %T %v", err, err)
		}
		if !strings.Contains(ue.Message, "installing") {
			t.Fatalf("message %q missing state", ue.Message)
		}
	}
}

func TestPortEngineGone(t *testing.T) {
	ext := portNewFake(t, "")
	ext.failReq = true
	ext.reqErr = &RequestError{Status: 0, Code: "unreachable",
		Message: "连不上数字人引擎（OSError）。"}
	doc := portToolJSON(t, portCallTool(t, ext, Doc{"contribution": StatusTool, "args": Doc{}}))
	if _, ok := doc["engine_error"]; !ok {
		t.Fatal("status must carry engine_error")
	}
	_, err := Handle(ext, "mcp_tools.call", Doc{"contribution": PacksTool})
	portAssertErrorCode(t, err, "engine_error")
}

func TestPortRedact(t *testing.T) {
	in := Doc{
		"key": 1, "api_key": 2, "Token": 3, "key_set": true, "keys": 4,
		"a": []any{Doc{"secret": 5, "b": 6}},
	}
	got := redact(in).(Doc)
	want := Doc{
		"key_set": true, "keys": 4,
		"a": []any{Doc{"b": 6}},
	}
	if !portDocsEqual(got, want) {
		t.Fatalf("redact = %v, want %v", got, want)
	}
}

func TestPortStatusIncludesOpenH264ErrorReason(t *testing.T) {
	ext := &portFakeBackend{
		ready: false,
		status: Doc{"state": "error", "phase": "openh264",
			"openh264": Doc{"state": "error",
				"error": "cannot download OpenH264 from Cisco; check internet access"}},
		settings: Doc{},
	}
	raw := asString(portCallTool(t, ext, Doc{"contribution": StatusTool})["text"])
	if !strings.Contains(raw, "cannot download OpenH264 from Cisco") {
		t.Fatalf("status text missing codec reason:\n%s", raw)
	}
	if !strings.Contains(raw, OpenH264Notice) {
		t.Fatal("status text missing notice")
	}
}

func TestPortToolTextFormatMatchesPythonJSON(t *testing.T) {
	// json.dumps(doc, ensure_ascii=False, indent=1, sort_keys=True)
	got := toolText(Doc{"b": 1, "a": "中文"})
	want := "{\n \"a\": \"中文\",\n \"b\": 1\n}"
	if got != want {
		t.Fatalf("format mismatch:\n got %q\nwant %q", got, want)
	}
}

func TestPortToolTextTruncates(t *testing.T) {
	big := strings.Repeat("x", textMost+50)
	got := toolText(Doc{"big": big})
	if utf8.RuneCountInString(got) > textMost+len("\n…(truncated)") {
		t.Fatalf("truncated text too long: %d", utf8.RuneCountInString(got))
	}
	if !strings.HasSuffix(got, "…(truncated)") {
		t.Fatal("missing truncation marker")
	}
}

func portAsIntMust(t *testing.T, v any) int {
	t.Helper()
	n, ok := asInt(v)
	if !ok {
		t.Fatalf("not an int: %T %v", v, v)
	}
	return n
}

func portDocsEqual(a, b Doc) bool {
	ab, _ := marshalIndentOne(a)
	bb, _ := marshalIndentOne(b)
	return ab == bb
}
