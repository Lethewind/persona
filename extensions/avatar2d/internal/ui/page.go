package ui

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Runtime UI text is Chinese, like the manifest. Actions:
//
//	retry            prepare the OpenH264 codec now
//	open:<h>         a pack's details (h: first 12 hex digits of the pack
//	                 id's SHA-256)
//	activate:<h>     make that pack active from the next call
//	delete:<h>       delete that pack and every kept version (confirm first)
//	back             the list
//
// State is "" for the list or {"view":"pack","pack":"<id>"} for details.

// stateText maps the service state to its Chinese label and UI tone.
var stateText = map[string][2]string{
	"installing": {"正在准备 OpenH264 编码库", "caution"},
	"starting":   {"正在启动", "caution"},
	"ready":      {"运行中", "positive"},
	"error":      {"出错了", "danger"},
	"stopped":    {"已停止", "neutral"},
}

// retryablePhase lists the failure phases the Retry button can fix (a missing
// platform or bad settings need the owner first). "failed" stays the generic
// retryable code from the supervisor.
var retryablePhase = map[string]bool{
	"failed":   true,
	"disk":     true,
	"network":  true,
	"download": true,
	"openh264": true,
	"codec":    true,
	"install":  true,
}

// pinnedNote is shown while the pack_path setting forces the local directory.
const pinnedNote = "设置里填了「本机角色包目录」，通话一直用那个目录里的角色包。要换成角色库里的角色，先在扩展设置里把它清空。"

func sizeText(n any) string {
	if _, isBool := n.(bool); isBool {
		return ""
	}
	f, ok := asFloat(n)
	if !ok || f < 0 {
		return ""
	}
	if f >= 1024*float64(mib) {
		return fmt.Sprintf("%.1f GB", f/(1024*float64(mib)))
	}
	if f >= float64(mib) {
		return fmt.Sprintf("%.1f MB", f/float64(mib))
	}
	kb := int(math.RoundToEven(f / 1024))
	if kb < 1 {
		kb = 1
	}
	return fmt.Sprintf("%d KB", kb)
}

// countValue reads a warnings count from either a number or a list.
func countValue(value any) int {
	if _, ok := value.(bool); ok {
		return 0
	}
	if n, ok := asInt(value); ok {
		return n
	}
	if list, ok := value.([]any); ok {
		return len(list)
	}
	return 0
}

func warningsOf(pack Doc) int {
	if _, ok := pack["warnings"]; ok {
		return countValue(pack["warnings"])
	}
	if report, ok := pack["report"].(Doc); ok {
		return countValue(report["warnings"])
	}
	return 0
}

func textItem(text, style string) Doc {
	item := Doc{"type": "text", "text": runeCut(text, 2000)}
	if style != "" {
		item["style"] = style
	}
	return item
}

func metricItem(key, label, value, tone string) Doc {
	item := Doc{"type": "metric", "key": key, "label": label, "value": runeCut(value, 200)}
	if tone != "" {
		item["tone"] = tone
	}
	return item
}

func canvasText(pack Doc) string {
	size, ok := pack["size"].([]any)
	if !ok || len(size) != 2 {
		return ""
	}
	a, ok1 := asInt(size[0])
	b, ok2 := asInt(size[1])
	if !ok1 || !ok2 {
		return ""
	}
	return fmt.Sprintf("%d×%d", a, b)
}

// packRow builds one library row. pinned means the pack_path setting is in
// force: only the local directory's pack is in use, so a library-selected
// pack gets no Current badge.
func packRow(pack Doc, pinned bool) Doc {
	pid := stringifyOr(pack["id"])
	parts := []string{pid}
	if version, exists := pack["version"]; exists && version != nil {
		parts = append(parts, "第 "+asString(version)+" 版")
	}
	if c := canvasText(pack); c != "" {
		parts = append(parts, c)
	}
	if s := sizeText(pack["bytes"]); s != "" {
		parts = append(parts, s)
	}
	if asString(pack["source"]) == "local" {
		parts = append(parts, "本机目录")
	}
	if n := warningsOf(pack); n > 0 {
		parts = append(parts, fmt.Sprintf("%d 条提醒", n))
	}
	title := runeCut(stringifyOr(pack["label"]), 200)
	if title == "" {
		title = runeCut(pid, 200)
	}
	row := Doc{
		"type":     "row",
		"key":      "pack-" + shortID(pid),
		"title":    title,
		"subtitle": runeCut(strings.Join(parts, " · "), 2000),
		"action":   Doc{"id": "open:" + shortID(pid)},
	}
	badge := false
	if pinned {
		badge = asString(pack["source"]) == "local"
	} else {
		badge = truthy(pack["active"])
	}
	if badge {
		row["badge"] = Doc{"text": "当前", "tone": "positive"}
	}
	return row
}

func stringifyOr(v any) string {
	// Mirrors Python str(v or "") for id/label fields: a falsy value yields "".
	if !truthy(v) {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return asString(v)
}

// qualityText mirrors page._quality_text.
func qualityText(status Doc, settings Doc) string {
	q, _ := status["quality"].(Doc)
	sideVal := any(nil)
	var fps any
	var portrait string
	if q != nil {
		if truthy(q["pick"]) {
			sideVal = q["pick"]
		} else {
			sideVal = q["side"]
		}
		fps = q["fps"]
		if sizes, ok := q["sizes"].(Doc); ok && len(sizes) > 0 {
			portrait = sortedKeys(sizes)[0]
		}
	}
	quality := asString(settings["quality"])
	if quality == "" {
		quality = "auto"
	}
	_, sideIsNum := asFloat(sideVal)
	sideIsStr := false
	if _, ok := sideVal.(string); ok {
		sideIsStr = true
	}
	if _, isBool := sideVal.(bool); isBool {
		sideIsNum, sideIsStr = false, false
	}
	if !sideIsNum && !sideIsStr {
		if quality == "auto" {
			sideVal = nil
		} else {
			sideVal = quality
		}
	}
	if !truthy(sideVal) {
		return "自动"
	}
	text := "方形 " + asString(sideVal)
	if portrait != "" && strings.Contains(portrait, "x") {
		text = "竖屏 " + strings.ReplaceAll(portrait, "x", "×") + "，" + text
	}
	fpsText := asString(fps)
	if !truthy(fps) || fpsText == "" {
		fpsText = "25"
	}
	text += " · 每秒 " + fpsText + " 帧"
	if quality == "auto" {
		text += "（方形大小自动）"
	}
	return text
}

// codecStateName resolves the OpenH264 block's state.
func codecStateName(c Doc) string {
	if c == nil {
		return ""
	}
	if s := asString(c["state"]); s != "" {
		return s
	}
	if ready, ok := c["ready"].(bool); ok {
		if ready {
			return "ready"
		}
		return "error"
	}
	return ""
}

// codecValue is the engine-section metric for the Cisco codec.
func codecValue(c Doc) string {
	ver := asString(c["version"])
	if ver == "" {
		ver = openH264Version
	}
	name := "Cisco OpenH264 " + ver
	state := codecStateName(c)
	switch state {
	case "ready":
		return name
	case "downloading":
		if d, dt, ok := progressFraction(c); ok && dt > 0 {
			return fmt.Sprintf("正在下载 %s（%d/%d）", name, d, dt)
		}
		return "正在下载 " + name
	case "error":
		return name + " 不可用"
	case "disabled":
		return name + " 已关闭"
	case "unavailable":
		return "当前平台不支持 " + name
	default:
		return name
	}
}

// progressFraction reads done/total from a status-like document.
func progressFraction(d Doc) (done, total int, ok bool) {
	t, tok := asInt(d["total"])
	dn, dok := asInt(d["done"])
	if !tok || t <= 0 || !dok {
		return 0, 0, false
	}
	if dn < 0 {
		dn = 0
	}
	if dn > t {
		dn = t
	}
	return dn, t, true
}

// codecItems appends the OpenH264 status metric, its progress and the failure
// reason. The attribution notice is appended by the caller so every view
// carries it.
func codecItems(st Doc) []Doc {
	var items []Doc
	c := codecInfo(st)
	if c == nil {
		// No dedicated block: while the supervisor is still preparing, the
		// generic done/total progress (the Go OpenH264 download) is shown.
		if st != nil && asString(st["state"]) == "installing" {
			if done, total, ok := progressFraction(st); ok {
				items = append(items, progressItem("openh264_progress", "下载 OpenH264", done, total,
					fmt.Sprintf("%d/%d", done, total)))
			}
		}
		return items
	}
	state := codecStateName(c)
	items = append(items, metricItem("openh264", "视频编码", codecValue(c), codecTone(state)))
	if done, total, ok := progressFraction(c); ok {
		items = append(items, progressItem("openh264_progress", "下载 OpenH264", done, total,
			fmt.Sprintf("%d/%d", done, total)))
	} else if state == "downloading" {
		if done, total, ok := progressFraction(st); ok {
			items = append(items, progressItem("openh264_progress", "下载 OpenH264", done, total,
				fmt.Sprintf("%d/%d", done, total)))
		}
	}
	if reason := reasonOf(c["error"]); reason != "" {
		items = append(items, textItem(reason, "secondary"))
	}
	return items
}

func codecTone(state string) string {
	switch state {
	case "ready":
		return "positive"
	case "error", "unavailable":
		return "danger"
	case "disabled":
		return "neutral"
	default: // downloading and unknown
		return "caution"
	}
}

func progressItem(key, label string, done, total int, detail string) Doc {
	ratio := 0.0
	if total > 0 {
		ratio = float64(done) / float64(total)
	}
	return Doc{
		"type":   "progress",
		"key":    key,
		"label":  label,
		"ratio":  ratio,
		"detail": detail,
	}
}

func engineSection(ext Backend) (Doc, string) {
	st := ext.Status()
	if st == nil {
		st = Doc{}
	}
	state := asString(st["state"])
	if state == "" {
		state = "installing"
	}
	label, tone := state, "neutral"
	if lt, known := stateText[state]; known {
		label, tone = lt[0], lt[1]
	}
	items := []Doc{metricItem("state", "引擎", label, tone)}
	msg := asString(st["message"])
	if msg != "" && state != "ready" {
		items = append(items, textItem(msg, "secondary"))
	}

	items = append(items, codecItems(st)...)

	// A structured top-level status.error carries the failure reason the
	// supervisor may store instead of (or in addition to) message.
	if state != "ready" {
		if reason := reasonOf(st["error"]); reason != "" && reason != msg {
			items = append(items, textItem(reason, "secondary"))
		}
	}

	if state == "installing" {
		if done, total, ok := progressFraction(st); ok {
			// A generic progress bar when the codec block did not carry one.
			if !hasKey(items, "openh264_progress") {
				items = append(items, progressItem("progress", "下载 OpenH264", done, total,
					fmt.Sprintf("%d/%d", done, total)))
			}
		}
	}
	if state == "error" && retryable(st) {
		items = append(items, Doc{
			"type":   "button",
			"key":    "retry",
			"title":  "重试",
			"action": Doc{"id": "retry"},
		})
	}

	if state == "ready" {
		engineStatus, err := engineStatusDoc(ext)
		if err != nil {
			items = append(items, textItem("读不到引擎状态："+requestMessage(err), "secondary"))
		} else if engineStatus != nil {
			items = append(items, engineMetrics(ext, engineStatus)...)
		}
	}

	// Cisco attribution is part of every engine section.
	items = append(items, textItem(OpenH264Notice, "secondary"))
	return Doc{"title": "引擎", "items": items}, state
}

func hasKey(items []Doc, key string) bool {
	for _, it := range items {
		if asString(it["key"]) == key {
			return true
		}
	}
	return false
}

func retryable(st Doc) bool {
	if retryablePhase[asString(st["phase"])] {
		return true
	}
	if c := codecInfo(st); c != nil {
		switch codecStateName(c) {
		case "error":
			// A codec block may explicitly mark the failure retryable.
			if r, ok := c["retryable"].(bool); ok {
				return r
			}
			if retryablePhase[asString(c["phase"])] {
				return true
			}
		}
	}
	return false
}

// engineStatusDoc mirrors client.Engine.status: GET /status, falling back to
// GET /health when the engine answers 404 (an engine without /status).
func engineStatusDoc(ext Backend) (Doc, error) {
	doc, err := ext.Request("GET", "/status", nil)
	if err == nil {
		return doc, nil
	}
	if requestStatus(err) == 404 {
		return ext.Request("GET", "/health", nil)
	}
	return nil, err
}

func engineMetrics(ext Backend, es Doc) []Doc {
	var items []Doc
	active, _ := es["active"].(Doc)
	if active == nil {
		active = Doc{}
	}
	if truthy(active["pack"]) || truthy(es["pack"]) {
		name := active["label"]
		if !truthy(name) {
			name = active["pack"]
		}
		if !truthy(name) {
			name = es["pack"]
		}
		version := active["version"]
		if version == nil {
			version = es["version"]
		}
		value := asString(name)
		if version != nil {
			value = fmt.Sprintf("%s（第 %s 版）", value, asString(version))
		}
		items = append(items, metricItem("active", "当前角色", value, ""))
	}
	sessions, sOK := asInt(es["sessions"])
	most, mOK := asInt(es["max_sessions"])
	if sOK && mOK {
		items = append(items, metricItem("calls", "通话", fmt.Sprintf("%d / %d", sessions, most), ""))
	}
	items = append(items, metricItem("quality", "画面", qualityText(es, ext.Settings()), ""))
	if library, ok := es["library"].(Doc); ok {
		if bytes, ok := asInt(library["bytes"]); ok {
			limit := mib * 1024
			if l, ok := asInt(library["limit"]); ok && l > 0 {
				limit = l
			}
			items = append(items, metricItem("usage", "角色库占用",
				sizeText(bytes)+" / "+sizeText(limit), ""))
		}
	}
	return items
}

// pinned reports whether the pack_path setting is in force. flag is the
// GET /packs "pack_path" value when the caller has it.
func pinned(ext Backend, flag any) bool {
	if b, ok := flag.(bool); ok {
		return b
	}
	settings := ext.Settings()
	if settings != nil {
		if b, ok := settings["pack_path"].(string); ok {
			return b != ""
		}
		if b, ok := settings["pack_path"].(bool); ok {
			return b
		}
	}
	return false
}

func librarySection(ext Backend) Doc {
	lib, err := ext.Request("GET", "/packs", nil)
	if err != nil {
		return Doc{"title": "角色库", "items": []Doc{textItem("读不到角色库："+requestMessage(err), "")}}
	}
	packs := packList(lib)
	pin := pinned(ext, lib["pack_path"])
	items := []Doc{}
	for _, p := range packs {
		pd := asDoc(p)
		if pd == nil || asString(pd["id"]) == "" {
			continue
		}
		items = append(items, packRow(pd, pin))
		if len(items) >= 200 {
			break
		}
	}
	if len(items) == 0 {
		items = append(items, textItem("角色库是空的。照下面的说明上传一个角色包。", ""))
	}
	if pin {
		items = append([]Doc{textItem(pinnedNote, "secondary")}, items...)
	}
	footer := "点一个角色可以看详情或删除。每个角色保留最近 3 个版本；整个角色库最多 1 GiB。"
	if !pin {
		footer = "点一个角色可以设为当前或删除。每个角色保留最近 3 个版本；整个角色库最多 1 GiB。"
	}
	for _, p := range packs {
		pd := asDoc(p)
		if pd != nil && asString(pd["source"]) == "local" {
			footer += "「本机目录」来自设置里的本机角色包目录。"
			break
		}
	}
	return Doc{"title": "角色库", "items": items, "footer": footer}
}

func asDoc(v any) Doc {
	if d, ok := v.(Doc); ok {
		return d
	}
	return nil
}

// packList normalizes the /packs answer like client.library: a missing or
// wrong-typed packs becomes an empty list.
func packList(lib Doc) []any {
	if lib == nil {
		return nil
	}
	if packs, ok := lib["packs"].([]any); ok {
		return packs
	}
	return nil
}

func helpSections(ext Backend) []Doc {
	listen := "127.0.0.1:18790"
	if s := ext.Settings(); s != nil {
		if l := asString(s["listen"]); l != "" {
			listen = l
		}
	}
	upload := []Doc{
		textItem("App 里直接选文件上传，要等 Persona 的新版本。现在可以在一台有完整权限的设备上，把 zip 文件作为请求体发给 hub：", ""),
		textItem("POST /api/v1/extensions/avatar2d/packs?name=<文件名>.zip", "code"),
		textItem("加上 &activate=1，导入后直接设为当前角色。zip 可以是做好的角色包（有 pack.json），也可以是零件："+
			"底图 base.png、眼睛和嘴的零件图，加一个写着位置框的 rects.json。哪里不对会用白话说清楚、怎么改。"+
			"压缩包最大 200 MB，解开后最大 300 MB。", "secondary"),
	}
	voice := []Doc{
		textItem("在「实时语音」扩展的设置里填：", ""),
		textItem("数字人服务：http://"+listen+"/launch", "code"),
		textItem("数字人服务 Key：在有完整权限的设备上 GET /api/v1/extensions/avatar2d/service，填回答里的 key；"+
			"也可以在 hub 这台机器上读这个扩展数据目录里的 keys/service.key。", "secondary"),
		textItem("LiveKit 服务器和它的 API Key、Secret 照实时语音的说明填。两个扩展都要装在 hub 这台机器上，"+
			"并且都关掉沙盒：实时语音要连到本机的 "+listen+"。", "secondary"),
		Doc{"type": "link", "key": "docs", "title": "使用说明", "url": DocsURL},
	}
	return []Doc{
		{"title": "上传角色包", "items": upload},
		{"title": "接到实时语音", "items": voice},
	}
}

func listView(ext Backend) Doc {
	engine, state := engineSection(ext)
	sections := []Doc{engine}
	if state == "ready" {
		sections = append(sections, librarySection(ext))
	}
	sections = append(sections, helpSections(ext)...)
	view := Doc{"title": "2D 数字人", "sections": sections, "state": ""}
	if state == "installing" || state == "starting" {
		view["refresh_after"] = 30
	}
	return view
}

func packView(ext Backend, packID string) Doc {
	pack, err := ext.Request("GET", "/packs/"+pyQuote(packID), nil)
	if err != nil {
		if requestStatus(err) == 404 {
			return listView(ext)
		}
		stateJSON, _ := json.Marshal(Doc{"view": "pack", "pack": packID})
		return Doc{
			"title": "角色",
			"state": string(stateJSON),
			"sections": []Doc{{"items": []Doc{
				textItem("读不到这个角色："+requestMessage(err), ""),
				Doc{"type": "button", "title": "返回", "action": Doc{"id": "back"}},
			}}},
		}
	}
	if pack == nil {
		pack = Doc{}
	}
	pid := stringifyOr(pack["id"])
	if pid == "" {
		pid = packID
	}
	items := []Doc{metricItem("id", "id", pid, "")}
	if version, exists := pack["version"]; exists && version != nil {
		items = append(items, metricItem("version", "版本", "第 "+asString(version)+" 版", ""))
	}
	if c := canvasText(pack); c != "" {
		items = append(items, metricItem("size", "画布", c, ""))
	}
	if s := sizeText(pack["bytes"]); s != "" {
		items = append(items, metricItem("bytes", "占用", s, ""))
	}
	if variants, ok := pack["variants"].([]any); ok && len(variants) > 0 {
		names := make([]string, 0, len(variants))
		for _, v := range variants {
			if vd := asDoc(v); vd != nil {
				n := asString(vd["label"])
				if n == "" {
					n = asString(vd["id"])
				}
				names = append(names, n)
			} else {
				names = append(names, asString(v))
			}
		}
		items = append(items, textItem("外观："+strings.Join(names, "、"), "secondary"))
	}
	if asString(pack["source"]) == "local" {
		items = append(items, textItem("来自设置里的本机角色包目录，原地读取。", "secondary"))
	}
	report := asDoc(pack["report"])
	if report == nil {
		report = Doc{}
	}
	var warnings []any
	if w, ok := report["warnings"].([]any); ok {
		warnings = w
	} else if w, ok := pack["warnings"].([]any); ok {
		warnings = w
	}
	problems := []Doc{}
	shown := warnings
	if len(shown) > warningsShown {
		shown = shown[:warningsShown]
	}
	for _, w := range shown {
		wd := asDoc(w)
		if wd == nil {
			continue
		}
		msg := asString(wd["message"])
		if msg == "" {
			msg = asString(wd["code"])
		}
		problems = append(problems, textItem("· "+msg, ""))
	}
	if len(warnings) > warningsShown {
		problems = append(problems, textItem(fmt.Sprintf("还有 %d 条提醒。", len(warnings)-warningsShown), "secondary"))
	}

	buttons := []Doc{}
	active := truthy(pack["active"])
	pin := pinned(ext, nil)
	switch {
	case asString(pack["source"]) == "local":
		buttons = append(buttons, textItem("要换掉或停用它，改扩展设置里的「本机角色包目录」。", "secondary"))
	case active && pin:
		buttons = append(buttons, textItem("这是角色库里选中的角色。"+pinnedNote, "secondary"))
	case active:
		buttons = append(buttons, textItem("这是当前角色。要删除它，先把别的角色设为当前。", "secondary"))
	default:
		if pin {
			buttons = append(buttons, textItem(pinnedNote, "secondary"))
		} else {
			buttons = append(buttons, Doc{
				"type": "button", "key": "activate", "title": "设为当前",
				"action": Doc{"id": "activate:" + shortID(pid)},
			})
		}
		label := asString(pack["label"])
		if label == "" {
			label = pid
		}
		buttons = append(buttons, Doc{
			"type": "button", "key": "delete", "title": "删除这个角色", "role": "destructive",
			"action": Doc{
				"id":      "delete:" + shortID(pid),
				"confirm": "删除「" + runeCut(label, 200) + "」和它保留的所有版本？删除后不能恢复。",
			},
		})
	}
	buttons = append(buttons, Doc{"type": "button", "key": "back", "title": "返回", "action": Doc{"id": "back"}})

	sections := []Doc{{"title": "角色", "items": items}}
	if len(problems) > 0 {
		sections = append(sections, Doc{"title": "提醒（可以照常使用）", "items": problems})
	}
	sections = append(sections, Doc{"items": buttons})

	title := asString(pack["label"])
	if title == "" {
		title = pid
	}
	stateJSON, _ := json.Marshal(Doc{"view": "pack", "pack": pid})
	return Doc{
		"title":    runeCut(title, 200),
		"sections": sections,
		"state":    string(stateJSON),
	}
}

func stateParams(params Doc) Doc {
	raw := asString(params["state"])
	if raw == "" {
		return Doc{}
	}
	var doc Doc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc == nil {
		return Doc{}
	}
	return doc
}

// Render answers ui.render.
func Render(ext Backend, params Doc) Doc {
	st := stateParams(params)
	if asString(st["view"]) == "pack" {
		if pid, ok := st["pack"].(string); ok && pid != "" && ext.Ready() {
			return packView(ext, pid)
		}
	}
	return listView(ext)
}

// resolve maps a 12-hex action handle back to a live pack id.
func resolve(ext Backend, h string) (string, error) {
	lib, err := ext.Request("GET", "/packs", nil)
	if err != nil {
		return "", err
	}
	for _, p := range packList(lib) {
		pd := asDoc(p)
		if pd == nil {
			continue
		}
		if pid, ok := pd["id"].(string); ok && pid != "" && shortID(pid) == h {
			return pid, nil
		}
	}
	return "", nil
}

// Action answers ui.action: {view, toast?}.
func Action(ext Backend, params Doc) Doc {
	act := asString(params["action"])
	verb, arg, _ := strings.Cut(act, ":")
	if verb == "retry" {
		ext.Retry()
		return Doc{"view": listView(ext), "toast": "开始重新下载并校验 OpenH264 编码库。"}
	}
	if verb != "open" && verb != "activate" && verb != "delete" || !ext.Ready() {
		return Doc{"view": listView(ext)}
	}
	pid := ""
	if arg != "" {
		resolved, err := resolve(ext, arg)
		if err != nil {
			return Doc{"view": listView(ext), "toast": requestMessage(err)}
		}
		pid = resolved
	}
	if pid == "" {
		return Doc{"view": listView(ext), "toast": "这个角色已经不在角色库里了。"}
	}
	if verb == "open" {
		return Doc{"view": packView(ext, pid)}
	}
	if verb == "activate" && pinned(ext, nil) {
		return Doc{"view": packView(ext, pid), "toast": pinnedNote}
	}
	if verb == "activate" {
		if _, err := ext.Request("PUT", "/active", Doc{"pack": pid, "when": "next_call"}); err != nil {
			return Doc{"view": packView(ext, pid), "toast": requestMessage(err)}
		}
		return Doc{"view": packView(ext, pid), "toast": "已设为当前角色，下一通电话开始用。"}
	}
	if _, err := ext.Request("DELETE", "/packs/"+pyQuote(pid), nil); err != nil {
		return Doc{"view": packView(ext, pid), "toast": requestMessage(err)}
	}
	return Doc{"view": listView(ext), "toast": "已删除。"}
}
