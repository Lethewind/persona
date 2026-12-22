package store

// Every problem is {"code", "message", "file"}. Localized messages and
// stable error codes are part of the management API.

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const MiB = 1024 * 1024

// Problem is one plain-language problem dict. File is nil when the problem is
// not about a file inside the upload (JSON null).
type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	File    any    `json:"file"`
}

// EXPRESSION_NAMES are the contract expressions and their plain names.
var expressionNames = map[string]string{
	"smile":     "笑",
	"surprised": "惊讶",
	"thinking":  "思考",
	"blink":     "眨眼",
	"nod":       "点头",
	"tilt":      "歪头",
	"eyes_wide": "睁大眼",
}

var eyeStateNames = map[string]string{
	"open":   "睁眼",
	"half":   "半睁",
	"closed": "闭眼",
	"wide":   "睁大眼",
	"smile":  "笑眼",
}

// messageTemplates are the Python MESSAGES table, copied verbatim.
var messageTemplates = map[string]string{
	"too_big":              "这个压缩包有 {got}，超过 {limit} 上限。去掉用不到的图片，或把 PNG 压缩一下再传。",
	"too_big_stream":       "这个压缩包超过 {limit} 上限。去掉用不到的图片，或把 PNG 压缩一下再传。",
	"unpacked_too_big":     "压缩包解开后有 {got}，超过 {limit} 上限。去掉用不到的图片，或把 PNG 压缩一下再传。",
	"too_many_files":       "压缩包里有 {got} 个文件，超过 {limit} 个的上限。只放角色要用到的图片和位置文件。",
	"too_many_entries":     "压缩包里有 {got} 多个文件，超过 {limit} 个的上限。只放角色要用到的图片和位置文件。",
	"too_many_pixels":      "图片加起来太大：全部解开约要 {got} 内存，导入时最多只能用 {limit}（引擎和通话共用的内存有限），没有导入。{fix}",
	"zip_index_too_big":    "压缩包的文件目录有 {got}，大得不正常（上限 {limit}）：压缩包可能坏了，或者塞了太多文件，为了安全没有导入。重新打包，只放角色要用到的文件。",
	"not_zip":              "这个文件不是 zip 压缩包，或者已经损坏，打不开。请重新打包成 zip 再传。",
	"empty_upload":         "没有收到文件内容（0 字节）。请重新上传。",
	"upload_incomplete":    "文件还没传完：缺第 {missing} 块。把缺的部分补传，或重新上传。",
	"upload_mismatch":      "收到的文件和原文件对不上（{what}），可能传输中断了。请重新上传。",
	"encrypted":            "压缩包设了密码，打不开。请不加密码重新打包。",
	"unsafe_path":          "压缩包里有指向包外的路径或链接（../ 或软链接），为了安全没有导入。（{file}）",
	"symlink":              "压缩包里有指向包外的路径或链接（../ 或软链接），为了安全没有导入。（{file}）",
	"special_file":         "压缩包里有特殊文件（不是普通的文件或文件夹），为了安全没有导入。（{file}）",
	"duplicate":            "压缩包里有两个同名的文件或文件夹（只差大小写也算同名），为了安全没有导入。删掉一个再打包。（{file}）",
	"zip_corrupt":          "压缩包里的 {file} 解不开：压缩包坏了，或者里面记录的大小和实际内容对不上。为了安全没有导入，请重新打包。",
	"disk_full":            "hub 的磁盘空间不够解开这个压缩包（需要约 {need}，只剩 {free}）。先清理 hub 上的空间再试。",
	"too_many_imports":     "已经有 {got} 个导入在等确认。先确认或放弃之前的导入，再传新的。",
	"not_a_pack":           "没认出这是角色包：压缩包里没有 pack.json，也没找到零件图。至少需要：一张底图，睁眼/半睁/闭眼 3 张眼睛，X/A/I/U/E/O 6 张嘴。",
	"missing_rects":        "找到了零件图，但没有位置文件 rects.json，不知道眼睛和嘴该贴在哪。加一个 rects.json，例如 {{\"eyes\": [x, y, 宽, 高], \"mouth\": [x, y, 宽, 高]}}。",
	"too_deep":             "{file} 放得太深了：要放在压缩包的最外层，或最外层的一个文件夹里。重新打包。",
	"several_packs":        "压缩包里有好几个角色（{names}），一次只能导入一个。每个角色单独打一个 zip。",
	"missing_base":         "少了底图（base.png）。所有零件都是贴在底图上的，没有它画不出来。",
	"missing_eyes":         "缺眼睛图：{missing}。眨眼至少要睁眼、半睁、闭眼 3 张。",
	"missing_mouth":        "缺嘴型图：{missing}。说话至少要 X/A/I/U/E/O 6 张嘴。",
	"missing_brows":        "rects.json 里写了眉毛的位置，但没找到眉毛图（brows_<状态>.png）。放进眉毛图，或删掉 rects.json 里的 brows。",
	"missing_overlay":      "叠加图「{name}」没有图片（overlay_{name}.png）。放进这张图，或删掉 rects.json 里的这一项。",
	"missing_file":         "{where} 里写了 {file}，可是压缩包里没有这个文件。把图放进去，或改正 {where} 里的文件名。",
	"both_names":           "同一个零件有两张图：{files}。只留一张。",
	"name_case":            "{where} 里写的是 {got}，压缩包里的文件叫 {actual}，两者只差大小写或写法。文件名要一模一样：改 {where}，或改文件名，再重新打包。",
	"unreadable_png":       "{what}那张图打不开：可能不是 PNG，或者文件坏了（{file}）。",
	"image_too_big":        "{what} {got} 太大（每边最大 {limit}）。把图缩小再导入。",
	"sprite_size":          "{what}是 {got}，位置框是 {expected}，两者要一样大。改图，或把 {where} 里的框改成 {got}。",
	"sprite_size_layer":    "{what}是 {got}，位置框是 {expected}，两者要一样大（也可以导出成和底图一样大的 {canvas} 整张图层）。改图，或把 {where} 里的框改成 {got}。",
	"iris_too_big":         "{what}是 {got}，比眼睛的位置框 {expected} 还大。把眼珠图裁成眼珠本身的大小。",
	"iris_layers":          "眼珠图层里有 {n} 个大小不一样的眼珠（{sizes}）。每只眼睛要画同样大小的眼珠，或者只导出一个。",
	"base_size":            "{what}是 {got}，和画布 {expected} 不一样大。所有底图要一样大。",
	"transparent_part":     "{what}全是透明的，什么也画不出来。检查导出的图层是不是空的。",
	"empty_mask":           "{what}全是黑的或透明的，这块区域不会动。检查遮罩图。",
	"canvas_odd":           "底图是 {got}，宽和高都要是偶数（视频编码的要求）。把底图裁掉或补上 1 像素。",
	"canvas_too_small":     "底图{dim}只有 {got} 像素，太小了（每边至少 {limit} 像素）。",
	"canvas_too_big":       "底图{dim}有 {got} 像素，比引擎目前能直接用的 {limit} 大。先把整套图缩到最长边 {limit} 以内再导入。",
	"rect_outside":         "{part}的位置框超出了底图：{detail}改 {where} 里的框，让它整个落在底图里。",
	"rect_invalid":         "{part}的位置框要写成 [x, y, 宽, 高] 四个整数，现在是 {got}。",
	"rect_missing":         "{where} 里没有{part}的位置框。加上 \"{key}\": [x, y, 宽, 高]，或者把{part}的每张图都导出成和底图一样大的整张图层。",
	"size_mismatch":        "rects.json 里写的画布大小 {got} 和底图 {expected} 不一样。删掉 rects.json 里的 size，或改成 {expected_list}。",
	"bad_json":             "{file} 不是有效的 JSON（{detail}）。用文本编辑器检查逗号、引号和括号。",
	"text_too_big":         "{file} 有 {got}，太大了（最多 {limit}），不像是正常的描述文件，为了安全没有导入。检查是不是放错了文件。",
	"bad_field":            "{file} 里的「{field}」写得不对：应该是 {expected}，现在是 {got}。",
	"missing_field":        "{file} 里的「{field}」少了必填项「{key}」。",
	"unknown_key":          "{file} 里的「{field}」有不认识的一项「{key}」。检查拼写，或删掉它。",
	"wrong_format":         "pack.json 不是这个引擎的角色包格式（format 要是 \"rig2d-pack\"，version 要是 1）。",
	"invalid_id":           "角色 id {got} 不能用：只能用字母、数字和 _ . : -，以字母或数字开头，最长 128 个字符。",
	"sums_mismatch":        "SHA256SUMS 里记的校验和和文件对不上：有文件在打包后被改过或损坏了。重新导出角色包，或删掉 SHA256SUMS 再打包。",
	"unknown":              "导入时遇到了没预料到的问题，没有导入。技术信息：{detail}",
	"library_full":         "角色库已经用了 {used}，加上这个 {add} 会超过 {limit} 上限。先删掉用不到的角色或旧版本。",
	"unknown_import":       "找不到这次导入（暂存只保留 24 小时，可能已经清掉了）。请重新上传。",
	"import_not_ready":     "这次导入还没有通过校验，不能入库。",
	"unknown_pack":         "库里没有角色「{pack}」{version}。",
	"active_delete":        "「{label}」是当前角色，不能删除。先把别的角色设为当前，再删。",
	"local_not_stored":     "本机路径的角色没有存在库里，删不掉。要停用它，就把设置里的角色包路径清空。",
	"unknown_variant":      "角色「{pack}」没有外观「{variant}」。可选：{variants}。",
	"id_taken":             "库里已经有角色「{pack}」。换一个 id，或者作为新版本导入。",
	"bad_request":          "{detail}",
	"local_relative":       "角色包路径要写完整路径（以 / 开头）。",
	"local_missing":        "设置里的角色包路径不存在。检查路径有没有写错。",
	"local_not_dir":        "设置里的角色包路径不是文件夹。要填角色包所在的文件夹（里面有 pack.json）。",
	"local_parts":          "这个文件夹是零件文件夹（有 rects.json，没有 pack.json），不能直接当角色包用。先把它打成 zip 导入。",
	"local_not_pack":       "这个文件夹里没有 pack.json，不是角色包。",
	"local_too_many_files": "这个文件夹里的文件超过 {limit} 个，不像是一个角色包。角色包路径要指向角色包自己的文件夹。",
	"no_alpha":             "{what}没有透明背景，贴上去会是一块方框。建议导出成带透明的 PNG。",
	"expressions":          "这个角色会声明的表情：{yes}。不会声明：{no}。助手发来不会声明的表情时会被忽略。",
	"scaled_copy":          "底图 {got}，最长边超过 {limit}：通话时用按通话画面裁剪缩小的工作副本，原图照样保存；准备工作副本会慢一些、占内存多一些。",
	"eye_bounds":           "{state}图和睁眼图的位置差了约 {px} 像素，眨眼时可能跳一下。让几张眼睛图里眼睛的位置和大小对齐。",
	"unused_files":         "压缩包里有 {count} 张图片没有被 pack.json 用到，没有存进库（例如 {file}）。",
	"library_tight":        "角色库已经用了 {used}，加上这个 {add} 会超过 {limit} 上限；作为新版本导入时删掉的旧版本如果腾不出足够的空间，就入不了库。先删掉用不到的角色或旧版本更稳妥。",
	"library_near_full":    "角色库已经用了 {used}，快到 {limit} 上限了。删掉用不到的角色或旧版本可以腾出空间。",
	"pruned":               "每个角色只保留最近 {keep} 个版本：旧的{versions}已删除。",
}

var memoryFixes = map[string]string{
	"16bit":     "其中 {file} 等 {n} 张是 16 位颜色的 PNG，解开时要多占好几倍内存：把它们导出成 8 位 PNG 再导入。",
	"16bit_one": "其中 {file} 是 16 位颜色的 PNG，解开时要多占好几倍内存：把它导出成 8 位 PNG 再导入。",
	"parts":     "把整张画布大小的零件图裁成各自位置框的大小，或把图缩小一些。",
	"pack":      "把整套图缩小一些（例如缩到最长边 2048 以内）再导入。",
}

var expressionNeeds = map[string]map[string]string{
	"parts": {
		"smile":     "笑眼、笑嘴或脸红的图：eyes_smile.png、mouth_smile.png、overlay_blush.png 任一张",
		"surprised": "睁大眼图或扬眉图：eyes_wide.png 或 brows_up.png",
		"eyes_wide": "睁大眼图或扬眉图：eyes_wide.png 或 brows_up.png",
	},
	"pack": {
		"smile":     "pack.json 的 expressions 里的 smile，或笑眼/笑嘴/脸红的图",
		"surprised": "pack.json 的 expressions 里的 surprised，或睁大眼（eyes 的 wide）/扬眉（brows 的 up）图",
		"eyes_wide": "pack.json 的 expressions 里的 eyes_wide，或睁大眼（eyes 的 wide）/扬眉（brows 的 up）图",
	},
}

// factString renders a template fact the way Python's str() does for the
// values the store passes (strings, ints, floats).
func factString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}

// renderTemplate is str.format_map with the _Facts missing-key behaviour:
// unknown facts render as "…". Doubled braces are literal braces.
func renderTemplate(tmpl string, facts map[string]any) string {
	var b strings.Builder
	runes := []rune(tmpl)
	for i := 0; i < len(runes); {
		c := runes[i]
		if c == '{' && i+1 < len(runes) && runes[i+1] == '{' {
			b.WriteRune('{')
			i += 2
			continue
		}
		if c == '}' && i+1 < len(runes) && runes[i+1] == '}' {
			b.WriteRune('}')
			i += 2
			continue
		}
		if c == '{' {
			end := strings.IndexRune(string(runes[i+1:]), '}')
			if end < 0 {
				b.WriteRune(c)
				i++
				continue
			}
			key := string(runes[i+1 : i+1+end])
			i += 1 + end + 1
			if v, ok := facts[key]; ok {
				b.WriteString(factString(v))
			} else {
				b.WriteString("…")
			}
			continue
		}
		b.WriteRune(c)
		i++
	}
	return b.String()
}

// problem builds a Problem from a template code. Unknown codes fall back to the
// "unknown" template. file is the positional file argument (JSON null when nil).
func problem(code string, file any, facts map[string]any) Problem {
	tmpl, ok := messageTemplates[code]
	if !ok {
		tmpl = messageTemplates["unknown"]
		if facts == nil {
			facts = map[string]any{}
		}
		if _, has := facts["detail"]; !has {
			facts["detail"] = code
		}
	}
	if facts == nil {
		facts = map[string]any{}
	}
	if _, has := facts["file"]; !has {
		if s, ok := file.(string); ok {
			facts["file"] = s
		} else {
			facts["file"] = ""
		}
	}
	if facts["field"] == "(top level)" {
		facts["field"] = "最外层"
	}
	message := renderTemplate(tmpl, facts)
	return Problem{Code: code, Message: message, File: file}
}

// sizeText formats byte counts with binary units ("312 MB", "1.5 MB",
// "380 KB", "1 GB"), ported from messages.size_text.
func sizeText(n int64) string {
	if n < MiB {
		k := (n + 512) / 1024
		if k < 1 {
			k = 1
		}
		return strconv.FormatInt(k, 10) + " KB"
	}
	mb := float64(n) / float64(MiB)
	if mb >= 1000 {
		gb := mb / 1024
		if d := gb - float64(int64(gb)); d < 0.05 || d > 0.95 {
			return strconv.FormatFloat(gb, 'f', 0, 64) + " GB"
		}
		return strconv.FormatFloat(gb, 'f', 1, 64) + " GB"
	}
	if mb < 10 {
		return strconv.FormatFloat(mb, 'f', 1, 64) + " MB"
	}
	return strconv.FormatFloat(mb, 'f', 0, 64) + " MB"
}

func dims(w, h int) string { return strconv.Itoa(w) + "×" + strconv.Itoa(h) }

func joinNames(names []string) string { return strings.Join(names, "、") }

func expressionList(names []string) string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if zh, ok := expressionNames[n]; ok {
			out = append(out, zh)
		} else {
			out = append(out, n)
		}
	}
	return joinNames(out)
}

func memoryFix(kind string, facts map[string]any) string {
	k := kind
	if kind == "16bit" && factInt(facts["n"]) == 1 {
		k = "16bit_one"
	}
	tmpl, ok := memoryFixes[k]
	if !ok {
		tmpl = memoryFixes["pack"]
	}
	return renderTemplate(tmpl, facts)
}

func factInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// ---------------------------------------------------------------------------
// describing fields and files
// ---------------------------------------------------------------------------

var eyeStateRe = regexp.MustCompile(`(?:^|\.)eyes\d*(?:\[\d+\])?(?:\.states)?\.(?P<state>[A-Za-z0-9_-]+)$`)

func eyeStateName(state string) string {
	if zh, ok := eyeStateNames[state]; ok {
		return zh
	}
	return "眼睛『" + state + "』"
}

// describeField is messages.describe_field.
func describeField(field string) string {
	f := strings.TrimSpace(field)
	variant := ""
	if m := regexp.MustCompile(`^variants\[(\d+)\]\.(?:parts\.)?(.*)$`).FindStringSubmatch(f); m != nil {
		if m[2] == "base" {
			return "外观（变体）的底图"
		}
		variant = "外观（变体）的"
		f = m[2]
	}
	f = strings.TrimPrefix(f, "parts.")
	if f == "--base" || f == "base" {
		return "底图"
	}
	if strings.Contains(f, ".iris") || strings.HasPrefix(f, "iris") {
		if strings.Contains(f, ".clip") {
			return variant + "眼珠范围图"
		}
		if strings.Contains(f, ".over") {
			return variant + "眼珠上层图"
		}
		return variant + "眼珠图"
	}
	if m := regexp.MustCompile(`(?:^|\.)mouth(?:\.shapes)?\.([A-Za-z0-9_-]+)$`).FindStringSubmatch(f); m != nil {
		return variant + "嘴型『" + m[1] + "』"
	}
	if m := regexp.MustCompile(`(?:^|\.)brows(?:\.states)?\.([A-Za-z0-9_-]+)$`).FindStringSubmatch(f); m != nil {
		return variant + "眉毛『" + m[1] + "』"
	}
	if m := regexp.MustCompile(`(?:^|\.)overlays\.([A-Za-z0-9_-]+)(?:\.image)?$`).FindStringSubmatch(f); m != nil {
		return variant + "叠加图『" + m[1] + "』"
	}
	if m := eyeStateRe.FindStringSubmatch(f); m != nil {
		return variant + eyeStateName(m[1])
	}
	if m := regexp.MustCompile(`rig\.regions\.([A-Za-z0-9_-]+)\.mask$`).FindStringSubmatch(f); m != nil {
		return "遮罩图（" + m[1] + "）"
	}
	return variant + "图片"
}

// describeFile is messages.describe_file.
func describeFile(rel string) string {
	segs := strings.Split(rel, "/")
	name := segs[len(segs)-1]
	stem := name
	if strings.HasSuffix(strings.ToLower(name), ".png") {
		stem = name[:len(name)-4]
	}
	parent := ""
	if len(segs) > 1 {
		parent = segs[len(segs)-2]
	}
	if stem == "base" || strings.HasSuffix(stem, "_base") {
		return "底图"
	}
	m := regexp.MustCompile(`^(eyes\d*|mouth|brows|overlay)_(.+)$`).FindStringSubmatch(stem)
	kind, item := parent, stem
	if m != nil {
		kind, item = m[1], m[2]
	}
	if strings.HasPrefix(kind, "eyes") {
		if strings.HasPrefix(item, "iris") || strings.HasPrefix(item, "clip") || strings.HasPrefix(item, "over") {
			parts := strings.SplitN(item, "_", 2)
			key := item
			if len(parts) == 2 {
				key = parts[0]
			}
			return describeField("eyes.iris." + key)
		}
		return eyeStateName(item)
	}
	if kind == "mouth" {
		return "嘴型『" + item + "』"
	}
	if kind == "brows" {
		return "眉毛『" + item + "』"
	}
	if kind == "overlay" || kind == "overlays" {
		return "叠加图『" + item + "』"
	}
	return "图片 " + name
}

func imageName(phrase string) string {
	if strings.Contains(phrase, "图") {
		return phrase
	}
	if strings.HasSuffix(phrase, "』") || strings.HasSuffix(phrase, "）") {
		return phrase + "的图"
	}
	return phrase + "图"
}

// describePart returns (plain part name, rects.json key).
func describePart(field string) (string, string) {
	f := strings.TrimSpace(field)
	f = strings.TrimPrefix(f, "parts.")
	if m := regexp.MustCompile(`^overlays\.([A-Za-z0-9_-]+)`).FindStringSubmatch(f); m != nil {
		return "叠加图『" + m[1] + "』", "overlays." + m[1]
	}
	for _, kv := range [][2]string{{"eyes", "眼睛"}, {"mouth", "嘴"}, {"brows", "眉毛"}} {
		if strings.HasPrefix(f, kv[0]) {
			return kv[1], kv[0]
		}
	}
	last := f
	if i := strings.LastIndex(f, "."); i >= 0 {
		last = f[i+1:]
	}
	return "零件", last
}

// rectDetail checks a [x,y,w,h] rect against a canvas.
func rectDetail(got any, cw, ch int) string {
	arr, ok := got.([]any)
	if !ok || len(arr) != 4 {
		return ""
	}
	nums := make([]int, 4)
	for i, v := range arr {
		f, ok := jsonNumber(v)
		if !ok {
			return ""
		}
		nums[i] = int(f)
	}
	x, y, w, h := nums[0], nums[1], nums[2], nums[3]
	var parts []string
	if w < 1 || h < 1 {
		parts = append(parts, "框的宽和高至少要 1 像素，现在是 "+dims(w, h)+"。")
	}
	if x < 0 || y < 0 {
		parts = append(parts, "框的左上角在 ("+strconv.Itoa(x)+", "+strconv.Itoa(y)+")，坐标不能是负数。")
	}
	if x+w > cw {
		parts = append(parts, "框的右边到了 "+strconv.Itoa(x+w)+" 像素，可底图只有 "+strconv.Itoa(cw)+" 宽。")
	}
	if y+h > ch {
		parts = append(parts, "框的下边到了 "+strconv.Itoa(y+h)+" 像素，可底图只有 "+strconv.Itoa(ch)+" 高。")
	}
	return strings.Join(parts, "")
}

// ---------------------------------------------------------------------------
// explaining loader/importer errors
// ---------------------------------------------------------------------------

var whereRe = regexp.MustCompile(`^(?P<file>.*) \((?P<field>[A-Za-z0-9_.\[\]-]+)\): (?P<rest>.*)$`)

type explainCtx struct {
	kind   string
	scrub  []string
	prefix string
	where  string
}

func newExplainCtx(kind string, scrub []string, prefix string) *explainCtx {
	roots := map[string]bool{}
	for _, s := range scrub {
		s = strings.TrimSuffix(s, "/")
		if s != "" {
			roots[s] = true
		}
	}
	list := make([]string, 0, len(roots))
	for r := range roots {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	where := "pack.json"
	if kind == "parts" {
		where = "rects.json"
	}
	return &explainCtx{kind: kind, scrub: list, prefix: prefix, where: where}
}

func (c *explainCtx) clean(text string) string {
	for _, root := range c.scrub {
		text = strings.ReplaceAll(text, root+"/", "")
		text = strings.ReplaceAll(text, root, ".")
	}
	return text
}

func (c *explainCtx) file(name string) *string {
	if name == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	for _, root := range c.scrub {
		if strings.HasPrefix(name, root+"/") {
			v := name[len(root)+1:]
			return &v
		}
	}
	if strings.HasPrefix(name, "/") {
		v := name[strings.LastIndex(name, "/")+1:]
		return &v
	}
	if name == "RECTS.json" {
		v := c.prefix + "rects.json"
		return &v
	}
	if c.kind == "parts" {
		if name == "pack.json" {
			v := c.prefix + "rects.json"
			return &v
		}
		return nil
	}
	v := c.prefix + name
	return &v
}

func (c *explainCtx) baseFile() *string {
	if c.kind == "parts" {
		v := c.prefix + "base.png"
		return &v
	}
	return c.file("pack.json")
}

// Explain turns a rig/importer error (or any error) into a plain problem.
func Explain(err error, kind string, scrub []string, prefix string) Problem {
	line := strings.Join(strings.Fields(err.Error()), " ")
	line = strings.TrimPrefix(line, "the built pack is invalid: ")
	ctx := newExplainCtx(kind, scrub, prefix)
	if p, ok := explainLine(line, ctx); ok {
		return p
	}
	detail := ctx.clean(line)
	if detail == "" {
		detail = "unknown error"
	}
	return problem("unknown", nil, map[string]any{"detail": detail})
}

func jsonDetail(text string) string {
	if m := regexp.MustCompile(`line (\d+) column (\d+)`).FindStringSubmatch(text); m != nil {
		return "第 " + m[1] + " 行第 " + m[2] + " 列附近"
	}
	return "格式不对"
}

func parseJSONLoose(text string) any {
	var v any
	if err := jsonUnmarshal([]byte(text), &v); err != nil {
		return text
	}
	return v
}

var expectedPatterns = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`^an object$`), "一个 {{...}} 对象"},
	{regexp.MustCompile(`^an object \{.*\}$`), "一个 {{...}} 对象"},
	{regexp.MustCompile(`^a non-empty object \{name: path\}$`), "{{名字: 文件}} 对象，至少一项"},
	{regexp.MustCompile(`^a string$`), "文字"},
	{regexp.MustCompile(`^a number$`), "数字"},
	{regexp.MustCompile(`^a list$`), "列表 [...]"},
	{regexp.MustCompile(`^an integer in \[(-?\d+), (-?\d+)\]$`), "{0} 到 {1} 的整数"},
	{regexp.MustCompile(`^a number in \[(-?[\d.]+), (-?[\d.]+)\]$`), "{0} 到 {1} 的数"},
	{regexp.MustCompile(`^\[r, g, b\] with integers 0\.\.255$`), "[红, 绿, 蓝]，每个是 0 到 255 的整数"},
	{regexp.MustCompile(`^a relative path to a \.png file.*$`), "PNG 文件的相对路径"},
	{regexp.MustCompile(`^a file name \(a string\)$`), "文件名"},
	{regexp.MustCompile(`^\[x, y\] canvas coordinates$`), "画布上的点 [x, y]"},
}

func plainExpected(expected string) string {
	for _, e := range expectedPatterns {
		if m := e.re.FindStringSubmatch(expected); m != nil {
			tmpl := e.text
			for i := len(m) - 1; i >= 1; i-- {
				tmpl = strings.ReplaceAll(tmpl, "{"+strconv.Itoa(i-1)+"}", m[i])
			}
			tmpl = strings.ReplaceAll(tmpl, "{{", "{")
			tmpl = strings.ReplaceAll(tmpl, "}}", "}")
			return tmpl
		}
	}
	return expected
}

func rectProblem(field string, got any, cw, ch int, file *string, ctx *explainCtx) Problem {
	part, _ := describePart(field)
	detail := rectDetail(got, cw, ch)
	if detail == "" {
		gotText, ok := got.(string)
		if !ok {
			gotText = jsonMarshal(got)
		}
		return problem("rect_invalid", ptrAny(file), map[string]any{"part": part, "got": gotText})
	}
	return problem("rect_outside", ptrAny(file), map[string]any{
		"part": part, "detail": detail, "where": ctx.where,
	})
}

func ptrAny(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func fieldProblem(field, expected, got string, file *string, ctx *explainCtx) Problem {
	if m := regexp.MustCompile(`inside the (\d+)x(\d+) canvas`).FindStringSubmatch(expected); m != nil {
		if strings.HasSuffix(field, ".rect") || field == "rect" {
			cw, _ := strconv.Atoi(m[1])
			ch, _ := strconv.Atoi(m[2])
			return rectProblem(field, parseJSONLoose(got), cw, ch, file, ctx)
		}
	}
	if field == "size" && strings.Contains(expected, "even") {
		size := parseJSONLoose(got)
		if arr, ok := size.([]any); ok && len(arr) == 2 {
			w, _ := jsonNumber(arr[0])
			h, _ := jsonNumber(arr[1])
			return problem("canvas_odd", ptrAny(ctx.baseFile()), map[string]any{"got": dims(int(w), int(h))})
		}
		return problem("canvas_odd", ptrAny(ctx.baseFile()), map[string]any{"got": got})
	}
	if m := regexp.MustCompile(`^size\[(\d)\]`).FindStringSubmatch(field); m != nil {
		rng := regexp.MustCompile(`in \[(\d+), (\d+)\]`).FindStringSubmatch(expected)
		value := parseJSONLoose(got)
		dim := "的宽"
		if m[1] == "1" {
			dim = "的高"
		}
		if rng != nil {
			lo, _ := strconv.Atoi(rng[1])
			hi, _ := strconv.Atoi(rng[2])
			if v, ok := jsonNumber(value); ok {
				if int(v) > hi {
					return problem("canvas_too_big", ptrAny(ctx.baseFile()), map[string]any{"dim": dim, "got": int(v), "limit": hi})
				}
				if int(v) < lo {
					return problem("canvas_too_small", ptrAny(ctx.baseFile()), map[string]any{"dim": dim, "got": int(v), "limit": lo})
				}
			}
		}
	}
	if strings.Contains(expected, "relative path") && (strings.Contains(got, "..") || strings.HasPrefix(strings.Trim(got, `"`), "/") || strings.HasPrefix(strings.Trim(got, `"`), "\\") || strings.Contains(got, ":")) {
		return problem("unsafe_path", ptrAny(file), nil)
	}
	if field == "id" {
		return problem("invalid_id", ptrAny(file), map[string]any{"got": got})
	}
	if regexp.MustCompile(`^only the keys \[.*\]$`).MatchString(expected) {
		key := strings.Trim(got, `"`)
		f := field
		if i := strings.LastIndex(f, " key"); i >= 0 {
			f = f[:i]
		}
		return problem("unknown_key", ptrAny(file), map[string]any{"field": f, "key": key})
	}
	return problem("bad_field", ptrAny(file), map[string]any{
		"field": field, "expected": plainExpected(expected), "got": got,
	})
}

func imageProblem(fileName, field, rest string, ctx *explainCtx) (Problem, bool) {
	f := ctx.file(fileName)
	phrase := describeField(field)
	if strings.HasSuffix(phrase, "图片") && f != nil {
		phrase = describeFile(*f)
	}
	what := imageName(phrase)
	m := regexp.MustCompile(`^image is (?P<gw>\d+)x(?P<gh>\d+), expected (?P<most>at most )?(?P<ew>\d+)x(?P<eh>\d+) \((?P<why>[^)]*)\)(?: or (?P<cw>\d+)x(?P<ch>\d+) \(a full-canvas layer\))?$`).FindStringSubmatch(rest)
	if m != nil {
		gw, _ := strconv.Atoi(m[1])
		gh, _ := strconv.Atoi(m[2])
		ew, _ := strconv.Atoi(m[4])
		eh, _ := strconv.Atoi(m[5])
		got, expected := dims(gw, gh), dims(ew, eh)
		if strings.HasPrefix(m[6], "the canvas") {
			return problem("base_size", ptrAny(f), map[string]any{"what": what, "got": got, "expected": expected}), true
		}
		if m[3] != "" {
			return problem("iris_too_big", ptrAny(f), map[string]any{"what": what, "got": got, "expected": expected}), true
		}
		if m[7] != "" {
			cw, _ := strconv.Atoi(m[7])
			ch, _ := strconv.Atoi(m[8])
			return problem("sprite_size_layer", ptrAny(f), map[string]any{
				"what": what, "got": got, "expected": expected, "where": ctx.where, "canvas": dims(cw, ch),
			}), true
		}
		return problem("sprite_size", ptrAny(f), map[string]any{
			"what": what, "got": got, "expected": expected, "where": ctx.where,
		}), true
	}
	if regexp.MustCompile(`^(not a PNG file|cannot decode PNG|unsupported PNG)`).MatchString(rest) {
		return problem("unreadable_png", ptrAny(f), map[string]any{"what": phrase}), true
	}
	if m := regexp.MustCompile(`^cannot read \((?P<why>.*)\)$`).FindStringSubmatch(rest); m != nil {
		if strings.Contains(m[1], "No such file") || strings.Contains(strings.ToLower(m[1]), "not found") {
			return problem("missing_file", ptrAny(f), map[string]any{"where": ctx.where}), true
		}
		return problem("unreadable_png", ptrAny(f), map[string]any{"what": phrase}), true
	}
	if strings.HasPrefix(rest, "resolves outside the pack directory") {
		return problem("unsafe_path", ptrAny(f), nil), true
	}
	if strings.HasPrefix(rest, "the mask is empty") {
		return problem("empty_mask", ptrAny(f), map[string]any{"what": what}), true
	}
	if strings.HasPrefix(rest, "the iris layer is fully transparent") {
		return problem("transparent_part", ptrAny(f), map[string]any{"what": what}), true
	}
	if m := regexp.MustCompile(`^the iris layer holds (?P<n>\d+) drawings of different sizes \((?P<sizes>[^)]*)\)`).FindStringSubmatch(rest); m != nil {
		return problem("iris_layers", ptrAny(f), map[string]any{
			"n": m[1], "sizes": strings.ReplaceAll(m[2], "x", "×"),
		}), true
	}
	if m := regexp.MustCompile(`^image is (?P<gw>\d+)x(?P<gh>\d+), expected the iris itself \(at most the eye rect's (?P<ew>\d+)x(?P<eh>\d+)\)`).FindStringSubmatch(rest); m != nil {
		gw, _ := strconv.Atoi(m[1])
		gh, _ := strconv.Atoi(m[2])
		ew, _ := strconv.Atoi(m[3])
		eh, _ := strconv.Atoi(m[4])
		return problem("iris_too_big", ptrAny(f), map[string]any{
			"what": what, "got": dims(gw, gh), "expected": dims(ew, eh),
		}), true
	}
	return Problem{}, false
}

func stateOf(filename string) string {
	stem := filename
	if i := strings.LastIndex(stem, "/"); i >= 0 {
		stem = stem[i+1:]
	}
	if strings.HasSuffix(strings.ToLower(stem), ".png") {
		stem = stem[:len(stem)-4]
	}
	if i := strings.Index(stem, "_"); i >= 0 {
		return stem[i+1:]
	}
	return stem
}

func explainLine(line string, ctx *explainCtx) (Problem, bool) {
	where := ctx.where
	pj := ctx.file("pack.json")
	rj := ctx.file("RECTS.json")

	if strings.HasPrefix(line, "SHA256SUMS:") {
		m := regexp.MustCompile(`^SHA256SUMS: (.+?) (?:is not listed|changed since import)`).FindStringSubmatch(line)
		var f *string
		if m != nil {
			f = ctx.file(m[1])
		} else {
			f = ctx.file("SHA256SUMS")
		}
		return problem("sums_mismatch", ptrAny(f), nil), true
	}
	if m := regexp.MustCompile(`^pack\.json: invalid JSON: (.*)$`).FindStringSubmatch(line); m != nil {
		return problem("bad_json", ptrAny(pj), map[string]any{"detail": jsonDetail(m[1])}), true
	}
	if m := regexp.MustCompile(`invalid JSON in RECTS\.json: (.*)$`).FindStringSubmatch(line); m != nil {
		return problem("bad_json", ptrAny(rj), map[string]any{"detail": jsonDetail(m[1])}), true
	}
	if regexp.MustCompile(`^pack\.json: (format|version): expected`).MatchString(line) {
		return problem("wrong_format", ptrAny(pj), nil), true
	}
	if regexp.MustCompile(`: no pack\.json \(not a pack directory\)$`).MatchString(line) {
		return problem("not_a_pack", nil, nil), true
	}
	if regexp.MustCompile(`RECTS\.json must be a JSON object$`).MatchString(line) {
		return problem("bad_json", ptrAny(rj), map[string]any{"detail": "最外层要是 {...} 对象"}), true
	}
	if m := regexp.MustCompile(`^pack\.json: (?P<field>.+?): missing required key '(?P<key>.+)'$`).FindStringSubmatch(line); m != nil {
		return problem("missing_field", ptrAny(pj), map[string]any{"field": m[1], "key": m[2]}), true
	}
	if m := regexp.MustCompile(`^pack\.json: (?P<field>.+?): missing required (?P<names>.+?) \(required: .+\)$`).FindStringSubmatch(line); m != nil {
		names := []string{}
		for _, n := range strings.Split(m[2], ",") {
			names = append(names, strings.TrimSpace(n))
		}
		if strings.Contains(m[1], ".eyes") || strings.HasPrefix(m[1], "eyes") {
			parts := make([]string, 0, len(names))
			for _, n := range names {
				parts = append(parts, eyeStateName(n)+"（"+n+"）")
			}
			return problem("missing_eyes", ptrAny(pj), map[string]any{"missing": joinNames(parts)}), true
		}
		if strings.Contains(m[1], "mouth") {
			parts := make([]string, 0, len(names))
			for _, n := range names {
				parts = append(parts, "嘴型『"+n+"』")
			}
			return problem("missing_mouth", ptrAny(pj), map[string]any{"missing": joinNames(parts)}), true
		}
		return problem("missing_field", ptrAny(pj), map[string]any{"field": m[1], "key": joinNames(names)}), true
	}
	if m := regexp.MustCompile(`^pack\.json: (?P<field>.+?): expected (?P<expected>.+), got (?P<got>.*)$`).FindStringSubmatch(line); m != nil {
		return fieldProblem(m[1], m[2], m[3], pj, ctx), true
	}
	if m := regexp.MustCompile(`^RECTS\.json: (?P<field>.+?): expected \[x, y, w, h\] \(integers\) inside the (?P<w>\d+)x(?P<h>\d+) canvas, got (?P<got>.*)$`).FindStringSubmatch(line); m != nil {
		w, _ := strconv.Atoi(m[2])
		h, _ := strconv.Atoi(m[3])
		return rectProblem(m[1], parseJSONLoose(m[4]), w, h, rj, ctx), true
	}
	if m := regexp.MustCompile(`^RECTS\.json: size: (?P<got>.+) but .+ is (?P<w>\d+)x(?P<h>\d+)$`).FindStringSubmatch(line); m != nil {
		w, _ := strconv.Atoi(m[2])
		h, _ := strconv.Atoi(m[3])
		return problem("size_mismatch", ptrAny(rj), map[string]any{
			"got": m[1], "expected": dims(w, h), "expected_list": "[" + m[2] + ", " + m[3] + "]",
		}), true
	}
	if m := regexp.MustCompile(`^RECTS\.json: (?P<field>.+?): missing \(needed unless`).FindStringSubmatch(line); m != nil {
		part, key := describePart(m[1])
		return problem("rect_missing", ptrAny(rj), map[string]any{"where": where, "part": part, "key": key}), true
	}
	if m := regexp.MustCompile(`^RECTS\.json: (?P<field>.+?): unknown key '(?P<key>.+?)'`).FindStringSubmatch(line); m != nil {
		return problem("unknown_key", ptrAny(rj), map[string]any{"field": m[1], "key": m[2]}), true
	}
	if m := regexp.MustCompile(`^RECTS\.json: (?P<field>.+?): expected (?P<expected>.+?), got (?P<got>.*)$`).FindStringSubmatch(line); m != nil {
		return problem("bad_field", ptrAny(rj), map[string]any{
			"field": m[1], "expected": plainExpected(m[2]), "got": m[3],
		}), true
	}
	if m := regexp.MustCompile(`: missing eye sprites for (?P<name>\S+): (?P<files>.+?) \(or `).FindStringSubmatch(line); m != nil {
		files := []string{}
		for _, f := range strings.Split(m[2], ",") {
			f = strings.TrimSpace(f)
			s := stateOf(f)
			files = append(files, eyeStateName(s)+"（"+f+"）")
		}
		return problem("missing_eyes", nil, map[string]any{"missing": joinNames(files)}), true
	}
	if m := regexp.MustCompile(`: missing mouth sprites: (?P<files>.+?) \(or `).FindStringSubmatch(line); m != nil {
		files := []string{}
		for _, f := range strings.Split(m[1], ",") {
			f = strings.TrimSpace(f)
			files = append(files, "嘴型『"+stateOf(f)+"』（"+f+"）")
		}
		return problem("missing_mouth", nil, map[string]any{"missing": joinNames(files)}), true
	}
	if regexp.MustCompile(`RECTS\.json has brows but no brows_<state>\.png`).MatchString(line) {
		return problem("missing_brows", ptrAny(rj), nil), true
	}
	if m := regexp.MustCompile(`: overlay '(?P<name>[^']+)' has no image`).FindStringSubmatch(line); m != nil {
		return problem("missing_overlay", ptrAny(rj), map[string]any{"name": m[1]}), true
	}
	if m := regexp.MustCompile(`^(?P<root>.*): both (?P<a>\S+) and (?P<b>\S+) exist for `).FindStringSubmatch(line); m != nil {
		a := ctx.file(m[1] + "/" + m[2])
		b := ctx.file(m[1] + "/" + m[3])
		aName, bName := m[2], m[3]
		if a != nil {
			aName = *a
		}
		if b != nil {
			bName = *b
		}
		return problem("both_names", ptrAny(a), map[string]any{"files": aName + " 和 " + bName}), true
	}
	if m := regexp.MustCompile(`^(?:RECTS\.json: )?(?P<field>[A-Za-z0-9_.\[\]-]+): every sprite of the part is fully transparent$`).FindStringSubmatch(line); m != nil {
		part, _ := describePart(m[1])
		return problem("transparent_part", nil, map[string]any{"what": part + "的每张图都"}), true
	}
	if m := whereRe.FindStringSubmatch(line); m != nil {
		if p, ok := imageProblem(m[1], m[2], m[3], ctx); ok {
			return p, true
		}
	}
	return Problem{}, false
}
