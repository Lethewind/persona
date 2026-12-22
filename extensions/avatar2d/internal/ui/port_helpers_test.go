package ui

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// The fake backend supplies
// two synthetic packs, the local pack, the 409 in_use / pack_path_set
// refusals and the redaction case (the /status service carries a key that
// redaction must remove).

type portCall struct {
	method string
	path   string
	body   Doc
}

type portFakeBackend struct {
	mu          sync.Mutex
	status      Doc
	ready       bool
	settings    Doc
	retried     int
	invalidated int
	packPath    string
	packs       []Doc
	engine      Doc
	failReq     bool
	reqErr      error
	calls       []portCall
}

func portNewFake(t *testing.T, packPath string) *portFakeBackend {
	t.Helper()
	f := &portFakeBackend{
		ready:    true,
		packPath: packPath,
		settings: Doc{"pack_path": packPath, "listen": "127.0.0.1:18790",
			"max_sessions": 4, "quality": "auto"},
		status: Doc{"state": "ready", "message": "运行中。",
			"openh264": Doc{"state": "ready", "version": "2.7.0"}},
	}
	f.packs = []Doc{
		{
			"id": "geo", "label": "Geometric placeholder", "version": 2,
			"size": []any{512, 512}, "bytes": 3 * mib,
			"variants": []any{Doc{"id": "base", "label": "Default"}},
			"source":   "upload", "active": true,
			"report": Doc{"warnings": []any{}},
		},
		{
			"id": "geo-night", "label": "Night shapes", "version": 1,
			"size": []any{720, 720}, "bytes": 5 * mib,
			"variants": []any{Doc{"id": "base", "label": "Default"}},
			"source":   "upload", "active": false,
			"report": Doc{"warnings": []any{
				Doc{"code": "no_alpha", "message": "嘴型图没有透明背景。", "file": "mouth/A.png"},
				Doc{"code": "missing_shape", "message": "缺嘴型『O』。", "file": nil},
			}},
		},
	}
	if packPath != "" {
		f.packs = append(f.packs, Doc{
			"id": "local-geo", "label": "Local shapes", "version": 0,
			"size": []any{512, 512}, "bytes": 2 * mib,
			"variants": []any{Doc{"id": "base", "label": "Default"}},
			"source":   "local", "active": false,
			"report": Doc{"warnings": []any{}},
		})
	}
	f.engine = f.portStatusDoc()
	return f
}

func (f *portFakeBackend) Status() Doc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return portCloneDoc(f.status)
}

func (f *portFakeBackend) Ready() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ready
}

func (f *portFakeBackend) Retry() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retried++
}

func (f *portFakeBackend) Invalidate() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated++
}

func (f *portFakeBackend) Settings() Doc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return portCloneDoc(f.settings)
}

func (f *portFakeBackend) record(method, path string, body Doc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, portCall{method: method, path: path, body: portCloneDoc(body)})
}

func (f *portFakeBackend) Calls() []portCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]portCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func portCloneDoc(v Doc) Doc {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out Doc
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}

func portCloneAny(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func (f *portFakeBackend) activePack() Doc {
	for _, p := range f.packs {
		if truthy(p["active"]) {
			return p
		}
	}
	return f.packs[0]
}

func (f *portFakeBackend) portStatusDoc() Doc {
	a := f.activePack()
	return Doc{
		"state": "ready", "sessions": 0, "max_sessions": 4,
		"pack": a["id"], "version": a["version"],
		"service": Doc{
			"url":     "http://127.0.0.1:18792/launch",
			"key_set": true,
			"key":     "fake-service-key-for-tests",
		},
		"active": Doc{"pack": a["id"], "version": a["version"],
			"label": a["label"], "source": a["source"]},
		"quality": Doc{"pick": 512, "fixed": false},
		"library": Doc{"bytes": 8 * mib, "limit": 1024 * mib},
	}
}

// Request implements the management routes the UI uses, with the fake backend's
// semantics.
func (f *portFakeBackend) Request(method, path string, body Doc) (Doc, error) {
	f.record(method, path, body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReq {
		return nil, f.reqErr
	}
	p := path
	query := ""
	if i := strings.IndexByte(p, '?'); i >= 0 {
		query = p[i+1:]
		p = p[:i]
	}
	switch {
	case method == "GET" && p == "/health":
		a := f.activePack()
		return Doc{"state": "ready", "sessions": 0, "max_sessions": 4,
			"pack": a["id"], "version": a["version"]}, nil
	case method == "GET" && p == "/status":
		return f.portStatusDoc(), nil
	case method == "GET" && p == "/packs":
		versions := strings.Contains(query, "versions=1") || strings.Contains(query, "versions=true")
		out := []any{}
		for _, pack := range f.packs {
			entry := Doc{}
			for k, v := range pack {
				if k == "report" {
					continue
				}
				entry[k] = portCloneAny(v)
			}
			report := asDoc(pack["report"])
			warns := []any{}
			if report != nil {
				if w, ok := report["warnings"].([]any); ok {
					warns = w
				}
			}
			entry["warnings"] = len(warns)
			if versions {
				entry["versions"] = []any{pack["version"]}
			}
			out = append(out, entry)
		}
		return Doc{"packs": out, "pack_path": f.packPath != ""}, nil
	case method == "GET" && strings.HasPrefix(p, "/packs/"):
		id, _ := url.PathUnescape(strings.TrimPrefix(p, "/packs/"))
		for _, pack := range f.packs {
			if asString(pack["id"]) == id {
				return portCloneDoc(pack), nil
			}
		}
		return nil, &RequestError{Status: 404, Code: "unknown_pack", Message: "没有这个角色包。"}
	case method == "PUT" && p == "/active":
		if f.packPath != "" {
			return nil, &RequestError{Status: 409, Code: "pack_path_set",
				Message: "设置里填了本机角色包目录，正在用它。"}
		}
		pid := asString(body["pack"])
		var target Doc
		for _, pack := range f.packs {
			if asString(pack["id"]) == pid {
				target = pack
			}
		}
		if target == nil {
			return nil, &RequestError{Status: 404, Code: "unknown_pack", Message: "没有这个角色包。"}
		}
		for _, pack := range f.packs {
			pack["active"] = asString(pack["id"]) == pid
		}
		f.engine = f.portStatusDoc()
		return Doc{"pack": pid, "version": target["version"], "when": "next_call"}, nil
	case method == "DELETE" && strings.HasPrefix(p, "/packs/"):
		id, _ := url.PathUnescape(strings.TrimPrefix(p, "/packs/"))
		for i, pack := range f.packs {
			if asString(pack["id"]) != id {
				continue
			}
			if truthy(pack["active"]) {
				return nil, &RequestError{Status: 409, Code: "in_use", Message: "这是当前角色，不能删除。"}
			}
			f.packs = append(f.packs[:i], f.packs[i+1:]...)
			return Doc{"deleted": id}, nil
		}
		return nil, &RequestError{Status: 404, Code: "unknown_pack", Message: "没有这个角色包。"}
	default:
		return nil, &RequestError{Status: 404, Code: "not_found", Message: "没有这个接口。"}
	}
}

// -- view validation ported from support/test_page.check_view

var portRequired = map[string][]string{
	"text":     {"text"},
	"metric":   {"label", "value"},
	"progress": {"label", "ratio"},
	"row":      {"title"},
	"button":   {"title", "action"},
	"link":     {"title", "url"},
	"divider":  {},
}

var portTones = map[string]bool{"neutral": true, "positive": true, "caution": true, "danger": true}
var portStyles = map[string]bool{"body": true, "secondary": true, "caption": true, "code": true,
	"title": true, "headline": true}

func portAsSlice(v any) []Doc {
	switch t := v.(type) {
	case []Doc:
		return t
	case []any:
		out := []Doc{}
		for _, x := range t {
			if d := asDoc(x); d != nil {
				out = append(out, d)
			}
		}
		return out
	}
	return nil
}

func portCheckView(t *testing.T, v Doc) Doc {
	t.Helper()
	if v == nil {
		t.Fatal("view is nil")
	}
	sections := portAsSlice(v["sections"])
	if sections == nil {
		t.Fatal("view.sections is not a list")
	}
	if state, ok := v["state"].(string); ok {
		if len([]byte(state)) > 16*1024 {
			t.Fatal("state exceeds 16 KiB")
		}
	} else if v["state"] != nil {
		t.Fatalf("state is not a string: %T", v["state"])
	}
	if ra, ok := v["refresh_after"]; ok {
		if f, isNum := asFloat(ra); !isNum || f < 30 {
			t.Fatalf("refresh_after must be >= 30, got %v", ra)
		}
	}
	count, keys := 0, map[string]bool{}
	var checkStrings func(any)
	checkStrings = func(value any) {
		switch t2 := value.(type) {
		case string:
			if len([]rune(t2)) > 2000 {
				t.Fatalf("string exceeds 2000 chars: %.40s", t2)
			}
		case Doc:
			for _, x := range t2 {
				checkStrings(x)
			}
		case []Doc:
			for _, x := range t2 {
				checkStrings(x)
			}
		case []any:
			for _, x := range t2 {
				checkStrings(x)
			}
		}
	}
	checkStrings(v)
	for _, section := range sections {
		for k := range section {
			if k != "title" && k != "footer" && k != "items" {
				t.Fatalf("unexpected section key %q", k)
			}
		}
		for _, item := range portAsSlice(section["items"]) {
			count++
			kind := asString(item["type"])
			req, known := portRequired[kind]
			if !known {
				t.Fatalf("unknown item type %q", kind)
			}
			for _, field := range req {
				if _, ok := item[field]; !ok {
					t.Fatalf("%s needs %s", kind, field)
				}
			}
			if tone := asString(item["tone"]); tone != "" && !portTones[tone] {
				t.Fatalf("bad tone %q", tone)
			}
			if badge := asDoc(item["badge"]); badge != nil {
				bt := asString(badge["tone"])
				if bt == "" {
					bt = "neutral"
				}
				if !portTones[bt] {
					t.Fatalf("bad badge tone %q", bt)
				}
				if asString(badge["text"]) == "" {
					t.Fatal("badge needs text")
				}
			}
			if style := asString(item["style"]); style != "" && !portStyles[style] {
				t.Fatalf("bad style %q", style)
			}
			if kind == "link" {
				if !strings.HasPrefix(asString(item["url"]), "https://") {
					t.Fatal("link url must be https")
				}
			}
			if kind == "progress" {
				r, _ := asFloat(item["ratio"])
				if r < 0 || r > 1 {
					t.Fatalf("progress ratio out of range: %v", r)
				}
			}
			if action := asDoc(item["action"]); action != nil {
				id := asString(action["id"])
				if len(id) < 1 || len(id) > 128 {
					t.Fatalf("action id length out of range: %d", len(id))
				}
			}
			if key := asString(item["key"]); key != "" {
				if keys[key] {
					t.Fatalf("duplicate item key %q", key)
				}
				keys[key] = true
			}
		}
	}
	if count > 300 {
		t.Fatalf("too many items: %d", count)
	}
	return v
}

func portTexts(v Doc) string {
	var out []string
	for _, s := range portAsSlice(v["sections"]) {
		out = append(out, asString(s["title"]), asString(s["footer"]))
		for _, i := range portAsSlice(s["items"]) {
			for _, k := range []string{"text", "label", "value", "title", "subtitle"} {
				out = append(out, asString(i[k]))
			}
		}
	}
	return strings.Join(out, "\n")
}

func portFind(v Doc, kind string, match map[string]any) Doc {
	for _, s := range portAsSlice(v["sections"]) {
		for _, i := range portAsSlice(s["items"]) {
			if asString(i["type"]) != kind {
				continue
			}
			ok := true
			for k, val := range match {
				if i[k] != val {
					ok = false
				}
			}
			if ok {
				return i
			}
		}
	}
	return nil
}

func portRender(t *testing.T, ext Backend, params Doc) Doc {
	t.Helper()
	if params == nil {
		params = Doc{}
	}
	params["contribution"] = ID
	res, err := Handle(ext, "ui.render", params)
	if err != nil {
		t.Fatalf("render error: %v", err)
	}
	return portCheckView(t, res.(Doc))
}

func portAction(t *testing.T, ext Backend, params Doc) Doc {
	t.Helper()
	if params == nil {
		params = Doc{}
	}
	params["contribution"] = ID
	res, err := Handle(ext, "ui.action", params)
	if err != nil {
		t.Fatalf("action error: %v", err)
	}
	return res.(Doc)
}

func portCallTool(t *testing.T, ext Backend, params Doc) Doc {
	t.Helper()
	res, err := Handle(ext, "mcp_tools.call", params)
	if err != nil {
		t.Fatalf("tool error: %v", err)
	}
	return res.(Doc)
}

func portToolJSON(t *testing.T, res Doc) Doc {
	t.Helper()
	text := asString(res["text"])
	var doc Doc
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("tool text is not JSON: %v\n%s", err, text)
	}
	return doc
}

func portAssertErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %s, got nil", code)
	}
	ue, ok := err.(*Error)
	if !ok {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if ue.Code != code {
		t.Fatalf("code = %q, want %q (message %q)", ue.Code, code, ue.Message)
	}
}
