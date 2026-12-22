package ui

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPortQualityTextNamesBothSizes(t *testing.T) {
	auto := Doc{"quality": "auto"}
	st := Doc{"quality": Doc{"pick": 512, "sizes": Doc{"448x768": Doc{"render_ms": 2.5}}}}
	if got := qualityText(st, auto); got != "竖屏 448×768，方形 512 · 每秒 25 帧（方形大小自动）" {
		t.Fatalf("quality text = %q", got)
	}
	st2 := Doc{"quality": Doc{"pick": 720}}
	if got := qualityText(st2, Doc{"quality": "720"}); got != "方形 720 · 每秒 25 帧" {
		t.Fatalf("quality text = %q", got)
	}
	if got := qualityText(Doc{}, auto); got != "自动" {
		t.Fatalf("quality text = %q", got)
	}
}

func TestPortInstallingShowsOpenH264ProgressAndRefreshes(t *testing.T) {
	ext := &portFakeBackend{
		ready:    false,
		settings: Doc{"pack_path": "", "listen": "127.0.0.1:18790", "quality": "auto"},
		status: Doc{"state": "installing", "phase": "downloading", "done": 4, "total": 16,
			"message": "正在下载 Cisco OpenH264 编码库：4/16。"},
	}
	view := portRender(t, ext, Doc{"state": ""})
	progress := portFind(view, "progress", nil)
	if progress == nil {
		t.Fatal("missing progress item")
	}
	if r, _ := asFloat(progress["ratio"]); r != 0.25 {
		t.Fatalf("ratio = %v, want 0.25", r)
	}
	if ra, _ := asInt(view["refresh_after"]); ra != 30 {
		t.Fatalf("refresh_after = %v, want 30", view["refresh_after"])
	}
	texts := portTexts(view)
	for _, want := range []string{"正在准备 OpenH264 编码库", OpenH264Notice,
		"http://127.0.0.1:18790/launch", "POST /api/v1/extensions/avatar2d/packs"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("texts do not contain %q:\n%s", want, texts)
		}
	}
	if strings.Contains(texts, "正在安装依赖") {
		t.Fatalf("obsolete python dependency wording still present:\n%s", texts)
	}
	if portFind(view, "button", map[string]any{"title": "重试"}) != nil {
		t.Fatal("retry button must not show for downloading phase")
	}
}

func TestPortErrorOffersRetry(t *testing.T) {
	ext := &portFakeBackend{
		ready:    false,
		settings: Doc{"pack_path": "", "listen": "127.0.0.1:18790", "quality": "auto"},
		status: Doc{"state": "error", "phase": "failed",
			"message": "OpenH264 编码库下载失败：网络不通。"},
	}
	view := portRender(t, ext, Doc{})
	texts := portTexts(view)
	if !strings.Contains(texts, "OpenH264 编码库下载失败") {
		t.Fatalf("error message missing:\n%s", texts)
	}
	button := portFind(view, "button", map[string]any{"title": "重试"})
	if button == nil {
		t.Fatal("missing retry button")
	}
	actionID := asString(asDoc(button["action"])["id"])
	res := portAction(t, ext, Doc{"action": actionID})
	if ext.retried != 1 {
		t.Fatalf("retried = %d, want 1", ext.retried)
	}
	portCheckView(t, res["view"].(Doc))
	if asString(res["toast"]) == "" {
		t.Fatal("expected a toast")
	}
}

func TestPortSettingsErrorHasNoRetry(t *testing.T) {
	ext := &portFakeBackend{
		ready:    false,
		settings: Doc{"quality": "auto"},
		status:   Doc{"state": "error", "phase": "settings", "message": "「服务地址」不对。"},
	}
	view := portRender(t, ext, Doc{})
	if portFind(view, "button", map[string]any{"title": "重试"}) != nil {
		t.Fatal("settings errors must not offer retry")
	}
}

func TestPortOpenH264ErrorReasonIsShown(t *testing.T) {
	ext := &portFakeBackend{
		ready:    false,
		settings: Doc{"quality": "auto"},
		status: Doc{
			"state": "error", "phase": "openh264",
			"openh264": Doc{"state": "error", "version": "2.7.0",
				"error": "OpenH264 SHA-256 mismatch; refusing to load this file"},
		},
	}
	view := portRender(t, ext, Doc{})
	texts := portTexts(view)
	if !strings.Contains(texts, "SHA-256 mismatch") {
		t.Fatalf("codec error reason missing from UI:\n%s", texts)
	}
	if !strings.Contains(texts, OpenH264Notice) {
		t.Fatalf("notice missing from UI:\n%s", texts)
	}
	if portFind(view, "button", map[string]any{"title": "重试"}) == nil {
		t.Fatal("openh264 phase error should offer retry")
	}

	// A structured top-level status.error reason is surfaced too.
	ext2 := &portFakeBackend{
		ready:    false,
		settings: Doc{"quality": "auto"},
		status:   Doc{"state": "error", "error": Doc{"code": "download", "message": "Cisco download returned HTTP 500"}},
	}
	view2 := portRender(t, ext2, Doc{})
	if !strings.Contains(portTexts(view2), "Cisco download returned HTTP 500") {
		t.Fatal("status.error reason missing")
	}
}

func TestPortLibraryList(t *testing.T) {
	ext := portNewFake(t, "")
	view := portRender(t, ext, Doc{})
	if _, ok := view["refresh_after"]; ok {
		t.Fatal("ready list must not refresh")
	}
	geo := portFind(view, "row", map[string]any{"title": "Geometric placeholder"})
	night := portFind(view, "row", map[string]any{"title": "Night shapes"})
	if geo == nil || night == nil {
		t.Fatal("missing library rows")
	}
	badge := asDoc(geo["badge"])
	if badge == nil || asString(badge["text"]) != "当前" || asString(badge["tone"]) != "positive" {
		t.Fatalf("geo badge = %v", geo["badge"])
	}
	if _, ok := night["badge"]; ok {
		t.Fatal("night must not have a badge")
	}
	geoSub := asString(geo["subtitle"])
	for _, want := range []string{"第 2 版", "512×512", "3.0 MB"} {
		if !strings.Contains(geoSub, want) {
			t.Fatalf("geo subtitle %q missing %q", geoSub, want)
		}
	}
	if !strings.Contains(asString(night["subtitle"]), "2 条提醒") {
		t.Fatalf("night subtitle = %q", night["subtitle"])
	}
	if calls := portFind(view, "metric", map[string]any{"key": "calls"}); asString(calls["value"]) != "0 / 4" {
		t.Fatalf("calls = %v", calls["value"])
	}
	if active := portFind(view, "metric", map[string]any{"key": "active"}); asString(active["value"]) != "Geometric placeholder（第 2 版）" {
		t.Fatalf("active = %v", active["value"])
	}
	if q := portFind(view, "metric", map[string]any{"key": "quality"}); !strings.Contains(asString(q["value"]), "512") {
		t.Fatalf("quality = %v", q["value"])
	}
}

func TestPortDetailsActivateAndDelete(t *testing.T) {
	ext := portNewFake(t, "")
	view := portRender(t, ext, Doc{})
	night := portFind(view, "row", map[string]any{"title": "Night shapes"})
	detail := portAction(t, ext, Doc{"action": asString(asDoc(night["action"])["id"])})["view"].(Doc)
	portCheckView(t, detail)
	var state Doc
	if err := json.Unmarshal([]byte(asString(detail["state"])), &state); err != nil {
		t.Fatal(err)
	}
	if asString(state["view"]) != "pack" || asString(state["pack"]) != "geo-night" {
		t.Fatalf("detail state = %v", state)
	}
	if !strings.Contains(portTexts(detail), "嘴型图没有透明背景。") {
		t.Fatal("warning text missing")
	}
	deleteBtn := portFind(detail, "button", map[string]any{"key": "delete"})
	if deleteBtn == nil || asString(deleteBtn["role"]) != "destructive" {
		t.Fatalf("delete button = %v", deleteBtn)
	}
	if !strings.Contains(asString(asDoc(deleteBtn["action"])["confirm"]), "不能恢复") {
		t.Fatal("delete confirm missing")
	}
	again := portRender(t, ext, Doc{"state": detail["state"]})
	if again["state"] != detail["state"] {
		t.Fatal("redraw with state must keep details state")
	}
	activateID := asString(asDoc(portFind(detail, "button", map[string]any{"key": "activate"})["action"])["id"])
	res := portAction(t, ext, Doc{"action": activateID, "state": detail["state"]})
	if !strings.Contains(asString(res["toast"]), "已设为当前角色") {
		t.Fatalf("activate toast = %q", res["toast"])
	}
	if portFind(res["view"].(Doc), "button", map[string]any{"key": "delete"}) != nil {
		t.Fatal("active pack must not show delete")
	}
	view = portRender(t, ext, Doc{})
	geo := portFind(view, "row", map[string]any{"title": "Geometric placeholder"})
	detail = portAction(t, ext, Doc{"action": asString(asDoc(geo["action"])["id"])})["view"].(Doc)
	deleteID := asString(asDoc(portFind(detail, "button", map[string]any{"key": "delete"})["action"])["id"])
	res = portAction(t, ext, Doc{"action": deleteID, "state": detail["state"]})
	if asString(res["toast"]) != "已删除。" {
		t.Fatalf("delete toast = %q", res["toast"])
	}
	if portFind(res["view"].(Doc), "row", map[string]any{"title": "Geometric placeholder"}) != nil {
		t.Fatal("deleted row still present")
	}
	if st := asString(res["view"].(Doc)["state"]); st != "" && st != "{}" {
		t.Fatalf("list state = %q", st)
	}
}

func TestPortRowsWarningsCount(t *testing.T) {
	row := packRow(Doc{"id": "x", "label": "X", "version": 1, "bytes": 2048}, false)
	if strings.Contains(asString(row["subtitle"]), "提醒") {
		t.Fatalf("row without warnings: %v", row["subtitle"])
	}
	row = packRow(Doc{"id": "x", "warnings": 2}, false)
	if !strings.Contains(asString(row["subtitle"]), "2 条提醒") {
		t.Fatalf("warnings count row: %v", row["subtitle"])
	}
	row = packRow(Doc{"id": "x", "report": Doc{"warnings": []any{Doc{"code": "a"}}}}, false)
	if !strings.Contains(asString(row["subtitle"]), "1 条提醒") {
		t.Fatalf("report warnings row: %v", row["subtitle"])
	}
}

func TestPortStaleAndUnknownActions(t *testing.T) {
	ext := portNewFake(t, "")
	res := portAction(t, ext, Doc{"action": "activate:000000000000"})
	if !strings.Contains(asString(res["toast"]), "不在角色库") {
		t.Fatalf("stale toast = %q", res["toast"])
	}
	res = portAction(t, ext, Doc{"action": "back"})
	if _, ok := res["toast"]; ok {
		t.Fatal("back must not toast")
	}
	res = portAction(t, ext, Doc{"action": "nonsense"})
	if _, ok := res["toast"]; ok {
		t.Fatal("unknown action must not toast")
	}
}

func TestPortEngineRefusalIsShown(t *testing.T) {
	ext := portNewFake(t, "")
	view := portRender(t, ext, Doc{})
	geo := portFind(view, "row", map[string]any{"title": "Geometric placeholder"})
	id := asString(asDoc(geo["action"])["id"])
	handle := strings.SplitN(id, ":", 2)[1]
	res := portAction(t, ext, Doc{"action": "delete:" + handle})
	if !strings.Contains(asString(res["toast"]), "不能删除") {
		t.Fatalf("refusal toast = %q", res["toast"])
	}
}

func TestPortPackPathExplainsAndHidesActivate(t *testing.T) {
	ext := portNewFake(t, "/srv/packs/local")
	view := portRender(t, ext, Doc{})
	texts := portTexts(view)
	if !strings.Contains(texts, "本机角色包目录") || !strings.Contains(texts, "先在扩展设置里把它清空") {
		t.Fatalf("pin explanation missing:\n%s", texts)
	}
	local := portFind(view, "row", map[string]any{"title": "Local shapes"})
	if b := asDoc(local["badge"]); b == nil || asString(b["text"]) != "当前" {
		t.Fatalf("local badge = %v", local["badge"])
	}
	if !strings.Contains(asString(local["subtitle"]), "本机目录") {
		t.Fatal("local subtitle missing source")
	}
	geo := portFind(view, "row", map[string]any{"title": "Geometric placeholder"})
	if _, ok := geo["badge"]; ok {
		t.Fatal("library-selected geo must not badge while pinned")
	}
	detail := portAction(t, ext, Doc{"action": asString(asDoc(geo["action"])["id"])})["view"].(Doc)
	if portFind(detail, "button", map[string]any{"key": "activate"}) != nil {
		t.Fatal("pinned geo detail must not offer activate")
	}
	if portFind(detail, "button", map[string]any{"key": "delete"}) != nil {
		t.Fatal("pinned active-library pack must not offer delete")
	}
	if !strings.Contains(portTexts(detail), "角色库里选中") {
		t.Fatal("selected-library note missing")
	}
	night := portFind(view, "row", map[string]any{"title": "Night shapes"})
	detail = portAction(t, ext, Doc{"action": asString(asDoc(night["action"])["id"])})["view"].(Doc)
	if portFind(detail, "button", map[string]any{"key": "activate"}) != nil {
		t.Fatal("pinned night detail must not offer activate")
	}
	if portFind(detail, "button", map[string]any{"key": "delete"}) == nil {
		t.Fatal("pinned night detail may still delete")
	}
	if !strings.Contains(portTexts(detail), "先在扩展设置里把它清空") {
		t.Fatal("pin note missing on night detail")
	}
	nightHandle := strings.SplitN(asString(asDoc(night["action"])["id"]), ":", 2)[1]
	res := portAction(t, ext, Doc{"action": "activate:" + nightHandle, "state": detail["state"]})
	if !strings.Contains(asString(res["toast"]), "本机角色包目录") {
		t.Fatalf("stale activate toast = %q", res["toast"])
	}
	localDetail := portAction(t, ext, Doc{"action": asString(asDoc(local["action"])["id"])})["view"].(Doc)
	if portFind(localDetail, "button", map[string]any{"key": "activate"}) != nil {
		t.Fatal("local pack must not activate")
	}
	if portFind(localDetail, "button", map[string]any{"key": "delete"}) != nil {
		t.Fatal("local pack must not delete")
	}
	if !strings.Contains(portTexts(localDetail), "本机角色包目录") {
		t.Fatal("local detail missing pin text")
	}
}

// TestPortFlatSupervisorStatusShape matches the Status() document the Go
// supervisor in main.go emits: flat notice/openh264_version and a top-level
// error string on failure, with phase "openh264".
func TestPortFlatSupervisorStatusShape(t *testing.T) {
	installing := &portFakeBackend{
		ready:    false,
		settings: Doc{"quality": "auto", "listen": "127.0.0.1:18790"},
		status: Doc{"state": "installing", "phase": "openh264",
			"message": "正在准备并校验 Cisco OpenH264。",
			"notice":  OpenH264Notice, "openh264_version": "2.7.0"},
	}
	view := portRender(t, installing, Doc{})
	texts := portTexts(view)
	for _, want := range []string{OpenH264Notice, "Cisco OpenH264 2.7.0", "正在准备并校验 Cisco OpenH264。"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("installing view missing %q:\n%s", want, texts)
		}
	}
	if portFind(view, "button", map[string]any{"title": "重试"}) != nil {
		t.Fatal("installing must not show retry")
	}

	reason := "cannot download OpenH264 from Cisco; check internet access"
	failed := &portFakeBackend{
		ready:    false,
		settings: Doc{"quality": "auto"},
		status: Doc{"state": "error", "phase": "openh264", "message": reason,
			"error": reason, "notice": OpenH264Notice, "openh264_version": "2.7.0"},
	}
	fview := portRender(t, failed, Doc{})
	portCheckView(t, fview)
	if !strings.Contains(portTexts(fview), reason) {
		t.Fatal("flat error reason missing")
	}
	if portFind(fview, "button", map[string]any{"title": "重试"}) == nil {
		t.Fatal("openh264 error must offer retry")
	}
	res := portCallTool(t, failed, Doc{"contribution": StatusTool, "args": Doc{}})
	raw := asString(res["text"])
	if !strings.Contains(raw, reason) || !strings.Contains(raw, OpenH264Notice) {
		t.Fatal("status tool missing flat error reason or notice")
	}
	doc := portToolJSON(t, res)
	if c := asDoc(doc["openh264"]); c == nil || asString(c["state"]) != "error" {
		t.Fatalf("normalized openh264 = %v", doc["openh264"])
	}
}

func TestPortHandleUnknownMethodAndContribution(t *testing.T) {
	ext := portNewFake(t, "")
	if _, err := Handle(ext, "nope.method", Doc{}); err == nil {
		t.Fatal("unknown method expected error")
	} else {
		portAssertErrorCode(t, err, "unknown_method")
	}
	if _, err := Handle(ext, "ui.render", Doc{"contribution": "other"}); err == nil {
		t.Fatal("foreign contribution expected error")
	} else {
		portAssertErrorCode(t, err, "no_contribution")
	}
}
